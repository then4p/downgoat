# Configuration

All runtime settings can be changed live in the Web UI (**Settings**, persisted in `$DOWNGOAT_STATE_DIR/config.json`) or configured via environment variables.

## Runtime Environment Variables

| Variable | Default | Description |
| --- | --- | --- |
| `DOWNGOAT_LISTEN` | `:8080` | HTTP listen address |
| `DOWNGOAT_DOWNLOAD_DIR` | `./downloads` | Output download directory inside container/host |
| `DOWNGOAT_STATE_DIR` | `./data` | Persisted queue (`jobs.json`) and config (`config.json`) directory |
| `DOWNGOAT_RATE_LIMIT` | `0` | Global download speed limit in bytes/sec (`0` = unlimited) |
| `DOWNGOAT_MAX_DOWNLOADS` | `2` | Max concurrent downloads |
| `DOWNGOAT_MAX_ENCODES` | `1` | Max concurrent post-processing jobs |
| `DOWNGOAT_AUTO_EXTRACT` | `true` | Auto-extract `.zip` archives |
| `DOWNGOAT_DELETE_ARCHIVE` | `true` | Delete `.zip` after verified extraction |
| `DOWNGOAT_MIN_FREE_MB` | `512` | Minimum free disk safety buffer (MiB) required before download/extract/encode |
| `DOWNGOAT_AUTO_REENCODE` | `true` | Auto-analyze & re-encode videos |
| `DOWNGOAT_REENCODE_AUDIO` | `false` | Re-encode qualifying audio to Opus (`false` copies all audio verbatim for TV/Jellyfin) |
| `DOWNGOAT_KEEP_ORIGINAL` | `false` | Keep original video alongside encoded copy (`false` replaces in-place) |
| `DOWNGOAT_OUTPUT_SUFFIX` | `_encoded` | Output filename suffix used when `DOWNGOAT_KEEP_ORIGINAL=true` |
| `DOWNGOAT_VMAF_TARGET` | `93.0` | Minimum mean VMAF score required (also enforces `harmonic >= target - 1` and `p5 >= target - 5`) |
| `DOWNGOAT_VMAF_SUBSAMPLE` | `0` | Frame subsample interval for full VMAF (`0` = auto: `1` ≤60s, `5` ≤15m, `10` >15m) |
| `DOWNGOAT_QSV_INITIAL_Q` | `20` | Initial `-q:v` for `hevc_qsv -low_power 1` sample probing (range `14–34`) |
| `DOWNGOAT_QSV_PRESET` | `medium` | QSV encoder preset (`fast`, `medium`, `slow`, `slower`, `veryslow`) |
| `DOWNGOAT_MIN_SAVINGS_PCT` | `25.0` | Minimum % size reduction required to accept a video re-encode |
| `DOWNGOAT_FFMPEG_BIN` | `ffmpeg` | Path to `ffmpeg` binary |
| `DOWNGOAT_FFPROBE_BIN` | `ffprobe` | Path to `ffprobe` binary |

## Docker Compose `.env` Variables

Copy `.env.example` to `.env` to configure host-specific paths and permissions without modifying `docker-compose.yml`:

| Variable | Default | Description |
| --- | --- | --- |
| `DOWNGOAT_DOWNLOAD_HOST_DIR` | `./downloads` | Host directory mounted to `/downloads` |
| `DOWNGOAT_UID` | `1000` | Host user ID for file ownership |
| `DOWNGOAT_GID` | `1000` | Host group ID for file ownership |
| `DOWNGOAT_VIDEO_GID` | `44` | Host `video` group ID for `/dev/dri/card*` |
| `DOWNGOAT_RENDER_GID` | `993` | Host `render` group ID for `/dev/dri/renderD128` |

## CLI Reference

Run `downgoat --help` to display all flags and defaults. Common combinations:

```bash
# Re-encode a single video or top-level videos in a directory
downgoat --reencode ./movie.mkv --progress 2
downgoat --reencode ./season1/ --progress 2

# Recursively re-encode all videos in a directory tree
downgoat --reencode -r ./tv_shows/ --progress 2

# Extract a ZIP and re-encode extracted videos while keeping originals
downgoat --extract --reencode ./archive.zip --suffix _encoded --progress 2

# Extract only (with disk-space check)
downgoat --extract --delete-archive ./archive.zip --progress 2
```
