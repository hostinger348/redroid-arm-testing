#!/usr/bin/env bash
# Phase 6 / Part 10.3b — prepare a profile volume for identity injection.
#
# Usage:
#   inject.sh --profile PROFILE.json --data PROFILE_DATA_DIR [--stage DIR]
#             [--module-dir DIR] [--keybox FILE] [--p256 FILE] [--validator BIN]
#
# What it writes:
#   <module-dir>/                            per-boot Magisk module. The default
#                                            is <data>/adb/modules/zelodroid_identity
#                                            (pre-created before boot); pass
#                                            --module-dir <stage>/module to stage
#                                            it for install.sh instead.
#   <stage>/                                 configs copied by modules/install.sh
#                                            after the Magisk modules are installed
#
# The six steps are implemented across the module scripts:
#   1 build props       post-fs-data.sh (resetprop, all partitions)
#   2 secure settings   service.sh (settings put) + settings XML note
#   3 telephony         post-fs-data.sh (resetprop)
#   4 network MACs      service.sh (ip link set eth0) + bluetooth props
#   5 sensors           stage/sensors.json consumed by zelosensor
#   6 battery/GAID/sec  service.sh (dumpsys battery, GMS adid settings)
set -euo pipefail

HERE="$(cd "$(dirname "$0")" && pwd)"
PROFILE=""
DATA=""
STAGE=""
KEYBOX=""
P256=""
VALIDATOR=""
SCHEMA="config/profile-schema.json"
MODULE_DIR_OVERRIDE=""

usage() { sed -n '2,20p' "$0" | sed 's/^# \{0,1\}//'; }

while [[ $# -gt 0 ]]; do
  case "$1" in
    --profile) PROFILE="${2:?--profile needs a file}"; shift 2 ;;
    --data) DATA="${2:?--data needs the profile data directory}"; shift 2 ;;
    --stage) STAGE="${2:?--stage needs a directory}"; shift 2 ;;
    --keybox) KEYBOX="${2:?--keybox needs a file}"; shift 2 ;;
    --p256) P256="${2:?--p256 needs a file}"; shift 2 ;;
    --validator) VALIDATOR="${2:?--validator needs a binary}"; shift 2 ;;
    --schema) SCHEMA="${2:?--schema needs a file}"; shift 2 ;;
    --module-dir) MODULE_DIR_OVERRIDE="${2:?--module-dir needs a directory}"; shift 2 ;;
    -h|--help) usage; exit 0 ;;
    *) echo "unknown argument: $1" >&2; usage >&2; exit 2 ;;
  esac
done

[[ -n "$PROFILE" ]] || { echo "--profile is required" >&2; exit 2; }
[[ -n "$DATA" ]] || { echo "--data is required" >&2; exit 2; }
command -v jq >/dev/null || { echo "jq is required" >&2; exit 1; }
jq -e . "$PROFILE" >/dev/null 2>&1 || {
  echo "runtime injection requires a JSON profile (YAML is for authoring; convert with profile-template)" >&2
  exit 1
}

if [[ -n "$VALIDATOR" ]]; then
  "$VALIDATOR" -schema "$SCHEMA" -profile "$PROFILE" -json >/dev/null || {
    echo "profile validation failed; run: $VALIDATOR -schema $SCHEMA -profile $PROFILE" >&2
    exit 1
  }
fi

get() { jq -r "if .profile then .profile else . end | $1 // empty" "$PROFILE"; }
require() {
  local value
  value="$(get "$1")"
  [[ -n "$value" ]] || { echo "profile is missing $1" >&2; exit 1; }
  printf '%s' "$value"
}

ANDROID="$(require '.android_version')"
MANUFACTURER="$(require '.device.manufacturer')"
BRAND="$(require '.device.brand')"
MODEL="$(require '.device.model')"
DEVICE="$(require '.device.device_codename')"
PRODUCT="$(require '.device.product')"
BOARD="$(require '.device.board')"
HARDWARE="$(require '.device.hardware')"
FINGERPRINT="$(require '.device.build_fingerprint')"
BUILD_ID="$(require '.device.build_id')"
BUILD_DISPLAY_ID="$(require '.device.build_display_id')"
BUILD_TYPE="$(require '.device.build_type')"
BUILD_TAGS="$(require '.device.build_tags')"
SECURITY_PATCH="$(require '.device.security_patch')"
SERIAL="$(require '.device.serialno')"

ANDROID_ID="$(require '.secure.android_id')"
BT_ADDRESS="$(require '.secure.bluetooth_address')"
IMEI="$(require '.telephony.imei')"
MEID="$(get '.telephony.meid')"
SIM_STATE="$(require '.telephony.sim_state')"
MCC="$(require '.telephony.carrier_mcc')"
MNC="$(require '.telephony.carrier_mnc')"
CARRIER="$(require '.telephony.carrier_name')"
WIFI_MAC="$(require '.network.wifi_mac_persistent')"
BT_MAC="$(require '.network.bluetooth_mac')"
WIDTH="$(require '.display.width_px')"
HEIGHT="$(require '.display.height_px')"
DENSITY="$(require '.display.density_dpi')"
BATTERY_LEVEL="$(require '.battery.level_percent')"
BATTERY_STATUS="$(require '.battery.status')"
BATTERY_HEALTH="$(require '.battery.health')"
BATTERY_TEMP="$(require '.battery.temperature_c')"
BATTERY_VOLTAGE="$(require '.battery.voltage_mv')"
GAID="$(require '.advertising.gaid')"
LANGUAGE="$(require '.locale.language')"
REGION="$(require '.locale.region')"
TIMEZONE="$(require '.locale.timezone')"
LOCATION_LAT="$(get '.location.latitude')"
LOCATION_LNG="$(get '.location.longitude')"
LOCATION_ACC="$(get '.location.accuracy_m')"
LOCATION_ALT="$(get '.location.altitude_m')"
LOCATION_COUNTRY="$(get '.location.country_code')"
PROXY_TYPE="$(get '.network.proxy.type')"
PROXY_HOST="$(get '.network.proxy.host')"
PROXY_PORT="$(get '.network.proxy.port')"
PROXY_USER="$(get '.network.proxy.username')"
PROXY_PASS="$(get '.network.proxy.password')"
PROXY_COUNTRY="$(get '.network.proxy.country_code')"
# A pool allocation overrides host/port/credentials while the profile keeps the
# country and type policy. Written by infra/proxy/pool.sh.
if [[ -n "$STAGE" && -f "${STAGE}/proxy-pool.conf" ]]; then
  # shellcheck disable=SC1090
  . "${STAGE}/proxy-pool.conf"
fi
SENSOR_SEED="$(require '.sensors.noise_seed')"

flag() { if [[ "$1" == "true" ]]; then echo 1; else echo 0; fi; }
SENSOR_CONFIG="acc=$(flag "$(get '.sensors.accelerometer')")"
SENSOR_CONFIG+=",gyro=$(flag "$(get '.sensors.gyroscope')")"
SENSOR_CONFIG+=",mag=$(flag "$(get '.sensors.magnetometer')")"
SENSOR_CONFIG+=",prox=$(flag "$(get '.sensors.proximity')")"
SENSOR_CONFIG+=",light=$(flag "$(get '.sensors.light')")"
SENSOR_CONFIG+=",baro=$(flag "$(get '.sensors.barometer')")"
SENSOR_CONFIG+=",step=$(flag "$(get '.sensors.step_counter')")"
SENSOR_CONFIG+=",seed=${SENSOR_SEED}"

# Conservative battery enum mapping used by dumpsys battery set.
case "$BATTERY_STATUS" in
  CHARGING) BATTERY_STATUS_CODE=2 ;;
  DISCHARGING) BATTERY_STATUS_CODE=3 ;;
  NOT_CHARGING) BATTERY_STATUS_CODE=4 ;;
  FULL) BATTERY_STATUS_CODE=5 ;;
  *) BATTERY_STATUS_CODE=3 ;;
esac
case "$BATTERY_HEALTH" in
  GOOD) BATTERY_HEALTH_CODE=2 ;;
  OVERHEAT) BATTERY_HEALTH_CODE=3 ;;
  DEAD) BATTERY_HEALTH_CODE=4 ;;
  OVER_VOLTAGE) BATTERY_HEALTH_CODE=5 ;;
  *) BATTERY_HEALTH_CODE=1 ;;
esac

INCREMENTAL="$(printf '%s' "$FINGERPRINT" | awk -F/ '{print $5}' | awk -F: '{print $1}')"
[[ -n "$INCREMENTAL" ]] || INCREMENTAL="$BUILD_ID"

MODULE_DIR="${MODULE_DIR_OVERRIDE:-${DATA}/adb/modules/zelodroid_identity}"
STAGE="${STAGE:-${DATA}/zelodroid/identity}"
mkdir -p "$MODULE_DIR" "$STAGE"

cat > "${MODULE_DIR}/module.prop" <<EOF
id=zelodroid_identity
name=ZeloDroid Identity
version=1.0 (${DEVICE} / Android ${ANDROID})
versionCode=1
author=ZeloDroid
description=Six-step identity injection for this profile (Fleet Addendum 10.3b).
EOF

# Kernel identity files. /proc/version is a file, so a per-app Java hook cannot
# change it; the module binds these over the proc entries inside the container.
cat > "${MODULE_DIR}/kernel-version" <<'EOF'
Linux version 5.15.110-android14-11-g4b1c2d3e5f6a (android-build@abfarm-release) (Android (10087095, +pgo, +bolt, +lto, +mlgo, based on r487747c) clang version 17.0.2 (https://android.googlesource.com/toolchain/llvm-project 4c2b8a1), LLD 17.0.2) #1 SMP PREEMPT Tue Mar 12 09:14:22 UTC 2024
EOF
printf '5.15.110-android14-11-g4b1c2d3e5f6a\n' > "${MODULE_DIR}/kernel-release"

# ---------------------------------------------------------------------------
# Step 1/3/6 props: one resolver shared by post-fs-data and system.prop.
# ---------------------------------------------------------------------------
emit_resetprop() {
  local prop="$1" value="$2"
  printf "prop '%s' '%s'\n" "$prop" "$value"
}

{
  echo '#!/system/bin/sh'
  echo '# Generated by infra/identity/inject.sh. Runs before zygote.'
  echo 'LOG_TAG=ZeloIdentity'
  echo 'RP=/data/adb/magisk/resetprop'
  echo '[ -x "$RP" ] || RP=/system/etc/init/magisk/resetprop'
  echo 'prop() { "$RP" -n "$1" "$2" 2>/dev/null || setprop "$1" "$2" 2>/dev/null || true; }'
  echo 'log -t "$LOG_TAG" "applying profile identity"'
  echo

  for partition in "" system vendor product system_ext odm; do
    prefix="ro.product"
    if [[ -n "$partition" ]]; then
      prefix="ro.product.${partition}"
    fi
    emit_resetprop "${prefix}.manufacturer" "$MANUFACTURER"
    emit_resetprop "${prefix}.brand" "$BRAND"
    emit_resetprop "${prefix}.model" "$MODEL"
    emit_resetprop "${prefix}.device" "$DEVICE"
    emit_resetprop "${prefix}.name" "$PRODUCT"
    emit_resetprop "${prefix}.board" "$BOARD"
    emit_resetprop "${prefix}.hardware" "$HARDWARE"
  done

  emit_resetprop ro.build.fingerprint "$FINGERPRINT"
  emit_resetprop ro.build.id "$BUILD_ID"
  emit_resetprop ro.build.display.id "$BUILD_DISPLAY_ID"
  emit_resetprop ro.build.type "$BUILD_TYPE"
  emit_resetprop ro.build.tags "$BUILD_TAGS"
  emit_resetprop ro.build.version.security_patch "$SECURITY_PATCH"
  emit_resetprop ro.build.version.incremental "$INCREMENTAL"
  emit_resetprop ro.build.description "${DEVICE}-user ${ANDROID} ${BUILD_ID} ${INCREMENTAL} release-keys"
  emit_resetprop ro.build.flavor "${DEVICE}-user"
  # Consumed by the ZeloDroid BuildHook module: the app-facing Build.HOST/USER
  # cannot be rewritten globally, so the hook reads these per profile.
  emit_resetprop ro.build.host "abfarm-release"
  emit_resetprop ro.build.user "android-build"
  emit_resetprop ro.product.build.fingerprint "$FINGERPRINT"
  emit_resetprop ro.system.build.fingerprint "$FINGERPRINT"
  emit_resetprop ro.system_ext.build.fingerprint "$FINGERPRINT"
  emit_resetprop ro.vendor.build.fingerprint "$FINGERPRINT"
  emit_resetprop ro.odm.build.fingerprint "$FINGERPRINT"
  emit_resetprop ro.product.build.id "$BUILD_ID"
  emit_resetprop ro.vendor.build.id "$BUILD_ID"
  emit_resetprop ro.product.build.version.incremental "$INCREMENTAL"
  emit_resetprop ro.vendor.build.version.incremental "$INCREMENTAL"
  emit_resetprop ro.odm.build.version.incremental "$INCREMENTAL"
  emit_resetprop ro.serialno "$SERIAL"
  emit_resetprop ro.boot.serialno "$SERIAL"

  emit_resetprop gsm.sim.state "$SIM_STATE"
  emit_resetprop gsm.operator.alpha "$CARRIER"
  emit_resetprop gsm.sim.operator.alpha "$CARRIER"
  emit_resetprop gsm.operator.numeric "${MCC}${MNC}"
  emit_resetprop gsm.sim.operator.numeric "${MCC}${MNC}"
  emit_resetprop gsm.sim.operator.iso-country "$REGION"
  emit_resetprop gsm.operator.iso-country "$REGION"
  emit_resetprop persist.vendor.android_id "$ANDROID_ID"
  IMSI_LEN=$((15 - ${#MCC} - ${#MNC}))
  IMSI="${MCC}${MNC}$(echo "$ANDROID_ID" | tr 'a-f' '012345' | cut -c1-${IMSI_LEN})"
  emit_resetprop persist.vendor.radio.imsi "$IMSI"
  emit_resetprop ro.telephony.imei "$IMEI"
  [[ -n "$MEID" ]] && emit_resetprop ro.telephony.meid "$MEID"

  emit_resetprop persist.sys.locale "${LANGUAGE}-${REGION}"
  emit_resetprop persist.sys.timezone "$TIMEZONE"
  emit_resetprop ro.product.locale "${LANGUAGE}-${REGION}"
  emit_resetprop ro.product.locale.language "$LANGUAGE"
  emit_resetprop ro.product.locale.region "$REGION"

  emit_resetprop persist.bluetooth.bdaddr "$BT_MAC"
  emit_resetprop bluetooth.bdaddr "$BT_MAC"
  emit_resetprop persist.vendor.sensors.calibration "$SENSOR_CONFIG"

  emit_resetprop ro.boot.verifiedbootstate "$( [[ "$(get '.security.bootloader_locked')" == "true" ]] && echo green || echo orange )"
  emit_resetprop ro.boot.flash.locked "$( [[ "$(get '.security.bootloader_locked')" == "true" ]] && echo 1 || echo 0 )"
  emit_resetprop ro.boot.vbmeta.device_state "$( [[ "$(get '.security.bootloader_locked')" == "true" ]] && echo locked || echo unlocked )"
  emit_resetprop ro.build.selinux "$(require '.security.selinux')"

  # Emulator / VM marker scrub. A goldfish or container build publishes these
  # names; the probe audits the same list from inside a normal app, so a
  # leftover turns marker:props red instead of shipping silently.
  emit_resetprop ro.kernel.qemu ""
  emit_resetprop ro.boot.qemu ""
  emit_resetprop ro.boot.qemu.avd_name ""
  emit_resetprop ro.boot.qemu.gltransport ""
  emit_resetprop init.svc.qemud ""
  emit_resetprop init.svc.goldfish-logcat ""
  emit_resetprop qemu.hw.mainkeys ""
  emit_resetprop qemu.sf.lcd_density ""
  emit_resetprop ro.enable.native.bridge.exec "0"
  emit_resetprop ro.dalvik.vm.native.bridge ""

  # ro.hardware / ro.board.platform are deliberately NOT rewritten: init and
  # hw_get_module resolve HAL variants from them, so changing them after
  # post-fs-data can break sensor/gralloc loading. They stay in the probe audit
  # (marker:build_identity) until a per-app isolated layer can fake them.

  # Kernel identity: /proc/version is a plain file, so a per-app hook cannot
  # change it. Bind the module's kernel strings over the proc entries; the
  # uname(2) syscall still reports the host release (documented limit).
  if [ -n "\${MODPATH:-}" ] && [ -f "\${MODPATH}/kernel-version" ]; then
    nsenter -t 1 -m -- mount --bind "\${MODPATH}/kernel-version" /proc/version 2>/dev/null \
      || mount --bind "\${MODPATH}/kernel-version" /proc/version 2>/dev/null || true
  fi
  if [ -n "\${MODPATH:-}" ] && [ -f "\${MODPATH}/kernel-release" ]; then
    nsenter -t 1 -m -- mount --bind "\${MODPATH}/kernel-release" /proc/sys/kernel/osrelease 2>/dev/null \
      || mount --bind "\${MODPATH}/kernel-release" /proc/sys/kernel/osrelease 2>/dev/null || true
  fi

  echo 'log -t "$LOG_TAG" "identity props applied"'
} > "${MODULE_DIR}/post-fs-data.sh"
chmod 0755 "${MODULE_DIR}/post-fs-data.sh"

# Static fallback for Magisk's system.prop parser.
{
  echo "# Generated from ${PROFILE}"
  echo "ro.product.manufacturer=${MANUFACTURER}"
  echo "ro.product.brand=${BRAND}"
  echo "ro.product.model=${MODEL}"
  echo "ro.product.device=${DEVICE}"
  echo "ro.product.name=${PRODUCT}"
  echo "ro.product.board=${BOARD}"
  echo "ro.product.hardware=${HARDWARE}"
  echo "ro.build.fingerprint=${FINGERPRINT}"
  echo "ro.build.id=${BUILD_ID}"
  echo "ro.build.type=${BUILD_TYPE}"
  echo "ro.build.tags=${BUILD_TAGS}"
  echo "ro.build.version.security_patch=${SECURITY_PATCH}"
  echo "ro.serialno=${SERIAL}"
} > "${MODULE_DIR}/system.prop"

cat > "${MODULE_DIR}/service.sh" <<EOF
#!/system/bin/sh
# Generated by infra/identity/inject.sh. Runs after boot_completed.
# Keep the wait in a background subshell: Magisk's service stage must return so
# init can finish booting.
(
  LOG_TAG=ZeloIdentity
  waited=0
  while [ "\$(getprop sys.boot_completed)" != "1" ] && [ "\$waited" -lt 120 ]; do
    sleep 2
    waited=\$((waited + 2))
  done

  # Re-apply the kernel identity mounts after boot in case the early mount
  # namespace did not propagate to app processes. Every attempt is logged so a
  # silent failure cannot pass for a fix.
  KLOG=/data/adb/zelodroid/kernel-mount.log
  mkdir -p /data/adb/zelodroid 2>/dev/null || true
  {
    echo "== \$(date -u +%FT%TZ) nsenter=\$(command -v nsenter 2>/dev/null || echo none) modpath=\${MODPATH:-unset}"
    KVER=/data/adb/modules/zelodroid_identity/kernel-version
    KREL=/data/adb/modules/zelodroid_identity/kernel-release
    if [ -f "\$KVER" ]; then
      if nsenter -t 1 -m -- mount --bind "\$KVER" /proc/version 2>&1; then
        echo "nsenter_bind=ok"
      else
        echo "nsenter_bind=fail"
      fi
      if mount --bind "\$KVER" /proc/version 2>&1; then
        echo "plain_bind=ok"
      else
        echo "plain_bind=fail"
      fi
      head -c 160 /proc/version 2>/dev/null
      echo
    else
      echo "kernel-version=missing"
    fi
    if [ -f "\$KREL" ]; then
      nsenter -t 1 -m -- mount --bind "\$KREL" /proc/sys/kernel/osrelease 2>&1 \
        && echo "release_bind=ok" || echo "release_bind=fail"
    fi
  } >> "\$KLOG" 2>&1

  wm size ${WIDTH}x${HEIGHT} >/dev/null 2>&1 || true
  wm density ${DENSITY} >/dev/null 2>&1 || true

  ip link set eth0 address ${WIFI_MAC} >/dev/null 2>&1 || true

  settings put secure android_id ${ANDROID_ID} >/dev/null 2>&1 || true
  settings put secure bluetooth_address ${BT_ADDRESS} >/dev/null 2>&1 || true
  # Do NOT clear Settings.Global.ADB_ENABLED here: Redroid takes adbd offline
  # when it is 0 ("adb: device offline"), which breaks the CI harness. The
  # debug.adb tell stays a documented harness constraint instead.

  # Per-instance egress: point the framework proxy at the profile endpoint.
  # host=gateway resolves to the container default gateway (lab); production
  # profiles carry the proxy-pool address. The local daemon adds the upstream
  # credentials (the framework proxy cannot carry them) and speaks http or
  # socks5 upstream.
  PROXY_CONF=/data/adb/modules/zelodroid_identity/proxy.conf
  if [ -f "\$PROXY_CONF" ]; then
    . "\$PROXY_CONF"
    PROXY_HOST_LABEL="\$PROXY_HOST"
    case "\$PROXY_HOST" in
      gateway|auto)
        PROXY_HOST="\$(ip route 2>/dev/null | awk '/default/ {print \$3; exit}')"
        if [ -z "\$PROXY_HOST" ]; then
          PROXY_IP="\$(ip -4 -o addr show eth0 2>/dev/null | awk '{print \$4}' | cut -d/ -f1)"
          if [ -n "\$PROXY_IP" ]; then
            PROXY_HOST="\$(echo "\$PROXY_IP" | awk -F. '{printf "%s.%s.%s.1", \$1, \$2, \$3}')"
          fi
        fi
        ;;
    esac
    if [ -n "\$PROXY_HOST" ] && [ -n "\${PROXY_PORT:-}" ]; then
      if [ -x /data/adb/zelodroid/zeloproxy ]; then
        pkill -f '/data/adb/zelodroid/zeloproxy' 2>/dev/null || true
        ZELOPROXY_ARGS="-listen 127.0.0.1:18080 -type \${PROXY_TYPE:-http} -host \$PROXY_HOST -port \$PROXY_PORT -log /data/adb/zelodroid/proxy.log"
        if [ -n "\${PROXY_USER:-}" ]; then
          ZELOPROXY_ARGS="\$ZELOPROXY_ARGS -user \$PROXY_USER"
        fi
        if [ -n "\${PROXY_PASS:-}" ]; then
          ZELOPROXY_ARGS="\$ZELOPROXY_ARGS -pass \$PROXY_PASS"
        fi
        nohup /data/adb/zelodroid/zeloproxy \$ZELOPROXY_ARGS >> /data/adb/zelodroid/proxy.log 2>&1 &
        printf '%s %s %s:%s\n' "\${PROXY_TYPE:-http}" "\$PROXY_HOST_LABEL" "\$PROXY_HOST" "\$PROXY_PORT" > /data/adb/zelodroid/proxy.upstream
        sleep 2
        settings put global http_proxy "127.0.0.1:18080" 2>/dev/null || true
        settings put global global_http_proxy_host "127.0.0.1" 2>/dev/null || true
        settings put global global_http_proxy_port "18080" 2>/dev/null || true
        settings put global global_http_proxy_exclusion_list "localhost,127.0.0.1,::1" 2>/dev/null || true
        log -t "\$LOG_TAG" "proxy daemon \${PROXY_TYPE:-http} \${PROXY_HOST}:\${PROXY_PORT}"
      else
        settings put global http_proxy "\${PROXY_HOST}:\${PROXY_PORT}" 2>/dev/null || true
        settings put global global_http_proxy_host "\$PROXY_HOST" 2>/dev/null || true
        settings put global global_http_proxy_port "\$PROXY_PORT" 2>/dev/null || true
        settings put global global_http_proxy_exclusion_list "localhost,127.0.0.1,::1" 2>/dev/null || true
        log -t "\$LOG_TAG" "proxy applied without daemon \${PROXY_HOST}:\${PROXY_PORT}"
      fi
    fi
  fi

  # Allocated number: the provider owns the SMS channel; the device only
  # reports the number through TelephonyManager.getLine1Number().
  if [ -f /data/adb/zelodroid/sms.conf ]; then
    . /data/adb/zelodroid/sms.conf
    if [ -n "\${SMS_NUMBER:-}" ]; then
      RP=/data/adb/magisk/resetprop
      [ -x "\$RP" ] || RP=/system/etc/init/magisk/resetprop
      if [ -x "\$RP" ]; then
        "\$RP" -n persist.vendor.radio.msisdn "\$SMS_NUMBER" 2>/dev/null || true
      else
        setprop persist.vendor.radio.msisdn "\$SMS_NUMBER" 2>/dev/null || true
      fi
      log -t "\$LOG_TAG" "line1 set \${SMS_NUMBER}"
    fi
  fi

  # Advertising id: GMS keeps its own ad id and rewrites the adid XML, so the
  # profile value reaches apps through the per-app hook instead. The property
  # is neutral-named and carries no vendor string.
  RP=/data/adb/magisk/resetprop
  [ -x "\$RP" ] || RP=/system/etc/init/magisk/resetprop
  if [ -x "\$RP" ]; then
    "\$RP" -n persist.vendor.advertising.id "${GAID}" 2>/dev/null || true
  else
    setprop persist.vendor.advertising.id "${GAID}" 2>/dev/null || true
  fi

  # Mock location provider: start it from root. A freshly installed app sits in
  # the stopped state, so BOOT_COMPLETED may never reach its receiver.
  if [ -d /data/user/0/com.zelodroid.mocklocation ]; then
    {
      echo "== \$(date -u +%FT%TZ)"
      appops set --user 0 com.zelodroid.mocklocation android:mock_location allow 2>&1 || true
      appops get --user 0 com.zelodroid.mocklocation android:mock_location 2>&1 || true
      am start-foreground-service -n com.zelodroid.mocklocation/.MockService 2>&1 \
        || am startservice -n com.zelodroid.mocklocation/.MockService 2>&1 \
        || true
    } >> /data/adb/zelodroid/mocklocation.log 2>&1

    # Watchdog: a force-stop or a killed process must not leave the profile
    # without a fix. `am start-foreground-service` also clears the stopped
    # state, so this survives `am force-stop`, not just a process kill.
    (
      while true; do
        sleep 30
        if [ -d /data/user/0/com.zelodroid.mocklocation ] \
          && ! pidof com.zelodroid.mocklocation >/dev/null 2>&1; then
          appops set --user 0 com.zelodroid.mocklocation android:mock_location allow 2>/dev/null || true
          am start-foreground-service -n com.zelodroid.mocklocation/.MockService 2>/dev/null || true
          echo "watchdog \$(date -u +%FT%TZ)" >> /data/adb/zelodroid/mocklocation.log
        fi
      done
    ) &
  fi

  # The image ships NfcNci but never starts it, so INfcAdapter is missing and
  # NfcAdapter stays null. Poke the app's boot receiver with the stopped-package
  # flag (the app has never been launched, so a plain broadcast is dropped);
  # NFC itself remains disabled without a HAL, like a phone with NFC switched off.
  am broadcast -a android.intent.action.BOOT_COMPLETED -f 32 \
    -n com.android.nfc/.NfcBootCompletedReceiver >/dev/null 2>&1 || true

  # Step 6: battery. Best-effort; the value can be overwritten by the power HAL.
  dumpsys battery set level ${BATTERY_LEVEL} >/dev/null 2>&1 || true
  dumpsys battery set status ${BATTERY_STATUS_CODE} >/dev/null 2>&1 || true
  dumpsys battery set health ${BATTERY_HEALTH_CODE} >/dev/null 2>&1 || true
  dumpsys battery set temperature ${BATTERY_TEMP} >/dev/null 2>&1 || true
  dumpsys battery set voltage ${BATTERY_VOLTAGE} >/dev/null 2>&1 || true

  # Step 6: GAID. GMS rewrites this file on first run; the audit treats a missing
  # GMS data dir as pending rather than a boot failure.
  GMS=/data/data/com.google.android.gms
  if [ -d "\$GMS" ]; then
    mkdir -p "\$GMS/shared_prefs" "\$GMS/shared" 2>/dev/null || true
    cat > "\$GMS/shared_prefs/adid_settings.xml" <<XML
<?xml version='1.0' encoding='utf-8' standalone='yes' ?>
<map>
    <string name="advertising_id">${GAID}</string>
    <boolean name="limit_ad_tracking" value="false" />
</map>
XML
    cp "\$GMS/shared_prefs/adid_settings.xml" "\$GMS/shared/adid_settings.xml" 2>/dev/null || true
    chown -R \$(stat -c '%u:%g' "\$GMS" 2>/dev/null || echo 1000:1000) "\$GMS/shared_prefs/adid_settings.xml" "\$GMS/shared/adid_settings.xml" 2>/dev/null || true
  fi

  mkdir -p /data/adb/zelodroid
  cat > /data/adb/zelodroid/identity.applied <<JSON
{"profile":"${DEVICE}","android":${ANDROID},"applied_at":"\$(date -u +%Y-%m-%dT%H:%M:%SZ)"}
JSON
  log -t "\$LOG_TAG" "identity service applied"
) &
EOF
chmod 0755 "${MODULE_DIR}/service.sh"

# ---------------------------------------------------------------------------
# Configs consumed after the Magisk modules are installed (install.sh copies).
# ---------------------------------------------------------------------------
{
  echo "FILE_ENABLED"
  echo
  for partition in "" system vendor product system_ext odm; do
    prefix="ro.product"
    if [[ -n "$partition" ]]; then
      prefix="ro.product.${partition}"
    fi
    echo "ENABLED,${prefix}.manufacturer,${MANUFACTURER}"
    echo "ENABLED,${prefix}.brand,${BRAND}"
    echo "ENABLED,${prefix}.model,${MODEL}"
    echo "ENABLED,${prefix}.device,${DEVICE}"
    echo "ENABLED,${prefix}.name,${PRODUCT}"
    echo "ENABLED,${prefix}.board,${BOARD}"
    echo "ENABLED,${prefix}.hardware,${HARDWARE}"
    echo
  done
} > "${STAGE}/device_identity.conf"

{
  echo "FILE_ENABLED"
  echo
  echo "ENABLED,ro.serialno,${SERIAL}"
} > "${STAGE}/identifiers.conf"

{
  echo "FILE_ENABLED"
  echo
  echo "ENABLED,ro.build.fingerprint,${FINGERPRINT}"
  echo "ENABLED,ro.build.id,${BUILD_ID}"
  echo "ENABLED,ro.build.display.id,${BUILD_DISPLAY_ID}"
  echo "ENABLED,ro.build.version.incremental,${INCREMENTAL}"
  echo "ENABLED,ro.build.type,${BUILD_TYPE}"
  echo "ENABLED,ro.build.tags,${BUILD_TAGS}"
  echo "ENABLED,ro.build.description,${DEVICE}-user ${ANDROID} ${BUILD_ID} ${INCREMENTAL} release-keys"
  echo "ENABLED,ro.build.flavor,${DEVICE}-user"
  echo "ENABLED,ro.product.build.fingerprint,${FINGERPRINT}"
  echo "ENABLED,ro.system.build.fingerprint,${FINGERPRINT}"
  echo "ENABLED,ro.system_ext.build.fingerprint,${FINGERPRINT}"
  echo "ENABLED,ro.vendor.build.fingerprint,${FINGERPRINT}"
  echo "ENABLED,ro.odm.build.fingerprint,${FINGERPRINT}"
  echo "ENABLED,ro.product.build.id,${BUILD_ID}"
  echo "ENABLED,ro.vendor.build.id,${BUILD_ID}"
  echo "ENABLED,ro.product.build.version.incremental,${INCREMENTAL}"
  echo "ENABLED,ro.vendor.build.version.incremental,${INCREMENTAL}"
  echo "ENABLED,ro.odm.build.version.incremental,${INCREMENTAL}"
} > "${STAGE}/build_info.conf"

"${HERE}/../config/pif-refresh.sh" --profile "$PROFILE" --out "${STAGE}/custom.pif.prop"

"${HERE}/../config/locale.sh" --profile "$PROFILE" > "${STAGE}/locale.sh"
"${HERE}/../config/carrier.sh" --profile "$PROFILE" > "${STAGE}/carrier.sh"
"${HERE}/../config/bootloader.sh" --profile "$PROFILE" > "${STAGE}/bootloader.sh"
"${HERE}/../config/screen.sh" --profile "$PROFILE" > "${STAGE}/screen.sh"

# T-048 / T-049 hiding policy: Shamiko's denylist plus HMA's template and scope.
"${HERE}/../config/anti-detect.sh" --profile "$PROFILE" --out "${STAGE}"

jq 'if .profile then .profile else . end | {android_version, sensors}' "$PROFILE" > "${STAGE}/sensors.json"
jq 'if .profile then .profile else . end' "$PROFILE" > "${STAGE}/profile.json"

# Layer 12: coordinates for the mock location provider. The app reads this file
# from its own files dir, so the values never appear as a readable prop.
if [[ -n "$LOCATION_LAT" && -n "$LOCATION_LNG" ]]; then
  {
    echo "lat=${LOCATION_LAT}"
    echo "lng=${LOCATION_LNG}"
    echo "accuracy=${LOCATION_ACC:-10}"
    if [[ -n "$LOCATION_ALT" ]]; then echo "altitude=${LOCATION_ALT}"; fi
    if [[ -n "$LOCATION_COUNTRY" ]]; then echo "country=${LOCATION_COUNTRY}"; fi
  } > "${STAGE}/location.conf"
fi

# Per-instance egress: sourced by the identity module's service.sh at boot.
if [[ -n "$PROXY_HOST" && -n "$PROXY_PORT" ]]; then
  {
    echo "PROXY_TYPE=${PROXY_TYPE:-http}"
    echo "PROXY_HOST=${PROXY_HOST}"
    echo "PROXY_PORT=${PROXY_PORT}"
    if [[ -n "$PROXY_USER" ]]; then echo "PROXY_USER=${PROXY_USER}"; fi
    if [[ -n "$PROXY_PASS" ]]; then echo "PROXY_PASS=${PROXY_PASS}"; fi
    if [[ -n "$PROXY_COUNTRY" ]]; then echo "PROXY_COUNTRY=${PROXY_COUNTRY}"; fi
  } > "${STAGE}/proxy.conf"
fi

keybox_args=()
[[ -n "$KEYBOX" ]] && keybox_args+=(--keybox "$KEYBOX")
[[ -n "$P256" ]] && keybox_args+=(--p256 "$P256")
"${HERE}/../config/keybox.sh" --data "$DATA" --stage "$STAGE" "${keybox_args[@]}"

# Isolated SELinux detection layer. The kernel stays permissive (Redroid shares
# the host kernel); this only makes the user-space signals report enforcing.
SELINUX_DIR="${STAGE}/selinux-module"
mkdir -p "${SELINUX_DIR}/system/bin"
cat > "${SELINUX_DIR}/module.prop" <<'EOF'
id=zelodroid_selinux
name=ZeloDroid SELinux Status
version=1.0
versionCode=1
author=ZeloDroid
description=Isolated user-space SELinux status spoof (kernel remains permissive).
EOF
cat > "${SELINUX_DIR}/post-fs-data.sh" <<'EOF'
#!/system/bin/sh
RP=/data/adb/magisk/resetprop
[ -x "$RP" ] || RP=/system/etc/init/magisk/resetprop
prop() { "$RP" -n "$1" "$2" 2>/dev/null || setprop "$1" "$2" 2>/dev/null || true; }
prop ro.boot.selinux enforcing
prop ro.build.selinux enforcing
prop ro.boot.veritymode enforcing
EOF
cat > "${SELINUX_DIR}/service.sh" <<'EOF'
#!/system/bin/sh
(
  until [ "$(getprop sys.boot_completed)" = "1" ]; do sleep 2; done
  mkdir -p /data/adb/zelodroid/selinux
  echo 1 > /data/adb/zelodroid/selinux/enforce
  # Best-effort: if selinuxfs accepts a bind mount, native readers see "1".
  mount --bind /data/adb/zelodroid/selinux/enforce /sys/fs/selinux/enforce 2>/dev/null || true
) &
EOF
cat > "${SELINUX_DIR}/system/bin/getenforce" <<'EOF'
#!/system/bin/sh
echo Enforcing
EOF
chmod 0755 "${SELINUX_DIR}"/post-fs-data.sh "${SELINUX_DIR}"/service.sh "${SELINUX_DIR}"/system/bin/getenforce

# Native hide layer. The library ships for future use, but the zygote
# wrap.<package> preload is NOT set: the detector process died silently
# whenever it was wrapped, so the mountinfo filter now lives in the
# BuildHook LSPosed module (libcore.io.IoBridge.open).
HIDE_DIR="${STAGE}/hide-module"
mkdir -p "${HIDE_DIR}/system/lib64"
cat > "${HIDE_DIR}/module.prop" <<'EOF'
id=zelodroid_hide
name=ZeloDroid Hide
version=1.0
versionCode=1
author=ZeloDroid
description=Native proc filter for scoped apps (mountinfo overlay lines).
EOF
HIDE_SRC="${HERE}/../modules/cache/libzelohide.so"
if [ -f "${HIDE_SRC}" ]; then
  cp "${HIDE_SRC}" "${HIDE_DIR}/system/lib64/libzelohide.so"
  chmod 0644 "${HIDE_DIR}/system/lib64/libzelohide.so"
fi
cat > "${HIDE_DIR}/post-fs-data.sh" <<'EOF'
#!/system/bin/sh
# Intentionally no wrap.<package> property: preloading the library into the
# detector killed the process before any report was written.
exit 0
EOF
chmod 0755 "${HIDE_DIR}/post-fs-data.sh"

# Isolated telephony feature surface. rild and com.android.phone already run in
# the image; only the feature declaration PackageManager parses at boot is
# missing, so this module adds it without touching the system partition.
TELEPHONY_DIR="${STAGE}/telephony-module"
mkdir -p "${TELEPHONY_DIR}/system/etc/permissions"
cat > "${TELEPHONY_DIR}/module.prop" <<'EOF'
id=zelodroid_telephony
name=ZeloDroid Telephony Surface
version=1.0
versionCode=1
author=ZeloDroid
description=Declares the telephony feature set the image's rild already backs.
EOF
cat > "${TELEPHONY_DIR}/system/etc/permissions/android.hardware.telephony.xml" <<'EOF'
<?xml version="1.0" encoding="utf-8"?>
<permissions>
    <feature name="android.hardware.telephony" />
    <feature name="android.hardware.telephony.gsm" />
</permissions>
EOF

echo "identity module : ${MODULE_DIR}"
echo "selinux module  : ${SELINUX_DIR}"
echo "telephony module: ${TELEPHONY_DIR}"

# Isolated NFC feature surface. The image already ships NfcNci and the NFC HAL
# interface libraries; only the feature declaration is missing. Without it the
# NFC service never starts, so NfcAdapter stays null for every app.
NFC_DIR="${STAGE}/nfc-module"
mkdir -p "${NFC_DIR}/system/etc/permissions"
cat > "${NFC_DIR}/module.prop" <<'EOF'
id=zelodroid_nfc
name=ZeloDroid NFC Surface
version=1.0
versionCode=1
author=ZeloDroid
description=Declares the NFC feature the image's NfcNci app already implements.
EOF
cat > "${NFC_DIR}/system/etc/permissions/android.hardware.nfc.xml" <<'EOF'
<?xml version="1.0" encoding="utf-8"?>
<permissions>
    <feature name="android.hardware.nfc" />
</permissions>
EOF
echo "nfc module      : ${NFC_DIR}"
echo "staged configs  : ${STAGE}"
echo "boot the profile once, then run modules/install.sh --profile ${STAGE} and reboot"