#!/usr/bin/env bash
# Tests that an image keeps old data: upgrades, a migration that fails, and a
# backup restored into a new volume.
# usage: upgrade.sh IMAGE [PREVIOUS_IMAGE]
# It always upgrades testdata/saved, and the data of PREVIOUS_IMAGE if given.
set -euo pipefail
image=${1:?usage: upgrade.sh IMAGE [PREVIOUS_IMAGE]}
previous=${2:-}
root=$(cd "$(dirname "$0")/.." && pwd)
name="pbmcp-upgrade-$$"
work=$(mktemp -d)
volumes=()

cleanup() {
  docker rm -f "$name" >/dev/null 2>&1 || true
  for v in "${volumes[@]}"; do docker volume rm -f "$v" >/dev/null 2>&1 || true; done
  rm -rf "$work"
}
trap cleanup EXIT

pass() { echo "ok    $1"; }
fail() {
  echo "FAIL  $1" >&2
  docker logs "$name" 2>&1 | tail -n 40 >&2 || true
  exit 1
}

volume=""
new_volume() {
  volume="$name-${#volumes[@]}"
  docker volume create "$volume" >/dev/null
  volumes+=("$volume")
}

# start IMAGE MIGRATIONS_DIR: runs examples/minimal on $volume
start() {
  docker rm -f "$name" >/dev/null 2>&1 || true
  docker run -d --name "$name" -p 127.0.0.1::8080 -v "$volume:/pb/pb_data" \
    -v "$root/examples/minimal/mcp.yaml:/pb/mcp.yaml:ro" \
    -v "$root/examples/minimal/pb_hooks:/pb/pb_hooks:ro" \
    -v "$2:/pb/pb_migrations:ro" "$1" >/dev/null
}

wait_healthy() {
  base="http://127.0.0.1:$(docker port "$name" 8080/tcp | head -n 1 | sed 's/.*://')"
  for _ in $(seq 1 60); do
    if curl -fsS -o /dev/null "$base/api/health" 2>/dev/null; then return 0; fi
    sleep 0.5
  done
  return 1
}

api() { curl -fsS -H 'Content-Type: application/json' "$@"; }

# notes KEY -> the texts of the account's notes, read through MCP
notes() {
  api "$base/mcp" -H "Authorization: Bearer $1" -H 'Accept: application/json, text/event-stream' \
    -d '{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"list_notes","arguments":{}}}' \
    | sed 's/^data: //' | jq -er -R 'fromjson? | .result | select(.isError != true) | .structuredContent.items[].text'
}

# check KEY PASSWORD WHAT: the account, its key and its note still work
check() {
  api -o /dev/null "$base/api/collections/users/auth-with-password" \
    -d "{\"identity\":\"saved@example.com\",\"password\":\"$2\"}" || fail "$3: the password still works"
  [[ "$(notes "$1")" == "kept" ]] || fail "$3: the API key still reads the note"
  pass "$3"
}

migrations="$root/examples/minimal/pb_migrations"

# See testdata/README.md. This key works only with the saved database.
saved_key=pbmcp_wmZwjJN90ZT20T8m9jaBszMctHXHTv6RVTJ5fuRsQo7
new_volume
docker run --rm --user 0 --entrypoint sh -v "$volume:/data" -v "$root/testdata/saved:/saved:ro" "$image" \
  -c 'cp /saved/data.db /data/ && chown -R 10001:10001 /data'
start "$image" "$migrations"
wait_healthy || fail "starts on the saved database"
check "$saved_key" saved-test-1 "the saved database is upgraded"

# PocketBase applies all new migrations or none. The project's first one is fine.
cp -R "$migrations" "$work/migrations"
cat >"$work/migrations/1999999998_good.js" <<'JS'
migrate((app) => app.save(new Collection({ type: "base", name: "half_done", listRule: "" })), () => {})
JS
cat >"$work/migrations/1999999999_bad.js" <<'JS'
migrate(() => { throw new Error("broken on purpose") }, () => {})
JS
chmod -R a+rX "$work"
start "$image" "$work/migrations"
if ! code=$(timeout 30 docker wait "$name"); then fail "a failed migration stops startup"; fi
[[ "$code" != "0" ]] || fail "a failed migration exits with an error"
logs=$(docker logs "$name" 2>&1)
grep -q "broken on purpose" <<<"$logs" || fail "the log says why the migration failed"
start "$image" "$migrations"
wait_healthy || fail "starts again after a failed migration"
code=$(curl -sS -o /dev/null -w '%{http_code}' "$base/api/collections/half_done/records")
[[ "$code" == "404" ]] || fail "nothing of a failed run is applied (got $code)"
check "$saved_key" saved-test-1 "a failed migration stops startup and changes nothing"

# A backup from the dashboard, unpacked into an empty volume.
docker exec "$name" /pb/pocketbase superuser upsert root@example.com upgrade-test-1 >/dev/null 2>&1 || fail "a superuser can be created"
token=$(api "$base/api/collections/_superusers/auth-with-password" \
  -d '{"identity":"root@example.com","password":"upgrade-test-1"}' | jq -er .token) || fail "a superuser can sign in"
api "$base/api/backups" -H "Authorization: $token" -d '{"name":"test.zip"}' || fail "a backup is made"
file_token=$(api -X POST "$base/api/files/token" -H "Authorization: $token" | jq -er .token) || fail "a file token is given"
curl -fsS -o "$work/test.zip" "$base/api/backups/test.zip?token=$file_token" || fail "the backup can be downloaded"
chmod 644 "$work/test.zip"
new_volume
docker run --rm --user 0 --entrypoint sh -v "$volume:/data" -v "$work/test.zip:/test.zip:ro" "$image" \
  -c 'unzip -q /test.zip -d /data && chown -R 10001:10001 /data'
start "$image" "$migrations"
wait_healthy || fail "starts on a restored backup"
check "$saved_key" saved-test-1 "a backup works in a new container"

if [[ -n "$previous" ]]; then
  new_volume
  start "$previous" "$migrations"
  wait_healthy || fail "the previous image starts"
  api -o /dev/null "$base/api/collections/users/records" \
    -d '{"email":"saved@example.com","password":"previous-1","passwordConfirm":"previous-1"}' || fail "the previous image makes an account"
  token=$(api "$base/api/collections/users/auth-with-password" \
    -d '{"identity":"saved@example.com","password":"previous-1"}' | jq -er .token) || fail "the previous image signs in"
  api -o /dev/null "$base/api/collections/notes/records" -H "Authorization: $token" -d '{"text":"kept"}' || fail "the previous image makes a note"
  key=$(api "$base/api/mcp/keys" -H "Authorization: $token" -d '{"name":"previous"}' | jq -er .key) || fail "the previous image makes a key"
  docker stop "$name" >/dev/null
  start "$image" "$migrations"
  wait_healthy || fail "starts on the data of the previous image"
  check "$key" previous-1 "the data of $previous is upgraded"
fi

echo "All upgrade tests passed for $image"
