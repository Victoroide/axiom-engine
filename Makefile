.DEFAULT_GOAL := help

GOLANGCI_LINT_VERSION := v2.16.0
BIN_DIR := $(CURDIR)/bin
HOST_OS := $(shell go env GOHOSTOS)
HOST_ARCH := $(shell go env GOHOSTARCH)
IMAGE ?= axiom-engine:local
DOCKER_BUILD_COMMAND := docker build
VULN_FLAGS ?=
FUZZTIME ?= 30s
RELEASE_VERSION ?= dev
RELEASE_DIR ?= $(BIN_DIR)/release
SOURCE_DATE_EPOCH ?= $(shell git log -1 --format=%ct)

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

.PHONY: diagrams diagrams-check help swagger build run test cover test-redis test-e2e fuzz lint vuln fmt tidy-check generate-check toolchain-check docker-build container-smoke container-smoke-test clean
.PHONY: docker-build-release release-archive release-archive-smoke release-archive-test

help: ## List available targets
	@awk 'BEGIN {FS = ":.*## "} /^[a-zA-Z0-9_-]+:.*## / {printf "  %-18s %s\n", $$1, $$2}' $(MAKEFILE_LIST)

diagrams: ## Regenerate the vector documentation diagrams
	cd tools && go run ./diagrams -root ..

diagrams-check: ## Check diagram geometry, sources and generated SVGs
	cd tools && go test -count=1 ./diagrams/...
	cd tools && go run ./diagrams -root .. -check

swagger: ## Regenerate the Swagger specification and embedded docs
	go tool -modfile=tools/go.mod swag init -g cmd/server/main.go -o docs --parseInternal
	gofmt -w docs/docs.go

build: ## Build the stripped, static service binary
	@mkdir -p "$(BIN_DIR)"
	CGO_ENABLED=0 go build -trimpath -ldflags='-s -w' -o "$(BIN_DIR)/axiom-server" ./cmd/server

release-archive: build ## Package the service for this host
	SOURCE_DATE_EPOCH="$(SOURCE_DATE_EPOCH)" ./scripts/release-archive.sh "$(RELEASE_VERSION)" "$(RELEASE_DIR)"

release-archive-smoke: ## Check an extracted archive's liveness and clean shutdown
	./scripts/release-archive-smoke.sh "$(RELEASE_DIR)/axiom-engine_$(RELEASE_VERSION)_$(HOST_OS)_$(HOST_ARCH).tar.gz"

release-archive-test: build ## Check archive contents, repeatability and runtime behavior
	go -C tools test -count=1 ./third-party-licenses
	./scripts/test-release-archive.sh

run: ## Run the service using the current environment
	CGO_ENABLED=0 go run ./cmd/server

# On Linux the race detector needs cgo, and cgo needs a C compiler.
test: ## Run unit tests with race detection
	CGO_ENABLED=1 go test -race -count=1 ./...

cover: ## Run race tests and print total statement coverage
	CGO_ENABLED=1 go test -race -count=1 -coverprofile=coverage.out -covermode=atomic $(or $(cover_$(PART)),$(error PART=$(PART) is not a part of the race tests))
	go tool cover -func=coverage.out

test-redis: ## Run the contract, tenant quota and stored plan tests against a real Redis
	@test -n "$${AXIOM_TEST_REDIS_URL:-}" || { echo "set AXIOM_TEST_REDIS_URL to a disposable Redis server" >&2; exit 1; }
	CGO_ENABLED=1 go test -tags=integration -race -count=1 -p 1 ./test/contract ./internal/idempotency

test-e2e: ## Test the API documentation in Chrome or Chromium
	CGO_ENABLED=0 go test -tags e2e -count=1 ./test/e2e/...

fuzz: ## Fuzz parsers and output policy
	go test ./internal/graph -run='^$$' -fuzz='^FuzzDecode$$' -fuzztime=$(FUZZTIME)
	go test ./internal/graph -run='^$$' -fuzz='^FuzzCanonical$$' -fuzztime=$(FUZZTIME)
	go test ./internal/config -run='^$$' -fuzz='^FuzzLoad$$' -fuzztime=$(FUZZTIME)
	go test ./internal/api -run='^$$' -fuzz='^FuzzStrictJSON$$' -fuzztime=$(FUZZTIME)
	go test ./internal/service -run='^$$' -fuzz='^FuzzOutputPolicy$$' -fuzztime=$(FUZZTIME)
	go test ./internal/mcpserver -run='^$$' -fuzz='^FuzzEarlierRequest$$' -fuzztime=$(FUZZTIME)
	go test ./internal/llm -run='^$$' -fuzz='^FuzzReadPlan$$' -fuzztime=$(FUZZTIME)
	go test ./internal/server -run='^$$' -fuzz='^FuzzClientAddress$$' -fuzztime=$(FUZZTIME)

lint: ## Vet build variants and check Go code and workflow files
	@command -v shellcheck >/dev/null || { echo "shellcheck is required for workflow linting; install it and add it to PATH" >&2; exit 1; }
	shellcheck scripts/axiom-server-launch scripts/release-archive.sh scripts/release-archive-smoke.sh scripts/test-release-archive.sh
	shellcheck scripts/release-provenance.sh scripts/test-release-provenance.sh
	shellcheck scripts/release-notes.sh scripts/release-state.sh
	shellcheck scripts/release-tags.sh scripts/verify-image-version.sh
	shellcheck scripts/ci-go-cache.sh
	shellcheck scripts/test-release-workflow.sh
	shellcheck scripts/container-smoke.sh scripts/test-container-smoke.sh
	shellcheck scripts/toolchain-check.sh scripts/check-display-text-bench.sh scripts/test-release-changelog.sh
	./scripts/test-release-workflow.sh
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

generate-check: swagger ## Fail if committed generated code is stale
	git diff --exit-code
	@test -z "$$(git ls-files --others --exclude-standard -- docs)"

docker-build-release: DOCKER_BUILD_COMMAND := docker buildx build --platform linux/amd64 --load \
	--output "type=oci,dest=$$RUNNER_TEMP/runtime-amd64.tar" \
	--build-arg "VERSION=$$VERSION" --build-arg "VCS_REF=$$VCS_REF" --build-arg "BUILD_DATE=$$BUILD_DATE" \
	--provenance=mode=max --sbom=$(if $(SBOM_GENERATOR),generator=$(SBOM_GENERATOR),true)
docker-build-release: docker-build

docker-build: ## Build the non-root runtime image
	$(DOCKER_BUILD_COMMAND) --target runtime -t $(IMAGE) .

container-smoke: ## Check runtime responses, log privacy and shutdown
	./scripts/container-smoke.sh "$(IMAGE)"

container-smoke-test: ## Verify rejection of unsafe runtime images
	./scripts/test-container-smoke.sh "$(IMAGE)"

clean: ## Remove local binaries and coverage artifacts
	rm -rf "$(BIN_DIR)" coverage.out coverage.html
