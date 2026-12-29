#!/usr/bin/env bash
# Keep one GitHub issue open while the nightly run is failing, and close it once it works.
# env: GH_TOKEN, GH_REPO, RUN_URL, FAILED (true/false), DETAILS
set -euo pipefail
label=nightly-failure
issue=$(gh issue list --label "$label" --state open --limit 1 --json number --jq '.[0].number // empty')

if [[ "${FAILED:?}" == "true" ]]; then
  gh label create "$label" --color B60205 --description "The nightly image build needs attention" --force
  # shellcheck disable=SC2016 # the backticks are Markdown
  body=$(printf 'The nightly run failed. No new image is published until this is fixed. Existing images are unchanged.\n\n```\n%s\n```\n\nLatest failed run: %s\n' "${DETAILS:-}" "${RUN_URL:?}")
  if [[ -n "$issue" ]]; then
    gh issue edit "$issue" --body "$body"
  else
    gh issue create --title "Nightly PocketBase image build is failing" --label "$label" --body "$body"
  fi
elif [[ -n "$issue" ]]; then
  gh issue close "$issue" --comment "Fixed: $RUN_URL"
fi
