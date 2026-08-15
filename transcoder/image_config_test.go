package transcoder

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/davidbyttow/govips/v2/vips"
)

func TestMain(m *testing.M) {
	if err := vips.Startup(nil); err != nil {
		panic(err)
	}
	code := m.Run()
	vips.Shutdown()
	os.Exit(code)
}

func TestDefaultImageConfig(t *testing.T) {
	cfg := DefaultImageConfig()
	want := []string{"avif", "webp", "jpeg", "png", "gif"}
	if !reflect.DeepEqual(cfg.FormatNames(), want) {
		t.Fatalf("formats = %v", cfg.FormatNames())
	}
	if cfg.MaxInputBytes != 20971520 || cfg.MaxPixels != 40000000 || cfg.MaxConcurrency != 2 {
		t.Fatalf("limits = %+v", cfg)
	}

	avif, ok := cfg.Formats[0].Params.(*vips.AvifExportParams)
	if !ok || avif.Quality != 50 || avif.Effort != 4 {
		t.Fatalf("avif params = %#v", cfg.Formats[0].Params)
	}
	webp, ok := cfg.Formats[1].Params.(*vips.WebpExportParams)
	if !ok || webp.Quality != 50 {
		t.Fatalf("webp params = %#v", cfg.Formats[1].Params)
	}
	jpeg, ok := cfg.Formats[2].Params.(*vips.JpegExportParams)
	if !ok || jpeg.Quality != 50 || !jpeg.OptimizeCoding {
		t.Fatalf("jpeg params = %#v", cfg.Formats[2].Params)
	}
	png, ok := cfg.Formats[3].Params.(*vips.PngExportParams)
	if !ok || png.Compression != 9 {
		t.Fatalf("png params = %#v", cfg.Formats[3].Params)
	}
	if _, ok := cfg.Formats[4].Params.(*vips.GifExportParams); !ok {
		t.Fatalf("gif params = %#v", cfg.Formats[4].Params)
	}
}

func TestDefaultImageConfigRejectsUnavailableSaver(t *testing.T) {
	_, err := defaultImageConfig(func(imageType vips.ImageType) bool {
		return imageType != vips.ImageTypeAVIF
	})
	if err == nil {
		t.Fatal("defaultImageConfig succeeded with unavailable AVIF saver")
	}
}

func TestBindExportParamsDiscoversFields(t *testing.T) {
	type futureParams struct {
		Existing int
		Added    string
	}
	dst := &futureParams{}
	err := bindExportParams(dst, map[string]json.RawMessage{"Added": json.RawMessage(`"new"`)})
	if err != nil || dst.Added != "new" {
		t.Fatalf("dst=%+v err=%v", dst, err)
	}
}

func TestBindExportParamsRejectsUnknownAndLossyValues(t *testing.T) {
	type params struct{ Count int }
	for _, values := range []map[string]json.RawMessage{
		{"Unknown": json.RawMessage(`1`)},
		{"Count": json.RawMessage(`1.5`)},
	} {
		if err := bindExportParams(&params{}, values); err == nil {
			t.Fatalf("bindExportParams(%s) succeeded", values)
		}
	}
}

func TestLoadImageConfigNormalizesNamesAndDefaultsOmittedLimits(t *testing.T) {
	cfg := loadImageConfigForTest(t, `{"formats":[{"type":"JPG","params":{"Quality":42}}]}`)
	if got, want := cfg.FormatNames(), []string{"jpeg"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("formats = %v, want %v", got, want)
	}
	if cfg.MaxInputBytes != 20971520 || cfg.MaxPixels != 40000000 || cfg.MaxConcurrency != 2 {
		t.Fatalf("limits = %+v", cfg)
	}
	params, ok := cfg.Formats[0].Params.(*vips.JpegExportParams)
	if !ok || params.Quality != 42 {
		t.Fatalf("jpeg params = %#v", cfg.Formats[0].Params)
	}
}

func TestLoadImageConfigRejectsInvalidConfiguration(t *testing.T) {
	tests := []struct {
		name string
		json string
	}{
		{"malformed JSON", `{"formats":`},
		{"unknown top-level field", `{"formats":[{"type":"jpeg","params":{}}],"unexpected":true}`},
		{"empty formats", `{"formats":[]}`},
		{"duplicate normalized formats", `{"formats":[{"type":"jpg","params":{}},{"type":"jpeg","params":{}}]}`},
		{"unknown format", `{"formats":[{"type":"bmp","params":{}}]}`},
		{"unknown parameter", `{"formats":[{"type":"jpeg","params":{"NotAField":1}}]}`},
		{"fractional parameter", `{"formats":[{"type":"jpeg","params":{"Quality":1.5}}]}`},
		{"overflow limit", `{"formats":[{"type":"jpeg","params":{}}],"max_input_bytes":9223372036854775808}`},
		{"zero max input", `{"formats":[{"type":"jpeg","params":{}}],"max_input_bytes":0}`},
		{"negative max pixels", `{"formats":[{"type":"jpeg","params":{}}],"max_pixels":-1}`},
		{"zero max concurrency", `{"formats":[{"type":"jpeg","params":{}}],"max_concurrency":0}`},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "images.json")
			if err := os.WriteFile(path, []byte(tt.json), 0600); err != nil {
				t.Fatal(err)
			}
			if _, err := LoadImageConfig(path); err == nil {
				t.Fatal("LoadImageConfig succeeded")
			}
		})
	}
}

func TestLoadImageConfigRejectsDuplicateObjectMembers(t *testing.T) {
	tests := []struct {
		name string
		json string
	}{
		{
			name: "top-level",
			json: `{"formats":[{"type":"jpeg","params":{}}],"formats":[{"type":"jpeg","params":{}}]}`,
		},
		{
			name: "format object",
			json: `{"formats":[{"type":"jpeg","type":"jpeg","params":{}}]}`,
		},
		{
			name: "params object",
			json: `{"formats":[{"type":"jpeg","params":{"Quality":40,"Quality":50}}]}`,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "images.json")
			if err := os.WriteFile(path, []byte(tt.json), 0600); err != nil {
				t.Fatal(err)
			}
			if _, err := LoadImageConfig(path); err == nil {
				t.Fatal("LoadImageConfig accepted duplicate object member")
			}
		})
	}
}

func loadImageConfigForTest(t *testing.T, contents string) *ImageConfig {
	t.Helper()
	path := filepath.Join(t.TempDir(), "images.json")
	if err := os.WriteFile(path, []byte(contents), 0600); err != nil {
		t.Fatal(err)
	}
	cfg, err := LoadImageConfig(path)
	if err != nil {
		t.Fatal(err)
	}
	return cfg
}
