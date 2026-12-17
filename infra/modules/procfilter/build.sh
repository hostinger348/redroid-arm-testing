#!/usr/bin/env bash
# Builds the Zygisk procfilter module for arm64.
#
# Usage: build.sh [--ndk DIR] [--out FILE]
# ShadowHook is fetched at the pinned release, built as a static library and
# linked into the module; nothing is written outside the module directory.
set -euo pipefail

HERE="$(cd "$(dirname "$0")" && pwd)"
NDK="${ANDROID_NDK_ROOT:-${ANDROID_NDK:-}}"
OUT="${HERE}/zygisk/arm64-v8a.so"
SHADOWHOOK_TAG="v2.0.1"

while [[ $# -gt 0 ]]; do
  case "$1" in
    --ndk) NDK="${2:?--ndk needs a directory}"; shift 2 ;;
    --out) OUT="${2:?--out needs a file}"; shift 2 ;;
    -h|--help) sed -n '2,7p' "$0" | sed 's/^# \{0,1\}//'; exit 0 ;;
    *) echo "unknown argument: $1" >&2; exit 2 ;;
  esac
done

[[ -n "$NDK" ]] || { echo "error: set ANDROID_NDK_ROOT or pass --ndk" >&2; exit 1; }
[[ -d "$NDK" ]] || { echo "error: NDK not found: $NDK" >&2; exit 1; }
command -v cmake >/dev/null || { echo "error: cmake is required" >&2; exit 1; }
command -v git >/dev/null || { echo "error: git is required" >&2; exit 1; }

HOST_TAG="linux-x86_64"
CLANGXX="${NDK}/toolchains/llvm/prebuilt/${HOST_TAG}/bin/clang++"
SYSROOT="${NDK}/toolchains/llvm/prebuilt/${HOST_TAG}/sysroot"
[[ -x "$CLANGXX" ]] || { echo "error: clang++ not found under $NDK" >&2; exit 1; }

WORK="$(mktemp -d)"
trap 'rm -rf "$WORK"' EXIT

echo "== fetching ShadowHook ${SHADOWHOOK_TAG}"
git clone --quiet --depth 1 --branch "$SHADOWHOOK_TAG" \
  https://github.com/bytedance/android-inline-hook "$WORK/shadowhook"
SHADOWHOOK_SRC="$WORK/shadowhook/shadowhook/src/main/cpp"

# The upstream CMake always builds a shared library. The module links the hook
# engine directly, so the same sources are built as a static archive here.
python3 - "$SHADOWHOOK_SRC/CMakeLists.txt" <<'PY'
import sys

path = sys.argv[1]
with open(path, "r", encoding="utf-8") as handle:
    text = handle.read()
old = "add_library(${TARGET} SHARED ${SRC})"
new = "add_library(${TARGET} STATIC ${SRC})"
if old not in text:
    raise SystemExit("ShadowHook CMake pattern not found")
text = text.replace(old, new, 1)
# Upstream compiles with -Weverything -Werror, which newer clang releases
# reject on warning-only diagnostics (unsafe-buffer-usage, C99 declarations).
text = text.replace("-Weverything -Werror", "-Wno-everything")
with open(path, "w", encoding="utf-8") as handle:
    handle.write(text)
PY

# Redroid's linker is stripped of the soinfo::call_constructors/call_destructors
# debug symbols ShadowHook's linker module expects, so its init fails with
# SHADOWHOOK_ERRNO_INIT_LINKER (12) before any hook is installed. The linker
# module only monitors dlopen; direct libc symbol hooks do not need it, so
# ignore that init result instead of aborting.
python3 - "$SHADOWHOOK_SRC/shadowhook.c" <<'PY'
import sys

path = sys.argv[1]
with open(path, "r", encoding="utf-8") as handle:
    text = handle.read()
old = ("if (__predict_false(0 != sh_linker_init())) "
       "GOTO_END(SHADOWHOOK_ERRNO_INIT_LINKER);")
new = "sh_linker_init();"
if old not in text:
    raise SystemExit("ShadowHook linker init pattern not found")
text = text.replace(old, new, 1)
with open(path, "w", encoding="utf-8") as handle:
    handle.write(text)
PY

echo "== building libshadowhook.a"
cmake -S "$SHADOWHOOK_SRC" -B "$WORK/build" \
  -DCMAKE_TOOLCHAIN_FILE="${NDK}/build/cmake/android.toolchain.cmake" \
  -DANDROID_ABI=arm64-v8a \
  -DANDROID_PLATFORM=android-26 \
  -DCMAKE_BUILD_TYPE=Release >/dev/null
cmake --build "$WORK/build" --target shadowhook -j"$(nproc)" >/dev/null
SHADOWHOOK_LIB="$(find "$WORK/build" -name 'libshadowhook.a' -print -quit)"
[[ -n "$SHADOWHOOK_LIB" ]] || { echo "error: libshadowhook.a was not produced" >&2; exit 1; }

echo "== compiling procfilter"
mkdir -p "$(dirname "$OUT")"
"$CLANGXX" --target=aarch64-linux-android26 --sysroot="$SYSROOT" \
  -shared -fPIC -O2 -Wall -fno-exceptions -fno-rtti \
  -I"$HERE/src" -I"$SHADOWHOOK_SRC/include" \
  -o "$OUT" "$HERE/src/procfilter.cpp" \
  -Wl,--whole-archive "$SHADOWHOOK_LIB" -Wl,--no-whole-archive \
  -llog -ldl

file "$OUT"
echo "== done: $OUT"