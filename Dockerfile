FROM golang:1.24-bookworm AS builder

WORKDIR /src
COPY go.mod ./
COPY cmd ./cmd
COPY internal ./internal

RUN CGO_ENABLED=0 GOOS=linux GOARCH=amd64 \
    go build -trimpath -ldflags="-s -w" -o /out/downgoat ./cmd/downgoat

FROM linuxserver/ffmpeg:latest

LABEL org.opencontainers.image.source="https://github.com/then4p/downgoat" \
      org.opencontainers.image.description="Lightweight Go download manager with rate limiting, space-checked ZIP extraction, and Intel QSV low-power + VMAF video re-encoding" \
      org.opencontainers.image.licenses="MIT"

COPY --from=builder /out/downgoat /usr/local/bin/downgoat

ENV LIBVA_MESSAGING_LEVEL=0 \
    DOWNGOAT_LISTEN=:8080 \
    DOWNGOAT_DOWNLOAD_DIR=/downloads \
    DOWNGOAT_STATE_DIR=/data \
    DOWNGOAT_FFMPEG_BIN=/usr/local/bin/ffmpeg \
    DOWNGOAT_FFPROBE_BIN=/usr/local/bin/ffprobe

VOLUME ["/downloads", "/data"]
EXPOSE 8080

ENTRYPOINT ["/usr/local/bin/downgoat"]
