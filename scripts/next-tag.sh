#!/usr/bin/env bash
# Print the next release tag for a PocketBase version: v0.43.3 -> v0.43.3-1, then -2, ...
# Needs all git tags (checkout with fetch-depth: 0).
set -euo pipefail
version=${1:?usage: next-tag.sh X.Y.Z}
[[ "$version" =~ ^[0-9]+\.[0-9]+\.[0-9]+$ ]] || { echo "Invalid version: $version" >&2; exit 1; }
last=$(git tag --list "v${version}-*" \
  | sed "s/^v${version}-//" \
  | { grep -E '^[0-9]+$' || true; } \
  | sort -n | tail -n 1)
echo "v${version}-$(( ${last:-0} + 1 ))"
