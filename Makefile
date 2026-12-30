.PHONY: run test race check-docs smoke ci build fmt vet clean docker docker-platform package package-current release-snapshot checksum

DIST_DIR ?= dist
# Make 在读取规则时立即展开目标和前置条件。先定义，避免在干净目录跳过前端构建。
WEBUI_STAMP := $(DIST_DIR)/.webui-built
WEBUI_SRC := Makefile web/index.html web/tsconfig.json web/vite.config.ts \
             web/package.json web/package-lock.json $(shell find web/src -print)
WEBUI_ROOTS := web/console/dist platform/ui
WEBUI_MISSING := $(foreach dir,$(WEBUI_ROOTS),\
                 $(foreach asset,index.html assets/*.js assets/*.css,\
                 $(if $(wildcard $(dir)/$(asset)),,missing)))

# 两个嵌入目录均不受 Git 跟踪，目录被单独清掉时不能沿用旧标记。
ifneq ($(strip $(WEBUI_MISSING)),)
.PHONY: $(WEBUI_STAMP)
endif

.PHONY: test-platform test-web build-platform build-web build-console build-platform-web check-product smoke-platform smoke-console smoke-recovery smoke-restore

test-platform:
	cd platform && $(GO) vet ./...
	cd platform && $(GO) test ./... && $(GO) test -race -count=1 ./...

test-web:
	node --experimental-strip-types --test web/tests/*.test.mjs

build-platform:
	mkdir -p $(DIST_DIR)
	cd platform && CGO_ENABLED=0 GOOS=$(GOOS) GOARCH=$(GOARCH) $(GO) build -trimpath -ldflags="$(LDFLAGS)" -o ../$(DIST_DIR)/xrouter-platform$(BIN_EXT) .

build-web: $(WEBUI_STAMP)

# $(WEBUI_STAMP) 是内部去重锚点：package-current / release-snapshot 一次
# 构建 Web 产物后，多平台循环复用同一份；源码或 package 变化时自动重建。
$(WEBUI_STAMP): $(WEBUI_SRC)
	mkdir -p $(DIST_DIR)
	cd web && npm ci --ignore-scripts && npm run build
	@test -s web/console/dist/index.html && test -s platform/ui/index.html
	@touch "$@"

build-console: $(WEBUI_STAMP)
	mkdir -p $(DIST_DIR)
	CGO_ENABLED=$(CGO_ENABLED) GOOS=$(GOOS) GOARCH=$(GOARCH) $(GO) build -tags webui -trimpath -ldflags="$(LDFLAGS)" -o $(DIST_DIR)/$(BINARY)$(BIN_EXT) .

build-platform-web: $(WEBUI_STAMP)
	mkdir -p $(DIST_DIR)
	cd platform && CGO_ENABLED=0 GOOS=$(GOOS) GOARCH=$(GOARCH) $(GO) build -tags webui -trimpath -ldflags="$(LDFLAGS)" -o ../$(DIST_DIR)/xrouter-platform$(BIN_EXT) .

smoke-platform: build build-platform
	python3 scripts/smoke-platform.py

smoke-console: build-console
	python3 scripts/smoke-console.py

smoke-recovery: build build-platform
	python3 scripts/smoke-recovery.py

smoke-restore: build build-platform
	python3 scripts/smoke-restore.py

check-product: check-docs vet test race test-platform test-web
	$(MAKE) build-console build-platform-web
	python3 scripts/smoke-platform.py --expect-web
	python3 scripts/smoke-console.py
	python3 scripts/smoke-recovery.py
	python3 scripts/smoke-restore.py

GO ?= go
BINARY ?= xrouter
CONFIG ?= config.example.json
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

ci: check-product
	$(MAKE) smoke
	$(MAKE) release-snapshot

docker:
	docker build \
		--build-arg VERSION=$(VERSION) \
		--build-arg COMMIT=$(COMMIT) \
		--build-arg DATE=$(DATE) \
		-t xrouter:$(VERSION) .

docker-platform:
	docker build \
		--build-arg VERSION=$(VERSION) \
		--build-arg COMMIT=$(COMMIT) \
		--build-arg DATE=$(DATE) \
		-t xrouter-platform:$(VERSION) \
		-f platform/Dockerfile .

clean:
	rm -rf $(DIST_DIR)

package: clean test package-current

# 默认交付双制品：带 Console 的 Core 与带 Web 的 Platform（TASK-23/24）。
package-current: build-console build-platform-web
	rm -rf $(PACKAGE_DIR)/$(PACKAGE_NAME)
	mkdir -p $(PACKAGE_DIR)/$(PACKAGE_NAME)
	cp $(DIST_DIR)/$(BINARY)$(BIN_EXT) $(PACKAGE_DIR)/$(PACKAGE_NAME)/
	cp $(DIST_DIR)/xrouter-platform$(BIN_EXT) $(PACKAGE_DIR)/$(PACKAGE_NAME)/
	cp README.md LICENSE config.example.json $(PACKAGE_DIR)/$(PACKAGE_NAME)/
	cp -R docs examples $(PACKAGE_DIR)/$(PACKAGE_NAME)/
	mkdir -p $(PACKAGE_DIR)/$(PACKAGE_NAME)/web
	cp web/USAGE.md $(PACKAGE_DIR)/$(PACKAGE_NAME)/web/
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
