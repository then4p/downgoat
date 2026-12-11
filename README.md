# downgoat

```text
        _))
   ____/° _)
  ' \___/ v
     | |
```

A lightweight, minimal Go download manager and automatic video processor featuring:

- **Download queue** with concurrency control, HTTP Range resume, and persistent JSON state.
- **Dynamic global rate limiting** adjustable live from the Web UI or API.
- **Minimal embedded Web UI** 
- **Automatic ZIP extraction**
- **Intel QuickSync Low-Power + VMAF video pipeline**: probes video & audio streams, picks an optimal `hevc_qsv -low_power 1` quality setting via VMAF, verifies integrity + full-file VMAF, swaps on success.

## Quick Start

```bash
cp .env.example .env   # adjust download path and host UID/GIDs if needed
docker compose up -d --build
```

Open `http://localhost:8080`.

To install the standalone `downgoat` CLI, build the image and symlink (or copy) `scripts/downgoat-cli.sh` into a directory on your `PATH` (e.g. `~/.local/bin`):

```bash
docker build -t downgoat:latest .
ln -sf "$PWD/scripts/downgoat-cli.sh" ~/.local/bin/downgoat
```

## Standalone CLI

Run the extraction and/or re-encoding pipeline directly on a local file or directory (`-r` / `--recursive` for subdirectories):

```bash
downgoat --reencode ./movie.mkv --progress 2
```

Run `downgoat --help` to see all CLI options.

## Configuration

See [CONFIGURATION.md](CONFIGURATION.md) for all environment variables, `.env` Docker settings, and CLI flags.
