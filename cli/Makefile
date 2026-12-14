# Makefile for the 业问 Octo CLI (cli/ Go module).
#
# Usage:
#   make build         build ./bin/octo-rag only
#   make install       install only octo-rag without replacing an existing command
#   make compat        additionally build the two legacy names locally
#   make test          go test ./...
#   make test-coverage same with coverage report
#   make lint          go vet (golangci-lint planned)
#   make tidy          go mod tidy
#   make clean         remove ./bin

GOEXE       := $(shell go env GOEXE)
BINARY      := octo-rag$(GOEXE)
BINDIR      ?= $(HOME)/.local/bin
BUILD_DIR   := bin
PKG         := github.com/Tencent/WeKnora/cli

VERSION     := $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
COMMIT      := $(shell git rev-parse --short HEAD 2>/dev/null || echo none)
DATE        := $(shell date -u +%Y-%m-%dT%H:%M:%SZ)

LDFLAGS := -s -w \
	-X $(PKG)/internal/build.Version=$(VERSION) \
	-X $(PKG)/internal/build.Commit=$(COMMIT) \
	-X $(PKG)/internal/build.Date=$(DATE)

.PHONY: build install compat test test-coverage lint tidy clean help

build:
	@mkdir -p $(BUILD_DIR)
	go build -ldflags="$(LDFLAGS)" -o $(BUILD_DIR)/$(BINARY) .

# Create a complete file first. A hard link in the target directory fails
# atomically if a command or symlink appears after the initial check.
install: build
	@set -eu; dir="$(BINDIR)"; test -n "$$dir"; mkdir -p "$$dir"; \
	  dst="$$dir/$(BINARY)"; \
	  if [ -e "$$dst" ] || [ -L "$$dst" ]; then echo "Refusing to replace $$dst" >&2; exit 1; fi; \
	  tmp=$$(mktemp "$$dir/.$(BINARY).XXXXXX"); trap 'rm -f "$$tmp"' EXIT; \
	  cp "$(BUILD_DIR)/$(BINARY)" "$$tmp"; chmod 755 "$$tmp"; ln "$$tmp" "$$dst"

compat: build
	@set -eu; for name in octo$(GOEXE) weknora$(GOEXE); do \
	  dst="$(BUILD_DIR)/$$name"; \
	  if [ -e "$$dst" ] || [ -L "$$dst" ]; then echo "Refusing to replace $$dst" >&2; exit 1; fi; \
	  ln "$(BUILD_DIR)/$(BINARY)" "$$dst"; \
	done

test:
	go test ./...

test-coverage:
	go test -coverprofile=coverage.out ./...
	go tool cover -func=coverage.out

lint:
	go vet ./...

tidy:
	go mod tidy

clean:
	rm -rf $(BUILD_DIR) coverage.out

help:
	@grep -E '^[a-zA-Z_-]+:.*?## .*$$' $(MAKEFILE_LIST) | awk 'BEGIN {FS = ":.*?## "}; {printf "\033[36m%-20s\033[0m %s\n", $$1, $$2}'
