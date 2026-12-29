#!/usr/bin/env bash
# Black-box test of a built image, run before anything is published.
# It covers startup, the unauthenticated surface and persistence. Signed-in
# behaviour belongs in the Go tests.
# usage: smoke.sh [--example minimal|basic] IMAGE
# "basic", the default, has custom tools and must pass before a release.
set -euo pipefail
example=basic
if [[ "${1:-}" == "--example" ]]; then
  example=$2
  shift 2
fi
image=${1:?usage: smoke.sh [--example minimal|basic] IMAGE}
root=$(cd "$(dirname "$0")/.." && pwd)
config="$root/examples/$example/mcp.yaml"
mapfile -t paths < <(sed -n 's/^ *path: *//p' "$config")
[[ ${#paths[@]} -gt 0 ]] || { echo "no profiles in $config" >&2; exit 1; }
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
  -v "$config:/pb/mcp.yaml:ro"
  -v "$root/examples/$example/pb_migrations:/pb/pb_migrations:ro"
  -v "$root/examples/$example/pb_hooks:/pb/pb_hooks:ro"
)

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

for path in "${paths[@]}"; do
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

profile=$(sed -n '/^profiles:/,$ s/^  \([a-z][a-z0-9_-]*\): *$/\1/p' "$config" | head -n 1)
page=$(curl -fsS "$base/api/mcp/apps/$profile") || fail "the connected-apps page is served"
grep -q 'id="mcp-connections"' <<<"$page" || fail "the connected-apps page is served"
pass "the connected-apps page is served"

if [[ "$example" == "minimal" ]]; then
  # A real key, from the command line to a record.
  curl -fsS -o /dev/null "$base/api/collections/users/records" -H 'Content-Type: application/json' \
    -d '{"email":"smoke@example.com","password":"smoke-test-1","passwordConfirm":"smoke-test-1"}' \
    || fail "an account can be created"
  key=$(docker exec "$name" /pb/pocketbase mcp keys create --profile users --account smoke@example.com --name smoke 2>/dev/null) \
    || fail "the command line creates an API key"
  result=$(curl -fsS "$base/mcp" -H "Authorization: Bearer $key" -H 'Content-Type: application/json' \
    -H 'Accept: application/json, text/event-stream' \
    -d '{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"create_notes","arguments":{"text":"from the smoke test"}}}') \
    || fail "an API key can call a tool"
  # The owner is set by a hook, so this also proves that hooks run.
  [[ "$result" == *"from the smoke test"* ]] && [[ "$result" =~ \"owner\":\"[a-z0-9]{15}\" ]] \
    || fail "a tool creates a record and runs its hook: $result"
  pass "an API key creates a record through MCP"
fi

if [[ "$example" == "basic" ]]; then
  # A superuser signs in, creates a key, and uses a JS job, a JS tool, a cron
  # job and a view through it.
  docker exec "$name" /pb/pocketbase superuser upsert smoke@example.com smoke-test-1 >/dev/null 2>&1 || fail "a superuser can be created"
  token=$(curl -fsS "$base/api/collections/_superusers/auth-with-password" -H 'Content-Type: application/json' \
    -d '{"identity":"smoke@example.com","password":"smoke-test-1"}' | jq -r .token) || fail "a superuser can sign in"
  author=$(curl -fsS "$base/api/collections/users/records" -H "Authorization: $token" -H 'Content-Type: application/json' \
    -d '{"email":"author@example.com","password":"smoke-test-1","passwordConfirm":"smoke-test-1"}' | jq -r .id) || fail "an account can be created"
  key=$(curl -fsS "$base/api/mcp/keys" -H "Authorization: $token" -H 'Content-Type: application/json' \
    -d '{"name":"smoke"}' | jq -r .key) || fail "a superuser can create an API key"

  # call TOOL ARGUMENTS -> prints the structured result, or fails
  call() {
    curl -fsS "$base/mcp/admin" -H "Authorization: Bearer $key" -H 'Content-Type: application/json' \
      -H 'Accept: application/json, text/event-stream' \
      -d "{\"jsonrpc\":\"2.0\",\"id\":1,\"method\":\"tools/call\",\"params\":{\"name\":\"$1\",\"arguments\":$2}}" \
      | sed 's/^data: //' | jq -ec -R 'fromjson? | .result | select(.isError != true) | .structuredContent'
  }
  job=$(call import_posts "{\"author\":\"$author\",\"titles\":[\"One\",\"Two\"]}" | jq -r .id) || fail "a job starts"
  for _ in $(seq 1 20); do
    status=$(call get_job_status "{\"id\":\"$job\"}") || fail "a job has a status"
    [[ "$(jq -r .state <<<"$status")" == "running" ]] || break
    sleep 0.5
  done
  jq -e '.state == "succeeded" and .result.imported == 2' <<<"$status" >/dev/null || fail "a job ends with its result: $status"
  pass "a job runs in the background and reports its result"

  post=$(call list_posts '{}' | jq -r '.items[0].id') || fail "the records of the job are there"
  call publish_post "{\"id\":\"$post\"}" | jq -e '.status == "published"' >/dev/null || fail "a JS tool changes a record"
  if call publish_post "{\"id\":\"$post\"}" >/dev/null; then fail "a JS tool refuses a second call"; fi
  call archive_old_posts '{}' | jq -e '.started' >/dev/null || fail "a cron job starts"
  pass "JS tools and cron jobs work"
fi

docker exec "$name" sh -c 'echo keep > /pb/pb_data/.smoke'
docker rm -f "$name" >/dev/null
docker run -d --name "$name" -p 127.0.0.1::8080 -v "$volume:/pb/pb_data" "${mounts[@]}" "$image" >/dev/null
wait_healthy || fail "starts again on existing data"
docker exec "$name" test -f /pb/pb_data/.smoke || fail "data survives a new container"
pass "data survives a new container"
docker rm -f "$name" >/dev/null

# An invalid config must stop startup within 30 seconds, with a non-zero exit code.
sed 's/^version: 1$/version: 1\nunknownKey: true/' "$config" >"$work/bad.yaml"
chmod 755 "$work"
chmod 644 "$work/bad.yaml"
docker run -d --name "$name" -v "$work/bad.yaml:/pb/mcp.yaml:ro" "${mounts[@]:2}" "$image" >/dev/null
if ! code=$(timeout 30 docker wait "$name"); then fail "an invalid config stops startup"; fi
[[ "$code" != "0" ]] || fail "an invalid config exits with an error"
logs=$(docker logs "$name" 2>&1)
grep -q unknownKey <<<"$logs" || fail "the error names the bad key"
pass "an invalid config stops startup and names the bad key"

echo "All smoke tests passed for $image with examples/$example"
