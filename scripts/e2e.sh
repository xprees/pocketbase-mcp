#!/usr/bin/env bash
# Runs the sign-in pages in a real browser. Needs Go and Node.
# usage: e2e.sh [--install]   --install also downloads the browser, for CI
set -euo pipefail
cd "$(dirname "$0")/.."
binary=$(mktemp -d)/pocketbase
trap 'rm -rf "$(dirname "$binary")"' EXIT
go build -o "$binary" ./cmd/pocketbase
cd e2e
npm ci --no-fund --no-audit
if [[ "${1:-}" == "--install" ]]; then npx playwright install --with-deps chromium; fi
node signin.js "$binary"
