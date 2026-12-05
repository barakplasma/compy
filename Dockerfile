FROM golang:1.25-bookworm AS builder
RUN apt-get update && apt-get install -y --no-install-recommends libjpeg-dev g++ webp && rm -rf /var/lib/apt/lists/*
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=1 go build -trimpath -o /out/compy .

FROM debian:bookworm-slim
RUN apt-get update && apt-get install -y --no-install-recommends ca-certificates libjpeg62-turbo libstdc++6 webp && rm -rf /var/lib/apt/lists/*
COPY --from=builder /out/compy /usr/local/bin/compy
USER 65532:65532
EXPOSE 8443
ENTRYPOINT ["/usr/local/bin/compy"]
