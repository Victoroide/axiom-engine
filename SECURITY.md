# Security policy

## Supported versions

Security fixes are maintained on the `main` branch and the latest release tag. Older commits and unmerged forks are not supported.

## Reporting a vulnerability

Use GitHub private vulnerability reporting: [report a vulnerability](https://github.com/Victoroide/axiom-engine/security/advisories/new), or open the repository's **Security** tab and select **Report a vulnerability**.

If private vulnerability reporting is unavailable, use the contact details on Victoroide's GitHub profile to arrange a private report. Do not report vulnerabilities through public issues, pull requests, or public discussions.

When submitting a report, include:
- Affected commit SHA or release tag.
- Detailed steps to reproduce the issue, including request payloads.
- Expected behavior and actual observed behavior.
- Assessment of potential security impact.
- Proposed remediation or patch, if available.

Use synthetic identifiers and test data. Redact credentials, API keys, AWS secret keys, and internal service tokens. Do not execute security testing against production deployments or infrastructure you do not own.

## Response targets

Victoroide aims to meet the following response targets:
- **Acknowledgement**: Within three business days.
- **Initial assessment**: Within seven business days.
- **Remediation plan**: Within 30 days of confirmation.

Remediation timing depends on severity and operational considerations. Critical issues may receive interim mitigations before a full release. Coordinate public disclosure timing after a fix or mitigation has been published.

## Scope notes and boundaries

### Service token authentication

- Every `/api/v1` route requires authentication by default. These routes bypass token authentication: `/livez`, `/readyz`, `/health`, `/swagger/*` (when `SWAGGER_ENABLED=true`, the default) and `/metrics` (when `METRICS_ENABLED=true`).
- In shared mode, callers use `X-Internal-Token` or `Authorization: Bearer <token>`. The server compares the credential's SHA-256 digest against every configured shared token in constant time, including the optional previous token.
- In verified mode, the server accepts a single Bearer credential. It checks the signature, access-token type, issuer, resource audience, time claims and configured identity claims against operator configuration. With `AXIOM_AUTH_ALLOW_UNTYPED_TOKENS=true` it also accepts tokens that do not say they are access tokens, which puts [duties on the issuer](docs/configuration.md#tokens-without-a-type). It checks the required route scope before IP limiting or replay. Without an unexpired key set that has a usable key, it accepts no token and returns HTTP 503. [Verified mode](docs/api.md#verified-mode)
- The HTTP server validates its mode and credentials before binding:
  - Shared mode requires a current token.
  - Verified mode requires valid issuer settings and empty shared-token settings.
  - To disable authentication, set `AXIOM_AUTH_DISABLED=true` and leave the mode and all credential settings unset. [Configuration reference](docs/configuration.md#verified-http-authentication)

### Deployment requirements

- Keep authentication enabled for exposed deployments.
  - Shared mode: provision a high-entropy secret with `openssl rand -hex 32`.
  - Verified mode: provision issuer-signed access tokens with the API resource audience and the scopes each client needs.
- Docker Compose runs the container with a read-only filesystem, all capabilities dropped, `no-new-privileges` enabled and the HTTP port published only on loopback (`127.0.0.1:8080:8080`) by default.

### Deployment assumptions

- **Authorization boundary**: Shared credentials grant the same access to all holders. Verified mode uses signed tenant and caller claims to isolate replay and exact scopes to authorize operations. The calling platform decides which learners a caller may act for.
- **Network protection**: Requests rejected for credentials or scopes consume no application rate-limit budget. Production deployments must enforce edge firewall filtering, gateway rate limiting or other network-level DDoS mitigation.
- **Trusted operator inputs**: The knowledge graph specified by `GRAPH_FILE` is trusted operator input. Topic identifiers are constrained to bounded, printable, addressable strings, but graph relation text directly populates LLM prompt context. [Approved links](docs/knowledge-graph.md#approved-links) in the file are trusted too: the service checks their form, not where they lead. So are [approved explanations](docs/knowledge-graph.md#approved-explanations): learners and assistants get them unchanged, so read the texts of a file that somebody else wrote. Operators must verify graph file integrity and control access to configuration assets.

### Input validation and prompt injection defenses

The rules for each parameter are in the [API reference](docs/api.md#validation-rules). The security-relevant ones:
- Topics supplied to `POST /api/v1/adaptive-plan` (`failed_topics`), `POST /api/v1/topics/next` and `POST /api/v1/topics/order` (`mastered_topics` and `target_topics`), `POST /api/v1/topics/check` (`failed_topics` and `mastered_topics`) and `GET /api/v1/tutor/student/{student_id}/cognitive-graph` (`topics` and optional `target_topic`) are trimmed, non-empty and deduplicated in order.
- The `failed_topics` list of a plan and the `topics` list must contain at least 1 topic and at most `MAX_FAILED_TOPICS` unique topics. Empty or excess lists return HTTP 400 `validation_error`.
- `POST /api/v1/topics/next` accepts absent, `null` and empty `mastered_topics` and `target_topics`, and rejects a list of only blank entries with HTTP 400 `validation_error`. It allows at most `MAX_MASTERED_TOPICS` unique mastered topics and `MAX_FAILED_TOPICS` unique target topics. Longer lists return HTTP 400 `validation_error`.
- `POST /api/v1/topics/order` has the same optional `mastered_topics`. It requires at least 1 topic in `target_topics` and allows at most the larger of `MAX_FAILED_TOPICS` and `MAX_MASTERED_TOPICS` unique ones. `POST /api/v1/topics/check` has the same rules for its `failed_topics` and `mastered_topics`, and rejects a topic in both lists with HTTP 400 `validation_error`.
- Topics are validated against the node taxonomy of the loaded curriculum graph. Unknown topics return HTTP 422 `validation_error` detailing the unknown topics.
- `student_id` and `course_id`, when present, must match `^[A-Za-z0-9._:-]{1,128}$`. Other values return HTTP 400 `validation_error`.
- The optional `vark_profile` is restricted to `visual`, `auditory`, `read_write` and `kinesthetic`. Other values return HTTP 400 `validation_error`.
- Request bodies are limited to 64 KiB. Larger payloads return HTTP 413 `payload_too_large`. Without a valid token, a chunked body of that size gets HTTP 401 instead. Invalid JSON returns HTTP 400 `invalid_request_body`.

The service reads model output into typed data itself. Validated plan items receive graph-derived prerequisite chains and follow the requested topics in request order, each after its prerequisites. Hallucinated or unknown topics returned by the planner are dropped and logged as a warning (`stage.validation`) with `items_dropped` and `request_id`. For error formats and status mappings, see the [API reference](docs/api.md#error-codes-and-http-statuses).

### LLM output handling

Model-generated study items and learning resources are validated and sanitized in `internal/service/output.go` before response assembly (see [response contract](docs/api.md#response-contract)).

With `RESOURCE_LINK_CHECK=true`, both HTTP plan routes and the MCP `generate_study_plan` tool, in `axiom-server mcp` and `axiom-server mcp-http`, make outbound HTTP reachability checks on sanitized resource URLs. The setting defaults to `false`. The checker:
- verifies DNS-resolved socket addresses at connection time and on every redirect,
- refuses loopback, private, link-local, multicast, unspecified and IPv6 unique local addresses, IPv4-mapped forms of these addresses, and IANA special-purpose or translation ranges,
- permits only `http` and `https` on ports 80 and 443,
- caps redirects at three,
- sends no cookies or credentials, ignores proxy environment variables and identifies as `User-Agent: axiom-engine`,
- shares eight concurrent checks across requests, and includes queue wait in `RESOURCE_LINK_TIMEOUT`.

Client rendering duty: The service filters unsafe URL schemes and removes control characters. Client applications must still treat returned titles and explanations as untrusted text and render them as plain text, not unescaped HTML, to prevent cross-site scripting (XSS) and DOM injection. Escape URLs when placing them in HTML attributes: `'` is returned as `%27`, but other RFC 3986 sub-delimiters such as `&` are returned unencoded.

### Data handling

- Learner identifiers (`student_id` and `course_id`) remain within the service boundary and are never transmitted to upstream model providers. When supplied, they are validated against format constraints and echoed in the HTTP response directly from the incoming request payload.
- Learner identifiers are excluded from the inputs, the text and the schema of the prompt. Upstream model requests receive only the graph context, target topic, topological prerequisite order and, if the request has one, the VARK profile (see [Prompt Inputs](docs/architecture.md#prompt-inputs)).
- Verified HTTP identities and bearer tokens stay within the authorization boundary. Verified replay uses a versioned SHA-256 digest over the length-framed issuer, tenant and caller. New replay records omit echoed learner and course identifiers. Access logs use route templates in every authentication mode.

### Rate limiting and network boundaries

- The HTTP limiter budgets `/api/v1` traffic per client IP. If Redis cannot make a rate-limit decision, the request receives HTTP 503 `service_unavailable` before it reaches the handler. See [Rate limiting](docs/api.md#rate-limiting).
- Optional tenant quotas run after IP admission and use a verified issuer and tenant to share a Redis bucket across replicas. Tenant keys use a versioned SHA-256 digest of the length-prefixed issuer and tenant. Access tokens, tenant and caller strings, and issuer URLs stay out of quota diagnostics and metric labels. [Quota configuration](docs/configuration.md#shared-tenant-quotas)
- HTTP 401 (missing or invalid credentials) and HTTP 403 (insufficient verified scopes) are returned before the limiter. Public probes, enabled Swagger and metrics, and allowed CORS preflight bypass the limiter.
- Proxy headers (`X-Forwarded-For`) are trusted only when connections originate from addresses listed in `TRUSTED_PROXIES`. Untrusted clients cannot bypass rate limiting by spoofing proxy headers.
- Server read, idle and write timeouts bound inbound HTTP transport. See [Derived transport timeouts](docs/configuration.md#derived-transport-timeouts).
- Stdio MCP uses the launching process as its trust boundary.

### Remote MCP endpoint

`axiom-server mcp-http` is the only way to expose the tools over a network. [Remote endpoint](docs/mcp.md#remote-endpoint)
- It refuses to start without verified authentication, an enabled Redis tenant quota, TLS files and a public URL. It never binds a wildcard address.
- It accepts only tokens that name `MCP_PUBLIC_URL` as an audience, so a token issued only for the HTTP API cannot authorize MCP.
- It requires a scope per tool, checks `Origin` against an exact list and `Host` against the public authority, and ignores forwarded identity headers.
- It charges the IP budget and the shared tenant budget before any tool runs. Requests refused before that, such as an unknown tool, use no budget.
- Provider credentials stay on the host.
- Its metrics listener is off by default. It has no TLS and no authentication, and its response holds no token, issuer, tenant, caller or learner value. [Remote MCP metrics](docs/deployment.md#remote-mcp-metrics)

### Planner timeouts and panics

- `LLM_TIMEOUT` bounds the wait for an individual planner result and must fit within `REQUEST_TIMEOUT`. After dispatch, the planner keeps its process-local concurrency permit until it returns or unwinds after a panic, even after cancellation or a deadline ends the wait. See [Queue Saturation](docs/operations.md#queue-saturation).
- The service recovers a panic in a running planner call and continues serving. The record `planner.panic` omits the recovered value and contains no stack frames. See [Planner Panics](docs/operations.md#planner-panics).

### Known limitations

- **Branch protection**: Repository OpenSSF Scorecard branch protection scores reflect a single-maintainer project with zero required external approvals.
