#!/usr/bin/env bash
# T-048 / T-049 — emit the anti-detect hiding policy for a profile.
#
# Usage: anti-detect.sh --profile PROFILE.json --out STAGE_DIR
#
# Writes four files into STAGE_DIR:
#   shamiko-denylist.txt  packages whose processes Shamiko must hide root from
#                         (applied through `magisk --denylist add`, enforcement
#                         stays off because that is how Shamiko works)
#   hma-scope.txt         packages HMA must hook (the Vector scope)
#   hma-config.json       HMA's own policy file (templates + per-app scope),
#                         pushed to /data/user/0/<hma>/files/config.json
#   policy-probe.txt      the probe app that is itself a target, so the verifier
#                         can read what a hooked process still sees
set -euo pipefail

PROFILE=""
OUT=""
while [[ $# -gt 0 ]]; do
  case "$1" in
    --profile) PROFILE="${2:?--profile needs a file}"; shift 2 ;;
    --out) OUT="${2:?--out needs a directory}"; shift 2 ;;
    -h|--help) sed -n '2,14p' "$0" | sed 's/^# \{0,1\}//'; exit 0 ;;
    *) echo "unknown argument: $1" >&2; exit 2 ;;
  esac
done

[[ -n "$PROFILE" ]] || { echo "--profile is required" >&2; exit 2; }
[[ -n "$OUT" ]] || { echo "--out is required" >&2; exit 2; }
command -v jq >/dev/null || { echo "jq is required" >&2; exit 1; }
mkdir -p "$OUT"

get() { jq -r "if .profile then .profile else . end | $1 // empty" "$PROFILE"; }

# Detection targets: the GMS surface that apps use for device attestation and
# for enumerating installed packages. These are hidden from each other's view.
DEFAULT_TARGETS=(com.google.android.gms com.android.vending com.google.android.gsf)
# Instruments are named like product apps (com.zelodroid.*), so an app that
# enumerates packages sees them unless they are hidden too. A production image
# does not install them at all (`install.sh --no-instruments`); the lab image
# hides them from every scoped target here.
DEFAULT_TOOLS=(
  com.topjohnwu.magisk
  org.lsposed.manager
  com.tsng.hidemyapplist
  com.zelodroid.zelosensor
  com.zelodroid.sensorprobe
  com.zelodroid.detect
  com.zelodroid.strongdetect
  com.zelodroid.adsprobe
)

read_list() {
  local selector="$1"
  local -n out="$2"
  out=()
  while IFS= read -r line; do
    [[ -n "$line" ]] && out+=("$line")
  done < <(get "$selector")
}

read_list '.anti_detect.targets[]?' TARGETS
[[ "${#TARGETS[@]}" -gt 0 ]] || TARGETS=("${DEFAULT_TARGETS[@]}")

read_list '.anti_detect.hidden_apps[]?' TOOLS
[[ "${#TOOLS[@]}" -gt 0 ]] || TOOLS=("${DEFAULT_TOOLS[@]}")

# The probe app is a hiding target on purpose: the verifier launches it and reads
# back which packages it can still see, so the policy is proven from inside a
# hooked process instead of inferred from configuration rows.
PROBE="$(get '.anti_detect.probe')"
[[ -n "$PROBE" ]] || PROBE=com.zelodroid.sensorprobe
if [[ " ${TARGETS[*]} " != *" ${PROBE} "* ]]; then
  TARGETS+=("$PROBE")
fi

# The detector plays the part of an ad/anti-fraud SDK, so it must be protected
# exactly like a production target: HMA hides the tools from it and the denylist
# lets Zygisk Assistant unmount root in its process. Its report is then the
# "protected target" view rather than the raw device truth.
DETECT="$(get '.anti_detect.detector')"
[[ -n "$DETECT" ]] || DETECT=com.zelodroid.detect
if [[ " ${TARGETS[*]} " != *" ${DETECT} "* ]]; then
  TARGETS+=("$DETECT")
fi

# The strong detector is the same contract with harder probes (JNI, raw
# syscall, keystore attestation, Widevine); scope it identically.
STRONG="com.zelodroid.strongdetect"
if [[ " ${TARGETS[*]} " != *" ${STRONG} "* ]]; then
  TARGETS+=("$STRONG")
fi

# The ads probe is the third-party ad-SDK view; it needs the same treatment.
ADS="com.zelodroid.adsprobe"
if [[ " ${TARGETS[*]} " != *" ${ADS} "* ]]; then
  TARGETS+=("$ADS")
fi

TEMPLATE="zelodroid-tools"
HMA_CONFIG_VERSION=65

# Root hiding runs through Zygisk Assistant (Zygisk Next skips Shamiko). Like
# Shamiko it consumes Magisk's denylist and needs enforcement OFF, so GMS can be
# listed again and PIF's "no GMS on the denylist while enforcing" rule does not
# apply.
printf '0\n' > "${OUT}/shamiko-enforce.txt"
DENYLIST=("${DEFAULT_TARGETS[@]}" "$PROBE" "$DETECT" "$STRONG" "$ADS")
printf '%s\n' "${DENYLIST[@]}" > "${OUT}/shamiko-denylist.txt"
# HMA is a modern libxposed module whose module.prop declares staticScope=true
# with scope.list=system. Vector prunes any per-app scope row for such a module,
# so the only scope that sticks is "system" (mapped to system_server, uid 1000).
printf 'system\n' > "${OUT}/hma-scope.txt"
printf '%s\n' "$PROBE" > "${OUT}/policy-probe.txt"

tools_json="$(printf '%s\n' "${TOOLS[@]}" | jq -R . | jq -s 'map(select(length > 0))')"

scope_json="$(
  printf '%s\n' "${TARGETS[@]}" | jq -R . | jq -s --arg t "$TEMPLATE" '
    map(select(length > 0))
    | map({key: ., value: {useWhitelist: false, excludeSystemApps: true, applyTemplates: [$t], extraAppList: []}})
    | from_entries
  '
)"

jq -n \
  --argjson tools "$tools_json" \
  --argjson scope "$scope_json" \
  --arg template "$TEMPLATE" \
  --argjson version "$HMA_CONFIG_VERSION" \
  '{
    configVersion: $version,
    detailLog: false,
    maxLogSize: 512,
    forceMountData: true,
    templates: {($template): {isWhitelist: false, appList: $tools}},
    scope: $scope
  }' > "${OUT}/hma-config.json"

jq -e . "${OUT}/hma-config.json" >/dev/null
echo "shamiko denylist : ${#DENYLIST[@]} package(s), enforcement OFF (Zygisk Assistant)"
echo "hma scope        : system (system_server)"
echo "hma config scope : ${#TARGETS[@]} app(s)"
echo "hma template     : ${TEMPLATE} (${#TOOLS[@]} app(s))"