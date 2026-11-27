GO              ?= go
PKG             := github.com/rezify-labs/rezify
VERSION         ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
COMMIT          := $(shell git rev-parse --short HEAD 2>/dev/null || echo none)
DATE            := $(shell date -u +%Y-%m-%dT%H:%M:%SZ)
LDFLAGS         := -s -w -X $(PKG)/internal/buildinfo.Version=$(VERSION) -X $(PKG)/internal/buildinfo.Commit=$(COMMIT) -X $(PKG)/internal/buildinfo.Date=$(DATE)
REDOCLY_VERSION := 2.83.0
SQLC_IMAGE      := sqlc/sqlc:1.31.1@sha256:70f53171d27b2424e9358869975455a6e955a5aa8e58a998a270a6e34e525537
SQLC            := docker run --rm -u "$$(id -u):$$(id -g)" -v "$$PWD:/src" -w /src $(SQLC_IMAGE)

.PHONY: dashboard build test lint vuln spec-lint tidy-check fakes check sqlc-diff sqlc-generate proto-generate proto-check

build:
	$(GO) build -trimpath -ldflags "$(LDFLAGS)" -o bin/rezify ./cmd/rezify

test:
	$(GO) test -race -count=1 ./...

lint:
	golangci-lint run

vuln:
	govulncheck ./...

spec-lint:
	npx --yes @redocly/cli@$(REDOCLY_VERSION) lint --config openapi/redocly.yaml openapi/rezify.yaml
	npx --yes @redocly/cli@$(REDOCLY_VERSION) lint --config openapi/redocly-gen.yaml openapi/gen/rezify/v1/*.openapi.yaml

tidy-check:
	$(GO) mod tidy && git diff --exit-code go.mod go.sum

fakes:
	$(GO) run ./cmd/rezify-fakes

check: tidy-check lint vuln test spec-lint sqlc-diff proto-check

sqlc-diff:
	$(SQLC) diff

sqlc-generate:
	$(SQLC) generate

BUF := $(GO) tool -modfile=tools/buf/go.mod buf

proto-generate:
	$(BUF) lint
	$(BUF) generate
	$(BUF) generate --template buf.gen.client.yaml --path proto/rezify/v1/client.proto
	$(BUF) generate --template buf.gen.dashboard.yaml --path proto/rezify/v1/dashboard.proto

proto-check: proto-generate
	test -z "$$(git status --porcelain -- internal/gen openapi/gen)"

# The dashboard is built into internal/dashboardui/dist and embedded by make build.
dashboard:
	cd dashboard && npm ci && npm run build
