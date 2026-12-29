#!/usr/bin/env bash
# Every check a change must pass. CI, Nightly and Release all run this file.
set -euo pipefail
GOVULNCHECK_VERSION=v1.11.0

echo "==> gofmt"
unformatted=$(gofmt -l .)
if [[ -n "$unformatted" ]]; then
  echo "Not formatted:"
  echo "$unformatted"
  exit 1
fi

echo "==> go mod tidy"
go mod tidy -diff

echo "==> go vet"
go vet ./...

echo "==> go test"
go test -race -count=1 ./...

echo "==> a separate module that imports this one"
(cd examples/go-tools && go mod tidy -diff && go vet ./... && go test -race -count=1 ./...)

echo "==> govulncheck"
go run "golang.org/x/vuln/cmd/govulncheck@${GOVULNCHECK_VERSION}" ./...
