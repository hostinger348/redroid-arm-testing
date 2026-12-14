#!/usr/bin/env bash
# T-055 — patch SwiftShader renderer/vendor strings in a Redroid image.
#
# Usage:
#   patch-gpu.sh --image zelodroid/redroid:14-p6 [--out zelodroid/redroid:14-p6-gpu]
#                [--renderer 'Adreno (TM) 730'] [--vendor Qualcomm] [--dry-run]
#
# The script extracts the SwiftShader/EGL/GLES libraries from a stopped
# container, rewrites the strings with patch_strings.py, writes them back and
# commits a new image. Verify with:
#   adb shell dumpsys SurfaceFlinger | grep -i GLES
set -euo pipefail

HERE="$(cd "$(dirname "$0")" && pwd)"
IMAGE=""
OUT=""
RENDERER="Adreno (TM) 730"
VENDOR="Qualcomm"
DRY_RUN=0

while [[ $# -gt 0 ]]; do
  case "$1" in
    --image) IMAGE="${2:?--image needs an image}"; shift 2 ;;
    --out) OUT="${2:?--out needs an image}"; shift 2 ;;
    --renderer) RENDERER="${2:?--renderer needs a value}"; shift 2 ;;
    --vendor) VENDOR="${2:?--vendor needs a value}"; shift 2 ;;
    --dry-run) DRY_RUN=1; shift ;;
    -h|--help) sed -n '2,12p' "$0" | sed 's/^# \{0,1\}//'; exit 0 ;;
    *) echo "unknown argument: $1" >&2; exit 2 ;;
  esac
done

[[ -n "$IMAGE" ]] || { echo "--image is required" >&2; exit 2; }
OUT="${OUT:-${IMAGE}-gpu}"
command -v docker >/dev/null || { echo "docker is required" >&2; exit 1; }
command -v python3 >/dev/null || { echo "python3 is required" >&2; exit 1; }

NAME="zelodroid-gpu-$$"
WORK="$(mktemp -d)"
cleanup() {
  docker rm -f "$NAME" >/dev/null 2>&1 || true
  rm -rf "$WORK"
}
trap cleanup EXIT

echo "== locate renderer libraries in ${IMAGE} =="
PATHS="$(docker run --rm --entrypoint /system/bin/sh "$IMAGE" -c \
  "find /system /vendor -type f \\( -iname '*swiftshader*.so' -o -iname 'libGLESv2*.so' -o -iname 'libEGL*.so' \\) 2>/dev/null" | tr -d '\r')"
if [[ -z "$PATHS" ]]; then
  echo "no SwiftShader/EGL/GLES libraries found; the image may use a different GPU stack" >&2
  exit 1
fi
printf '%s\n' "$PATHS"

docker create --name "$NAME" "$IMAGE" >/dev/null
LIB_DIR="${WORK}/libs"
mkdir -p "$LIB_DIR"

INDEX=0
declare -a LOCAL_LIBS=()
declare -a REMOTE_PATHS=()
while IFS= read -r remote; do
  [[ -n "$remote" ]] || continue
  local_file="${LIB_DIR}/${INDEX}-$(basename "$remote")"
  docker cp "${NAME}:${remote}" "$local_file"
  LOCAL_LIBS+=("$local_file")
  REMOTE_PATHS+=("$remote")
  INDEX=$((INDEX + 1))
done <<< "$PATHS"

echo "== rewrite strings =="
set +e
python_args=()
[[ "$DRY_RUN" == "1" ]] && python_args+=(--dry-run)
python3 "${HERE}/patch_strings.py" --renderer "$RENDERER" --vendor "$VENDOR" \
  "${python_args[@]}" "${LOCAL_LIBS[@]}" | tee "${WORK}/report.json"
STATUS=$?
set -e
if [[ "$STATUS" != "0" && "$DRY_RUN" != "1" ]]; then
  echo "no renderer strings were rewritten; inspect ${WORK}/report.json and the libraries" >&2
  exit 1
fi
if [[ "$DRY_RUN" == "1" ]]; then
  echo "dry run: no image committed"
  exit 0
fi

for index in "${!LOCAL_LIBS[@]}"; do
  docker cp "${LOCAL_LIBS[$index]}" "${NAME}:${REMOTE_PATHS[$index]}"
done
docker commit "$NAME" "$OUT" >/dev/null
echo "built ${OUT}"
echo "verify: adb shell dumpsys SurfaceFlinger | grep -i GLES"