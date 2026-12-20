#!/usr/bin/env bash
source "$(dirname "$0")/lib.sh"

log "Go"
[[ -z "$(go tool -modfile=tools.mod golangci-lint fmt --diff cmd internal)" ]] || { echo "not formatted: run make fmt" >&2; exit 1; }
go mod tidy -diff
go vet ./...
[[ -z "$(go fix -diff ./...)" ]] || { echo "run go fix ./..." >&2; exit 1; }
go test -race ./...
go tool -modfile=tools.mod golangci-lint run ./...
go tool -modfile=tools.mod buf lint
go tool -modfile=tools.mod buf generate
git diff --exit-code internal/gen || { echo "internal/gen out of date: run make gen" >&2; exit 1; }
go tool -modfile=tools.mod govulncheck ./...

log "Libraries"
(cd libs && pnpm build && pnpm test)
