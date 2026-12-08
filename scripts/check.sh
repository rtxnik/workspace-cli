#!/usr/bin/env bash
# The fast, local part of .github/workflows/ci.yml: agents run it before a commit, `gates` runs it in CI.
# Left to ci.yml: golangci-lint, the coverage threshold, the mutation harness and the datapath jobs.
set -euo pipefail
cd "$(dirname "$0")/.."

# The toolchain go.mod names, as ci.yml's setup-go uses: gofmt's output differs between Go releases.
GOTOOLCHAIN="go$(go list -m -f '{{.GoVersion}}')"
export GOTOOLCHAIN

go vet ./...
bash scripts/ci/assert-ran_test.sh
bash scripts/ci/govulncheck-gate_test.sh
go test -race ./...

drift="$("$(go env GOROOT)/bin/gofmt" -l .)"
if [ -n "$drift" ]; then echo "gofmt drift:"; echo "$drift"; exit 1; fi

scripts/notes.sh lint
