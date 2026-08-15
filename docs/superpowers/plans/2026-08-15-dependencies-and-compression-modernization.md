# Compy Dependency and Compression Modernization Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Update Compy's Go dependencies and add smaller-only WebP recompression while preserving the deployed mTLS behavior and fixing three small reliability issues.

**Architecture:** Keep Compy's existing content-type transcoder map and native libjpeg/WebP libraries. Add a buffered `image/webp` transcoder that commits either a strictly smaller lossy candidate or the untouched input, keep JPEG quality state immutable per request, and centralize percentage calculation so empty counters render as zero.

**Tech Stack:** Go 1.26.6 toolchain, `net/http`, `github.com/chai2010/webp`, `github.com/pixiv/go-libjpeg`, gocheck, systemd, OpenSSL/xh for live verification.

## Global Constraints

- Priority order is compression and data savings, security and reliability, then maintenance and developer experience.
- Update all resolvable direct and transitive Go modules to current releases; increase the `go` directive only when required by those modules.
- Retain the current native-library build model and existing image formats.
- The deployed JPEG/WebP quality remains `50`.
- WebP output may replace the input only when it is strictly smaller; failures and non-smaller candidates must return the original bytes unchanged.
- Do not add AVIF, animated-WebP-specific processing, or enable HTML/CSS/JavaScript minification by default.
- Preserve the existing `-client-ca` mTLS behavior and keep the installed binary available for rollback until live checks pass.
- Each implementation task changes no more than three files.

---

## File Map

- `go.mod`: supported Go language version and direct/indirect module requirements.
- `go.sum`: integrity hashes generated from the resolved module graph.
- `transcoder/webp.go`: buffered, best-effort, smaller-only WebP recompression.
- `compy.go`: content-type registration, immutable JPEG/WebP quality wiring, and safe statistics formatting.
- `compy_test.go`: HTTP-level coverage for WebP, aliases, request isolation, and statistics.
- `transcoder/jpeg.go`: request-local JPEG encoder option construction.
- `README.md`: module-aware build instructions and certificate-role/mTLS usage.

### Task 1: Modernize the Go module graph

**Files:**
- Modify: `go.mod`
- Modify: `go.sum`

**Interfaces:**
- Consumes: existing module path `github.com/barnacs/compy` and Go 1.26.6 toolchain.
- Produces: a tidy module graph usable by all later tasks without source changes.

- [ ] **Step 1: Establish the dependency-update baseline**

Run:

```bash
go test ./...
go list -m -u -mod=mod all
```

Expected: tests pass; the module listing reports available updates, including newer releases for WebP, Brotli, minify, testify, mux, and `x/net`.

- [ ] **Step 2: Resolve all direct dependencies at their current releases**

Run:

```bash
go get github.com/ahmetb/go-httpbin@latest github.com/chai2010/webp@latest github.com/miolini/datacounter@latest github.com/pixiv/go-libjpeg@latest github.com/tdewolff/minify/v2@latest gopkg.in/check.v1@latest gopkg.in/kothar/brotli-go.v0@latest
go get -u ./...
go mod tidy
```

Expected: `go.mod` and `go.sum` change; `go.mod` records any minimum Go version/toolchain required by the resolved graph, and unused indirect requirements disappear.

- [ ] **Step 3: Verify the updated graph**

Run:

```bash
go mod verify
go test ./...
go build -o /tmp/compy-dependency-check .
```

Expected: module verification succeeds, all tests pass, and `/tmp/compy-dependency-check` is produced.

- [ ] **Step 4: Review the graph for accidental dependency replacement**

Run:

```bash
git diff -- go.mod go.sum
go list -m all
```

Expected: there are no `replace` directives, the module remains `github.com/barnacs/compy`, and the native `go-libjpeg` and `chai2010/webp` implementations remain present.

- [ ] **Step 5: Commit the module update**

```bash
git add go.mod go.sum
git commit -m "build: update Go dependencies"
```

### Task 2: Add smaller-only WebP recompression

**Files:**
- Create: `transcoder/webp.go`
- Modify: `compy.go`
- Modify: `compy_test.go`

**Interfaces:**
- Consumes: `proxy.Transcoder.Transcode(*proxy.ResponseWriter, *proxy.ResponseReader, http.Header) error`, `webp.Decode(io.Reader)`, and `webp.Encode(io.Writer, image.Image, *webp.Options)`.
- Produces: `transcoder.NewWebp(quality int) *Webp`; `(*Webp).Transcode(...)` always writes a complete response and treats optimization errors as passthrough.

- [ ] **Step 1: Add HTTP-level fixtures and failing WebP tests**

Extend `CompyTest.SetUpSuite` so its upstream handler serves generated fixtures before delegating to `httpbin.GetMux()`:

```go
upstream := httpbin.GetMux()
handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
	if strings.HasPrefix(r.URL.Path, "/test/webp/") {
		w.Header().Set("Content-Type", "image/webp")
		w.Header().Set("Content-Length", strconv.Itoa(len(s.webpFixtures[r.URL.Path])))
		_, _ = w.Write(s.webpFixtures[r.URL.Path])
		return
	}
	upstream.ServeHTTP(w, r)
})
s.server = httptest.NewServer(handler)
```

Add `webpFixtures map[string][]byte` to `CompyTest`. Populate `/test/webp/compressible` with a lossless encoding of a 256x256 patterned RGBA image, `/test/webp/efficient` with a lossy quality-50 encoding of a 1x1 image, and `/test/webp/malformed` with `[]byte("not webp")`. Add these assertions:

```go
func (s *CompyTest) TestWebpCompressesOnlyWhenSmaller(c *C) {
	original := s.webpFixtures["/test/webp/compressible"]
	resp, err := s.client.Get(s.server.URL + "/test/webp/compressible")
	c.Assert(err, IsNil)
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	c.Assert(err, IsNil)
	c.Assert(resp.Header.Get("Content-Type"), Equals, "image/webp")
	c.Assert(len(body) < len(original), Equals, true)
	_, err = webp.Decode(bytes.NewReader(body))
	c.Assert(err, IsNil)
}

func (s *CompyTest) TestWebpNeverGrowsOrBreaksInput(c *C) {
	for _, path := range []string{"/test/webp/efficient", "/test/webp/malformed"} {
		resp, err := s.client.Get(s.server.URL + path)
		c.Assert(err, IsNil)
		body, err := io.ReadAll(resp.Body)
		resp.Body.Close()
		c.Assert(err, IsNil)
		c.Assert(body, DeepEquals, s.webpFixtures[path])
		c.Assert(resp.Header.Get("Content-Type"), Equals, "image/webp")
	}
}
```

- [ ] **Step 2: Run the focused tests and verify they fail**

Run:

```bash
go test . -check.f 'TestWebp(CompressesOnlyWhenSmaller|NeverGrowsOrBreaksInput)'
```

Expected: FAIL because `image/webp` has no registered transcoder and the compressible fixture is returned unchanged.

- [ ] **Step 3: Implement the buffered WebP transcoder**

Create `transcoder/webp.go`:

```go
package transcoder

import (
	"bytes"
	"io"
	"net/http"

	"github.com/barnacs/compy/proxy"
	"github.com/chai2010/webp"
)

type Webp struct {
	quality float32
}

func NewWebp(quality int) *Webp {
	return &Webp{quality: float32(quality)}
}

func (t *Webp) Transcode(w *proxy.ResponseWriter, r *proxy.ResponseReader, _ http.Header) error {
	original, err := io.ReadAll(r)
	if err != nil {
		return err
	}

	img, err := webp.Decode(bytes.NewReader(original))
	if err != nil {
		_, err = w.Write(original)
		return err
	}

	var candidate bytes.Buffer
	err = webp.Encode(&candidate, img, &webp.Options{Lossless: false, Quality: t.quality})
	if err != nil || candidate.Len() >= len(original) {
		_, writeErr := w.Write(original)
		return writeErr
	}

	w.Header().Set("Content-Type", "image/webp")
	_, err = w.Write(candidate.Bytes())
	return err
}
```

In `compy.go`, register the transcoder beside JPEG so `-jpeg=0` disables both lossy image recompressors:

```go
if *jpeg != 0 {
	p.AddTranscoder("image/jpeg", tc.NewJpeg(*jpeg))
	p.AddTranscoder("image/webp", tc.NewWebp(*jpeg))
}
```

- [ ] **Step 4: Format and run focused tests**

Run:

```bash
gofmt -w compy.go compy_test.go transcoder/webp.go
go test . -check.f 'TestWebp(CompressesOnlyWhenSmaller|NeverGrowsOrBreaksInput)'
```

Expected: PASS; the compressible response is smaller and decodable, while efficient and malformed inputs are byte-identical.

- [ ] **Step 5: Run the package tests under the race detector**

Run:

```bash
go test -race ./...
```

Expected: PASS with no data-race report.

- [ ] **Step 6: Commit WebP recompression**

```bash
git add transcoder/webp.go compy.go compy_test.go
git commit -m "feat: recompress WebP only when smaller"
```

### Task 3: Isolate JPEG quality and support `image/jpg`

**Files:**
- Modify: `transcoder/jpeg.go`
- Modify: `compy.go`
- Modify: `compy_test.go`

**Interfaces:**
- Consumes: `NewJpeg(quality int) *Jpeg`, `X-Compy-Quality`, and `Proxy.AddTranscoder(contentType string, transcoder proxy.Transcoder)`.
- Produces: request-local `jpeg.EncoderOptions` values; identical transcoder behavior for `image/jpeg` and `image/jpg`.

- [ ] **Step 1: Write failing request-isolation and alias tests**

Add a helper in `compy_test.go` that fetches a JPEG and returns its bytes:

```go
func (s *CompyTest) getJpeg(c *C, contentType, quality string) []byte {
	req, err := http.NewRequest("GET", s.server.URL+"/test/jpeg/"+url.PathEscape(contentType), nil)
	c.Assert(err, IsNil)
	if quality != "" {
		req.Header.Set("X-Compy-Quality", quality)
	}
	resp, err := s.client.Do(req)
	c.Assert(err, IsNil)
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	c.Assert(err, IsNil)
	return body
}
```

Serve `/test/jpeg/image%2Fjpeg` and `/test/jpeg/image%2Fjpg` from the upstream fixture handler with the same generated JPEG body and the decoded content type. Then add:

```go
func (s *CompyTest) TestJpegQualityIsRequestLocal(c *C) {
	baseline := s.getJpeg(c, "image/jpeg", "")
	_ = s.getJpeg(c, "image/jpeg", "10")
	afterOverride := s.getJpeg(c, "image/jpeg", "")
	c.Assert(afterOverride, DeepEquals, baseline)
}

func (s *CompyTest) TestJpgAliasUsesJpegTranscoder(c *C) {
	jpegBody := s.getJpeg(c, "image/jpeg", "10")
	jpgBody := s.getJpeg(c, "image/jpg", "10")
	c.Assert(jpgBody, DeepEquals, jpegBody)
}
```

- [ ] **Step 2: Verify both tests fail for the intended reasons**

Run:

```bash
go test . -check.f 'Test(JpegQualityIsRequestLocal|JpgAliasUsesJpegTranscoder)'
```

Expected: FAIL because the quality override mutates `t.encOptions`, and `image/jpg` bypasses JPEG transcoding.

- [ ] **Step 3: Copy JPEG encoder options per request**

Replace the shared pointer mutation in `transcoder/jpeg.go` with a value copy:

```go
encOptions := *t.encOptions
qualityString := headers.Get("X-Compy-Quality")
if qualityString != "" {
	quality, err := strconv.Atoi(qualityString)
	if err != nil {
		return err
	}
	encOptions.Quality = quality
}
```

Pass `&encOptions` to `jpeg.Encode` and read `encOptions.Quality` for WebP conversion. The `Jpeg` instance remains immutable after construction.

- [ ] **Step 4: Register the JPEG alias**

Use one shared transcoder instance in `compy.go`:

```go
if *jpeg != 0 {
	jpegTranscoder := tc.NewJpeg(*jpeg)
	p.AddTranscoder("image/jpeg", jpegTranscoder)
	p.AddTranscoder("image/jpg", jpegTranscoder)
	p.AddTranscoder("image/webp", tc.NewWebp(*jpeg))
}
```

- [ ] **Step 5: Format and verify isolation, aliasing, and concurrency**

Run:

```bash
gofmt -w compy.go compy_test.go transcoder/jpeg.go
go test . -check.f 'Test(JpegQuality|JpgAlias)'
go test -race ./...
```

Expected: all selected and full tests pass; the race detector reports no shared encoder-option mutation.

- [ ] **Step 6: Commit JPEG reliability fixes**

```bash
git add transcoder/jpeg.go compy.go compy_test.go
git commit -m "fix: isolate JPEG quality and support image jpg"
```

### Task 4: Make empty statistics defined and document modern secure usage

**Files:**
- Modify: `compy.go`
- Modify: `compy_test.go`
- Modify: `README.md`

**Interfaces:**
- Consumes: proxy byte counters and existing flags `-cert`, `-key`, `-client-ca`, `-ca`, and `-cakey`.
- Produces: `compressionPercentage(read, written uint64) float64`, returning `0` when `read == 0`; module-aware installation and certificate-role documentation.

- [ ] **Step 1: Write the failing zero-byte percentage test**

Add to `compy_test.go`:

```go
func (s *CompyTest) TestCompressionPercentageWithNoInput(c *C) {
	c.Assert(compressionPercentage(0, 0), Equals, float64(0))
	c.Assert(compressionPercentage(200, 50), Equals, float64(25))
}
```

- [ ] **Step 2: Run the focused test and verify it fails**

Run:

```bash
go test . -check.f TestCompressionPercentageWithNoInput
```

Expected: build FAIL with `undefined: compressionPercentage`.

- [ ] **Step 3: Add and use the safe percentage helper**

Add to `compy.go`:

```go
func compressionPercentage(read, written uint64) float64 {
	if read == 0 {
		return 0
	}
	return float64(written) / float64(read) * 100
}
```

Replace all three inline divisions used by the per-response log, shutdown log, and local status page with `compressionPercentage(read, written)`.

- [ ] **Step 4: Replace obsolete installation instructions**

Replace the `go get`/GOPATH block in `README.md` with:

````markdown
Clone the repository and build it in module mode:

```ShellSession
$ git clone https://github.com/barnacs/compy.git
$ cd compy
$ go build -o compy .
````
```

Keep the native package prerequisites immediately above this block.

- [ ] **Step 5: Document mTLS certificate roles and command**

Add after the HTTPS listener example:

````markdown
To require a trusted client certificate, pass the CA that issued client certificates with `-client-ca`:

```ShellSession
$ compy -cert server.crt -key server.key -client-ca client-ca.crt
````

These files have separate roles:

- `-cert` and `-key` identify the Compy TLS listener to the proxy client.
- `-client-ca` authenticates client certificates presented to that listener.
- `-ca` and `-cakey` sign certificates used only for HTTPS interception (MitM).

For an encrypted, mutually authenticated proxy that also compresses HTTPS traffic, configure all three certificate roles:

```ShellSession
$ compy -cert server.crt -key server.key -client-ca client-ca.crt -ca mitm-ca.crt -cakey mitm-ca.key
```
```

- [ ] **Step 6: Verify formatting, statistics, docs, and full tests**

Run:

```bash
gofmt -w compy.go compy_test.go
go test . -check.f TestCompressionPercentageWithNoInput
go test ./...
git diff --check
```

Expected: tests pass, zero counters produce `0.0%`, and the diff contains no whitespace errors.

- [ ] **Step 7: Commit statistics and documentation**

```bash
git add compy.go compy_test.go README.md
git commit -m "docs: clarify mTLS and modernize setup"
```

### Task 5: Verify, deploy safely, and publish

**Files:**
- No repository files changed.
- Replace after verification: `/usr/local/bin/compy`
- Preserve for rollback: `/usr/local/bin/compy.pre-modernization`

**Interfaces:**
- Consumes: completed source tree, `/etc/systemd/system/compy.service`, certificates under `/etc/compy`, and listener `157.180.114.219:8443`.
- Produces: verified production binary, healthy `compy.service`, live mTLS proxy response, and pushed branch.

- [ ] **Step 1: Run all repository quality gates**

Run:

```bash
go mod verify
go test -race ./...
go vet ./...
go build -trimpath -o /tmp/compy-modernized .
git diff --check
```

Expected: module verification, race tests, and build pass. `go vet` may report only the already-recorded `ResponseWriter.ReadFrom` signature and unkeyed `Zip` literal warnings; any new warning blocks deployment.

- [ ] **Step 2: Verify mTLS behavior before deployment**

Run:

```bash
go test . -run TestMutualTLS -v
systemctl is-active compy
systemctl is-enabled compy
```

Expected: the integration test proves trusted clients succeed and missing/untrusted certificates fail; the current service is active and enabled.

- [ ] **Step 3: Preserve the current binary and install the candidate atomically**

Run:

```bash
install -m 0755 /usr/local/bin/compy /usr/local/bin/compy.pre-modernization
install -m 0755 /tmp/compy-modernized /usr/local/bin/compy.new
mv /usr/local/bin/compy.new /usr/local/bin/compy
systemctl restart compy
```

Expected: installation succeeds without altering the service unit or certificate files.

- [ ] **Step 4: Check service health and listener state**

Run:

```bash
systemctl is-active compy
systemctl is-enabled compy
ss -ltnp 'sport = :8443'
journalctl -u compy -n 30 --no-pager
```

Expected: service is active/enabled, Compy listens on TCP 8443, and logs contain no startup or certificate errors.

- [ ] **Step 5: Exercise live rejection and trusted-client proxying**

Run the no-certificate check:

```bash
curl --proxy https://157.180.114.219:8443 --proxy-cacert /etc/compy/cert.crt https://www.google.com/generate_204
```

Expected: TLS handshake fails because no client certificate was supplied. Then run a trusted request using the Pixel client certificate and key paths already present under `/etc/compy`:

```bash
curl --proxy https://157.180.114.219:8443 --proxy-cacert /etc/compy/cert.crt --proxy-cert /etc/compy/pixel-client.crt --proxy-key /etc/compy/pixel-client.key --cacert /etc/compy/mitm-ca.crt -I https://www.google.com/generate_204
```

Expected: the first command fails its proxy TLS handshake because no client certificate was supplied; the second returns HTTP 204 through the authenticated proxy.

- [ ] **Step 6: Roll back immediately if live verification fails**

Run only on failure:

```bash
install -m 0755 /usr/local/bin/compy.pre-modernization /usr/local/bin/compy
systemctl restart compy
systemctl is-active compy
```

Expected: the previously working mTLS binary is restored and active. Diagnose the candidate separately before another deployment attempt.

- [ ] **Step 7: Push and verify repository state**

Run:

```bash
git pull --rebase
bd sync
git push -u origin modernize-dependencies-webp
git status --short --branch
```

Expected: push succeeds and status reports the branch is up to date with `origin/modernize-dependencies-webp` with no uncommitted changes.
