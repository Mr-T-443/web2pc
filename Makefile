BIN := web2pc
PKG := ./cmd/web2pc
GO := $(shell command -v go 2>/dev/null)
LIZARD := $(shell command -v lizard 2>/dev/null)
PREFIX ?= $(HOME)/.local/bin

ifeq ($(GO),)
$(error "go toolchain not found in PATH — install Go 1.22+ before building")
endif

.PHONY: run debug release cross-build kill download install uninstall test clean audit

run: release
	./$(BIN)

debug:
	CGO_ENABLED=1 $(GO) build -race -gcflags="all=-N -l" -o $(BIN) $(PKG)
	./$(BIN)

release:
	CGO_ENABLED=0 $(GO) build -trimpath -ldflags="-s -w" -o $(BIN) $(PKG)

cross-build:
	@mkdir -p dist
	@for target in \
		linux/amd64 linux/arm64 linux/arm linux/mipsle \
		windows/amd64 windows/arm64 \
		darwin/amd64 darwin/arm64 \
		freebsd/amd64 freebsd/arm64 \
		openbsd/amd64 \
		android/arm64; do \
		os=$${target%/*}; arch=$${target#*/}; ext=""; \
		if [ "$$os" = "windows" ]; then ext=".exe"; fi; \
		echo "Building $$os/$$arch..."; \
		CGO_ENABLED=0 GOOS=$$os GOARCH=$$arch $(GO) build -trimpath -ldflags="-s -w" -o "dist/$(BIN)-$$os-$$arch$$ext" $(PKG) || exit 1; \
	done
	@echo "All 12 cross-platform targets built in dist/"

kill:
	-pkill -x "$(BIN)" 2>/dev/null || true

download:
	$(GO) mod download && $(GO) mod tidy

install: release
	install -d $(PREFIX)
	install -m 0755 $(BIN) $(PREFIX)/$(BIN)
	@echo "Installed $(PREFIX)/$(BIN)"

uninstall:
	rm -f $(PREFIX)/$(BIN) $(BIN)
	rm -rf dist

test:
	$(GO) test -race -v ./...

clean:
	rm -rf $(BIN) $(BIN).exe dist *.test *.out coverage.txt

audit:
ifeq ($(LIZARD),)
	$(error "lizard not found in PATH — install lizard to run complexity audit")
endif
	$(LIZARD) -C 10 -w -x "*/vendor/*" cmd/ internal/
	$(GO) vet ./...
