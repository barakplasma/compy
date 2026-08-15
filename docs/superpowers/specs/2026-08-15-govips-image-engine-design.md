# Govips image engine for Compy

## Goal

Replace all of Compy's existing JPEG, PNG, GIF, and WebP implementations with one govips-backed image engine. Preserve transparent forward-proxy behavior and mTLS while selecting the first client-supported output format in a user-configured order.

This specification supersedes the image-transcoding portions of `2026-08-15-dependencies-and-compression-design.md`. Dependency modernization, mTLS reliability, statistics, and documentation improvements remain valid work.

## Architecture

Compy keeps responsibility for TLS, mTLS authentication, HTTPS interception, request forwarding, response accounting, and content negotiation. A single `ImageTranscoder` replaces the current format-specific transcoders and delegates decoding and encoding exclusively to `github.com/davidbyttow/govips/v2/vips` and the system libvips installation.

Govips starts once during process initialization and shuts down during orderly process termination. Image configuration is parsed and fully validated before Compy begins listening. Configuration reload is out of scope.

## Configuration

The `-image-config` flag accepts a JSON file. If omitted, Compy uses an embedded default equivalent to:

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

`formats` is an ordered preference list. Format names are case-insensitive in input and normalized to lowercase. Duplicates, unknown formats, empty lists, invalid limits, unknown parameter names, and values that cannot be converted without loss to their govips field types are startup errors.

The parameter binder uses reflection against the exported fields of the relevant govips export-parameter structure. Parameter names match govips field names exactly. Updating govips and rebuilding Compy therefore exposes newly added fields without a Compy mapping change. Entirely new output formats still require Compy code because govips provides format-specific export entry points.

The existing `-jpeg`, `-gif`, and `-png` image controls are removed rather than maintained as a second configuration system. Compression, minification, listener, certificate, mTLS, and MitM flags remain unchanged.

## Format selection

For each eligible response, Compy walks the configured order and selects the first format that satisfies all of these conditions:

1. The client accepts its media type according to the HTTP `Accept` header, including wildcards and quality values.
2. The installed libvips build has the required loader and saver.
3. The output can preserve the source's animation and transparency.

An explicit `q=0` excludes a media type. When `Accept` is absent, Compy treats all image formats as acceptable, consistent with HTTP wildcard behavior.

Compy encodes only the selected candidate. It does not encode every supported format or predict which candidate would be smallest. This bounds CPU cost and gives configuration order complete control.

## Data flow

The image transcoder applies to image media types supported by the installed libvips build, including the current `image/jpeg`, `image/jpg`, `image/png`, `image/gif`, and `image/webp` registrations. AVIF/HEIF input is also eligible when the installed loader supports it.

For an eligible response:

1. Acquire the image-concurrency semaphore.
2. Read the compressed input through a strict `max_input_bytes` boundary.
3. If the boundary is exceeded, write the buffered prefix and stream the remainder unchanged without decoding.
4. Load the bounded input using govips and reject images whose width multiplied by height exceeds `max_pixels`. Multi-page images use the total decoded pixel count across all pages.
5. Inspect page count, alpha, and source type.
6. Select the first compatible accepted output format.
7. Export one candidate with the configuration bound to the corresponding govips parameter structure.
8. Send the candidate only if its byte length is strictly smaller than the original.
9. Otherwise send the original bytes and original media type unchanged.

Transformed responses set the selected media type and remove stale `Content-Length`, validators, and content-encoding metadata that describe the upstream representation. Passthrough responses preserve the upstream representation and headers. Existing response byte counters measure the original bytes read and final bytes written.

## Semantic preservation

Compy must not silently remove animation, alpha transparency, or page frames. A configured format that cannot preserve those properties is skipped. If no accepted configured format preserves the source semantics, the original passes through.

Metadata preservation is controlled only through govips export parameters. Compy does not add separate metadata policy flags.

## Failure handling and resource safety

Image optimization is best-effort. Read, decode, inspection, selection, or export errors return the complete original response whenever the upstream body was read successfully. A client receives neither a partial candidate nor an image-processing error page.

The following fail before the listener starts: malformed JSON, invalid formats or limits, parameter-binding errors, and configured formats whose saver is unavailable in the installed libvips build.

`max_input_bytes`, `max_pixels`, and `max_concurrency` are mandatory positive values. Arithmetic used for decoded-pixel limits must be overflow-safe. Govips' pipe-read and decoded-image resource controls are set consistently with the Compy limits. Candidate output is buffered because Compy must compare it with the original before committing response headers or bytes.

## Dependencies and deployment

Remove direct dependencies on `github.com/pixiv/go-libjpeg` and `github.com/chai2010/webp`. Add govips and dynamically link the production binary to system libvips and its enabled codecs. The host installation must provide JPEG, PNG, GIF, WebP, and AVIF loaders/savers required by the embedded default configuration.

The service continues to run as the existing systemd unit on public TCP 8443 with the existing listener certificate, client CA, MitM CA, and mTLS client behavior. Set `MALLOC_ARENA_MAX=2` in the service environment to limit GLib allocator fragmentation, as recommended by govips.

The existing binary remains available for atomic rollback until the new binary passes complete tests and live authenticated browsing.

## Testing

Automated tests cover:

- Strict JSON parsing and validation of formats, limits, duplicates, unknown fields, and parameter types.
- Reflection binding for every configured format and a synthetic newly exported field to prove the binder is mapping-free.
- `Accept` negotiation with exact types, wildcards, quality ordering, and `q=0` exclusions.
- Ordered selection among AVIF, WebP, JPEG, PNG, and GIF.
- JPEG/JPG, PNG, GIF, WebP, and AVIF inputs when supported by the test libvips build.
- Preservation of alpha transparency, animations, and multiple pages.
- Candidate selection only when strictly smaller.
- Byte-identical passthrough for malformed, oversized, over-pixel-limit, unsupported, failed, and unprofitable inputs.
- Concurrency never exceeding `max_concurrency`.
- Correct transformed and passthrough response headers and byte counters.
- Existing authentication, HTTPS interception, and trusted/missing/untrusted mTLS cases.
- Race-enabled full test suite and a production build linked against libvips.

Live verification requires a rejected connection without a client certificate, a successful proxied HTTPS request with the Pixel certificate, successful Android browsing, and logs showing image transformations without partial-response errors.

## Out of scope

- An imgproxy service or URL rewriting.
- Resizing, cropping, sharpening, watermarks, or viewport-aware transformations.
- Encoding every accepted format and choosing the smallest.
- Runtime configuration reload.
- Maintaining the removed format-specific image libraries or legacy image flags.
