GO ?= go
GOFMT ?= gofmt
EXE := $(shell $(GO) env GOEXE)
VERSION ?= $(shell git describe --tags --exact-match 2>/dev/null || echo dev)
COMMIT ?= $(shell git rev-parse --short=12 HEAD 2>/dev/null || echo unknown)
BUILD_FLAGS = -trimpath -buildvcs=false -ldflags '-s -w -X github.com/gni/loop/pkg/buildinfo.Version=$(VERSION) -X github.com/gni/loop/pkg/buildinfo.Commit=$(COMMIT)'

.PHONY: build extras check fmt-check
build:
	$(GO) build $(BUILD_FLAGS) -o loop$(EXE) .

extras:
	@test -d extras || { echo "extras/ is not present in this checkout"; exit 1; }
	mkdir -p bin/plugins bin/extensions
	$(GO) build $(BUILD_FLAGS) -o bin/plugins/web_fetch$(EXE) ./extras/web_fetch
	cp extras/web_fetch/web_fetch.json bin/plugins/
	$(GO) build $(BUILD_FLAGS) -o bin/plugins/search_symbols$(EXE) ./extras/search_symbols
	cp extras/search_symbols/search_symbols.json bin/plugins/
	$(GO) build $(BUILD_FLAGS) -o bin/extensions/export$(EXE) ./extras/export
	$(GO) build $(BUILD_FLAGS) -o bin/extensions/copy$(EXE) ./extras/copy
	$(GO) build $(BUILD_FLAGS) -o bin/extensions/cryptfile$(EXE) ./extras/crypt

fmt-check:
	@unformatted="$$($(GOFMT) -l .)" && \
		if [ -n "$$unformatted" ]; then \
			printf 'Run gofmt on:\n%s\n' "$$unformatted"; \
			exit 1; \
		fi

check: fmt-check
	$(GO) vet ./...
	GOOS=windows $(GO) vet ./...
	$(GO) test -race ./...
	$(GO) build $(BUILD_FLAGS) -o loop$(EXE) .
