FROM golang:1.25-bookworm AS builder
RUN apt-get update && apt-get install -y --no-install-recommends libjpeg-dev g++ webp && rm -rf /var/lib/apt/lists/*
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=1 go build -trimpath -o /out/compy .

# Keep only the additional shared libraries required by the native binaries.
# Distroless cc provides glibc, the C++ runtime and CA certificates.
RUN set -eu; \
    mkdir -p /runtime/lib /runtime/bin; \
    cp /usr/bin/gif2webp /runtime/bin/; \
    ldd /out/compy /usr/bin/gif2webp > /tmp/compy-deps; \
    if grep -q 'not found' /tmp/compy-deps; then cat /tmp/compy-deps; exit 1; fi; \
    awk '$2 == "=>" && $3 ~ /^\// {print $3}' /tmp/compy-deps | sort -u > /tmp/compy-libs; \
    while IFS= read -r lib; do \
      case "$(basename "$lib")" in \
        libc.so.*|libm.so.*|libpthread.so.*|librt.so.*|libdl.so.*|libresolv.so.*|libstdc++.so.*|libgcc_s.so.*) continue ;; \
      esac; \
      cp -L "$lib" "/runtime/lib/$(basename "$lib")"; \
    done < /tmp/compy-libs

FROM gcr.io/distroless/cc-debian12:nonroot
COPY --from=builder /runtime/lib/ /opt/compy/lib/
COPY --from=builder /runtime/bin/gif2webp /usr/bin/gif2webp
COPY --from=builder /out/compy /usr/local/bin/compy
ENV LD_LIBRARY_PATH=/opt/compy/lib
ENV PATH=/usr/local/bin:/usr/bin
USER 65532:65532
EXPOSE 8443
ENTRYPOINT ["/usr/local/bin/compy"]
