#!/usr/bin/env bash
# Decide what the nightly run does. Prints key=value lines for $GITHUB_OUTPUT.
#
#   action=update   a newer PocketBase exists: bump, test, tag, publish
#   action=publish  the newest tag has no image yet: finish an interrupted release
#   action=none     nothing to do
#
# usage: plan-nightly.sh LATEST_VERSION owner/name
set -euo pipefail
here=$(cd "$(dirname "$0")" && pwd)
latest=${1:?usage: plan-nightly.sh LATEST_VERSION owner/name}
repo=${2:?usage: plan-nightly.sh LATEST_VERSION owner/name}
[[ "$latest" =~ ^[0-9]+\.[0-9]+\.[0-9]+$ ]] || { echo "Invalid version: $latest" >&2; exit 1; }

current=$("$here/current-pocketbase.sh")
newest=$(printf '%s\n%s\n' "$current" "$latest" | sort -V | tail -n 1)
released=$(git tag --list "v${current}-*" | { grep -E -- '-[0-9]+$' || true; } | sort -V | tail -n 1)

published=false
if [[ -n "$released" ]]; then
  published=$("${IMAGE_EXISTS:-$here/image-exists.sh}" "$repo" "${released#v}")
fi

# Before the first manual release, Nightly must not publish anything.
ever_released=$(git tag --list 'v*' | { grep -cE '^v[0-9]+\.[0-9]+\.[0-9]+-[0-9]+$' || true; })

action=none
tag=$released
if [[ "$ever_released" == "0" ]]; then
  echo "No release yet. Run the Release workflow once with first_publish enabled." >&2
elif [[ "$latest" != "$current" && "$newest" == "$latest" ]]; then
  action=update
  tag=$("$here/next-tag.sh" "$latest")
elif [[ -n "$released" && "$published" == "false" ]]; then
  action=publish
fi

echo "action=$action"
echo "current=$current"
echo "latest=$latest"
echo "tag=$tag"
# The image to scan tonight. Empty when nothing has been published.
if [[ "$published" == "true" ]]; then echo "scan=${released#v}"; else echo "scan="; fi
