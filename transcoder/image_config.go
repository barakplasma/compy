package transcoder

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"reflect"
	"strings"

	"github.com/davidbyttow/govips/v2/vips"
)

const (
	defaultMaxInputBytes  int64  = 20971520
	defaultMaxPixels      uint64 = 40000000
	defaultMaxConcurrency int    = 2
)

// ImageConfig controls the formats and resource limits used for image export.
type ImageConfig struct {
	Formats        []ImageFormat
	MaxInputBytes  int64
	MaxPixels      uint64
	MaxConcurrency int
}

// ImageFormat describes one configured image exporter.
type ImageFormat struct {
	Name      string
	MediaType string
	ImageType vips.ImageType
	Params    any
}

type rawImageConfig struct {
	Formats        []rawImageFormat `json:"formats"`
	MaxInputBytes  int64            `json:"max_input_bytes"`
	MaxPixels      uint64           `json:"max_pixels"`
	MaxConcurrency int              `json:"max_concurrency"`
}

type rawImageFormat struct {
	Type   string                     `json:"type"`
	Params map[string]json.RawMessage `json:"params"`
}

// DefaultImageConfig returns Compy's built-in image configuration.
func DefaultImageConfig() *ImageConfig {
	formats, err := imageFormats([]rawImageFormat{
		{Type: "avif", Params: map[string]json.RawMessage{
			"Quality": json.RawMessage(`50`),
			"Effort":  json.RawMessage(`4`),
		}},
		{Type: "webp", Params: map[string]json.RawMessage{
			"Quality": json.RawMessage(`50`),
		}},
		{Type: "jpeg", Params: map[string]json.RawMessage{
			"Quality":        json.RawMessage(`50`),
			"OptimizeCoding": json.RawMessage(`true`),
		}},
		{Type: "png", Params: map[string]json.RawMessage{
			"Compression": json.RawMessage(`9`),
		}},
		{Type: "gif", Params: map[string]json.RawMessage{}},
	}, false)
	if err != nil {
		panic(fmt.Sprintf("invalid built-in image configuration: %v", err))
	}

	return &ImageConfig{
		Formats:        formats,
		MaxInputBytes:  defaultMaxInputBytes,
		MaxPixels:      defaultMaxPixels,
		MaxConcurrency: defaultMaxConcurrency,
	}
}

// LoadImageConfig parses and validates a JSON image configuration file.
func LoadImageConfig(path string) (*ImageConfig, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("open image configuration: %w", err)
	}
	defer file.Close()

	raw := rawImageConfig{
		MaxInputBytes:  defaultMaxInputBytes,
		MaxPixels:      defaultMaxPixels,
		MaxConcurrency: defaultMaxConcurrency,
	}
	decoder := json.NewDecoder(file)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&raw); err != nil {
		return nil, fmt.Errorf("decode image configuration: %w", err)
	}
	var extra any
	if err := decoder.Decode(&extra); err != io.EOF {
		if err == nil {
			return nil, fmt.Errorf("decode image configuration: multiple JSON values")
		}
		return nil, fmt.Errorf("decode image configuration: %w", err)
	}

	if raw.MaxInputBytes <= 0 {
		return nil, fmt.Errorf("max_input_bytes must be positive")
	}
	if raw.MaxPixels == 0 {
		return nil, fmt.Errorf("max_pixels must be positive")
	}
	if raw.MaxConcurrency <= 0 {
		return nil, fmt.Errorf("max_concurrency must be positive")
	}

	formats, err := imageFormats(raw.Formats, true)
	if err != nil {
		return nil, err
	}
	return &ImageConfig{
		Formats:        formats,
		MaxInputBytes:  raw.MaxInputBytes,
		MaxPixels:      raw.MaxPixels,
		MaxConcurrency: raw.MaxConcurrency,
	}, nil
}

// FormatNames returns the configured exporter names in preference order.
func (config *ImageConfig) FormatNames() []string {
	names := make([]string, len(config.Formats))
	for index, format := range config.Formats {
		names[index] = format.Name
	}
	return names
}

func imageFormats(rawFormats []rawImageFormat, requireSupported bool) ([]ImageFormat, error) {
	if len(rawFormats) == 0 {
		return nil, fmt.Errorf("formats must not be empty")
	}

	formats := make([]ImageFormat, 0, len(rawFormats))
	seen := make(map[string]struct{}, len(rawFormats))
	for _, raw := range rawFormats {
		format, err := imageFormat(raw, requireSupported)
		if err != nil {
			return nil, err
		}
		if _, duplicate := seen[format.Name]; duplicate {
			return nil, fmt.Errorf("duplicate image format %q", format.Name)
		}
		seen[format.Name] = struct{}{}
		formats = append(formats, format)
	}
	return formats, nil
}

func imageFormat(raw rawImageFormat, requireSupported bool) (ImageFormat, error) {
	name := strings.ToLower(raw.Type)
	if name == "jpg" {
		name = "jpeg"
	}

	var format ImageFormat
	switch name {
	case "avif":
		format = ImageFormat{Name: "avif", MediaType: "image/avif", ImageType: vips.ImageTypeAVIF, Params: vips.NewAvifExportParams()}
	case "webp":
		format = ImageFormat{Name: "webp", MediaType: "image/webp", ImageType: vips.ImageTypeWEBP, Params: vips.NewWebpExportParams()}
	case "jpeg":
		format = ImageFormat{Name: "jpeg", MediaType: "image/jpeg", ImageType: vips.ImageTypeJPEG, Params: vips.NewJpegExportParams()}
	case "png":
		format = ImageFormat{Name: "png", MediaType: "image/png", ImageType: vips.ImageTypePNG, Params: vips.NewPngExportParams()}
	case "gif":
		format = ImageFormat{Name: "gif", MediaType: "image/gif", ImageType: vips.ImageTypeGIF, Params: vips.NewGifExportParams()}
	default:
		return ImageFormat{}, fmt.Errorf("unknown image format %q", raw.Type)
	}

	if requireSupported && !vips.IsTypeSupported(format.ImageType) {
		return ImageFormat{}, fmt.Errorf("image format %q is unavailable", format.Name)
	}
	if err := bindExportParams(format.Params, raw.Params); err != nil {
		return ImageFormat{}, fmt.Errorf("image format %q parameters: %w", format.Name, err)
	}
	return format, nil
}

func bindExportParams(dst any, values map[string]json.RawMessage) error {
	value := reflect.ValueOf(dst)
	if value.Kind() != reflect.Pointer || value.IsNil() || value.Elem().Kind() != reflect.Struct {
		return fmt.Errorf("export parameters must be a non-nil pointer to a struct")
	}

	structValue := value.Elem()
	structType := structValue.Type()
	for name, raw := range values {
		fieldDefinition, found := structType.FieldByName(name)
		if !found || fieldDefinition.PkgPath != "" {
			return fmt.Errorf("unknown export parameter %q", name)
		}
		field := structValue.FieldByIndex(fieldDefinition.Index)
		if !field.CanAddr() || !field.CanSet() {
			return fmt.Errorf("unsettable export parameter %q", name)
		}
		if err := json.Unmarshal(raw, field.Addr().Interface()); err != nil {
			return fmt.Errorf("export parameter %q: %w", name, err)
		}
	}
	return nil
}
