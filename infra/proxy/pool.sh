#!/usr/bin/env bash
# Allocates a per-instance egress endpoint from a proxy pool.
#
# Pool file format, one endpoint per line (blank lines and # comments allowed):
#   country,type,host,port,user,pass
# country "*" matches any profile country. A real provider export plugs in by
# pointing --pool (or ZELO_PROXY_POOL) at the converted file.
#
# The instance keeps its endpoint while the state file exists (sticky), and the
# registry stops two instances from sharing an endpoint while a free one is
# left. Releasing a state frees the endpoint for the next instance.
set -euo pipefail

MODE="allocate"
if [[ "${1:-}" == "release" ]]; then
  MODE="release"
  shift
fi

POOL="${ZELO_PROXY_POOL:-}"
PROFILE=""
OUT=""
STATE=""
REGISTRY=""

while [[ $# -gt 0 ]]; do
  case "$1" in
    --pool) POOL="${2:?--pool needs a file}"; shift 2 ;;
    --profile) PROFILE="${2:?--profile needs a file}"; shift 2 ;;
    --out) OUT="${2:?--out needs a file}"; shift 2 ;;
    --state) STATE="${2:?--state needs a file}"; shift 2 ;;
    --registry) REGISTRY="${2:?--registry needs a file}"; shift 2 ;;
    *) echo "unknown argument: $1" >&2; exit 2 ;;
  esac
done

command -v jq >/dev/null || { echo "jq is required" >&2; exit 1; }

write_out() {
  local type="$1" host="$2" port="$3" user="$4" pass="$5" country="$6"
  {
    echo "PROXY_TYPE=${type:-http}"
    echo "PROXY_HOST=$host"
    echo "PROXY_PORT=$port"
    if [[ -n "$user" ]]; then echo "PROXY_USER=$user"; fi
    if [[ -n "$pass" ]]; then echo "PROXY_PASS=$pass"; fi
    echo "PROXY_COUNTRY=$country"
  } > "$OUT"
}

if [[ "$MODE" == "release" ]]; then
  [[ -n "$STATE" && -f "$STATE" ]] || { echo "usage: pool.sh release --state FILE [--registry FILE]" >&2; exit 2; }
  # shellcheck disable=SC1090
  . "$STATE"
  instance="${PROXY_INSTANCE:-}"
  if [[ -n "$REGISTRY" && -f "$REGISTRY" && -n "$instance" ]]; then
    tmp="$(mktemp)"
    jq -c --arg i "$instance" 'select(.instance != $i)' "$REGISTRY" > "$tmp" 2>/dev/null || true
    mv "$tmp" "$REGISTRY"
  fi
  rm -f "$STATE"
  echo "released ${PROXY_HOST:-unknown}:${PROXY_PORT:-unknown} (instance=${instance:-unknown})"
  exit 0
fi

[[ -n "$POOL" && -f "$POOL" ]] || { echo "usage: pool.sh --pool FILE --profile JSON --out FILE [--state FILE] [--registry FILE]" >&2; exit 2; }
[[ -n "$PROFILE" && -f "$PROFILE" && -n "$OUT" ]] || { echo "usage: pool.sh --pool FILE --profile JSON --out FILE [--state FILE] [--registry FILE]" >&2; exit 2; }
jq -e . "$PROFILE" >/dev/null 2>&1 || { echo "profile must be JSON" >&2; exit 1; }
mkdir -p "$(dirname "$OUT")"

filter='if .profile then .profile else . end'
COUNTRY="$(jq -r "$filter | .network.proxy.country_code // .location.country_code // \"US\"" "$PROFILE" | tr '[:lower:]' '[:upper:]')"
INSTANCE="$(jq -r "$filter | .device.serialno // .secure.android_id // \"instance\"" "$PROFILE")"

C_TYPE=()
C_HOST=()
C_PORT=()
C_USER=()
C_PASS=()
while IFS=, read -r country type host port user pass; do
  country="${country%$'\r'}"
  type="${type%$'\r'}"
  host="${host%$'\r'}"
  port="${port%$'\r'}"
  user="${user%$'\r'}"
  pass="${pass%$'\r'}"
  [[ -z "$country" || "${country:0:1}" == "#" ]] && continue
  [[ "$country" == "$COUNTRY" || "$country" == "*" ]] || continue
  [[ -n "$host" && -n "$port" ]] || continue
  C_TYPE+=("${type:-http}")
  C_HOST+=("$host")
  C_PORT+=("$port")
  C_USER+=("$user")
  C_PASS+=("$pass")
done < "$POOL"

if [[ "${#C_HOST[@]}" -eq 0 ]]; then
  echo "no pool endpoint for country ${COUNTRY}" >&2
  exit 1
fi

# Sticky reuse: the same instance keeps its endpoint while the lease exists and
# the endpoint is still offered by the pool.
if [[ -n "$STATE" && -f "$STATE" ]]; then
  # shellcheck disable=SC1090
  . "$STATE"
  if [[ "${PROXY_COUNTRY:-}" == "$COUNTRY" && "${PROXY_INSTANCE:-}" == "$INSTANCE" \
        && -n "${PROXY_HOST:-}" && -n "${PROXY_PORT:-}" ]]; then
    for i in "${!C_HOST[@]}"; do
      if [[ "${C_HOST[$i]}" == "$PROXY_HOST" && "${C_PORT[$i]}" == "$PROXY_PORT" ]]; then
        write_out "${PROXY_TYPE:-http}" "$PROXY_HOST" "$PROXY_PORT" "${PROXY_USER:-}" "${PROXY_PASS:-}" "$COUNTRY"
        echo "reused ${PROXY_HOST}:${PROXY_PORT} (${COUNTRY}, instance=${INSTANCE})"
        exit 0
      fi
    done
  fi
fi

# Deterministic start point per instance, then the first endpoint that is not
# leased to a different instance.
count="${#C_HOST[@]}"
seed_hash="$(printf '%s' "${INSTANCE}:${COUNTRY}" | sha256sum | cut -c1-8)"
start=$((16#$seed_hash % count))
pick=-1
for offset in $(seq 0 $((count - 1))); do
  i=$(((start + offset) % count))
  endpoint="${C_HOST[$i]}:${C_PORT[$i]}"
  leased=""
  if [[ -n "$REGISTRY" && -f "$REGISTRY" ]]; then
    leased="$(jq -r --arg e "$endpoint" 'select(.endpoint == $e) | .instance' "$REGISTRY" 2>/dev/null | head -n1)"
  fi
  if [[ -z "$leased" || "$leased" == "$INSTANCE" ]]; then
    pick="$i"
    break
  fi
done
if [[ "$pick" -lt 0 ]]; then
  pick="$start"
  echo "warning: every pool endpoint is leased; sharing ${C_HOST[$pick]}:${C_PORT[$pick]}" >&2
fi

endpoint="${C_HOST[$pick]}:${C_PORT[$pick]}"
write_out "${C_TYPE[$pick]}" "${C_HOST[$pick]}" "${C_PORT[$pick]}" "${C_USER[$pick]}" "${C_PASS[$pick]}" "$COUNTRY"

if [[ -n "$STATE" ]]; then
  mkdir -p "$(dirname "$STATE")"
  cp "$OUT" "$STATE"
  {
    echo "PROXY_INSTANCE=$INSTANCE"
    echo "PROXY_ALLOCATED_AT=$(date -u +%FT%TZ)"
  } >> "$STATE"
fi

if [[ -n "$REGISTRY" ]]; then
  mkdir -p "$(dirname "$REGISTRY")"
  if [[ -f "$REGISTRY" ]]; then
    tmp="$(mktemp)"
    jq -c --arg i "$INSTANCE" 'select(.instance != $i)' "$REGISTRY" > "$tmp" 2>/dev/null || true
    mv "$tmp" "$REGISTRY"
  fi
  jq -c -n --arg e "$endpoint" --arg i "$INSTANCE" --arg c "$COUNTRY" \
    --arg t "${C_TYPE[$pick]}" --arg at "$(date -u +%FT%TZ)" \
    '{endpoint: $e, instance: $i, country: $c, type: $t, allocated_at: $at}' >> "$REGISTRY"
fi

echo "allocated ${endpoint} (${COUNTRY}, instance=${INSTANCE})"