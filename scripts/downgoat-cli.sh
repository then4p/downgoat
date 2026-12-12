#!/usr/bin/env bash
# Host CLI wrapper for downgoat (runs inside the ghcr.io/then4p/downgoat:latest Docker image with Intel QSV + libvmaf).
# Examples:
#   downgoat --reencode ./movie.mkv --progress 2
#   downgoat --reencode -r ./tv_shows/ --progress 2
#   downgoat --extract --reencode ./archive.zip --suffix _encoded
set -euo pipefail

IMAGE="${DOWNGOAT_IMAGE:-ghcr.io/then4p/downgoat:latest}"

TARGET=""
HAS_ACTION=0
ARGS=()
while [[ $# -gt 0 ]]; do
  case "$1" in
    --file|-file|-f|--path|-path|-p|--dir|-dir|-d)
      [[ $# -ge 2 ]] || { echo "error: $1 requires a path" >&2; exit 2; }
      TARGET="$2"
      shift 2
      ;;
    --file=*|-file=*|-f=*|--path=*|-path=*|-p=*|--dir=*|-dir=*|-d=*)
      TARGET="${1#*=}"
      shift
      ;;
    --encode|-encode)
      [[ $# -ge 2 ]] || { echo "error: $1 requires a path" >&2; exit 2; }
      TARGET="$2"
      HAS_ACTION=1
      ARGS+=("--reencode")
      shift 2
      ;;
    --encode=*|-encode=*)
      TARGET="${1#*=}"
      HAS_ACTION=1
      ARGS+=("--reencode")
      shift
      ;;
    --extract|-extract|--reencode|-reencode)
      HAS_ACTION=1
      ARGS+=("$1")
      shift
      ;;
    --help|-h|-help)
      exec docker run --rm "$IMAGE" --help
      ;;
    -*)
      ARGS+=("$1")
      # Check if flag takes a separate value (non-boolean flags)
      case "$1" in
        --suffix|-suffix|--vmaf-target|-vmaf-target|--min-savings|-min-savings|--preset|-preset|--progress|-progress|--listen|-listen|--downloads|-downloads|--state|-state|--rate-limit|-rate-limit|--ffmpeg|-ffmpeg|--ffprobe|-ffprobe)
          [[ $# -ge 2 ]] && { ARGS+=("$2"); shift; }
          ;;
      esac
      shift
      ;;
    *)
      if [[ -z "$TARGET" ]]; then
        TARGET="$1"
      else
        ARGS+=("$1")
      fi
      shift
      ;;
  esac
done

if [[ -z "$TARGET" ]]; then
  echo "Usage: downgoat [--extract] [--reencode] [-r] [options] <file-or-dir>" >&2
  echo "Run 'downgoat --help' for all flags." >&2
  exit 2
fi

if [[ "$HAS_ACTION" -eq 0 ]]; then
  ARGS+=("--reencode")
fi

ABS_TARGET="$(realpath -e "$TARGET")"
if [[ -d "$ABS_TARGET" ]]; then
  HOST_MOUNT="$ABS_TARGET"
  CONT_TARGET="/work"
else
  HOST_MOUNT="$(dirname "$ABS_TARGET")"
  CONT_TARGET="/work/$(basename "$ABS_TARGET")"
fi

# Preserve directory group ownership (e.g. sambashare) if writable, while keeping video/render for QSV.
UID_NUM="$(id -u)"
GID_NUM="$(stat -c %g "$HOST_MOUNT" 2>/dev/null || id -g)"
VIDEO_GID="$(getent group video | cut -d: -f3 || echo 44)"
RENDER_GID="$(getent group render | cut -d: -f3 || echo 993)"

TTY_FLAGS=()
[[ -t 1 ]] && TTY_FLAGS=(-t)

exec docker run --rm "${TTY_FLAGS[@]}" \
  --user "${UID_NUM}:${GID_NUM}" \
  --group-add "$VIDEO_GID" \
  --group-add "$RENDER_GID" \
  --device /dev/dri:/dev/dri \
  -v "${HOST_MOUNT}:/work" \
  "$IMAGE" \
  "${ARGS[@]}" --path "$CONT_TARGET"
