#!/usr/bin/env bash
# Print the PocketBase version pinned in go.mod, without the leading "v".
set -euo pipefail
version=$(sed -nE 's#^(require)?[[:space:]]*ganigeorgiev\.com/pocketbase/pocketbase[[:space:]]+v([0-9]+\.[0-9]+\.[0-9]+)([[:space:]].*)?$#\2#p' "${1:-go.mod}" | head -n 1)
if [[ -z "$version" ]]; then
  echo "PocketBase is not pinned to a stable version in go.mod." >&2
  exit 1
fi
echo "$version"
