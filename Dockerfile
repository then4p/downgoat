ARG MAKEMKV_VERSION=2.1.0

FROM golang:1.24-bookworm AS go-builder

WORKDIR /src
COPY go.mod ./
COPY cmd ./cmd
COPY internal ./internal

RUN CGO_ENABLED=0 GOOS=linux GOARCH=amd64 \
    go build -trimpath -ldflags="-s -w" -o /out/downgoat ./cmd/downgoat

FROM linuxserver/ffmpeg:latest AS makemkv-builder

ARG MAKEMKV_VERSION
ENV DEBIAN_FRONTEND=noninteractive

RUN apt-get update && apt-get install -y --no-install-recommends \
      build-essential \
      ca-certificates \
      curl \
      libavcodec-dev \
      libc6-dev \
      libexpat1-dev \
      libssl-dev \
      pkg-config \
      zlib1g-dev \
    && rm -rf /var/lib/apt/lists/*

WORKDIR /tmp/makemkv
RUN set -eux; \
    download_pkg() { \
      pkg="$1"; \
      curl -fsSL "https://www.makemkv.com/download/${pkg}" -o "${pkg}" \
        || curl -fsSL "https://www.makemkv.com/download/old/${pkg}" -o "${pkg}"; \
    }; \
    download_pkg "makemkv-oss-${MAKEMKV_VERSION}.tar.gz"; \
    download_pkg "makemkv-bin-${MAKEMKV_VERSION}.tar.gz"; \
    tar xzf "makemkv-oss-${MAKEMKV_VERSION}.tar.gz"; \
    tar xzf "makemkv-bin-${MAKEMKV_VERSION}.tar.gz"; \
    cd "/tmp/makemkv/makemkv-oss-${MAKEMKV_VERSION}"; \
    ac_cv_func_av_codec_iterate=yes ./configure --prefix=/usr --disable-gui; \
    make -j"$(nproc)"; \
    make DESTDIR=/makemkv-root install; \
    cd "/tmp/makemkv/makemkv-bin-${MAKEMKV_VERSION}"; \
    mkdir -p tmp && touch tmp/eula_accepted; \
    make DESTDIR=/makemkv-root PREFIX=/usr install

FROM linuxserver/ffmpeg:latest

LABEL org.opencontainers.image.source="https://github.com/then4p/downgoat" \
      org.opencontainers.image.description="Unified Go download manager, MakeMKV optical disc ripper, Intel QSV low-power + VMAF re-encoder, and Jellyfin library copier" \
      org.opencontainers.image.licenses="MIT"

ENV DEBIAN_FRONTEND=noninteractive

RUN apt-get update && apt-get install -y --no-install-recommends \
      ca-certificates \
      eject \
      libavcodec62 \
      libexpat1 \
      libssl3t64 \
      util-linux \
      zlib1g \
    && rm -rf /var/lib/apt/lists/*

COPY --from=makemkv-builder /makemkv-root/ /
COPY --from=go-builder /out/downgoat /usr/local/bin/downgoat

RUN ldconfig \
    && mv /usr/bin/makemkvcon /usr/bin/makemkvcon.bin \
    && printf '#!/bin/sh\nexec env LD_LIBRARY_PATH=/usr/lib/x86_64-linux-gnu:/usr/lib /usr/bin/makemkvcon.bin "$@"\n' > /usr/bin/makemkvcon \
    && chmod 755 /usr/bin/makemkvcon

ENV HOME=/data \
    LIBVA_MESSAGING_LEVEL=0 \
    DOWNGOAT_LISTEN=:8080 \
    DOWNGOAT_DOWNLOAD_DIR=/downloads \
    DOWNGOAT_STATE_DIR=/data \
    DOWNGOAT_DEVICE=auto \
    DOWNGOAT_FFMPEG_BIN=/usr/local/bin/ffmpeg \
    DOWNGOAT_FFPROBE_BIN=/usr/local/bin/ffprobe \
    DOWNGOAT_MAKEMKV_BIN=/usr/bin/makemkvcon \
    DOWNGOAT_EJECT_BIN=/usr/bin/eject

VOLUME ["/downloads", "/data"]
EXPOSE 8080

ENTRYPOINT ["/usr/local/bin/downgoat"]
