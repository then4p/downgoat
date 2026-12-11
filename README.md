# downgoat

```text
        _))
   ____/° _)
  ' \___/ v
     | |
```

A lightweight, minimal Go download manager inspired by pyLoad-ng, featuring:

- **Download queue** with concurrency control, HTTP Range resume, live speed/ETA tracking, and persistent JSON state.
- **Dynamic global rate limiting** adjustable on the fly from the Web UI or REST API (`0` = unlimited).
- **Minimal embedded Web UI** with live Server-Sent Events (SSE) updates and expandable stream/log inspection.
- **Automatic ZIP extraction** with Zip Slip protection and upfront filesystem free-space checks (`statfs`).
- **Smart Video & Audio Post-Processing**:
  - Probes both video and audio streams via `ffprobe`.
  - Evaluates video streams for **Intel QuickSync Low-Power HEVC** (`hevc_qsv -low_power 1`) using representative clip probing and **VMAF** (`libvmaf`) to choose a quality level that stays visually indistinguishable (default VMAF >= 93.0) while meaningfully reducing file size.
  - Detects truly interlaced video (`field_order` + `idet`) and applies adaptive `bwdif` only when genuinely interlaced.
  - Inspects every audio stream individually and converts lossless or high-bitrate legacy tracks (PCM, FLAC, AC3, DTS, MP3, etc.) to `libopus` at channel-appropriate bitrates (with automatic channel-layout normalization e.g. `5.1(side)` -> `5.1`), while stream-copying already-efficient tracks.
  - Runs structural integrity verification (video packet count, duration tolerance, audio/subtitle stream counts) and full-file VMAF verification before atomically replacing the file.

## Quick Start (Docker with Intel QSV + libvmaf)

```bash
docker compose up -d --build
```

Open `http://localhost:8080`.

## Standalone CLI Re-Encoding

You can run the full probe → QSV/VMAF search → encode → verify → in-place replace pipeline directly on a single video file or recursively on a folder:

```bash
# Re-encode and replace in-place (defaults: medium preset, copy audio, VMAF >= 93, >= 25% savings)
downgoat --reencode --file ./movie.mkv
downgoat --reencode --file ./season_folder/

# Toggle each step explicitly (extract only, or extract + re-encode + audio copy/Opus)
downgoat --file ./archive.zip --extract --delete-archive
downgoat --file ./archive.zip --extract --reencode --copy-audio --progress 2
downgoat --file ./archive.zip --extract --reencode --reencode-audio --progress 2

# Keep original and write <name>_encoded.mkv side-by-side to inspect quality
downgoat --reencode --file ./movie.mkv --suffix _encoded

# Compact single-line in-place progress bar with (1/3) step indicator & live step ETA
downgoat --reencode --file ./movie.mkv --progress 2

# Optional overrides
downgoat --reencode --file ./movie.mkv --vmaf-target 94 --min-savings 20 --preset slow --reencode-audio
```

## Configuration

All settings can be changed live in the Web UI (persisted in `$DOWNGOAT_STATE_DIR/config.json`) or set via environment variables:

| Variable | Default | Description |
| --- | --- | --- |
| `DOWNGOAT_LISTEN` | `:8080` | HTTP listen address |
| `DOWNGOAT_DOWNLOAD_DIR` | `./downloads` | Output download directory |
| `DOWNGOAT_STATE_DIR` | `./data` | Persisted queue & config directory |
| `DOWNGOAT_RATE_LIMIT` | `0` | Global download speed limit in bytes/sec (`0` = unlimited) |
| `DOWNGOAT_MAX_DOWNLOADS` | `2` | Max concurrent downloads |
| `DOWNGOAT_MAX_ENCODES` | `1` | Max concurrent post-processing jobs |
| `DOWNGOAT_AUTO_EXTRACT` | `true` | Auto-extract `.zip` archives |
| `DOWNGOAT_DELETE_ARCHIVE` | `true` | Delete `.zip` after verified extraction |
| `DOWNGOAT_MIN_FREE_MB` | `512` | Minimum free disk safety buffer (MiB) |
| `DOWNGOAT_AUTO_REENCODE` | `true` | Auto-analyze & re-encode videos |
| `DOWNGOAT_REENCODE_AUDIO` | `false` | Re-encode audio to Opus (`false` copies all audio verbatim for TV/Jellyfin) |
| `DOWNGOAT_VMAF_TARGET` | `93.0` | Minimum mean VMAF score required to accept video encode |
| `DOWNGOAT_QSV_INITIAL_Q` | `20` | Initial `-q:v` for `hevc_qsv -low_power 1` |
| `DOWNGOAT_QSV_PRESET` | `medium` | QSV encoder preset (`medium` balances speed and quality) |
| `DOWNGOAT_MIN_SAVINGS_PCT` | `25.0` | Minimum % size reduction required to replace original |
