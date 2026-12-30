#!/usr/bin/env bash
# Everything that CI checks, except for known vulnerabilities (govulncheck).
set -euo pipefail
cd "$(dirname "$0")/.."

unformatted=$(gofmt -l $(git ls-files '*.go'))
if [[ -n "$unformatted" ]]; then
  echo "not formatted, run gofmt -w:" "$unformatted" >&2
  exit 1
fi
go mod tidy -diff
go vet ./...
go test -race ./...
