package transcoder

/*
#cgo pkg-config: vips
#include <vips/vips.h>
*/
import "C"

import (
	"fmt"
	"io"
	"math"
	"net/http"
	"sync"

	"github.com/barnacs/compy/proxy"
	"github.com/davidbyttow/govips/v2/vips"
)

var (
	vipsLimitsMu        sync.Mutex
	configuredPipeLimit = int64(math.MaxInt64)
)

// ImageTranscoder bounds image processing and delegates image I/O to govips.
type ImageTranscoder struct {
	config *ImageConfig
	gate   chan struct{}
}

// NewImageTranscoder constructs a bounded image transcoder for config.
func NewImageTranscoder(config *ImageConfig) *ImageTranscoder {
	configureVipsPipeReadLimit(config.MaxInputBytes)
	return &ImageTranscoder{
		config: config,
		gate:   make(chan struct{}, config.MaxConcurrency),
	}
}

// Transcode transforms an image only when a smaller, accepted representation
// can preserve the source's alpha and page semantics.
func (transcoder *ImageTranscoder) Transcode(writer *proxy.ResponseWriter, reader *proxy.ResponseReader, requestHeaders http.Header) error {
	transcoder.gate <- struct{}{}
	gateHeld := true
	releaseGate := func() {
		if gateHeld {
			<-transcoder.gate
			gateHeld = false
		}
	}
	defer releaseGate()

	original, oversized, err := readBoundedImage(reader, transcoder.config.MaxInputBytes)
	if oversized {
		releaseGate()
		restoreOriginalHeaders(writer.Header(), reader.Header())
		if _, writeErr := writer.Write(original); writeErr != nil {
			return writeErr
		}
		return writer.ReadFrom(reader)
	}
	if err != nil {
		return err
	}

	params := vips.NewImportParams()
	params.NumPages.Set(-1)
	imageRef, err := vips.LoadImageFromBuffer(original, params)
	if err != nil {
		releaseGate()
		return writeOriginalImage(writer, reader, original)
	}
	defer imageRef.Close()

	metadata := imageRef.Metadata()
	hasAlpha := imageRef.HasAlpha()
	pages := imageRef.Pages()
	pageHeight := imageRef.PageHeight()
	if invalidImageDimensions(metadata, pages, pageHeight, transcoder.config.MaxPixels) {
		imageRef.Close()
		releaseGate()
		return writeOriginalImage(writer, reader, original)
	}

	selected, found := selectImageFormat(transcoder.config.Formats, requestHeaders.Get("Accept"), hasAlpha, pages)
	if !found {
		imageRef.Close()
		releaseGate()
		return writeOriginalImage(writer, reader, original)
	}

	candidate, err := exportImage(imageRef, selected.Params)
	imageRef.Close()
	releaseGate()
	if err != nil || len(candidate) >= len(original) {
		return writeOriginalImage(writer, reader, original)
	}

	writer.Header().Set("Content-Type", selected.MediaType)
	deleteRepresentationHeaders(writer.Header())
	_, err = writer.Write(candidate)
	return err
}

func readBoundedImage(reader io.Reader, limit int64) ([]byte, bool, error) {
	limited := &io.LimitedReader{R: reader, N: limit}
	contents, err := io.ReadAll(limited)
	if err != nil {
		return nil, false, fmt.Errorf("read image: %w", err)
	}
	if limited.N > 0 {
		return contents, false, nil
	}
	extra, err := io.ReadAll(io.LimitReader(reader, 1))
	if err != nil {
		return nil, false, fmt.Errorf("read image boundary: %w", err)
	}
	if len(extra) == 0 {
		return contents, false, nil
	}
	return append(contents, extra...), true, nil
}

func invalidImageDimensions(metadata *vips.ImageMetadata, pages, pageHeight int, maxPixels uint64) bool {
	if metadata == nil || metadata.Width <= 0 || metadata.Height <= 0 || pages <= 0 || pageHeight <= 0 || metadata.Pages != pages {
		return true
	}

	width := uint64(metadata.Width)
	height := uint64(pageHeight)
	pageCount := uint64(pages)
	if width > math.MaxUint64/height {
		return true
	}
	pixelsPerPage := width * height
	if pixelsPerPage > math.MaxUint64/pageCount {
		return true
	}
	totalPixels := pixelsPerPage * pageCount
	if height > math.MaxUint64/pageCount || height*pageCount != uint64(metadata.Height) {
		return true
	}
	return totalPixels > maxPixels
}

func selectImageFormat(formats []ImageFormat, accept string, hasAlpha bool, pages int) (ImageFormat, bool) {
	for _, format := range formats {
		if !vips.IsTypeSupported(format.ImageType) || !acceptsMediaType(accept, format.MediaType) {
			continue
		}
		if hasAlpha && !supportsAlpha(format.ImageType) {
			continue
		}
		if pages > 1 && !supportsMultiplePages(format.ImageType) {
			continue
		}
		return format, true
	}
	return ImageFormat{}, false
}

func supportsAlpha(imageType vips.ImageType) bool {
	switch imageType {
	case vips.ImageTypeAVIF, vips.ImageTypeWEBP, vips.ImageTypePNG, vips.ImageTypeGIF:
		return true
	default:
		return false
	}
}

func supportsMultiplePages(imageType vips.ImageType) bool {
	return imageType != vips.ImageTypeJPEG && imageType != vips.ImageTypePNG
}

func exportImage(imageRef *vips.ImageRef, params any) ([]byte, error) {
	var (
		candidate []byte
		err       error
	)
	switch typed := params.(type) {
	case *vips.AvifExportParams:
		candidate, _, err = imageRef.ExportAvif(typed)
	case *vips.WebpExportParams:
		candidate, _, err = imageRef.ExportWebp(typed)
	case *vips.JpegExportParams:
		candidate, _, err = imageRef.ExportJpeg(typed)
	case *vips.PngExportParams:
		candidate, _, err = imageRef.ExportPng(typed)
	case *vips.GifExportParams:
		candidate, _, err = imageRef.ExportGIF(typed)
	default:
		return nil, fmt.Errorf("unsupported image export parameters %T", params)
	}
	return candidate, err
}

func writeOriginalImage(writer *proxy.ResponseWriter, reader *proxy.ResponseReader, original []byte) error {
	restoreOriginalHeaders(writer.Header(), reader.Header())
	_, err := writer.Write(original)
	return err
}

func restoreOriginalHeaders(destination, original http.Header) {
	clear(destination)
	for name, values := range original {
		destination[name] = append([]string(nil), values...)
	}
}

func deleteRepresentationHeaders(headers http.Header) {
	for _, name := range []string{"Content-Length", "ETag", "Last-Modified", "Content-MD5", "Content-Encoding"} {
		headers.Del(name)
	}
}

func configureVipsPipeReadLimit(limit int64) {
	vipsLimitsMu.Lock()
	defer vipsLimitsMu.Unlock()
	if limit < configuredPipeLimit {
		C.vips_pipe_read_limit_set(C.gint64(limit))
		configuredPipeLimit = limit
	}
}
