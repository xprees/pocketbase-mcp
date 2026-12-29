#!/usr/bin/env bash
# Print "true" or "false" for whether a tag exists on ghcr.io.
# Any other answer is an error, so a registry outage can never be read as
# "missing" and lead to an existing tag being overwritten.
#
# usage: image-exists.sh owner/name tag
# env:   GHCR_USER, GHCR_TOKEN
#        FIRST_PUBLISH=true  treat 401/403 as "missing", because the package
#                            does not exist before the very first push
set -euo pipefail
repo=${1:?usage: image-exists.sh owner/name tag}
tag=${2:?usage: image-exists.sh owner/name tag}

denied() {
  if [[ "${FIRST_PUBLISH:-false}" == "true" ]]; then
    echo false
    exit 0
  fi
  echo "ghcr.io refused access to ${repo} (HTTP $1). For the very first release, run the Release workflow with first_publish enabled." >&2
  exit 1
}

body=$(mktemp)
trap 'rm -f "$body"' EXIT

code=$(curl -sS --retry 3 --max-time 30 -o "$body" -w '%{http_code}' \
  -u "${GHCR_USER:?}:${GHCR_TOKEN:?}" \
  "https://ghcr.io/token?service=ghcr.io&scope=repository:${repo}:pull")
case "$code" in
  200) ;;
  401 | 403) denied "$code" ;;
  *) echo "ghcr.io token request failed (HTTP $code)." >&2; exit 1 ;;
esac
token=$(jq -er .token "$body")

code=$(curl -sS --retry 3 --max-time 30 -o /dev/null -w '%{http_code}' --head \
  -H "Authorization: Bearer ${token}" \
  -H "Accept: application/vnd.oci.image.index.v1+json, application/vnd.docker.distribution.manifest.list.v2+json, application/vnd.oci.image.manifest.v1+json, application/vnd.docker.distribution.manifest.v2+json" \
  "https://ghcr.io/v2/${repo}/manifests/${tag}")
case "$code" in
  200) echo true ;;
  404) echo false ;;
  401 | 403) denied "$code" ;;
  *) echo "ghcr.io manifest request failed (HTTP $code)." >&2; exit 1 ;;
esac
