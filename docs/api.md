# API Reference

AxiomEngine provides HTTP endpoints for adaptive study plans, student cognitive states, the topics a learner can study next, the study order for several topics, the topic to check first after a failure, API schemas, and process health.

When `SWAGGER_ENABLED=true`, interactive documentation is available at `/swagger/index.html` and the specification is served at `/swagger/doc.json` (see [Configuration](configuration.md#environment-variables)). Machine-readable operation schemas are maintained in [docs/swagger.yaml](swagger.yaml). `docs/swagger.json` has the same content.

The specification has the format Swagger 2.0, also called OpenAPI 2.0. A client generator that reads only OpenAPI 3 refuses it. Convert it first, for example with `npx swagger2openapi@7 doc.json -o openapi3.json`.

A generated client can fail on a good answer of `POST /api/v1/adaptive-plan/stream`, because it expects one JSON value. The one that `openapi-python-client` writes does. Read the [events](#event-format) with your own code, or use `POST /api/v1/adaptive-plan`.

---

## Authentication

API routes use shared-token authentication by default. Set `AXIOM_AUTH_MODE=verified` for signed access tokens. With `AXIOM_AUTH_MODE` unset, `AXIOM_AUTH_DISABLED=true` makes API routes public and emits the startup warning `auth.disabled`. The server validates these settings before binding. See [Verified HTTP authentication](configuration.md#verified-http-authentication).

The `/livez`, `/readyz`, and `/health` routes, enabled Swagger and metrics routes, and CORS preflight for allowed origins bypass authentication.

### Shared mode

Callers can supply the internal token in either header:
- `X-Internal-Token: <token>`
- `Authorization: Bearer <token>`

During rotation the service also accepts `AXIOM_INTERNAL_TOKEN_PREVIOUS` (see [Token rotation](deployment.md#token-rotation)). The presented token is compared with every configured token.

Header verification checks `X-Internal-Token` first, then falls back to `Authorization: Bearer <token>` with a case-insensitive `Bearer` scheme check. Verification computes SHA-256 digests and runs a constant-time comparison (`crypto/subtle.ConstantTimeCompare`) in `internalTokenMiddleware` (`internal/server/server.go`). Missing or mismatched tokens receive HTTP 401 Unauthorized:

```json
{
  "error": "unauthorized",
  "details": "missing or invalid internal token"
}
```

### Verified mode

Send exactly one `Authorization: Bearer <access-token>` header. Missing, invalid, duplicate, combined, or conflicting credentials—including any `X-Internal-Token` header or received `X-Internal-Token` trailer—return HTTP 401 `unauthorized` with details `missing or invalid access token` and a `WWW-Authenticate: Bearer` challenge. The server takes tenant, caller, and scopes from the verified claims and ignores caller-supplied identity headers. See [Bearer challenges](https://www.rfc-editor.org/rfc/rfc6750.html#section-3).

| Required scope | Operations |
|---|---|
| `graph:read` | `GET` and `HEAD` for `/api/v1/topics`, `/api/v1/topics/{topic}/path`, and `/api/v1/tutor/student/{student_id}/cognitive-graph`, and `POST /api/v1/topics/next`, `/api/v1/topics/order` and `/api/v1/topics/check` |
| `plan:generate` | `POST /api/v1/adaptive-plan` and `POST /api/v1/adaptive-plan/stream` |

Scope matching is exact and case-sensitive. A valid token lacking the required scope receives HTTP 403 `insufficient_scope`, details `access token lacks the required scope`, and a Bearer challenge naming that scope. The server rejects credentials or scopes before charging the IP budget, checking replay, or opening an event stream. The calling platform authorizes access to each learner.

If the server has no unexpired key set with a usable key and cannot load one, it cannot check any token. It then returns HTTP 503 `service_unavailable` with details `access token keys temporarily unavailable`, `Retry-After` from 1 to 30 seconds and no `WWW-Authenticate` header. The token can still be valid, so retry with the same one. [Key set handling](deployment.md#verified-access-tokens)

If verification ends because the client disconnects, the server returns HTTP 408 `request_timeout` with details `request canceled`. If shutdown cancels verification, the server returns HTTP 503 `service_unavailable` with details `server shutting down` and `Retry-After: 1`.

In Swagger UI, use `InternalToken` with the shared-token header or enter the full `Bearer <token>` value under `BearerAuth`. Verified mode uses `BearerAuth` alone.

---

## Rate Limiting

API routes enforce a sliding-window budget per client IP configured by `RATE_LIMIT_MAX` and `RATE_LIMIT_WINDOW` (see [Configuration](configuration.md#environment-variables)). The server checks credentials and required scopes before the limiter, so HTTP 401, HTTP 403 and the HTTP 503 for unavailable access token keys return before admission. Limit unauthenticated traffic at a reverse proxy or WAF if needed.

With `REDIS_URL`, all replicas share the buckets (see [Replicas and shared storage](deployment.md#replicas-and-shared-storage)). Without it, each process has its own. If Redis becomes unavailable at runtime, the limiter fails closed with HTTP 503 `service_unavailable`, details `rate limit storage temporarily unavailable`, and `Retry-After: 1`.

The budget belongs to an address, not to a caller: a caller with several addresses has several budgets. Optional [shared tenant quotas](configuration.md#shared-tenant-quotas) limit a tenant across all its addresses.

Both in-memory and Redis limiters key requests by client IP using the same rules:
- **IPv4**: Individual IPv4 addresses maintain separate buckets. IPv4-mapped IPv6 addresses (`::ffff:x.x.x.x`) are unmapped and share the canonical IPv4 bucket.
- **IPv6**: Client IPv6 addresses are masked to their `/64` subnet prefix, grouping callers in the same `/64` subnet into one bucket.
- **Reverse proxies**: Client IP addresses are resolved from `X-Forwarded-For` only when the remote peer is in `TRUSTED_PROXIES`. Untrusted proxy headers are ignored.

Exceeding `RATE_LIMIT_MAX` within `RATE_LIMIT_WINDOW` returns HTTP 429 Too Many Requests with `Retry-After` in whole seconds:

```json
{
  "error": "rate_limit_exceeded",
  "details": "too many requests"
}
```

Only admitted requests count, whatever their status. Requests that this limit refuses do not count, so a client that keeps sending above the limit still gets about `RATE_LIMIT_MAX` requests through in every window. With a limit of 1, one request passes in every second window. The requests of the previous window count in part, rounded up in whole seconds, so a client that sends exactly at the limit can have a few requests refused.

`Retry-After` on an IP or tenant rejection is the number of whole seconds until a retry can be admitted, provided no other request uses the budget first.

A request with a valid credential also counts when its body is too large, malformed or incomplete.

Responses passing IP admission carry `X-RateLimit-Limit`, `X-RateLimit-Remaining`, and `X-RateLimit-Reset`. Public health probes, Swagger documentation, enabled Prometheus metrics, and CORS preflight bypass IP and tenant budgets.

With [shared tenant quotas](configuration.md#shared-tenant-quotas) enabled:
- Each admitted graph read, next-topics, study-order or topic-check request, JSON plan attempt (including replay), or SSE plan request consumes one tenant unit. Each stream or multi-topic plan consumes a single unit.
- An IP rejection consumes zero tenant units. A tenant rejection retains the IP charge and IP headers and returns the same HTTP 429 envelope with `Retry-After`.
- Once admitted, client errors, cancellation, and provider failures retain their charges.
- A tenant storage failure returns HTTP 503 `service_unavailable` with details `rate limit storage temporarily unavailable`, `Retry-After: 1`, and the admitted IP headers.

## Large Answers

An answer of 256 KiB or more counts toward a limit: one caller can have up to 64 MiB of them open at the same time, and all callers together up to 128 MiB. An answer is open until the client has read it, or until the write timeout: `REQUEST_TIMEOUT` plus 10 seconds, so 65 seconds by default. Each caller always has room for one. Smaller answers, the whole topic list and new study plans with a model call never count. A new plan of approved explanations alone counts, also in a stream, where the `error` event has the status 503. A stored plan that is sent again for its `Idempotency-Key` counts too.

Answers this large need a curriculum of about a thousand topics, or of several hundred with long names or approved links. With [approved explanations](knowledge-graph.md#approved-explanations) of 1,000 characters, a study order of about 240 topics is enough, or of about 90 in a script with three bytes for each character, such as Chinese. An MCP answer counts only once, although it is sent as text and as structured data. With the default rate limit, one client address can reach the limit only with answers of more than about 1.3 MB. If you raise the rate limit, divide 64 MiB by the size of your answers. For example, one caller can have about 15 searches open that each find all 20,000 topics of a curriculum.

With verified access tokens, a caller is one subject or [registered client](configuration.md#verified-http-authentication) of a tenant. All users of a platform that has one registered client share the room of that client. In shared mode a caller is a client address, as for the rate limit. A further large answer is refused with HTTP 503 `service_unavailable` and `Retry-After: 1`. Read the answers, or ask for fewer at the same time.

---

## Common Headers

- `X-Request-ID`: Client-provided correlation identifier matching `^[A-Za-z0-9._:-]{1,128}$`.
  - Missing or invalid values (over 128 characters, whitespace, disallowed punctuation, or non-ASCII characters) are replaced by a generated 43-character URL-safe random token in request-ID middleware.
  - Application responses—including 400, 404, 405, 413, 431, and 501—echo the resolved `X-Request-ID`, and access and error logs record the same value.
  - Methods the router does not implement (for example `PROPFIND`) return HTTP 501 with `Content-Type: application/json; charset=utf-8`, body `{"error":"not_implemented","details":"Not Implemented"}`, `X-Request-ID` (echoing valid client IDs or generating a fallback UUID), and standard security headers such as `X-Content-Type-Options: nosniff` and `X-Frame-Options: SAMEORIGIN`.
- `Content-Type`: Required for requests with a payload.
  - JSON endpoints require media type `application/json` parsed by MIME rules; optional parameters such as `charset=utf-8` are accepted. Missing, malformed, unsupported charset, or non-JSON media types return HTTP 415 `unsupported_media_type` with details `Content-Type must be application/json`.
  - Standard API responses return `application/json; charset=utf-8`. Accepted streaming requests (`POST /api/v1/adaptive-plan/stream`) return `text/event-stream`, while errors before streaming starts return `application/json; charset=utf-8`.
- `Idempotency-Key`: Optional request header on `POST /api/v1/adaptive-plan` containing 1 to 255 visible ASCII characters (`0x21`–`0x7E`) for idempotent execution and response replay.
- `Idempotent-Replayed`: Response header with value `true` when an adaptive plan response is served from the idempotency cache instead of newly generated.

With `CORS_ALLOWED_ORIGINS`, a page of an allowed origin can read `X-Request-ID`, `Retry-After`, `WWW-Authenticate`, `X-RateLimit-Limit`, `X-RateLimit-Remaining`, `X-RateLimit-Reset` and `Idempotent-Replayed`, besides the headers that browsers always show, such as `Content-Type`.

---

## Error Envelope

Error responses written by the application use the standard `domain.ErrorResponse` envelope, except `/readyz` while draining, which returns `{"status":"draining"}`. The `net-http` listener can reject a request [before the application runs](configuration.md#responses-sent-before-the-application-runs), without this envelope.

```json
{
  "error": "error_code",
  "details": "human-readable description"
}
```

The `details` field provides context when available. It is omitted when empty. Every HTTP 503 `service_unavailable` response includes an integer `Retry-After` header indicating backoff in seconds.

Unknown topic values echoed in validation error details follow bounded quoting rules:
- Values are quoted with Go string escaping (`strconv.Quote`), escaping non-printable characters, format characters, and invalid bytes while keeping printable Unicode intact.
- Each echoed value is capped at a 128-rune prefix, followed by `…` after the closing quote if truncated.
- Validation messages display at most ten unknown topics and append ` (+N more)` when more remain.
- The same quoting and 128-rune cap apply to unknown `target_topic` details.

### Error Codes and HTTP Statuses

| HTTP Status | Error Code (`error`) | Cause |
|---|---|---|
| `400 Bad Request` | `bad_request` | Malformed HTTP request, query parameters, path encoding, or disallowed trailers |
| `400 Bad Request` | `invalid_idempotency_key` | `Idempotency-Key` on `POST /api/v1/adaptive-plan` has non-visible characters, whitespace, or length outside 1–255 characters |
| `400 Bad Request` | `invalid_request_body` | Malformed JSON, non-object body, trailing tokens, schema mismatch, unknown or duplicate fields, case mismatch, or null array elements |
| `400 Bad Request` | `validation_error` | Missing required fields, invalid `vark_profile`, invalid identifier, too many topics, invalid `limit`, repeated or out-of-set `target_topic`, or contradictory topic history |
| `401 Unauthorized` | `unauthorized` | Missing or invalid credentials for the configured mode; verified mode also rejects duplicate, combined, or conflicting headers or trailers |
| `403 Forbidden` | `insufficient_scope` | Valid verified access token omits the required `graph:read` or `plan:generate` scope |
| `404 Not Found` | `not_found` | Unmatched route path |
| `405 Method Not Allowed` | `method_not_allowed` | Unsupported HTTP verb on an existing path |
| `408 Request Timeout` | `request_timeout` | Request not read within the 10 s read timeout, or client canceled the request |
| `409 Conflict` | `idempotency_key_in_progress` | Concurrent request with the same `Idempotency-Key` is in progress |
| `413 Payload Too Large` | `payload_too_large` | Inbound request body exceeds the 64 KiB (65,536 bytes) limit |
| `415 Unsupported Media Type` | `unsupported_media_type` | Missing, malformed, unsupported charset, or non-JSON `Content-Type` on a JSON request route |
| `422 Unprocessable Entity` | `curriculum_context_too_large` | The plan exceeds an edge, byte or call limit, also after [long topics](configuration.md#long-topics) are divided, or the [prerequisite chains](#response-contract) of its items are too large |
| `422 Unprocessable Entity` | `idempotency_key_mismatch` | Same `Idempotency-Key` reused with a different request body fingerprint |
| `422 Unprocessable Entity` | `validation_error` | Unknown topic in `failed_topics`, `mastered_topics`, `target_topics`, `topics`, `mastered`, `target_topic`, or `/api/v1/topics/{topic}/path` |
| `429 Too Many Requests` | `rate_limit_exceeded` | Client IP budget or enabled tenant budget is exhausted |
| `431 Request Header Fields Too Large` | `request_header_fields_too_large` | Inbound request headers exceed the server header limit |
| `500 Internal Server Error` | `internal_error` | Unexpected internal failure, recovered route panic, or recovered planner panic |
| `501 Not Implemented` | `not_implemented` | Method outside the router's configured method set, such as `PROPFIND` |
| `502 Bad Gateway` | `bad_gateway` | Model provider failed, reply was unfinished or could not be parsed, or no usable item was returned for a requested topic |
| `503 Service Unavailable` | `service_unavailable` | Shared storage or access token keys unavailable, open or saturated half-open circuit breaker, concurrency queue timeout, upstream throttling, or server shutdown |
| `504 Gateway Timeout` | `gateway_timeout` | Pipeline execution exceeded `REQUEST_TIMEOUT` or `LLM_TIMEOUT` |

#### Details and Retry-After by status

- **400 `bad_request`, 404, 405, 413 and 431**: details `Bad Request`, `Not Found`, `Method Not Allowed`, `Request Entity Too Large` and `Request Header Fields Too Large`; no `Retry-After`.
- **400 `invalid_idempotency_key`**: details `Idempotency-Key must contain 1 to 255 visible ASCII characters`; no `Retry-After`.
- **401 `unauthorized`**: details `missing or invalid internal token` (shared mode) or `missing or invalid access token` with `WWW-Authenticate: Bearer` (verified mode); no `Retry-After`.
- **403 `insufficient_scope`**: details `access token lacks the required scope` with `WWW-Authenticate: Bearer error="insufficient_scope", scope="<scope>"`; no `Retry-After`.
- **408 `request_timeout`**: details `Request Timeout` (10 s read deadline exceeded) or `request canceled` (client canceled the request); no `Retry-After`.
- **409 `idempotency_key_in_progress`**: details `request with this Idempotency-Key is still in progress`; `Retry-After: 1`.
- **415 `unsupported_media_type`**: details `Content-Type must be application/json`; no `Retry-After`.
- **422 `curriculum_context_too_large`**: details `curriculum context exceeds the prompt budget; send fewer failed_topics if there are several, or mastered_topics that the learner already knows; if neither helps, the topic needs a larger prompt budget`; no `Retry-After`.
- **422 `idempotency_key_mismatch`**: details `Idempotency-Key was used with a different request body`; no `Retry-After`.
- **429 `rate_limit_exceeded`**: details `too many requests`; `Retry-After` in whole seconds.
- **500 `internal_error`**: details `Internal Server Error` (route error or recovered route panic) or `reasoning failed` (pipeline failure or recovered planner panic); no `Retry-After`.
- **501 `not_implemented`**: details `Not Implemented`; no `Retry-After`.
- **502 `bad_gateway`**: details `model returned no usable item` (unfinished or unparseable reply, or no item for a requested topic) or `upstream reasoning failed` (other model provider failures); no `Retry-After`.
- **503 `service_unavailable`**:
  - Shared storage unavailable: `Retry-After: 1`; details `rate limit storage temporarily unavailable` (Redis rate-limit or tenant quota storage) or `request storage temporarily unavailable` (Redis idempotency storage).
  - Access token keys unavailable (verified mode): `Retry-After` from 1 to 30, the seconds until the next key refresh may start; details `access token keys temporarily unavailable`; no `WWW-Authenticate`.
  - Circuit breaker open after consecutive upstream failures: `Retry-After: 15`, details `reasoning temporarily unavailable` (`Retry-After: 1` while half-open and probe requests are in flight).
  - Concurrency limit reached (`LLM_QUEUE_TIMEOUT` exceeded): `Retry-After: 1`, details `reasoning temporarily unavailable`.
  - Too many [large answers](#large-answers) open: `Retry-After: 1`, details `too many large answers are open`.
  - Upstream capacity limit or rate throttling: `Retry-After: 5`, details `upstream throttled`.
  - In-flight request canceled during graceful shutdown: `Retry-After: 1`, details `server shutting down`.
- **504 `gateway_timeout`**: details `reasoning exceeded deadline`; no `Retry-After`.

404, 405, and 501 can occur on any path. Swagger 2.0 attaches responses only to declared operations, so these three appear here and not in `docs/swagger.yaml`.

### Common Responses

Every endpoint below inherits the matching common responses and lists only its own status codes.

All HTTP endpoints (`/livez`, `/readyz`, `/health`, `/swagger/*`, and all `/api/v1/*` routes) can return:
- **400 Bad Request**: Malformed HTTP request (`bad_request`, details `Bad Request`, no `Retry-After`). Endpoints with payload or query validation list their route-specific 400 errors; `GET /api/v1/topics` and `GET /api/v1/topics/{topic}/path` have no route-specific 400 errors.
- **408 Request Timeout**: Request not read within the 10 s read timeout (`request_timeout`, details `Request Timeout`, no `Retry-After`).
- **413 Payload Too Large**: Request body exceeds 64 KiB (`payload_too_large`, no `Retry-After`). Without a valid token, a chunked body of that size gets the answer of a complete request instead, for example 401. See [Responses written by the application](configuration.md#responses-written-by-the-application).
- **431 Request Header Fields Too Large**: Inbound request headers exceed the server limit (`request_header_fields_too_large`, no `Retry-After`).

Protected `/api/v1/*` routes also share these responses (probes `/livez`, `/readyz`, `/health` and `/swagger/*` bypass authentication and rate limiting and never return 401, 403, or 429):
- **401 Unauthorized**: Missing or invalid credentials for the configured mode (`unauthorized`, no `Retry-After`).
- **403 Forbidden**: Verified access token lacks the route's required scope (`insufficient_scope`, no `Retry-After`: `plan:generate` for adaptive-plan routes; `graph:read` for topic, next-topics, study-order, topic-check, and cognitive-graph routes).
- **408 Request Timeout** (additional cause): Client canceled the request, which the service detects with `HTTP_LISTENER=net-http` (`request_timeout`, details `request canceled`, no `Retry-After`).
- **429 Too Many Requests**: IP budget or enabled tenant budget exceeded (`rate_limit_exceeded`, details `too many requests`, `Retry-After` in whole seconds).
- **500 Internal Server Error**: Unexpected internal failure or recovered panic (`internal_error`, no `Retry-After`; details `Internal Server Error` for route errors, or `reasoning failed` for pipeline errors on adaptive-plan routes).
- **503 Service Unavailable** on the `graph:read` routes: Shared rate-limit storage unavailable or request canceled during graceful shutdown (`service_unavailable`, `Retry-After: 1`), or access token keys unavailable (`service_unavailable`, `Retry-After` from 1 to 30).

`/readyz` and the adaptive-plan routes list their own 503 behaviour. `/livez` and `/health` never return 503.

---

## Endpoints

### Health Probes (`/livez`, `/readyz`, `/health`)

The three health probes verify local process state without authentication, rate limiting, required headers, query parameters, request bodies, or upstream calls:
- `GET /livez`: Returns process liveness, including during shutdown draining.
- `GET /health`: Backwards-compatible alias of `/livez`.
- `GET /readyz`: Returns local process readiness. During shutdown draining, returns HTTP 503 with `{"status":"draining"}` and no `Retry-After` header.

#### Responses

Inherits the all-endpoint [Common Responses](#common-responses) (400, 408, 413, 431). The probes never return 401, 403 or 429.

- **200 OK**: `{"status":"ok"}` — process is alive and operational (`/livez`, `/health`) or ready to receive traffic (`/readyz`).
- **503 Service Unavailable** (`/readyz` only): `{"status":"draining"}` during shutdown draining. `/livez` and `/health` never return 503.

#### Example

Normal response (`/livez`, `/health`, and ready `/readyz` return the same 200 body):

```sh
curl -i http://localhost:8080/readyz
```

```http
HTTP/1.1 200 OK
Content-Type: application/json; charset=utf-8
X-Request-ID: wBCIxn6xjS9w_vQuSjlaA0USEVwvW0UpBwrpQiyQh4c

{"status":"ok"}
```

Shutdown draining response (`/readyz` only):

```http
HTTP/1.1 503 Service Unavailable
Content-Type: application/json; charset=utf-8
X-Request-ID: wBCIxn6xjS9w_vQuSjlaA0USEVwvW0UpBwrpQiyQh4c

{"status":"draining"}
```

---

### POST /api/v1/adaptive-plan

Generates a prerequisite-ordered study plan for a learner from failed topics.

- **Method**: `POST`
- **Path**: `/api/v1/adaptive-plan`
- **Headers**: `Content-Type: application/json` (optional parameters such as `charset=utf-8` allowed), [credential for the configured authentication mode](#authentication), and optional `Idempotency-Key: <key>`.

#### Idempotency

Supplying `Idempotency-Key` enables replay of successful HTTP 200 responses for `IDEMPOTENCY_TTL` (see [Configuration](configuration.md#environment-variables)), or until [newer plans need the space](configuration.md#rate-limit-replay-and-storage-settings).

- **Namespaces**: Verified mode checks `plan:generate` on every request and keys replay by a versioned digest of issuer, tenant, and caller; a replacement token for the same principal can replay an existing response if it retains `plan:generate`. Shared mode uses the presented credential digest in either header. Disabled authentication uses one anonymous namespace. Each mode uses separate entries in memory or Redis.
- **Replay behaviour**: Repeat requests in the same namespace with the same key and exact body bytes replay the original status, body, and `Content-Type` with `Idempotent-Replayed: true`, a fresh `X-Request-ID`, and fresh rate-limit headers. Only HTTP 200 responses are cached, and TTL starts on completion.
- **Conflicts and mismatches**: A body mismatch returns HTTP 422 `idempotency_key_mismatch`. A matching request in progress returns HTTP 409 `idempotency_key_in_progress` with `Retry-After: 1`. CORS allows `Idempotency-Key`.
- **Stored fields**: New replay records store plan items and metadata; the server restores `student_id` and `course_id` from the authorized retry after matching its body fingerprint. Earlier Redis records keep their original response fields until their existing TTL expires.

#### Validation Rules

- **Strict JSON**: The body must be a single JSON object matching the schema. Missing or invalid JSON (`request body must be valid JSON`), non-object bodies (`request body must be a JSON object`), trailing data (`request body must contain exactly one JSON value`), schema or range errors (`request body must match the JSON schema`), unknown fields (`unknown field "KEY"`), duplicate keys at any depth (`duplicate field "KEY"`), and case mismatches return HTTP 400 `invalid_request_body`.
  - Field names in error details are capped at 64 runes plus an ellipsis.
  - When a `charset` parameter is present on `Content-Type`, only case-insensitive `utf-8` is accepted; empty or other charsets return HTTP 415.
- **`Idempotency-Key`** (optional): Must contain 1 to 255 visible ASCII characters (`0x21`–`0x7E`) without surrounding or embedded whitespace. Invalid values or a repeated header return HTTP 400 `invalid_idempotency_key` with details `Idempotency-Key must contain 1 to 255 visible ASCII characters`.
- **`student_id` and `course_id`** (optional): When provided, each must match `^[A-Za-z0-9._:-]{1,128}$`.
- **`failed_topics`** (required): Array of 1 to `MAX_FAILED_TOPICS` unique non-null strings (`failed_topics must not contain null elements`; see [Configuration](configuration.md#environment-variables)).
  - Topics resolve canonically across case, whitespace, Unicode composition, character width and the script of digits ([Node Naming](knowledge-graph.md#node-naming)) and are deduplicated in request order before checking `MAX_FAILED_TOPICS`.
  - Responses use the stored graph node names. Model recommendations are matched canonically, deduplicated and mapped to those names. Unknown topics return HTTP 422 `validation_error`.
- **`mastered_topics`** (optional): Array of at most `MAX_MASTERED_TOPICS` unique non-null strings listing concepts already mastered by the learner (`mastered_topics must not contain null elements`).
  - Topics resolve canonically and deduplicate in request order before checking `MAX_MASTERED_TOPICS`. Unknown topics return HTTP 422 `validation_error`, and exceeding `MAX_MASTERED_TOPICS` returns HTTP 400 `validation_error`.
  - A 64 KiB request body holds 500 names of up to about 120 bytes each; for longer names, send only the mastered prerequisites of the failed topics, which gives the same plan, or use `mcp-http`.
  - A list that is not empty must hold at least one topic that is not blank: `[""]` returns HTTP 400 `validation_error` (`mastered_topics must contain at least one topic`). Blank entries next to another topic are ignored. `[]`, `null` and an absent field mean none.
  - Any topic in both `failed_topics` and `mastered_topics` returns HTTP 400 `validation_error` (`a topic must not be both failed and mastered: "TOPIC"`).
  - Mastered prerequisites are excluded from the upstream prerequisite order and returned items; requested failed topics always remain, and returned items keep their full graph `prerequisite_chain`.
- **`vark_profile`**: Optional. Chooses the form of the links, not the topics, their order or the explanation. It is a preference: there is no good evidence that material in a preferred form improves learning, so do not test learners for a style and do not label them with one. If a learner cannot use a form, for example audio, offer the same content in another form.
  - Allowed: `visual`, `auditory`, `read_write` or `kinesthetic`. Any other text, also an empty one, returns HTTP 400 `validation_error`.
  - Without the field, or with `null`, links of every resource type are allowed.
- **`telemetry`** (optional): Object (`session_id`, `timestamp_unix`, `duration_ms`, `client_version`), accepted for compatibility and validated (unknown nested fields are rejected). The service does not store, log, or export it. It is part of the request body, so a retry with the same `Idempotency-Key` and different telemetry returns HTTP 422 `idempotency_key_mismatch`.

#### Responses

Inherits all-endpoint and protected `/api/v1/*` [Common Responses](#common-responses) (400 malformed request, 401, 403 for `plan:generate`, 408, 413, 429, 431, 500).

- **200 OK**: Validated adaptive plan; every requested canonical topic retains a study item, and `_meta` reports execution counts:
  - `items_generated` counts the items that the model returned. With [approved explanations](knowledge-graph.md#approved-explanations) it can be 0, and smaller than `items_after_validation`.
  - `items_after_validation` counts study items kept in the requested topics and their prerequisite closure.
  - `items_dropped` counts distinct items removed during validation because they were outside that closure, absent from the graph, or mastered (also logged as `stage.validation` warnings). Merge duplicates are not counted.
  - `items_skipped_mastered` counts distinct mastered prerequisites omitted across the requested topics' prerequisite closures; omitted when zero.
  - `prerequisites_missing` counts distinct prerequisites that were requested from the model and have no item in the plan; omitted when zero. The plan is still returned. Larger models mostly leave out [distant prerequisites](configuration.md#distant-prerequisites), and the guide says what avoids it. To find the names, compare each `prerequisite_chain` with the topics of the items and, ignoring case, with the `mastered_topics` you sent. A replayed answer that 0.4.0 or an earlier version stored never has this field.
- **400 Bad Request** (additional causes): Invalid JSON or schema (`invalid_request_body`), invalid `Idempotency-Key` (`invalid_idempotency_key`), missing required fields, invalid identifier, exceeded topic limit, or contradictory topic history (`validation_error`).
- **409 Conflict**: Matching `Idempotency-Key` request is in progress (`idempotency_key_in_progress`, `Retry-After: 1`).
- **415 Unsupported Media Type**: Missing, malformed, unsupported charset, or non-JSON `Content-Type`.
- **422 Unprocessable Entity**:
  - `validation_error`: Unknown topic in `failed_topics` or `mastered_topics`.
  - `idempotency_key_mismatch`: `Idempotency-Key` reused with a different request body.
  - `curriculum_context_too_large`: `{"error":"curriculum_context_too_large","details":"curriculum context exceeds the prompt budget; send fewer failed_topics if there are several, or mastered_topics that the learner already knows; if neither helps, the topic needs a larger prompt budget"}` before any topic is dispatched (see [Curriculum prompt budget](configuration.md#curriculum-prompt-budget)).
- **502 Bad Gateway**: `model returned no usable item` when the reply is unfinished, cannot be parsed or omits a requested topic; `upstream reasoning failed` for other model provider failures.
- **503 Service Unavailable**: Shared rate-limit or idempotency storage unavailable (`Retry-After: 1`), access token keys unavailable (`Retry-After` from 1 to 30), circuit breaker open (`Retry-After: 15`, or `1` while half-open probes are in flight), concurrency limit reached (`Retry-After: 1`), upstream throttling (`Retry-After: 5`), or server shutdown (`Retry-After: 1`).
- **504 Gateway Timeout**: Pipeline execution exceeded `REQUEST_TIMEOUT` or `LLM_TIMEOUT`.

#### Cancellation and Idempotency Commit

With `HTTP_LISTENER=net-http`, the server cancels reasoning when the client disconnects (see [Client disconnects](configuration.md#client-disconnects)).

The commit point for an idempotent success is the final cancellation check after preparing a validated HTTP 200. Cancellation observed before that check releases the pending reservation. After the check, the server attempts publication with a one-second storage context, so a committed response can replay even if the original caller disconnected. Cleanup releases only the pending reservation owned by that request.

#### Response Contract

Adaptive plan items and learning resources follow an output validation and sanitization policy:

- **Resource URLs**: Surrounding whitespace is trimmed. Each URL must be absolute `http` or `https`, with no userinfo or Unicode control or format characters, and its host must be an IP address or ASCII DNS name (internationalized names must use `xn--` A-labels).
  - The service returns the URL re-encoded: disallowed path, query, or fragment characters are percent-encoded (for example `"` becomes `%22`, `<` becomes `%3C`, and a space becomes `%20`), while existing `%XX` escapes stay intact.
  - The 2048-character limit applies to the re-encoded URL, so a long path with many non-ASCII characters can be dropped. Resources failing any URL rule are dropped.
- **Resource Types**: Normalized to lowercase and restricted to the types of the `vark_profile` in the request; other types are dropped. Without a `vark_profile`, all twelve types are allowed and only unrecognized ones are dropped:
  - `visual`: `video`, `diagram`, `infographic`.
  - `auditory`: `podcast`, `lecture`, `audio-course`.
  - `read_write`: `article`, `textbook`, `documentation`.
  - `kinesthetic`: `exercise`, `lab`, `coding-challenge`.
- **Resource Count**: Each plan item holds 0 to 3 resources (`maxItems: 3`). When an item has more than 3 valid resources, the first 3 are kept and the rest are dropped.
- **Dropped Resources**: When the URL, type or count rule drops at least one resource, the service logs a `stage.output` warning with `request_id` and `resources_dropped`.
- **Resource Link Reachability**: When `RESOURCE_LINK_CHECK=true`, the service checks the links of the items in the plan, each distinct address once per plan request, trying `HEAD` first and falling back to `GET` with `Range: bytes=0-0` on HTTP 405 or 501.
  - A final HTTP 2xx keeps every occurrence in original order. Other statuses, timeouts (including while queued), connection refusals, excess redirects (`>3`), and invalid or non-public destinations drop every occurrence; items remain usable with an empty `resources` list.
  - Links that differ only after `#` have the same address. A plan with far more links than its topics need loses the last ones without a check: see the [limit](architecture.md#resource-link-checks).
  - Checks end 500 ms before `REQUEST_TIMEOUT` at the latest. The plan is returned without the links that have no result by then. If less time is left when the checks would start, no link is checked and all are dropped. With an `Idempotency-Key`, this plan is stored and replayed like any other.
  - `_meta.resources_unreachable` counts the links that the reachability check removed from the items of the plan (omitted when zero); output-policy removals are counted separately. When `RESOURCE_LINK_CHECK=false` (see [Configuration](configuration.md#environment-variables)), no outbound requests run and response bytes are unchanged.
- **Approved Links**: A topic with [approved links](knowledge-graph.md#approved-links) has only these, unchanged. The item has all that fit `vark_profile`. If none fits, or without a `vark_profile`, it has the first three of the topic. The rules above for dropped, additional and unreachable resources apply to links of the model.
  - With `RESOURCE_LINK_APPROVED_ONLY=true`, a topic without approved links has `"resources": []`.
- **Size of the Chains**: The names in the `prerequisite_chain` of all items of a plan can have at most 4 MiB together, as they stand in the JSON. A plan above that gets 422 `curriculum_context_too_large` before any call. With names of 20 characters, that is a chain of about 600 topics, and with names of 60 characters one of about 360. Send the topics that the learner has mastered: they get no item. A larger prompt budget does not help here.
- **Approved Explanations**: A topic of the plan with an [approved explanation](knowledge-graph.md#approved-explanations) always has an item, and nothing in it comes from the model. `explanation` is the approved text, unchanged, and `resources` has the approved links of the topic, or is `[]`.
  - The service calls the model only if another topic of the plan needs a text. Without a call, the plan needs no model provider, and an open circuit breaker, the concurrency limit and the prompt budget cannot refuse it. It never gets 502, and 422 `curriculum_context_too_large` only for the size of its chains.
  - If the plan needs a call and the call fails, the whole plan fails.
  - The service does not look for addresses in an `explanation`. If learners should see only approved links, do not turn an address in a text of the model into a link.
- **Origin**: `explanation_source` and `resources_source` say where the content of an item comes from: `model` for a language model, `approved` for texts and links that the operator approved in the curriculum file. Show learners which text a model wrote. Give them the links with `model` too, and say that a model wrote them and nobody checked them. Keep the fields if you store or pass on the items.
  - `explanation_source` is `approved` only for a topic with an approved explanation. `resources_source` is absent if `resources` is empty. All links of an item have the same origin.
  - The fields name only the origin. They do not say that a link opens, or that a text or a link is correct. The service never opens approved links.
  - Other values can follow. Do not treat an unknown value as `model` or `approved`.
  - A missing `explanation_source` means that an earlier version wrote the plan, not that a person wrote it. Such a plan has no `resources_source` either, so nothing says where its links come from. It can come from an `Idempotency-Key` that was used before the upgrade, until its time ends, or from a replica that still runs the earlier version. The OpenAPI description therefore does not list the field as required.
- **Titles and Explanations**: These rules are for texts of the model; approved ones stay as they are. Whitespace runs collapse to one space, leading and trailing whitespace is removed, and invalid UTF-8 bytes become U+FFFD. Titles are limited to 200 Unicode code points and explanations to 1,000. Without `PRESERVE_DISPLAY_JOINS=true`, the service strips other control and format characters (`Cc`, `Cf`) and truncates at code-point boundaries. In both modes it also strips the other invisible characters that a [curriculum](knowledge-graph.md#node-naming) may not contain, such as U+3164 or a variation selector where it changes nothing. Emoji, Chinese characters with variants, and Mongolian and Myanmar text keep their variation selectors.
- **Opt-In Display Joins**: With `PRESERVE_DISPLAY_JOINS=true`, the service removes other `Cc` and `Cf` characters (including bidi controls) and returns the longest prefix of complete extended grapheme clusters within the code-point limit ending in neither a space nor a ZWNJ, using Unicode 17.0.0 data ([Unicode Text Segmentation](https://www.unicode.org/reports/tr29/tr29-47.html)).
  - If no eligible cluster fits, or a title or explanation cleans to empty, the field is returned as `""` and the item or resource still follows all other validation rules.
  - U+200C (ZWNJ) is kept between an Arabic-script left- or dual-joining character and an immediately following right- or dual-joining character (nonspacing or enclosing marks can precede the joiner, covering words such as `می‌خواهم`).
  - U+200D (ZWJ) is kept after a virama following a same-script letter (optional marks between letter and virama); U+200C is also kept after that virama when a same-script letter immediately follows ([Unicode Security Mechanisms](https://www.unicode.org/reports/tr39/tr39-32.html#Limited_Contexts_for_Joining_Controls)).
  - U+200D is kept between extended pictographs, with optional grapheme extenders such as a skin tone modifier or variation selector before the joiner.
  - The flags of England, Scotland and Wales keep the format characters that belong to them.
  - Intervening whitespace and removed controls break joiner contexts. When a cluster would end the field with a space or with a ZWNJ whose following letter is outside the limit, the service cuts before that cluster.
- **Client Text-Rendering Duty**: Clients must render `title` and `explanation` as plain text, not raw HTML or unescaped markup, to prevent injection and XSS. Escape URLs inside HTML attributes: `'` is returned as `%27`, but other RFC 3986 sub-delimiters such as `&` are returned unencoded.

#### Example

```sh
curl -i -X POST http://localhost:8080/api/v1/adaptive-plan \
  -H "X-Internal-Token: $AXIOM_INTERNAL_TOKEN" \
  -H "Content-Type: application/json" \
  -d '{
    "student_id": "student-42",
    "course_id": "cs101",
    "failed_topics": [
      "Polymorphism"
    ],
    "mastered_topics": [
      "Variables",
      "Objects",
      "Classes"
    ],
    "vark_profile": "visual"
  }'
```

Response:

```http
HTTP/1.1 200 OK
Content-Type: application/json; charset=utf-8
X-Request-ID: k9m7Lx4fPUH5TzEerTGLjuuPm2qLVSzmkFDEe6UxwJ0
X-RateLimit-Limit: 50
X-RateLimit-Remaining: 49
X-RateLimit-Reset: 60

{
  "student_id": "student-42",
  "course_id": "cs101",
  "items": [
    {
      "topic": "Inheritance",
      "priority": 1,
      "prerequisite_chain": [
        "Variables",
        "Objects",
        "Classes"
      ],
      "explanation": "Understanding class hierarchies is required before applying dynamic dispatch.",
      "explanation_source": "model",
      "resources": [
        {
          "title": "Visual Guide to Class Inheritance",
          "url": "https://example.com/inheritance-diagram",
          "resource_type": "diagram"
        }
      ],
      "resources_source": "model"
    },
    {
      "topic": "Polymorphism",
      "priority": 2,
      "prerequisite_chain": [
        "Variables",
        "Objects",
        "Classes",
        "Inheritance"
      ],
      "explanation": "Mastering method overriding and dynamic polymorphism allows flexible design.",
      "explanation_source": "model",
      "resources": [
        {
          "title": "Polymorphism Animation Walkthrough",
          "url": "https://example.com/polymorphism-video",
          "resource_type": "video"
        }
      ],
      "resources_source": "model"
    }
  ],
  "_meta": {
    "subgraph_tuples": 8,
    "topics_processed": 1,
    "items_generated": 2,
    "items_after_validation": 2,
    "items_dropped": 0,
    "items_skipped_mastered": 3,
    "llm_latency_ms": 1120,
    "total_latency_ms": 1135
  }
}
```

---

### POST /api/v1/adaptive-plan/stream

Streams adaptive study plan progress using Server-Sent Events (SSE), emitting topic events as individual concepts finish followed by a final `plan` or `error` event.

- **Method**: `POST`
- **Path**: `/api/v1/adaptive-plan/stream`
- **Headers**: `Content-Type: application/json` (optional parameters such as `charset=utf-8` allowed) and [credential for the configured authentication mode](#authentication).
- **Validation Rules**:
  - Accepts the same JSON payload and schema as `POST /api/v1/adaptive-plan`, without `Idempotency-Key` response replay.
  - Authentication, scope, body syntax, schema, media type, topic validation, and curriculum budget checks run before streaming starts and return JSON error envelopes.
  - Operates under the same client IP and enabled tenant rate-limit budgets as other `/api/v1` routes.

#### Responses

Before streaming starts, inherits all-endpoint and protected `/api/v1/*` [Common Responses](#common-responses) (400 malformed request, 401, 403 for `plan:generate`, 408, 413, 429, 431, 500).

- **200 OK**: SSE stream (`text/event-stream`). Once streaming starts, the HTTP status stays 200 and terminal outcomes arrive via `event: plan` or `event: error`.
- **400 Bad Request** (additional causes): Same JSON body and schema validation errors as `POST /api/v1/adaptive-plan` (no `Idempotency-Key` validation).
- **415 Unsupported Media Type**: Missing, malformed, unsupported charset, or non-JSON `Content-Type`.
- **422 Unprocessable Entity**: Unknown topic (`validation_error`) or `curriculum_context_too_large` before any event or keepalive.
- **503 Service Unavailable**: Shared rate-limit storage unavailable or server shutdown during verified token verification or preparation (`service_unavailable`, `Retry-After: 1`), or access token keys unavailable (`service_unavailable`, `Retry-After` from 1 to 30).
- **504 Gateway Timeout**: Deadline exceeded during preparation before streaming starts (returned as JSON).

#### Connection Lifetime and Keepalive

- **Response headers**: Accepted requests return HTTP 200 with `Content-Type: text/event-stream`, `Cache-Control: no-cache`, `X-Accel-Buffering: no`, `X-Request-ID`, and rate-limit headers (`X-RateLimit-Limit`, `X-RateLimit-Remaining`, `X-RateLimit-Reset`).
- **Keepalive comments**: An initial `: keepalive` SSE comment is sent immediately on connection open, then every 2 seconds while awaiting reasoning events. Every comment and event frame flushes immediately.
- **Disconnect cancellation**: The opt-in listener cancels the pipeline on an HTTP/1 close or HTTP/2 reset; either listener cancels on a failed write or flush (with Fiber, the 2-second keepalive helps surface failed writes). An in-flight call releases its concurrency permit when the planner returns, and the access log records `client_disconnected: true`.
- **Timeout**: Pipeline execution is bounded by `REQUEST_TIMEOUT`, matching the JSON route (see [Configuration](configuration.md#environment-variables)).

#### Event Format

Every event frame terminates with an empty line (`\n\n`) and flushes immediately.

##### `event: topic`

Emitted as each topic completes downstream generation. Completion order reflects asynchronous execution and can differ from request order. Duplicate topics count as one topic. Each failed topic has one event, also when it needed a [second model call](architecture.md#second-try-of-a-topic), or none because of [approved explanations](knowledge-graph.md#approved-explanations). Events of topics without a call come first, before any call starts.

`data` is a JSON object with these fields:

- `topic`: Canonical topic name string.
- `index`: Zero-based index of the topic's first occurrence in `failed_topics` after canonical comparison.
- `items_generated`: Count of study items generated for this topic (`0` if topic generation failed). A [long topic](configuration.md#long-topics) has several model calls but one event, with the sum. For a topic without a call, it counts the approved explanations of the topic and its prerequisites, so it is at least 1.

```text
event: topic
data: {"topic":"Recursion","index":0,"items_generated":2}

```

##### `event: plan`

Emitted on successful completion after all topics are processed, merged, sanitized, and validated against the knowledge graph. `data` is the full validated `PlanResponse` JSON object (`student_id`, `course_id`, `items`, `_meta`), identical to `POST /api/v1/adaptive-plan`.

```text
event: plan
data: {"student_id":"student-42","course_id":"cs101","items":[{"topic":"Functions","priority":1,"prerequisite_chain":[],"explanation":"Understanding functions is fundamental.","explanation_source":"model","resources":[]},{"topic":"Recursion","priority":2,"prerequisite_chain":["Functions"],"explanation":"Recursion solves a problem through smaller cases of itself.","explanation_source":"model","resources":[]}],"_meta":{"subgraph_tuples":3,"topics_processed":1,"items_generated":2,"items_after_validation":2,"items_dropped":0,"llm_latency_ms":900,"total_latency_ms":920}}

```

##### `event: error`

Emitted when the reasoning pipeline fails after streaming begins (for example upstream failure, invalid model output, throttling, circuit breaker trip, or deadline expiration).

`data` is a JSON object with these fields:

- `error`: Error code string (such as `bad_gateway`, `service_unavailable`, or `gateway_timeout`).
- `details`: Human-readable error description.
- `status`: Integer HTTP status equivalent to the non-streaming route (such as `502`, `503`, or `504`).

```text
event: error
data: {"error":"bad_gateway","details":"upstream reasoning failed","status":502}

```

#### Example

```sh
curl -N -i -X POST http://localhost:8080/api/v1/adaptive-plan/stream \
  -H "X-Internal-Token: $AXIOM_INTERNAL_TOKEN" \
  -H "Content-Type: application/json" \
  -d '{
    "student_id": "student-42",
    "course_id": "cs101",
    "failed_topics": [
      "Recursion"
    ],
    "vark_profile": "visual"
  }'
```

Response stream:

```http
HTTP/1.1 200 OK
Content-Type: text/event-stream
Cache-Control: no-cache
X-Accel-Buffering: no
X-Request-ID: s8H21kNm3_Qwe874KLvOpq123Zt5Rb0YcXa7Dg4Jw2M
X-RateLimit-Limit: 50
X-RateLimit-Remaining: 49
X-RateLimit-Reset: 60

: keepalive

event: topic
data: {"topic":"Recursion","index":0,"items_generated":2}

event: plan
data: {"student_id":"student-42","course_id":"cs101","items":[{"topic":"Functions","priority":1,"prerequisite_chain":[],"explanation":"Reviewing pure functions and call stacks precedes recursion.","explanation_source":"model","resources":[{"title":"Functions Visualized","url":"https://example.com/functions","resource_type":"diagram"}],"resources_source":"model"},{"topic":"Recursion","priority":2,"prerequisite_chain":["Functions"],"explanation":"Mastering base cases and recurrence relations.","explanation_source":"model","resources":[{"title":"Recursive Tracing","url":"https://example.com/recursion","resource_type":"video"}],"resources_source":"model"}],"_meta":{"subgraph_tuples":3,"topics_processed":1,"items_generated":2,"items_after_validation":2,"items_dropped":0,"llm_latency_ms":840,"total_latency_ms":855}}

```

---

### GET /api/v1/tutor/student/:student_id/cognitive-graph

Computes a depth-1 concept neighborhood around failed topics for a learner, classifying concepts into `failed`, `learning`, `mastered`, or `unassessed`. A topic is `mastered` only if you list it in [`mastered`](#path-and-query-parameters); one with no evidence is `unassessed`.

- **Method**: `GET`
- **Path**: `/api/v1/tutor/student/:student_id/cognitive-graph`
- **Headers**: [Credential for the configured authentication mode](#authentication).

#### Path and Query Parameters

- **`student_id`** (path, required): Must match `^[A-Za-z0-9._:-]{1,128}$`. The route validates `student_id` and computes the graph from the supplied topics and curriculum alone.
- **`topics`** (query, required): Comma-separated list and/or repeated query parameters of failed topic names (for example `topics=Recursion&topics=Polymorphism`); both forms can be mixed into one collection. Canonical resolution and deduplication run before validating that the union has 1 to `MAX_FAILED_TOPICS` unique topics, and every topic must exist in the graph.
- **`mastered`** (query, optional): Comma-separated list and/or repeated query parameters of mastered topic names (for example `mastered=Functions&mastered=Variables`), canonically resolved and deduplicated before validating at most `MAX_MASTERED_TOPICS` unique topics.
  - Unknown topics return HTTP 422 `validation_error` naming `mastered`; exceeding `MAX_MASTERED_TOPICS` returns HTTP 400 `validation_error` naming `mastered`; overlap with `topics` returns HTTP 400 `validation_error` (`a topic must not be both failed and mastered: "TOPIC"`).
  - Precedence is `failed` > `mastered` > `learning` > `unassessed`. Without `mastered`, or with an empty `mastered=` or `mastered=,`, the answer is the same: no topic is `mastered`, and every returned topic that is neither failed nor a prerequisite of a failed one is `unassessed`.
  - Before 0.10.0, those topics had the state `mastered` in the answer to a call without the parameter. A client that relied on it can show `unassessed` as `mastered` for these calls, or send the topics it knows in `mastered`.
  - `mastered` travels in the URL, so it shares the [header size limit](configuration.md#header-size-limits) with the request line and headers. With 25-character ASCII names without spaces, plain commas and a short token, about 300 fit on `fiber` (or `net-http` over HTTP/2) and about 460 on `net-http` over HTTP/1.1. Each letter outside ASCII takes six bytes or more once percent-encoded.
  - Only mastered topics that are in the returned graph change the answer, so you can leave out the others. For longer lists, use `HTTP_LISTENER=net-http` over HTTP/1.1, up to the number above, or the MCP tool `get_cognitive_graph`.
- **`target_topic`** (query, optional): At most one occurrence is allowed, including empty occurrences; repeated parameters return HTTP 400 `validation_error` (`target_topic must not be repeated`).
  - A single non-empty value centers the depth-1 subgraph on that topic instead of all failed topics; a missing or single empty value centers on all requested topics.
  - Resolves canonically ([Node Naming](knowledge-graph.md#node-naming)) and must belong to the resolved `topics` union. Unknown non-empty values return HTTP 422 with a bounded quoted echo; known values outside `topics` return HTTP 400 `validation_error` (`target_topic must be one of topics`).

#### Responses

Inherits all-endpoint and protected `/api/v1/*` [Common Responses](#common-responses) (400 malformed request, 401, 403 for `graph:read`, 408, 413, 429, 431, 500, 503).

- **200 OK**: Cognitive shadow graph calculated and pruned of orphan nodes.
- **400 Bad Request** (additional causes): Invalid `student_id`, no non-empty topics supplied, more than `MAX_FAILED_TOPICS` unique `topics`, more than `MAX_MASTERED_TOPICS` unique `mastered` topics, topic in both `topics` and `mastered`, repeated `target_topic`, or known `target_topic` outside the resolved `topics` union (`target_topic must be one of topics`).
- **422 Unprocessable Entity**: Unrecognized topic in `topics`, `mastered`, or `target_topic`.

#### Example

```sh
curl -i "http://localhost:8080/api/v1/tutor/student/student-42/cognitive-graph?topics=Recursion&target_topic=Recursion" \
  -H "X-Internal-Token: $AXIOM_INTERNAL_TOKEN"
```

Response:

```http
HTTP/1.1 200 OK
Content-Type: application/json; charset=utf-8
X-Request-ID: fNcA126ed_poawgiDblg4oCmy_nm1WQGdCL5NjEGiB8
X-RateLimit-Limit: 50
X-RateLimit-Remaining: 49
X-RateLimit-Reset: 60

{
  "nodes": [
    {
      "id": "Dynamic Programming",
      "label": "Dynamic Programming",
      "cognitive_state": "unassessed"
    },
    {
      "id": "Functions",
      "label": "Functions",
      "cognitive_state": "learning"
    },
    {
      "id": "Merge Sort",
      "label": "Merge Sort",
      "cognitive_state": "unassessed"
    },
    {
      "id": "Recursion",
      "label": "Recursion",
      "cognitive_state": "failed"
    }
  ],
  "edges": [
    {
      "source": "Dynamic Programming",
      "target": "Recursion",
      "relation": "depends_on"
    },
    {
      "source": "Merge Sort",
      "target": "Recursion",
      "relation": "depends_on"
    },
    {
      "source": "Recursion",
      "target": "Functions",
      "relation": "depends_on"
    }
  ]
}
```

---

### GET /api/v1/topics

Lists curriculum topics sorted by concept name with direct prerequisites and direct dependents. Makes no model provider calls.

- **Method**: `GET`
- **Path**: `/api/v1/topics`
- **Headers**: [Credential for the configured authentication mode](#authentication).
- **Query Parameters**:
  - `q` (optional): Canonical substring filter matching concept names whose canonical form contains the canonical filter. If there is none, the filter ignores character width and the script of digits ([Node Naming](knowledge-graph.md#node-naming)). Omitting or leaving `q` empty returns all topics; no matches returns an empty array.
- **Request Body**: None

#### Responses

Inherits all-endpoint and protected `/api/v1/*` [Common Responses](#common-responses) (400 malformed request, 401, 403 for `graph:read`, 408, 413, 429, 431, 500, 503; no route-specific 400 errors).

- **200 OK**: Topics retrieved; direct prerequisites and dependents are distinct and sorted, including both `depends_on` and `is_a` relations.

#### Example

```sh
curl -i "http://localhost:8080/api/v1/topics?q=sort" \
  -H "X-Internal-Token: $AXIOM_INTERNAL_TOKEN"
```

Response:

```http
HTTP/1.1 200 OK
Content-Type: application/json; charset=utf-8
X-Request-ID: m1Z8vN2pQRk0TsVeRtGLjuuPm2qLVSzmkFDEe6UxwJ1
X-RateLimit-Limit: 50
X-RateLimit-Remaining: 49
X-RateLimit-Reset: 60

{
  "topics": [
    {
      "name": "Merge Sort",
      "prerequisites": [
        "Recursion"
      ],
      "dependents": []
    }
  ]
}
```

---

### GET /api/v1/topics/{topic}/path

Returns the full prerequisite chain in topological study order and direct dependents for a single topic. Makes no model provider calls.

- **Method**: `GET`
- **Path**: `/api/v1/topics/{topic}/path`
- **Headers**: [Credential for the configured authentication mode](#authentication).
- **Path Parameters**:
  - `topic` (required): Topic name to inspect, path-unescaped before canonical resolution across case, whitespace, Unicode composition, character width and the script of digits ([Node Naming](knowledge-graph.md#node-naming)).
- **Query Parameters**: None
- **Request Body**: None

#### Responses

Inherits all-endpoint and protected `/api/v1/*` [Common Responses](#common-responses) (400 malformed request, 401, 403 for `graph:read`, 408, 413, 429, 431, 500, 503; no route-specific 400 errors).

- **200 OK**: `prerequisite_chain` contains all transitive prerequisites in topological study order excluding the target topic; `dependents` lists direct dependents in alphabetical order.
- **422 Unprocessable Entity**: Topic not found in the knowledge graph (`validation_error` with quoted topic name details).

#### Example

```sh
curl -i http://localhost:8080/api/v1/topics/Recursion/path \
  -H "X-Internal-Token: $AXIOM_INTERNAL_TOKEN"
```

Response:

```http
HTTP/1.1 200 OK
Content-Type: application/json; charset=utf-8
X-Request-ID: p2Y7wM1oPQj9SrUeQsFKittOl1pKVRyljECDd5TwvI0
X-RateLimit-Limit: 50
X-RateLimit-Remaining: 49
X-RateLimit-Reset: 60

{
  "topic": "Recursion",
  "prerequisite_chain": [
    "Functions"
  ],
  "dependents": [
    "Dynamic Programming",
    "Merge Sort"
  ]
}
```

---

### POST /api/v1/topics/next

Lists the topics a learner can study now, given the topics the learner has mastered. Makes no model provider calls and stores nothing about the learner.

- **Method**: `POST`
- **Path**: `/api/v1/topics/next`
- **Headers**: `Content-Type: application/json` (optional parameters such as `charset=utf-8` allowed) and [credential for the configured authentication mode](#authentication). An `Idempotency-Key` header has no effect: the route has no replay, never returns 409, and does not validate the key.
- **Request Body**: JSON object with the optional fields below. Unknown, duplicate, and case-mismatched fields return 400 `invalid_request_body`, as on the adaptive plan route.

| Field | Type | Default | Rule |
|---|---|---|---|
| `limit` | integer | `20` | 1 to 100, inclusive. Otherwise 400 `validation_error` with details `limit must be between 1 and 100`. `null` means the default |
| `mastered_topics` | array of strings | none | At most `MAX_MASTERED_TOPICS` unique topics; the body limit of 64 KiB applies. An unknown topic returns 422 |
| `target_topics` | array of strings | the whole curriculum | At most `MAX_FAILED_TOPICS` unique topics. An unknown topic returns 422 |
| `vark_profile` | string | none | `visual`, `auditory`, `read_write` or `kinesthetic`. Any other value returns 400 `validation_error`. It selects [approved links](knowledge-graph.md#approved-links) and does not change the topics or their order |

An absent, `null`, or empty list means none. A list with only blank entries returns 400 `validation_error`. Names use [canonical matching](knowledge-graph.md#node-naming), so another spelling or a repeated topic counts once. A topic can appear in both lists.

#### Which topics are returned

A topic is returned when it is not mastered and all its direct prerequisites are mastered. A mastered topic does not make its prerequisites mastered, as in the adaptive plan route.

With `target_topics`, only the targets that are not mastered and all their transitive prerequisites are searched. A mastered target adds nothing.

The result is sorted by the number of unmastered direct dependents inside the search, largest first, then by topic name. The order is fixed and says nothing about which topic to study first.

`total` counts all matching topics before `limit` applies. Each entry in `topics` has the shape of `GET /api/v1/topics`: its direct prerequisites and dependents in the whole curriculum, sorted. Every list in the response is `[]` when empty, never `null`.

A topic with an [approved explanation](knowledge-graph.md#approved-explanations) also has `explanation`, the same text as in a plan. The field is absent for other topics.

A topic with [approved links](knowledge-graph.md#approved-links) also has `resources`, at most three links with the fields of a resource in a plan. The field is absent for other topics. With `vark_profile`, they are the links of a plan for this learning style: those that fit, or the first three of the topic if none does. Without it, they are the first three in the order of the curriculum file. The answer does not say when a topic has more.

#### Responses

Inherits all-endpoint and protected `/api/v1/*` [Common Responses](#common-responses) (400 malformed request, 401, 403 for `graph:read`, 408, 413, 429, 431, 500, 503). The route consumes one tenant unit per request and never returns 409, 502, or 504.

- **200 OK**: `topics` and `total`.
- **400 Bad Request**: `invalid_request_body` for malformed JSON, a non-object body, unknown or duplicate fields, a wrong type, or a null element. `validation_error` for an invalid `limit` or `vark_profile`, too many topics, or a list of only blank entries.
- **415 Unsupported Media Type**: `Content-Type` is missing or is not `application/json`.
- **422 Unprocessable Entity**: Unknown topic in `mastered_topics` or `target_topics` (`validation_error` with quoted topic names).

A canceled request returns its cancellation response even when the request also has a validation error.

#### Example

With `Variables`, `Objects`, and `Classes` mastered and `Design Patterns` as the target:

```sh
curl -i http://localhost:8080/api/v1/topics/next \
  -H "X-Internal-Token: $AXIOM_INTERNAL_TOKEN" \
  -H "Content-Type: application/json" \
  -d '{"mastered_topics":["Variables","Objects","Classes"],"target_topics":["Design Patterns"]}'
```

Response:

```http
HTTP/1.1 200 OK
Content-Type: application/json; charset=utf-8
X-Request-ID: ihB5hQW18Em5YQhnK_prISCdeHP6ekM5FOVdK_LJ2qs
X-RateLimit-Limit: 50
X-RateLimit-Remaining: 49
X-RateLimit-Reset: 60

{
  "topics": [
    {
      "name": "Abstract Classes",
      "prerequisites": [
        "Classes"
      ],
      "dependents": [
        "Interfaces"
      ]
    },
    {
      "name": "Inheritance",
      "prerequisites": [
        "Classes"
      ],
      "dependents": [
        "Polymorphism"
      ]
    }
  ],
  "total": 2
}
```

---

### POST /api/v1/topics/order

Lists everything a learner still has to study to reach the target topics, in study order. Send the failed topics as targets to get the order of a study plan without the texts and links of the model. Makes no model provider calls and stores nothing about the learner.

- **Method**: `POST`
- **Path**: `/api/v1/topics/order`
- **Headers**: As for [`POST /api/v1/topics/next`](#post-apiv1topicsnext). An `Idempotency-Key` header has no effect here either.
- **Request Body**: JSON object with the fields below. Unknown, duplicate, and case-mismatched fields return 400 `invalid_request_body`.

| Field | Type | Rule |
|---|---|---|
| `target_topics` | array of strings, required | 1 or more unique topics, at most the larger of `MAX_FAILED_TOPICS` and `MAX_MASTERED_TOPICS`, by default 500. An unknown topic returns 422 |
| `mastered_topics` | array of strings | At most `MAX_MASTERED_TOPICS` unique topics. Absent, `null`, and `[]` mean none. An unknown topic returns 422 |
| `vark_profile` | string | Selects approved links, as in `POST /api/v1/topics/next` |

The body limit of 64 KiB applies to both lists together. Blank entries, other spellings and repeated topics follow the rules of [`POST /api/v1/topics/next`](#post-apiv1topicsnext).

#### Order of the topics

- The targets keep the order of the request. Each comes after its prerequisites, which have the order of [`GET /api/v1/topics/{topic}/path`](#get-apiv1topicstopicpath). A topic appears once, at its first place.
- Mastered topics are left out, but their unmastered prerequisites stay.
- A target that is also mastered adds nothing, not even its unmastered prerequisites, as in `POST /api/v1/topics/next`. An adaptive plan refuses a topic in both lists with 400.

For the same topics, an adaptive plan has the same order. A plan can have fewer topics, because the model can leave out prerequisites. The [prompt budget](configuration.md#curriculum-prompt-budget) of a plan does not apply here.

Entries in `topics`, their approved links and empty lists have the same shape as in `POST /api/v1/topics/next`.

#### Responses

Inherits all-endpoint and protected `/api/v1/*` [Common Responses](#common-responses) (400 malformed request, 401, 403 for `graph:read`, 408, 413, 429, 431, 500, 503). The route consumes one tenant unit per request and never returns 409, 502, 504, or `curriculum_context_too_large`.

- **200 OK**: `topics`, which is empty when nothing is left to study.
- **400 Bad Request**: `invalid_request_body` for malformed JSON, a non-object body, unknown or duplicate fields, a wrong type, or a null element. `validation_error` for a missing or empty `target_topics`, an invalid `vark_profile`, too many topics, or a list of only blank entries.
- **415**, **422** and a canceled request: As for `POST /api/v1/topics/next`.

#### Example

With `Variables` and `Objects` mastered and `Interfaces` as the target:

```sh
curl -i http://localhost:8080/api/v1/topics/order \
  -H "X-Internal-Token: $AXIOM_INTERNAL_TOKEN" \
  -H "Content-Type: application/json" \
  -d '{"target_topics":["Interfaces"],"mastered_topics":["Variables","Objects"]}'
```

Response:

```http
HTTP/1.1 200 OK
Content-Type: application/json; charset=utf-8
X-Request-ID: R4qqBN_hsQIEXFyYtH0wDTd4-5EV1c2AQ3SHqheA9so
X-RateLimit-Limit: 50
X-RateLimit-Remaining: 49
X-RateLimit-Reset: 60

{
  "topics": [
    {
      "name": "Classes",
      "prerequisites": [
        "Objects"
      ],
      "dependents": [
        "Abstract Classes",
        "Inheritance"
      ]
    },
    {
      "name": "Abstract Classes",
      "prerequisites": [
        "Classes"
      ],
      "dependents": [
        "Interfaces"
      ]
    },
    {
      "name": "Interfaces",
      "prerequisites": [
        "Abstract Classes"
      ],
      "dependents": [
        "Design Patterns"
      ]
    }
  ]
}
```

---

### POST /api/v1/topics/check

A learner failed a topic, and nobody knows which prerequisite is missing. This route names one topic to test. Test the learner on it, add it to one of the two lists and ask again, until the gap is found. Makes no model provider calls and stores nothing about the learner: the two lists hold the whole state.

If the learner can simply tell you what they know, send that as `mastered_topics`; then no check is needed.

- **Method**: `POST`
- **Path**: `/api/v1/topics/check`
- **Headers**: As for [`POST /api/v1/topics/next`](#post-apiv1topicsnext). An `Idempotency-Key` header has no effect here either.
- **Request Body**: JSON object with the fields below. Unknown, duplicate, and case-mismatched fields return 400 `invalid_request_body`.

| Field | Type | Rule |
|---|---|---|
| `failed_topics` | array of strings, required | The topics that the learner failed, and every checked topic that the learner failed. 1 or more unique topics, at most the larger of `MAX_FAILED_TOPICS` and `MAX_MASTERED_TOPICS`, by default 500. An unknown topic returns 422 |
| `mastered_topics` | array of strings | The topics that the learner knows, and every checked topic that the learner passed. At most `MAX_MASTERED_TOPICS` unique topics. Absent, `null`, and `[]` mean none. An unknown topic returns 422 |

A topic in both lists returns 400. The body limit of 64 KiB applies to both lists together. Blank entries, other spellings and repeated topics follow the rules of [`POST /api/v1/topics/next`](#post-apiv1topicsnext).

#### What counts as known

- This assumes that a learner who knows a topic also knows its prerequisites. The other topic routes do not assume this. `known_topics` shows every topic taken for known.
- A topic in `failed_topics` never counts as known. A mastered topic that requires it, at any depth, still counts as known itself, but is no proof of its other prerequisites.
- One wrong answer leads to the wrong place. Use a short test for each check, for example two of three questions right, not a single question.

#### Which topic comes next

1. The search looks at the failed topic with the fewest prerequisites that are not known, and with equal numbers at the first by name. A failed topic therefore comes before the failed topics that require it.
2. If all prerequisites of this topic are known, it is `start_with`.
3. Otherwise `check` is the one of its open prerequisites that leaves the fewest open topics, whatever the answer is. With equal numbers it is the first by name. If many prerequisites do not require each other, a passed check settles only one of them, and more checks are needed.

#### After the gap is found

- `start_with` is only the first topic to study. The study order with `known_topics` as `mastered_topics` lists everything that is left.
- For an [adaptive plan](#post-apiv1adaptive-plan), send only the topics that the learner failed at the start as `failed_topics`, and `known_topics` as `mastered_topics`. The failed checks are prerequisites of these topics, so the plan has them anyway. Sending them too gives the same topics, but can cost model calls for each, and a plan accepts at most `MAX_FAILED_TOPICS`.
- To look for the next gap once the learner has learned `start_with`, move it from `failed_topics` to `mastered_topics` and ask again.
- If the learner later fails a topic of `known_topics`, an earlier check was misleading. Add the topic to `failed_topics`, remove it from `mastered_topics` if it is there, because a topic in both lists returns 400, and ask again. The search then goes on below it.

#### Responses

Inherits all-endpoint and protected `/api/v1/*` [Common Responses](#common-responses) (400 malformed request, 401, 403 for `graph:read`, 408, 413, 429, 431, 500, 503). The route consumes one tenant unit per request and never returns 409, 502, 504, or `curriculum_context_too_large`.

- **200 OK**: All four fields are always present, and exactly one of `check` and `start_with` is an object.
  - `check`: The topic to test next, with its direct `prerequisites` and `dependents`. `null` once the gap is found.
  - `start_with`: The failed topic to begin with, in the same form. `null` while there is a topic to check.
  - `open_count`: How many topics can still be the gap below the failed topic in question. 0 once the gap is found.
  - `known_topics`: All prerequisites of the failed topics that count as known, sorted by name. Send them as `mastered_topics` to [`POST /api/v1/topics/order`](#post-apiv1topicsorder) or to an adaptive plan to leave them out. Those routes accept at most `MAX_MASTERED_TOPICS` topics.
- **400 Bad Request**: `invalid_request_body` for malformed JSON, a non-object body, unknown or duplicate fields, a wrong type, or a null element. `validation_error` for a missing or empty `failed_topics`, too many topics, a list of only blank entries, or a topic in both lists.
- **415**, **422** and a canceled request: As for `POST /api/v1/topics/next`.

#### Example

With the example curriculum `examples/graphs/computer-science.json`, a learner failed `HTTPS`. The learner passes the checks of `Sockets` and `IP Addressing` and fails those of `HTTP` and `TCP`:

| Call | `failed_topics` | `mastered_topics` | `check` | `open_count` |
|---|---|---|---|---|
| 1 | `HTTPS` | | `Sockets` | 18 |
| 2 | `HTTPS` | `Sockets` | `IP Addressing` | 9 |
| 3 | `HTTPS` | `Sockets`, `IP Addressing` | `HTTP` | 3 |
| 4 | `HTTPS`, `HTTP` | `Sockets`, `IP Addressing` | `TCP` | 1 |
| 5 | `HTTPS`, `HTTP`, `TCP` | `Sockets`, `IP Addressing` | `null` | 0 |

The fourth call:

```sh
curl -i http://localhost:8080/api/v1/topics/check \
  -H "X-Internal-Token: $AXIOM_INTERNAL_TOKEN" \
  -H "Content-Type: application/json" \
  -d '{"failed_topics":["HTTPS","HTTP"],"mastered_topics":["Sockets","IP Addressing"]}'
```

Response:

```http
HTTP/1.1 200 OK
Content-Type: application/json; charset=utf-8
X-Request-ID: R4qqBN_hsQIEXFyYtH0wDTd4-5EV1c2AQ3SHqheA9so
X-RateLimit-Limit: 50
X-RateLimit-Remaining: 46
X-RateLimit-Reset: 60

{
  "check": {
    "name": "TCP",
    "prerequisites": [
      "IP Addressing",
      "Sockets"
    ],
    "dependents": [
      "Database Replication",
      "HTTP",
      "Network Congestion",
      "TLS"
    ]
  },
  "start_with": null,
  "open_count": 1,
  "known_topics": [
    "Bitwise Operations",
    "Computer Networks",
    "Data Types",
    "IP Addressing",
    "Interprocess Communication",
    "Memory Allocation",
    "Network Layers",
    "Number Systems",
    "Operating Systems",
    "Pointers",
    "Processes",
    "Sockets",
    "Synchronization",
    "Threads",
    "Variables"
  ]
}
```

In the answer to the fifth call, `start_with` is `TCP` and `check` is `null`. With its `known_topics` as `mastered_topics`, the study order for `HTTPS` is `TCP`, `HTTP`, `TLS`, `HTTPS`, instead of all 19 topics.

---

### GET /swagger/*

Serves the Swagger 2.0 interactive UI at `/swagger/index.html`, asset files, and the startup-rendered OpenAPI specification at `/swagger/doc.json` when `SWAGGER_ENABLED=true`.

- **Method**: `GET`
- **Path**: `/swagger/index.html`, `/swagger/doc.json`, and assets
- **Auth**: None (public; bypasses authentication and rate limiting; inherits all-endpoint [Common Responses](#common-responses) 400, 408, 413, 431)
