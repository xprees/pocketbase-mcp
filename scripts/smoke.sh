#!/usr/bin/env bash
# Black-box test of a built image, run before anything is published.
# It covers startup, the unauthenticated surface and persistence. Signed-in
# behaviour belongs in the Go tests.
# usage: smoke.sh [--base-only] IMAGE
# --base-only skips everything that needs mcp.yaml. CI uses it only until the
# config loader exists (Phase 1 of PLAN.md). A release must never use it.
set -euo pipefail
base_only=false
if [[ "${1:-}" == "--base-only" ]]; then
  base_only=true
  shift
fi
image=${1:?usage: smoke.sh [--base-only] IMAGE}
root=$(cd "$(dirname "$0")/.." && pwd)
name="pbmcp-smoke-$$"
volume="$name-data"
work=$(mktemp -d)

cleanup() {
  docker rm -f "$name" >/dev/null 2>&1 || true
  docker volume rm -f "$volume" >/dev/null 2>&1 || true
  rm -rf "$work"
}
trap cleanup EXIT

pass() { echo "ok    $1"; }
fail() {
  echo "FAIL  $1" >&2
  docker logs "$name" 2>&1 | tail -n 40 >&2 || true
  exit 1
}

mounts=(
  -v "$root/examples/basic/mcp.yaml:/pb/mcp.yaml:ro"
  -v "$root/examples/basic/pb_migrations:/pb/pb_migrations:ro"
  -v "$root/examples/basic/pb_hooks:/pb/pb_hooks:ro"
)

if $base_only; then mounts=(); fi

wait_healthy() {
  port=$(docker port "$name" 8080/tcp | head -n 1 | sed 's/.*://')
  base="http://127.0.0.1:$port"
  for _ in $(seq 1 60); do
    if curl -fsS -o /dev/null "$base/api/health" 2>/dev/null; then return 0; fi
    sleep 1
  done
  return 1
}

# mcp_post PATH OUTPUT_HEADERS [curl options] -> prints the HTTP status
mcp_post() {
  local path=$1 headers=$2
  shift 2
  curl -sS -o /dev/null -D "$headers" -w '%{http_code}' -X POST "$base$path" \
    -H 'Content-Type: application/json' \
    -H 'Accept: application/json, text/event-stream' \
    "$@" \
    -d '{"jsonrpc":"2.0","id":1,"method":"tools/list","params":{}}'
}

docker run -d --name "$name" -p 127.0.0.1::8080 -v "$volume:/pb/pb_data" "${mounts[@]}" "$image" >/dev/null
wait_healthy || fail "server becomes healthy"
pass "server becomes healthy"

[[ "$(docker exec "$name" id -u)" != "0" ]] || fail "does not run as root"
pass "does not run as root"

help=$(docker exec "$name" /pb/pocketbase --help 2>&1) || fail "the binary prints its help"
if grep -Eq '^[[:space:]]+update[[:space:]]' <<<"$help"; then
  fail "self-update command is absent"
fi
pass "self-update command is absent"

if ! $base_only; then
for path in /mcp /mcp/admin; do
  code=$(mcp_post "$path" "$work/headers")
  [[ "$code" == "401" ]] || fail "$path without a token gives 401 (got $code)"
  grep -iq '^www-authenticate:.*resource_metadata=' "$work/headers" \
    || fail "$path sends resource_metadata in WWW-Authenticate"

  code=$(mcp_post "$path" "$work/headers" -H 'Authorization: Bearer not-a-real-token')
  [[ "$code" == "401" ]] || fail "$path with a bad token gives 401 (got $code)"
  # This header proves that our handler answered, not PocketBase's own middleware.
  grep -iq '^www-authenticate:.*resource_metadata=' "$work/headers" \
    || fail "$path handles bad tokens itself (is pbRejectUnknownToken still bound?)"

  curl -fsS "$base/.well-known/oauth-protected-resource$path" \
    | jq -e --arg path "$path" '(.resource | endswith($path)) and (.authorization_servers | length > 0)' >/dev/null \
    || fail "$path has protected-resource metadata"
  pass "$path refuses unknown callers and points them to sign-in"
done

curl -fsS "$base/.well-known/oauth-authorization-server" \
  | jq -e '.client_id_metadata_document_supported == true and (.registration_endpoint | not)' >/dev/null \
  || fail "CIMD is advertised and DCR is not"
pass "CIMD is advertised and DCR is not"
fi

docker exec "$name" sh -c 'echo keep > /pb/pb_data/.smoke'
docker rm -f "$name" >/dev/null
docker run -d --name "$name" -p 127.0.0.1::8080 -v "$volume:/pb/pb_data" "${mounts[@]}" "$image" >/dev/null
wait_healthy || fail "starts again on existing data"
docker exec "$name" test -f /pb/pb_data/.smoke || fail "data survives a new container"
pass "data survives a new container"
docker rm -f "$name" >/dev/null

if $base_only; then
  echo "Base smoke tests passed for $image. The MCP tests were skipped."
  exit 0
fi

# An invalid config must stop startup within 30 seconds, with a non-zero exit code.
sed 's/^version: 1$/version: 1\nunknownKey: true/' "$root/examples/basic/mcp.yaml" >"$work/bad.yaml"
chmod 755 "$work"
chmod 644 "$work/bad.yaml"
docker run -d --name "$name" -v "$work/bad.yaml:/pb/mcp.yaml:ro" "${mounts[@]:2}" "$image" >/dev/null
if ! code=$(timeout 30 docker wait "$name"); then fail "an invalid config stops startup"; fi
[[ "$code" != "0" ]] || fail "an invalid config exits with an error"
logs=$(docker logs "$name" 2>&1)
grep -q unknownKey <<<"$logs" || fail "the error names the bad key"
pass "an invalid config stops startup and names the bad key"

echo "All smoke tests passed for $image"
