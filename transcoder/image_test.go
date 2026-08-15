package transcoder

import (
	"bytes"
	"image"
	"image/color"
	stdgif "image/gif"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/barnacs/compy/proxy"
	"github.com/davidbyttow/govips/v2/vips"
)

func TestImageTranscoderSelectsFirstAcceptedCompatibleFormat(t *testing.T) {
	original := generatedOpaquePNG(t, 192, 192, 0)
	config := imageConfigForTest(
		avifFormatForTest(20),
		webpFormatForTest(20),
		jpegFormatForTest(20),
	)

	response, body := serveImageThroughProxy(t, original, "image/png", "image/avif;q=0,image/webp,image/jpeg", config)

	if got, want := response.Header.Get("Content-Type"), "image/webp"; got != want {
		t.Fatalf("Content-Type = %q, want %q", got, want)
	}
	assertTransformedHeaders(t, response.Header)
	if bytes.Equal(body, original) {
		t.Fatal("body was not transformed")
	}
	if len(body) >= len(original) {
		t.Fatalf("transformed length = %d, original length = %d", len(body), len(original))
	}
	assertImageProperties(t, body, vips.ImageTypeWEBP, false, 1)
}

func TestImageTranscoderKeepsOriginalWhenNotSmaller(t *testing.T) {
	original := generatedOpaquePNG(t, 1, 1, 9)
	config := imageConfigForTest(pngFormatForTest(9))

	response, body := serveImageThroughProxy(t, original, "image/png", "image/png", config)

	assertOriginalResponse(t, response, body, original, originalRepresentationHeaders(original, "image/png"))
}

func TestImageTranscoderPassesMalformedInputUnchanged(t *testing.T) {
	original := []byte("not an image\x00and not a partial candidate")
	config := imageConfigForTest(webpFormatForTest(20))

	response, body := serveImageThroughProxy(t, original, "image/png", "image/webp", config)

	assertOriginalResponse(t, response, body, original, originalRepresentationHeaders(original, "image/png"))
}

func TestImageTranscoderPreservesAlphaAndAnimation(t *testing.T) {
	t.Run("alpha skips JPEG", func(t *testing.T) {
		original := generatedAlphaPNG(t, 192, 192, 0)
		config := imageConfigForTest(
			jpegFormatForTest(20),
			webpFormatForTest(20),
		)

		response, body := serveImageThroughProxy(t, original, "image/png", "image/jpeg,image/webp", config)

		if got, want := response.Header.Get("Content-Type"), "image/webp"; got != want {
			t.Fatalf("Content-Type = %q, want %q", got, want)
		}
		assertTransformedHeaders(t, response.Header)
		assertImageProperties(t, body, vips.ImageTypeWEBP, true, 1)
	})

	t.Run("animation skips JPEG and PNG", func(t *testing.T) {
		original := generatedAnimatedGIF(t, 128, 128)
		config := imageConfigForTest(
			jpegFormatForTest(20),
			pngFormatForTest(9),
			webpFormatForTest(20),
		)

		response, body := serveImageThroughProxy(t, original, "image/gif", "image/jpeg,image/png,image/webp", config)

		if got, want := response.Header.Get("Content-Type"), "image/webp"; got != want {
			t.Fatalf("Content-Type = %q, want %q (output=%d original=%d)", got, want, len(body), len(original))
		}
		assertTransformedHeaders(t, response.Header)
		assertImageProperties(t, body, vips.ImageTypeWEBP, true, 2)
	})

	t.Run("animation chooses AVIF without dropping pages", func(t *testing.T) {
		original := generatedAnimatedGIF(t, 128, 128)
		config := imageConfigForTest(
			avifFormatForTest(20),
			webpFormatForTest(20),
		)

		response, body := serveImageThroughProxy(t, original, "image/gif", "image/avif,image/webp", config)

		if got, want := response.Header.Get("Content-Type"), "image/avif"; got != want {
			t.Fatalf("Content-Type = %q, want %q (output=%d original=%d)", got, want, len(body), len(original))
		}
		assertTransformedHeaders(t, response.Header)
		assertImageProperties(t, body, vips.ImageTypeAVIF, true, 2)
	})
}

func TestImageTranscoderPassesOversizedAndOverPixelLimit(t *testing.T) {
	original := generatedOpaquePNG(t, 96, 96, 0)

	t.Run("oversized", func(t *testing.T) {
		config := imageConfigForTest(webpFormatForTest(20))
		config.MaxInputBytes = int64(len(original) - 1)

		response, body := serveImageThroughProxy(t, original, "image/png", "image/webp", config)

		assertOriginalResponse(t, response, body, original, originalRepresentationHeaders(original, "image/png"))
	})

	t.Run("over pixel limit", func(t *testing.T) {
		config := imageConfigForTest(webpFormatForTest(20))
		config.MaxPixels = 96*96 - 1

		response, body := serveImageThroughProxy(t, original, "image/png", "image/webp", config)

		assertOriginalResponse(t, response, body, original, originalRepresentationHeaders(original, "image/png"))
	})
}

func TestImageTranscoderBoundsConcurrency(t *testing.T) {
	const (
		maxConcurrency = 2
		requestCount   = 6
	)
	original := generatedOpaquePNG(t, 96, 96, 0)
	headers := originalRepresentationHeaders(original, "image/png")
	releaseReads := make(chan struct{})
	startedReads := make(chan struct{}, requestCount)
	var activeReads atomic.Int64
	var maximumReads atomic.Int64

	transport := roundTripFunc(func(request *http.Request) (*http.Response, error) {
		body := &trackedBlockingBody{
			Reader:  bytes.NewReader(original),
			release: releaseReads,
			started: startedReads,
			active:  &activeReads,
			maximum: &maximumReads,
		}
		return originResponse(request, body, headers, len(original)), nil
	})
	restoreDefaultTransport(t, transport)

	config := imageConfigForTest(webpFormatForTest(20))
	config.MaxConcurrency = maxConcurrency
	imageProxy := proxy.New("not-the-origin.invalid", "")
	imageProxy.AddTranscoder("image/png", NewImageTranscoder(config))

	var requests sync.WaitGroup
	requests.Add(requestCount)
	for range requestCount {
		go func() {
			defer requests.Done()
			recorder := httptest.NewRecorder()
			request := httptest.NewRequest(http.MethodGet, "http://origin.invalid/image.png", nil)
			request.Header.Set("Accept", "image/webp")
			request.Header.Set("Accept-Encoding", "identity")
			imageProxy.ServeHTTP(recorder, request)
		}()
	}

	for range maxConcurrency {
		select {
		case <-startedReads:
		case <-time.After(5 * time.Second):
			t.Fatal("timed out waiting for permitted image reads")
		}
	}
	select {
	case <-startedReads:
		t.Fatalf("more than %d image bodies entered the transcoder gate", maxConcurrency)
	case <-time.After(150 * time.Millisecond):
	}
	close(releaseReads)

	done := make(chan struct{})
	go func() {
		requests.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("timed out waiting for image requests")
	}
	if got := maximumReads.Load(); got > maxConcurrency {
		t.Fatalf("maximum concurrent image reads = %d, want <= %d", got, maxConcurrency)
	}

	t.Run("releases gate before oversized passthrough", func(t *testing.T) {
		testImageTranscoderReleasesGateBeforePassthrough(t, original)
	})
}

func testImageTranscoderReleasesGateBeforePassthrough(t *testing.T, original []byte) {
	t.Helper()
	nextRead := make(chan struct{}, 1)
	transport := roundTripFunc(func(request *http.Request) (*http.Response, error) {
		var body io.ReadCloser = io.NopCloser(bytes.NewReader(original))
		if request.URL.Path == "/next" {
			body = &signalingReadCloser{ReadCloser: body, started: nextRead}
		}
		return originResponse(request, body, originalRepresentationHeaders(original, "image/png"), len(original)), nil
	})
	restoreDefaultTransport(t, transport)

	config := imageConfigForTest(webpFormatForTest(20))
	config.MaxConcurrency = 1
	config.MaxInputBytes = 1
	imageProxy := proxy.New("not-the-origin.invalid", "")
	imageProxy.AddTranscoder("image/png", NewImageTranscoder(config))

	releaseWrite := make(chan struct{})
	writeStarted := make(chan struct{}, 1)
	blockingWriter := &blockingHTTPWriter{
		header:  make(http.Header),
		started: writeStarted,
		release: releaseWrite,
	}
	var releaseOnce sync.Once
	release := func() { releaseOnce.Do(func() { close(releaseWrite) }) }
	defer release()

	var requests sync.WaitGroup
	requests.Add(1)
	go func() {
		defer requests.Done()
		request := httptest.NewRequest(http.MethodGet, "http://origin.invalid/oversized", nil)
		request.Header.Set("Accept", "image/webp")
		imageProxy.ServeHTTP(blockingWriter, request)
	}()
	select {
	case <-writeStarted:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for oversized passthrough write")
	}

	requests.Add(1)
	go func() {
		defer requests.Done()
		recorder := httptest.NewRecorder()
		request := httptest.NewRequest(http.MethodGet, "http://origin.invalid/next", nil)
		request.Header.Set("Accept", "image/webp")
		imageProxy.ServeHTTP(recorder, request)
	}()
	gateReleased := false
	select {
	case <-nextRead:
		gateReleased = true
	case <-time.After(250 * time.Millisecond):
	}

	release()
	done := make(chan struct{})
	go func() {
		requests.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for passthrough requests")
	}
	if !gateReleased {
		t.Fatal("next image could not enter while oversized response output was blocked")
	}
}

func serveImageThroughProxy(t *testing.T, original []byte, contentType, accept string, config *ImageConfig) (*http.Response, []byte) {
	t.Helper()
	headers := originalRepresentationHeaders(original, contentType)
	restoreDefaultTransport(t, roundTripFunc(func(request *http.Request) (*http.Response, error) {
		return originResponse(request, io.NopCloser(bytes.NewReader(original)), headers, len(original)), nil
	}))

	imageProxy := proxy.New("not-the-origin.invalid", "")
	imageProxy.AddTranscoder(contentType, NewImageTranscoder(config))
	recorder := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodGet, "http://origin.invalid/image", nil)
	request.Header.Set("Accept", accept)
	request.Header.Set("Accept-Encoding", "identity")
	request.Header.Set("User-Agent", "image-transcoder-test-client")
	imageProxy.ServeHTTP(recorder, request)

	response := recorder.Result()
	t.Cleanup(func() { response.Body.Close() })
	body, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatal(err)
	}
	return response, body
}

func restoreDefaultTransport(t *testing.T, transport http.RoundTripper) {
	t.Helper()
	original := http.DefaultTransport
	http.DefaultTransport = transport
	t.Cleanup(func() { http.DefaultTransport = original })
}

func originResponse(request *http.Request, body io.ReadCloser, headers http.Header, length int) *http.Response {
	return &http.Response{
		Status:        "200 OK",
		StatusCode:    http.StatusOK,
		Header:        headers.Clone(),
		Body:          body,
		ContentLength: int64(length),
		Request:       request,
	}
}

func originalRepresentationHeaders(original []byte, contentType string) http.Header {
	headers := make(http.Header)
	headers.Set("Content-Type", contentType)
	headers.Set("Content-Length", strconv.Itoa(len(original)))
	headers.Set("ETag", `"upstream-validator"`)
	headers.Set("Last-Modified", "Sat, 15 Aug 2026 12:00:00 GMT")
	headers.Set("Content-MD5", "dGVzdC1kaWdlc3Q=")
	headers.Set("Content-Encoding", "br")
	headers.Set("Cache-Control", "public, max-age=3600")
	headers.Set("X-Origin", "image-fixture")
	return headers
}

func assertOriginalResponse(t *testing.T, response *http.Response, body, original []byte, wantHeaders http.Header) {
	t.Helper()
	if !bytes.Equal(body, original) {
		t.Fatalf("body changed on passthrough: got %d bytes, want %d", len(body), len(original))
	}
	for name, want := range wantHeaders {
		if got := response.Header.Values(name); !equalStrings(got, want) {
			t.Errorf("passthrough %s = %q, want %q", name, got, want)
		}
	}
}

func equalStrings(left, right []string) bool {
	if len(left) != len(right) {
		return false
	}
	for index := range left {
		if left[index] != right[index] {
			return false
		}
	}
	return true
}

func assertTransformedHeaders(t *testing.T, headers http.Header) {
	t.Helper()
	for _, name := range []string{"Content-Length", "ETag", "Last-Modified", "Content-MD5", "Content-Encoding"} {
		if values, present := headers[http.CanonicalHeaderKey(name)]; present {
			t.Errorf("transformed %s = %q, want absent", name, values)
		}
	}
	if got, want := headers.Get("Cache-Control"), "public, max-age=3600"; got != want {
		t.Errorf("Cache-Control = %q, want %q", got, want)
	}
}

func assertImageProperties(t *testing.T, encoded []byte, wantFormat vips.ImageType, wantAlpha bool, wantPages int) {
	t.Helper()
	params := vips.NewImportParams()
	params.NumPages.Set(-1)
	imageRef, err := vips.LoadImageFromBuffer(encoded, params)
	if err != nil {
		t.Fatalf("load transformed image: %v", err)
	}
	defer imageRef.Close()
	if got := imageRef.Metadata().Format; got != wantFormat {
		t.Errorf("format = %v, want %v", got, wantFormat)
	}
	if got := imageRef.HasAlpha(); got != wantAlpha {
		t.Errorf("HasAlpha = %v, want %v", got, wantAlpha)
	}
	if got := imageRef.Pages(); got != wantPages {
		t.Errorf("Pages = %d, want %d", got, wantPages)
	}
}

func imageConfigForTest(formats ...ImageFormat) *ImageConfig {
	return &ImageConfig{
		Formats:        formats,
		MaxInputBytes:  8 << 20,
		MaxPixels:      1_000_000,
		MaxConcurrency: 2,
	}
}

func avifFormatForTest(quality int) ImageFormat {
	params := vips.NewAvifExportParams()
	params.Quality = quality
	params.Effort = 1
	return ImageFormat{Name: "avif", MediaType: "image/avif", ImageType: vips.ImageTypeAVIF, Params: params}
}

func webpFormatForTest(quality int) ImageFormat {
	params := vips.NewWebpExportParams()
	params.Quality = quality
	params.MinSize = true
	return ImageFormat{Name: "webp", MediaType: "image/webp", ImageType: vips.ImageTypeWEBP, Params: params}
}

func jpegFormatForTest(quality int) ImageFormat {
	params := vips.NewJpegExportParams()
	params.Quality = quality
	params.OptimizeCoding = true
	return ImageFormat{Name: "jpeg", MediaType: "image/jpeg", ImageType: vips.ImageTypeJPEG, Params: params}
}

func pngFormatForTest(compression int) ImageFormat {
	params := vips.NewPngExportParams()
	params.Compression = compression
	return ImageFormat{Name: "png", MediaType: "image/png", ImageType: vips.ImageTypePNG, Params: params}
}

func generatedOpaquePNG(t *testing.T, width, height, compression int) []byte {
	t.Helper()
	imageRef := generatedImageRef(t, width, height, false, 0)
	defer imageRef.Close()
	if err := imageRef.ExtractBand(0, 3); err != nil {
		t.Fatal(err)
	}
	params := vips.NewPngExportParams()
	params.Compression = compression
	encoded, _, err := imageRef.ExportPng(params)
	if err != nil {
		t.Fatal(err)
	}
	return encoded
}

func generatedAlphaPNG(t *testing.T, width, height, compression int) []byte {
	t.Helper()
	imageRef := generatedImageRef(t, width, height, true, 0)
	defer imageRef.Close()
	params := vips.NewPngExportParams()
	params.Compression = compression
	encoded, _, err := imageRef.ExportPng(params)
	if err != nil {
		t.Fatal(err)
	}
	return encoded
}

func generatedAnimatedGIF(t *testing.T, width, height int) []byte {
	t.Helper()
	palette := make(color.Palette, 256)
	palette[0] = color.NRGBA{A: 0}
	for index := 1; index < len(palette); index++ {
		palette[index] = color.NRGBA{
			R: uint8(index * 37),
			G: uint8(index * 71),
			B: uint8(index * 113),
			A: 255,
		}
	}
	frames := make([]*image.Paletted, 2)
	for frameIndex := range frames {
		frame := image.NewPaletted(image.Rect(0, 0, width, height), palette)
		for y := range height {
			for x := range width {
				index := uint8(1 + (x*17+y*31+frameIndex*97)%255)
				if (x+y+frameIndex)%19 == 0 {
					index = 0
				}
				frame.SetColorIndex(x, y, index)
			}
		}
		frames[frameIndex] = frame
	}
	var seed bytes.Buffer
	if err := stdgif.EncodeAll(&seed, &stdgif.GIF{Image: frames, Delay: []int{8, 12}, LoopCount: 0}); err != nil {
		t.Fatal(err)
	}
	importParams := vips.NewImportParams()
	importParams.NumPages.Set(-1)
	imageRef, err := vips.LoadImageFromBuffer(seed.Bytes(), importParams)
	if err != nil {
		t.Fatal(err)
	}
	defer imageRef.Close()
	params := vips.NewGifExportParams()
	params.Dither = 1
	params.Effort = 1
	encoded, _, err := imageRef.ExportGIF(params)
	if err != nil {
		t.Fatal(err)
	}
	return encoded
}

func generatedImageRef(t *testing.T, width, height int, alpha bool, seed int) *vips.ImageRef {
	t.Helper()
	fixture := image.NewNRGBA(image.Rect(0, 0, width, height))
	for y := range height {
		for x := range width {
			a := uint8(255)
			if alpha {
				a = uint8(32 + (x*3+y*5+seed)%224)
			}
			fixture.SetNRGBA(x, y, color.NRGBA{
				R: uint8((x*37 + y*17 + seed) % 256),
				G: uint8((x*11 + y*43 + seed*3) % 256),
				B: uint8((x*29 + y*7 + seed*5) % 256),
				A: a,
			})
		}
	}
	imageRef, err := vips.NewImageFromGoImage(fixture)
	if err != nil {
		t.Fatal(err)
	}
	return imageRef
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (roundTrip roundTripFunc) RoundTrip(request *http.Request) (*http.Response, error) {
	return roundTrip(request)
}

type trackedBlockingBody struct {
	*bytes.Reader
	release <-chan struct{}
	started chan<- struct{}
	active  *atomic.Int64
	maximum *atomic.Int64
	start   sync.Once
	finish  sync.Once
}

type signalingReadCloser struct {
	io.ReadCloser
	started chan<- struct{}
	once    sync.Once
}

func (body *signalingReadCloser) Read(buffer []byte) (int, error) {
	body.once.Do(func() { body.started <- struct{}{} })
	return body.ReadCloser.Read(buffer)
}

type blockingHTTPWriter struct {
	header  http.Header
	started chan<- struct{}
	release <-chan struct{}
	once    sync.Once
}

func (writer *blockingHTTPWriter) Header() http.Header {
	return writer.header
}

func (writer *blockingHTTPWriter) WriteHeader(int) {}

func (writer *blockingHTTPWriter) Write(buffer []byte) (int, error) {
	writer.once.Do(func() { writer.started <- struct{}{} })
	<-writer.release
	return len(buffer), nil
}

func (body *trackedBlockingBody) Read(buffer []byte) (int, error) {
	body.start.Do(func() {
		active := body.active.Add(1)
		for maximum := body.maximum.Load(); active > maximum && !body.maximum.CompareAndSwap(maximum, active); maximum = body.maximum.Load() {
		}
		body.started <- struct{}{}
		<-body.release
	})
	read, err := body.Reader.Read(buffer)
	if err == io.EOF {
		body.finishRead()
	}
	return read, err
}

func (body *trackedBlockingBody) Close() error {
	body.finishRead()
	return nil
}

func (body *trackedBlockingBody) finishRead() {
	body.finish.Do(func() {
		body.active.Add(-1)
	})
}
