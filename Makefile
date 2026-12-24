.DEFAULT_GOAL := help

GOLANGCI_LINT_VERSION := v2.16.0
# Lowest macOS version that the pinned Go supports; the archive declares it.
MACOS_MINIMUM := 13.0
BAML_VERSION := $(shell sed -n 's/^[[:space:]]*version[[:space:]]*"\([^"]*\)".*/\1/p' baml_src/generators.baml)
BIN_DIR := $(CURDIR)/bin
BAML_CLI := bin/baml-cli-$(BAML_VERSION)
BAML_LIB_VERSION := $(shell sed -n 's/^ARG BAML_LIB_VERSION=//p' Dockerfile)
BAML_HOST_OS := $(shell go env GOHOSTOS)
BAML_HOST_ARCH := $(shell go env GOHOSTARCH)
BAML_LIB_EXT := $(if $(filter darwin,$(BAML_HOST_OS)),dylib,so)
export BAML_LIBRARY_PATH := $(BIN_DIR)/libbaml_cffi.$(BAML_LIB_EXT)
export BAML_LIBRARY_DISABLE_DOWNLOAD := true
export BAML_LOG ?= off
IMAGE ?= axiom-engine:local
DOCKER_BUILD_COMMAND := docker build
BAML_DIAGNOSTIC ?= 0
VULN_FLAGS ?=
FUZZTIME ?= 30s
RELEASE_VERSION ?= dev
RELEASE_DIR ?= $(BIN_DIR)/release
SOURCE_DATE_EPOCH ?= $(shell git log -1 --format=%ct)
export RELEASE_NATIVE_INVENTORY

# CI runs the race tests in parts, side by side: make cover PART=mcp, and so on.
# One pattern splits the server tests, and rest takes every package without a part
# of its own, so a new test or package needs no change here.
SERVER_SPLIT := ^Test(MCP|Rate|Redis)
PART := all
cover_all := ./...
cover_mcp := ./internal/mcpserver
cover_server-a := -run '$(SERVER_SPLIT)' ./internal/server
cover_server-b := -skip '$(SERVER_SPLIT)' ./internal/server
cover_rest := $$(go list ./... | grep -vE '/internal/(mcpserver|server)$$')

ifeq ($(BAML_DIAGNOSTIC),1)
BAML_CHECK_TARGET := build-baml-check
RUNTIME_TARGET := runtime-with-baml-check
else ifeq ($(BAML_DIAGNOSTIC),0)
BAML_CHECK_TARGET :=
RUNTIME_TARGET := runtime
else
$(error BAML_DIAGNOSTIC must be 0 or 1)
endif

.PHONY: diagrams diagrams-check help generate swagger build run test cover test-redis test-e2e fuzz lint vuln fmt tidy-check generate-check toolchain-check docker-build container-smoke container-smoke-test clean tools-baml baml-check native-baml
.PHONY: build-baml-check docker-build-release release-archive release-archive-smoke release-archive-test release-archive-runtime-test

help: ## List available targets
	@awk 'BEGIN {FS = ":.*## "} /^[a-zA-Z0-9_-]+:.*## / {printf "  %-18s %s\n", $$1, $$2}' $(MAKEFILE_LIST)

$(BAML_CLI):
	@test -n "$(BAML_VERSION)"
	@mkdir -p "$(BIN_DIR)"
	GOBIN="$(BIN_DIR)" go install github.com/boundaryml/baml/baml-cli@v$(BAML_VERSION)
	mv "$(BIN_DIR)/baml-cli" "$@"

tools-baml: $(BAML_CLI) ## Install the generator version declared in generators.baml

baml-check: ## Check generator, module and native-library pins agree
	@test "$(BAML_VERSION)" = "$(BAML_LIB_VERSION)"
	@test "$$(go list -m -f '{{.Version}}' github.com/boundaryml/baml)" = "v$(BAML_VERSION)"

native-baml: baml-check ## Download and verify the pinned native library for this host
	@set -eu; \
	case "$(BAML_HOST_OS)/$(BAML_HOST_ARCH)" in \
	  linux/amd64) asset=libbaml_cffi-x86_64-unknown-linux-gnu.so; pin=AMD64 ;; \
	  linux/arm64) asset=libbaml_cffi-aarch64-unknown-linux-gnu.so; pin=ARM64 ;; \
	  darwin/amd64) asset=libbaml_cffi-x86_64-apple-darwin.dylib; pin=DARWIN_AMD64 ;; \
	  darwin/arm64) asset=libbaml_cffi-aarch64-apple-darwin.dylib; pin=DARWIN_ARM64 ;; \
	  *) echo "Unsupported BAML host: $(BAML_HOST_OS)/$(BAML_HOST_ARCH)" >&2; exit 1 ;; \
	esac; \
	checksum="$$(sed -n "s/^ARG BAML_LIB_SHA256_$${pin}=//p" Dockerfile)"; \
	test "$${#checksum}" = 64; \
	mkdir -p "$(BIN_DIR)"; \
	if test ! -f "$(BAML_LIBRARY_PATH)"; then \
	  tmp=$$(mktemp "$(BIN_DIR)/.baml-native.XXXXXX"); \
	  trap 'rm -f "$$tmp"' EXIT HUP INT TERM; \
	  curl --fail --silent --show-error --location --retry 3 --connect-timeout 10 \
	    --speed-limit 1024 --speed-time 30 \
	    "https://github.com/boundaryml/baml/releases/download/$(BAML_LIB_VERSION)/$$asset" \
	    --output "$$tmp"; \
	  printf '%s  %s\n' "$$checksum" "$$tmp" | shasum -a 256 -c -; \
	  mv "$$tmp" "$(BAML_LIBRARY_PATH)"; \
	fi; \
	printf '%s  %s\n' "$$checksum" "$(BAML_LIBRARY_PATH)" | shasum -a 256 -c -

generate: native-baml $(BAML_CLI) ## Regenerate and format the BAML client
	"$(BAML_CLI)" generate --from baml_src
	gofmt -w baml_client
	go tool -modfile=tools/go.mod goimports -w baml_client

diagrams: ## Regenerate the vector documentation diagrams
	cd tools && go run ./diagrams -root ..

diagrams-check: ## Check diagram geometry, sources and generated SVGs
	cd tools && go test -count=1 ./diagrams/...
	cd tools && go run ./diagrams -root .. -check

swagger: ## Regenerate the Swagger specification and embedded docs
	go tool -modfile=tools/go.mod swag init -g cmd/server/main.go -o docs --parseInternal
	gofmt -w docs/docs.go

build: $(BAML_CHECK_TARGET) ## Build the stripped service binary with CGO
	@mkdir -p "$(BIN_DIR)"
	MACOSX_DEPLOYMENT_TARGET=$(MACOS_MINIMUM) CGO_ENABLED=1 go build -trimpath -ldflags='-s -w' -o "$(BIN_DIR)/axiom-server" ./cmd/server

build-baml-check: baml-check ## Build the standalone diagnostic for this release platform
	@mkdir -p "$(BIN_DIR)"
	@set -eu; \
	case "$(BAML_HOST_OS)/$(BAML_HOST_ARCH)" in \
	  linux/amd64) pin=AMD64 ;; \
	  linux/arm64) pin=ARM64 ;; \
	  darwin/arm64) pin=DARWIN_ARM64 ;; \
	  *) echo "Unsupported release platform: $(BAML_HOST_OS)/$(BAML_HOST_ARCH)" >&2; exit 1 ;; \
	esac; \
	checksum="$$(sed -n "s/^ARG BAML_LIB_SHA256_$${pin}=//p" Dockerfile)"; \
	test "$${#checksum}" = 64; \
	CGO_ENABLED=0 GOOS=$(BAML_HOST_OS) GOARCH=$(BAML_HOST_ARCH) go build -trimpath \
	  -ldflags="-s -w -X main.libraryVersion=$(BAML_LIB_VERSION) -X main.librarySHA256=$$checksum" \
	  -o "$(BIN_DIR)/axiom-baml-check" ./cmd/axiom-baml-check

release-archive: native-baml build ## Package the service and verified native library for this host
	SOURCE_DATE_EPOCH="$(SOURCE_DATE_EPOCH)" ./scripts/release-archive.sh "$(RELEASE_VERSION)" "$(RELEASE_DIR)" "$(BAML_DIAGNOSTIC)"

release-archive-smoke: ## Check an extracted archive's liveness and clean shutdown
	./scripts/release-archive-smoke.sh "$(RELEASE_DIR)/axiom-engine_$(RELEASE_VERSION)_$(BAML_HOST_OS)_$(BAML_HOST_ARCH).tar.gz"

release-archive-test: native-baml build build-baml-check ## Check archive contents, repeatability and runtime behavior
	go -C tools test -count=1 ./native-inventory ./third-party-licenses
	./scripts/test-release-archive.sh

release-archive-runtime-test: native-baml build build-baml-check ## Check the standard archive without inventory dependencies
	./scripts/test-release-archive.sh --runtime-only

run: native-baml ## Run the service using the current environment
	CGO_ENABLED=1 go run ./cmd/server

test: native-baml ## Run unit tests with race detection
	CGO_ENABLED=1 go test -race -count=1 ./...

cover: native-baml ## Run race tests and print total statement coverage
	CGO_ENABLED=1 go test -race -count=1 -coverprofile=coverage.out -covermode=atomic $(or $(cover_$(PART)),$(error PART=$(PART) is not a part of the race tests))
	go tool cover -func=coverage.out

test-redis: native-baml ## Run the contract and tenant quota tests against a real Redis
	@test -n "$${AXIOM_TEST_REDIS_URL:-}" || { echo "set AXIOM_TEST_REDIS_URL to a disposable Redis server" >&2; exit 1; }
	CGO_ENABLED=1 go test -tags=integration -race -count=1 ./test/contract

test-e2e: native-baml ## Test the API documentation in Chrome or Chromium
	CGO_ENABLED=1 go test -tags e2e -count=1 ./test/e2e/...

fuzz: ## Fuzz parsers and output policy without the native library
	go test ./internal/graph -run='^$$' -fuzz='^FuzzDecode$$' -fuzztime=$(FUZZTIME)
	go test ./internal/graph -run='^$$' -fuzz='^FuzzCanonical$$' -fuzztime=$(FUZZTIME)
	go test ./internal/config -run='^$$' -fuzz='^FuzzLoad$$' -fuzztime=$(FUZZTIME)
	go test ./internal/api -run='^$$' -fuzz='^FuzzStrictJSON$$' -fuzztime=$(FUZZTIME)
	go test ./internal/service -run='^$$' -fuzz='^FuzzOutputPolicy$$' -fuzztime=$(FUZZTIME)
	go test ./internal/mcpserver -run='^$$' -fuzz='^FuzzEarlierRequest$$' -fuzztime=$(FUZZTIME)

lint: ## Vet build variants and check Go code and workflow files
	@command -v shellcheck >/dev/null || { echo "shellcheck is required for workflow linting; install it and add it to PATH" >&2; exit 1; }
	shellcheck scripts/axiom-server-launch scripts/release-archive.sh scripts/release-archive-smoke.sh scripts/test-release-archive.sh
	shellcheck scripts/release-provenance.sh scripts/test-release-provenance.sh
	shellcheck scripts/release-notes.sh scripts/release-state.sh
	shellcheck scripts/release-tags.sh scripts/verify-image-version.sh
	shellcheck scripts/ci-go-cache.sh
	shellcheck scripts/native-inventory-schema.sh scripts/verify-release-image-inventory.sh
	shellcheck scripts/test-release-inventory-workflow.sh
	shellcheck scripts/container-smoke.sh scripts/test-container-smoke.sh
	shellcheck scripts/toolchain-check.sh scripts/check-display-text-bench.sh scripts/test-release-changelog.sh
	./scripts/test-release-inventory-workflow.sh
	./scripts/test-release-provenance.sh
	go vet ./...
	go vet -tags e2e ./...
	go -C tools vet ./...
	go run github.com/golangci/golangci-lint/v2/cmd/golangci-lint@$(GOLANGCI_LINT_VERSION) run ./...
	go -C tools run github.com/golangci/golangci-lint/v2/cmd/golangci-lint@$(GOLANGCI_LINT_VERSION) run --config ../.golangci.yml ./...
	go tool -modfile=tools/go.mod actionlint

vuln: ## Check reachable Go vulnerabilities
	go tool -modfile=tools/go.mod govulncheck $(VULN_FLAGS) ./...

fmt: ## Format maintained Go source files
	go run github.com/golangci/golangci-lint/v2/cmd/golangci-lint@$(GOLANGCI_LINT_VERSION) fmt

tidy-check: ## Fail if module metadata is not tidy
	go mod tidy
	go -C tools mod tidy
	git diff --exit-code -- go.mod go.sum tools/go.mod tools/go.sum

toolchain-check: ## Check Go versions in modules, the image and documentation
	./scripts/toolchain-check.sh

generate-check: generate swagger ## Fail if committed generated code is stale
	git diff --exit-code
	@test -z "$$(git ls-files --others --exclude-standard -- baml_client docs)"

docker-build-release: DOCKER_BUILD_COMMAND := docker buildx build --platform linux/amd64 --load \
	--output "type=oci,dest=$$RUNNER_TEMP/runtime-amd64.tar" \
	--build-arg "VERSION=$$VERSION" --build-arg "VCS_REF=$$VCS_REF" --build-arg "BUILD_DATE=$$BUILD_DATE" \
	--provenance=mode=max --sbom=true
docker-build-release: docker-build

docker-build: ## Build the non-root runtime image
	$(DOCKER_BUILD_COMMAND) --target $(RUNTIME_TARGET) --build-arg BAML_VERSION=$(BAML_VERSION) -t $(IMAGE) .

container-smoke: ## Check runtime responses, log privacy and shutdown
	./scripts/container-smoke.sh "$(IMAGE)" "$(BAML_DIAGNOSTIC)"

container-smoke-test: ## Verify rejection of unsafe runtime images
	./scripts/test-container-smoke.sh "$(IMAGE)" "$(BAML_DIAGNOSTIC)"

clean: ## Remove local binaries and coverage artifacts
	rm -rf "$(BIN_DIR)" coverage.out coverage.html
