#!/usr/bin/env bash
# Print the newest stable PocketBase version, without the leading "v".
# Uses the release API of PocketBase's own host. The query is the one Coolify's
# image uses, which matches the built-in `pocketbase update` command.
# Pass a file as $1 to parse a saved response instead (used in tests).
set -euo pipefail

if [[ $# -ge 1 ]]; then
  body=$(cat "$1")
else
  body=$(curl -fsSL --retry 5 --retry-all-errors --max-time 30 -G \
    https://ganigeorgiev.com/api/collections/releases/records \
    --data-urlencode "perPage=20" \
    --data-urlencode "skipTotal=1" \
    --data-urlencode "sort=-semver" \
    --data-urlencode 'filter=channel.name="default" && channel.repository.name="pocketbase" && channel.repository.project.name="pocketbase"')
fi

# Keep plain X.Y.Z only, so release candidates are never built.
version=$(jq -r '.items[].tag' <<<"$body" \
  | sed 's/^v//' \
  | { grep -E '^[0-9]+\.[0-9]+\.[0-9]+$' || true; } \
  | sort -V | tail -n 1)

if [[ -z "$version" ]]; then
  echo "No stable PocketBase version found in the release API response." >&2
  exit 1
fi
echo "$version"
