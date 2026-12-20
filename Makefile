.PHONY: dev build test gen lint fmt vuln

TOOL := go tool -modfile=tools.mod

dev:
	go run ./cmd/gateway

build:
	CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o bin/gateway ./cmd/gateway

test:
	go test -race ./...

gen:
	$(TOOL) buf generate

lint:
	$(TOOL) golangci-lint run ./...
	$(TOOL) buf lint

fmt:
	$(TOOL) golangci-lint fmt ./...

vuln:
	$(TOOL) govulncheck ./...
