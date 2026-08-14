# Compy dependency and compression modernization

## Goal

Modernize Compy's Go dependencies and capture low-risk bandwidth savings without making already-efficient responses larger or weakening the deployed mTLS behavior.

Priority order:

1. Compression and data savings
2. Security and reliability
3. Maintenance and developer experience

## Scope

### Dependency modernization

- Update all resolvable direct and transitive Go modules to current releases.
- Allow the `go` directive to increase when required by updated modules.
- Retain the existing image formats and native-library build model; replacing libjpeg or the WebP implementation is out of scope.
- Run the complete test suite and build the production binary before deployment.

### WebP recompression

- Register a transcoder for `image/webp` when image compression is enabled.
- Use the configured JPEG quality value as the WebP quality; the deployed default remains `50`.
- Buffer the original response, decode it, and produce a lossy WebP candidate.
- Send the candidate only when it is strictly smaller than the original.
- Send the original bytes unchanged when decoding or encoding fails, or when the candidate is not smaller.
- Preserve `Content-Type: image/webp`; remove stale `Content-Length` when the response is transformed.

This intentionally favors predictable savings over maximum compression. AVIF support, animation-aware WebP processing, and default HTML/CSS/JavaScript minification are out of scope.

### Small reliability improvements

- Treat `image/jpg` as an alias of `image/jpeg`.
- Make `X-Compy-Quality` request-local. It must not mutate shared encoder configuration or affect concurrent/later requests.
- Render a defined percentage for zero-byte statistics instead of `NaN%`.

### Documentation

- Replace obsolete Go installation instructions with module-aware build commands.
- Document the native `-client-ca` mTLS option and distinguish the listener certificate, client CA, and HTTPS-interception CA.

## Data flow

For a WebP response, the proxy counts and buffers the upstream bytes, attempts decode and recompression, compares byte lengths, then writes exactly one complete representation downstream. A failed or unprofitable attempt writes the original buffer. Other response types retain the existing streaming behavior.

## Error handling

WebP optimization is best-effort: optimization failures do not fail the browser request. Dependency or build failures stop deployment. The currently installed mTLS binary remains available for rollback until the replacement passes live trusted-client and missing-client-certificate checks.

## Testing

- Existing full test suite remains green.
- A compressible WebP response becomes smaller and remains decodable.
- An already-efficient WebP response never grows.
- Malformed WebP bytes pass through unchanged.
- Per-request JPEG quality overrides do not leak into later or concurrent requests.
- Both `image/jpeg` and `image/jpg` use the JPEG transcoder.
- Zero-byte statistics do not produce `NaN`.
- Existing mTLS integration test still proves trusted, missing, and untrusted client behavior.
- Production build succeeds and the installed binary passes a live proxied HTTPS request with the Pixel certificate.

## Delivery sequence

Work is split into independently verified changes of at most three files:

1. Dependency metadata update.
2. WebP smaller-only transcoder and tests.
3. JPEG alias and request-local quality fix with tests.
4. Zero-byte statistics and documentation.
5. Full verification, binary deployment, mTLS smoke tests, and push.
