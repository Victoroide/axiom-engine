# Operations Runbook

This guide covers monitoring, diagnosis and incident response for production deployments of AxiomEngine.

## Circuit Breaker Trips

Each process has one in-memory circuit breaker (`gobreaker`) for its configured backend, shared by all topics and callers. After three consecutive failed calls the breaker trips from `Closed` to `Open`. Failures that count include throttling (429, `ThrottlingException`, `ModelNotReadyException`), `LLM_TIMEOUT` deadlines, 408, 5xx and transport errors, a proxy that refuses with 429, 408 or 5xx, and credential failures (`Unspecified error code: 2`).

### Symptoms and Behavior

- The three failures must fall into one counting window of four times `LLM_TIMEOUT`, at least 30 seconds. With plans that come one after the other, the breaker opens at the latest with the sixth that times out, if the pauses are shorter than a third of `LLM_TIMEOUT`. With longer pauses it can stay `Closed` during an outage: look for `planner.failed`.
- The breaker stays `Open` for 15 seconds.
- A topic acquires a concurrency permit before it checks the breaker. If the breaker is still open then, it rejects the topic without dispatching the planner. The JSON plan route returns HTTP 503 `service_unavailable` with `Retry-After: 15`.
- If `LLM_QUEUE_TIMEOUT` expires first while the request is active, the route returns HTTP 503 `service_unavailable` with `Retry-After: 1` for [queue saturation](#queue-saturation).
- The breaker does not count cancellation, unusable model output, rejection by the provider or, with any other status, by a proxy, a planner panic, and a call that `REQUEST_TIMEOUT` cut because its topic started late. [Circuit Breaker Settings](architecture.md#circuit-breaker-settings) has the exact errors.
- After the 15 seconds, the breaker enters `Half-Open` and allows two probe requests. If both succeed, it returns to `Closed`. If either fails, it trips to `Open` for another 15 seconds. While the breaker is half-open, a plan sends one topic at a time, so the first plan after an outage takes longer. If its topics then do not fit in `REQUEST_TIMEOUT`, the plan ends with HTTP 504, and a later plan recovers.
- While the breaker is half-open and both probe slots are taken, the JSON plan route returns HTTP 503 `service_unavailable` with `Retry-After: 1`.

### Telemetry Signals

- **Metric**: `axiom_circuit_breaker_state` gauge transitions: `0` (Closed), `1` (Half-Open), `2` (Open).
- `http_server_requests_total{route="/api/v1/adaptive-plan",status="503"}` counts JSON plan responses with 503, including breaker rejections and queue timeouts.
- **Log**: Structured warning record with message `circuit_breaker.state_change`, logging `name="llm"`, `from`, and `to`.
- **Log**: Structured warning record `planner.failed` for each failed model call, with `outcome`, optional `reason`, `exception` or `status`, `request_id`, `topic`, and `duration_ms` (see [Log format](deployment.md#log-format)).

### Diagnostic and Mitigation Steps

1. Check recent `planner.failed` warning records first. [`axiom-server check-model`](configuration.md#model-provider-settings) makes one model call and prints the same words:

| `planner.failed` shows | Check first |
|---|---|
| `status` 401 or 403, `AccessDeniedException`, `credentials` | API key or AWS credentials, and the permission for the model. A proxy that does not allow an `http://` address gives 403 too. With `aws-bedrock`, `credentials` can also mean a value that the AWS SDK refuses, in an `AWS_` variable or in the selected profile, such as `retry_mode = legacy`, and 403 a clock of the host that is minutes wrong |
| `status` 400 or 404, `ResourceNotFoundException`, `ValidationException` | `LLM_MODEL`, `LLM_BASE_URL`, `AWS_REGION`, `LLM_MAX_OUTPUT_TOKENS`, which can be above the maximum of the model, and [`LLM_REASONING_EFFORT`](configuration.md#reasoning-effort), whose value the model can refuse. With `google-ai`, a wrong `GOOGLE_API_KEY` also gives 400. With `LLM_BASE_URL`, also check `LLM_PROVIDER`: `openai` and `openai-generic` [send different fields](configuration.md#model-provider-settings) |
| `status` 301 to 308 | `LLM_BASE_URL`: the server sends requests to [another address](configuration.md#connections-to-the-provider). Use that address |
| `status` 402 | Credit and billing of the provider account |
| `status` 407 | User and password of the [proxy](configuration.md#connections-to-the-provider) in `HTTP_PROXY` or `ALL_PROXY`, for an `http://` address. For an `https://` address see `proxy` |
| `throttled`, `ServiceQuotaExceededException` (outcome `rejected`) | Quota of the provider, then `LLM_MAX_CONCURRENCY` |
| `status` 500 or higher, `InternalServerException`, `ServiceUnavailableException`, `ModelTimeoutException`, `ModelErrorException` | Status page or log of the provider. A model server of your own can answer 503 while it loads the model: try again when it is ready. For an `http://` address behind a proxy, 502, 503 or 504 can also come from the proxy, when it does not reach the model server |
| `connection` | `LLM_BASE_URL`, DNS, outbound network, and the [proxy](configuration.md#connections-to-the-provider). With `aws-bedrock`, also the region: no source has one, or the metadata of the instance did not answer. A `duration_ms` near 10,000 means that no connection opened within the fixed 10 seconds. With a longer one, the connection can have broken during the answer: check the log of the model server and the time limit of a proxy in between. In a container with an AWS role, also the credential endpoint |
| `proxy` | The [proxy](configuration.md#connections-to-the-provider) refused to open the connection to an `https://` address, with the HTTP status in `status`: 407 means that its user or password is missing or wrong, 403 that it does not allow the host or the port, for example because it allows only port 443, and 502, 503 or 504 usually that it did not reach the model server: check the host in `LLM_BASE_URL`, or the region with `aws-bedrock`. Check the log of the proxy. A refusal of the model server itself, after the connection is open, has no `reason` |
| `tls` | The certificate of the model server cannot be verified: check the CA certificates of the host, `SSL_CERT_FILE` for an internal authority, or `AWS_CA_BUNDLE` with `aws-bedrock`, and that the certificate names the host in `LLM_BASE_URL` ([Connections to the provider](configuration.md#connections-to-the-provider)) |
| `token_limit` | Number of prerequisites of the topic, and `LLM_MAX_OUTPUT_TOKENS`, which also covers the reasoning of a model that reasons. Lower [`LLM_REASONING_EFFORT`](configuration.md#reasoning-effort), or raise `LLM_TIMEOUT` and `REQUEST_TIMEOUT` with the limit. If `check-model` prints fewer `output_tokens` than `llm_max_output_tokens`, the context of the model server was full instead: give it a larger one, for example with `--ctx-size` in llama.cpp |
| `unfinished_reply` | The provider ended the reply before it was complete: check its content filter or guardrail against the topic names, then the context window of the model. With `openai` and `LLM_BASE_URL`, also whether the server ends a complete reply with `stop` |
| `unreadable_reply` | The model: its reply was not the requested JSON. A reply that a filter ended before its first text can look the same |
| `deadline` | With a `duration_ms` below `LLM_TIMEOUT`, `REQUEST_TIMEOUT` ended the call: raise it, or send fewer topics in one plan. Otherwise `LLM_TIMEOUT`, the load of the model server, and whether the model reasons before it answers, which [`LLM_REASONING_EFFORT`](configuration.md#reasoning-effort) sets |
| `error` | `LLM_BASE_URL`: the answer was not one of a model API |

2. Check provider service status (for Bedrock, in `AWS_REGION`) and verify outbound network egress and DNS resolution.
3. Review recent access logs (`http.access`) and request failure logs (`request.failed`) for caller-visible errors.
4. Ensure upstream quota limits have not been reached (see [Bedrock Throttling](#bedrock-throttling)).

## Planner Panics

The reasoning service recovers a panic in a running planner call and logs `planner.panic` at `ERROR`. [Log format](deployment.md#log-format) has the fields of the record.

A panic in the code around the planner call of a topic fails the plan in the same way and cancels the other topics, but its record is `panic.recovered`. `planner.panic` always means that the model call itself panicked.

A panic later in the plan, for example in a link check, also logs `panic.recovered`. Only a panic in the network dial of a link check that has already timed out leaves no record: the plan continues without that link. A stream ends with the same `error` event as below, and an MCP tool returns `internal_error`. If the code that writes the event stream panics, the service cancels the generation and closes the stream, possibly without a final event.

When a recovered panic determines the plan failure, the process keeps serving and the caller sees:
- JSON route: HTTP 500 `internal_error`.
- An open, connected SSE stream: HTTP 200 stays, followed by a terminal `error` event with `internal_error` and `status=500`.
- MCP, over stdio and in `mcp-http`: an `internal_error` tool error.

The breaker excludes a panic received while the call context is active (see [Circuit Breaker Trips](#circuit-breaker-trips)).

If a dispatched topic's context expires or is canceled before the service accepts the planner result, that topic returns the context error even if its panic result is ready:
- The breaker records a deadline as a failure and cancellation as an exclusion.
- The first error returned by any topic determines the plan response and cancels sibling topic contexts.
- If a canceled planner later panics, the service still logs the panic and releases its permit as the call unwinds.

## Bedrock Throttling

When inbound request rates or concurrent token throughput exceed Amazon Bedrock service quotas, Bedrock returns HTTP 429 (`ThrottlingException`).

### Symptoms and Behavior

- The service classifies throttled Bedrock responses and returns HTTP 503 `service_unavailable` with header `Retry-After: 5`.
- Throttled calls count as breaker failures. Three in a row open the breaker (see [Circuit Breaker Trips](#circuit-breaker-trips)).

### Telemetry Signals

- **Metric**: `axiom_llm_calls_total{outcome="throttled"}` increments for each throttled invocation.
- **Metric**: `http_server_requests_total{route="/api/v1/adaptive-plan",status="503"}` increments.
- **Log**: `planner.failed` at `WARN` with `outcome="throttled"` (and `exception="ThrottlingException"` or `status=429`), alongside `request.failed` at `WARN` with `error_class="service_unavailable"`.

### Diagnostic and Mitigation Steps

1. Inspect AWS Service Quotas in the AWS Console for Amazon Bedrock foundation model invocation quotas (Tokens Per Minute and Requests Per Minute).
2. Tune `LLM_MAX_CONCURRENCY` to cap simultaneous upstream calls below provisioned Bedrock account quotas.
3. Review `AWS_MAX_ATTEMPTS` in the environment; high retry limits inside SDK provider layers can amplify throttling backpressure.
4. If sustained workload requires higher throughput, request a Bedrock quota increase or scale workloads across additional AWS regions.

## Queue Saturation

AxiomEngine limits concurrent planner calls in each HTTP, stdio MCP or `mcp-http` process with a bounded semaphore (`LLM_MAX_CONCURRENCY`). When all slots are busy, topic planning tasks wait in a FIFO queue. Defaults are in [Planner and request limit settings](configuration.md#planner-and-request-limit-settings).

### Symptoms and Behavior

- A planning topic that waits longer than `LLM_QUEUE_TIMEOUT` is evicted from the queue and fails.
- The JSON plan route returns HTTP 503 `service_unavailable` with `Retry-After: 1`.
- An active SSE stream keeps HTTP 200 and reports the queue failure in a terminal `error` event with `error` set to `service_unavailable` and `status` set to `503`. The `Retry-After` header applies to the JSON route.
- The MCP plan tool, over stdio and in `mcp-http`, sets `isError` to `true` and returns `error` set to `service_unavailable` and `details` as JSON text.
- After dispatch, a deadline or cancellation can end the service's wait while the planner is still running. The slot stays occupied until the planner returns or unwinds after a panic.
- The provider may keep processing and charging for a call after the wait ends. See [Cost Controls](#cost-controls).

### Telemetry Signals

- `axiom_llm_queue_wait_seconds` records wait durations. `axiom_llm_queue_timeouts_total` counts waits that exhaust the queue deadline.
- `axiom_llm_inflight` counts local planner calls occupying slots. `axiom_llm_inflight_after_cancel` counts the subset still running after cancellation or a deadline, without labels.
- `http_server_requests_total{route="/api/v1/adaptive-plan",status="503"}` increments for unavailable responses.

### Diagnostic and Mitigation Steps

1. Compare `axiom_llm_inflight` against `LLM_MAX_CONCURRENCY`. If the gauge stays at the limit, check `axiom_llm_inflight_after_cancel` to see how many slots are still occupied after callers stopped waiting.
2. Check queue wait and timeout metrics alongside `axiom_circuit_breaker_state`. Queue timeouts indicate admission pressure. An open breaker rejects work after it acquires a slot.
3. Check provider latency and quotas before increasing local limits or adding replicas.
4. Compare the load with what the process can manage: about `LLM_MAX_CONCURRENCY` × 60 / (seconds per call) model calls a minute, for example 480 with the default of 16 and calls of 2 seconds. `RATE_LIMIT_MAX` and tenant quotas count requests, not model calls: a plan counts once and makes one call for each failed topic, several for a [long topic](configuration.md#long-topics), or none for a topic without a [missing text](knowledge-graph.md#approved-explanations).
5. If waits time out while the provider has capacity left, raise `LLM_MAX_CONCURRENCY` first, as far as the provider quota allows for all processes together. With Ollama, leave it at its default, see [Settings in `.env`](deployment.md#settings-in-env). When you raise `RATE_LIMIT_MAX`, check `LLM_MAX_CONCURRENCY` again. A longer `LLM_QUEUE_TIMEOUT` can avoid some timeouts, but callers wait longer.

### Replica concurrency budget

Add the `LLM_MAX_CONCURRENCY` limits of all running HTTP, stdio MCP and `mcp-http` processes to get the fleet's local planner concurrency ceiling. Two processes with limits of 2 and 3 can admit five calls at once. Provision shared provider capacity for those five calls plus any additional replicas active during a rolling update. Allow for the expected provider request and token rates, including retries.

To enforce a lower fleet-wide ceiling, use a shared outbound gateway that limits planner calls across processes through upstream completion, or a provider quota that enforces concurrent calls. One inbound plan request can fan out into multiple planner calls.

## Study Order Without a Plan

When a plan ends with HTTP 422 `curriculum_context_too_large`, 502, 503 or 504, the caller can still show the learner what to study:

1. Send the `failed_topics` of the plan as `target_topics`, with the same `mastered_topics`, to [`POST /api/v1/topics/order`](api.md#post-apiv1topicsorder). In MCP, call the tool `get_study_order`.
2. Show the topics. Only those with an [approved explanation](knowledge-graph.md#approved-explanations) have a text.

Neither the route nor the tool calls a model, so an open breaker, a full queue and the prompt budget do not affect them. A 503 because of rate-limit storage, access token keys or shutdown affects them too. In verified mode both need the scope `graph:read`; a token with only `plan:generate` gets 403.

If a learner knows more than `mastered_topics` says, a smaller plan can fit. [`POST /api/v1/topics/check`](api.md#post-apiv1topicscheck) and the tool `get_topic_to_check` find out what the learner knows, one test at a time. Send the `known_topics` of the last answer as `mastered_topics` of the plan. Both need the same scope and call no model either.

## HTTP Rate-Limit Storage

The `/api/v1` routes apply a sliding-window budget per client IP after authentication. Redis shares the budgets across replicas.

- With verified authentication and tenant quotas enabled, the IP layer admits the request before the issuer-and-tenant layer charges it.
- Stdio MCP bypasses HTTP rate limiting.
- The [remote MCP endpoint](#remote-mcp-endpoint) uses the same IP and tenant budgets.
- The key of an IP budget is `axiom:rate:<window>:<address>`, for example `axiom:rate:1m0s:192.0.2.10` or `axiom:rate:1m0s:2001:db8::/64`. A changed `RATE_LIMIT_WINDOW` therefore applies from the next request. Services share a budget only if their windows are the same.
- Each key expires by itself, at most two windows after the last request that counted.

If Redis cannot make a rate-limit decision, the API returns HTTP 503 `service_unavailable` with `Retry-After: 1` before dispatch. Look for `storage.failed` with `operation=rate_limit.consume` or `operation=tenant_quota.consume`. Its [`error_class`](deployment.md#log-format) names the reason, such as `permission`, `memory` or `connection`. Local health probes can still succeed during the outage. [Replicas and shared storage](deployment.md#replicas-and-shared-storage)

## Curriculum Rollout

Before you start each HTTP or MCP replica, set `GRAPH_RELOAD_ENABLED=true` and point `GRAPH_FILE` at a readable local regular file. Reload is supported on Linux and macOS. Set `LOG_LEVEL=info` or `debug` to see the active revision during rollout. HTTP and remote MCP write logs to stdout. Stdio MCP writes them to stderr.

1. Stage the replacement beside `GRAPH_FILE` on the same filesystem and make it readable by the serving process. Run `axiom-server validate-graph <staged-file>` and record the SHA-256 of the staged file. Retain the preceding file for rollback.
2. Atomically rename the staged file over `GRAPH_FILE`. Distribute the same bytes. After its file is in place, send `kill -HUP <pid>` to **each** enabled replica. Operators or the deployment system own both steps. A replica without `GRAPH_RELOAD_ENABLED=true` shuts down on this signal. For a container, the command is `docker kill --signal=HUP <container>`, and the directory of the file must be mounted, not the file alone. A file mounted alone does not follow a rename: the reload then reports `unchanged` on Linux and `failed` with `not_found` in Docker Desktop on a Mac, and the old curriculum stays. In that case start the container again.
3. Within **60 seconds from the start of the fleet rollout**, verify that each serving replica reports the expected `graph_revision` in its `graph.reload` log. If any replica still differs at the deadline, stop the rollout and drain it, or restore the previous file by rename and signal the affected replicas.

Versions before 0.9.0 refuse a file with [approved links](knowledge-graph.md#approved-links). Upgrade every replica before you add the first link, and keep a file without links for a return to an older version. Versions up to 0.11.0 refuse a file with [approved explanations](knowledge-graph.md#approved-explanations), so the same holds for the first text.

The revision is the SHA-256 of the complete file, including whitespace. The `graph.reload` record reports one of these outcomes:
- `loaded` at startup.
- `published` after a successful swap.
- `unchanged` for identical bytes.
- `failed` when the replacement cannot be loaded or validated. `error_class` names the reason:
  - `not_found`: there is no file at `GRAPH_FILE`.
  - `permission`: the serving process may not read it.
  - `not_regular`: it is a directory, a pipe or another special file.
  - `too_large`: it has more than 8388608 bytes.
  - `unreadable`: opening or reading it failed for another reason.
  - `invalid`: its content breaks a [validation rule](knowledge-graph.md#validation-rules). `validate-graph` names the rule and the line.
- `canceled` when shutdown interrupts a load.

Each record includes the active revision and cumulative `published_total` and `failed_total` counts. Records omit the file path, curriculum contents and raw errors. The HTTP API with `METRICS_ENABLED=true` and remote MCP with `MCP_METRICS_ADDR` also expose the unlabeled counters `axiom_graph_reload_success_total` and `axiom_graph_reload_failure_total`.

Shutdown cancels any active reload as soon as draining starts and waits for the loader to release its file within the existing shutdown deadline.

A missed signal or invalid replacement can leave the previous revision serving indefinitely. Each request keeps the snapshot it started with. Successful JSON responses retained for idempotency can still replay their original bytes until their original TTL expires, so a stored plan keeps the links that it was made with: approved links that you have removed since, and links of the model for a topic that had no approved links yet. It keeps its explanations too: if you correct a text, a retry with an old `Idempotency-Key` gets the old one until `IDEMPOTENCY_TTL` ends, and a request with a new key gets the new one.

To return to startup-only loading, disable `GRAPH_RELOAD_ENABLED` and restart the processes. A rolling restart can also activate a replacement.

## Region and Credential Resolution

AxiomEngine sends requests to Bedrock with the AWS SDK for Go, which looks for credentials in the order of [AWS Bedrock settings](configuration.md#aws-bedrock-settings). The region comes from the environment, the profile or the metadata of the instance, unless `BEDROCK_REQUIRE_EXPLICIT_REGION=true` fixes it at startup.

### Symptoms and Behavior

- **Region source and lifetime**: Startup logs `llm.region.unresolved` when it finds no static region source. In default mode, a later call can use another region if the environment, profile file or metadata reply changes. See [Region Resolution](configuration.md#region-resolution).
- **IMDS latency**. If a Bedrock call needs a region and the environment and selected profile provide none, the service tries IMDSv2. Lookup time depends on the metadata endpoint and the call deadline. The search for credentials can also contact metadata when it needs credentials. [AWS SDK support for IMDS credentials](https://docs.aws.amazon.com/sdkref/latest/guide/feature-imds-credentials.html).
- **Credential Errors**: Missing credentials, or a profile, role or credential process that fails, give `outcome="unavailable"` and `reason="credentials"`; repeated failures open the breaker. Credentials that AWS refuses, such as an expired token, give `outcome="rejected"` with `status` 403 or `exception="AccessDeniedException"` and do not open it. Both return HTTP 502 `bad_gateway` (see [Circuit Breaker Trips](#circuit-breaker-trips)).

### Diagnostic and Mitigation Steps

1. Define `AWS_REGION` explicitly to avoid relying on IMDS for region resolution. Set `BEDROCK_REQUIRE_EXPLICIT_REGION=true` to fail startup when the region is missing or malformed and to keep that region for every call. Restart the process to change a pinned region.
2. Confirm the startup record `server.started` reports the expected `aws_region_source` (`AWS_REGION`, `AWS_DEFAULT_REGION`, `profile:<name>`, or `""`).
3. For container deployments on ECS or Kubernetes (EKS), ensure task roles or IAM Roles for Service Accounts (IRSA) provide required permissions (`bedrock:InvokeModel`) for model `amazon.nova-micro-v1:0`.
4. For detailed credential resolution mechanics, see [Configuration: AWS Credential Resolution](configuration.md#aws-credential-resolution).

## HTTP authentication

Use the startup record's `auth` field to confirm the HTTP mode. Shared mode reports `token` or `token+previous`. Verified mode reports `verified`, or `verified+untyped` if it accepts [tokens without a type](configuration.md#tokens-without-a-type). [Shared-token rotation](deployment.md#token-rotation) · [Verified access tokens](deployment.md#verified-access-tokens)

For a verified HTTP 401, read `token_check` in the access record. It names the first of the [access token requirements](configuration.md#access-token-requirements) that the token does not meet, so correct one, try again and read the next one:
- `missing`: confirm that the client sends one `Authorization: Bearer` header and no `X-Internal-Token`, and that no proxy removes it.
- `type`: let the issuer write `at+jwt`. If it cannot, see [Tokens without a type](configuration.md#tokens-without-a-type).
- `key`: if the issuer published the signing key recently, look for `auth.key_refresh_failed` too, because a failed refresh can leave the cached set without that key.
- `expired` or `time` with a new token: compare the clocks of the service and the issuer.

A 403 indicates a verified access token that lacks the operation's required scope. [Route scopes](api.md#verified-mode)

An HTTP 503 with details `access token keys temporarily unavailable` means that the service has no unexpired key set with a usable key, so it checked no token. Look for `auth.key_refresh_failed` and use its `error_class`:
- `timeout` or `connection`: confirm the service can reach the host in `AXIOM_AUTH_JWKS_URL` over HTTPS.
- `proxy`: a proxy refused to open the connection, with the HTTP status in `status`. 407 means that its user or password is missing or wrong, 403 that it does not allow the host or the port, and 502, 503 or 504 usually that it did not reach the host in `AXIOM_AUTH_JWKS_URL`. Check the log of the proxy.
- `tls`: the connection opened, but the TLS handshake failed. The service cannot verify the certificate of the host, for example because a private authority signed it, or the address does not speak TLS.
- `status`: the URL answered with the HTTP code in `status` instead of 200. Check the URL. Redirects are not followed.
- `key_set`: the answer is not a valid key set, it exceeds 64 KiB or 64 keys, or it has no key that the service can use. A usable key is a public signing key with a `kid` for an algorithm in `AXIOM_AUTH_ALGORITHMS`: RSA with 2048 to 4096 bits for `RS256`, P-256 for `ES256`.

At `WARN`, requests still succeed with the cached keys for `keys_valid_seconds`. At `ERROR`, no usable keys are left. Service resumes with the first successful refresh, without a restart. [Record fields](deployment.md#log-format)

## Remote MCP endpoint

`axiom-server mcp-http` writes JSON records to standard output:
- `server.started` reports the settings in use, and `llm.region.unresolved` warns when Bedrock finds no static AWS region. [Log format](deployment.md#log-format)
- `mcp.listening` confirms the bound address.
- `mcp.access` records each request.
- `auth.key_refresh_failed` reports a failed key refresh. [HTTP authentication](#http-authentication)
- `redis.client_failed` reports that the Redis client cannot open a connection. [Log format](deployment.md#log-format)
- `mcp.metrics_listening`, `mcp.metrics_off` and `mcp.metrics_failed` report the metrics listener. [Remote MCP metrics](deployment.md#remote-mcp-metrics)
- `llm.api_key.plaintext` warns at startup that an API key goes to an `http://` address. [Model provider settings](configuration.md#model-provider-settings)
- `server.failed` names a setting that stopped startup.
- An error of the MCP library appears at `ERROR` with its text as `msg` and no other field, for example `jsonrpc2 internal error`. The library writes no other records.

An access record holds the request ID, HTTP method, route (`/mcp`, `metadata` or `unmatched`), status, duration and client IP. Once the token is verified and the operation is recognized, it also holds `rpc_method` and, for a tool call, `tool`, and `older_revision: true` marks a request of an [older client](mcp.md#older-clients). Requests then denied for scope or quota hold these fields too, so read `status` to see the outcome. With status 429, `reason` tells which budget ran out: `address` or `tenant`. With status 401, `token_check` tells [why the token was refused](#http-authentication). It never holds tokens, issuer, tenant or caller values.

`client_disconnected: true` marks an answer that did not reach the client, because a write failed or the client left before the answer was written:

- Unlike the field of `http.access` ([Log format](deployment.md#log-format)), it covers every answer and not only streams, so it also marks a client that leaves during a large answer or stops reading until the write timeout.
- A deadline or a shutdown alone does not set it, but a shutdown that closes the connection during the answer does. Such a request also counts in `http_server_requests_total`, but `/metrics` stops at the same time, so only the record shows it.
- A client that closes only its sending side counts as one that left, and its call is canceled.
- Over HTTP/2, a client that closes just as the last bytes arrive can be marked although it has them.
- A JSON answer of up to about 4 KB is sent after the record is written, so a failure to send it is not recorded.

The answer has the same request ID in its `X-Request-ID` header, and so have the spans of a tool call and the records `planner.failed`, `planner.panic`, `panic.recovered`, `stage.validation`, `stage.output` and `mcp.tool`. A failed tool call is an HTTP 200 answer. Its error names the kind of failure, and if a model call failed, `planner.failed` with this ID gives the cause. The server makes the ID and ignores an `X-Request-ID` that the client sends.

| Status | Meaning and first check |
|---|---|
| 400 with a JSON-RPC error | A header disagrees with the body, the protocol version is unsupported, the request `id` is not valid, or the method or tool is not served. |
| 400 `invalid_request` | The credentials are malformed. Confirm the client sends one `Authorization: Bearer` header with one token and no `X-Internal-Token`. |
| 401 with `Bearer resource_metadata=...` | No bearer token arrived. Confirm the client sends `Authorization: Bearer` and that no proxy removes it. |
| 401 with `error="invalid_token"` | The token failed verification. `token_check` in `mcp.access` names the check. See the notes below. |
| 403 `forbidden` | The `Host` is not the public authority, or the `Origin` is repeated or missing from `MCP_ALLOWED_ORIGINS`. |
| 403 `insufficient_scope` | The token lacks the scope named in the challenge. A discovery or listing request needs `graph:read` or `plan:generate`. |
| 408, 413 | The body did not arrive within the read timeout or the client canceled the request (408), or the body exceeds its [limit](mcp.md#limits) (413). |
| 429 | The client IP budget or the issuer and tenant budget is spent, and `reason` in `mcp.access` says which (`address` or `tenant`). See the notes below. |
| 503 | Redis could not decide (`storage.failed`), the token could not be checked (`auth.key_refresh_failed`), a large request waited too long for others ([limits](mcp.md#limits)), or the process is draining. Retry after `Retry-After`. |

- For `invalid_token` with the `token_check` `audience`, the audience must be exactly `MCP_PUBLIC_URL` and not the API audience. For the other words, see [HTTP authentication](#http-authentication).
- A tenant denial (429) carries `X-RateLimit-*` headers for the IP budget. See [HTTP Rate-Limit Storage](#http-rate-limit-storage).

Quota use:
- Requests rejected before they are authorized, such as bad credentials, a missing scope or an unknown tool, use no quota.
- Every authorized operation uses the IP budget, and each tool invocation also uses one tenant unit.
- HTTP API and MCP requests from one tenant share that unit.

The listener has no readiness route. Use the metadata URL.

## Distributed Tracing

AxiomEngine exports distributed traces using OpenTelemetry and OTLP/HTTP protobuf when `TRACING_ENABLED=true` (see [configuration](configuration.md#tracing)).

### Exporter Setup

1. Deploy an OpenTelemetry collector or receiver accepting OTLP/HTTP traffic on `/v1/traces`.
2. Configure AxiomEngine:

```sh
export TRACING_ENABLED=true
export OTEL_EXPORTER_OTLP_ENDPOINT="http://otel-collector:4318"
export OTEL_SERVICE_NAME="axiom-engine"
```

W3C `traceparent` and `tracestate` headers are extracted and injected only when at least one exporter (`TRACING_ENABLED=true` or `LANGSMITH_TRACING=true`) is configured:
- With an exporter configured, an incoming remote span becomes the parent of the server request span. Outgoing responses include matching `traceparent` and `tracestate` headers to preserve distributed context.
- By default, the `traceparent` of a caller also decides whether its request is recorded. If you do not trust your callers with that, set `OTEL_TRACES_SAMPLER` to `always_on` or `traceidratio`, or remove the header in the proxy.
- With both exporters disabled, caller headers are not extracted or echoed, and access logs omit caller trace and span IDs.

### Trace Structure and Spans

The reasoning pipeline produces the following span hierarchy for `POST /api/v1/adaptive-plan`:

- **Server span**: Named after the HTTP method and parameterized route template (for example, `POST /api/v1/adaptive-plan` or `GET /api/v1/tutor/student/:student_id/cognitive-graph`). Tagged with `http.request.method`, `http.route`, `http.response.status_code`, and `request_id`. Unknown HTTP methods are normalized to `http.request.method="_OTHER"`, their span is named `HTTP`, and the raw method is preserved in `http.request.method_original`. HTTP 5xx responses mark the span with status `Error` and error classification.
- **`plan.validate`**: Measures incoming payload validation and topic graph membership checks. Failures record `error.type="validation_error"`.
- **`plan.subgraph`**: Measures local bidirectional subgraph extraction around failed topics.
- **`plan.topic`**: Spawned for each requested topic during concurrent fan-out. A [long topic](configuration.md#long-topics) has one for each of its calls, with the same tags. While the breaker is not closed, a failed topic ends the plan before its later topics get a span. Tagged with:
  - `axiom.topic`: Name of the evaluated topic.
  - `axiom.topic.index`: Original index of the topic in the request.
  - `axiom.queue_wait_ms`: Duration in milliseconds spent waiting in the concurrency semaphore queue.
- **`plan.queue.wait`**: Child of `plan.topic` that starts when an immediate concurrency permit is unavailable and ends when admission succeeds, times out, or is canceled. Shares the topic's request ID.
- **`chat <model>`**: Child of `plan.topic` representing downstream model execution. Conforms to OpenTelemetry GenAI semantic conventions:
  - `gen_ai.operation.name`: `"chat"`
  - `gen_ai.provider.name` & `gen_ai.system`: standardized provider name (`aws.bedrock`, `gcp.gemini`, `openai`, `anthropic`; `ollama` and `openai-generic` remain documented custom values). These convention values differ deliberately from the configuration spellings for Bedrock (`aws-bedrock`) and Google AI (`google-ai`).
  - `gen_ai.request.model`: configured model identifier.
  - `gen_ai.request.max_tokens`: value of `LLM_MAX_OUTPUT_TOKENS`, or the [default for the model](configuration.md#default-reply-limit).
  - `gen_ai.request.temperature`: `0.1`, only when the request [sends a temperature](configuration.md#model-provider-settings).
  - `gen_ai.usage.input_tokens`: prompt tokens that the provider reports.
  - `gen_ai.usage.output_tokens`: completion tokens that the provider reports.
- **`plan.merge`**: Measures deduplication and merging of parallel topic recommendations.
- **`plan.validate_output`**: Measures graph prerequisite closure filtering and coverage validation. Failures set `error.type="invalid_output"`.

For streaming plan requests, the server span remains open through generation and response streaming.

### Trace-Correlated Logs

When at least one exporter is configured, the structured JSON logger wraps every log record emitted in a traced context with `trace_id` and `span_id`:

```json
{"time":"2026-11-06T18:03:00.123456-04:00","level":"INFO","msg":"http.access","request_id":"req-abc123","method":"POST","path":"/api/v1/adaptive-plan","status":200,"duration_ms":342,"ip":"127.0.0.1","trace_id":"4bf92f3577b34da6a3ce929d0e0e4736","span_id":"00f067aa0ba902b7"}
```

### LangSmith Integration

AxiomEngine can export model reasoning traces directly to LangSmith without running an intermediate OpenTelemetry collector.

#### Setup

Configure LangSmith environment variables:

```sh
export LANGSMITH_TRACING=true
export LANGSMITH_API_KEY="lsv2_pt_..."
# Optional project name (defaults to LangSmith default project):
export LANGSMITH_PROJECT="axiom-reasoning"
```

To target an EU-region project or a self-hosted instance, set `LANGSMITH_ENDPOINT`:
- EU region: `LANGSMITH_ENDPOINT="https://eu.api.smith.langchain.com"` (exports to `https://eu.api.smith.langchain.com/otel/v1/traces`)
- Self-hosted instance: `LANGSMITH_ENDPOINT="https://traces.example.com/api/v1"` (exports to `https://traces.example.com/api/v1/otel/v1/traces`)

#### Trace Buffering, Filtering and Run Hierarchy

LangSmith requires child spans to share their export with their parent to assemble trace trees accurately. AxiomEngine uses an in-memory trace processor (`traceProcessor`) that buffers spans for each local request until every parent and child span finishes:

- **Model trace filtering**: Only completed traces containing a downstream model call (`langsmith.span.kind=llm`) are forwarded to the LangSmith export queue. Health checks (`/livez`, `/readyz`, `/health`), authorization failures, and unauthenticated or malformed requests that do not invoke the planner model are discarded from LangSmith export and do not consume queue capacity (they remain available to the generic OTLP exporter).
- **Remote parent re-rooting**: When an incoming request includes W3C trace context from an external caller, LangSmith re-roots the local request tree by omitting the remote parent span ID from the export payload, ensuring LangSmith receives self-contained trace hierarchies. The generic OTLP exporter retains the caller's remote parent.
- **Independent local roots**: Spans are grouped by local root rather than trace ID alone. Overlapping or concurrent requests sharing a trace ID are tracked in separate groups and exported independently as each request finishes.
- **Bounded buffering**: Total buffered spans across active, finished, queued, and in-flight exports are capped process-wide at 2048 spans. Individual local request groups are capped at 256 spans, and the finished export queue holds at most 128 groups. When limits are exceeded, entire groups are dropped rather than exporting incomplete hierarchies.
- **Drop metrics**: When `METRICS_ENABLED=true`, dropped spans are counted process-wide by `axiom_langsmith_dropped_spans_total{reason}` with fixed labels `buffer_full`, `group_full`, `missing_parent`, `queue_full`, and `shutdown`. Queue overflow does not emit per-drop log records.

Exported spans include LangSmith-specific run annotations:
- `langsmith.span.kind`: set to `chain` for HTTP request and per-topic reasoning spans, and `llm` for downstream model invocation spans (`chat <model>`).
- `langsmith.trace.name`: identifies the operation name for the root run.
- `langsmith.metadata.request_id`: records the request ID for trace correlation.

### Content Capture and Privacy

By default both exporters send structure only. [Content Capture](configuration.md#content-capture) lists what counts as structure, the settings that name a receiver, the attributes a receiver gets, the 32 KiB cap and the privacy rules. This section adds the operating rules:

- **Retention**: Retain approved content at the receiver for seven days by default, enforce that period in the receiver's own retention setting, and restrict reader access to the people who need it. Leave content off for a receiver that cannot meet the chosen retention policy.
- **Revoking content**: Remove `TRACING_CONTENT_DESTINATIONS`, or set `TRACING_CAPTURE_CONTENT=false`, and restart to stop future capture. `TRACING_CAPTURE_CONTENT=false` overrides any list, so it works as an emergency switch. Content already delivered stays at the receiver, and the service cannot delete it there.
- **Panic privacy**: HTTP JSON errors, errors before an SSE stream opens, and MCP tool errors carry their classification on the request span. When a recovered planner panic determines the error for an open, connected SSE stream, the HTTP request span reports HTTP 200 and the terminal `error` event carries `internal_error` with equivalent status `500`. Spans that end during panic unwinding omit automatic exception events and recovered values.

### Exporter Error Handling and Shutdown Flushing

During runtime, a failed export writes a fixed `WARN` log record at most once per minute for each receiver, also if the reason changes, omitting addresses, response bodies and upstream messages:

```json
{"level":"WARN","msg":"tracing.export_failed","error_class":"trace_export_failed","destination":"otlp","reason":"connection"}
```

`destination` is `otlp` or `langsmith`. `reason` says why the export failed:

| `reason` | Meaning |
|---|---|
| `connection` | No connection, or one that broke off: the receiver is stopped, the name is unknown, the port is wrong, the answer is no HTTP, or a proxy refused to open the connection to an `https://` address. |
| `tls` | The TLS handshake failed: an unknown authority, a wrong name, or `https://` to a port without TLS. |
| `timeout` | The receiver did not answer completely in time, by default 10 seconds, or before the service stopped. A firewall that drops the packets looks the same. |
| `refused` | The receiver answered with an error status such as 401, 404 or 503, or with something that is no OTLP. The status is not reported. With an `http://` address, it can also come from a proxy. |
| `partial` | The receiver took the call but refused some spans, or only sent a warning. |

A record of an error of the SDK itself, such as a bad `OTEL_RESOURCE_ATTRIBUTES`, has no `destination` and no `reason`, and the limit of one a minute covers all of them together. The warning has no number. With `METRICS_ENABLED=true`, `axiom_trace_export_failed_spans_total{destination}` counts the spans of every export call that returned an error. `destination` is `otlp` for the generic OTLP receiver or `langsmith`; both series exist from the start at 0, also when that exporter is off. A call that an exporter retries counts once, after its last attempt. Status, address and error text are not labels.

It differs from `axiom_langsmith_dropped_spans_total`, which counts LangSmith spans that were discarded before an export, for the reasons listed under **Drop metrics**.

```promql
sum by (destination) (increase(axiom_trace_export_failed_spans_total[10m])) > 0
```

Not visible in the metric:

- Spans lost in the final export at shutdown: `/metrics` has already stopped, so the count cannot be scraped.
- Spans sent to an address that answers 2xx without being an OTLP receiver, such as a proxy page: the SDK takes the call as delivered.
- Spans that the OTLP batch queue (2048 spans by default) drops when it is full: the SDK keeps that number in a private field and offers it only through an experimental setting.
- Spans that a receiver refuses in a partial success: the SDK reports the call as an error and puts the rejected number only in its text, so such a call is not counted, even when all spans were refused.

On process termination, the trace provider shuts down within the remaining graceful shutdown budget: signal time + `SHUTDOWN_DRAIN_DELAY` + `SHUTDOWN_TIMEOUT` for the HTTP server, and signal time + `SHUTDOWN_TIMEOUT` for `mcp` and `mcp-http`, which have no drain delay. Pending spans are flushed after listener shutdown and connection draining.

- Both exporters start shutting down at once with the same deadline. LangSmith discards groups that have not finished and cancels its export even when the generic exporter uses the whole window.
- Export workers may report final batch failures through `tracing.export_failed`.
- If the shutdown callback reports an error or panics, `tracing.flush_failed` carries the fixed classification. Panics in either diagnostic write are contained.

```json
{"level":"ERROR","msg":"tracing.flush_failed","error_class":"trace_export_failed"}
```

## Image Verification

To verify release images, Cosign signatures and SLSA provenance, see [Verifying images](deployment.md#verifying-images).

## Cost Controls

Invocations to Amazon Bedrock incur operational costs based on input and output tokens consumed.

### Operational Cost Factors

- **Non-Idempotent Inferences**: Requests omitting `Idempotency-Key` or retried after failure trigger fresh model inferences and generate additional token consumption. Callers should supply an `Idempotency-Key` on retryable requests to replay cached responses without incurring model token costs.
- **Client disconnects**: With the default Fiber listener, JSON reasoning runs to completion or its deadline after a disconnect, and graph reads run to completion. `HTTP_LISTENER=net-http` cancels both ([Client disconnects](configuration.md#client-disconnects)). SSE cancels on a failed write or flush, with keepalives every two seconds.
- **Permits after cancellation**: With either listener, a dispatched call holds its permit until the planner returns or unwinds after a panic. See [Queue Saturation](#queue-saturation).
- **Concurrency Caps**: Configure `LLM_MAX_CONCURRENCY` to control maximum parallel model invocations and prevent traffic spikes from generating unbounded token usage.
- `LLM_TIMEOUT` and `REQUEST_TIMEOUT` end the service's wait for a result, which can save the client time. If the provider continues processing the call, its tokens may still be billed. Use provider telemetry and billing records to assess that work and its cost.

### Reported Token Use

With `METRICS_ENABLED=true`, `axiom_llm_tokens_total` counts the tokens that model providers report. This query returns the tokens of the last hour for each direction, summed over all replicas:

```promql
sum by (direction) (increase(axiom_llm_tokens_total[1h]))
```

The counter holds what providers report and is not a bill. It has no prices. Use the provider's billing records for the cost. [Observability](architecture.md#observability) lists which calls add tokens.

The provider may charge for tokens that the counter misses:

- Calls that end in a timeout or a cancellation before the reply arrives, because the service cancels them and receives no usage.
- Other calls without reported usage, such as provider errors and replies that the service cannot read.
- Thinking tokens of `google-ai` models, because the `output` count leaves them out.

## Access Logs and Disconnect Monitoring

Requests that reach the application produce an `http.access` structured log record. For streaming routes, `http_server_request_duration_seconds` records the full stream duration. `client_disconnected` marks an observed disconnect. It and the other record fields are in [Log format](deployment.md#log-format).

The opt-in HTTP/1 server can reject a request before application logging or request ID assignment. Clients and ingress logs can observe these failures, which [HTTP Listener](configuration.md#responses-sent-before-the-application-runs) lists. Operating notes:
- When a prohibited trailer declaration reaches application error handling, the access record shows path `unmatched`.
- A rejection in the trailer block after the body retains the request ID and records the application status in the access log.
- Check the `listener` field on `server.listening` when comparing responses.
- To switch back, set `HTTP_LISTENER=fiber` and restart the service.
- Test disconnect propagation through the deployment's proxy, because buffering can delay or prevent it.

## Metrics to Watch

With `METRICS_ENABLED=true`, `/metrics` exposes the series listed in [Observability](architecture.md#observability). The ones these procedures rely on:

- `axiom_circuit_breaker_state` is `2` when open. See [Circuit Breaker Trips](#circuit-breaker-trips).
- `axiom_llm_calls_total{outcome="throttled"}` and `{outcome="unavailable"}`: upstream throttling and availability failures.
- `axiom_plan_prompt_budget_rejections_total`: plan requests rejected before dispatch for exceeding the curriculum prompt budget.
- `axiom_llm_inflight` and `axiom_llm_inflight_after_cancel` show occupied local slots. `axiom_llm_queue_wait_seconds` and `axiom_llm_queue_timeouts_total` show admission pressure.
- `http_server_requests_total{route="/api/v1/adaptive-plan",status="503"}`: unavailable responses seen by clients.
- `axiom_trace_export_failed_spans_total{destination="otlp|langsmith"}`: spans in trace export calls that returned an error. See [Exporter Error Handling and Shutdown Flushing](#exporter-error-handling-and-shutdown-flushing).
- `axiom_auth_previous_token_total`: callers still using the previous token during a rotation.
- `axiom_resource_links_checked_total{result="ok|status|timeout|refused|invalid"}`: outcomes of the [resource link checks](architecture.md#resource-link-checks). A link without a result 500 ms before `REQUEST_TIMEOUT` counts as `timeout`, also if it was not checked, and the plan is returned without it. Many timeouts with a slow model mean that too little of `REQUEST_TIMEOUT` is left for the checks.

### Alert rules

An example Prometheus rule file is at [axiom-engine.rules.yml](../examples/prometheus/axiom-engine.rules.yml). Load it from `rule_files` in `prometheus.yml`:

```yaml
rule_files:
  - /etc/prometheus/rules/axiom-engine.rules.yml
```

These thresholds are starting points and were not measured in operation. Adjust the error ratios, minimum request counts and `for` windows to match your traffic and alert budget.

`AxiomEngineDown` and `AxiomEngineServerErrors` match scrape targets by job name: `axiom-engine` for the HTTP API and `axiom-engine-mcp` for the remote MCP server, matching [Metrics](deployment.md#metrics) and [Remote MCP metrics](deployment.md#remote-mcp-metrics). If you rename those jobs, update the `job` matcher in the rule file.

Notes on how the rules behave:

- `AxiomEngineServerErrors` skips health probes (for `mcp-http` that is the route `metadata`), `/metrics` and HTTP 501 responses, because 501 reflects an unsupported client method. Failed remote MCP tool calls and errors inside an open SSE stream keep HTTP 200 and appear under the model and queue alerts instead. A Redis outage, an outage of the key set and too many [large answers](api.md#large-answers) have no metric of their own and show up here as HTTP 503.
- `AxiomEngineBreakerNotClosed` matches any state above closed (`> 0`), because the breaker stays open for 15 seconds and then enters half-open, so a scrape can miss state `2`. Without traffic the breaker stays half-open and the alert stays on, which means the breaker has not closed again: no call arrived since the trip, or the two probe calls have not both succeeded.
- `AxiomEngineReloadFailed` needs `GRAPH_RELOAD_ENABLED=true`. Without it the counter does not exist and the alert cannot fire.
- `AxiomEngineTraceExportFailing` fires per `destination` (`otlp` or `langsmith`) while exports lose spans. It does not see the losses listed under [Exporter Error Handling and Shutdown Flushing](#exporter-error-handling-and-shutdown-flushing).

First checks for each alert:

- `AxiomEngineDown`: For the HTTP API, check process logs and [Probes](deployment.md#probes). For `axiom-engine-mcp`, the target is the metrics listener, so look for `mcp.metrics_failed` and run the readiness request in [Remote MCP endpoint](deployment.md#remote-mcp-endpoint). The MCP endpoint may still be serving while metrics are down.
- `AxiomEngineServerErrors`: Find the failing route and status in `http.access` (or `mcp.access`) and the `error_class` in `request.failed`. For 503 on `/api/v1/adaptive-plan`, check whether `AxiomEngineBreakerNotClosed`, `AxiomEngineQueueTimeouts` or `AxiomEngineModelThrottled` also fire. If none does, look for `storage.failed` in [HTTP Rate-Limit Storage](#http-rate-limit-storage). In verified mode, also look for `auth.key_refresh_failed` in [HTTP authentication](#http-authentication). A 503 on another route without one of these records means that a caller has too many [large answers](api.md#large-answers) open: `ip` in `http.access` shows which client.
- `AxiomEngineModelCallsFailing`: Find the leading `outcome` with `sum by (outcome) (rate(axiom_llm_calls_total[10m]))`. `unavailable`, `deadline` and `throttled` count toward the breaker; see [Circuit Breaker Trips](#circuit-breaker-trips). `rejected` and `invalid_output` do not; check provider errors in `planner.failed`, or in `stage.validation` if the reply has no item for its topic. With `invalid_output`, plans can still succeed, because a topic can get a [second try](architecture.md#second-try-of-a-topic): `axiom_llm_topic_retries_total` shows how often that helps. If `failed` leads, the model does not suit the topics, and `LLM_MAX_RETRIES_PER_PLAN=0` saves the extra calls.
- `AxiomEngineBreakerNotClosed`: Check provider health and recent `circuit_breaker.state_change` logs. See [Circuit Breaker Trips](#circuit-breaker-trips).
- `AxiomEngineModelThrottled`: Check provider quotas and `LLM_MAX_CONCURRENCY`. For Bedrock, see [Bedrock Throttling](#bedrock-throttling).
- `AxiomEngineQueueTimeouts`: Check `axiom_llm_inflight`, `LLM_MAX_CONCURRENCY` and provider latency. See [Queue Saturation](#queue-saturation).
- `AxiomEngineCallsOutliveRequests`: Check provider latency and whether `axiom_llm_inflight_after_cancel` holds slots at `LLM_MAX_CONCURRENCY`. See [Queue Saturation](#queue-saturation).
- `AxiomEngineReloadFailed`: Read the `error_class` in the `graph.reload` record. For `invalid`, run `axiom-server validate-graph` on the staged file. See [Curriculum Rollout](#curriculum-rollout).
- `AxiomEngineTraceExportFailing`: The `destination` label names the receiver. Check that it is reachable from the pod and that its key is accepted. See [Exporter Error Handling and Shutdown Flushing](#exporter-error-handling-and-shutdown-flushing).
