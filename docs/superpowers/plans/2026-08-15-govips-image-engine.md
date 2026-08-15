# Govips Image Engine Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Replace Compy's format-specific image implementations with one configurable govips engine that selects the first client-accepted format and never enlarges or semantically damages an image.

**Architecture:** Strict JSON creates an ordered list of govips exporters and generically binds native parameter structs through reflection. One bounded transcoder exports one negotiated candidate and commits it only when strictly smaller; every failure path returns the original response unchanged.

**Tech Stack:** Go 1.26.6, govips v2, libvips 8.16.1, `net/http`, JSON, reflection, gocheck, systemd.

## Global Constraints

- Govips and system libvips become the sole image implementation; remove go-libjpeg and chai2010/webp.
- Default format order is AVIF, WebP, JPEG, PNG, GIF with the exact approved parameters.
- Encode only the first client-accepted format capable of preserving animation, transparency, and pages.
- Use a candidate only when strictly smaller; otherwise preserve original bytes, type, and representation headers.
- Generic parameter binding must expose new exported fields on existing govips parameter structs after update and rebuild.
- Invalid configuration and unavailable configured savers prevent startup.
- Defaults: `max_input_bytes=20971520`, `max_pixels=40000000`, `max_concurrency=2`.
- No resizing, cropping, sharpening, watermarking, or viewport-aware transforms.
- Preserve public TCP 8443 and all existing TLS, mTLS, and MitM behavior.
- Each implementation task changes at most three repository files.

The embedded default configuration is exactly:

```json
{
  "formats": [
    {"type": "avif", "params": {"Quality": 50, "Effort": 4}},
    {"type": "webp", "params": {"Quality": 50}},
    {"type": "jpeg", "params": {"Quality": 50, "OptimizeCoding": true}},
    {"type": "png", "params": {"Compression": 9}},
    {"type": "gif", "params": {}}
  ],
  "max_input_bytes": 20971520,
  "max_pixels": 40000000,
  "max_concurrency": 2
}
```

## File Map

- `transcoder/image_config.go` and `_test.go`: strict config, registry, reflection binding.
- `transcoder/accept.go` and `_test.go`: `Accept` matching.
- `transcoder/image.go` and `_test.go`: bounded govips engine and fallback.
- `compy.go` and `compy_test.go`: lifecycle, flag, registrations, integration.
- `transcoder/jpeg.go`, `png.go`, `gif.go`: deleted legacy engines.
- `go.mod`, `go.sum`: govips graph and legacy dependency removal.
- `README.md`: native prerequisites and configuration.

---

### Task 1: Install libvips and add govips

**Files:** Modify `go.mod`, `go.sum`.

**Interfaces:** Produces compilable `github.com/davidbyttow/govips/v2/vips`; legacy dependencies remain until their source files are deleted.

- [ ] Install and inspect native support:

```bash
apt-get update
DEBIAN_FRONTEND=noninteractive apt-get install -y libvips-dev
pkg-config --modversion vips
vips --vips-config | rg 'JPEG|PNG|WebP|HEIF|GIF'
```

Expected: libvips 8.16.1 with every default codec.

- [ ] Add govips and verify the transitional build:

```bash
go get github.com/davidbyttow/govips/v2/vips@latest
go mod tidy
go mod verify
go test ./...
go build -o /tmp/compy-govips-foundation .
```

Expected: all commands pass; legacy modules remain while imported.

- [ ] Commit:

```bash
git add go.mod go.sum
git commit -m "build: add govips image dependency"
```

### Task 2: Parse and bind strict image configuration

**Files:** Create `transcoder/image_config.go`, `transcoder/image_config_test.go`.

**Interfaces:** Produces `LoadImageConfig(path string) (*ImageConfig, error)`, `DefaultImageConfig() *ImageConfig`, `(*ImageConfig).FormatNames() []string`, and `bindExportParams(dst any, values map[string]json.RawMessage) error`.

- [ ] Write failing tests for the exact default and validation:

```go
func TestDefaultImageConfig(t *testing.T) {
	cfg := DefaultImageConfig()
	want := []string{"avif", "webp", "jpeg", "png", "gif"}
	if !reflect.DeepEqual(cfg.FormatNames(), want) { t.Fatalf("formats = %v", cfg.FormatNames()) }
	if cfg.MaxInputBytes != 20971520 || cfg.MaxPixels != 40000000 || cfg.MaxConcurrency != 2 { t.Fatalf("limits = %+v", cfg) }
}

func TestBindExportParamsDiscoversFields(t *testing.T) {
	type futureParams struct { Existing int; Added string }
	dst := &futureParams{}
	err := bindExportParams(dst, map[string]json.RawMessage{"Added": json.RawMessage(`"new"`)})
	if err != nil || dst.Added != "new" { t.Fatalf("dst=%+v err=%v", dst, err) }
}
```

Add a table rejecting malformed JSON, unknown top-level fields, empty/duplicate/unknown formats, unknown parameters, fractional values for integer fields, overflow, and non-positive limits.

- [ ] Verify RED:

Run: `go test ./transcoder -run 'Test(DefaultImageConfig|BindExportParams|LoadImageConfig)' -v`

Expected: build fails because the API is undefined.

- [ ] Implement these exact core types:

```go
type ImageConfig struct {
	Formats []ImageFormat
	MaxInputBytes int64
	MaxPixels uint64
	MaxConcurrency int
}

type ImageFormat struct {
	Name string
	MediaType string
	ImageType vips.ImageType
	Params any
}
```

Decode raw objects with `json.Decoder.DisallowUnknownFields`. Normalize format names to lowercase and `jpg` to `jpeg`. Start from each govips constructor default, then bind exact exported field names using reflection plus `json.Unmarshal` into `field.Addr().Interface()`. Reject unknown/unsettable fields and conversion errors. Validate every type with `vips.IsTypeSupported`.

Initialize file-backed raw configuration with the three default limits before decoding, so omitted limits retain defaults while explicitly non-positive limits fail validation.

- [ ] Format, test, commit:

```bash
gofmt -w transcoder/image_config.go transcoder/image_config_test.go
go test ./transcoder -run 'Test(DefaultImageConfig|BindExportParams|LoadImageConfig)' -v
git add transcoder/image_config.go transcoder/image_config_test.go
git commit -m "feat: add strict govips image configuration"
```

### Task 3: Negotiate accepted media types

**Files:** Create `transcoder/accept.go`, `transcoder/accept_test.go`.

**Interfaces:** Produces `acceptsMediaType(header, candidate string) bool`; most-specific matching media range governs and `q=0` excludes.

- [ ] Write the failing matrix:

```go
func TestAcceptsMediaType(t *testing.T) {
	tests := []struct{ header, candidate string; want bool }{
		{"", "image/avif", true},
		{"*/*", "image/avif", true},
		{"image/*", "image/webp", true},
		{"image/webp", "image/avif", false},
		{"image/*;q=0.8,image/avif;q=0", "image/avif", false},
		{"*/*;q=0,image/webp;q=0.5", "image/webp", true},
		{"image/avif;q=0.5,image/webp;q=1", "image/avif", true},
	}
	for _, tt := range tests {
		if got := acceptsMediaType(tt.header, tt.candidate); got != tt.want { t.Errorf("got %v for %#v", got, tt) }
	}
}
```

- [ ] Verify RED: `go test ./transcoder -run TestAcceptsMediaType -v`.

Expected: undefined function.

- [ ] Implement by splitting comma-separated ranges, parsing each with `mime.ParseMediaType`, validating finite q in `[0,1]`, and scoring exact above `type/*` above `*/*`. Specificity, not q magnitude, chooses the governing match. Missing `Accept` accepts all.

- [ ] Format, test, commit:

```bash
gofmt -w transcoder/accept.go transcoder/accept_test.go
go test ./transcoder -run TestAcceptsMediaType -v
git add transcoder/accept.go transcoder/accept_test.go
git commit -m "feat: negotiate accepted image formats"
```

### Task 4: Implement the bounded govips engine

**Files:** Create `transcoder/image.go`, `transcoder/image_test.go`.

**Interfaces:** Produces `NewImageTranscoder(config *ImageConfig) *ImageTranscoder` and `(*ImageTranscoder).Transcode(*proxy.ResponseWriter, *proxy.ResponseReader, http.Header) error`.

- [ ] Generate real opaque, alpha, and multi-page fixtures with govips and write these failing tests:

```go
func TestImageTranscoderSelectsFirstAcceptedCompatibleFormat(t *testing.T)
func TestImageTranscoderKeepsOriginalWhenNotSmaller(t *testing.T)
func TestImageTranscoderPassesMalformedInputUnchanged(t *testing.T)
func TestImageTranscoderPreservesAlphaAndAnimation(t *testing.T)
func TestImageTranscoderPassesOversizedAndOverPixelLimit(t *testing.T)
func TestImageTranscoderBoundsConcurrency(t *testing.T)
```

Exercise the transcoder through a tiny `httptest` proxy harness in the test file. Assert output bytes/type plus `Content-Length`, `ETag`, `Last-Modified`, `Content-MD5`, and `Content-Encoding` on both transformed and passthrough responses.

- [ ] Verify RED: `go test ./transcoder -run TestImageTranscoder -v`.

Expected: undefined `ImageTranscoder`.

- [ ] Implement the concurrency and input boundary:

```go
type ImageTranscoder struct {
	config *ImageConfig
	gate chan struct{}
}
```

Acquire `gate` around decode/export. Read at most `MaxInputBytes+1`; when exceeded, write the buffered prefix then stream the remaining reader unchanged. Retain a complete bounded original until candidate selection finishes.

- [ ] Load with `vips.LoadImageFromBuffer` using `ImportParams.NumPages = -1`, defer `Close`, and inspect `Metadata`, `HasAlpha`, `Pages`, and `PageHeight`. `NewImageFromBuffer` loads only the first frame, so it cannot preserve animation. Use checked unsigned multiplication for width × page height × pages; pass through non-positive, overflowing, or over-limit dimensions.

- [ ] Select the first configured, accepted, compatible type. Alpha permits AVIF/WebP/PNG/GIF. Multiple pages require an exporter that preserves pages, excluding JPEG and PNG. Opaque single-frame input permits all configured types.

- [ ] Dispatch exactly one typed export using a type switch over `ImageFormat.Params`: `ExportAvif`, `ExportWebp`, `ExportJpeg`, `ExportPng`, or `ExportGIF`.

If export fails or candidate length is not smaller, restore original representation headers and write the original. If transformed, set selected media type and delete `Content-Length`, `ETag`, `Last-Modified`, `Content-MD5`, and `Content-Encoding` before writing.

- [ ] Configure govips' pipe-read threshold at or below Compy's input limit as defense in depth. Configure the scratch threshold before libvips starts, operationally in Task 9; Compy's byte/pixel/gate checks remain authoritative.

- [ ] Verify and commit:

```bash
gofmt -w transcoder/image.go transcoder/image_test.go
go test ./transcoder -run TestImageTranscoder -v
go test -race ./transcoder
git add transcoder/image.go transcoder/image_test.go
git commit -m "feat: add bounded govips image transcoder"
```

### Task 5: Integrate govips into Compy

**Files:** Modify `compy.go`, `compy_test.go`.

**Interfaces:** Consumes `LoadImageConfig`, `NewImageTranscoder`, `vips.Startup`, `vips.Shutdown`; produces `-image-config` and unified image registrations.

- [ ] Add proxy-level fixtures and failing tests proving JPEG becomes WebP when order and `Accept` choose it, `image/jpg` behaves identically, malformed bytes are identical, and mTLS trusted/missing/untrusted cases remain green.

```go
func (s *CompyTest) TestGovipsImageNegotiation(c *C) {
	req, err := http.NewRequest("GET", s.server.URL+"/test/image/jpeg", nil)
	c.Assert(err, IsNil)
	req.Header.Set("Accept", "image/webp,image/jpeg")
	resp, err := s.client.Do(req)
	c.Assert(err, IsNil)
	defer resp.Body.Close()
	c.Assert(resp.Header.Get("Content-Type"), Equals, "image/webp")
}
```

- [ ] Verify RED: `go test . -check.f TestGovipsImageNegotiation`.

- [ ] Remove `-jpeg`, `-gif`, and `-png`; add:

```go
imageConfigPath = flag.String("image-config", "", "path to govips image configuration JSON")
```

Start govips once, load configuration before listening, construct one transcoder, and register it for `image/jpeg`, `image/jpg`, `image/png`, `image/gif`, `image/webp`, `image/avif`, and `image/heif`. Shut govips down during orderly termination. Startup/config errors must occur before the listening log.

- [ ] Verify and commit:

```bash
gofmt -w compy.go compy_test.go
go test . -check.f 'TestGovips|TestMutualTLS'
go test -race ./...
git add compy.go compy_test.go
git commit -m "feat: route image responses through govips"
```

### Task 6: Delete legacy image implementations

**Files:** Delete `transcoder/jpeg.go`, `transcoder/png.go`, `transcoder/gif.go`.

**Interfaces:** Leaves `transcoder/image.go` as the only production image implementation.

- [ ] Run `rg -n 'NewJpeg|tc\.Jpeg|tc\.Png|tc\.Gif|pixiv/go-libjpeg|chai2010/webp' --glob '*.go'`.

Expected: references are confined to the three legacy files; Task 5 removed obsolete tests and registrations.

- [ ] Delete exactly the three files using `apply_patch`.

- [ ] Verify and commit:

```bash
go test ./...
git add transcoder/jpeg.go transcoder/png.go transcoder/gif.go
git commit -m "refactor: remove legacy image transcoders"
```

### Task 7: Remove obsolete image modules

**Files:** Modify `go.mod`, `go.sum`.

**Interfaces:** Produces a module graph with govips and without go-libjpeg or chai2010/webp.

- [ ] Tidy and verify:

```bash
go mod tidy
go mod verify
go list -m all | rg 'govips|go-libjpeg|chai2010/webp'
```

Expected: output contains govips only.

- [ ] Build, test, inspect native linkage:

```bash
go test ./...
go build -trimpath -o /tmp/compy-govips .
ldd /tmp/compy-govips | rg 'vips|jpeg|webp|heif'
```

Expected: tests/build pass; binary links libvips and installed codecs.

- [ ] Commit:

```bash
git add go.mod go.sum
git commit -m "build: remove legacy image dependencies"
```

### Task 8: Document govips configuration

**Files:** Modify `README.md`.

**Interfaces:** Documents libvips prerequisites, `-image-config`, ordered negotiation, passthrough, and native govips parameter names.

- [ ] Replace legacy image feature/install text: Debian builds need `libvips-dev`; runtime needs libvips with every configured codec; `pkg-config --modversion vips` verifies discovery.

- [ ] Include the approved default JSON verbatim and this invocation:

```ShellSession
$ compy -image-config /etc/compy/images.json
```

State that unknown/unavailable fields stop startup, candidates are used only when smaller, and semantic properties are preserved or passed through.

- [ ] Verify and commit:

```bash
git diff --check README.md
go test ./...
git add README.md
git commit -m "docs: explain govips image configuration"
```

### Task 9: Verify, deploy, and publish

**Files:** Operationally modify `/etc/systemd/system/compy.service`; replace `/usr/local/bin/compy`; preserve `/usr/local/bin/compy.pre-govips`.

**Interfaces:** Produces an active govips-backed service on `157.180.114.219:8443` with existing mTLS credentials.

- [ ] Run final gates:

```bash
go mod verify
go test -race ./...
go vet ./...
go build -trimpath -o /tmp/compy-govips .
git diff --check
```

Expected: verification, race suite, and build pass. New vet findings block deployment; separately record the pre-existing `ResponseWriter.ReadFrom` and unkeyed `Zip` warnings if still present.

- [ ] Verify codecs, mTLS, and current service:

```bash
vips --vips-config | rg 'JPEG|PNG|WebP|HEIF|GIF'
go test . -run TestMutualTLS -v
systemctl is-active compy
systemctl is-enabled compy
```

- [ ] Add exactly these conservative resource limits under `[Service]`, then validate. `VIPS_DISC_THRESHOLD` must be present before Compy starts because loading image configuration initializes libvips.

```ini
Environment=MALLOC_ARENA_MAX=2
Environment=VIPS_DISC_THRESHOLD=67108864
```

```bash
systemd-analyze verify /etc/systemd/system/compy.service
systemctl daemon-reload
```

- [ ] Install atomically and restart:

```bash
install -m 0755 /usr/local/bin/compy /usr/local/bin/compy.pre-govips
install -m 0755 /tmp/compy-govips /usr/local/bin/compy.new
mv /usr/local/bin/compy.new /usr/local/bin/compy
systemctl restart compy
systemctl is-active compy
ss -ltnp 'sport = :8443'
journalctl -u compy -n 50 --no-pager
```

Expected: active/enabled TCP 8443 listener and no config, certificate, or partial-response errors.

- [ ] Verify missing and trusted client certificates:

```bash
curl --proxy https://157.180.114.219:8443 --proxy-cacert /etc/compy/cert.crt https://www.google.com/generate_204
curl --proxy https://157.180.114.219:8443 --proxy-cacert /etc/compy/cert.crt --proxy-cert /etc/compy/pixel-client.crt --proxy-key /etc/compy/pixel-client.key --cacert /etc/compy/mitm-ca.crt -I https://www.google.com/generate_204
```

Expected: first fails its proxy TLS handshake; second returns HTTP 204.

- [ ] Fetch a known JPEG through the authenticated proxy with `Accept: image/avif,image/webp,image/jpeg`; require the first compatible configured media type and fewer bytes. Browse through Exclave on the Pixel and confirm successful image logs and nonzero downlink traffic.

- [ ] On any live failure, roll back:

```bash
install -m 0755 /usr/local/bin/compy.pre-govips /usr/local/bin/compy
systemctl restart compy
systemctl is-active compy
```

- [ ] Push and verify:

```bash
git pull --rebase
bd sync
git push -u origin modernize-govips-images
git status --short --branch
```

Expected: push succeeds, remote tracking is current, and worktree is clean.
