#!/usr/bin/env bash
# Phase 6 — build the Magisk-enabled Redroid golden image.
#
# Usage:
#   build.sh --android 14 [--tag zelodroid/redroid:14-p6] [--base-image IMAGE]
#            [--magisk-apk FILE] [--with-gapps] [--no-cache]
#
# The Magisk payload comes from the pinned APK in modules.lock.json. This script
# reproduces the bootless Redroid install used by the community redroid-script:
# native libs are staged under /system/etc/init/magisk and bootanim.rc starts
# magiskd at post-fs-data.
#
# --with-gapps bakes the pinned LiteGapps system tree into the image. This avoids
# the LiteGapps systemless limitation, which leaves GmsCore unmounted on Redroid.
set -euo pipefail

HERE="$(cd "$(dirname "$0")" && pwd)"
LOCK="${HERE}/../../modules/modules.lock.json"
ANDROID=""
TAG=""
BASE_IMAGE=""
MAGISK_APK=""
WITH_GAPPS=0
WITH_SENSORS=0
NO_CACHE=0

usage() { sed -n '2,9p' "$0" | sed 's/^# \{0,1\}//'; }

while [[ $# -gt 0 ]]; do
  case "$1" in
    --android) ANDROID="${2:?--android needs 12 or 14}"; shift 2 ;;
    --tag) TAG="${2:?--tag needs an image name}"; shift 2 ;;
    --base-image) BASE_IMAGE="${2:?--base-image needs an image}"; shift 2 ;;
    --magisk-apk) MAGISK_APK="${2:?--magisk-apk needs a file}"; shift 2 ;;
    --with-gapps) WITH_GAPPS=1; shift ;;
    --with-sensors) WITH_SENSORS=1; shift ;;
    --no-cache) NO_CACHE=1; shift ;;
    -h|--help) usage; exit 0 ;;
    *) echo "unknown argument: $1" >&2; usage >&2; exit 2 ;;
  esac
done

case "$ANDROID" in
  11) DEFAULT_BASE="redroid/redroid@sha256:f070231146ba5043bdb225a1f51c77ef0765c1157131b26cb827078bf536c922" ;;
  12) DEFAULT_BASE="redroid/redroid@sha256:d3fb6daeaed9a7c98b05d649ed925ad9c6f45f578d1fd8c386951595d53778b2" ;;
  14) DEFAULT_BASE="redroid/redroid@sha256:d9ef29d08c5e7ff6d4771a9894d4df47725d9a733dc251c47bc40782cc86359a" ;;
  *) echo "--android must be 11, 12 or 14" >&2; exit 2 ;;
esac
TAG="${TAG:-zelodroid/redroid:${ANDROID}-p6}"
BASE_IMAGE="${BASE_IMAGE:-$DEFAULT_BASE}"

command -v docker >/dev/null || { echo "docker is required" >&2; exit 1; }
command -v unzip >/dev/null || { echo "unzip is required" >&2; exit 1; }
command -v jq >/dev/null || { echo "jq is required" >&2; exit 1; }
command -v sha256sum >/dev/null || { echo "sha256sum is required" >&2; exit 1; }
if [[ "$WITH_GAPPS" == "1" ]]; then
  command -v brotli >/dev/null || { echo "brotli is required for --with-gapps" >&2; exit 1; }
fi

CACHE="${HERE}/cache"
mkdir -p "$CACHE"

if [[ -z "$MAGISK_APK" ]]; then
  MAGISK_APK="${CACHE}/Magisk-v31.1.apk"
  url="$(jq -r '.modules.magisk.url' "$LOCK")"
  sha="$(jq -r '.modules.magisk.sha256' "$LOCK")"
  if [[ ! -f "$MAGISK_APK" ]] || ! echo "${sha}  ${MAGISK_APK}" | sha256sum -c --status -; then
    echo "fetch Magisk: $url"
    curl -fL --retry 3 -o "$MAGISK_APK" "$url"
  fi
  echo "${sha}  ${MAGISK_APK}" | sha256sum -c --status - || {
    echo "Magisk SHA256 mismatch: $MAGISK_APK" >&2
    exit 1
  }
fi

BUILD_DIR="$(mktemp -d)"
trap 'rm -rf "$BUILD_DIR"' EXIT

echo "== stage Magisk payload =="
mkdir -p "${BUILD_DIR}/magisk/system/etc/init/magisk" "${BUILD_DIR}/magisk/sbin"
touch "${BUILD_DIR}/magisk/sbin/.keep"

unzip -q -o "$MAGISK_APK" 'lib/arm64-v8a/*' 'assets/*.sh' -d "${BUILD_DIR}/apk"

for lib in "${BUILD_DIR}"/apk/lib/arm64-v8a/*.so; do
  base="$(basename "$lib")"
  name="${base#lib}"
  name="${name%.so}"
  cp "$lib" "${BUILD_DIR}/magisk/system/etc/init/magisk/${name}"
done
chmod 0755 "${BUILD_DIR}"/magisk/system/etc/init/magisk/*

for script in "${BUILD_DIR}"/apk/assets/*.sh; do
  [[ -f "$script" ]] || continue
  cp "$script" "${BUILD_DIR}/magisk/system/etc/init/magisk/"
done

cp "$MAGISK_APK" "${BUILD_DIR}/magisk/system/etc/init/magisk/magisk.apk"
cp "${HERE}/Dockerfile" "${BUILD_DIR}/Dockerfile"
cp "${HERE}/bootanim.rc" "${BUILD_DIR}/bootanim.rc"

# The Redroid image has no /bin/sh, so the Dockerfile cannot run chmod/ln.
# Prepare modes and the resetprop applet copy in the build context instead.
chmod 0755 "${BUILD_DIR}"/magisk/system/etc/init/magisk/*
cp "${BUILD_DIR}/magisk/system/etc/init/magisk/magisk" \
   "${BUILD_DIR}/magisk/system/etc/init/magisk/resetprop"
chmod 0755 "${BUILD_DIR}/magisk/system/etc/init/magisk/resetprop"
chmod 0644 "${BUILD_DIR}/bootanim.rc"

# Newer ARM64 runners ship a kernel without 32-bit compat. The base image's
# 32-bit BoringSSL self-test then dies with ENOEXEC, and because its service is
# marked reboot_on_failure init shuts the container down before boot completes.
# Disable that one service in an overlay rc; the 64-bit self-test is untouched.
echo "== patch the 32-bit BoringSSL self-test =="
self_test_rc="${BUILD_DIR}/fixes/vendor/etc/init/boringssl_self_test.rc"
mkdir -p "$(dirname "$self_test_rc")"
docker pull "$BASE_IMAGE" >/dev/null
cid="$(docker create "$BASE_IMAGE")"
if docker cp "${cid}:/vendor/etc/init/boringssl_self_test.rc" "$self_test_rc" 2>/dev/null; then
  sed -i '/^service boringssl_self_test32_vendor /a\    disabled' "$self_test_rc"
  echo "patched boringssl_self_test32_vendor"
else
  # No such rc in this base: an empty overlay is a harmless no-op.
  : > "$self_test_rc"
  echo "no 32-bit self-test rc in the base"
fi
docker rm -f "$cid" >/dev/null 2>&1 || true
chmod 0644 "$self_test_rc"

# The same class of failure hits vold: a transient fstab/opendir error makes
# init reboot the whole container because the service is marked
# reboot_on_failure. Drop that flag so init restarts vold instead; the boot
# attempt then either recovers or fails on the normal 60s timeout.
echo "== drop vold reboot_on_failure =="
vold_rc="${BUILD_DIR}/fixes/system/etc/init/vold.rc"
mkdir -p "$(dirname "$vold_rc")"
cid="$(docker create "$BASE_IMAGE")"
if docker cp "${cid}:/system/etc/init/vold.rc" "$vold_rc" 2>/dev/null; then
  sed -i '/reboot_on_failure/d' "$vold_rc"
  chmod 0644 "$vold_rc"
  echo "patched vold.rc"
else
  # Never ship an empty vold.rc: losing the service definition is worse than
  # the flag. Leave the base file untouched.
  rmdir -p "$(dirname "$vold_rc")" 2>/dev/null || true
  echo "no vold.rc in the base; left untouched"
fi
docker rm -f "$cid" >/dev/null 2>&1 || true

mkdir -p "${BUILD_DIR}/gapps"
touch "${BUILD_DIR}/gapps/.keep"
if [[ "$WITH_GAPPS" == "1" ]]; then
  echo "== stage LiteGapps system tree =="
  gapps_url="$(jq -r --arg v "$ANDROID" '.modules.litegapps.assets[$v].url // empty' "$LOCK")"
  gapps_sha="$(jq -r --arg v "$ANDROID" '.modules.litegapps.assets[$v].sha256 // empty' "$LOCK")"
  [[ -n "$gapps_url" && -n "$gapps_sha" ]] || {
    echo "no LiteGapps asset pinned for Android ${ANDROID}" >&2
    exit 1
  }
  gapps_zip="${CACHE}/litegapps-${ANDROID}.zip"
  if [[ ! -f "$gapps_zip" ]] || ! echo "${gapps_sha}  ${gapps_zip}" | sha256sum -c --status -; then
    echo "fetch LiteGapps: $gapps_url"
    curl -fL --retry 3 -o "$gapps_zip" "$gapps_url"
  fi
  echo "${gapps_sha}  ${gapps_zip}" | sha256sum -c --status - || {
    echo "LiteGapps SHA256 mismatch: $gapps_zip" >&2
    exit 1
  }

  unzip -p "$gapps_zip" files/files.tar.br > "${BUILD_DIR}/litegapps.tar.br"
  brotli -d -f "${BUILD_DIR}/litegapps.tar.br" -o "${BUILD_DIR}/litegapps.tar"
  mkdir -p "${BUILD_DIR}/litegapps-extract"
  tar -xf "${BUILD_DIR}/litegapps.tar" -C "${BUILD_DIR}/litegapps-extract" arm64

  system_dir="$(find "${BUILD_DIR}/litegapps-extract/arm64" -maxdepth 2 -type d -name system | head -n1)"
  [[ -n "$system_dir" ]] || {
    echo "LiteGapps payload has no arm64 system tree" >&2
    exit 1
  }
  rm -rf "${BUILD_DIR}/gapps/system"
  cp -a "$system_dir" "${BUILD_DIR}/gapps/system"
  find "${BUILD_DIR}/gapps" -type d -exec chmod 0755 {} +
  find "${BUILD_DIR}/gapps" -type f -exec chmod 0644 {} +

  for app in system/product/priv-app/GmsCore/GmsCore.apk \
             system/product/priv-app/Phonesky/Phonesky.apk \
             system/system_ext/priv-app/GoogleServicesFramework/GoogleServicesFramework.apk; do
    [[ -f "${BUILD_DIR}/gapps/${app}" ]] || {
      echo "LiteGapps payload is missing ${app}" >&2
      exit 1
    }
  done
fi

mkdir -p "${BUILD_DIR}/sensors"
touch "${BUILD_DIR}/sensors/.keep"
if [[ "$WITH_SENSORS" == "1" && -d "${HERE}/sensor-hal/vendor" ]]; then
  cp -a "${HERE}/sensor-hal/vendor" "${BUILD_DIR}/sensors/"
  chmod 0755 "${BUILD_DIR}"/sensors/vendor/bin/hw/*
  chmod 0644 "${BUILD_DIR}"/sensors/vendor/etc/init/*.rc \
             "${BUILD_DIR}"/sensors/vendor/etc/vintf/manifest/*.xml
fi

for required in magisk busybox magiskpolicy magiskinit magiskboot; do
  [[ -x "${BUILD_DIR}/magisk/system/etc/init/magisk/${required}" ]] || {
    echo "Magisk payload is missing ${required}" >&2
    exit 1
  }
done

echo "== pull ${BASE_IMAGE} =="
if ! docker pull "$BASE_IMAGE"; then
  for attempt in 1 2 3; do
    echo "pull retry ${attempt}"
    sleep 10
    docker pull "$BASE_IMAGE" && break
  done
fi
docker image inspect "$BASE_IMAGE" >/dev/null || {
  echo "base image is not available after pull retries: ${BASE_IMAGE}" >&2
  exit 1
}

echo "== build ${TAG} from ${BASE_IMAGE} =="
build_args=(--platform linux/arm64 --build-arg "BASE_IMAGE=${BASE_IMAGE}" -t "$TAG")
if [[ "$NO_CACHE" == "1" ]]; then
  build_args+=(--no-cache)
fi
if docker buildx version >/dev/null 2>&1; then
  docker buildx build --progress=plain "${build_args[@]}" "$BUILD_DIR" || {
    echo "buildx build failed; retrying with docker build" >&2
    docker build "${build_args[@]}" "$BUILD_DIR"
  }
else
  echo "buildx not available; falling back to docker build"
  docker build "${build_args[@]}" "$BUILD_DIR"
fi

echo
echo "built ${TAG}"
echo "run: docker run -d --privileged --name <profile> -v <data>:/data -p 127.0.0.1:5555:5555 ${TAG} androidboot.redroid_gpu_mode=guest androidboot.redroid_width=1080 androidboot.redroid_height=2400 androidboot.redroid_dpi=420"