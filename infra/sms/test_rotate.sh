#!/usr/bin/env bash
# Proves the number rotation policy against the mock provider.
#   session  a new number every start, the previous one released
#   daily    the same number within one UTC date, a new one after the date change
#   never    the same number until the country or provider changes
set -euo pipefail

PROFILE="${1:?usage: test_rotate.sh PROFILE_JSON}"
BASE="${SMS_BASE_URL:-http://127.0.0.1:8899}"
HERE="$(cd "$(dirname "$0")" && pwd)"
TMP="$(mktemp -d)"
trap 'rm -rf "$TMP"' EXIT
command -v jq >/dev/null || { echo "jq is required" >&2; exit 1; }

passed=0
ok() { passed=$((passed + 1)); echo "PASS $*"; }
fail() { echo "FAIL $*" >&2; exit 1; }
number_of() { sed -n 's/^SMS_NUMBER=//p' "$1" | head -n1; }
id_of() { sed -n 's/^SMS_ID=//p' "$1" | head -n1; }
inbox_status() { curl -s -o /dev/null -w '%{http_code}' "$BASE/inbox?id=$1"; }

make_profile() {
  local rotate="$1" country="${2:-}"
  local out="$TMP/profile-${rotate}${country:+-${country}}.json"
  local filter='if .profile then .profile else . end'
  if [[ -n "$country" ]]; then
    jq --arg r "$rotate" --arg c "$country" \
      "$filter | .telephony.sms.mode=\"auto\" | .telephony.sms.rotate=\$r | .network.proxy.country_code=\$c | .location.country_code=\$c" \
      "$PROFILE" > "$out"
  else
    jq --arg r "$rotate" \
      "$filter | .telephony.sms.mode=\"auto\" | .telephony.sms.rotate=\$r" \
      "$PROFILE" > "$out"
  fi
  printf '%s\n' "$out"
}

# daily: same UTC date reuses the lease.
daily="$(make_profile daily)"
state="$TMP/daily.state"
conf="$TMP/daily.conf"
"$HERE/allocate.sh" --profile "$daily" --out "$conf" --state "$state" >/dev/null
first="$(number_of "$conf")"
"$HERE/allocate.sh" --profile "$daily" --out "$conf" --state "$state" | grep -q '^reused ' \
  || fail "daily did not reuse the lease"
[[ "$(number_of "$conf")" == "$first" ]] || fail "daily changed the number on the same date"
ok "daily reuses the same number on the same UTC date ($first)"

# daily: an old date rotates and releases the old lease.
old_id="$(id_of "$conf")"
sed -i "s/^SMS_DATE=.*/SMS_DATE=2026-01-01/" "$state"
"$HERE/allocate.sh" --profile "$daily" --out "$conf" --state "$state" >/dev/null
second="$(number_of "$conf")"
[[ "$second" != "$first" ]] || fail "daily kept the number after the date changed"
[[ "$(inbox_status "$old_id")" == "404" ]] || fail "daily did not release the old number"
ok "daily rotates after the UTC date changes and releases the old number ($second)"

# never: the lease survives a date change.
never="$(make_profile never)"
nstate="$TMP/never.state"
nconf="$TMP/never.conf"
"$HERE/allocate.sh" --profile "$never" --out "$nconf" --state "$nstate" >/dev/null
n1="$(number_of "$nconf")"
sed -i "s/^SMS_DATE=.*/SMS_DATE=2026-01-01/" "$nstate"
"$HERE/allocate.sh" --profile "$never" --out "$nconf" --state "$nstate" | grep -q '^reused ' \
  || fail "never did not reuse the lease"
[[ "$(number_of "$nconf")" == "$n1" ]] || fail "never changed the number"
ok "never reuses the number across dates ($n1)"

# never + country change: a new country rotates to its own prefix.
gb="$TMP/profile-never-GB.json"
jq 'if .profile then .profile else . end | .telephony.sms.mode="auto" | .telephony.sms.rotate="never" | .network.proxy.country_code="GB" | .location.country_code="GB"' \
  "$PROFILE" > "$gb"
gconf="$TMP/gb.conf"
"$HERE/allocate.sh" --profile "$gb" --out "$gconf" --state "$nstate" >/dev/null
gn="$(number_of "$gconf")"
[[ "$gn" == +44* ]] || fail "a GB lease lacks the +44 prefix: $gn"
[[ "$gn" != "$n1" ]] || fail "a country change kept the old number"
ok "a country change rotates to the new country prefix ($gn)"

# session: every start rotates and releases.
session="$(make_profile session)"
sstate="$TMP/session.state"
sconf="$TMP/session.conf"
"$HERE/allocate.sh" --profile "$session" --out "$sconf" --state "$sstate" >/dev/null
s1="$(number_of "$sconf")"
sid="$(id_of "$sconf")"
"$HERE/allocate.sh" --profile "$session" --out "$sconf" --state "$sstate" >/dev/null
s2="$(number_of "$sconf")"
[[ "$s1" != "$s2" ]] || fail "session kept the number"
[[ "$(inbox_status "$sid")" == "404" ]] || fail "session did not release the old number"
ok "session allocates a new number and releases the previous one"

# manual selection stays impossible.
manual="$TMP/profile-manual.json"
jq 'if .profile then .profile else . end | .telephony.sms.mode="manual"' "$PROFILE" > "$manual"
if "$HERE/allocate.sh" --profile "$manual" --out "$TMP/manual.conf" >/dev/null 2>&1; then
  fail "manual mode was accepted"
fi
ok "manual mode is rejected"

echo "rotation tests passed: $passed"