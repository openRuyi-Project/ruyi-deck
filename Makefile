ARCH ?= amd64
VERSION ?= dev
GIT_COMMIT ?= $(shell git rev-parse --short HEAD 2>/dev/null || echo "")
BUILD_DATE ?= $(shell date -u +"%Y-%m-%dT%H:%M:%SZ")

MODULE := github.com/openRuyi-Project/ruyi-deck
CLI_PKG := $(MODULE)/internal/cli
LDFLAGS := -s -w \
	-X '$(CLI_PKG).Version=$(VERSION)' \
	-X '$(CLI_PKG).GitCommit=$(GIT_COMMIT)' \
	-X '$(CLI_PKG).BuildDate=$(BUILD_DATE)'

OUTPUT := bin/ruyi-deck-linux-$(ARCH)

.PHONY: build test vet clean

build:
	@mkdir -p bin
	CGO_ENABLED=0 GOOS=linux GOARCH=$(ARCH) go build -trimpath -ldflags "$(LDFLAGS)" -o $(OUTPUT) ./cmd/ruyi-deck

test:
	go test ./...

vet:
	go vet ./...

clean:
	rm -rf bin
