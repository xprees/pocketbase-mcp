#!/usr/bin/env bash
# Print the newest published image that is older than TAG, or the newest of all
# without TAG. Prints nothing before the first release.
# Needs all git tags (checkout with fetch-depth: 0).
#
# usage: previous-image.sh owner/name [TAG]
# env:   GHCR_USER, GHCR_TOKEN
set -euo pipefail
here=$(cd "$(dirname "$0")" && pwd)
repo=${1:?usage: previous-image.sh owner/name [TAG]}
before=${2:-}

mapfile -t tags < <(git tag --list 'v*' | { grep -E '^v[0-9]+\.[0-9]+\.[0-9]+-[0-9]+$' || true; } | sort -rV)
for tag in "${tags[@]}"; do
  if [[ -n "$before" ]]; then
    [[ "$tag" != "$before" ]] || continue
    [[ "$(printf '%s\n%s\n' "$tag" "$before" | sort -V | head -n 1)" == "$tag" ]] || continue
  fi
  # A tag whose release was interrupted has no image.
  exists=$("${IMAGE_EXISTS:-$here/image-exists.sh}" "$repo" "${tag#v}")
  if [[ "$exists" == "true" ]]; then
    echo "ghcr.io/$repo:${tag#v}"
    exit 0
  fi
done
