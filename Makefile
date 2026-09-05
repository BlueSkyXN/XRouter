.PHONY: run test race check-docs smoke ci build fmt vet clean docker package package-current release-snapshot checksum

GO ?= go
BINARY ?= xrouter
CONFIG ?= config.example.json
DIST_DIR ?= dist
PACKAGE_DIR ?= $(DIST_DIR)/packages
CGO_ENABLED ?= 0
GOOS ?= $(shell $(GO) env GOOS)
GOARCH ?= $(shell $(GO) env GOARCH)
VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
COMMIT ?= $(shell git rev-parse --short HEAD 2>/dev/null || echo unknown)
DATE ?= $(shell date -u +%Y-%m-%dT%H:%M:%SZ)
LDFLAGS ?= -s -w -X main.version=$(VERSION) -X main.commit=$(COMMIT) -X main.date=$(DATE)
PLATFORMS ?= linux/amd64 linux/arm64 darwin/amd64 darwin/arm64 windows/amd64
BIN_EXT :=
ifeq ($(GOOS),windows)
BIN_EXT := .exe
endif
PACKAGE_NAME := xrouter_$(VERSION)_$(GOOS)_$(GOARCH)

run:
	$(GO) run . -config $(CONFIG)

fmt:
	gofmt -w *.go

vet:
	$(GO) vet ./...

test:
	$(GO) test ./...

race:
	$(GO) test -race -count=1 ./...

check-docs:
	scripts/check-docs.sh

build:
	mkdir -p $(DIST_DIR)
	CGO_ENABLED=$(CGO_ENABLED) GOOS=$(GOOS) GOARCH=$(GOARCH) $(GO) build -trimpath -ldflags="$(LDFLAGS)" -o $(DIST_DIR)/$(BINARY)$(BIN_EXT) .

smoke: build
	scripts/smoke-local.sh

ci: check-docs vet test race build smoke release-snapshot

docker:
	docker build \
		--build-arg VERSION=$(VERSION) \
		--build-arg COMMIT=$(COMMIT) \
		--build-arg DATE=$(DATE) \
		-t xrouter:$(VERSION) .

clean:
	rm -rf $(DIST_DIR)

package: clean test package-current

package-current: build
	rm -rf $(PACKAGE_DIR)/$(PACKAGE_NAME)
	mkdir -p $(PACKAGE_DIR)/$(PACKAGE_NAME)
	cp $(DIST_DIR)/$(BINARY)$(BIN_EXT) $(PACKAGE_DIR)/$(PACKAGE_NAME)/
	cp README.md LICENSE config.example.json $(PACKAGE_DIR)/$(PACKAGE_NAME)/
	cp -R docs examples $(PACKAGE_DIR)/$(PACKAGE_NAME)/
	if [ "$(GOOS)" = "windows" ]; then \
		(cd $(PACKAGE_DIR) && zip -qr $(PACKAGE_NAME).zip $(PACKAGE_NAME)); \
	else \
		tar -C $(PACKAGE_DIR) -czf $(PACKAGE_DIR)/$(PACKAGE_NAME).tar.gz $(PACKAGE_NAME); \
	fi

release-snapshot: clean test
	set -e; for platform in $(PLATFORMS); do \
		goos=$${platform%/*}; \
		goarch=$${platform#*/}; \
		$(MAKE) GOOS=$$goos GOARCH=$$goarch package-current; \
	done
	$(MAKE) checksum

checksum:
	cd $(PACKAGE_DIR) && { \
		set -e; found=0; \
		for archive in *.tar.gz *.zip; do \
			[ -f "$$archive" ] || continue; \
			found=1; \
			if command -v sha256sum >/dev/null 2>&1; then \
				sha256sum "$$archive"; \
			else \
				shasum -a 256 "$$archive"; \
			fi; \
		done; \
		[ "$$found" -eq 1 ] || { echo "No release archives found" >&2; exit 1; }; \
	} > SHA256SUMS.tmp && mv SHA256SUMS.tmp SHA256SUMS
