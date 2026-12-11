VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
COMMIT  ?= $(shell git rev-parse --short=12 HEAD 2>/dev/null)
DATE    ?= $(shell date -u +%Y-%m-%dT%H:%M:%SZ)
PKG     := github.com/saembit/concertmaster/internal/buildinfo
LDFLAGS := -s -w -X $(PKG).Version=$(VERSION) -X $(PKG).Commit=$(COMMIT) -X $(PKG).Date=$(DATE)

.PHONY: build test race cover lint fmt gen gen-check contracts dev clean

build:
	CGO_ENABLED=0 go build -trimpath -ldflags '$(LDFLAGS)' -o .bin/cm ./cmd/cm

test:
	go test ./...

race:
	go test -race ./...

cover:
	go test -coverpkg=./internal/... -coverprofile=coverage.out ./internal/...
	go tool cover -func=coverage.out | tail -1

lint:
	golangci-lint run ./...

fmt:
	gofmt -s -w cmd internal

gen:
	scripts/gen-proto.sh

# Fails when generated code is out of date with proto/
gen-check: gen
	git diff --exit-code -- gen

# Regenerates vendored Geas contract C once the geas flavor lands (M3b)
contracts:
	@echo "contracts: nothing to do until M3b"

dev: build
	.bin/cm dev

clean:
	rm -rf .bin dist coverage.out
