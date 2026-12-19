#!/usr/bin/env bash
# Proves the proxy pool allocator: unique endpoints, sticky reuse, country
# filter, release, and rejection when a country has no endpoint.
set -euo pipefail

PROFILE="${1:?usage: test_pool.sh PROFILE_JSON}"
HERE="$(cd "$(dirname "$0")" && pwd)"
TMP="$(mktemp -d)"
trap 'rm -rf "$TMP"' EXIT
command -v jq >/dev/null || { echo "jq is required" >&2; exit 1; }

passed=0
ok() { passed=$((passed + 1)); echo "PASS $*"; }
fail() { echo "FAIL $*" >&2; exit 1; }

make_profile() {
  local serial="$1" country="$2"
  jq --arg s "$serial" --arg c "$country" \
    'if .profile then .profile else . end | .device.serialno=$s | .network.proxy.country_code=$c | .location.country_code=$c' \
    "$PROFILE" > "$TMP/${serial}.json"
  printf '%s\n' "$TMP/${serial}.json"
}

endpoint_of() {
  printf '%s:%s' "$(sed -n 's/^PROXY_HOST=//p' "$1" | head -n1)" "$(sed -n 's/^PROXY_PORT=//p' "$1" | head -n1)"
}

alloc() {
  "$HERE/pool.sh" --pool "$TMP/pool.csv" --profile "$1" --out "$2" --state "$3" --registry "$TMP/registry.jsonl"
}

printf '%s\n' \
  "US,http,10.0.0.1,8001,user1,pass1" \
  "US,http,10.0.0.2,8002,user2,pass2" \
  "GB,http,10.0.0.3,8003,user3,pass3" > "$TMP/pool.csv"

a="$(make_profile A US)"
b="$(make_profile B US)"
alloc "$a" "$TMP/a.conf" "$TMP/a.state" >/dev/null
alloc "$b" "$TMP/b.conf" "$TMP/b.state" >/dev/null
ea="$(endpoint_of "$TMP/a.conf")"
eb="$(endpoint_of "$TMP/b.conf")"
[[ "$ea" != "$eb" ]] || fail "two instances got the same endpoint: $ea"
ok "two instances get different endpoints ($ea, $eb)"

alloc "$a" "$TMP/a2.conf" "$TMP/a.state" | grep -q '^reused ' || fail "sticky reuse did not happen"
[[ "$(endpoint_of "$TMP/a2.conf")" == "$ea" ]] || fail "sticky reuse changed the endpoint"
ok "a lease reuses the same endpoint ($ea)"

gb="$(make_profile C GB)"
alloc "$gb" "$TMP/c.conf" "$TMP/c.state" >/dev/null
[[ "$(endpoint_of "$TMP/c.conf")" == "10.0.0.3:8003" ]] || fail "country filter did not pick the GB endpoint"
ok "the country filter picks the GB endpoint (10.0.0.3:8003)"

"$HERE/pool.sh" release --state "$TMP/a.state" --registry "$TMP/registry.jsonl" >/dev/null
[[ ! -f "$TMP/a.state" ]] || fail "release kept the state file"
if jq -e 'select(.instance == "A")' "$TMP/registry.jsonl" >/dev/null 2>&1; then
  fail "release kept the registry row"
fi
ok "release clears the state and the registry row"

d="$(make_profile D US)"
alloc "$d" "$TMP/d.conf" "$TMP/d.state" >/dev/null
[[ "$(endpoint_of "$TMP/d.conf")" == "$ea" ]] || fail "the released endpoint was not reused"
ok "the released endpoint is reused by the next instance ($ea)"

de="$(make_profile E DE)"
if alloc "$de" "$TMP/e.conf" "$TMP/e.state" >/dev/null 2>&1; then
  fail "a country with no endpoint was accepted"
fi
ok "a country with no endpoint is rejected"

echo "pool tests passed: $passed"