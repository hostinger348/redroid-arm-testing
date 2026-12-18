#!/usr/bin/env bash
# Phase 6 — install the pinned module stack inside a running Redroid container.
#
# Usage:
#   install.sh --serial 127.0.0.1:5555 --android 14 [--profile DIR] [--cache DIR] [--no-instruments]
#
# The caller must already be running the Magisk-enabled Phase 6 image
# (infra/images/redroid-patched). This script installs LiteGapps, the Zygisk
# stack, the identity modules and the LSPosed APK, then reboots and verifies.
set -euo pipefail

HERE="$(cd "$(dirname "$0")" && pwd)"
SERIAL=""
ANDROID=""
PROFILE=""
CACHE="${HERE}/cache"
DO_REBOOT=1
SKIP_GAPPS=0
SKIP_IDENTITY=0
SKIP_CHECKS="${SKIP_CHECKS:-0}"
# Measuring instruments (the probe, detector, strong detector and ads probe) are
# lab tooling, not part of a customer image. A production build passes
# --no-instruments so none of them is installed or scoped.
INSTALL_INSTRUMENTS="${INSTALL_INSTRUMENTS:-1}"
CONTAINER=""

usage() {
  sed -n '2,9p' "$0" | sed 's/^# \{0,1\}//'
}

while [[ $# -gt 0 ]]; do
  case "$1" in
    --serial) SERIAL="${2:?--serial needs adb serial}"; shift 2 ;;
    --android) ANDROID="${2:?--android needs 12 or 14}"; shift 2 ;;
    --profile) PROFILE="${2:?--profile needs a directory}"; shift 2 ;;
    --cache) CACHE="${2:?--cache needs a directory}"; shift 2 ;;
    --container) CONTAINER="${2:?--container needs a docker container name}"; shift 2 ;;
    --no-reboot) DO_REBOOT=0; shift ;;
    --skip-gapps) SKIP_GAPPS=1; shift ;;
    --skip-identity) SKIP_IDENTITY=1; shift ;;
    --no-instruments) INSTALL_INSTRUMENTS=0; shift ;;
    -h|--help) usage; exit 0 ;;
    *) echo "unknown argument: $1" >&2; usage >&2; exit 2 ;;
  esac
done

[[ -n "$SERIAL" ]] || { echo "--serial is required" >&2; exit 2; }
case "$ANDROID" in 12|14) ;; *) echo "--android must be 12 or 14" >&2; exit 2 ;; esac
command -v adb >/dev/null || { echo "adb is required" >&2; exit 1; }

ADB=(adb -s "$SERIAL")

log() { printf '== %s\n' "$*"; }
die() { printf 'error: %s\n' "$*" >&2; exit 1; }

if [[ "$INSTALL_INSTRUMENTS" == "0" ]]; then
  log "production image: probe, detector, strong detector and ads probe are left out"
fi

shell() { timeout 15 "${ADB[@]}" shell "$@"; }

wait_for_boot() {
  local i value
  adb kill-server >/dev/null 2>&1 || true
  adb start-server >/dev/null 2>&1 || true
  for i in $(seq 1 60); do
    timeout 8 "${ADB[@]}" connect "$SERIAL" >/dev/null 2>&1 || true
    value="$(timeout 5 "${ADB[@]}" shell getprop sys.boot_completed 2>/dev/null | tr -d '\r' || true)"
    [[ "$value" == "1" ]] && return 0
    if (( i % 10 == 0 )); then
      log "waiting for boot (${i}/60)"
    fi
    sleep 3
  done
  die "device ${SERIAL} did not reach sys.boot_completed=1"
}

as_root() {
  if [[ "$(shell id -u 2>/dev/null | tr -d '\r' || true)" == "0" ]]; then
    shell "$@"
  else
    local cmd="$*"
    shell "su -c '$cmd'"
  fi
}

as_root_long() {
  if [[ "$(shell id -u 2>/dev/null | tr -d '\r' || true)" == "0" ]]; then
    timeout 300 "${ADB[@]}" shell "$@"
  else
    local cmd="$*"
    timeout 300 "${ADB[@]}" shell "su -c '$cmd'"
  fi
}

magisk_bin() {
  local candidate
  for candidate in /data/adb/magisk/magisk /system/etc/init/magisk/magisk /sbin/magisk; do
    if as_root "[ -x $candidate ]" >/dev/null 2>&1; then
      echo "$candidate"
      return 0
    fi
  done
  return 1
}

install_module() {
  local name="$1" archive="$2" remote output status
  [[ -f "$archive" ]] || die "missing archive for ${name}: ${archive}"
  remote="/data/local/tmp/zelodroid-${name}.zip"
  log "push ${name}"
  timeout 120 "${ADB[@]}" push "$archive" "$remote" >/dev/null
  log "install ${name}"
  set +e
  output="$(as_root_long "BOOTMODE=true MAGISK_VER_CODE=${MAGISK_VER_CODE} $MAGISK --install-module $remote" 2>&1)"
  status=$?
  set -e
  printf '%s\n' "$output"
  if [[ "$status" -ne 0 ]] || printf '%s' "$output" | grep -qiE 'abort|install(ed|ing)? (module )?(failed|error)|! Failed'; then
    die "Magisk rejected ${name}"
  fi
  as_root "rm -f $remote" >/dev/null 2>&1 || true
}

copy_if_present() {
  local src="$1" dst="$2"
  [[ -f "$src" ]] || return 0
  log "config $(basename "$src") -> $dst"
  as_root "mkdir -p $(dirname "$dst")" >/dev/null 2>&1 || true
  if ! "${ADB[@]}" push "$src" "$dst" >/dev/null 2>&1; then
    log "warning: could not push $(basename "$src") to $dst"
  fi
}

# Vector records enabled modules in /data/adb/lspd/config/modules_config.db.
# staticScope only fixes the scope; it does not flip the enable flag.
enable_lsposed_module() {
  local pkg="$1" scope_pkg="$2" db tmp apk_path
  db="/data/adb/lspd/config/modules_config.db"
  if [[ -n "$CONTAINER" ]] && command -v docker >/dev/null; then
    docker exec "$CONTAINER" test -f "$db" >/dev/null 2>&1 || {
      log "warning: Vector database not found; $pkg left disabled"
      return 0
    }
  elif ! as_root "[ -f $db ]" >/dev/null 2>&1; then
    log "warning: Vector database not found; $pkg left disabled"
    return 0
  fi
  if ! command -v sqlite3 >/dev/null; then
    log "warning: sqlite3 missing on host; $pkg left disabled"
    return 0
  fi
  apk_path="$(shell "pm path $pkg" | sed 's/^package://' | head -n1)"
  tmp="$(mktemp)"
  if [[ -n "$CONTAINER" ]] && command -v docker >/dev/null; then
    docker cp "${CONTAINER}:${db}" "$tmp" >/dev/null
    sqlite3 "$tmp" "
      INSERT INTO modules (module_pkg_name, apk_path, enabled)
      VALUES ('${pkg}', '${apk_path}', 1)
      ON CONFLICT(module_pkg_name) DO UPDATE SET enabled=1, apk_path=excluded.apk_path;
      INSERT OR IGNORE INTO scope (mid, app_pkg_name, user_id)
      SELECT mid, '${scope_pkg}', 0 FROM modules WHERE module_pkg_name='${pkg}';"
    docker cp "$tmp" "${CONTAINER}:${db}" >/dev/null
    docker exec "$CONTAINER" chmod 600 "$db" >/dev/null 2>&1 || true
  else
    "${ADB[@]}" pull "$db" "$tmp" >/dev/null
    sqlite3 "$tmp" "
      INSERT INTO modules (module_pkg_name, apk_path, enabled)
      VALUES ('${pkg}', '${apk_path}', 1)
      ON CONFLICT(module_pkg_name) DO UPDATE SET enabled=1, apk_path=excluded.apk_path;
      INSERT OR IGNORE INTO scope (mid, app_pkg_name, user_id)
      SELECT mid, '${scope_pkg}', 0 FROM modules WHERE module_pkg_name='${pkg}';"
    "${ADB[@]}" push "$tmp" "$db" >/dev/null
    as_root "chmod 600 $db" >/dev/null 2>&1 || true
  fi
  rm -f "$tmp"
  log "enabled $pkg for $scope_pkg in Vector"
}

# Vector creates its DB on first boot. Seeding the v5 schema through adb writes
# into the bind-mounted /data volume, not the container overlay: docker cp
# followed by docker restart triggers the overlay2 pivot_root failure.
#
# Arguments are "module_pkg:scope_pkg" pairs, one scope row per argument, so a
# single seed can register both HMA (three GMS scopes) and ZeloSensor.
seed_vector_db() {
  local db tmp row pkg scope apk_path sql
  db="/data/adb/lspd/config/modules_config.db"
  if as_root "[ -f $db ]" >/dev/null 2>&1; then
    log "Vector database already exists; skipping seed"
    return 0
  fi
  command -v sqlite3 >/dev/null || { log "warning: sqlite3 missing; cannot seed Vector DB"; return 0; }

  # Vector v2.2 is DB_VERSION 4. A higher user_version makes the daemon log
  # "Unknown high version" and wipe the database, which silently drops every
  # module/scope row we seed here.
  sql="PRAGMA user_version=4;
    CREATE TABLE IF NOT EXISTS modules (
      mid integer PRIMARY KEY AUTOINCREMENT,
      module_pkg_name text NOT NULL UNIQUE,
      apk_path text NOT NULL,
      enabled BOOLEAN DEFAULT 0 CHECK (enabled IN (0, 1)),
      auto_include BOOLEAN DEFAULT 0 CHECK (auto_include IN (0, 1))
    );
    CREATE TABLE IF NOT EXISTS scope (
      mid integer,
      app_pkg_name text NOT NULL,
      user_id integer NOT NULL,
      PRIMARY KEY (mid, app_pkg_name, user_id)
    );
    -- No FOREIGN KEY clauses on purpose. Vector's cache rebuild inserts rows
    -- keyed by packages that are not module rows yet and logs
    -- SQLiteConstraintException FOREIGN KEY constraint failed for every such
    -- insert, which aborts the mapping and leaves every module uninjected.
    -- The schema we seed is the one Vector keeps, because it only issues
    -- CREATE TABLE IF NOT EXISTS.
    CREATE TABLE IF NOT EXISTS configs (
      module_pkg_name text NOT NULL,
      user_id integer NOT NULL,
      \`group\` text NOT NULL,
      \`key\` text NOT NULL,
      data blob NOT NULL,
      PRIMARY KEY (module_pkg_name, user_id, \`group\`, \`key\`)
    );
    CREATE INDEX IF NOT EXISTS configs_idx ON configs (module_pkg_name, user_id);"

  for row in "$@"; do
    pkg="${row%%:*}"
    scope="${row#*:}"
    if [[ -z "$pkg" || "$pkg" == "$row" || -z "$scope" ]]; then
      log "warning: skipping malformed module pair '${row}'"
      continue
    fi
    apk_path="$(shell "pm path $pkg" | sed 's/^package://' | head -n1)"
    # Vector maps a module into system_server from a scope row whose
    # app_pkg_name is exactly "system" (ModuleDatabase.systemServerModuleRows),
    # and a static-scope module such as HMA is pruned to that single claim. A
    # normal module gets one row per scoped app (BuildHook into the probe).
    sql+="
    INSERT INTO modules (module_pkg_name, apk_path, enabled)
      VALUES ('${pkg}', '${apk_path}', 1)
      ON CONFLICT(module_pkg_name) DO UPDATE SET enabled=1, apk_path=excluded.apk_path;
    INSERT OR IGNORE INTO scope (mid, app_pkg_name, user_id)
      SELECT mid, '${scope}', 0 FROM modules WHERE module_pkg_name='${pkg}';"
  done

  # Vector maps its own manager while rebuilding the cache and inserts rows that
  # reference it (evidence: FOREIGN KEY constraint failed inside
  # insertWithOnConflict right after "Mapping modules and scopes"). Registering
  # the manager row, disabled, gives those inserts a parent to point at.
  manager_apk="$(shell "pm path org.lsposed.manager" | sed 's/^package://' | head -n1 || true)"
  # Register the row even when the APK cannot be resolved: Vector's own
  # enableModule() inserts with apk_path='', and what matters here is that the
  # parent row exists for the cache rebuild's inserts.
  sql+="
    INSERT INTO modules (module_pkg_name, apk_path, enabled)
      VALUES ('org.lsposed.manager', '${manager_apk}', 0)
      ON CONFLICT(module_pkg_name) DO UPDATE SET apk_path=excluded.apk_path;"

  # The cache rebuild also writes rows keyed by the packages that ask for their
  # scope, so every hooked target needs a modules row too (disabled, apk_path
  # may be empty). The list is preloaded: adb consumes stdin, and a `while read`
  # loop that runs adb inside it would stop after the first entry.
  if [[ -n "${PROFILE:-}" && -f "${PROFILE}/shamiko-denylist.txt" ]]; then
    local_deny=()
    while IFS= read -r deny_pkg; do
      [[ -n "$deny_pkg" ]] && local_deny+=("$deny_pkg")
    done < "${PROFILE}/shamiko-denylist.txt"
    for deny_pkg in "${local_deny[@]}"; do
      deny_apk="$(shell "pm path $deny_pkg" | sed 's/^package://' | head -n1 || true)"
      sql+="
    INSERT INTO modules (module_pkg_name, apk_path, enabled)
      VALUES ('${deny_pkg}', '${deny_apk}', 0)
      ON CONFLICT(module_pkg_name) DO UPDATE SET apk_path=excluded.apk_path;"
    done
  fi

  tmp="$(mktemp)"
  sqlite3 "$tmp" "$sql"

  if as_root "mkdir -p /data/adb/lspd/config" >/dev/null 2>&1 \
     && timeout 60 "${ADB[@]}" push "$tmp" "$db" >/dev/null 2>&1; then
    as_root "chmod 600 $db" >/dev/null 2>&1 || true
    log "seeded Vector DB ($# scope row(s))"
  else
    log "warning: could not seed Vector DB; LSPosed modules will stay disabled"
  fi
  rm -f "$tmp"
}

# Shamiko reads Magisk's denylist and hides root from those processes. Its own
# README requires denylist *enforcement* to stay off, so the packages are added
# without enabling enforcement. `--denylist add` exits non-zero for some system
# packages even when the row lands, so success is judged by re-reading the list.
apply_shamiko_policy() {
  local list="$1" pkg added=0 listed output enforce enforce_flag=0
  local -a pkgs=()
  [[ -f "$list" ]] || { log "warning: no shamiko denylist staged; skipping"; return 0; }
  # The policy generator decides whether enforcement is on (it is, because
  # Zygisk Next skips Shamiko and only honours Magisk's denylist).
  if [[ -f "$(dirname "$list")/shamiko-enforce.txt" ]]; then
    enforce_flag="$(tr -d '\r\n' < "$(dirname "$list")/shamiko-enforce.txt")"
  fi
  # Read the list up front: adb consumes stdin, so a `while read` loop that runs
  # adb inside it would swallow the remaining packages after the first entry.
  while IFS= read -r pkg; do
    [[ -n "$pkg" ]] && pkgs+=("$pkg")
  done < "$list"

  if [[ "$enforce_flag" == "1" ]]; then
    log "configure denylist (enforcement ON, ${#pkgs[@]} target(s))"
    as_root "$MAGISK --denylist enable" >/dev/null 2>&1 || true
  else
    log "configure denylist (enforcement off, ${#pkgs[@]} target(s))"
    as_root "$MAGISK --denylist disable" >/dev/null 2>&1 || true
  fi
  for pkg in "${pkgs[@]}"; do
    output="$(as_root "$MAGISK --denylist add $pkg" 2>&1 </dev/null || true)"
    [[ -n "$output" ]] && log "denylist add ${pkg}: ${output}"
    added=$((added + 1))
  done

  listed="$(as_root "$MAGISK --denylist ls" 2>&1 </dev/null | tr -d '\r' || true)"
  for pkg in "${pkgs[@]}"; do
    if [[ $'\n'"${listed}"$'\n' == *$'\n'"${pkg}"$'\n'* || $'\n'"${listed}"$'\n' == *"${pkg}"* ]]; then
      log "denylist entry present: ${pkg}"
      continue
    fi
    # One retry: package manager can still be settling right after boot.
    output="$(as_root "$MAGISK --denylist add $pkg" 2>&1 </dev/null || true)"
    [[ -n "$output" ]] && log "denylist retry ${pkg}: ${output}"
    listed="$(as_root "$MAGISK --denylist ls" 2>&1 </dev/null | tr -d '\r' || true)"
    if [[ $'\n'"${listed}"$'\n' == *$'\n'"${pkg}"$'\n'* || $'\n'"${listed}"$'\n' == *"${pkg}"* ]]; then
      log "denylist entry present after retry: ${pkg}"
    else
      log "warning: ${pkg} is still missing from the denylist"
    fi
  done

  enforce="$(as_root "$MAGISK --denylist status" 2>&1 </dev/null | tr -d '\r' || true)"
  log "denylist status: ${enforce:-no output} (requested ${added} entry(ies))"
  log "denylist contents: ${listed:-empty}"
}

# HMA keeps its policy in its own files dir as config.json (the exported file is
# called HMA_Config.json). The daemon parses it on boot, so it must be written
# with the app's uid and SELinux label or HMA rejects it. The files dir itself is
# created by root, so it has to be handed to the app uid as well.
apply_hma_policy() {
  local config="$1" scope_list="$2" pkg="com.tsng.hidemyapplist"
  local files_dir="/data/user/0/${pkg}/files" uid found
  [[ -f "$config" ]] || { log "warning: no HMA config staged; skipping"; return 0; }
  if ! shell "pm path $pkg" | grep -q "package:"; then
    log "warning: ${pkg} not installed; HMA policy skipped"
    return 0
  fi
  uid="$(shell "pm list packages -U $pkg" | tr -d '\r' | awk '/uid:/{sub("uid:", "", $2); print $2; exit}' || true)"
  if [[ -z "$uid" ]]; then
    uid="$(shell "stat -c %u /data/user/0/$pkg" | tr -d '\r' || true)"
  fi
  [[ -n "$uid" ]] || { log "warning: could not resolve the HMA uid; policy not applied"; return 0; }
  log "apply HMA config (uid ${uid}, scope $(grep -c . "$scope_list" || true) target(s))"
  as_root "mkdir -p $files_dir" >/dev/null 2>&1 || true
  if timeout 60 "${ADB[@]}" push "$config" "${files_dir}/config.json" >/dev/null 2>&1; then
    as_root "chown -R ${uid}:${uid} $files_dir" >/dev/null 2>&1 || true
    as_root "chmod 755 $files_dir" >/dev/null 2>&1 || true
    as_root "chmod 600 ${files_dir}/config.json" >/dev/null 2>&1 || true
    as_root "restorecon -RF $files_dir" >/dev/null 2>&1 || true
    found="$(as_root "ls -l ${files_dir}/config.json" 2>&1 | tr -d '\r' || true)"
    log "hma config: ${found:-missing}"
  else
    log "warning: could not push HMA config to ${files_dir}"
  fi
}

authorize_adb_key() {
  local pub="${HOME}/.android/adbkey.pub"
  if [[ ! -f "$pub" ]]; then
    log "warning: ${pub} is missing; adb may be unauthorized after restart"
    return 0
  fi
  log "install host adb public key"
  as_root "mkdir -p /data/misc/adb" >/dev/null 2>&1 || true
  "${ADB[@]}" push "$pub" /data/misc/adb/adb_keys >/dev/null 2>&1 || true
  if [[ -n "${LIVE_ADB_PUBKEY:-}" ]]; then
    log "append live debug adb public key"
    as_root "printf \"\\n%s\\n\" \"${LIVE_ADB_PUBKEY}\" >> /data/misc/adb/adb_keys" >/dev/null 2>&1 || true
  fi
  as_root "chmod 640 /data/misc/adb/adb_keys" >/dev/null 2>&1 || true
  as_root "chown system:shell /data/misc/adb/adb_keys" >/dev/null 2>&1 || true
  as_root "restorecon -RF /data/misc/adb" >/dev/null 2>&1 || true
}

install_gpu_module() {
  command -v python3 >/dev/null || { log "warning: python3 missing; GPU overlay skipped"; return 0; }
  local tmpdir moddir paths remote localfile rel changed=0
  tmpdir="$(mktemp -d)"
  moddir="$tmpdir/zelodroid_gpu"
  mkdir -p "$moddir"
  cat > "$moddir/module.prop" <<EOF
id=zelodroid_gpu
name=ZeloDroid GPU Renderer
version=1.0
versionCode=1
author=ZeloDroid
description=SwiftShader renderer/vendor string overlay for this profile.
EOF

  inventory="$(shell "grep -l 'SwiftShader' /system/lib64/egl/*.so /system/lib/egl/*.so /vendor/lib64/egl/*.so /vendor/lib/egl/*.so 2>/dev/null" || true)"
  log "SwiftShader-bearing libs: ${inventory:-none}"

  loaded_script='for p in $(pidof surfaceflinger); do awk "{print \$6}" /proc/$p/maps 2>/dev/null; done | sed "s/ (deleted)$//" | grep -E "libGLESv2|libEGL|swiftshader|vulkan" | sort -u'
  if [[ -n "$CONTAINER" ]] && command -v docker >/dev/null; then
    loaded="$(docker exec "$CONTAINER" /system/bin/sh -c "$loaded_script" 2>/dev/null || true)"
  else
    loaded="$(shell "$loaded_script" || true)"
  fi
  log "SurfaceFlinger renderer libs: ${loaded:-none}"

  paths="${loaded}"
  if [[ -z "$paths" ]]; then
    paths="$(shell "find /system /vendor -type f \\( -iname '*swiftshader*.so' -o -iname '*angle*.so' -o -iname 'libGLESv2*.so' -o -iname 'libEGL*.so' \\) 2>/dev/null" || true)"
  fi
  if [[ -z "$paths" ]]; then
    log "warning: no SwiftShader/EGL libraries found; GPU overlay skipped"
    rm -rf "$tmpdir"
    return 0
  fi

  copy_lib() {
    local rel="$1"
    mkdir -p "$moddir/$(dirname "$rel")"
    cp "$localfile" "$moddir/$rel"
  }

  while IFS= read -r remote; do
    [[ -n "$remote" ]] || continue
    localfile="$tmpdir/lib-${RANDOM}.so"
    timeout 60 "${ADB[@]}" pull "$remote" "$localfile" >/dev/null 2>&1 || continue
    [[ -f "$localfile" ]] || continue

    set +e
    patch_out="$(python3 "${HERE}/../images/redroid-patched/patch_strings.py" \
        --renderer "Mali-G710" --vendor ARM "$localfile" 2>&1)"
    patch_status=$?
    set -e
    printf '%s\n' "$patch_out" | sed "s#^#gpu ${remote}: #"

    if [[ "$patch_status" -eq 0 ]]; then
      if [[ "$remote" == /system/* ]]; then
        copy_lib "system/${remote#/system/}"
      elif [[ "$remote" == /vendor/* ]]; then
        # Magisk on Redroid has been observed to apply /vendor through the
        # system/vendor mirror; write both layouts so either overlay wins.
        copy_lib "vendor/${remote#/vendor/}"
        copy_lib "system/vendor/${remote#/vendor/}"
      elif [[ "$remote" == /odm/* ]]; then
        copy_lib "odm/${remote#/odm/}"
        copy_lib "system/odm/${remote#/odm/}"
      else
        rm -f "$localfile"
        continue
      fi
      changed=1
      log "patched renderer strings in $remote"
    else
      log "no matching SwiftShader strings in $remote"
    fi
    rm -f "$localfile"
  done <<< "$paths"

  if [[ "$changed" == "1" ]]; then
    as_root "rm -rf /data/local/tmp/zelodroid_gpu" >/dev/null 2>&1 || true
    timeout 120 "${ADB[@]}" push "$moddir" /data/local/tmp/zelodroid_gpu >/dev/null
    as_root_long "rm -rf /data/adb/modules/zelodroid_gpu; cp -a /data/local/tmp/zelodroid_gpu /data/adb/modules/zelodroid_gpu; chmod -R 0755 /data/adb/modules/zelodroid_gpu" >/dev/null 2>&1 || true
    log "GPU overlay module installed"
  else
    log "warning: no SwiftShader strings patched; GPU overlay skipped"
  fi
  rm -rf "$tmpdir"
}

wait_for_boot
"${ADB[@]}" root >/dev/null 2>&1 || true
sleep 2
timeout 8 "${ADB[@]}" connect "$SERIAL" >/dev/null 2>&1 || true

MAGISK="$(magisk_bin)" || die "Magisk binary not found; is this the Phase 6 image?"
MAGISK_VER_CODE="$(as_root "$MAGISK -V" | tr -d '\r')"
log "magisk: $MAGISK ($(as_root "$MAGISK -v" | tr -d '\r'), code ${MAGISK_VER_CODE})"

find_archive() {
  local pattern="$1" match
  match="$(find "$CACHE" -maxdepth 1 -type f -name "$pattern" | head -n1)"
  [[ -n "$match" ]] || die "no cached archive matching ${pattern}; run fetch.sh first"
  echo "$match"
}

if [[ "$SKIP_GAPPS" == "0" ]]; then
  install_module "litegapps-${ANDROID}" "$(find_archive "litegapps-${ANDROID}-*.zip")"
fi
install_module "zygisk-next" "$(find_archive 'zygisk-next-*.zip')"
# Zygisk Next skips Shamiko, so root hiding is delegated to Zygisk Assistant.
install_module "zygisk-assistant" "$(find_archive 'zygisk-assistant-*.zip')"
install_module "lsposed" "$(find_archive 'lsposed-*.zip')"
install_module "shamiko" "$(find_archive 'shamiko-*.zip')"
install_module "devicespooflab" "$(find_archive 'devicespooflab-*.zip')"
install_module "tricky-store" "$(find_archive 'tricky-store-*.zip')"
install_module "playintegrityfork" "$(find_archive 'playintegrityfork-*.zip')"

if [[ -n "$PROFILE" ]]; then
  copy_if_present "${PROFILE}/device_identity.conf" "/data/adb/modules/devicespooflab/config/device_identity.conf"
  copy_if_present "${PROFILE}/identifiers.conf" "/data/adb/modules/devicespooflab/config/identifiers.conf"
  copy_if_present "${PROFILE}/build_info.conf" "/data/adb/modules/devicespooflab/config/build_info.conf"
  for pif_dir in playintegrityfix playintegrityfork; do
    copy_if_present "${PROFILE}/custom.pif.prop" "/data/adb/modules/${pif_dir}/custom.pif.prop"
  done
  copy_if_present "${PROFILE}/sensors.json" "/data/adb/zelosensor/config.json"
  if [[ -f "${PROFILE}/keybox.xml" ]]; then
    log "install owner-supplied keybox"
    as_root "mkdir -p /data/adb/tricky_store" >/dev/null
    "${ADB[@]}" push "${PROFILE}/keybox.xml" "/data/adb/tricky_store/keybox.xml" >/dev/null
    [[ -f "${PROFILE}/p256.key" ]] && "${ADB[@]}" push "${PROFILE}/p256.key" "/data/adb/tricky_store/p256.key" >/dev/null
    as_root "chmod 600 /data/adb/tricky_store/keybox.xml /data/adb/tricky_store/p256.key" >/dev/null 2>&1 || true
  else
    log "no keybox.xml in profile; TrickyStore installed with real attestation deferred"
    [[ -f "${PROFILE}/.keybox.deferred" ]] && log "keybox deferred marker present in stage"
  fi
fi

# The identity module is staged on the host and pushed after the module stack is
# installed, so the first (clean) boot is never blocked by identity scripts.
if [[ "$SKIP_IDENTITY" == "0" && -n "$PROFILE" && -d "${PROFILE}/module" ]]; then
  log "push identity module"
  as_root "rm -rf /data/adb/modules/zelodroid_identity" >/dev/null 2>&1 || true
  as_root "mkdir -p /data/adb/modules/zelodroid_identity" >/dev/null
  for file in module.prop post-fs-data.sh service.sh system.prop kernel-version kernel-release; do
    if [[ -f "${PROFILE}/module/${file}" ]]; then
      "${ADB[@]}" push "${PROFILE}/module/${file}" "/data/adb/modules/zelodroid_identity/${file}" >/dev/null
    fi
  done
  if [[ -f "${PROFILE}/proxy.conf" ]]; then
    "${ADB[@]}" push "${PROFILE}/proxy.conf" "/data/adb/modules/zelodroid_identity/proxy.conf" >/dev/null
  fi
  if [[ -f "${PROFILE}/sms.conf" ]]; then
    as_root "mkdir -p /data/adb/zelodroid" >/dev/null 2>&1 || true
    "${ADB[@]}" push "${PROFILE}/sms.conf" "/data/adb/zelodroid/sms.conf" >/dev/null
  fi
  if [[ -f "${CACHE}/zeloproxy" ]]; then
    as_root "mkdir -p /data/adb/zelodroid" >/dev/null 2>&1 || true
    "${ADB[@]}" push "${CACHE}/zeloproxy" "/data/adb/zelodroid/zeloproxy" >/dev/null
    as_root "chmod 0755 /data/adb/zelodroid/zeloproxy" >/dev/null 2>&1 || true
  fi
  as_root "chmod 0755 /data/adb/modules/zelodroid_identity/*.sh" >/dev/null 2>&1 || true
  as_root "chmod 0644 /data/adb/modules/zelodroid_identity/module.prop /data/adb/modules/zelodroid_identity/system.prop /data/adb/modules/zelodroid_identity/kernel-version /data/adb/modules/zelodroid_identity/kernel-release" >/dev/null 2>&1 || true
fi

# Isolated SELinux detection layer; the kernel remains permissive.
if [[ "$SKIP_IDENTITY" == "0" && -n "$PROFILE" && -d "${PROFILE}/selinux-module" ]]; then
  log "push selinux status module"
  as_root "rm -rf /data/adb/modules/zelodroid_selinux" >/dev/null 2>&1 || true
  as_root "mkdir -p /data/adb/modules/zelodroid_selinux/system/bin" >/dev/null
  for file in module.prop post-fs-data.sh service.sh system/bin/getenforce; do
    if [[ -f "${PROFILE}/selinux-module/${file}" ]]; then
      "${ADB[@]}" push "${PROFILE}/selinux-module/${file}" "/data/adb/modules/zelodroid_selinux/${file}" >/dev/null
    fi
  done
  as_root "chmod 0755 /data/adb/modules/zelodroid_selinux/post-fs-data.sh /data/adb/modules/zelodroid_selinux/service.sh /data/adb/modules/zelodroid_selinux/system/bin/getenforce" >/dev/null 2>&1 || true
  as_root "chmod 0644 /data/adb/modules/zelodroid_selinux/module.prop" >/dev/null 2>&1 || true
fi

# Native hide layer for the scoped detector (zygote wrap preload).
if [[ "$SKIP_IDENTITY" == "0" && -n "$PROFILE" && -d "${PROFILE}/hide-module" ]]; then
  log "push hide module"
  as_root "rm -rf /data/adb/modules/zelodroid_hide" >/dev/null 2>&1 || true
  as_root "mkdir -p /data/adb/modules/zelodroid_hide/system/lib64" >/dev/null
  for file in module.prop post-fs-data.sh; do
    if [[ -f "${PROFILE}/hide-module/${file}" ]]; then
      "${ADB[@]}" push "${PROFILE}/hide-module/${file}" "/data/adb/modules/zelodroid_hide/${file}" >/dev/null
    fi
  done
  if [[ -f "${PROFILE}/hide-module/system/lib64/libzelohide.so" ]]; then
    "${ADB[@]}" push "${PROFILE}/hide-module/system/lib64/libzelohide.so" \
      /data/adb/modules/zelodroid_hide/system/lib64/libzelohide.so >/dev/null
    as_root "chmod 0644 /data/adb/modules/zelodroid_hide/system/lib64/libzelohide.so" >/dev/null 2>&1 || true
  elif [[ -f "${CACHE}/libzelohide.so" ]]; then
    # inject.sh stages before the APK/lib artifact is downloaded, so the
    # module tree can be empty here; the cache copy is the one to push.
    "${ADB[@]}" push "${CACHE}/libzelohide.so" \
      /data/adb/modules/zelodroid_hide/system/lib64/libzelohide.so >/dev/null
    as_root "chmod 0644 /data/adb/modules/zelodroid_hide/system/lib64/libzelohide.so" >/dev/null 2>&1 || true
  fi
  as_root "chmod 0755 /data/adb/modules/zelodroid_hide/post-fs-data.sh" >/dev/null 2>&1 || true
  as_root "chmod 0644 /data/adb/modules/zelodroid_hide/module.prop" >/dev/null 2>&1 || true
fi

# Native /proc filter for the scoped apps, loaded by Zygisk-Next. The Java
# IoBridge hook only covers libcore readers; this module hooks libc in the
# target processes so a native .so sees the same filtered mountinfo/maps.
if [[ -f "${CACHE}/procfilter/arm64-v8a.so" ]]; then
  log "push procfilter module"
  as_root "rm -rf /data/adb/modules/zelodroid_procfilter" >/dev/null 2>&1 || true
  as_root "mkdir -p /data/adb/modules/zelodroid_procfilter/zygisk" >/dev/null
  "${ADB[@]}" push "${HERE}/procfilter/module.prop" \
    /data/adb/modules/zelodroid_procfilter/module.prop >/dev/null
  "${ADB[@]}" push "${HERE}/procfilter/targets.txt" \
    /data/adb/modules/zelodroid_procfilter/targets.txt >/dev/null
  "${ADB[@]}" push "${CACHE}/procfilter/arm64-v8a.so" \
    /data/adb/modules/zelodroid_procfilter/zygisk/arm64-v8a.so >/dev/null
  as_root "chmod 0644 /data/adb/modules/zelodroid_procfilter/module.prop /data/adb/modules/zelodroid_procfilter/targets.txt /data/adb/modules/zelodroid_procfilter/zygisk/arm64-v8a.so" >/dev/null 2>&1 || true
else
  log "procfilter .so missing from cache; skipping module"
fi

# Telephony feature surface; rild and com.android.phone already run in the image.
# Pushed directly like zelodroid_selinux, because it only overlays
# /system/etc/permissions and needs no Magisk installer.
if [[ "$SKIP_IDENTITY" == "0" && -n "$PROFILE" && -d "${PROFILE}/telephony-module" ]]; then
  log "push telephony feature module"
  as_root "rm -rf /data/adb/modules/zelodroid_telephony" >/dev/null 2>&1 || true
  as_root "mkdir -p /data/adb/modules/zelodroid_telephony/system/etc/permissions" >/dev/null
  "${ADB[@]}" push "${PROFILE}/telephony-module/module.prop" \
    /data/adb/modules/zelodroid_telephony/module.prop >/dev/null
  "${ADB[@]}" push "${PROFILE}/telephony-module/system/etc/permissions/android.hardware.telephony.xml" \
    /data/adb/modules/zelodroid_telephony/system/etc/permissions/android.hardware.telephony.xml >/dev/null
  as_root "chmod 0644 /data/adb/modules/zelodroid_telephony/module.prop /data/adb/modules/zelodroid_telephony/system/etc/permissions/android.hardware.telephony.xml" >/dev/null 2>&1 || true
fi

# NFC feature surface; the image already ships NfcNci and the NFC HAL libs.
if [[ "$SKIP_IDENTITY" == "0" && -n "$PROFILE" && -d "${PROFILE}/nfc-module" ]]; then
  log "push nfc feature module"
  as_root "rm -rf /data/adb/modules/zelodroid_nfc" >/dev/null 2>&1 || true
  as_root "mkdir -p /data/adb/modules/zelodroid_nfc/system/etc/permissions" >/dev/null
  "${ADB[@]}" push "${PROFILE}/nfc-module/module.prop" \
    /data/adb/modules/zelodroid_nfc/module.prop >/dev/null
  "${ADB[@]}" push "${PROFILE}/nfc-module/system/etc/permissions/android.hardware.nfc.xml" \
    /data/adb/modules/zelodroid_nfc/system/etc/permissions/android.hardware.nfc.xml >/dev/null
  as_root "chmod 0644 /data/adb/modules/zelodroid_nfc/module.prop /data/adb/modules/zelodroid_nfc/system/etc/permissions/android.hardware.nfc.xml" >/dev/null 2>&1 || true
fi

# Hide My Applist is an LSPosed APK, not a Magisk module.
VECTOR_PAIRS=()
HMA="$(find "$CACHE" -maxdepth 1 -type f -name 'hide-my-applist-*.apk' | head -n1 || true)"
if [[ -n "$HMA" ]]; then
  log "install hide-my-applist APK"
  set +e
  hma_output="$(timeout 120 "${ADB[@]}" install -r -g "$HMA" 2>&1)"
  hma_status=$?
  set -e
  printf '%s\n' "$hma_output"
  if [[ "$hma_status" -ne 0 ]]; then
    log "warning: hide-my-applist install failed"
  fi
  log "hide-my-applist packages: $(shell "pm list packages | grep -iE 'hide|hma' | tr '\n' ' '")"
fi

if [[ -n "$PROFILE" && -f "${PROFILE}/hma-scope.txt" ]]; then
  while IFS= read -r target; do
    [[ -n "$target" ]] || continue
    VECTOR_PAIRS+=("com.tsng.hidemyapplist:${target}")
  done < "${PROFILE}/hma-scope.txt"
  apply_hma_policy "${PROFILE}/hma-config.json" "${PROFILE}/hma-scope.txt"
fi

# ZeloSensor is our in-house LSPosed sensor module and its probe app. The module
# stays in a production image; the probe is a measuring instrument and does not.
while IFS= read -r SENSOR; do
  [[ -n "$SENSOR" ]] || continue
  if [[ "$INSTALL_INSTRUMENTS" == "0" && "$(basename "$SENSOR")" == *probe* ]]; then
    log "production image: leaving out $(basename "$SENSOR")"
    continue
  fi
  log "install $(basename "$SENSOR")"
  "${ADB[@]}" install -r -g "$SENSOR" >/dev/null
done < <(find "$CACHE" -maxdepth 1 -type f -name 'zelosensor-*.apk' | sort)
if ! find "$CACHE" -maxdepth 1 -type f -name 'zelosensor-*.apk' | grep -q .; then
  log "zelosensor APKs not built yet; sensor layer will be reported as pending"
else
  if [[ "$INSTALL_INSTRUMENTS" == "1" ]]; then
    VECTOR_PAIRS+=("com.zelodroid.zelosensor:com.zelodroid.sensorprobe")
    # The probe writes its report here first; root can always read this path, while
    # the app's own files dir has gone missing mid-run before.
    as_root "mkdir -p /data/local/tmp/zelodroid-probe && chmod 0777 /data/local/tmp/zelodroid-probe" >/dev/null 2>&1 || true
    as_root "mkdir -p /data/local/tmp/zelodroid-detect && chmod 0777 /data/local/tmp/zelodroid-detect" >/dev/null 2>&1 || true
  fi
fi

# ZeloDroid BuildHook is injected only into the scoped probe. ro.hardware cannot
# be rewritten globally because hwcomposer.redroid.so and gralloc.redroid.so are
# resolved from it, so the app-facing Build fields are replaced per process.
BUILDHOOK_APK="$(find "$CACHE" -maxdepth 1 -type f -name 'buildhook-*.apk' | head -n1 || true)"
if [[ -n "$BUILDHOOK_APK" ]]; then
  log "install $(basename "$BUILDHOOK_APK")"
  "${ADB[@]}" install -r -g "$BUILDHOOK_APK" >/dev/null
  if [[ "$INSTALL_INSTRUMENTS" == "1" ]]; then
    VECTOR_PAIRS+=("com.zelodroid.buildhook:com.zelodroid.sensorprobe")
  fi
fi

# The detector plays the role of an ad/anti-fraud SDK. It runs scoped like a
# target app, so what it reports is what such an SDK would see in this profile.
# Scope is added before the Vector seed, so the BuildHook applies on first boot.
DETECT_APK="$(find "$CACHE" -maxdepth 1 -type f -name 'detect-*.apk' | head -n1 || true)"
if [[ "$INSTALL_INSTRUMENTS" == "1" && -n "$DETECT_APK" ]]; then
  log "install $(basename "$DETECT_APK")"
  # -i records the installer at install time; pm set-installer is a no-op on
  # Android 14, and getInstallSourceInfo reads this session's installer.
  "${ADB[@]}" install -r -g -i com.android.vending "$DETECT_APK" >/dev/null
  VECTOR_PAIRS+=("com.zelodroid.buildhook:com.zelodroid.detect")
  as_root "mkdir -p /data/local/tmp/zelohide && chmod 0777 /data/local/tmp/zelohide" >/dev/null 2>&1 || true
  # A production install comes from Play; recording the installer package is
  # what getInstallSourceInfo reports to an SDK. Log the output: a silent
  # failure here looks exactly like the tell it is meant to remove.
  installer_out="$(as_root "pm set-installer --user 0 com.zelodroid.detect com.android.vending" 2>&1 </dev/null || true)"
  log "detector installer: ${installer_out:-no output}"
fi

# The strong detector runs the same scoped contract with harder probes: JNI
# libc/syscall reads, keystore attestation, Widevine, TracerPid and VPN.
STRONG_APK="$(find "$CACHE" -maxdepth 1 -type f -name 'strongdetect-*.apk' | head -n1 || true)"
if [[ "$INSTALL_INSTRUMENTS" == "1" && -n "$STRONG_APK" ]]; then
  log "install $(basename "$STRONG_APK")"
  "${ADB[@]}" install -r -g -i com.android.vending "$STRONG_APK" >/dev/null
  VECTOR_PAIRS+=("com.zelodroid.buildhook:com.zelodroid.strongdetect")
fi

# The ads probe plays the part of a third-party ad SDK (GAID, limit tracking,
# Play services, installer, fingerprint) and is scoped the same way.
ADS_APK="$(find "$CACHE" -maxdepth 1 -type f -name 'adsprobe-*.apk' | head -n1 || true)"
if [[ "$INSTALL_INSTRUMENTS" == "1" && -n "$ADS_APK" ]]; then
  log "install $(basename "$ADS_APK")"
  "${ADB[@]}" install -r -g -i com.android.vending "$ADS_APK" >/dev/null
  VECTOR_PAIRS+=("com.zelodroid.buildhook:com.zelodroid.adsprobe")
fi

# Mock location provider: an app whose appops row allows android:mock_location
# may replace the gps/network providers. The coordinates come from the profile
# and are seeded into the app's files dir; the service is started once so the
# BOOT_COMPLETED receiver fires after the module-stack reboot.
MOCK_APK="$(find "$CACHE" -maxdepth 1 -type f -name 'mocklocation-*.apk' | head -n1 || true)"
if [[ -n "$MOCK_APK" ]]; then
  log "install $(basename "$MOCK_APK")"
  "${ADB[@]}" install -r -g "$MOCK_APK" >/dev/null
  appops_out="$("${ADB[@]}" shell "appops set --user 0 com.zelodroid.mocklocation android:mock_location allow" 2>&1 | tr -d '\r' || true)"
  log "mock location appops: ${appops_out:-ok}"
  "${ADB[@]}" shell "settings put secure mock_location com.zelodroid.mocklocation" >/dev/null 2>&1 || true
  appops_state="$("${ADB[@]}" shell "appops get --user 0 com.zelodroid.mocklocation android:mock_location" 2>&1 | tr -d '\r' || true)"
  log "mock location appops now: ${appops_state:-unknown}"
  if [[ -f "${PROFILE}/location.conf" ]]; then
    loc_dir="/data/user/0/com.zelodroid.mocklocation/files"
    app_owner="$(as_root "stat -c '%u:%g' /data/data/com.zelodroid.mocklocation" 2>/dev/null | tr -d '\r' || true)"
    as_root "mkdir -p ${loc_dir}" >/dev/null 2>&1 || true
    if [[ -n "$app_owner" ]]; then
      as_root "chown ${app_owner} ${loc_dir}" >/dev/null 2>&1 || true
    fi
    "${ADB[@]}" push "${PROFILE}/location.conf" "${loc_dir}/location.conf" >/dev/null 2>&1 || true
    if [[ -n "$app_owner" ]]; then
      as_root "chown ${app_owner} ${loc_dir}/location.conf" >/dev/null 2>&1 || true
    fi
    as_root "chmod 600 ${loc_dir}/location.conf" >/dev/null 2>&1 || true
    as_root "restorecon -RF ${loc_dir}" >/dev/null 2>&1 || true
    as_root "am start-foreground-service -n com.zelodroid.mocklocation/.MockService" >/dev/null 2>&1 || true
  else
    log "warning: location.conf is missing; the mock provider has no coordinates"
  fi
fi

VECTOR_ZIP="$(find "$CACHE" -maxdepth 1 -type f -name 'lsposed-*.zip' | head -n1 || true)"
if [[ -n "$VECTOR_ZIP" ]]; then
  log "install Vector manager"
  manager_apk="/tmp/vector-manager-$$.apk"
  unzip -p "$VECTOR_ZIP" manager.apk > "$manager_apk"
  set +e
  manager_output="$(timeout 120 "${ADB[@]}" install -r -g "$manager_apk" 2>&1)"
  manager_status=$?
  set -e
  printf '%s\n' "$manager_output"
  rm -f "$manager_apk"
  if [[ "$manager_status" -ne 0 ]]; then
    log "warning: Vector manager install failed"
  fi
fi

# Seeded after the manager APK exists: the seed also registers the manager row,
# which Vector's cache rebuild references.
if [[ "${#VECTOR_PAIRS[@]}" -gt 0 ]]; then
  seed_vector_db "${VECTOR_PAIRS[@]}"
fi

install_gpu_module

# Denylisting needs the probe APK to exist, so this runs after the APK installs.
if [[ "$SKIP_IDENTITY" == "0" && -n "$PROFILE" && -f "${PROFILE}/shamiko-denylist.txt" ]]; then
  apply_shamiko_policy "${PROFILE}/shamiko-denylist.txt"
fi

if [[ "$DO_REBOOT" == "1" ]]; then
  authorize_adb_key
  if [[ -n "$CONTAINER" ]]; then
    command -v docker >/dev/null || die "docker is required for --container"
    log "docker restart ${CONTAINER}"
    docker restart "$CONTAINER" >/dev/null
  else
    log "adb reboot"
    "${ADB[@]}" reboot || true
  fi
  sleep 5
  wait_for_boot
fi

log "installed modules"
as_root "ls /data/adb/modules" || true

if [[ "$SKIP_CHECKS" == "0" && "$SKIP_GAPPS" == "0" && "$SKIP_IDENTITY" == "0" && -x "${HERE}/verify.sh" ]]; then
  verify_args=(--serial "$SERIAL" --android "$ANDROID")
  if [[ -n "$PROFILE" ]]; then
    if [[ -f "${PROFILE}/profile.json" ]]; then
      verify_args+=(--profile "${PROFILE}/profile.json" --stage "$PROFILE")
    else
      verify_args+=(--profile "$PROFILE")
    fi
  fi
  "${HERE}/verify.sh" "${verify_args[@]}"
fi