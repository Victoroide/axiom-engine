# Development

For contribution workflow, commit conventions, writing rules, and review procedures, see [CONTRIBUTING.md](../CONTRIBUTING.md). For security reporting, see [SECURITY.md](../SECURITY.md).

## Prerequisites

- **Go**: 1.27.5, matching `go.mod`.
- **C compiler**: a standard C compiler toolchain (such as `gcc` or `clang`) with CGO enabled, required for BAML native CFFI bindings.
- **Docker**: Docker with BuildKit for runtime image builds and container health checks, and Docker Compose 2.24.4 or later for the long `env_file` form and `!override`.
- **Chrome or Chromium**: required for browser end-to-end tests; the test runner detects system installations or uses `ROD_BROWSER_BIN`.
- **ShellCheck**: required by `make lint`; `actionlint` uses it to check workflow `run:` steps, matching CI runners.
- **GNU tar**: required by `make release-archive` for deterministic archive packaging (`brew install gnu-tar` on macOS).
- **`jq`**: required by `make lint` and by the tests under `test/ci`.
- **`python3`**: required by `make container-smoke` and `make container-smoke-test`.

<a id="pinned-tool-versions"></a>
## Tooling

Developer and CI tools are declared with Go `tool` directives in `tools/go.mod`, with checksums pinned in `tools/go.sum`. That module is the single source of truth for pinned tool versions.

| Tool | Directive | Description |
| --- | --- | --- |
| `actionlint` | `github.com/rhysd/actionlint/cmd/actionlint` | GitHub Actions workflow linter |
| `goimports` | `golang.org/x/tools/cmd/goimports` | Import organizer and formatter |
| `govulncheck` | `golang.org/x/vuln/cmd/govulncheck` | Go vulnerability scanner |
| `swag` | `github.com/swaggo/swag/cmd/swag` | Swagger 2.0 generator |

Dependabot checks `/tools` weekly with a three-day cooldown. Its allowlist in `.github/dependabot.yml` selects the four tool-provider modules below, `golang.org/x/image` and the three direct dependencies of the native inventory tool (`go-containerregistry`, `klauspost/compress` and `jsonschema`), including the indirect Go requirements of the providers. Transitive libraries update with their parent tools instead of getting separate PRs. Keep the allowlist synchronized with the `tool` directives when adding or removing a tool.

| Tool package | Dependabot module name |
| --- | --- |
| `github.com/rhysd/actionlint/cmd/actionlint` | `github.com/rhysd/actionlint` |
| `github.com/swaggo/swag/cmd/swag` | `github.com/swaggo/swag` |
| `golang.org/x/tools/cmd/goimports` | `golang.org/x/tools` |
| `golang.org/x/vuln/cmd/govulncheck` | `golang.org/x/vuln` |

Run a pinned tool from the repository root with `go tool` (replace `<tool>` with a tool name and `[args...]` with its arguments):

```sh
go tool -modfile=tools/go.mod <tool> [args...]
```

Update a pinned tool version (replace `<package>` with its directive path and `<version>` with the target tag):

```sh
go -C tools get -tool <package>@<version>
go -C tools mod tidy
```

Go marks the four provider requirements as indirect, so each allow rule keeps `dependency-type: all`. After an update, inspect the resolved dependency graph and run `go -C tools tool govulncheck -scan package -show verbose tool ./...`, `make tidy-check`, `make generate-check`, and `make lint`. Commit justified generated output with the tool upgrade. If a parent-tool release cannot fix an affected transitive dependency, document an explicit override and inspect it before committing; do not suppress alerts with permanent ignore comments.

`tools/go.mod` pins an explicit `golang.org/x/net` override to fix GO-2026-7051 and GO-2026-7052, which `swag` reaches through `go-openapi/spec`, `go-openapi/jsonreference`, and `purell`. Because `.github/dependabot.yml` allows only the modules named above, this transitive security fix requires an explicit requirement. After updating parent tools, check the selected version with `go -C tools list -m golang.org/x/net` and repeat the tools vulnerability scan before changing the override.

`golangci-lint` runs via `go run github.com/golangci/golangci-lint/v2/cmd/golangci-lint@$(GOLANGCI_LINT_VERSION)` at the version pinned in `Makefile`, following upstream guidance. `make tools-baml` installs `baml-cli` into `bin/` at the version declared in `baml_src/generators.baml`. CI restores Go caches keyed by both manifests; see [Go caches](#go-caches).

### Pins without Dependabot

Update these by hand, and run the check beside each one:

- `golangci-lint`: `GOLANGCI_LINT_VERSION` in `Makefile`. Check: `make lint`.
- Docker in the release workflow: `version` of `docker/setup-docker-action`, twice in `.github/workflows/release.yml`. Check: run the Release workflow with `dry_run`.
- Redis image of the tests: `redis@sha256:` under `services` in `.github/workflows/ci.yml` and `release.yml`. Check: `make test-redis` against a container of the new image.
- CycloneDX schemas: the tag and four digests in `scripts/native-inventory-schema.sh`, and the directory name in `scripts/test-release-archive.sh`. Check: `make release-archive-test`.
- Minimum macOS version of the archive: `MACOS_MINIMUM` in `Makefile`. Check: after `make build`, `vtool -show-build bin/axiom-server` reports it as `minos`. At each Go update, compare it with the lowest macOS version in the Go release notes.

## Make targets

Run `make help` to list available Makefile targets:

| Target | Description |
| --- | --- |
| `baml-check` | Check generator, module, and native-library pins agree. |
| `build` | Build the stripped service binary with CGO. |
| `build-baml-check` | Build the standalone diagnostic for this release platform. |
| `clean` | Remove local binaries and coverage artifacts. |
| `container-smoke` | Check runtime responses, log privacy, and shutdown. |
| `container-smoke-test` | Verify rejection of unsafe runtime images. |
| `cover` | Run race tests and print total statement coverage. `PART=mcp`, `server-a`, `server-b` or `rest` runs one part, as CI does. |
| `diagrams` | Regenerate the vector documentation diagrams. |
| `diagrams-check` | Check diagram geometry, sources, and generated SVGs. |
| `docker-build` | Build the non-root runtime image. |
| `fmt` | Format maintained Go source files. |
| `fuzz` | Fuzz parsers and output policy across five sequential targets without the native library (`FUZZTIME` defaults to `30s`). |
| `generate` | Regenerate and format the BAML client. |
| `generate-check` | Fail if committed generated code is stale. |
| `help` | List available targets. |
| `lint` | Vet build variants and check Go code and workflow files. |
| `native-baml` | Download and verify the pinned native library for this host. |
| `release-archive` | Package the service and verified native library for this host. |
| `release-archive-runtime-test` | Check standard archive packaging and runtime behavior without downloading CycloneDX schemas. |
| `release-archive-smoke` | Check an extracted archive's liveness and clean shutdown. |
| `release-archive-test` | Check archive contents, repeatability, and runtime behavior. |
| `run` | Run the service using the current environment. |
| `swagger` | Regenerate the Swagger specification and embedded docs. |
| `test` | Run unit tests with race detection. |
| `test-e2e` | Test the API documentation in Chrome or Chromium. |
| `test-redis` | Run the contract and tenant quota tests against a real Redis. |
| `tidy-check` | Fail if module metadata is not tidy. |
| `toolchain-check` | Check Go versions in modules, the image, and documentation. |
| `tools-baml` | Install the generator version declared in `generators.baml`. |
| `vuln` | Check reachable Go vulnerabilities. |

## Regenerating code

### BAML client

The BAML client in `baml_client/` is generated from `baml_src/`. Regenerate it with:

```sh
make generate
```

`make generate` runs these steps in order (where `<version>` is the version in `baml_src/generators.baml`):

1. Runs `make baml-check` to verify `baml_src/generators.baml`, `ARG BAML_LIB_VERSION` in [Dockerfile](../Dockerfile), and `github.com/boundaryml/baml` in [go.mod](../go.mod) all specify `<version>`.
2. Runs `make native-baml` to download and verify the host native library against checksums pinned in [Dockerfile](../Dockerfile).
3. Compiles `baml-cli` into `bin/baml-cli-<version>` via `make tools-baml`.
4. Runs `bin/baml-cli-<version> generate --from baml_src`.
5. Formats generated files with `gofmt -w baml_client`.
6. Cleans and sorts imports with `goimports -w baml_client`.

### BAML upgrade

Dependabot surfaces `github.com/boundaryml/baml` updates in a first-match `baml` group evaluated before general version grouping rules, with a three-day default cooldown (`cooldown.default-days: 3`) across all ecosystems. Because Dependabot updates only `go.mod` and `go.sum`, its PR fails `make baml-check` in `Test with race detection`, `Check generated code`, and `Test API docs in browser`, and fails the Dockerfile version check in `Build service and runtime image`.

Do not push to the Dependabot branch. Open a separate PR with the coordinated update below and include `Supersedes #<number>` in its description. Leave the Dependabot PR open until the replacement merges so Dependabot closes it on its next run. Close it manually with a link to the merged PR only if it remains open after the next weekly run.

Upgrade BAML dependencies and native CFFI binaries in this order (replace `<version>` with the BAML release version without a `v` prefix, and `<asset-name>` with each of the four native library filenames listed in the `native-baml` target of `Makefile`):

1. Update `baml_src/generators.baml`, `ARG BAML_LIB_VERSION`, and all four native checksums (`ARG BAML_LIB_SHA256_AMD64`, `ARG BAML_LIB_SHA256_ARM64`, `ARG BAML_LIB_SHA256_DARWIN_AMD64`, `ARG BAML_LIB_SHA256_DARWIN_ARM64`) in [Dockerfile](../Dockerfile). Download all four assets, hash each with `shasum -a 256`, strip the `sha256:` prefix from GitHub's digest, and compare (GitHub digests check upload/transport integrity, not publisher integrity; native CFFI assets have no checksum sidecars or signatures):
   ```sh
   gh api repos/BoundaryML/baml/releases/tags/<version> --jq '.assets[] | select(.name == "<asset-name>") | .digest'
   ```
2. Update the Go module and run `go mod tidy` immediately after `go get` so stale `go.sum` entries do not fail `make tidy-check`:
   ```sh
   go get github.com/boundaryml/baml@v<version>
   go mod tidy
   ```
3. Clear cached native binaries, verify parity, and regenerate client code (`rm -f bin/libbaml_cffi.*` must run before `make native-baml`, because a cached library from the old version fails checksum validation rather than being replaced):
   ```sh
   rm -f bin/libbaml_cffi.*
   make native-baml
   make baml-check
   make generate
   ```
4. Run the test suite and verify the container image:
   ```sh
   make test
   make docker-build container-smoke
   ```
5. Run classifier message-table, fake Bedrock adapter contract, and retry attempt tests with the verified native library (use `bin/libbaml_cffi.so` on Linux):
   ```sh
   BAML_LIBRARY_PATH="$PWD/bin/libbaml_cffi.dylib" \
   BAML_LIBRARY_DISABLE_DOWNLOAD=true BAML_LOG=off \
   go test -race -count=1 -run 'Classif|Adapter|Attempts' ./internal/llm
   ```
   BAML Go wraps runtime errors as strings in `BamlError`. `internal/llm/classify_test.go`, `internal/llm/adapter_contract_test.go`, and `internal/llm/retry_contract_test.go` pin expected error formats, status extraction, context cancellation normalization, and SDK attempt counts so upstream behavior changes are caught before merging.

### Swagger documentation

The OpenAPI/Swagger specification in `docs/` is generated from annotations in `cmd/server/main.go` and `internal/`. Regenerate it with:

```sh
make swagger
```

`make swagger` runs these steps in order, producing committed `docs/docs.go`, `docs/swagger.json`, and `docs/swagger.yaml`:

1. `swag init -g cmd/server/main.go -o docs --parseInternal`
2. `gofmt -w docs/docs.go`

### Updating Go

When upgrading the Go toolchain version, update all seven declaration sites in one pull request:

1. Root module `go` directive in [go.mod](../go.mod).
2. Tooling module `go` directive in [tools/go.mod](../tools/go.mod).
3. Builder image `golang` tag in [Dockerfile](../Dockerfile).
4. Go version badge in [README.md](../README.md).
5. Prerequisites line in [README.md](../README.md).
6. Prerequisites line in [CONTRIBUTING.md](../CONTRIBUTING.md).
7. Prerequisites line in [docs/development.md](development.md).

Verify all seven sites match `go.mod`:

```sh
make toolchain-check
```

Dependabot Dockerfile PRs that bump the `golang` tag fail this check until the other six sites are updated in the same change. Digest-only base image updates leave the Go version tag unchanged and pass without editing other files.

### Documentation diagrams

`tools/diagrams` generates the animated SVGs in [README.md](../README.md), [architecture.md](architecture.md), and [knowledge-graph.md](knowledge-graph.md). `scenes.go` declares titles, descriptions, cards, circles, groups, relations, and motion sequences; `tokens.go` holds palettes, sizes, and timing. Placement-only JSON files in [docs/assets/diagrams/src](assets/diagrams/src) store canvas size, node and group boxes, and edge waypoints; decoding rejects unknown fields, trailing data, missing placements, and obsolete placements.

Regenerate the six light and dark SVGs:

```sh
make diagrams
```

Verify geometry, code consistency, and freshness against disk:

```sh
make diagrams-check
```

`make diagrams-check` runs `go test -count=1 ./diagrams/...` and `go run ./diagrams -root .. -check` to compare freshly rendered SVGs with files on disk. It does not inspect Git, so commit regenerated SVGs with the scene or placement change. CI runs `make diagrams-check` and also vets and lints the `tools` module.

#### Placing cards and circles

- **Canvas**: at most 840 px wide and 800 px tall (920 px for `seed-graph`). Each SVG must stay under 250 KB, and all six combined under 600 KB.
- **Cards**: 184 px wide and at least 56 px tall, growing by 20 px per extra detail line, with at least 24 px between cards. In `system-components`, cards sit on four columns (x = 16, 224, 432, 640) and 96 px layers starting at y = 88; the last layer holds the edge-less shared band.
- **Circles**: every seed circle has the same radius, the smallest fitting the longest wrapped label with 4 px padding (46 px). Centers sit at x = 78 + 136 × n with at least 40 px between circles in a column; each group keeps 16 px between its dashed border and its circles on the left, right, and bottom below a 28 px title band.
- **Connector geometry**: orthogonal segments with corners rounded up to 6 px and 8 px arrowheads stopping 5 px before the target. The visible line before the arrowhead is at least 24 px for dashed edges and circle-to-circle edges, and at least 10 px otherwise.
- **Connector clearance**: 16 px canvas margins, node clearance, 12 px between parallel or collinear segments, a 600 px edge length limit, no crossings, overlaps, or shared ports, and no edge passing through a group it does not belong to.

#### Checks against the code

- **Routes**: every GET and POST registration in `internal/server` and `internal/api` must appear on its `request-path` card with complete method and path, and every displayed route must be registered.
- **Imports**: `system-components` draws the transitive reduction of imports between displayed packages (an arrow is drawn only when no longer chain implies it, and reachability matches real imports). Every non-test package needs a card or an explicit exclusion (`docs`, `test/...`, and generated `baml_client` subpackages); `internal/config`, `internal/telemetry`, and `internal/domain` are imported throughout and form the edge-less band.
- **Seed curriculum**: topics, `depends_on` and `is_a` relations, and subtitle counts come from `internal/graph/seed.json`, and each group must be one connected component.

#### Text, theme and motion

- **Text**: bundled Inter Regular and SemiBold fonts in `tools/diagrams/fonts/` are outlined once into `<defs>` and reused via `<use>`, so no font loads at view time.
- **Theme**: opaque rounded backgrounds (`#ffffff` light, `#0d1117` dark). Text keeps at least 4.5:1 contrast at every fade level, connectors and legend samples at least 3:1 against the page, and highlight fills differ from card surfaces by at least 1.15:1. Pages embed both themes with `<picture>` at natural width, and each `alt` must equal the SVG `<desc>`.
- **Pulse timing**: one 12 px pulse travels at a time, at 280 px/s (at least 0.8 s per edge). Targets light 0.1 s after arrival, fade in over 0.4 s, hold 0.8 s, and fade out over 0.4 s; the next pulse leaves 0.5 s after arrival, separate flows pause 1 s, and each loop rests at least 2.5 s before repeating.
- **Loops and reduced motion**: `request-path` runs 26 s (HTTP, then MCP), `system-components` 9 s (`cmd/server` to `internal/graph`), and `seed-graph` 17 s (two study chains). With `prefers-reduced-motion: reduce`, images are static.

### MCP tool list record

`internal/mcpserver/testdata/tools_list.json` records every field of each tool in `tools/list`, with each schema stored as a SHA-256 digest. `TestToolsListRecord` compares it with the output over stdio and over the remote handler. After you add or change a tool, or a struct that a tool uses for input or output, review the change and rewrite the record:

```sh
go test ./internal/mcpserver -run TestToolsListRecord -update
```

A schema mismatch in the stdio run logs the current schema as canonical JSON, because the record stores only its digest. To see the schema before your change, run the command with `-v` added at the base commit, in a separate checkout, and compare the logged schemas. Commit the rewritten record with the change.

Give a new output field `omitempty`. Otherwise its schema requires it, and a client with the new tool list refuses answers of a replica that still runs the old version.

## Access token verifier

`internal/auth` verifies signed bearer access tokens. Verified HTTP mode builds one `auth.Verifier` at configuration load and reuses it across requests with the operator's exact issuer, resource audience, HTTPS JWKS URL, and signing algorithm allowlist. Stdio MCP uses its launching process as the trust boundary. See [Verified HTTP authentication](configuration.md#verified-http-authentication).

- **Claim mapping**: configure tenant and scope claims in `auth.ClaimMapping` (scope defaults to `scope`). Subject mode uses `sub` as caller; client mode requires a mapped client claim, an explicit registry of up to 256 client IDs, and requires `sub` to equal the client ID if present. Configure the issuer for stable, issuer-controlled identifiers.
- **Token checks**: `Verify` takes the compact token and required scopes and checks the [access token requirements](configuration.md#access-token-requirements). The required type distinguishes bearer tokens from other JWT types using the same keys ([RFC 9068, JWT Access Token Profile](https://www.rfc-editor.org/rfc/rfc9068.html#section-4)). Clock skew defaults to zero and can be set to at most one minute.
- **Key fetch**: fetches use the configured URL directly and discard redirects. Key sets are limited to 64 KiB and 64 entries. A set that was read but has no key for the configured algorithms ends the cached keys and is reported as a failed refresh. After any other failed refresh the cached keys stay in use until they expire.
- **Key cache**: concurrent misses share one refresh. A lookup that finds its key also starts that refresh, without waiting for it, once the cached set has reached half its maximum age. The refresh runs until it finishes or reaches its deadline, even if every waiting caller leaves, and its keys serve later callers. Callers stop waiting when their request ends or at the refresh deadline. The cache keeps that fetch registered while its transport cleans up, and discards late results. At most one refresh runs at a time.
- **Key cache limits**: a refresh has 2 seconds to complete by default (configurable from 1 ms to 10 s). Attempts start at least 30 seconds apart by default; this spacing must be at least 1 second and at least the timeout. A cached key set expires after 10 minutes by default; this age must be at least the spacing and at most 24 hours.
- **Key rotation and outages**: publish a new key ID during rotation. During an outage, only matching keys from an unexpired cache can verify signatures. Without an unexpired key set that has a usable key, `Verify` returns `KeysUnavailableError` with the time until the next refresh may start. A key that is missing from an unexpired set gives `ErrInvalidToken`.
- **Principal redaction**: `Verify` returns issuer, tenant, and caller via `Principal` accessors. The verifier emits no logs or telemetry, and errors omit token and claim values. `ObserveRefreshFailures` reports the class of each failed refresh to the server, which logs it. Formatting `Principal` with `%v`, `%+v`, or `%#v` redacts its fields, and JSON marshaling omits them; keep enclosing authorization state out of logs ([Go formatting rules](https://pkg.go.dev/fmt#hdr-Printing)).

### Verifier and quota tests

Run offline signed-token and key-refresh tests (uses local TLS fixtures):

```sh
go test -race ./internal/auth/...
```

The replay tests of the server run with memory and Miniredis, and the concurrent MCP quota tests with Miniredis. Both have a part for a real Redis: set `AXIOM_TEST_REDIS_URL` when running `make test`. Without it that part is skipped, and in CI it fails.

`make test-redis` runs the contract tests together with the tenant quota tests, which only exist for a real Redis. They use its server time, count its script calls and pause it briefly to test an outage, so give them a disposable server that nothing else uses:

```sh
export AXIOM_TEST_REDIS_URL=redis://127.0.0.1:6379
make test-redis
```

Run the latency benchmark when the host can sustain 100 requests/s. It sends 10 warm-up requests per mode, then runs three repetitions of 100 requests per mode against the same Redis instance. Each mode runs separately at 100 requests/s and finishes before the next mode begins, alternating the starting mode by repetition. The benchmark checks that each mode's achieved request rate stays within 5% of target, and fails when the quota adds 5 ms or more to p95:

```sh
export AXIOM_TEST_REDIS_URL=redis://127.0.0.1:6379
go test -tags=integration -race ./test/contract -run '^$' \
  -bench '^BenchmarkTenantQuotaLatency$' -benchtime=1x -v
```

## Test layers

### Unit tests

Run the full unit and contract suite with race detection:

```sh
make test
```

`make test` verifies the native BAML library and exports `BAML_LIBRARY_PATH` and `BAML_LIBRARY_DISABLE_DOWNLOAD=true`. `internal/llm` tests stop with an error when either is missing: without them the runtime may download the library and leave an idle connection that triggers goroutine leak detection. When running `go test` directly, run `make native-baml` first and set both variables as in [BAML upgrade](#baml-upgrade).

Run unit tests with statement coverage:

```sh
make cover
```

Each package suite runs under `make test` (or `go test -race <path>`):

- `evaluation/outcomes`: verifies sample size, effects, intervals, and missing-score handling with synthetic rows; see [unaided learning outcome evaluation](../evaluation/outcomes/README.md) for the partner-run protocol and worked example.
- `test/docs` (`test/docs/links_test.go` and `test/docs/install_version_test.go`, run directly with `go test ./test/docs`): checks relative file and anchor links across all tracked Markdown files (skipping fenced code blocks, inline code, and external URLs while accepting headings, repeated-heading suffixes, and `<a id>` targets; skipped without Git metadata) and checks that `CITATION.cff` and the install examples in `README.md` and `docs/deployment.md` name the newest released section in `CHANGELOG.md`.
  - Alert rules: compares the labels and label values in `examples/prometheus/axiom-engine.rules.yml` with the output of `/metrics`, and checks brackets, ranges and durations. A rule on HTTP requests must leave out every route that answers probes (`test/docs/alert_labels_test.go`). It does not evaluate a rule, so check a new limit yourself.
  - Settings: each name in `.env.example` must occur in the code, and each setting in the code must be in the example or in a short list in `test/docs/env_example_test.go`.
- `internal/config`: validates environment variables, timeouts, ports, log levels, CIDR proxy allowlists, origin URLs, learner history limits (`MAX_MASTERED_TOPICS`), and resource link settings (`RESOURCE_LINK_CHECK`, `RESOURCE_LINK_TIMEOUT`).
- `internal/graph`: tests graph construction, cycle-safe BFS, topological sort, prerequisites, JSON parsing, cognitive shadow states with and without learner history, and that a topic without evidence is never `mastered`.
- `internal/llm`: tests BAML adapter translation, context cancellation propagation, error wrapping, and prompt exclusion of mastered prerequisites.
- `internal/service`: tests pipeline orchestration, deduplication, unknown topic rejection, VARK and learner history validation, mastered prerequisite exclusion while keeping full prerequisite chains, removal of generated mastered items (`_meta.items_skipped_mastered`), the count of missing prerequisites (`_meta.prerequisites_missing`), progress callbacks, breaker transitions, and outbound resource link checks (HEAD with GET fallback on 405/501, redirect limits, shared deadlines, bounded concurrency, proxy/cookie exclusion, non-public dial refusals, `_meta.resources_unreachable`).
- `internal/idempotency`: tests the bounded in-memory store, reservation lifecycle, TTL expiration, evicting expired before oldest entries, keeping running reservations, and concurrent access.
- `internal/server` and `internal/api`: tests Fiber v3 routing, constant-time token checks, local and Redis IP rate limits, request IDs, access logging, panic recovery, error envelopes, learner history validation (contradictions, mastery limits, repeated/comma-separated/empty query params, `unassessed` state), link-check wiring, idempotency replay/mismatch/conflict, SSE contracts (sequence, JSON errors before streaming, upstream errors, deadlines), and real TCP disconnect cancellation with permit release after planner return.
- `internal/mcpserver`: tests the same optional resource link policy on the stdio plan tool, which loads planner and link-check settings and bypasses HTTP rate limiting; see [MCP Mode Configuration](configuration.md#mcp-mode-configuration).
- `internal/telemetry`, `internal/llm`, and `cmd/server` (trace content): uses `test/tracereceiver` loopback generic OTLP and LangSmith-shaped receivers recording raw wire bytes with synthetic content and identity markers across every exporter combination, capture switch, and destination list.
  - Covers HTTP JSON and SSE with remote parents, graph-only traces, stdio server process, invalid lists, concurrent export and shutdown, content-named resource and scope attributes, structured message values over the cap, queue saturation, stalled/failing receivers, bounded shutdown with an unfinished LangSmith group behind a stalled generic exporter, and no files written during export.
  - Confirms a queued view does not keep its source span reachable, denied receivers receive no content marker, token, learner identifier, or subject claim, and approved receivers get exact documented attributes.

Tests that hand a port to a command take it from `freePort` in `cmd/server`, which stays below the ports that the system gives out. A port that a test asks from the system and gives back can go to another test that runs at the same time.

#### Focused service and concurrency tests

Run planner panic isolation directly ([the reasoning service tests](../internal/service/reasoning_test.go)):

```sh
go test -race -run TestPlannerPanicFailsOnlyTheRequest ./internal/service
```

That test sends five panicking plan requests: each returns `ErrPlannerPanic`, the breaker records five exclusions and zero failures, and an unrelated plan succeeds. `TestPlannerIgnoringContextStillTimesOut` in the same file confirms a timed-out caller receives a deadline error while the only permit stays occupied until the planner returns.

Run focused resource link tests (`./internal/service`, `./internal/server`, `./internal/mcpserver`):

```sh
go test -race -shuffle=on -count=20 -run '^(TestResourceLink|TestPlanToolUsesResourceLinkPolicy)' ./internal/service ./internal/server ./internal/mcpserver
```

Resource link tests use loopback servers for HTTP outcomes, redirects, and dial validation, and synthetic time with release barriers for dials and socket cleanup. They also verify queue deadlines, late responses, per-request deduplication, per-occurrence removal, default and injected policy wiring, disabled checks, and empty resource lists across HTTP and MCP fixtures.

Run the shared Redis budget atomicity test (`./internal/server`):

```sh
go test -race -count=50 -run '^TestRedisBudgetIsAtomicAcrossReplicas$' ./internal/server
```

It sends 24 concurrent requests across two replicas and requires exactly five HTTP 200 responses with every other response HTTP 429. The parent reports request and body errors, waits at most 30 seconds, and reserves up to one second for reporting and cleanup (capped at half the remaining package deadline). If the wait expires, the parent collects any buffered results before reporting an incomplete batch.

#### Goroutine leak detection

`internal/service`, `internal/server`, and `internal/llm` run `go.uber.org/goleak` (pinned in `go.mod`) inside `TestMain` to fail on unexpected background goroutines remaining after package test execution:

- `internal/service`: calls `goleak.VerifyTestMain(m)` with no ignores.
- `internal/server` and `internal/llm`: pass four framework ignores for persistent Fiber in-memory storage collector, Fiber timestamp updater, and fasthttp date updater loops (`fasthttp.(*workerPool)` can sleep until `MaxIdleWorkerDuration`) while still catching application leaks:
  - `goleak.IgnoreTopFunction("github.com/gofiber/fiber/v3/internal/memory.(*Storage).gc")`
  - `goleak.IgnoreTopFunction("github.com/gofiber/utils/v2.StartTimeStampUpdater.func1")`
  - `goleak.IgnoreAnyFunction("github.com/valyala/fasthttp.updateServerDate.func1")`
  - `goleak.IgnoreAnyFunction("github.com/valyala/fasthttp.(*workerPool).Start.func2")`

#### Synthetic time with synctest

Seven tests in `internal/service/reasoning_test.go` run inside `testing/synctest` bubbles via `synctest.Test`:

- `TestGlobalConcurrencyBound`
- `TestQueueTimeoutReturnsUnavailable`
- `TestCanceledQueueWaitPreservesCancellation`
- `TestPlannerIgnoringContextStillTimesOut`
- `TestConcurrentPlannerPanicsReleasePermits`
- `TestDeadlineAndUpstreamErrors` (asserts exactly 1 ms of virtual elapsed time)
- `TestOrderingDedupeAndHallucinationGuard` (skips real-clock jitter waits)

Server, lifecycle, and real-transport tests stay on wall-clock time because constructing a Fiber app inside a `synctest` bubble blocks process-wide framework loops and deadlocks bubble exit.

### Native provider contract tests

`internal/llm` exercises the generated BAML client and native CFFI runtime against loopback Bedrock Converse, OpenAI Chat Completions (shared by OpenAI, Ollama, and `openai-generic`), Anthropic Messages, and Google AI GenerateContent fixtures, using loopback endpoints and dummy credentials where required.

Run `make native-baml`, then execute the adapter contracts (use `bin/libbaml_cffi.so` on Linux):

```sh
BAML_LIBRARY_PATH="$PWD/bin/libbaml_cffi.dylib" \
BAML_LIBRARY_DISABLE_DOWNLOAD=true BAML_LOG=off \
go test -race -count=1 -run Adapter ./internal/llm
```

Setup isolates AWS config and credentials with empty temporary files (`AWS_CONFIG_FILE`, `AWS_SHARED_CREDENTIALS_FILE`), sets service-specific endpoints, and sets these variables via `t.Setenv`:

- `AWS_ENDPOINT_URL`: local HTTP test server address.
- `AWS_REGION` and `AWS_DEFAULT_REGION`: `us-east-1`.
- `AWS_ACCESS_KEY_ID` and `AWS_SECRET_ACCESS_KEY`: `dummy`.
- `AWS_BEARER_TOKEN_BEDROCK`: unset so the native client signs with the dummy access key.
- `AWS_SESSION_TOKEN` and `AWS_PROFILE`: empty strings.
- `AWS_EC2_METADATA_DISABLED`: `true` to disable metadata lookups.
- `AWS_MAX_ATTEMPTS`: `1` in the provider matrix; Bedrock retry contracts also verify the three-attempt budget.
- `AWS_RETRY_MODE`: `standard`.

Tests run serially because the BAML client reads process environment variables on every call. The matrix checks validated items, empty output, malformed envelopes/content, finish reasons, HTTP failures, closed connections without response, and attempt counts. It also checks that cancellation before dispatch, including during adapter setup, prevents inference. Deadline cases verify caller deadline expiration, with return and disconnect both occurring between the deadline and 250 ms after it.

HTTP and MCP contracts check public error envelopes, breaker exclusions, learner identifier omission from upstream requests, and unknown-status diagnostic omission from public errors and spans even with content capture enabled. A loopback receiver confirms configured native export credentials do not cause the adapter to export traces, while a direct native call with those credentials would export the diagnostic.

### Swagger contract tests

`test/contract/contract_test.go` validates runtime HTTP responses against `docs/swagger.json`, and `example_plan_test.go` compares the plan examples in the README and the API reference with what the service returns. Both run in `make test` via `./...`. Run them directly with:

```sh
go test -race -count=1 ./test/contract
```

The runner converts Swagger 2.0 to OpenAPI 3.0 via `kin-openapi` (`openapi2conv.ToV3`), routes with `routers/legacy`, and validates via `openapi3filter.ValidateResponse` with `IncludeResponseStatus: true`. It also fails if `X-Request-ID`, `Retry-After`, or any `X-RateLimit-*` header appears undeclared in the specification.

- **Probes** (`/health`, `/livez`, `/readyz`): 200, 400 malformed, 408 read deadline, 413 oversized body, 431 oversized headers.
- **Adaptive plan** (`/api/v1/adaptive-plan`): 200 (including `mastered_topics`, `_meta.items_skipped_mastered`, `_meta.prerequisites_missing`, `_meta.resources_unreachable`), 400 (malformed JSON, schema validation), 401, 408, 413, 415, 422, 429, 431, 500 panic recovery, 502 no usable upstream items, 503 throttling/open breaker/queue saturation, 504 deadline expiration.
- **Next topics** (`/api/v1/topics/next`): 200, 400 (malformed JSON, invalid `limit`), 401, 408, 413, 415, 422, 429, 431, 500 panic recovery, and response validation against the schema.
- **Study order** (`/api/v1/topics/order`): 200, 400 (malformed JSON, no target), 401, 408, 413, 415, 422, 429, 431, 500 panic recovery, and response validation against the schema.
- **Topic check** (`/api/v1/topics/check`): 200 with a topic to check and with the gap found, 400 (malformed JSON, no failed topic, a topic in both lists), 401, 408, 413, 415, 422, 429, 431, 500 panic recovery, and response validation against the schema.
- **Cognitive graph** (`/api/v1/tutor/student/:student_id/cognitive-graph`): 200 (with and without the `mastered` query parameter), 400 (invalid student ID, target outside resolved topics), 401, 408, 413, 422, 429, 431, 500.
- **Router path errors**: 404 unmatched route, 405 unsupported method, 501 method outside router config (such as `PROPFIND`), asserting `domain.ErrorResponse`.

Transport execution:

- **In-process**: standard cases run via Fiber's `app.Test`.
- **Ephemeral TCP listeners**: parser-level 400 (`bad_request`), 408 (`request_timeout`), 413 (`payload_too_large`), and 431 (`request_header_fields_too_large`) bind `127.0.0.1:0` and shut down explicitly with no fixed ports or sleeps, because `app.Test` masks low-level parser errors. Every operation tests oversized body/headers and a 200 ms read timeout; slow-client cases send incomplete requests over raw TCP and read with `http.ReadResponse`, and malformed requests exercise all three probes.
- **Panic recovery**: HTTP 500 cases exercise route-handler recovery, while the reasoning service recovers planner panics in the executing goroutine. `TestPlannerPanicReturnsInternalError` checks HTTP 500 `internal_error` and a succeeding follow-up request; panic tests also check correlation, redaction in logs/traces/output, and permit release under concurrent failures and cancellation. Native init failures abort before `main`; see [Native Library Failures](operations.md#native-library-failures).

### HTTP connection tests

`internal/server` runs real loopback socket tests with a controlled local planner inside `make test`. Each scenario executes in a subprocess so listener background workers exit with its fixtures; independent subprocesses run concurrently up to `-parallel`, while subtests sharing fixtures inside a subprocess run serially. Startup waits for listener readiness, exit, or cancellation; the parent joins under a 30-second deadline and reports output and failures.

Run the wire and prompt-budget tests with verbose output to see cancellation and permit reuse measured separately (add `-parallel=1` to run one subprocess at a time):

```sh
go test -race -count=1 -v ./internal/server -run '^(TestWire.*|TestPromptBudgetRejectsBeforeHTTPDispatch)$'
```

- **HTTP/1.1 protocol and proxy**: checks parser errors, request IDs, quota, byte-exact same-connection replay, graceful drain, and stream flushing through a full-duplex proxy that holds a stream write until a second connection gets its response. Incomplete-header checks use a short read deadline; auth checks use the normal deadline and include an idle client before the request is sent.
- **SSE and metadata checks**: accepts keepalive frames between data events and requires one terminal error when a required topic yields no items. Plans are compared after validating and stripping `_meta.llm_latency_ms` and `_meta.total_latency_ms`; `X-Request-ID`, `Date`, and `X-RateLimit-Reset` are checked for format or range.
- **Fiber vs `net-http` and HTTP/2**: Fiber tests verify JSON continues to its deadline after close and SSE detects failed writes. `net-http` tests verify queued cancellation, Redis reservation release on HTTP/1 close, and HTTP/2 cleartext/TLS stream resets while a sibling stream on the same connection must return a valid plan. A held canceled planner keeps its permit until return; both listeners run shared response, drain, first-event flush, heartbeat, slow-reader, and pre-handler parser rejection checks.
- **Close, timeout, and queue fixtures**: HTTP/1 fixtures close and half-close connections with a queued request (half-close reads the canceled response then the next response). Timeout fixtures release acceptance after sending a partial request and timestamp the first response byte or EOF before resuming parsing; queue cancellation closes at queue entry, and Redis retry uses a separate planner permit while the canceled call is held.
- **Trailer and `100-continue` rejections**: compares quota, access logs, and envelopes across memory and Redis on JSON and SSE for prohibited trailer declarations, malformed or oversized trailer blocks, and forbidden fields received after the body. The declaration fixture withholds the body and expects a final 400 as its first response to `Expect: 100-continue`.

Compare client-observed p95 latency of successful JSON plans over loopback, for the same one-topic request, at fixed concurrency and on the same machine. Benchmarks interleave batches and alternate which listener starts first (100 warm-up requests per client on each listener for the immediate planner, 2 for the 500 ms planner):

```sh
go test -run '^$' -bench '^BenchmarkWirePlanLatency$' -benchtime=20000x -cpu=4,8 -count=7 ./internal/server
```

```sh
go test -run '^$' -bench '^BenchmarkWirePlanLatency500ms$' -benchtime=160x -cpu=4,8 -count=3 ./internal/server
```

### Browser end-to-end tests

`test/e2e/swagger_test.go` (`//go:build e2e`) exercises Swagger UI in headless Chrome or Chromium:

```sh
make test-e2e
```

Execution order:

1. Starts the HTTP server on `127.0.0.1:0` with an in-memory graph and deterministic mock planner.
2. Launches headless Chrome or Chromium via Rod (set `ROD_BROWSER_BIN=/path/to/chrome` for a non-standard path).
3. Starts recording CSP violations, then navigates to `http://127.0.0.1:<port>/swagger/index.html` (where `<port>` is the ephemeral bound port).
4. Asserts that Google Fonts is blocked (`style-src-elem`) and the enforced policy includes `base-uri 'none'` and `form-action 'self'`.
5. Interacts with Swagger UI DOM in sequence:
   - Executes `GET /health`, `GET /livez`, and `GET /readyz` via **Try it out** and verifies HTTP 200 `{"status":"ok"}`.
   - Executes `POST /api/v1/adaptive-plan` without credentials and verifies HTTP 401 Unauthorized.
   - Authorizes with the service token under `InternalToken` (`X-Internal-Token`) in the **Authorize** modal, then re-executes `POST /api/v1/adaptive-plan` and verifies HTTP 200 with expected topics.
   - Executes `POST /api/v1/adaptive-plan/stream` and verifies streaming execution and received events.
   - Executes `GET /api/v1/tutor/student/{student_id}/cognitive-graph` with student ID and topics and verifies HTTP 200 node and edge data.
   - Executes `POST /api/v1/topics/next` with mastered topics and a target and verifies HTTP 200 with the two next topics and `total` 2.
   - Executes `POST /api/v1/topics/order` with a target and verifies HTTP 200 with the target and its prerequisite.
   - Executes `POST /api/v1/topics/check` with a failed topic and verifies HTTP 200 with the topic to check.

CI requires runner-provided `google-chrome`, prints its version, exports `ROD_BROWSER_BIN`, and fails with a workflow error rather than downloading a browser; local discovery stays unchanged. Optional `E2E_ARTIFACTS_DIR` has no default and saves no files when unset. When set, a failed browser test saves `page.png` and `page.html` (mode 0600 inside a 0750 directory) before closing the page and browser.

### Remote MCP tests

All three layers run offline:

- `internal/mcpserver`: tests the handler with a recording gate covering authentication before the body, header checks before authorization, scope and tool allow-lists, listener and SDK origin policy, request deadlines, bounded body reads, and drain.
- `internal/server`: starts real TLS listeners with a local HTTPS issuer, Miniredis, and a synthetic provider, and exercises them with raw requests and the official Go SDK client. The SDK client finds the issuer through the challenge and resource metadata, and requests a token for the exact resource.
  - Cases: wrong audiences, key rotation, scopes, `Origin` and `Host`, unsupported protocol versions, quota shared across two instances and with the HTTP API, graph tools beside a waiting model call, isolated cancellation, stalled output, shutdown, and log privacy.
- `cmd/server`: runs the real command to confirm bad settings fail before binding and ordinary commands open no MCP port.

```sh
go test -race -count=1 ./internal/mcpserver ./internal/server ./cmd/server ./test/mcpfixture/...
```

`test/mcpfixture` also supplies the issuer, Redis, and tokens to `make container-smoke` for TLS `mcp-http` testing, trusting the fixture certificate via `SSL_CERT_FILE` (honored by Go on Linux).

### Container smoke test

`scripts/container-smoke.sh` verifies the runtime container image against a local Bedrock stub:

```sh
make docker-build container-smoke
```

Test an existing image by passing `IMAGE` (replace `axiom-ci` with the target tag):

```sh
make container-smoke IMAGE=axiom-ci
```

Pass `BAML_DIAGNOSTIC=1` to both `docker-build` and `container-smoke` to build the Dockerfile target `runtime-with-baml-check` and test the diagnostic against both the bundled library and a missing path in a read-only container without network access. For `runtime-inventory` images, run `make container-smoke RELEASE_NATIVE_INVENTORY=true`, which requires `/app/baml-native.cdx.json` to be a regular file with mode `0644`.

For both variants, the script verifies the server entrypoint is PID 1, `/app` files and modes match, and the `mcp` argument writes newline-delimited JSON-RPC on stdout. Service checks run in order:

1. Compiles `test/fakebedrock/cmd/fakebedrock`.
2. Starts the HTTP stub in `ok` mode on an ephemeral port serving Bedrock Converse routes.
3. Launches the image with `--read-only`, `--cap-drop ALL`, `--security-opt no-new-privileges:true`, `--add-host host.docker.internal:host-gateway`, an ephemeral host port mapped to 8080, and dummy AWS credentials pointing `AWS_ENDPOINT_URL` at the stub.
4. Waits for container health to report `healthy`.
5. Confirms configured user `65532:65532`, every running process (including overlapping healthcheck probes, at least one process) has UID 65532, the root filesystem is read-only, and the capabilities and `no-new-privileges` are set as in `docker-compose.yml`.
6. Calls `GET /health` and asserts HTTP 200.
7. Calls unauthenticated `POST /api/v1/adaptive-plan` and asserts HTTP 401 Unauthorized.
8. Calls authenticated `POST /api/v1/adaptive-plan` with valid learner input and asserts HTTP 200 with generated plan items.
9. Stops with `docker stop --time 30`, asserts exit code 0, and verifies logs are exclusively JSON objects without `student-42` or raw native `[BAML` records.
10. Restarts the stub in `throttle` mode and a fresh container, asserting authenticated plan requests return HTTP 503 `service_unavailable` with `Retry-After: 5`.
11. Stops the container and verifies clean shutdown and JSON log privacy.
12. Runs with `GRAPH_FILE=/usr/share/axiom-engine/graphs/computer-science.json`, verifying 130 topics (including `SQL` and `TCP`), the next topics, the study order for `Transactions`, the topic to check for `HTTPS`, plan generation, clean shutdown, and private JSON logs.
13. Verifies only port 8080 is exposed, compiles `test/mcpfixture/cmd/mcpfixture` (local HTTPS issuer, Miniredis, synthetic tokens), and starts `mcp-http` on a temporary network with a fixed address, `SSL_CERT_FILE`, a tenant quota of five, a metrics address that is not published, and no health check.
14. Confirms resource metadata, 401 challenge, API-audience token rejection, tool discovery, foreign `Origin` and missing-scope rejection, one plan plus four graph calls, HTTP 429 with `Retry-After` on the sixth tool call, one scrape by `test/mcpfixture/cmd/scrape` from inside the network, clean `docker stop`, and logs and metrics without token, tenant, or caller values.

Temporary files, fixtures, and containers clean up on exit or failure. Every failed check exits with `container smoke: <reason>`. Run `make container-smoke-test IMAGE=<image>` (where `<image>` is the runtime image under test) to build and delete two derived images confirming rejections with `container smoke: configured user is 0:0` and `container smoke: stop exit code is 137`. Both scripts require Go, Docker with `host-gateway` and user-defined networks, `curl`, and Python 3.

### Release archives

[Release archives](deployment.md#release-archives) lists the files of an archive. `tools/third-party-licenses` writes `THIRD_PARTY_LICENSES` from the module list of the built binary and the module cache, for the archives and for the image, and stops for a module without a license file that it recognizes.

- `make release-archive`: builds the service, verifies the native library, and creates a deterministic `.tar.gz` archive (requires GNU tar; `brew install gnu-tar` on macOS).
- `make release-archive-smoke`: clears inherited internal tokens, `BAML_LOG`, `HOME` and the two `BAML_LIBRARY_*` settings, so the launcher must find the library beside it, launches the server, checks `/livez` via `./axiom-server-launch healthcheck`, and asserts exit 0 on `SIGTERM`.
- `make release-archive-test`: verifies default members/modes, repeatable packaging, offline launch (including paths with spaces), the library lookup of the launcher (beside it, a set path, two files, none, with and without `HOME`), native log privacy on success/failure, rejected log levels, stdio framing, argument/signal forwarding, and invalid version, non-numeric timestamp, and missing library failures.
  - Also builds the opt-in diagnostic archive (`0755` binary verifying the bundled library and rejecting a one-byte change) and validates the optional native inventory against the archive digest, shipped library, and pinned CycloneDX schema.
- `CGO_ENABLED=0 go test ./cmd/axiom-baml-check`: runs diagnostic unit tests across all release platform fixtures.

Packaging variables (used only during build, packaging, and testing; no runtime configuration):

- `BAML_DIAGNOSTIC`: `0` (default) or `1` to build `axiom-baml-check` with CGO disabled and bundle it into the service, archive, or image.
- `RELEASE_VERSION`: archive version string (default `dev`).
- `RELEASE_DIR`: output directory (default `$(BIN_DIR)/release`).
- `SOURCE_DATE_EPOCH`: archive entry timestamp (default HEAD commit timestamp via `git log -1 --format=%ct`).
- `RELEASE_NATIVE_INVENTORY=true`: adds the native library inventory; omit for the standard five-file archive.

Optional test variables: `RELEASE_TEST_DIR` (scratch directory, default `TMPDIR` or `/tmp`) and `RELEASE_SMOKE_PORT` (local smoke port, default `8080`).

In CI, `workflow_dispatch` dry runs accept any non-tag ref, name archives `dev-<12-character commit>`, build and smoke-test all three platforms, and produce checksums without signing or publishing. Enabling `native_inventory` builds and verifies inventories in all three archives and both exported OCI images; workflow artifacts are retained for one day.

### Fuzz and property tests

Five Go native fuzz targets in `internal/graph`, `internal/config`, `internal/api`, and `internal/service` run without the native BAML library (`FUZZTIME` defaults to `30s`):

```sh
make fuzz
```

Override the per-target duration:

```sh
make fuzz FUZZTIME=1m
```

Run a single target:

```sh
go test ./internal/graph -run='^$' -fuzz='^FuzzDecode$' -fuzztime=30s
```

- `FuzzDecode` (`internal/graph/loader_fuzz_test.go`): seeded with `seed.json`, invalid names, repeated and misspelled keys, cycles, and canonical collisions; checks that every accepted file has only the exact keys, each once, and that the graph meets the naming limits (at most 128 Unicode runes, no commas, no `Cc`/`Cf`, no U+FFFD), unique canonical keys, acyclic prerequisites, and duplicate/self-reference-free chains.
- `FuzzCanonical` (`internal/graph/loader_fuzz_test.go`): checks idempotency (`Canonical(Canonical(s)) == Canonical(s)`).
- `FuzzLoad` (`internal/config/config_fuzz_test.go`): mutates env lookup values and asserts that accepted configurations keep the timeout invariants (`0 < LLMQueueTimeout < LLMTimeout <= RequestTimeout`, `ShutdownTimeout >= 11s`, `WriteTimeout == RequestTimeout + 10s`).
- `FuzzStrictJSON` (`internal/api/decode_fuzz_test.go`): checks strict JSON decoding never panics, keeps error messages <= 1024 bytes, and round-trips accepted payloads unchanged.
- `FuzzOutputPolicy` (`internal/service/output_fuzz_test.go`): checks resource URLs, types (those of the learning style, or all twelve without one), counts, valid UTF-8, 200- and 1,000-code-point bounds, whitespace, and control removal across both display policies, plus joiner contexts and whole-grapheme truncation in the opt-in policy.
- `FuzzEarlierRequest` (`internal/mcpserver/earlier_test.go`): checks that a request of an [older MCP client](mcp.md#older-clients), written in the current form, names exactly the tool that was authorized, with headers that agree with the body.

Scheduled fuzzing runs each target in its own job; see [`security-scan.yml`](#security-scanyml). Seed corpora in `testdata/fuzz/` run during `go test`; commit crasher reproducers under `testdata/fuzz/<TargetName>/` alongside their fix.

Run `./scripts/check-display-text-bench.sh` on an idle machine to benchmark both display policies on 64 KiB and 128 KiB inputs (combining run, repeated joined emoji, filtered controls). It requires stable allocations across sizes, at most 16 KiB allocated per call, and at most 2.5× median runtime when input doubles.

#### Property tests

Property tests use `pgregory.net/rapid` (pinned in `go.mod`) and run 100 iterations by default on every `go test`:

- `TestPrerequisiteOrderProperty` (`internal/graph/memory_property_test.go`): checks `GetPrerequisiteChain` returns strict topological order (deepest prerequisites first) with no duplicates on random DAGs.
- `TestLocalSubgraphDistanceProperty` (`internal/graph/memory_property_test.go`): verifies `GetLocalSubgraph` against an independent undirected shortest-path matrix (depth $d$ includes all edges incident to nodes within distance $d$ of any seed, so opposite endpoints may reach $d+1$, including at depth 0).
- `TestMergeDeduplicateProperty` (`internal/service/pipeline_property_test.go`): checks `mergeAndDeduplicate` is idempotent and preserves first occurrence of each canonical topic across candidate plans.
- `TestValidateGraphOrderProperty` (`internal/service/pipeline_property_test.go`): checks `validateAgainstGraph` retains only items in the requested prerequisite closure, orders strictly by prerequisite rank, assigns sequential priorities from 1, and regenerates complete prerequisite chains.
- `TestPlanOrderIgnoresTheReplyProperty` (`internal/service/pipeline_property_test.go`): checks that a plan follows the prerequisite chains of the requested topics when the planner shuffles, repeats, omits or invents items.

## Static analysis and checks

### Lint

Run all linters against [.golangci.yml](../.golangci.yml):

```sh
make lint
```

`make lint` stops early if `shellcheck` is not on PATH. It runs:

- `shellcheck` on every shell script in the repository, listed in the `lint` target of `Makefile`. `go test ./test/ci` fails if any shell script is missing.
- `./scripts/test-release-inventory-workflow.sh` and `./scripts/test-release-provenance.sh`.
- `go vet ./...`, `go vet -tags e2e ./...`, and `go -C tools vet ./...`.
- `golangci-lint`, with the linters that `.golangci.yml` enables, on the root and `tools` modules.
- `go tool -modfile=tools/go.mod actionlint` on the workflows. Invalid workflow syntax or expressions fail the required `Lint` check.

Format maintained Go files:

```sh
make fmt
```

### Vulnerability scan

Check reachable vulnerabilities with `govulncheck`:

```sh
make vuln
```

### Cleanliness and generation verification

Verify tidy modules, up-to-date generated files, and Go version pins:

```sh
make tidy-check
make generate-check
make toolchain-check
```

- `tidy-check`: runs `go mod tidy` and `go -C tools mod tidy` and fails on diffs in `go.mod`, `go.sum`, `tools/go.mod`, or `tools/go.sum`.
- `generate-check`: regenerates BAML and Swagger files and fails on modified or untracked files.
- `toolchain-check`: prints all seven Go version sites and fails if any is missing or differs from root `go.mod`.

## Continuous integration jobs

GitHub Actions workflows live in `.github/workflows/`.

### `ci.yml`

Runs on push to `main` and on pull requests. Every job except the parts in `race` is a required check for `main`:

- **`lint`** (`Lint`): runs `make lint` and `make diagrams-check`.
- **`race`** (`Test with race detection (<part>)`): four jobs side by side. Each runs `make cover PART=<part>` with race detection and `-count=1`, so no earlier test result is reused, with a Redis service container pinned by digest, and uploads its `coverage.out` as the workflow artifact `coverage-<part>`. `mcp` tests `internal/mcpserver`; `server-a` and `server-b` share the tests of `internal/server` by one name pattern in the `Makefile`; `rest` tests every other package, so a new package needs no change, and then runs `make test-redis`.
- **`test`** (`Test with race detection`): waits for `race`, always runs, and fails unless every part succeeded.
- **`generated`** (`Check generated code`): runs `make tools-baml generate-check tidy-check toolchain-check`.
- **`vulnerabilities`** (`Check reachable vulnerabilities`): runs `make vuln` and fails on reachable vulnerabilities.
- **`image`** (`Build service and runtime image`): builds and loads `axiom-ci` via pinned `docker/setup-buildx-action` and `docker/build-push-action`, then runs `make container-smoke container-smoke-test IMAGE=axiom-ci`.
  - No host service build runs here because Docker compiles `./cmd/server` and required `Analyze Go` runs `make build` on every push to `main` and PR; Go remains installed so the smoke script can compile its Bedrock fixture.
  - Uses GitHub Actions layer cache (`ci-runtime`, PR read-only, `main` push exports `mode=max`) with provenance and SBOM disabled. `.dockerignore` excludes root Markdown, `scripts`, and `tools` for layer reuse; code edits compile cold because BuildKit cache mounts are not exported, and native library downloads stay uncached (1 s overhead).
- **`browser`** (`Test API docs in browser`): requires preinstalled `google-chrome`, exports `ROD_BROWSER_BIN`, runs `make test-e2e` with `E2E_ARTIFACTS_DIR=${{ runner.temp }}/browser-artifacts`, and on failure uploads `browser-failure` from `${{ runner.temp }}/browser-artifacts` (retains artifacts for 14 days, warns if no files exist).

#### Go caches

CI disables the automatic `actions/setup-go` cache and restores/saves caches explicitly using keys from `scripts/ci-go-cache.sh` (to print them, run `./scripts/ci-go-cache.sh modules` or `./scripts/ci-go-cache.sh test` from the repository root after Go is set up; `lint` also needs `GOLANGCI_LINT_CACHE`). Every key includes runner OS, architecture, image (`ImageOS`), resolved Go version, and a digest of `go.mod`, `go.sum`, `tools/go.mod`, and `tools/go.sum`. Build caches also include C compiler version and the `Dockerfile` BAML native library version and checksums because CGO compiles against them.

| Cache | Key prefix | Restored / saved by | Holds |
| --- | --- | --- | --- |
| Modules | `go-modules-v1-` | every job except `test`, and `verify` of `release.yml` / `lint` | Go module cache |
| Race and coverage build | `go-build-v1-test-` | `race` and `verify` of `release.yml` / the `rest` part of `race` | Go build cache |
| Vet and lint build | `go-build-v1-lint-` | `lint` and `verify` of `release.yml` / `lint` | Go build cache and `golangci-lint` cache (`$RUNNER_TEMP/golangci-lint` via `GOLANGCI_LINT_CACHE`) |

- **Who writes**: every run restores; only a succeeding push to `refs/heads/main` saves on an exact-key miss. Pull requests (including forks) and failing jobs never write caches, though PRs read entries saved on `main` ([cache scope rules](https://docs.github.com/en/actions/reference/workflows-and-actions/dependency-caching)). GitHub caches are immutable, so a new key writes a new entry.
- **Cold and evicted caches**: misses only slow runs; every check still runs, and only public module sources, compiled packages, and lint analysis results are cached (never workspace files, `bin/`, or credentials).
- **Modules**: these jobs share one entry written by `lint` (which downloads the most modules) and restore exact keys only, because Go never prunes the module cache and fallback would retain outdated versions; a dependency update therefore downloads once and saves a fresh entry from `main`. The key includes the `Makefile` `golangci-lint` version downloaded via `go run`.
- **Build caches**: `race` and `lint` keep separate non-overlapping prefixes because race/coverage, vet, and lint builds have different compiler inputs. Keys end with the ISO week, so the first push to `main` each week saves a fresh entry that picks up changes since the last one. Go drops build entries unused for five days, so a restored entry does not grow without bound.
  - Until that fresh entry exists, a restore falls back first to the same manifests, then to any manifests with the same toolchain and job variant: runner, Go version, compiler, native library pins, and (for `lint`) `golangci-lint` version and `.golangci.yml`.
- **Resetting**: raise `generation` in `scripts/ci-go-cache.sh` to start every cache over, for example after a corrupt save.

`go test ./test/ci` (run in `make test`) verifies this cache policy, the key script, save guards, separate keys, job commands, required check names, and removal of the host build.

The same tests look for checks that can no longer fail, and fail themselves on:

- `continue-on-error`, an action without a full commit, or a condition on a job or step that is not in the list `allowedConditions` in `test/ci/silent_checks_test.go`. GitHub counts a skipped job as passed, so add a condition there only if a skip is right.
- `-` or `|| true` at a command of a `Makefile` target that a workflow uses.
- conflict markers in any text file of the repository.
- a health check or `stop_grace_period` in `docker-compose.yml` that does not fit the server.

### `codeql.yml`

Runs on push to `main`, pull requests, and weekly schedule (`31 7 * * 1`):

- **`analyze`** (`Analyze Go`): initializes CodeQL for Go (pinned in `.github/workflows/codeql.yml`), runs `make build`, and runs static security analysis.

### `dependency-review.yml`

Runs on pull requests:

- **`review`** (`Review dependency changes`, a required check): scans dependency changes for advisories with `actions/dependency-review-action` (pinned in `.github/workflows/dependency-review.yml`).

### `pr-title.yml`

Runs on pull request lifecycle events:

- **`title`** (`Validate PR title`): checks Conventional Commits format via `amannn/action-semantic-pull-request` (pinned in `.github/workflows/pr-title.yml`). Allowed types (`build`, `ci`, `docs`, `feat`, `fix`, `perf`, `refactor`, `test`, `chore`, `revert`) and the ban on a subject that starts with an uppercase letter apply to all PRs. The 72-character limit applies to every author except `dependabot[bot]` of type `Bot`; only the separate length step skips for that author, while the required `Validate PR title` job still runs semantic validation for every PR.

This workflow uses `pull_request`, so GitHub reads its definition from the pull request's merge commit. GitHub does not start `pull_request_target` workflows in public repositories by default. After policy updates, refresh existing Dependabot PRs with `@dependabot rebase`. For squash-merge rules, see [CONTRIBUTING.md](../CONTRIBUTING.md#commit-message-format).

### `release.yml`

Runs on pushed `v*` tags and `workflow_dispatch` (input `dry_run`, default `true`). Enable `native_inventory` on a manual run or set repository variable `RELEASE_NATIVE_INVENTORY` to `true` for pushed tags to verify CycloneDX inventories and pinned native bytes in each checksummed archive and select the `runtime-inventory` image target.

Dry runs verify images from the OCI export; publishing jobs run in the `release` environment and fetch images by pushed digest from the registry. `merge` waits for every archive to pass verification, checks the staged index digest and platform manifests before setting the version tags, and passes that digest to `attest`, `sign` and `publish-release`.

A release commit updates `CHANGELOG.md`, `CITATION.cff`, and the install examples in `README.md` and `docs/deployment.md` together, checked by `test/docs/install_version_test.go`.

- **`verify`** (`Verify release`):
  - Checks that publishing runs use a `v*` tag on `main`, and stops via `scripts/release-state.sh` if that tag is already published.
  - Checks `CHANGELOG.md` via `scripts/release-notes.sh` (using `CITATION.cff` on non-tag dry runs).
  - Runs `make lint test` with the same Redis service container in every mode. It restores the module, race and lint caches that `ci.yml` saved on `main` (see [Go caches](#go-caches)). No job of a release saves a cache, because no other branch or tag could read it.
  - Runs with inventories also build and smoke-test the default amd64 image; without them, `build` or `dry-run` tests that image.
- **`archives`**: builds and smoke-tests native archives on `ubuntu-24.04` (`linux/amd64`), `ubuntu-24.04-arm` (`linux/arm64`), and `macos-15` (`darwin/arm64`, whose image has GNU tar), running `release-archive-runtime-test` by default or `release-archive-test` with inventory enabled.
- **`checksums`**: hashes all three archives into `checksums.txt` and verifies SHA-256 digests.
- **`dry-run`** (when not publishing): installs Docker CE pinned in `.github/workflows/release.yml`, builds natively on `ubuntu-latest` (amd64) and `ubuntu-24.04-arm` (arm64) into a containerd image store for `make container-smoke`, and exports an OCI archive with SBOM and provenance. The job fails unless this SBOM names the service with the version of the build, which is `v0.0.0-dev-<commit>` without a tag. With inventories off, amd64 uses `make docker-build-release` (which runs the `docker-build` recipe with both exports) and smoke-tests the default image once; archive and checksum artifacts stay for one day and nothing is pushed or signed.
- **`build`** (publishing): installs Docker CE pinned in `.github/workflows/release.yml`, builds and loads each native image, runs `make container-smoke`, logs in, pushes `ghcr.io/victoroide/axiom-engine:<commit SHA>-<arch>` with up to three tries, confirms pushed digest equals built digest, and uploads the digest artifact. Both architectures build natively, without QEMU.
- **`merge`**, **`attest`**, **`sign`**, **`release`**: after `checksums` passes, merges both digests into one index tagged `<tag>` and `<version>` with `docker buildx imagetools create`, attests and keylessly signs that digest, and creates a draft GitHub release, marked as a prerelease for a tag with a hyphen, with notes from `scripts/release-notes.sh`, a short introduction for new readers followed by the changelog section (refreshing notes on a single existing draft, and stopping via `scripts/release-state.sh` if published or duplicated).
- **`publish-archives`** (publishing): signs `checksums.txt` keylessly with Cosign (`checksums.txt.sigstore.json`), checks via `scripts/release-state.sh` that the release is a single draft, and uploads archives, checksums, and signature bundle with `--clobber`.
- **`provenance`** (publishing): generates SLSA build provenance via `actions/attest-build-provenance` from `checksums.txt`, checks via `scripts/release-state.sh` that the release is a single draft, and attaches the Sigstore bundle (`axiom-engine_<version>.sigstore.json`) and extracted DSSE envelope (`axiom-engine_<version>.intoto.jsonl`) with `--clobber`.
- **`publish-release`** (publishing, needs `provenance`): checks via `scripts/release-state.sh` that the release is a single draft with seven attached files, moves `latest` and `<major>.<minor>` to the merged index if `scripts/release-tags.sh` names them, and publishes the release with `gh release edit --tag "$RELEASE_TAG" --verify-tag --draft=false` and the same answer in `--latest`. The script compares the version with the published releases.
  - One release at a time runs this job, also when two tags are pushed together. GitHub keeps only one more waiting and cancels it when a third arrives.
  - If it fails or is cancelled, the release stays a draft. Run the job `Publish GitHub release` again. Do not publish the draft by hand, because the shared image tags then stay behind. If that happened, run `gh release edit <tag> --draft=true` and then the job again.

Archive and checksum artifacts expire after one day, so rerunning failed jobs works within one day; after that, run all jobs again, which publishes a new container image index.

### `scorecard.yml`

Runs on push to `main`, weekly schedule (`43 7 * * 1` / Monday 07:43 UTC), and `workflow_dispatch`:

- **`scorecard`** (`Publish Scorecard results`): runs `ossf/scorecard-action` (pinned in `.github/workflows/scorecard.yml`) on `ubuntu-latest` with `persist-credentials: false`, publishes results publicly, and uploads `scorecard.sarif` under code-scanning category `scorecard` via `github/codeql-action/upload-sarif`.
  - Workflow permission is `contents: read`; the job requests `contents: read`, `security-events: write`, and `id-token: write`. It does not run on PRs, is not a required check, and omits classic branch-protection triggers because the repository uses rulesets; push to `main` and weekly schedule publish results (`workflow_dispatch` is experimental upstream for manual checks).

### `security-scan.yml`

Runs daily (`17 6 * * *` / 06:17 UTC) and on `workflow_dispatch` with top-level `contents: read` permissions. Every job asks for its own permissions.

- **`fuzz`**: runs one matrix job per fuzz target (`fail-fast: false`, `contents: read`, 30-minute timeout), each on its own runner in parallel, executing `go test <package> -run='^$' -fuzz='^<target>$' -fuzztime=4m` (the four-minute budget covers worker startup, seed replay, and mutation).

| Target | Package | Crasher artifact |
| --- | --- | --- |
| `FuzzCanonical` | `./internal/graph` | `fuzz-crashers-FuzzCanonical` |
| `FuzzDecode` | `./internal/graph` | `fuzz-crashers-FuzzDecode` |
| `FuzzEarlierRequest` | `./internal/mcpserver` | `fuzz-crashers-FuzzEarlierRequest` |
| `FuzzLoad` | `./internal/config` | `fuzz-crashers-FuzzLoad` |
| `FuzzOutputPolicy` | `./internal/service` | `fuzz-crashers-FuzzOutputPolicy` |
| `FuzzStrictJSON` | `./internal/api` | `fuzz-crashers-FuzzStrictJSON` |

A failing fuzz target does not cancel the others, and the workflow fails if any target fails. On failure, the job uploads `<package>/testdata/fuzz/<target>/` (including checked-in seeds) under the artifact name above for 30 days; copy a reproducer back into that directory to rerun it with `go test`.

The matrix must list the same commands as `make -n fuzz`; `go test ./test/workflows` fails on drift and checks job permissions, checkout and action pins, and that a failing fuzz command leaves its reproducer under the uploaded path. Local `make fuzz` still runs sequentially; this job runs only on scheduled and manual dispatches and is not a required PR check.

Vulnerability scanning jobs (the first three add `security-events: write` for SARIF uploads):

- **`dependencies`**: sets up Go, runs `make vuln VULN_FLAGS="-show verbose"` (lists module advisories and fails on reachable vulnerabilities), then runs `make --silent vuln VULN_FLAGS="-format sarif"` (always exits 0) and uploads SARIF under `go-dependencies`, even when the text scan fails.
- **`tools`**: sets up Go from `tools/go.mod`, runs `go -C tools tool govulncheck -scan package -show verbose tool ./...` (lists module advisories and fails when a pinned tool or tools package imports a vulnerable package), and uploads SARIF under `go-tools` attributed to `tools/go.mod`, even after failure.
- **`image`**: builds the `runtime` target, scans for fixable high and critical vulnerabilities via Anchore Grype (`anchore/scan-action`), and uploads SARIF under `runtime-image` even when the threshold fails.
- **`published-image`**: scans `ghcr.io/victoroide/axiom-engine:latest`, the image that users run, with the same action and limits as `image` (fixable high and critical findings), without uploading results. A red result means that users need a patch release, also when `main` is already repaired.

The last job, **`report`**, makes a red night visible, because GitHub only sends a mail that is easy to miss:

- If a job failed on `main`, it opens an issue with the label `nightly-scan`, the names of the failed jobs and the link to the run. While one is open, it opens no second one.
- If all jobs passed, it closes the issue. A canceled job changes nothing.
- To test a change of this job, start the workflow by hand on `main`.

The three issue forms in `.github/ISSUE_TEMPLATE` assign new issues to the owner.
