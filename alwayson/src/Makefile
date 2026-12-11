GO         ?= go
BIN        ?= bin/alwayson
PKG        ?= ./...
ARGS       ?=
VERSION    ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
COMMIT     ?= $(shell git rev-parse --short HEAD 2>/dev/null || echo unknown)
BUILD_DATE ?= $(shell date -u +%Y-%m-%dT%H:%M:%SZ)
VERSION_PKG := github.com/triageagent-dev/alwayson/internal/version
# -s -w strip the symbol and DWARF tables (~30% smaller, no change in behaviour).
# Override LDFLAGS to keep symbols, for example: make build LDFLAGS='-X $(VERSION_PKG).Version=$(VERSION)'
LDFLAGS    ?= -s -w -X $(VERSION_PKG).Version=$(VERSION) -X $(VERSION_PKG).Commit=$(COMMIT) -X $(VERSION_PKG).BuildDate=$(BUILD_DATE)

.PHONY: all build run test vet lint tidy clean

all: tidy vet test build

build:
	@mkdir -p $(dir $(BIN))
	$(GO) build -trimpath -ldflags "$(LDFLAGS)" -o $(BIN) ./cmd/alwayson

run: build
	./$(BIN) $(ARGS)

test:
	$(GO) test $(PKG)

vet:
	$(GO) vet $(PKG)

lint: vet

tidy:
	$(GO) mod tidy

clean:
	rm -rf bin/
