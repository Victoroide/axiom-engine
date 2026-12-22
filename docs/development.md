# Development

For contribution workflow, commit conventions, and review procedures, see [CONTRIBUTING.md](../CONTRIBUTING.md). For security reporting, see [SECURITY.md](../SECURITY.md).

## Prerequisites

- **Go**: 1.27.5, matching `go.mod`.
- **C compiler**: A standard C compiler toolchain (such as `gcc` or `clang`) with CGO enabled. CGO is required for BAML native CFFI bindings.
- **Docker**: Docker with BuildKit for building runtime images and executing container health checks, and Docker Compose with the long `env_file` form.
- **Chrome or Chromium**: Required for browser end-to-end tests. The test runner detects local system installations or uses the path specified in `ROD_BROWSER_BIN`.
- **ShellCheck**: required by `make lint`; actionlint uses it to check workflow `run:` steps, as the CI runners do.
- **GNU tar**: required by `make release-archive` for deterministic archive packaging (`brew install gnu-tar` on macOS).

<a id="pinned-tool-versions"></a>
## Tooling

Developer and CI tools are declared using Go `tool` directives in `tools/go.mod` with cryptographic checksums pinned in `tools/go.sum`. This isolated module is the single source of truth for tool versions:

| Tool | Directive | Description |
| --- | --- | --- |
| `govulncheck` | `golang.org/x/vuln/cmd/govulncheck` | Go vulnerability scanner |
| `swag` | `github.com/swaggo/swag/cmd/swag` | Swagger 2.0 generator |
| `goimports` | `golang.org/x/tools/cmd/goimports` | Import organizer and formatter |
| `actionlint` | `github.com/rhysd/actionlint/cmd/actionlint` | GitHub Actions workflow linter |

Dependabot checks the `/tools` module weekly with a three-day cooldown. Its allowlist in `.github/dependabot.yml` selects the modules providing `actionlint`, `swag`, `goimports`, and `govulncheck`, plus `golang.org/x/image`, including their indirect Go requirements. Transitive libraries are resolved with tool updates instead of receiving independent version-update PRs. Keep the allowlist synchronized with the `tool` directives when adding or removing a tool.

| Tool package | Dependabot module name |
| --- | --- |
| `github.com/rhysd/actionlint/cmd/actionlint` | `github.com/rhysd/actionlint` |
| `github.com/swaggo/swag/cmd/swag` | `github.com/swaggo/swag` |
| `golang.org/x/tools/cmd/goimports` | `golang.org/x/tools` |
| `golang.org/x/vuln/cmd/govulncheck` | `golang.org/x/vuln` |

Run pinned tools from the repository root using `go tool`:

```sh
go tool -modfile=tools/go.mod <tool> [args...]
```

To update a pinned tool version:

```sh
go -C tools get -tool <package>@<version>
go -C tools mod tidy
```

Go marks the four provider requirements as indirect, so each named allow rule retains `dependency-type: all`. Check the resolved dependency graph, run `go -C tools tool govulncheck -scan package -show verbose tool ./...`, `make tidy-check`, `make generate-check` and `make lint`, and commit any justified generated output with that tool upgrade. If an affected transitive dependency cannot be fixed through a parent-tool release, document an explicit override and inspect it before committing; do not suppress alerts with permanent ignore comments.

`tools/go.mod` requires `golang.org/x/net v0.65.0` to fix GO-2026-7051 and GO-2026-7052. Swag reaches this module through `go-openapi/spec`, `go-openapi/jsonreference`, and `purell`. The tools Dependabot allowlist selects only the four tool-provider modules and `golang.org/x/image`, so this transitive security update needs an explicit requirement. After updating the parent tools, check the selected version with `go -C tools list -m golang.org/x/net` and repeat the tools vulnerability scan before changing the override.

`golangci-lint` (`v2.15.0`) intentionally remains executed via `go run github.com/golangci/golangci-lint/v2/cmd/golangci-lint@v2.15.0` in accordance with upstream guidance. `baml-cli` is installed into `bin/` via `make tools-baml` at the version declared in `baml_src/generators.baml`. CI restores Go caches keyed by both manifests, as described under [Go caches](#go-caches).

## Make targets

Run `make help` to inspect available Makefile targets:

| Target | Description |
| --- | --- |
| `help` | List available targets. |
| `tools-baml` | Install the generator version declared in `generators.baml`. |
| `baml-check` | Check generator, module, and native-library pins agree. |
| `native-baml` | Download and verify the pinned native library for this host. |
| `generate` | Regenerate and format the BAML client. |
| `diagrams` | Regenerate the vector documentation diagrams. |
| `diagrams-check` | Check diagram geometry, sources and generated SVGs. |
| `swagger` | Regenerate the Swagger specification and embedded docs. |
| `build` | Build the stripped service binary with CGO. |
| `build-baml-check` | Build the standalone diagnostic for this release platform. |
| `release-archive` | Package the service and verified native library for this host. |
| `release-archive-smoke` | Check an extracted archive's liveness and clean shutdown. |
| `release-archive-test` | Check archive contents, repeatability and runtime behavior. |
| `release-archive-runtime-test` | Check standard archive packaging and runtime behavior without downloading CycloneDX schemas. |
| `run` | Run the service using the current environment. |
| `test` | Run unit tests with race detection. |
| `cover` | Run race tests and print total statement coverage. |
| `test-e2e` | Test the API documentation in Chrome or Chromium. |
| `fuzz` | Fuzz parsers and output policy across five sequential targets without the native library (`FUZZTIME` defaults to 30s). |
| `lint` | Vet build variants and check Go code and workflow files. |
| `vuln` | Check reachable Go vulnerabilities. |
| `fmt` | Format maintained Go source files. |
| `tidy-check` | Fail if module metadata is not tidy. |
| `toolchain-check` | Check Go versions in modules, the image and documentation. |
| `generate-check` | Fail if committed generated code is stale. |
| `docker-build` | Build the non-root runtime image. |
| `container-smoke` | Check runtime responses, log privacy and shutdown. |
| `container-smoke-test` | Verify rejection of unsafe runtime images. |
| `clean` | Remove local binaries and coverage artifacts. |

## Regenerating code

### BAML client

The BAML client in `baml_client/` is generated from definitions in `baml_src/`.

To regenerate the client:

```sh
make generate
```

This target performs the following actions:
1. Runs `make native-baml` to download and verify the host native library against pinned checksums declared in [Dockerfile](../Dockerfile).
2. Runs `make baml-check` to verify that `baml_src/generators.baml`, `ARG BAML_LIB_VERSION` in [Dockerfile](../Dockerfile), and `github.com/boundaryml/baml` in [go.mod](../go.mod) all specify `<version>` from `baml_src/generators.baml`.
3. Compiles `baml-cli` into `bin/baml-cli-<version>` via `make tools-baml`.
4. Executes `bin/baml-cli-<version> generate --from baml_src`.
5. Formats generated source files with `gofmt -w baml_client`.
6. Cleans and sorts import statements using `goimports -w baml_client`.

### BAML upgrade

Dependabot surfaces BAML updates in a dedicated first-match `baml` group evaluated before general version grouping rules, with a three-day default cooldown (`cooldown.default-days: 3`) across all ecosystems. The previous blanket ignore directive for `github.com/boundaryml/baml` is removed so upstream releases trigger automated pull requests. Dependabot updates only `go.mod` and `go.sum`, so its pull request fails every job that checks the pins: `make baml-check` in `Test with race detection`, `Check generated code` and `Test API docs in browser`, and the Dockerfile version check in `Build service and runtime image`. Do not push to the Dependabot branch. Open a separate pull request with the coordinated update below and state `Supersedes #<number>` in its description. Leave the Dependabot pull request open until the replacement merges; Dependabot closes it on its next run. Close it by hand, linking the merged pull request, only if it is still open after the next weekly run.

When upgrading BAML dependencies or native CFFI binaries:
1. Update `baml_src/generators.baml`, `ARG BAML_LIB_VERSION` in [Dockerfile](../Dockerfile), and all four platform native library SHA256 checksums (`ARG BAML_LIB_SHA256_AMD64`, `ARG BAML_LIB_SHA256_ARM64`, `ARG BAML_LIB_SHA256_DARWIN_AMD64`, and `ARG BAML_LIB_SHA256_DARWIN_ARM64`) in [Dockerfile](../Dockerfile). Download all four native assets for the chosen release, run `shasum -a 256` on each, and cross-check each with:
   ```sh
   gh api repos/BoundaryML/baml/releases/tags/<version> --jq '.assets[] | select(.name == "<asset-name>") | .digest'
   ```
   Strip the `sha256:` prefix when comparing with Dockerfile ARGs. GitHub digests check upload/transport integrity, not publisher integrity; native CFFI assets have no published checksum sidecars or signatures.
2. Update the Go module dependency:
   ```sh
   go get github.com/boundaryml/baml@v<version>
   go mod tidy
   ```
   Run `go mod tidy` immediately after `go get github.com/boundaryml/baml@v<version>`; otherwise stale `go.sum` entries fail `make tidy-check`.
3. Clear cached native binaries, verify native library parity, and regenerate client code:
   ```sh
   rm -f bin/libbaml_cffi.*
   make native-baml
   make baml-check
   make generate
   ```
   Run `rm -f bin/libbaml_cffi.*` before `make native-baml`; an already cached library from the previous version fails checksum validation rather than being replaced automatically.
4. Execute tests and verify container builds:
   ```sh
   make test
   make docker-build container-smoke
   ```
5. Execute classifier message-table tests, fake Bedrock adapter contract tests, and retry attempt tests using the verified native library:
   ```sh
   BAML_LIBRARY_PATH="$PWD/bin/libbaml_cffi.dylib" \
   BAML_LIBRARY_DISABLE_DOWNLOAD=true BAML_LOG=off \
   go test -race -count=1 -run 'Classif|Adapter|Attempts' ./internal/llm
   ```
   (Use `bin/libbaml_cffi.so` on Linux). BAML Go exposes runtime errors as string messages wrapped in `BamlError`. The unit tests in `internal/llm/classify_test.go`, contract tests in `internal/llm/adapter_contract_test.go`, and retry tests in `internal/llm/retry_contract_test.go` pin expected error message formats, status code extractions, context cancellation normalization, and SDK attempt counts. Executing these tests verifies that upstream message format and retry behavior changes are detected before merging.

### Swagger documentation

The OpenAPI/Swagger specification in `docs/` is generated from declarative annotations on handlers and types in `cmd/server/main.go` and `internal/`.

To regenerate the Swagger specification:

```sh
make swagger
```

This target runs:
1. `swag init -g cmd/server/main.go -o docs --parseInternal`
2. `gofmt -w docs/docs.go`

Committed files produced include `docs/docs.go`, `docs/swagger.json`, and `docs/swagger.yaml`.

### Updating Go

When upgrading the Go toolchain version, update all seven declaration sites in one pull request:
1. Root module: `go` directive in [go.mod](../go.mod)
2. Tooling module: `go` directive in [tools/go.mod](../tools/go.mod)
3. Builder image tag: `golang` base image in [Dockerfile](../Dockerfile)
4. Go version badge in [README.md](../README.md)
5. Prerequisites section in [README.md](../README.md)
6. Prerequisites section in [CONTRIBUTING.md](../CONTRIBUTING.md)
7. Prerequisites section in [docs/development.md](development.md)

Run `make toolchain-check` to verify that all seven sites declare matching versions:

```sh
make toolchain-check
```

Dependabot updates to the Dockerfile builder image that bump the `golang` tag fail this check until the remaining sites are updated in the same change. Digest-only base image updates do not change the Go version tag and pass without modifying other files.

### Documentation diagrams

The animated diagrams in [README.md](../README.md), [architecture.md](architecture.md) and [knowledge-graph.md](knowledge-graph.md) are generated by `tools/diagrams`. Content is declared in Go: `scenes.go` holds titles, descriptions, cards, circles, groups, relations and motion sequences, and `tokens.go` holds the palettes, sizes and timing. Positions live in placement-only JSON files in [docs/assets/diagrams/src](assets/diagrams/src) (canvas size, node and group boxes, edge waypoints). Decoding rejects unknown fields, trailing data, missing placements and obsolete placements.

```sh
make diagrams        # regenerate the six light and dark SVGs
make diagrams-check  # run the checks and fail on missing or stale output
```

`make diagrams-check` runs `go test -count=1 ./diagrams/...` and then `go run ./diagrams -root .. -check`, which compares freshly rendered SVGs with the files on disk. It does not look at Git, so commit the regenerated SVGs together with the scene or placement change. CI runs `make diagrams-check` and also vets and lints the `tools` module.

#### Placing cards and circles

- **Canvas**: at most 840 px wide; at most 800 px tall, or 920 px for `seed-graph`. Each SVG stays under 250 KB and all six under 600 KB.
- **Cards**: 184 px wide and at least 56 px tall, growing by 20 px per extra detail line. Cards keep at least 24 px between each other. In `system-components` they sit on four columns (x = 16, 224, 432, 640) and 96 px layers starting at y = 88; the last layer holds the edge-less shared band.
- **Circles**: every seed circle has the same radius, the smallest that fits the longest word-wrapped label with 4 px padding (46 px today). Centers sit on columns at x = 78 + 136 × n, circles in a column keep at least 40 px between them, and each group keeps 16 px between its dashed border and its circles on the left, right and bottom, below a 28 px title band.
- **Connectors**: orthogonal segments with corners rounded up to 6 px, and 8 px arrowheads that stop 5 px before the target. The visible line before the arrowhead is at least 24 px for dashed edges and edges between circles, and at least 10 px otherwise. The checks also enforce 16 px canvas margins, node clearance, 12 px between parallel or collinear segments, a 600 px edge length limit, no crossings, overlaps or shared ports, and no edge through a group it does not belong to.

#### Checks against the code

- **Routes**: every GET and POST registration in `internal/server` and `internal/api` must appear on its `request-path` card as a complete method and path, and every route shown must be registered.
- **Imports**: `system-components` draws the transitive reduction of the imports between the packages it shows: an import is drawn only when no longer chain of drawn arrows already implies it, and the reachability of the drawn arrows must equal that of the real imports. Every non-test package in the module needs a card or an explicit exclusion (`docs`, `test/...` and the generated `baml_client` subpackages). `internal/config`, `internal/telemetry` and `internal/domain` are imported throughout and form the edge-less band.
- **Seed curriculum**: the topics, `depends_on` and `is_a` relations and the counts in the subtitle come from `internal/graph/seed.json`, and each group must be one connected component.

#### Text, theme and motion

- **Text**: the bundled Inter Regular and SemiBold fonts in `tools/diagrams/fonts/` are outlined into `<defs>` once and reused with `<use>`, so no font is loaded at view time.
- **Theme**: each SVG has an opaque rounded background (`#ffffff` light, `#0d1117` dark). Text keeps at least 4.5:1 contrast at every fade level, connectors and legend samples at least 3:1 against the page, and highlight fills differ from the card surface by at least 1.15:1. The pages embed both themes with `<picture>` at natural width, and each `alt` must equal the SVG `<desc>`.
- **Motion**: one 12 px pulse travels at a time at 280 px/s (at least 0.8 s per edge). The target lights 0.1 s after the pulse arrives, fades in over 0.4 s, holds for 0.8 s and fades out over 0.4 s. The next pulse leaves 0.5 s after arrival, separate flows pause for 1 s, and each loop rests at least 2.5 s before repeating. Current loops: `request-path` 26 s (HTTP, then MCP), `system-components` 9 s (`cmd/server` to `internal/graph`), `seed-graph` 17 s (two study chains). With `prefers-reduced-motion: reduce` the images are static.

## Access token verifier

`internal/auth` verifies access tokens. Verified HTTP mode constructs one `auth.Verifier` at configuration load and reuses it across requests. It takes the exact issuer, resource audience, HTTPS JWKS URL and signing algorithm allowlist from the operator. Stdio MCP uses its launching process as the trust boundary. [Verified HTTP authentication](configuration.md#verified-http-authentication)

Map the issuer's tenant and scope claims in `auth.ClaimMapping`. The scope mapping defaults to `scope`. Subject mode uses `sub` as the caller. Client mode requires a mapped client claim and an explicit registry of up to 256 client IDs. If the token also contains `sub`, its value must equal the client ID in client mode. Tenant and caller IDs are case-sensitive strings of 1–128 visible ASCII bytes. Configure the issuer to supply stable, issuer-controlled identifiers.

Pass the compact token and the operation's required scopes to `Verify`. The verifier requires the `at+jwt` access-token type (or `application/at+jwt`), a key ID, an exact issuer match and the configured audience. It accepts a single audience string or an array of up to 16 distinct audiences. It requires `exp` and checks `nbf` and `iat` when present. Timestamps are positive integer Unix seconds through year 9999. Clock skew defaults to zero and can be set to at most one minute. The scope claim is a case-sensitive, space-delimited string of up to 32 distinct OAuth scope tokens of at most 128 bytes each. Compact tokens are limited to 8 KiB. Access-token typing distinguishes the bearer token from other JWT types issued with the same keys. [RFC 9068, JWT Access Token Profile](https://www.rfc-editor.org/rfc/rfc9068.html#section-4)

Key fetches use the configured URL directly and discard redirects. The verifier rejects token headers that supply keys or key URLs and tokens with a sender constraint (`cnf`). The key cache shares one refresh across concurrent misses. Callers stop waiting at the refresh deadline. The cache keeps the fetch registered during transport cleanup and discards late results. By default a refresh has two seconds to complete, attempts start at least 30 seconds apart, and a cached set expires after ten minutes. The timeout is configurable from 1 ms to 10 s, the refresh interval is at least one second and at least the timeout, and the cache age is at least the interval and at most 24 hours. Key sets are limited to 64 KiB and 64 entries. Publish a new key ID during rotation. During an outage, only matching keys from an unexpired cache can verify signatures.

`Verify` returns the issuer, tenant and caller through `Principal` accessors for authorization. The verifier emits no logs or telemetry, and its errors omit token and claim values. Formatting a principal directly with `%v`, `%+v` and `%#v` redacts its fields, and JSON marshaling omits them. Keep enclosing authorization state out of logs. [Go formatting rules](https://pkg.go.dev/fmt#hdr-Printing)

Run the signed-token and key refresh tests with `go test -race ./internal/auth/...`. With Go and the dependencies installed, the suite runs offline using local TLS fixtures.

The HTTP replay suite runs with memory and Miniredis by default. The concurrent MCP quota test runs with Miniredis by default. Set `AXIOM_TEST_REDIS_URL` to a dedicated test Redis instance when running `make test` to exercise both suites across replicas on Redis.

The tenant quota integration tests require an exclusive disposable Redis instance. They use Redis server time and pause the instance briefly to exercise outage handling. Run the latency benchmark when the host can sustain the target rate. It sends 10 warm-up requests per mode, then runs three repetitions of 100 requests per mode against the same Redis instance. Each mode runs separately at 100 requests/s and finishes before the next mode begins. The starting mode alternates by repetition. The benchmark checks that each mode's achieved request rate is within 5% of the target.

```sh
export AXIOM_TEST_REDIS_URL=redis://127.0.0.1:6379
go test -tags=integration -race ./test/contract -run TenantQuota -v
go test -tags=integration -race ./test/contract -run '^$' \
  -bench '^BenchmarkTenantQuotaLatency$' -benchtime=1x -v
```

## Test layers

### Unit tests

Run the unit suite with race detection:

```sh
make test
```

`make test` verifies the native BAML library and sets `BAML_LIBRARY_PATH` and `BAML_LIBRARY_DISABLE_DOWNLOAD=true`. The `internal/llm` tests stop with a message when either is missing: without them the runtime may download the library, and the download leaves an idle connection that the goroutine leak check reports. To run `go test` directly, run `make native-baml` first and set both variables, as in the BAML upgrade steps above.

To run unit tests and report statement coverage:

```sh
make cover
```

Coverage areas include:
- `evaluation/outcomes` checks sample size, effects, intervals and missing scores with synthetic rows. See the [unaided learning outcome evaluation](../evaluation/outcomes/README.md) for the partner-run protocol and worked example.
- `internal/config`: validation of environment variables, timeouts, port numbers, log levels, CIDR proxy allowlists, origin URLs, learner history limits (`MAX_MASTERED_TOPICS`), and resource link verification settings (`RESOURCE_LINK_CHECK`, `RESOURCE_LINK_TIMEOUT`).
- `internal/graph`: in-memory graph construction, cycle-safe BFS traversal, topological sorting, prerequisite extraction, JSON file parsing, cognitive shadow state classification with and without learner history, and response byte-compatibility assertions for legacy requests.
- `internal/llm`: BAML adapter translation, context cancellation propagation, error wrapping, and prompt exclusion of mastered prerequisites.
- `internal/telemetry`, `internal/llm` and `cmd/server`: trace content by destination. `test/tracereceiver` provides a generic OTLP receiver and a LangSmith-shaped receiver on loopback that record raw payloads. The tests use synthetic content and identity markers and check both receivers' wire bytes for every exporter combination, capture switch and destination list. They cover HTTP JSON and SSE with remote parents, graph-only traces, a stdio server process, invalid lists, concurrent export and shutdown, content-named resource and scope attributes, structured message values over the cap, queue saturation, stalled and failing receivers, bounded shutdown with an unfinished LangSmith group behind a stalled generic exporter, and the absence of files written during export. A view test confirms that a queued view does not keep its source span reachable. A denied receiver must receive no content marker, token, learner identifier or subject claim, and an approved receiver must receive exactly the documented attributes.
- `internal/service`: reasoning pipeline orchestration, duplicate elimination, unknown topic rejection, VARK style validation, learner history validation, exclusion of mastered prerequisites from study sequences, full graph prerequisite chain retention, removal of generated mastered items during validation, `_meta.items_skipped_mastered` accounting, per-topic progress callbacks, circuit breaker state transitions, and outbound resource link validation (HEAD with GET fallback on 405/501, redirect limits, shared deadlines, bounded concurrency, proxy/cookie exclusion, non-public dialer refusals, and `_meta.resources_unreachable`).
- `internal/idempotency`: in-memory bounded store, reservation lifecycle, response TTL expiration, capacity eviction of expired before oldest entries, and concurrent access safety.
- `internal/server` and `internal/api`: Fiber v3 routing, constant-time token verification, local and Redis-backed IP rate limiting, request ID propagation, structured access logging, panic recovery, error response formatting, query and body validation for learner history (contradictory topic history, mastery limits, repeated, comma-separated, and empty query parameters, and cognitive shadow states including `unassessed`), resource link check configuration wiring, idempotency replay, mismatch, and conflict contracts, Server-Sent Events streaming contracts (event sequence, JSON errors before streaming, upstream error events, and deadlines), and real TCP disconnect cancellation with permit release after the planner returns.
- `internal/mcpserver` verifies the same optional resource link policy on the stdio plan tool. This transport loads planner and link-check settings and bypasses HTTP rate limiting. See [MCP Mode Configuration](configuration.md#mcp-mode-configuration).

Run the service's planner panic isolation test directly with the race detector.

```sh
go test -race -run TestPlannerPanicFailsOnlyTheRequest ./internal/service
```

The test sends five plan requests whose planner panics. Each fails with `ErrPlannerPanic`, the breaker records five exclusions and zero failures, and an unrelated plan succeeds. `TestPlannerIgnoringContextStillTimesOut` exercises a different path. The caller gets a deadline error while the only permit is still occupied. The permit becomes available when the planner returns. Both cases are in [the reasoning service tests](../internal/service/reasoning_test.go).

Resource link tests use loopback servers for HTTP outcomes, redirects, and dial validation. Tests with synthetic time hold dials and socket cleanup behind release barriers. They also verify queue deadlines, late responses, per-request deduplication, and per-occurrence removal. The HTTP and MCP fixtures cover default policy wiring, injected policy, disabled checks, and empty resource lists. Run the focused race tests from the repository root.

```sh
go test -race -shuffle=on -count=20 -run '^(TestResourceLink|TestPlanToolUsesResourceLinkPolicy)' ./internal/service ./internal/server ./internal/mcpserver
```

The shared Redis budget test sends 24 concurrent requests across two replicas and requires exactly five HTTP 200 responses. Every other response must be HTTP 429. The parent test reports request and response-body errors and waits at most five seconds for results. It reserves up to one second for reporting and cleanup, capped at half the time remaining before the package deadline. If the wait expires, the parent collects any buffered results before reporting an incomplete batch.

```sh
go test -race -count=50 -run '^TestRedisBudgetIsAtomicAcrossReplicas$' ./internal/server
```

#### Goroutine leak detection

Unit test suites for `internal/service`, `internal/server`, and `internal/llm` enforce goroutine leak detection using `go.uber.org/goleak v1.3.0` inside `TestMain`, ensuring no unexpected background goroutines remain active after package test execution.

- In `internal/service`, `goleak.VerifyTestMain(m)` executes with no ignore options.
- In `internal/server` and `internal/llm`, `goleak.VerifyTestMain` configures four framework ignores to accommodate long-lived background goroutines from Fiber and fasthttp:
  - `goleak.IgnoreTopFunction("github.com/gofiber/fiber/v3/internal/memory.(*Storage).gc")`
  - `goleak.IgnoreTopFunction("github.com/gofiber/utils/v2.StartTimeStampUpdater.func1")`
  - `goleak.IgnoreAnyFunction("github.com/valyala/fasthttp.updateServerDate.func1")`
  - `goleak.IgnoreAnyFunction("github.com/valyala/fasthttp.(*workerPool).Start.func2")`

Fiber's in-memory storage collector and timestamp updater, along with fasthttp's date updater, maintain persistent process-wide background loops. In addition, `fasthttp.(*workerPool)` goroutines can sleep until `MaxIdleWorkerDuration`. These ignores cover these known framework goroutines while retaining checks for application leaks.

#### Synthetic time with synctest

Seven concurrency and timing tests in `internal/service/reasoning_test.go` execute inside `testing/synctest` bubbles using `synctest.Test`:
- `TestGlobalConcurrencyBound`
- `TestQueueTimeoutReturnsUnavailable`
- `TestCanceledQueueWaitPreservesCancellation`
- `TestPlannerIgnoringContextStillTimesOut`
- `TestConcurrentPlannerPanicsReleasePermits`
- `TestDeadlineAndUpstreamErrors`
- `TestOrderingDedupeAndHallucinationGuard`

Virtual time eliminates real wall-clock delays and timing jitter. `TestOrderingDedupeAndHallucinationGuard` executes without waiting on random jitter delays, and `TestDeadlineAndUpstreamErrors` asserts exactly 1 ms of virtual elapsed time without real clock waits.

Server, lifecycle, and real transport tests retain wall-clock execution: constructing a Fiber application inside a `synctest` bubble leaves process-wide framework loops blocked and causes bubble-exit deadlock.

### Native provider contract tests

The `internal/llm` contracts exercise the generated BAML client and native CFFI runtime against local Bedrock Converse, OpenAI Chat Completions, Anthropic Messages and Google AI GenerateContent fixtures. OpenAI, Ollama and openai-generic share the Chat Completions fixture. Every request uses a loopback endpoint and dummy credentials where required.

Run `make native-baml` to download and verify the host library, then execute contract tests with the verified native library environment:

```sh
BAML_LIBRARY_PATH="$PWD/bin/libbaml_cffi.dylib" \
BAML_LIBRARY_DISABLE_DOWNLOAD=true BAML_LOG=off \
go test -race -count=1 -run Adapter ./internal/llm
```

(Use `bin/libbaml_cffi.so` on Linux). The test setup isolates AWS configuration and credentials using empty temporary files (`AWS_CONFIG_FILE` and `AWS_SHARED_CREDENTIALS_FILE`), configures service-specific endpoints, and sets AWS environment variables with `t.Setenv`:
- `AWS_ENDPOINT_URL`: points to the local HTTP test server address.
- `AWS_REGION` and `AWS_DEFAULT_REGION`: `us-east-1`.
- `AWS_ACCESS_KEY_ID` and `AWS_SECRET_ACCESS_KEY`: `dummy`.
- `AWS_BEARER_TOKEN_BEDROCK`: unset for the fixture so the native client signs requests with the dummy access key.
- `AWS_SESSION_TOKEN` and `AWS_PROFILE`: empty strings.
- `AWS_EC2_METADATA_DISABLED`: `true` to disable metadata service lookups.
- `AWS_MAX_ATTEMPTS`: `1` in the provider matrix. The Bedrock retry contracts also check the three-attempt budget.
- `AWS_RETRY_MODE`: `standard`.

Tests execute serially because the BAML client reads process environment variables on each invocation. The matrix checks validated items, empty output, malformed envelopes and content, token-limit finish reasons, HTTP failures and connections closed without a response. It counts attempts and checks that cancellation before dispatch, including during adapter setup, prevents inference. The deadline case checks that the caller's deadline has expired when the call returns. Both return and disconnection must occur between the deadline and 250 ms after it.

The HTTP and MCP contracts check public error envelopes, circuit breaker exclusions and learner identifier omission from upstream requests. The unknown-status case verifies diagnostic omission from public errors and application spans with content capture enabled. A separate loopback receiver verifies that configured native export credentials cannot cause the adapter to send traces. The receiver also checks that a direct native call would export the diagnostic with those credentials.

### Swagger contract tests

Swagger response contract tests in `test/contract/contract_test.go` validate that runtime HTTP responses conform to the committed OpenAPI specification.

Execute the contract suite directly:

```sh
go test -race -count=1 ./test/contract
```

The suite is also included in `make test` and standard CI test runs via `./...`; no separate test harness or CI workflow is required.

The contract runner loads `docs/swagger.json`, converts Swagger 2.0 to OpenAPI 3.0 via `kin-openapi` (`openapi2conv.ToV3`), routes operations with `routers/legacy`, and executes response validation via `openapi3filter.ValidateResponse` with `IncludeResponseStatus: true`. In addition to schema validation, the suite validates response headers, failing if `X-Request-ID`, `Retry-After`, or any `X-RateLimit-*` header appears on an endpoint response where it is not declared in the specification.

Coverage includes:
- Probes: HTTP 200, 400 for malformed requests, 408 on the read deadline, 413 for oversized bodies, and 431 for oversized headers on `/health`, `/livez`, and `/readyz`.
- Adaptive plan (`/api/v1/adaptive-plan`): HTTP 200; 400 for malformed JSON and schema validation errors; 401, 408, 413, 415, 422, 429, 431; 500 route-handler panic recovery; 502 when upstream returns no usable items; 503 for upstream throttling, open circuit breaker, and queue saturation; and 504 on deadline expiration. Validates `mastered_topics`, `_meta.items_skipped_mastered`, and `_meta.resources_unreachable` response metadata.
- Cognitive graph (`/api/v1/tutor/student/:student_id/cognitive-graph`): HTTP 200; 400 for invalid student identifiers and target topics outside the resolved topic set; 401, 408, 413, 422, 429, 431, and 500. Validates `mastered` query parameter.
- Router path errors: HTTP 404 (unmatched routes), 405 (unsupported methods on registered routes), and 501 (methods outside router configuration, such as `PROPFIND`), asserting the standard `domain.ErrorResponse` envelope.

Transport execution:
- Standard scenarios execute in-process using Fiber's `app.Test`.
- Parser-level HTTP 400 (`bad_request`), 408 (`request_timeout`), 413 (`payload_too_large`), and 431 (`request_header_fields_too_large`) tests run against ephemeral TCP listeners because Fiber masks low-level request parsing errors in `app.Test`. Every operation is tested with an oversized body and headers and with the configured read timeout lowered to 200 ms. Slow-client cases send incomplete requests through a raw TCP connection and read the response with `http.ReadResponse`; malformed requests exercise all three probes. Listeners bind `127.0.0.1:0` and shut down explicitly, with no fixed ports or sleeps.
- HTTP 500 contract cases exercise recovery in route handlers. The reasoning service recovers planner panics inside the goroutine that executes the call. `TestPlannerPanicReturnsInternalError` verifies the JSON route's HTTP 500 `internal_error` and a successful subsequent request. Panic recovery tests also check request correlation, redaction in logs, traces and process output, and planner permit release during concurrent failures and cancellation. A native library initialization failure aborts the process before `main`. See [Native Library Failures](operations.md#native-library-failures).

### HTTP connection tests

`make test` also runs the HTTP connection tests in `internal/server`. They use real loopback sockets and a local planner whose completion the tests control. Each scenario runs in a subprocess so the listener's background workers exit with its fixtures. Independent subprocesses run concurrently up to Go's `-parallel` limit. Subtests that share fixtures inside a subprocess run serially.

Startup waits for listener readiness, server exit, or cancellation. The parent joins the subprocess under a 30-second deadline and reports its output and any failure. Run the tests with verbose output to see cancellation and permit reuse measured separately. Use `-parallel=1` to run one subprocess at a time.

```sh
go test -race -count=1 -v ./internal/server -run '^(TestWire.*|TestPromptBudgetRejectsBeforeHTTPDispatch)$'
```

The HTTP/1.1 tests check parser errors, request IDs, quota, replay on the same connection, stream flushing through a full-duplex reverse proxy, and graceful drain. Incomplete-header checks use a dedicated listener with a short read deadline. Authorization checks use the normal deadline and include an idle client before the request is sent. The proxy holds a stream data write until a second connection receives its response. The SSE checks accept keepalive frames between data events and require a single terminal error when a required topic returns no items. Successful plans are compared after validating and removing `_meta.llm_latency_ms` and `_meta.total_latency_ms`. The checks validate the format or range of the generated `X-Request-ID`, `Date`, and `X-RateLimit-Reset` values. Replayed response bodies must match the original bytes exactly.

The Fiber tests confirm JSON work continues until its effective deadline after a close and SSE detects failed writes. The `net-http` tests check cancellation of a queued request, release of a Redis reservation after HTTP/1 close, and HTTP/2 stream resets over cleartext and TLS. A sibling stream on the same connection must return a valid plan. A planner held after cancellation continues occupying its permit until it returns. Both listeners run the shared response, drain, first-event flush, heartbeat and slow-reader checks. Pre-handler rejection tests pin each listener's parser behavior.

HTTP/1 fixtures also close and half-close connections with a request waiting behind a running plan. The half-close fixture reads the canceled plan response and then the following response. Timeout fixtures release acceptance after sending the partial request and timestamp the first response byte or EOF before the test driver resumes parsing. Queue cancellation closes the socket from the queue-entry observation, and the Redis retry fixture uses a separate planner permit while the canceled call is still held. Rejection checks compare quota, access logs and the response envelope with both in-memory and Redis storage on the JSON and SSE routes. The cases include prohibited trailer declarations, malformed or oversized trailer blocks, and forbidden fields received after the body. The declaration fixture withholds the body and expects a final 400 as its first response to `Expect: 100-continue`.

To compare successful JSON latency over loopback, run the benchmarks at fixed concurrency on the same machine. The immediate planner uses 100 warmup requests per client on each listener. The 500 ms planner uses two. Both benchmarks interleave batches, alternate which listener goes first, and report client-observed p95 latency for the same one-topic request.

```sh
go test -run '^$' -bench '^BenchmarkWirePlanLatency$' -benchtime=20000x -cpu=4,8 -count=7 ./internal/server
go test -run '^$' -bench '^BenchmarkWirePlanLatency500ms$' -benchtime=160x -cpu=4,8 -count=3 ./internal/server
```

### Browser end-to-end tests

Browser tests verify the Swagger UI interface using a real headless browser instance:

```sh
make test-e2e
```

The browser suite is located in `test/e2e/swagger_test.go` and guarded by the `//go:build e2e` build tag.

Execution flow:
1. Starts the HTTP server on a random local port (`127.0.0.1:0`) with an in-memory graph and a deterministic mock planner.
2. Launches headless Chrome or Chromium through Rod. If Chrome is in a non-standard location, set `ROD_BROWSER_BIN=/path/to/chrome`.
3. Starts recording Content-Security-Policy violations, then navigates to `http://127.0.0.1:<port>/swagger/index.html`.
3a. Asserts that the Google Fonts stylesheet is blocked (`style-src-elem`) and that the enforced policy contains `base-uri 'none'` and `form-action 'self'`.
4. Interacts with the Swagger UI DOM:
   - Expands `GET /health`, `GET /livez`, and `GET /readyz`, clicks **Try it out**, executes each request, and verifies HTTP 200 with `{"status":"ok"}`.
   - Expands `POST /api/v1/adaptive-plan`, executes without credentials, and verifies HTTP 401 Unauthorized.
   - Opens the **Authorize** modal, enters the configured service token for the `InternalToken` (`X-Internal-Token`) scheme, and applies authorization.
   - Re-executes `POST /api/v1/adaptive-plan` with topics, asserting HTTP 200 and verifying expected topics in the response payload.
   - Expands `POST /api/v1/adaptive-plan/stream`, executes the request, and verifies interactive streaming execution and received events.
   - Expands `GET /api/v1/tutor/student/{student_id}/cognitive-graph`, provides student ID and topic parameters, executes the request, and verifies HTTP 200 with node and edge data.

CI requires runner-provided `google-chrome`, prints its version, and exports its path through `ROD_BROWSER_BIN`; missing Chrome emits a workflow error and fails without downloading a browser. Local browser discovery remains unchanged.

Optional `E2E_ARTIFACTS_DIR` has no default: when unset no files are saved; when set, a failed browser test saves `page.png` and `page.html` there before closing the page and browser. The directory is created with 0750 permissions and files with 0600.

### Remote MCP tests

The remote endpoint has three layers of tests, all offline. `internal/mcpserver` tests the handler with a recording gate: authentication before the body, header checks before authorization, scope and tool allow-lists, the origin policy at the listener and SDK layers, request deadlines, bounded body reads and drain. `internal/server` starts real TLS listeners with a local HTTPS issuer, Miniredis and a synthetic provider, then exercises them with raw requests and the official Go SDK client. The SDK client finds the issuer through the challenge and resource metadata and requests a token for the exact resource. Cases cover wrong audiences, key rotation, scopes, `Origin` and `Host`, unsupported protocol versions, quota shared across two instances and with the HTTP API, graph tools beside a waiting model call, isolated cancellation, stalled output, shutdown and log privacy. `cmd/server` runs the real command to check that bad settings fail before binding and that the ordinary commands open no MCP port.

```sh
go test -race -count=1 ./internal/mcpserver ./internal/server ./cmd/server ./test/mcpfixture/...
```

`test/mcpfixture` supplies the issuer, Redis and tokens to `make container-smoke`, which runs `mcp-http` in the image over TLS. The smoke test trusts the fixture certificate through `SSL_CERT_FILE`, which Go honors on Linux.

### Container smoke test

The container smoke test script `scripts/container-smoke.sh` exercises the runtime container image against a local stubbed Bedrock endpoint:

```sh
make docker-build container-smoke
```

To test an existing container image, pass the `IMAGE` variable:

```sh
make container-smoke IMAGE=axiom-ci
```

Pass `BAML_DIAGNOSTIC=1` to both `docker-build` and `container-smoke` to build and test the image with the standalone diagnostic. This selects the Dockerfile's `runtime-with-baml-check` target. The smoke test runs the diagnostic with the bundled library and a missing path in a read-only container without network access.

For an image built with the `runtime-inventory` target, run `make container-smoke RELEASE_NATIVE_INVENTORY=true`. In this mode the smoke test requires `/app/baml-native.cdx.json` to be a regular file with mode `0644`.

For both image variants, the smoke test checks that the server entrypoint is the container's main process, that `/app` contains the expected files and modes, and that the `mcp` argument produces a newline-delimited JSON-RPC response on stdout. The native service checks perform the following steps.
1. Compiles the local fake Bedrock command `test/fakebedrock/cmd/fakebedrock`.
2. Starts a local HTTP stub in `ok` response mode on an ephemeral port, serving Amazon Bedrock Converse routes.
3. Launches the runtime container image with `--read-only`, `--tmpfs /tmp`, host-gateway routing (`--add-host host.docker.internal:host-gateway`), an ephemeral published port mapped to 8080, and configured dummy AWS credentials pointing `AWS_ENDPOINT_URL` to the local stub.
4. Waits for the container health status to report `healthy`.
5. Confirms that the configured user is `65532:65532`, that every running container process (including any overlapping healthcheck probe) has UID 65532, requiring at least one process, that the root filesystem is read-only, and that `/tmp` is a tmpfs mount.
6. Sends `GET /health` and asserts HTTP 200.
7. Sends an unauthenticated `POST /api/v1/adaptive-plan` and asserts HTTP 401 Unauthorized.
8. Sends an authenticated `POST /api/v1/adaptive-plan` request with valid learner input and asserts HTTP 200 with generated plan items.
9. Stops the container with `docker stop --time 30`, verifies a clean exit code 0, and asserts that container logs are exclusively valid JSON objects containing no sensitive learner identifiers (`student-42`) and no raw native `[BAML` records.
10. Starts the stub in `throttle` mode, launches a fresh container, and sends an authenticated plan request to assert HTTP 503 `service_unavailable` with header `Retry-After: 5`.
11. Stops the container and verifies clean shutdown and structured JSON log privacy.
12. Starts the container configured with `GRAPH_FILE=/usr/share/axiom-engine/graphs/computer-science.json`, confirms that it serves 130 topics (including `SQL` and `TCP`), generates a plan, stops the container, and verifies clean shutdown and private JSON logs.
13. Checks that the image exposes only port 8080. Compiles `test/mcpfixture/cmd/mcpfixture`, which serves a local HTTPS issuer, Miniredis and synthetic tokens. Starts the image as `mcp-http` on a temporary container network with a fixed address, the fixture certificate trusted through `SSL_CERT_FILE`, a tenant quota of three and no health check. Confirms the resource metadata, the 401 challenge, rejection of an API-audience token, tool discovery, rejection of a foreign `Origin` and of a token without the needed scope, a plan and two graph calls, an HTTP 429 with `Retry-After` for the fourth tool call, a clean `docker stop` exit, and logs that hold no token, tenant or caller values.

All temporary files, fixture processes, and test containers are cleaned up on completion or failure.

Every failed check stops the script with `container smoke: <reason>`. `make container-smoke-test IMAGE=<image>` builds two derived images, one running as root and one killed on stop, and checks that the smoke test rejects them with `container smoke: configured user is 0:0` and `container smoke: stop exit code is 137`. The derived images are removed afterwards. Both scripts need Go, Docker with `host-gateway` support and user-defined networks, curl and Python 3.

### Release archives

Release archive targets build, package, and test standalone distribution archives containing `axiom-server-launch`, `axiom-server`, the pinned native BAML CFFI library, `LICENSE`, and `README.md`.

- `make release-archive` builds the service, verifies the native library, and creates a deterministic `.tar.gz` archive. GNU tar is required (`brew install gnu-tar` on macOS).
- `make release-archive-smoke` clears inherited internal tokens and `BAML_LOG`, starts the launcher, checks `/livez` with `./axiom-server-launch healthcheck`, and verifies exit status 0 on `SIGTERM`.
- `make release-archive-test` checks the default members and modes, repeatable packaging, and the bundled offline setup. It builds the opt-in archive and verifies that it adds the diagnostic with mode `0755`. The diagnostic verifies the bundled library and reports a digest mismatch for a one-byte change. It verifies the optional native inventory against the archive digest, shipped library, and pinned CycloneDX schema. The suite exercises launch from an installation path with spaces, native log privacy on successful and failed calls, rejected logging levels, stdio framing, and argument and signal forwarding. It also checks invalid versions, non-numeric timestamps, and missing native libraries.
- `CGO_ENABLED=0 go test ./cmd/axiom-baml-check` runs the diagnostic unit suite with fixtures for each release platform.

Packaging settings:
- `BAML_DIAGNOSTIC` defaults to `0`. Set it to `1` when building the service, archive, or image to build `axiom-baml-check` with CGO disabled and include it in the selected package. The option is used only during build and testing.
- `RELEASE_VERSION`: archive version string (default: `dev`).
- `RELEASE_DIR`: destination directory for archives (default: `$(BIN_DIR)/release`).
- `SOURCE_DATE_EPOCH`: archive entry timestamp (defaults to HEAD commit timestamp via `git log -1 --format=%ct`).
- `RELEASE_NATIVE_INVENTORY=true` adds the native library inventory to the archive. Omit the setting to build the standard five-file archive.

These variables control packaging only and introduce no new service runtime configuration.

Optional test settings:
- `RELEASE_TEST_DIR`: scratch directory for archive tests (defaults to `TMPDIR` or `/tmp`).
- `RELEASE_SMOKE_PORT`: local port for smoke probe (default: `8080`).

In CI, manual dispatch (`workflow_dispatch`) can execute a dry run against any non-tag ref. Dry runs name archives as `dev-<12-character commit>`, build and smoke-test all three platforms, and produce checksums without signing or publishing release assets. Select `native_inventory` to build and verify inventories in the three archives and both exported OCI images. Workflow artifacts are retained for one day.

### Fuzz and property tests

Go native fuzz targets in `internal/graph`, `internal/config`, `internal/api`, and `internal/service` test parser robustness, canonicalization, and output policy constraints against random and mutated inputs without requiring the native BAML library.

Run all five fuzz targets sequentially:

```sh
make fuzz
```

The `FUZZTIME` variable sets the fuzzing duration per target (default: `30s`):

```sh
make fuzz FUZZTIME=1m
```

Individual targets can be executed using `go test`:

```sh
go test ./internal/graph -run='^$' -fuzz='^FuzzDecode$' -fuzztime=30s
```

Fuzz targets include:
- `FuzzDecode` (`internal/graph/loader_fuzz_test.go`): decodes JSON graph definitions seeded with `seed.json`, invalid node names, cyclic graphs, and canonical collisions. Asserts that any accepted graph satisfies node naming constraints (at most 128 Unicode runes, no commas, no `Cc` or `Cf` characters, and no U+FFFD), canonical keys are unique, prerequisite graphs are acyclic, and prerequisite chains contain no self-references or duplicates.
- `FuzzCanonical` (`internal/graph/loader_fuzz_test.go`): verifies that name canonicalization is idempotent (`Canonical(Canonical(s)) == Canonical(s)`).
- `FuzzLoad` (`internal/config/config_fuzz_test.go`): mutates configuration keys and values through an environment lookup provider. Asserts that accepted configurations preserve timeout invariants (`0 < LLMQueueTimeout < LLMTimeout <= RequestTimeout`, `ShutdownTimeout >= 11s`, and `WriteTimeout == RequestTimeout + 10s`).
- `FuzzStrictJSON` (`internal/api/decode_fuzz_test.go`): tests strict JSON decoding against arbitrary request bodies. Asserts that decoding never panics, error messages remain bounded within 1024 bytes, and accepted request payloads round-trip through JSON marshaling and decoding unchanged.
- `FuzzOutputPolicy` (`internal/service/output_fuzz_test.go`) checks resource URLs, types, and counts in both display policies. It verifies valid UTF-8, the 200- and 1,000-code-point bounds, whitespace, and control removal. The opt-in policy also checks joiner contexts and whole-grapheme truncation.

The scheduled security workflow runs each target in its own job; see [`security-scan.yml`](#security-scanyml).

Seed corpus files in package `testdata/fuzz/` directories run as standard unit tests during `go test`. When a crasher is discovered, its reproduction corpus entry is preserved under the matching package `testdata/fuzz/<TargetName>/` directory alongside the fix.

Run `./scripts/check-display-text-bench.sh` to compare both policies on 64 KiB and 128 KiB inputs. The fixtures cover a combining run, repeated joined emoji, and a stream of filtered controls. The check requires stable allocations across both input sizes, at most 16 KiB allocated per call, and at most 2.5× the median runtime when input doubles. Run it on an otherwise idle machine.

#### Property tests

Property-based tests using `pgregory.net/rapid v1.3.0` generate randomized inputs to verify invariants across graph traversals and reasoning pipeline transformations. Each property test runs 100 iterations by default on every `go test` invocation:
- `TestPrerequisiteOrderProperty` (`internal/graph/memory_property_test.go`): generates randomized directed acyclic graphs and asserts that prerequisite chains returned by `GetPrerequisiteChain` follow a strict topological order (deepest prerequisites first) with no duplicates.
- `TestLocalSubgraphDistanceProperty` (`internal/graph/memory_property_test.go`): verifies `GetLocalSubgraph` against an independent undirected shortest-path matrix. Breadth-first traversal at depth $d$ includes all edges incident to nodes within distance $d$ of any seed, meaning an edge's opposite endpoint may reach distance $d+1$ (including at depth 0).
- `TestMergeDeduplicateProperty` (`internal/service/pipeline_property_test.go`): asserts that plan deduplication in `mergeAndDeduplicate` is idempotent and preserves the first occurrence of each canonical topic across candidate plans.
- `TestValidateGraphOrderProperty` (`internal/service/pipeline_property_test.go`): generates linear prerequisite chains and asserts that `validateAgainstGraph` retains only items within the requested topic prerequisite closure, orders retained items strictly by prerequisite rank, assigns sequential priorities starting at 1, and regenerates complete prerequisite chains.

## Static analysis and checks

### Lint

Linting checks code quality and formatting against rules defined in [.golangci.yml](../.golangci.yml):

```sh
make lint
```

The `make lint` target executes `go vet ./...` and `go vet -tags e2e ./...`, runs `golangci-lint`, and validates GitHub Actions workflow syntax, expressions, and shell steps with the tools-module-pinned `actionlint` (`go tool -modfile=tools/go.mod actionlint`). Invalid workflow expressions or syntax errors fail the existing `Lint` required check. Enabled linters include `govet`, `errcheck`, `staticcheck`, `unused`, `ineffassign`, `bodyclose`, `noctx`, `gosec`, `revive`, `gocritic`, `misspell`, `errorlint`, `contextcheck`, `nilerr`, `prealloc`, `copyloopvar`, and `usestdlibvars`. `make lint` stops early when `shellcheck` is not on PATH.

To automatically format source files:

```sh
make fmt
```

### Vulnerability scan

Reachable vulnerabilities in dependencies are checked with `govulncheck`:

```sh
make vuln
```

### Cleanliness and generation verification

CI verifies that committed generated files and module dependencies are completely up to date:

```sh
make tidy-check
make generate-check
make toolchain-check
```

`tidy-check` runs `go mod tidy` and `go -C tools mod tidy`, asserting no changes to `go.mod`, `go.sum`, `tools/go.mod`, or `tools/go.sum`. `generate-check` regenerates BAML and Swagger artifacts and asserts no modified or untracked files remain. `toolchain-check` prints seven Go version sites and fails if any is absent or differs from the root `go.mod` directive.

## Continuous integration jobs

GitHub Actions workflows are defined in `.github/workflows/`.

### `ci.yml`

Runs on push to `main` and on pull requests:
- **`lint`**: runs `make lint` and `make diagrams-check`.
- **`test`**: runs `make cover` with data race detection and `-count=1`, so no earlier test result is reused, and uploads `coverage.out` as a workflow artifact.
- **`generated`**: runs `make tools-baml generate-check tidy-check toolchain-check` to enforce that generated code matches definitions and verify Go version consistency across modules, the container image, and documentation.
- **`vulnerabilities`**: runs `make vuln` to verify zero reachable vulnerability findings.
- **`image`**: builds and loads runtime image `axiom-ci` through pinned `docker/setup-buildx-action` and `docker/build-push-action`, then executes `make container-smoke container-smoke-test IMAGE=axiom-ci`. The job does not build the service on the host first: Docker compiles `./cmd/server` for the image, and the required `Analyze Go` job runs `make build` on every pull request and push to `main`. Go stays set up because the smoke script builds its Bedrock fixture with the host toolchain. Layer caching uses GitHub Actions cache with scope `ci-runtime`: pull requests read the cache, while pushes to `main` export cache layers with `mode=max`. Provenance and SBOM generation are disabled for this temporary image. Root Markdown files, `scripts`, and `tools` are excluded from the Docker build context in `.dockerignore`, enabling layer reuse for changes outside the image context. Code changes still compile cold because BuildKit cache mounts are not exported to GitHub Actions cache. Native library downloads remain uncached as their measured preparation overhead is 1 s.
- **`browser`**: verifies preinstalled `google-chrome`, exports its path through `ROD_BROWSER_BIN`, and runs `make test-e2e` with `E2E_ARTIFACTS_DIR=${{ runner.temp }}/browser-artifacts`. On test failure, uploads `browser-failure` from `${{ runner.temp }}/browser-artifacts`, warns if no files exist, and retains artifacts for 14 days. This job backs the required check named "Test API docs in browser".

#### Go caches

The jobs turn off the automatic `actions/setup-go` cache and restore and save caches in explicit steps. `scripts/ci-go-cache.sh` derives the keys; run it from the repository root after Go is set up to print them. Every key names the runner operating system, architecture and image (`ImageOS`), the resolved Go version and a digest of `go.mod`, `go.sum`, `tools/go.mod` and `tools/go.sum`. The build caches also name the C compiler version and the BAML native library version and checksums pinned in the `Dockerfile`, because CGO packages compile against them.

| Cache | Key starts with | Restored by | Saved by | Holds |
| --- | --- | --- | --- | --- |
| Modules | `go-modules-v1-` | all six jobs | `lint` | the Go module cache |
| Race and coverage build | `go-build-v1-test-` | `test` | `test` | the Go build cache |
| Vet and lint build | `go-build-v1-lint-` | `lint` | `lint` | the Go build cache and the golangci-lint analysis cache, kept in `$RUNNER_TEMP/golangci-lint` through `GOLANGCI_LINT_CACHE` |

- **Who writes.** Every run restores. Only a push to `refs/heads/main` whose job succeeded saves, and only when the exact key was not found. Pull requests, including those from forks, never write these caches, and a job that fails saves nothing. GitHub caches are immutable, so a new key means a new entry. A pull request can read entries saved on `main` ([cache scope rules](https://docs.github.com/en/actions/reference/workflows-and-actions/dependency-caching)).
- **Cold and evicted caches.** A miss only makes the job slower. No step depends on a cache hit, every check runs, and the cached data is limited to public module sources, compiled Go packages and lint analysis results. Nothing from the workspace, `bin/` or any credential is cached.
- **Modules.** The six jobs share one entry, and `lint` writes it because it downloads the most modules. It restores its exact key only. Go never prunes the module cache, so falling back to an older entry would carry every outdated version into the next one. A dependency update therefore downloads once and saves a fresh entry from `main`. The key also names the `golangci-lint` version in the `Makefile`, which `lint` downloads through `go run`.
- **Build caches.** The race and coverage build, the vet build and the lint build are different compiler inputs, so `test` and `lint` keep separate entries and their prefixes never match each other. The key ends with the ISO week, so the first push to `main` in a new week saves a fresh entry that picks up changes since the last one. Until then a restore falls back first to the same manifests and then to any manifests with the same toolchain and job variant: runner, Go version, compiler, native library pins and, for `lint`, the `golangci-lint` version and `.golangci.yml`. Go drops build entries it has not used for five days, so a restored entry does not grow without bound.
- **Resetting.** Raise `generation` in `scripts/ci-go-cache.sh` to start every cache over, for example after a corrupt save.

`go test ./test/ci` checks this policy and the key script: the guard on saves, separate keys per input, the job commands and required check names, and the removed host build. It runs in `make test`.

### `codeql.yml`

Runs on push to `main`, pull requests, and a weekly schedule (`31 7 * * 1`):
- **`analyze`**: sets up CodeQL for Go (pinned in `.github/workflows/codeql.yml`), builds the binary via `make build`, and executes static security analysis.

### `dependency-review.yml`

Runs on pull requests:
- Scans proposed dependency changes for known security advisories using `actions/dependency-review-action` (pinned in `.github/workflows/dependency-review.yml`).

### `pr-title.yml`

Runs on pull request lifecycle events:
- Validates that pull request titles adhere to Conventional Commits format using `amannn/action-semantic-pull-request` (pinned in `.github/workflows/pr-title.yml`).
- Allowed types (`build`, `ci`, `docs`, `feat`, `fix`, `perf`, `refactor`, `test`, `chore`, `revert`) and the prohibition on uppercase-leading subjects apply to every PR. The 72-character PR-title limit applies to every author except `dependabot[bot]` of type `Bot`; only the separate length step skips for that author. The required `Validate PR title` job continues to execute semantic validation for all PRs.

This workflow uses `pull_request`, so GitHub reads its definition from the pull request's merge commit. GitHub does not start `pull_request_target` workflows in public repositories by default. After changing the title policy, refresh existing Dependabot PRs with `@dependabot rebase`. When squash-merging a Dependabot PR, supply a Conventional Commit title of at most 72 characters and a body without trailers.

### `release.yml`

Runs on a pushed `v*` tag and on manual dispatch (`workflow_dispatch`, input `dry_run`, default `true`). Enable `native_inventory` on a manual run or set the repository variable `RELEASE_NATIVE_INVENTORY` to `true` for pushed tags. With the option enabled, the workflow verifies the CycloneDX inventory and pinned native bytes in each checksummed archive and selects the `runtime-inventory` image target. Dry runs verify the image directly from the OCI export. Publishing jobs fetch the image from the registry by its pushed digest. The merge job waits for every archive to pass verification. It then checks the staged index digest and its platform manifests before moving the release tags and passes that digest to the signing and attestation jobs.

- **`verify`**: validates that publishing runs use a `v*` tag whose commit is on `main` and runs `make lint test` in every mode. Publishing and inventory-enabled dry runs also build and smoke-test the default amd64 image here.
- **`archives`**: builds and smoke-tests native release archives on `ubuntu-24.04` (`linux/amd64`), `ubuntu-24.04-arm` (`linux/arm64`), and `macos-15` (`darwin/arm64`). It runs `release-archive-runtime-test` by default and `release-archive-test` when the inventory is enabled.
- **`checksums`**: verifies and hashes all three archives into `checksums.txt` and validates SHA-256 digests.
- **`dry-run`** (when not publishing): explicitly installs Docker CE `v29.9.2` and builds the runtime image natively on `ubuntu-latest` (amd64) and `ubuntu-24.04-arm` (arm64). Each build loads the image into a containerd image store for `make container-smoke` and exports an OCI archive with SBOM and provenance. With inventories disabled, the amd64 job uses `make docker-build-release`, which runs the `docker-build` recipe with both exports, and smoke-tests the default image once. Archive artifacts and checksums are retained for one day. Nothing is pushed or signed.
- **`build`** (publishing): explicitly installs Docker CE `v29.9.2`, builds and loads each native image, runs `make container-smoke`, logs in, pushes it as `ghcr.io/victoroide/axiom-engine:<commit SHA>-<arch>`, checks that the pushed digest equals the built one, and uploads the digest as an artifact.
- **`merge`**, **`attest`**, **`sign`**, **`release`**: once `checksums` has passed, combine both digests into one index tagged `<tag>`, `<version>`, `<major>.<minor>` and `latest`, attest and keylessly sign that index digest, then create the GitHub release. Publishing jobs run in the `release` environment.
- **`publish-archives`** (publishing): signs `checksums.txt` keylessly with Cosign (`checksums.txt.sigstore.json`) and uploads archives, checksums, and signature bundle to the release.
- **`provenance`** (publishing): generates SLSA build provenance for the archives using `actions/attest-build-provenance` from `checksums.txt`, and attaches the Sigstore bundle (`axiom-engine_<version>.sigstore.json`) and extracted DSSE envelope (`axiom-engine_<version>.intoto.jsonl`).

### `scorecard.yml`

Runs on push to `main`, weekly schedule (`43 7 * * 1` / Monday 07:43 UTC), and manual dispatch (`workflow_dispatch`):
- **`scorecard`**: runs `ossf/scorecard-action` (pinned in `.github/workflows/scorecard.yml`) on `ubuntu-latest` with `persist-credentials: false` to analyze repository security posture. Publishes results publicly and uploads `scorecard.sarif` under code-scanning category `scorecard` via `github/codeql-action/upload-sarif`. Workflow-level permission is `contents: read`; the job requires `contents: read`, `security-events: write`, and `id-token: write`. This workflow does not trigger on pull requests and is not a required check. Classic branch-protection triggers are omitted because the repository uses rulesets. While `workflow_dispatch` is available for initial manual checks (experimental upstream), push to `main` and weekly schedule are the publishing paths.

### `security-scan.yml`

Triggers daily on a schedule (`17 6 * * *` / 06:17 UTC) and on manual dispatch (`workflow_dispatch`) with top-level `contents: read` permissions. Vulnerability scanning jobs request `security-events: write` to upload SARIF results:
- **`fuzz`** runs one matrix job per fuzz target (`fail-fast: false`), each on its own runner with `contents: read` permissions and a 30-minute timeout. Each job runs `go test <package> -run='^$' -fuzz='^<target>$' -fuzztime=4m`. Go's four-minute fuzz budget includes worker startup, seed corpus replay and mutation. The five jobs run in parallel.

  | Package | Target | Crasher artifact |
  | --- | --- | --- |
  | `./internal/graph` | `FuzzDecode` | `fuzz-crashers-FuzzDecode` |
  | `./internal/graph` | `FuzzCanonical` | `fuzz-crashers-FuzzCanonical` |
  | `./internal/config` | `FuzzLoad` | `fuzz-crashers-FuzzLoad` |
  | `./internal/api` | `FuzzStrictJSON` | `fuzz-crashers-FuzzStrictJSON` |
  | `./internal/service` | `FuzzOutputPolicy` | `fuzz-crashers-FuzzOutputPolicy` |

  A failing target does not cancel the others, and the workflow fails when any target does. On failure, the job uploads `<package>/testdata/fuzz/<target>/` as the artifact named above and keeps it for 30 days. The artifact holds the corpus entries of that one target, including any checked-in seeds in the directory; copy a reproducer back into the same directory to rerun it with `go test`. The matrix must list the same commands as `make -n fuzz`; `go test ./test/workflows` fails when it drifts, and also checks the job's permissions, checkout and action pins, and that a failing fuzz command leaves its reproducer under the uploaded path. The local `make fuzz` target still runs the five targets in sequence. This job runs only on scheduled and manual workflow dispatches and is not a required pull-request check.
- **`dependencies`**: sets up Go and runs `make vuln VULN_FLAGS="-show verbose"`, which lists module advisories and fails on reachable vulnerabilities. It then generates SARIF with `make --silent vuln VULN_FLAGS="-format sarif"` (this step always exits 0) and uploads it under the `go-dependencies` category, also when the text scan fails.
- **`tools`**: sets up Go from `tools/go.mod` and runs `go -C tools tool govulncheck -scan package -show verbose tool ./...`, which fails when a pinned tool or tools package imports a vulnerable package and lists module advisories. It then uploads SARIF under the `go-tools` category with findings attributed to `tools/go.mod`, also after a failure.
- **`image`**: builds the `runtime` container target, scans it for fixable high and critical vulnerabilities with Anchore Grype (`anchore/scan-action`), and uploads SARIF under the `runtime-image` category even when the severity threshold fails.
