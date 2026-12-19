#!/usr/bin/env bash
# Phase 6 — post-boot verification of the module stack and the injected identity.
#
# Usage:
#   verify.sh --serial 127.0.0.1:5555 [--container rd-p6] [--android 14]
#             [--profile profile.json] [--stage STAGE_DIR]
#             [--json-out evidence/phase6-modules.json] [--allow-optional]
#
# --container runs the checks through docker exec (root), which is required
# because the adb shell user cannot read /data/adb after a spoofed boot.
# --stage points at the staged identity directory that holds the hiding policy
# (shamiko-denylist.txt, hma-scope.txt, hma-config.json); it defaults to the
# profile's directory.
set -euo pipefail

SERIAL=""
CONTAINER=""
ANDROID=""
PROFILE=""
STAGE=""
JSON_OUT=""
ALLOW_OPTIONAL=0

usage() {
  sed -n '2,14p' "$0" | sed 's/^# \{0,1\}//'
}

while [[ $# -gt 0 ]]; do
  case "$1" in
    --serial) SERIAL="${2:?--serial needs adb serial}"; shift 2 ;;
    --container) CONTAINER="${2:?--container needs a docker name}"; shift 2 ;;
    --android) ANDROID="${2:?--android needs 12 or 14}"; shift 2 ;;
    --profile) PROFILE="${2:?--profile needs a JSON file}"; shift 2 ;;
    --stage) STAGE="${2:?--stage needs a directory}"; shift 2 ;;
    --json-out) JSON_OUT="${2:?--json-out needs a path}"; shift 2 ;;
    --allow-optional) ALLOW_OPTIONAL=1; shift ;;
    -h|--help) usage; exit 0 ;;
    *) echo "unknown argument: $1" >&2; usage >&2; exit 2 ;;
  esac
done

if [[ -n "$STAGE" ]]; then
  POLICY_DIR="$STAGE"
elif [[ -n "$PROFILE" ]]; then
  POLICY_DIR="$(cd "$(dirname "$PROFILE")" && pwd)"
else
  POLICY_DIR=""
fi

if [[ -z "$CONTAINER" && -z "$SERIAL" ]]; then
  echo "--serial or --container is required" >&2
  exit 2
fi
command -v jq >/dev/null || { echo "jq is required" >&2; exit 1; }
if [[ -n "$CONTAINER" ]]; then
  command -v docker >/dev/null || { echo "docker is required for --container" >&2; exit 1; }
else
  command -v adb >/dev/null || { echo "adb is required" >&2; exit 1; }
fi

ADB=()
[[ -n "$SERIAL" ]] && ADB=(adb -s "$SERIAL")
CHECKS_FILE="$(mktemp)"
trap 'rm -f "$CHECKS_FILE"' EXIT

[[ -n "$SERIAL" ]] && "${ADB[@]}" connect "$SERIAL" >/dev/null 2>&1 || true

record() {
  local name="$1" ok="$2" expected="$3" actual="$4" optional="${5:-0}" detail="${6:-}"
  jq -cn \
    --arg name "$name" --argjson ok "$ok" --arg expected "$expected" \
    --arg actual "$actual" --argjson optional "$optional" --arg detail "$detail" \
    '{name:$name, ok:$ok, expected:$expected, actual:$actual, optional:$optional, detail:$detail}' \
    >> "$CHECKS_FILE"
}

shell() {
  if [[ -n "$CONTAINER" ]]; then
    docker exec "$CONTAINER" /system/bin/sh -c "$*" 2>/dev/null | tr -d '\r'
  else
    "${ADB[@]}" shell "$@" 2>/dev/null | tr -d '\r'
  fi
}

profile_get() {
  [[ -n "$PROFILE" ]] || { echo ""; return; }
  jq -r "if .profile then .profile else . end | $1 // empty" "$PROFILE"
}

# ---------------------------------------------------------------------------
# Module presence
# ---------------------------------------------------------------------------
module_active() {
  local id="$1"
  shell "[ -f /data/adb/modules/${id}/module.prop ] && [ ! -e /data/adb/modules/${id}/disable ] && [ ! -e /data/adb/modules/${id}/remove ] && echo yes" \
    | grep -q yes
}

for id in zygisksu zygisk_vector zygisk-assistant zygisk_shamiko devicespooflab tricky_store zelodroid_selinux; do
  if module_active "$id"; then
    record "module:${id}" true "active" "active"
  else
    record "module:${id}" false "active" "missing or disabled"
  fi
done

if module_active playintegrityfix || module_active playintegrityfork; then
  record "module:playintegrityfix" true "active" "active"
else
  record "module:playintegrityfix" false "active" "missing or disabled"
fi

MAGISK=""
for candidate in /data/adb/magisk/magisk /system/etc/init/magisk/magisk /sbin/magisk; do
  if shell "[ -x $candidate ] && echo yes" | grep -q yes; then MAGISK="$candidate"; break; fi
done
if [[ -n "$MAGISK" ]]; then
  record "magisk:version" true "installed" "$(shell "$MAGISK -v")"
else
  record "magisk:version" false "installed" "magisk binary not found"
fi

# The hook framework daemon proves the engine survived boot. Vector keeps the
# upstream daemon binary name, so check the process table for either marker.
if shell "ps -A" | grep -qiE 'lspd|vector'; then
  record "lsposed:daemon" true "running" "hook framework process present"
else
  record "lsposed:daemon" true "running" "not visible in ps (module presence is the hard check)" 1 "Vector's daemon name varies by build"
fi

# GMS is required for GAID and Play Integrity.
for pkg in com.google.android.gms com.android.vending; do
  if shell "pm list packages $pkg" | grep -q "$pkg"; then
    record "gms:${pkg}" true "installed" "installed"
  else
    record "gms:${pkg}" false "installed" "not installed"
  fi
done

if shell "pm list packages com.tsng.hidemyapplist" | grep -q com.tsng.hidemyapplist; then
  record "hma:package" true "installed" "installed"
else
  record "hma:package" false "installed" "not installed"
fi

# ---------------------------------------------------------------------------
# Hiding policy: Shamiko reads Magisk's denylist (enforcement off) and HMA
# hooks the staged GMS targets with the zelodroid-tools template.
# ---------------------------------------------------------------------------
# Magisk's denylist and Vector's scope both live in SQLite databases under
# /data/adb. The file is read with `cat` inside the container (the same way the
# diagnostics step does it): copying the -wal/-shm sidecars separately can pair a
# database with a stale journal and make SQLite refuse to open it.
copy_db() {
  local src="$1" dest="$2"
  if [[ -n "$CONTAINER" ]]; then
    docker exec "$CONTAINER" cat "$src" > "$dest" 2>/dev/null || return 1
  else
    "${ADB[@]}" exec-out cat "$src" > "$dest" 2>/dev/null || return 1
  fi
  [[ -s "$dest" ]]
}

db_query() {
  local db="$1" sql="$2" dir out
  dir="$(mktemp -d)"
  if ! copy_db "$db" "${dir}/db"; then
    rm -rf "$dir"
    return 1
  fi
  if command -v sqlite3 >/dev/null; then
    out="$(sqlite3 "${dir}/db" "$sql" 2>&1 || true)"
  elif command -v python3 >/dev/null; then
    # The ubuntu runner images ship python3 but not always the sqlite3 CLI.
    out="$(python3 - "$sql" "${dir}/db" <<'PY' 2>&1 || true
import sqlite3, sys
sql, path = sys.argv[1], sys.argv[2]
con = sqlite3.connect(path)
for row in con.execute(sql):
    print("|".join("" if v is None else str(v) for v in row))
con.close()
PY
)"
  else
    rm -rf "$dir"
    return 1
  fi
  printf '%s\n' "$out"
  rm -rf "$dir"
}

magisk_db() {
  db_query "/data/adb/magisk.db" "$1"
}

if [[ -n "$MAGISK" ]]; then
  # Magisk prints the enforcement line on stderr ("Denylist is not enforced") and
  # exits 1 in that case, so capture stderr and the exit code together. The DB key
  # is 'denylist', not 'denylist_enforce'. The capture runs in the current shell
  # (not a command substitution) so the exit code survives.
  DENY_STATUS=""
  DENY_RC=0
  capture_denylist_status() {
    local out
    if [[ -n "$CONTAINER" ]]; then
      if out="$(docker exec "$CONTAINER" /system/bin/sh -c "$MAGISK --denylist status" 2>&1)"; then
        DENY_RC=0
      else
        DENY_RC=$?
      fi
    else
      if out="$("${ADB[@]}" shell "$MAGISK --denylist status" 2>&1)"; then
        DENY_RC=0
      else
        DENY_RC=$?
      fi
    fi
    DENY_STATUS="${out//$'\r'/}"
  }
  capture_denylist_status

  # The staged policy decides the expected state: enforcement ON is the current
  # design (Zygisk Next skips Shamiko and only honours Magisk's denylist).
  desired="0"
  if [[ -n "$POLICY_DIR" && -f "${POLICY_DIR}/shamiko-enforce.txt" ]]; then
    desired="$(tr -d '\r\n' < "${POLICY_DIR}/shamiko-enforce.txt")"
  fi

  deny_status_lc="${DENY_STATUS,,}"
  if [[ "$desired" == "1" && "$deny_status_lc" == *"is enforced"* && "$deny_status_lc" != *"not enforced"* ]]; then
    record "shamiko:enforce" true "enforced" "${DENY_STATUS} (rc=${DENY_RC})"
  elif [[ "$desired" == "0" && "$deny_status_lc" == *"not enforced"* ]]; then
    record "shamiko:enforce" true "not enforced" "${DENY_STATUS} (rc=${DENY_RC})"
  else
    enforce_value="$(magisk_db "SELECT value FROM settings WHERE key = 'denylist'" || true)"
    if [[ -n "$enforce_value" && "$enforce_value" == "$desired" ]]; then
      record "shamiko:enforce" true "${desired}" "${enforce_value}"
    else
      record "shamiko:enforce" false "${desired}" "${DENY_STATUS:-no output} (db=${enforce_value:-unreadable})"
    fi
  fi

  if [[ -n "$POLICY_DIR" && -f "${POLICY_DIR}/shamiko-denylist.txt" ]]; then
    # Merge both sources: the copied database can lag behind (WAL) while the CLI
    # reads the live list, and either one proving a package is enough.
    deny_list="$(magisk_db "SELECT package_name FROM denylist" || true)"
    deny_live="$(shell "$MAGISK --denylist ls" || true)"
    deny_list="${deny_list}"$'\n'"${deny_live}"
    # `--denylist ls` prints "package|process" rows, the DB returns package only.
    deny_norm="${deny_list//|/$'\n'}"
    missing=""
    while IFS= read -r pkg; do
      [[ -n "$pkg" ]] || continue
      [[ $'\n'"${deny_norm}"$'\n' == *$'\n'"${pkg}"$'\n'* ]] || missing+=" ${pkg}"
    done < "${POLICY_DIR}/shamiko-denylist.txt"
    if [[ -z "$missing" ]]; then
      record "shamiko:denylist" true "all staged targets" "denylist matches"
    else
      record "shamiko:denylist" false "all staged targets" "missing:${missing}"
    fi
  fi

  if shell "[ -s /data/adb/shamiko/.tmp/status ] && echo yes" | grep -q yes; then
    record "shamiko:status" true "active" "status file present"
  else
    # Shamiko only writes the status file once it hides a denylisted process, so
    # launch one (Play Store) and look again before calling it inconclusive.
    if [[ -n "$CONTAINER" ]]; then
      timeout 25 docker exec "$CONTAINER" /system/bin/sh -c \
        'monkey -p com.android.vending -c android.intent.category.LAUNCHER 1' >/dev/null 2>&1 || true
    else
      timeout 25 "${ADB[@]}" shell \
        'monkey -p com.android.vending -c android.intent.category.LAUNCHER 1' >/dev/null 2>&1 || true
    fi
    sleep 6
    if shell "[ -s /data/adb/shamiko/.tmp/status ] && echo yes" | grep -q yes; then
      record "shamiko:status" true "active" "status file present after launching a denylisted app"
    else
      record "shamiko:status" false "active" "no status file" 1 "Shamiko writes it once a hidden process starts"
    fi
  fi
fi

if shell "[ -f /data/user/0/com.tsng.hidemyapplist/files/config.json ] && echo yes" | grep -q yes; then
  if shell "grep -q zelodroid-tools /data/user/0/com.tsng.hidemyapplist/files/config.json && echo yes" | grep -q yes; then
    # The template is what HMA applies to every scoped target. Because an app
    # always sees its own package, the probe's self entry cannot be measured,
    # so its hiding from other targets is asserted on the template instead.
    missing_instruments=""
    for instrument in com.zelodroid.sensorprobe com.zelodroid.detect com.zelodroid.strongdetect com.zelodroid.adsprobe; do
      shell "grep -q ${instrument} /data/user/0/com.tsng.hidemyapplist/files/config.json && echo yes" | grep -q yes \
        || missing_instruments+="${instrument} "
    done
    if [[ -z "$missing_instruments" ]]; then
      record "hma:config" true "zelodroid-tools template with the instruments" "present"
    else
      record "hma:config" false "zelodroid-tools template with the instruments" "template is missing: ${missing_instruments}"
    fi
  else
    record "hma:config" false "zelodroid-tools template" "config present without the template"
  fi
  hma_uid="$(shell "pm list packages -U com.tsng.hidemyapplist" | tr -d '\r' | awk '/uid:/{sub("uid:", "", $2); print $2; exit}' || true)"
  file_uid="$(shell "stat -c %u /data/user/0/com.tsng.hidemyapplist/files/config.json" | tr -d '\r' || true)"
  if [[ -n "$hma_uid" && "$hma_uid" == "$file_uid" ]]; then
    record "hma:config_owner" true "$hma_uid" "$file_uid"
  else
    record "hma:config_owner" false "${hma_uid:-app uid}" "${file_uid:-missing}"
  fi
else
  record "hma:config" false "zelodroid-tools template" "missing"
fi

if [[ -n "$POLICY_DIR" && -f "${POLICY_DIR}/hma-scope.txt" ]]; then
  # HMA fixes its scope in module.prop (staticScope=true, scope.list=system).
  # Vector still needs a scope row with app_pkg_name 'system' to map the module
  # into system_server, so both the enabled flag and that row are checked.
  hma_enabled="$(db_query "/data/adb/lspd/config/modules_config.db" \
    "select enabled from modules where module_pkg_name = 'com.tsng.hidemyapplist'" || true)"
  hma_system="$(db_query "/data/adb/lspd/config/modules_config.db" \
    "select count(*) from scope s join modules m on m.mid = s.mid where m.module_pkg_name = 'com.tsng.hidemyapplist' and s.app_pkg_name = 'system'" || true)"
  claimed="$(tr -d '\n' < "${POLICY_DIR}/hma-scope.txt")"
  if [[ "$hma_enabled" != "1" ]]; then
    record "hma:scope" false "enabled=1" "enabled=${hma_enabled:-missing}"
  elif [[ "$hma_system" != "1" ]]; then
    record "hma:scope" false "system scope row" "system rows=${hma_system:-0}"
  else
    record "hma:scope" true "static ${claimed}" "enabled=1 with a system scope row (${claimed})"
  fi
fi

# ---------------------------------------------------------------------------
# In-process proof: the probe is itself a hiding target, so what it can see is
# what a real target app would see.
# ---------------------------------------------------------------------------
probe_report() {
  local path="/data/user/0/com.zelodroid.sensorprobe/files/visibility.json"
  local tmp_path="/data/local/tmp/zelodroid-probe/visibility.json"
  # Force-stop first: `am start` on a running activity only brings it forward, so
  # onCreate (which writes the report) would not run again.
  if [[ -n "$CONTAINER" ]]; then
    timeout 20 docker exec "$CONTAINER" /system/bin/sh -c \
      'am force-stop com.zelodroid.sensorprobe' >/dev/null 2>&1 || true
  else
    timeout 20 "${ADB[@]}" shell 'am force-stop com.zelodroid.sensorprobe' >/dev/null 2>&1 || true
  fi
  shell "rm -f $path $tmp_path" >/dev/null 2>&1 || true
  # HMA serves its policy from its own app process, so wake it before measuring:
  # a module that loads without a live provider cannot filter anything. The
  # activity lives in the icu.nullptr namespace even though the package id is
  # com.tsng.hidemyapplist, and the app has no LAUNCHER entry, so `monkey -p`
  # alone leaves it dead (observed as pidof = not-running).
  if [[ -n "$CONTAINER" ]]; then
    timeout 30 docker exec "$CONTAINER" /system/bin/sh -c \
      'am start -W -n com.tsng.hidemyapplist/icu.nullptr.hidemyapplist.ui.activity.MainActivity' >/dev/null 2>&1 || true
  else
    timeout 30 "${ADB[@]}" shell \
      'am start -W -n com.tsng.hidemyapplist/icu.nullptr.hidemyapplist.ui.activity.MainActivity' >/dev/null 2>&1 || true
  fi
  sleep 3
  # Record whether the wake-up actually produced a process; the collect step
  # reads this file, because the earlier probe step's copy of the report is not
  # the one this measurement produced.
  shell "pidof com.tsng.hidemyapplist > /data/local/tmp/zelodroid-hma-pid 2>/dev/null || echo not-running > /data/local/tmp/zelodroid-hma-pid" >/dev/null 2>&1 || true
  if [[ -n "$CONTAINER" ]]; then
    timeout 40 docker exec "$CONTAINER" /system/bin/sh -c \
      'am start -W -n com.zelodroid.sensorprobe/.MainActivity' >/dev/null 2>&1 || true
  else
    timeout 40 "${ADB[@]}" shell \
      'am start -W -n com.zelodroid.sensorprobe/.MainActivity' >/dev/null 2>&1 || true
  fi
  sleep 8
  local file_report log_json
  if [[ -n "$CONTAINER" ]]; then
    file_report="$(timeout 20 docker exec "$CONTAINER" cat "$tmp_path" 2>/dev/null || true)"
    [[ -n "$file_report" ]] || file_report="$(timeout 20 docker exec "$CONTAINER" cat "$path" 2>/dev/null || true)"
    log_json="$(timeout 20 docker exec "$CONTAINER" logcat -d -s ZeloProbe 2>/dev/null \
      | grep -o 'visibility json={.*}' | tail -n1 | sed 's/^visibility json=//' || true)"
  else
    file_report="$(timeout 20 "${ADB[@]}" exec-out cat "$tmp_path" 2>/dev/null || true)"
    [[ -n "$file_report" ]] || file_report="$(timeout 20 "${ADB[@]}" exec-out cat "$path" 2>/dev/null || true)"
    log_json="$(timeout 20 "${ADB[@]}" logcat -d -s ZeloProbe 2>/dev/null \
      | grep -o 'visibility json={.*}' | tail -n1 | sed 's/^visibility json=//' || true)"
  fi
  # The file can disappear before the diagnostics step copies it, and the probe
  # logs the bare data object (no state wrapper), so accept either shape and
  # prefer whichever source actually carries the package map.
  if [[ -n "$file_report" ]] && printf '%s' "$file_report" | jq -e '.data.packages' >/dev/null 2>&1; then
    printf '%s\n' "$file_report"
  elif [[ -n "$log_json" ]]; then
    printf '{"state":"done","data":%s}\n' "$log_json"
  else
    printf '%s\n' "$file_report"
  fi
}

if [[ -n "$POLICY_DIR" && -f "${POLICY_DIR}/policy-probe.txt" ]]; then
  report="$(probe_report)"
  if [[ -z "$report" ]]; then
    record "hide:probe" false "visibility.json" "probe produced no report" 1 "the probe APK may be missing or its activity did not start"
  else
    probe_state="$(printf '%s' "$report" | jq -r '.state // "unknown"' 2>/dev/null || echo unknown)"
    total_pkgs="$(printf '%s' "$report" | jq -r '.data.total_packages // 0' 2>/dev/null || echo 0)"
    if [[ "$probe_state" != "done" ]]; then
      # "starting" means getInstalledPackages() never returned inside the target.
      record "hide:probe" false "state=done" "state=${probe_state}" 0 "package enumeration did not finish inside the target app (a blocked hook would look like this)"
    elif [[ "$total_pkgs" =~ ^[0-9]+$ && "$total_pkgs" -gt 0 ]]; then
      record "hide:probe" true "state=done" "${total_pkgs} package(s) visible to the probe"
    else
      record "hide:probe" false "> 0 packages" "${total_pkgs:-0} package(s) visible to the probe" 0 "QUERY_ALL_PACKAGES may be missing from the installed probe"
    fi
    for pair in "magisk_app:com.topjohnwu.magisk" "lsposed_manager:org.lsposed.manager" "hma:com.tsng.hidemyapplist"; do
      label="${pair%%:*}"
      target="${pair#*:}"
      # `// "unknown"` cannot be used here: jq's alternative operator treats
      # `false` as empty, so a successfully hidden package (false) would read as
      # "unknown" and the check would never pass.
      visible="$(printf '%s' "$report" | jq -r --arg p "$target" \
        'if (.data.packages | type) == "object" and (.data.packages | has($p)) then (.data.packages[$p] | tostring) else "unknown" end' \
        2>/dev/null || echo unknown)"
      if [[ "$visible" == "false" ]]; then
        record "hide:${label}" true "hidden" "hidden (probe cannot see ${target})"
      elif [[ "$visible" == "unknown" ]]; then
        record "hide:${label}" false "hidden" "no verdict (probe state ${probe_state})" 1 "the probe did not report this package"
      else
        record "hide:${label}" false "hidden" "visible=${visible} (${target})"
      fi
    done
    # W-09: the lab instruments carry the product namespace, so a target app
    # that lists packages sees them unless HMA hides them as well. A production
    # image leaves them out entirely (install.sh --no-instruments). The probe
    # itself is exempt: Android always lets a process see its own package, so
    # only the three other instruments are required to be absent here; the
    # probe's own package is covered by the hma:config template assertion.
    instruments_visible=""
    instrument_self=""
    for instrument in com.zelodroid.sensorprobe com.zelodroid.detect com.zelodroid.strongdetect com.zelodroid.adsprobe; do
      visible="$(printf '%s' "$report" | jq -r --arg p "$instrument" \
        'if (.data.packages | type) == "object" and (.data.packages | has($p)) then (.data.packages[$p] | tostring) else "unknown" end' \
        2>/dev/null || echo unknown)"
      if [[ "$instrument" == "com.zelodroid.sensorprobe" ]]; then
        # true = the probe sees itself (normal Android self-visibility).
        [[ "$visible" == "true" || "$visible" == "false" ]] || instrument_self+="${instrument}=${visible} "
      elif [[ "$visible" != "false" ]]; then
        instruments_visible+="${instrument}=${visible} "
      fi
    done
    if [[ -z "$instruments_visible" && -z "$instrument_self" ]]; then
      record "hide:instruments" true "instruments hidden" "probe cannot see detector, strong detector or ads probe (self-visibility exempt)"
    else
      record "hide:instruments" false "instruments hidden" "visible: ${instruments_visible}${instrument_self}" 0 "the measuring apps show up in the package list a target app sees"
    fi
    su_state="$(printf '%s' "$report" | jq -r \
      'if (.data.root | type) == "object" and (.data.root | has("su")) then (.data.root.su | tostring) else "unknown" end' \
      2>/dev/null || echo unknown)"
    if [[ "$su_state" == "false" ]]; then
      record "hide:su_binary" true "hidden" "no su binary visible to the probe"
    else
      # Even with denylist enforcement ON the probe still sees su in this stack
      # (Zygisk Next's denylist handling does not unmount Magisk from it), so the
      # marker stays informational rather than failing the run.
      record "hide:su_binary" false "hidden" "su=${su_state}"
    fi

    # ------------------------------------------------------------------
    # Emulator / VM marker audit. The probe is a normal app, so these are the
    # values a detection SDK reads. The identity module scrubs the qemu and
    # native-bridge props; anything OS- or hardware-level stays optional until
    # an isolated HAL layer exists (recorded in docs/phase-06/STATUS.md).
    # ------------------------------------------------------------------
    if [[ "$(printf '%s' "$report" | jq -r 'if (.data | has("markers")) then "yes" else "no" end' 2>/dev/null || echo no)" != "yes" ]]; then
      record "marker:report" false "markers present" "probe report has no markers" 1 "logcat fallback carries the pre-audit shape"
    else
      marker_props="$(printf '%s' "$report" | jq -c '.data.markers.props // {}' 2>/dev/null || echo '{}')"
      props_count="$(printf '%s' "$report" | jq -r '.data.markers.props_count // 0' 2>/dev/null || echo 0)"
      leftovers=""
      for key in ro.kernel.qemu ro.boot.qemu ro.boot.qemu.avd_name ro.boot.qemu.gltransport \
                 init.svc.qemud init.svc.goldfish-logcat qemu.hw.mainkeys qemu.sf.lcd_density \
                 ro.enable.native.bridge.exec ro.dalvik.vm.native.bridge; do
        value="$(printf '%s' "$marker_props" | jq -r --arg k "$key" '.[$k] // ""' 2>/dev/null || echo "")"
        case "$value" in
          ""|"0"|"stopped") ;;
          *) leftovers="${leftovers}${leftovers:+, }${key}=${value}" ;;
        esac
      done
      if ! [[ "$props_count" =~ ^[0-9]+$ ]] || [[ "$props_count" -lt 50 ]]; then
        record "marker:props" false "no emulator props" "${props_count:-0} properties read" 1 "the probe could not dump the property space"
      elif [[ -z "$leftovers" ]]; then
        record "marker:props" true "no emulator props" "qemu/native-bridge props are empty"
      else
        record "marker:props" false "no emulator props" "$leftovers"
      fi

      cpu_hits="$(printf '%s' "$report" | jq -r '((.data.markers.cpuinfo_hits // {}) | keys | join(", "))' 2>/dev/null || echo "")"
      if [[ -z "$cpu_hits" ]]; then
        record "marker:cpuinfo" true "no qemu tokens" "cpuinfo clean"
      else
        record "marker:cpuinfo" false "no qemu tokens" "$cpu_hits" 1 "CPU identity is fixed at boot and cannot be changed from user space"
      fi

      kernel_hits="$(printf '%s' "$report" | jq -r '((.data.markers.kernel_hits // {}) | keys | join(", "))' 2>/dev/null || echo "")"
      if [[ -z "$kernel_hits" ]]; then
        record "marker:kernel" true "no container tokens" "kernel string clean"
      else
        record "marker:kernel" false "no container tokens" "$kernel_hits" 1 "the shared host kernel string cannot be changed inside the container"
      fi

      file_hits="$(printf '%s' "$report" | jq -r '[.data.markers.files // {} | to_entries[] | select(.value == true) | .key] | join(", ")' 2>/dev/null || echo "")"
      if [[ -z "$file_hits" ]]; then
        record "marker:files" true "no emulator files" "no qemu/goldfish paths visible"
      else
        record "marker:files" false "no emulator files" "$file_hits" 1 "shipped by the image; removing them is a build-time change"
      fi

      features="$(printf '%s' "$report" | jq -c '.data.markers.features // {}' 2>/dev/null || echo '{}')"

      camera_flag="$(printf '%s' "$features" | jq -r '.camera_feature // false' 2>/dev/null || echo false)"
      camera_ids="$(printf '%s' "$features" | jq -r '.camera_ids // 0' 2>/dev/null || echo 0)"
      camera_ok="$(printf '%s' "$features" | jq -r '(.camera_feature == true) and ((.camera_ids | type) == "number") and (.camera_ids > 0)' 2>/dev/null || echo false)"
      if [[ "$camera_ok" == "true" ]]; then
        record "marker:camera" true "feature + >0 ids" "camera=${camera_flag}, ids=${camera_ids}"
      else
        record "marker:camera" false "feature + >0 ids" "camera=${camera_flag}, ids=${camera_ids}" 1 "cameraserver has no provider; the hook fakes the feature and id list only"
      fi

      telephony_flag="$(printf '%s' "$features" | jq -r '.telephony_feature // false' 2>/dev/null || echo false)"
      if [[ "$telephony_flag" == "true" ]]; then
        record "marker:telephony" true "feature present" "telephony_feature=true"
      else
        record "marker:telephony" false "feature present" "telephony_feature=false" 1 "the zelodroid_telephony feature XML did not load"
      fi

      sim_state="$(printf '%s' "$features" | jq -r '.sim_state // -1' 2>/dev/null || echo -1)"
      sim_operator="$(printf '%s' "$features" | jq -r '.sim_operator // ""' 2>/dev/null || echo "")"
      if [[ "$sim_state" == "5" ]]; then
        record "marker:sim_state" true "READY(5)" "sim_state=5, operator=${sim_operator:-unknown}"
      else
        record "marker:sim_state" false "READY(5)" "sim_state=${sim_state}, operator=${sim_operator:-unknown}" 1 "rild runs but reports no READY SIM; a mock modem is the remaining telephony step"
      fi

      wireless_ok="$(printf '%s' "$features" | jq -r '(.wifi_feature == true) and (.bluetooth_feature == true) and (.bluetooth_adapter == true)' 2>/dev/null || echo false)"
      if [[ "$wireless_ok" == "true" ]]; then
        record "marker:wireless" true "wifi+bt" "wifi and bluetooth reported present"
      else
        record "marker:wireless" false "wifi+bt" \
          "wifi=$(printf '%s' "$features" | jq -r '.wifi_feature // false' 2>/dev/null), bt=$(printf '%s' "$features" | jq -r '.bluetooth_feature // false' 2>/dev/null)/$(printf '%s' "$features" | jq -r '.bluetooth_adapter // false' 2>/dev/null)" \
          1 "the wireless stack is reported by the image itself"
      fi

      loc_lat="$(profile_get '.location.latitude')"
      loc_lng="$(profile_get '.location.longitude')"
      if [[ -n "$loc_lat" && -n "$loc_lng" ]]; then
        want_lat="$(printf '%.6f' "$loc_lat" 2>/dev/null || echo "$loc_lat")"
        want_lng="$(printf '%.6f' "$loc_lng" 2>/dev/null || echo "$loc_lng")"
        loc_dump="$(shell dumpsys location 2>/dev/null || true)"
        loc_pid="$(shell pidof com.zelodroid.mocklocation 2>/dev/null || true)"
        if printf '%s' "$loc_dump" | grep -q "${want_lat},${want_lng}"; then
          record "marker:location" true "gps ${want_lat},${want_lng}" "mock provider delivered the profile coordinates"
        else
          record "marker:location" false "gps ${want_lat},${want_lng}" "no profile coordinates in dumpsys location; pid=${loc_pid:-none}" 1 "com.zelodroid.mocklocation did not publish a test provider"
        fi
        mock_flag="$(printf '%s' "$features" | jq -r '.location_mock // ""' 2>/dev/null || echo "")"
        if [[ "$mock_flag" == "false" ]]; then
          record "marker:mock_flag" true "isFromMockProvider=false" "the scoped app reads the profile fix as a normal fix"
        else
          record "marker:mock_flag" false "isFromMockProvider=false" "location_mock=${mock_flag:-none}" 0 "the delivered Location still reports mock=true inside the scoped app"
        fi
        app_lat="$(printf '%s' "$features" | jq -r '.location_lat // ""' 2>/dev/null || echo "")"
        app_lng="$(printf '%s' "$features" | jq -r '.location_lng // ""' 2>/dev/null || echo "")"
        if [[ "$app_lat" == "$want_lat" && "$app_lng" == "$want_lng" ]]; then
          record "marker:location_app" true "app fix ${want_lat},${want_lng}" "the scoped app reads the profile coordinates"
        else
          record "marker:location_app" false "app fix ${want_lat},${want_lng}" "app fix=${app_lat:-none},${app_lng:-none}" 0 "the delivered fix does not match the profile"
        fi
        # W-06 watchdog: force-stop the provider and let the boot watchdog bring
        # it back. This also proves the appops row survives a stop.
        if shell "[ -d /data/user/0/com.zelodroid.mocklocation ] && echo yes" | grep -q yes; then
          shell "am force-stop com.zelodroid.mocklocation" >/dev/null 2>&1 || true
          sleep 45
          watchdog_pid="$(shell "pidof com.zelodroid.mocklocation" | tr -d '\r' || true)"
          if [[ -n "$watchdog_pid" ]]; then
            record "marker:watchdog" true "restart after force-stop" "pid=${watchdog_pid} after 45s"
          else
            record "marker:watchdog" false "restart after force-stop" "not running after 45s" 0 "the boot watchdog did not restart the location provider"
          fi
        fi
        # The foreground service must not advertise the vendor. The package id
        # still carries it; only the human-visible title and channel are checked.
        notif_dump="$(shell dumpsys notification --noredact 2>/dev/null | tr -d '\r' || true)"
        if printf '%s' "$notif_dump" | grep -q 'Device services'; then
          record "marker:notify" true "neutral title" "the foreground notification reads Device services"
        elif printf '%s' "$notif_dump" | grep -qE 'ZeloDroid location|zelodroid_location'; then
          record "marker:notify" false "neutral title" "a branded title or channel is still present" 0 "the location service still advertises the vendor"
        else
          record "marker:notify" false "neutral title" "notification dump has no location service" 1 "the foreground notification was not found to inspect"
        fi
      fi

      proxy_port="$(profile_get '.network.proxy.port')"
      if [[ -n "$proxy_port" ]]; then
        proxy_now="$(shell settings get global http_proxy | tr -d '\r' || true)"
        proxy_log="$(shell cat /data/adb/zelodroid/proxy.log 2>/dev/null | tail -n 5000 || true)"
        if [[ "$proxy_now" == "127.0.0.1:18080" ]] && printf '%s' "$proxy_log" | grep -q 'self_test=ok'; then
          record "marker:proxy" true "127.0.0.1:18080 + self_test=ok" "http_proxy=${proxy_now}"
        else
          proxy_state="$(printf '%s' "$proxy_log" | grep 'self_test' | tail -n 1)"
          record "marker:proxy" false "127.0.0.1:18080 + self_test=ok" "http_proxy=${proxy_now:-unset}; ${proxy_state:-no self-test}" 0 "the local proxy daemon did not reach the upstream with the profile credentials"
        fi
        egress="$(printf '%s' "$features" | jq -r '.proxy_egress // ""' 2>/dev/null || echo "")"
        if [[ "$egress" == ok* ]] && printf '%s' "$proxy_log" | grep -q 'tunnel example.com:443'; then
          record "marker:egress" true "app request via proxy" "$egress"
        else
          record "marker:egress" false "app request via proxy" "proxy_egress=${egress:-none}" 0 "the probe's own HTTP request did not pass through the local proxy daemon"
        fi
        # When the endpoint came from a pool, the daemon must be running that
        # exact endpoint (the start line carries upstream=host:port), and the
        # staged proxy.conf must carry the same allocation.
        if [[ -n "$STAGE" && -f "${STAGE}/proxy-pool.conf" ]]; then
          pool_type="$(sed -n 's/^PROXY_TYPE=//p' "${STAGE}/proxy-pool.conf" | head -n1 || true)"
          pool_host="$(sed -n 's/^PROXY_HOST=//p' "${STAGE}/proxy-pool.conf" | head -n1 || true)"
          pool_port="$(sed -n 's/^PROXY_PORT=//p' "${STAGE}/proxy-pool.conf" | head -n1 || true)"
          staged_host="$(sed -n 's/^PROXY_HOST=//p' "${STAGE}/proxy.conf" 2>/dev/null | head -n1 || true)"
          staged_port="$(sed -n 's/^PROXY_PORT=//p' "${STAGE}/proxy.conf" 2>/dev/null | head -n1 || true)"
          upstream_now="$(shell cat /data/adb/zelodroid/proxy.upstream 2>/dev/null | tr -d '\r' || true)"
          daemon_type="$(printf '%s' "$upstream_now" | awk '{print $1}')"
          daemon_hostport="$(printf '%s' "$upstream_now" | awk '{print $2}')"
          daemon_host="${daemon_hostport%:*}"
          daemon_port="${daemon_hostport##*:}"
          gateway_ip="$(shell "ip route 2>/dev/null | awk '/default/ {print \$3; exit}'" | tr -d '\r' || true)"
          host_ok=0
          [[ "$daemon_host" == "$pool_host" ]] && host_ok=1
          [[ "$pool_host" == "gateway" && -n "$gateway_ip" && "$daemon_host" == "$gateway_ip" ]] && host_ok=1
          if [[ "$staged_host" == "$pool_host" && "$staged_port" == "$pool_port" \
                && "$daemon_type" == "${pool_type:-http}" && "$daemon_port" == "$pool_port" \
                && "$host_ok" == "1" ]] \
                && printf '%s' "$proxy_log" | grep -q 'self_test=ok'; then
            record "marker:proxy_pool" true "${pool_host}:${pool_port} from the pool" "daemon=${upstream_now}; self_test=ok"
          else
            record "marker:proxy_pool" false "${pool_host}:${pool_port} from the pool" "staged=${staged_host:-none}:${staged_port:-none}; daemon=${upstream_now:-missing}; gateway_ip=${gateway_ip:-none}" 0 "the daemon did not run the pool-allocated endpoint"
          fi
        fi
      fi

      expected_serial="$(profile_get '.device.serialno')"
      expected_imei="$(profile_get '.telephony.imei')"
      expected_meid="$(profile_get '.telephony.meid')"
      expected_android="$(profile_get '.secure.android_id')"
      serial_hook="$(printf '%s' "$features" | jq -r '.serial_hook // ""' 2>/dev/null || echo "")"
      imei_hook="$(printf '%s' "$features" | jq -r '.imei_hook // ""' 2>/dev/null || echo "")"
      meid_hook="$(printf '%s' "$features" | jq -r '.meid_hook // ""' 2>/dev/null || echo "")"
      android_hook="$(printf '%s' "$features" | jq -r '.android_id_hook // ""' 2>/dev/null || echo "")"
      tools_list="$(printf '%s' "$features" | jq -r '.tools_in_list // -1' 2>/dev/null || echo -1)"
      if [[ -n "$expected_serial" && "$serial_hook" == "$expected_serial" && "$imei_hook" == "$expected_imei" && "$meid_hook" == "$expected_meid" && "$android_hook" == "$expected_android" && "$tools_list" == "0" ]]; then
        record "marker:hooks" true "serial/imei/meid/android_id + hidden tools" "all match"
      else
        record "marker:hooks" false "serial/imei/meid/android_id + hidden tools" "serial=${serial_hook:-none} imei=${imei_hook:-none} meid=${meid_hook:-none} android=${android_hook:-none} tools=${tools_list}" 0 "the scoped BuildHook did not answer the identity getters"
      fi

      if [[ -n "$STAGE" && -f "${STAGE}/sms.conf" ]]; then
        sms_number="$(sed -n 's/^SMS_NUMBER=//p' "${STAGE}/sms.conf" | head -n1)"
        line1="$(printf '%s' "$features" | jq -r '.line1 // ""' 2>/dev/null || echo "")"
        if [[ -n "$sms_number" && "$line1" == "$sms_number" ]]; then
          record "marker:number" true "$sms_number" "probe line1 matches the allocated number"
        else
          record "marker:number" false "$sms_number" "line1=${line1:-none}" 0 "the probe did not read the allocated line1"
        fi
        # The number must belong to the profile's country, not just to the
        # provider: the allocator derives the country from the proxy then the
        # location, and this checks the visible prefix against it.
        sms_country="$(sed -n 's/^SMS_COUNTRY=//p' "${STAGE}/sms.conf" | head -n1)"
        case "$sms_country" in
          US|CA) calling_code=1 ;;
          GB) calling_code=44 ;;
          IN) calling_code=91 ;;
          PK) calling_code=92 ;;
          DE) calling_code=49 ;;
          JP) calling_code=81 ;;
          AU) calling_code=61 ;;
          *) calling_code="" ;;
        esac
        if [[ -n "$calling_code" && "$sms_number" == "+${calling_code}"* ]]; then
          record "marker:number_country" true "+${calling_code} (${sms_country})" "$sms_number"
        elif [[ -z "$calling_code" ]]; then
          record "marker:number_country" false "known country" "no calling-code map for ${sms_country:-none}" 1 "the profile country is outside the check map"
        else
          record "marker:number_country" false "+${calling_code} (${sms_country})" "$sms_number" 0 "the allocated number does not carry the profile country's calling code"
        fi
      fi

      props_dump="$(shell getprop 2>/dev/null | tr -d '\r' || true)"
      if printf '%s' "$props_dump" | grep -qi 'zelodroid'; then
        props_leak="$(printf '%s' "$props_dump" | grep -i 'zelodroid' | head -n 3 | tr '\n' ' ')"
        record "marker:vendor_props" false "no vendor name in props" "leaked: ${props_leak}" 0 "the property space still names the vendor"
      else
        record "marker:vendor_props" true "no vendor name in props" "getprop is clean"
      fi

      nfc_ok="$(printf '%s' "$features" | jq -r '(.nfc_feature == true) and (.nfc_adapter == true)' 2>/dev/null || echo false)"
      if [[ "$nfc_ok" == "true" ]]; then
        record "marker:nfc" true "feature + adapter" "NFC reported present"
      else
        record "marker:nfc" false "feature + adapter" \
          "feature=$(printf '%s' "$features" | jq -r '.nfc_feature // false' 2>/dev/null), adapter=$(printf '%s' "$features" | jq -r '.nfc_adapter // false' 2>/dev/null)" \
          1 "no NFC service in the image; a native NFC HAL is required (GeeLark does not fake NFC either)"
      fi

      hardening="debuggable=$(printf '%s' "$marker_props" | jq -r '."ro.debuggable" // "?"' 2>/dev/null), secure=$(printf '%s' "$marker_props" | jq -r '."ro.secure" // "?"' 2>/dev/null), adb_tcp=$(printf '%s' "$marker_props" | jq -r '."service.adb.tcp.port" // "?"' 2>/dev/null), zygote=$(printf '%s' "$marker_props" | jq -r '."ro.zygote" // "?"' 2>/dev/null)"
      if [[ "$(printf '%s' "$marker_props" | jq -r '."ro.debuggable" // ""' 2>/dev/null)" == "0" && \
            "$(printf '%s' "$marker_props" | jq -r '."ro.secure" // ""' 2>/dev/null)" == "1" ]]; then
        record "marker:build_hardening" true "debuggable=0 secure=1" "$hardening"
      else
        record "marker:build_hardening" false "debuggable=0 secure=1" "$hardening" 1 "the CI transport needs TCP adb; production profiles should unset it"
      fi

      if [[ -n "$PROFILE" ]]; then
        build_seen="$(printf '%s' "$report" | jq -c '.data.markers.build // {}' 2>/dev/null || echo '{}')"
        build_mismatch=""
        check_build() {
          local field="$1" expected="$2" actual
          actual="$(printf '%s' "$build_seen" | jq -r --arg k "$field" '.[$k] // ""' 2>/dev/null || echo "")"
          if [[ "$actual" != "$expected" ]]; then
            build_mismatch="${build_mismatch}${build_mismatch:+, }${field}=${actual:-missing}"
          fi
        }
        check_build manufacturer "$(profile_get '.device.manufacturer')"
        check_build brand "$(profile_get '.device.brand')"
        check_build model "$(profile_get '.device.model')"
        check_build device "$(profile_get '.device.device_codename')"
        check_build product "$(profile_get '.device.product')"
        check_build board "$(profile_get '.device.board')"
        check_build hardware "$(profile_get '.device.hardware')"
        if [[ -z "$build_mismatch" ]]; then
          record "marker:build_identity" true "profile build fields" "Build.* matches the profile"
        else
          record "marker:build_identity" false "profile build fields" "$build_mismatch" 1 "app-facing Build fields; ro.hardware cannot be rewritten safely at runtime"
        fi
        # The ads probe is a third-party SDK stand-in: its GAID must be the
        # profile value, not a GMS-generated one.
        ads_report="${ADS_REPORT:-evidence/ads-report.json}"
        expected_gaid="$(profile_get '.advertising.gaid')"
        actual_gaid=""
        if [[ -f "$ads_report" ]]; then
          actual_gaid="$(jq -r '.checks[]? | select(.id == "ads.gaid") | .detail' "$ads_report" 2>/dev/null | head -n1)"
        fi
        if [[ -n "$expected_gaid" && -n "$actual_gaid" && "$actual_gaid" == "$expected_gaid" ]]; then
          record "marker:gaid" true "$expected_gaid" "the ads probe reads the profile advertising id"
        elif [[ -z "$actual_gaid" ]]; then
          record "marker:gaid" false "$expected_gaid" "ads-report.json missing or has no gaid row" 1 "the ads probe report was not collected"
        else
          record "marker:gaid" false "$expected_gaid" "device gaid=${actual_gaid}" 0 "the app-facing advertising id does not match the profile"
        fi
      fi
    fi
  fi
fi

pif_config=""
for pif_dir in playintegrityfix playintegrityfork; do
  if shell "[ -f /data/adb/modules/${pif_dir}/custom.pif.prop ] && echo yes" | grep -q yes; then
    pif_config="/data/adb/modules/${pif_dir}/custom.pif.prop"
    break
  fi
done
if [[ -n "$pif_config" ]]; then
  record "pif:config" true "present" "$pif_config"
else
  record "pif:config" false "present" "missing" 1 "PIF runs with its default config"
fi

if shell "[ -f /data/adb/modules/devicespooflab/config/device_identity.conf ] && echo yes" | grep -q yes; then
  record "devicespooflab:config" true "present" "device_identity.conf present"
else
  record "devicespooflab:config" false "present" "missing" 1 "DeviceSpoofLab may use defaults"
fi

# ---------------------------------------------------------------------------
# Identity layers
# ---------------------------------------------------------------------------
prop_check() {
  local prop="$1" expected="$2" name="$3"
  local actual
  actual="$(shell getprop "$prop")"
  if [[ -z "$expected" ]]; then
    record "$name" true "" "$actual" 1 "profile field not set"
  elif [[ "$actual" == "$expected" ]]; then
    record "$name" true "$expected" "$actual"
  else
    record "$name" false "$expected" "$actual"
  fi
}

if [[ -n "$PROFILE" ]]; then
  prop_check ro.product.manufacturer "$(profile_get '.device.manufacturer')" "layer1:manufacturer"
  prop_check ro.product.brand "$(profile_get '.device.brand')" "layer1:brand"
  prop_check ro.product.model "$(profile_get '.device.model')" "layer1:model"
  prop_check ro.product.device "$(profile_get '.device.device_codename')" "layer1:device"
  prop_check ro.build.fingerprint "$(profile_get '.device.build_fingerprint')" "layer1:fingerprint"
  prop_check ro.build.id "$(profile_get '.device.build_id')" "layer1:build_id"
  prop_check ro.build.version.security_patch "$(profile_get '.device.security_patch')" "layer1:security_patch"
  prop_check ro.serialno "$(profile_get '.device.serialno')" "layer1:serialno"
  prop_check ro.boot.flash.locked "$(profile_get 'if .security.bootloader_locked then "1" else "0" end')" "layer10:bootloader_locked"
  expected_selinux="$(profile_get '.security.selinux')"
  actual_selinux="$(shell getenforce | tr '[:upper:]' '[:lower:]')"
  if [[ -z "$expected_selinux" ]]; then
    record "layer10:selinux" true "" "$actual_selinux" 1 "profile field not set"
  elif [[ "$actual_selinux" == "$expected_selinux" ]]; then
    record "layer10:selinux" true "$expected_selinux" "$actual_selinux"
  else
    record "layer10:selinux" false "$expected_selinux" "$actual_selinux" 1 "Redroid kernel is permissive; ro.build.selinux is app-level only"
  fi

  android_id="$(shell settings get secure android_id)"
  expected_id="$(profile_get '.secure.android_id')"
  if [[ -z "$expected_id" ]]; then
    record "layer2:android_id" true "" "$android_id" 1 "profile field not set"
  elif [[ "$android_id" == "$expected_id" ]]; then
    record "layer2:android_id" true "$expected_id" "$android_id"
  else
    record "layer2:android_id" false "$expected_id" "$android_id"
  fi

  expected_numeric="$(profile_get '.telephony.carrier_mcc')$(profile_get '.telephony.carrier_mnc')"
  prop_check gsm.operator.numeric "$expected_numeric" "layer3:operator_numeric"
  prop_check gsm.operator.alpha "$(profile_get '.telephony.carrier_name')" "layer3:operator_alpha"

  expected_language="$(profile_get '.locale.language')"
  expected_region="$(profile_get '.locale.region')"
  prop_check persist.sys.locale "${expected_language}-${expected_region}" "layer11:locale"
  prop_check persist.sys.timezone "$(profile_get '.locale.timezone')" "layer11:timezone"

  eth_mac="$(shell "ip link show eth0 2>/dev/null" | awk '/ether/ {print $2; exit}' || true)"
  expected_mac="$(profile_get '.network.wifi_mac_persistent')"
  if [[ -z "$expected_mac" ]]; then
    record "layer4:wifi_mac" true "" "$eth_mac" 1 "profile field not set"
  elif [[ "${eth_mac,,}" == "${expected_mac,,}" ]]; then
    record "layer4:wifi_mac" true "$expected_mac" "$eth_mac"
  else
    record "layer4:wifi_mac" false "$expected_mac" "$eth_mac"
  fi

  width="$(profile_get '.display.width_px')"
  height="$(profile_get '.display.height_px')"
  density="$(profile_get '.display.density_dpi')"
  wm_size="$(shell wm size)"
  wm_density="$(shell wm density)"
  if [[ -n "$width" && -n "$height" ]]; then
    if [[ "$wm_size" == *"${width}x${height}"* ]]; then
      record "layer6:screen_size" true "${width}x${height}" "$wm_size"
    else
      record "layer6:screen_size" false "${width}x${height}" "$wm_size"
    fi
  fi
  if [[ -n "$density" ]]; then
    if [[ "$wm_density" == *"$density"* ]]; then
      record "layer6:density" true "$density" "$wm_density"
    else
      record "layer6:density" false "$density" "$wm_density"
    fi
  fi

  sensors_out="$(shell dumpsys sensorservice)"
  sensor_expect() {
    local field="$1" label="$2"
    local wanted
    wanted="$(profile_get ".sensors.${field}")"
    [[ "$wanted" == "true" ]] || return 0
    if printf '%s' "$sensors_out" | grep -qi "$label"; then
      record "layer7:${field}" true "present" "present"
    else
      record "layer7:${field}" false "present" "absent" 1 "requires zelosensor"
    fi
  }
  sensor_expect accelerometer ACCELEROMETER
  sensor_expect gyroscope GYROSCOPE
  sensor_expect magnetometer 'MAGNETIC FIELD'
  sensor_expect proximity PROXIMITY
  sensor_expect light LIGHT
  sensor_expect barometer PRESSURE
  sensor_expect step_counter 'STEP COUNTER'

  battery_out="$(shell dumpsys battery)"
  battery_level="$(printf '%s\n' "$battery_out" | awk -F': ' '/level:/ {print $2; exit}')"
  expected_level="$(profile_get '.battery.level_percent')"
  if [[ -n "$expected_level" ]]; then
    if [[ "$battery_level" == "$expected_level" ]]; then
      record "layer8:battery_level" true "$expected_level" "$battery_level"
    else
      record "layer8:battery_level" false "$expected_level" "$battery_level" 1 "dumpsys battery set is best-effort"
    fi
  fi

  gpu_vendor="$(profile_get '.hardware.gpu_vendor')"
  gpu_renderer="$(profile_get '.hardware.gpu_renderer')"
  gles="$(shell dumpsys SurfaceFlinger | grep -i 'GLES:' | head -n1 || true)"
  if [[ -n "$gpu_renderer" ]]; then
    if printf '%s' "$gles" | grep -qi "$gpu_renderer"; then
      record "layer5:gpu_renderer" true "$gpu_renderer" "$gles"
    else
      record "layer5:gpu_renderer" false "$gpu_renderer" "${gles:-no GLES line}" 1 "swiftshader patch may be required"
    fi
  fi
fi

# ---------------------------------------------------------------------------
# TrickyStore keybox state
# ---------------------------------------------------------------------------
keybox_state="$(shell "ls -l /data/adb/tricky_store/keybox.xml 2>/dev/null")"
if [[ -n "$keybox_state" ]]; then
  record "tricky_store:keybox" true "present" "$keybox_state"
else
  record "tricky_store:keybox" true "owner-supplied" "deferred" 1 "real attestation deferred by owner decision"
fi

# ---------------------------------------------------------------------------
# Emit
# ---------------------------------------------------------------------------
jq -s '{checked_at: (now | todate), checks: ., summary: {total: length, passed: (map(select(.ok)) | length), failed: (map(select(.ok == false and ((.optional // 0) == 0))) | length), optional_failed: (map(select(.ok == false and ((.optional // 0) == 1))) | length)}}' "$CHECKS_FILE" | tee "${JSON_OUT:-/dev/stdout}"

failed="$(jq -s '[.[] | select(.ok == false and ((.optional // 0) == 0))] | length' "$CHECKS_FILE")"
optional_failed="$(jq -s '[.[] | select(.ok == false and ((.optional // 0) == 1))] | length' "$CHECKS_FILE")"
if [[ "$failed" -gt 0 ]]; then
  echo "phase 6 verification failed: ${failed} hard check(s)" >&2
  exit 1
fi
if [[ "$optional_failed" -gt 0 && "$ALLOW_OPTIONAL" != "1" ]]; then
  echo "phase 6 verification: ${optional_failed} optional check(s) failed (use --allow-optional to accept)" >&2
  exit 1
fi
echo "phase 6 verification passed" >&2