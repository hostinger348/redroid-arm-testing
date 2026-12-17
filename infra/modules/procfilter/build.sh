#!/usr/bin/env bash
# Builds the Zygisk procfilter module for arm64.
#
# Usage: build.sh [--ndk DIR] [--out FILE]
# The Dobby inline-hook library is fetched at the pinned commit and linked
# statically; nothing is written outside the module directory.
set -euo pipefail

HERE="$(cd "$(dirname "$0")" && pwd)"
NDK="${ANDROID_NDK_ROOT:-${ANDROID_NDK:-}}"
OUT="${HERE}/zygisk/arm64-v8a.so"
DOBBY_COMMIT="5dfc8546954ce3b3198132ab13fddb89ee92cdd7"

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

echo "== fetching Dobby ${DOBBY_COMMIT:0:12}"
git clone --quiet https://github.com/jmpews/Dobby "$WORK/dobby"
git -C "$WORK/dobby" checkout --quiet "$DOBBY_COMMIT"

# Dobby's arm64 bridge uses ADRP on an inline C++ symbol that is undefined
# inside the assembly unit, which LLVM assemblers reject ("invalid symbol
# kind for ADRP relocation"). A direct BL reaches the same handler through
# the linker's PLT/veneer, so replace the ADRP/BLR sequence.
python3 - "$WORK/dobby/source/TrampolineBridge/ClosureTrampolineBridge/arm64/closure_bridge_arm64.asm" <<'PY'
import sys

path = sys.argv[1]
with open(path, "r", encoding="utf-8") as handle:
    text = handle.read()
marker = "#define TMP_REG_0 x17"
declaration = marker + "\n.globl cdecl(common_closure_bridge_handler)"
if declaration not in text:
    text = text.replace(marker, declaration, 1)
old = (
    "adrp TMP_REG_0, cdecl(common_closure_bridge_handler)@PAGE\n"
    "add TMP_REG_0, TMP_REG_0, cdecl(common_closure_bridge_handler)@PAGEOFF\n"
    "blr TMP_REG_0"
)
new = "bl cdecl(common_closure_bridge_handler)"
if new not in text:
    if old not in text:
        raise SystemExit("Dobby asm pattern not found")
    text = text.replace(old, new, 1)
with open(path, "w", encoding="utf-8") as handle:
    handle.write(text)
PY
grep -n "common_closure_bridge_handler" \
  "$WORK/dobby/source/TrampolineBridge/ClosureTrampolineBridge/arm64/closure_bridge_arm64.asm"

echo "== building libdobby.a"
cmake -S "$WORK/dobby" -B "$WORK/build" \
  -DCMAKE_TOOLCHAIN_FILE="${NDK}/build/cmake/android.toolchain.cmake" \
  -DANDROID_ABI=arm64-v8a \
  -DANDROID_PLATFORM=android-26 \
  -DCMAKE_BUILD_TYPE=Release \
  -DDOBBY_GENERATE_SHARED=OFF \
  -DDOBBY_DEBUG=OFF \
  -DDOBBY_BUILD_EXAMPLE=OFF \
  -DDOBBY_BUILD_TEST=OFF >/dev/null
cmake --build "$WORK/build" --target dobby_static -j"$(nproc)" >/dev/null
DOBBY_LIB="$(find "$WORK/build" -name 'libdobby.a' -print -quit)"
[[ -n "$DOBBY_LIB" ]] || { echo "error: libdobby.a was not produced" >&2; exit 1; }

echo "== compiling procfilter"
mkdir -p "$(dirname "$OUT")"
"$CLANGXX" --target=aarch64-linux-android26 --sysroot="$SYSROOT" \
  -shared -fPIC -O2 -Wall -fno-exceptions -fno-rtti \
  -I"$HERE/src" -I"$WORK/dobby/include" \
  -o "$OUT" "$HERE/src/procfilter.cpp" \
  -Wl,--whole-archive "$DOBBY_LIB" -Wl,--no-whole-archive \
  -static-libstdc++ -llog -ldl

file "$OUT"
echo "== done: $OUT"