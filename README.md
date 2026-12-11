# downgoat

```text
        _))
   ____/° _)
  ' \___/ v
     | |
```

A lightweight, minimal Go download manager and video processor featuring:

- **Download queue** with concurrency control, HTTP Range resume, drag-to-reorder queue, live speed/ETA, and persistent JSON state.
- **Dynamic global rate limiting** adjustable live from the Web UI or API (`0` = unlimited).
- **Minimal embedded Web UI** with live SSE updates, Light/Dark/System themes, and per-download step toggles.
- **Automatic ZIP extraction** with Zip Slip protection and upfront filesystem free-space checks (`statfs`).
- **Intel QuickSync Low-Power + VMAF video pipeline**: probes video & audio streams, picks an optimal `hevc_qsv -low_power 1` quality setting via VMAF (with fast-scene `p5` protection and `vmaf_4k_v0.6.1` for 4K HDR10), copies audio verbatim by default for Jellyfin/TV direct-play (optional Opus re-encoding), verifies integrity + full-file VMAF + minimum size savings, and atomically swaps on success. All heavy media subprocesses run at `nice -n 15` and `ionice -c 3`.

## Quick Start

```bash
cp .env.example .env   # adjust download path and host UID/GIDs if needed
docker compose up -d --build
```

Open `http://localhost:8080`.

## Standalone CLI

Run the extraction and/or re-encoding pipeline directly on a local file or folder:

```bash
downgoat --reencode --file ./movie.mkv --progress 2
```

Run `downgoat --help` to see all CLI options (`--extract`, `--reencode`, `--copy-audio`/`--reencode-audio`, `--suffix`, `--preset`, `--vmaf-target`, `--min-savings`, etc.).

## Configuration

See [CONFIGURATION.md](CONFIGURATION.md) for all environment variables, `.env` Docker settings, and CLI flags.
