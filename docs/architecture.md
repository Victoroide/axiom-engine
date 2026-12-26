# Architecture

## System Components

AxiomEngine organizes its responsibilities into Go packages under `cmd/` and `internal/`, wired together at startup in `cmd/server/main.go`.

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="assets/diagrams/system-components-dark.svg">
  <img src="assets/diagrams/system-components-light.svg" alt="Go package imports reduced to direct arrows that are not implied by a longer chain. From cmd/server, HTTP packages lead through internal/server and internal/api to the reasoning service. The HTTP server imports the MCP package for the remote endpoint and internal/auth to verify access tokens. MCP and the LLM adapter import the reasoning service. The API imports idempotency storage, and the service imports the graph and metrics. The transitive closure of these arrows equals the non-shared imports among the packages shown. The docs and test packages are excluded. The edge-less band contains config, telemetry and domain, which are imported throughout. Motion follows cmd/server to internal/server, internal/api, internal/service and internal/graph.">
</picture>

The diagram shows package imports in layers. An arrow appears only when no longer chain of arrows already implies the import, so following the arrows reaches every package that a package imports.

- `cmd/server` leads through `internal/server` and `internal/api` to `internal/service`.
- `internal/server` also imports `internal/mcpserver` for the remote MCP endpoint and `internal/auth` to verify access tokens.
- `internal/mcpserver` and the model adapter `internal/llm` import `internal/service`.
- `internal/api` imports `internal/idempotency`. `internal/service` imports `internal/graph` and `internal/metrics`.
- `internal/config`, `internal/telemetry` and `internal/domain` are imported throughout and appear as a band without arrows.

Motion follows `cmd/server` through `internal/server`, `internal/api` and `internal/service` to `internal/graph`.

### Package Layout

| Package / Directory | Responsibility |
|---|---|
| `cmd/server` | Entry point, healthcheck command, configuration loading, graph initialization, signal handling, and server execution. |
| `docs` | Swagger 2.0 specifications (`swagger.json`, `swagger.yaml`), generated Go doc registration, and technical documentation. |
| `internal/api` | HTTP handler registration, request binding, parameter validation, and status code translation. |
| `internal/auth` | [Access token verifier](development.md#access-token-verifier) for a configured issuer and resource audience. |
| `internal/config` | Environment variable parsing, validation bounds, and fallback defaults. |
| `internal/domain` | Data transfer objects (DTOs), API models, graph tuples, the rules for resource URLs and types, telemetry structures, and error envelopes. |
| `internal/graph` | In-memory directed graph with forward and reverse adjacency indexes, seed loader, BFS subgraphs, DFS prerequisite chains, and cognitive shadow computation. |
| `internal/idempotency` | Idempotency key reservation lifecycle, TTL expiration, bounded in-memory store, and distributed Redis storage. |
| `internal/llm` | Asks models for plans and reads their replies. Sends the requests itself, for Amazon Bedrock with the AWS SDK for Go. |
| `internal/mcpserver` | MCP tools and their stdio and remote transports. |
| `internal/metrics` | Private Prometheus registry and collectors. |
| `internal/server` | Fiber v3 application initialization, middleware chain, private Swagger spec registration, and graceful shutdown lifecycle. |
| `internal/service` | Reasoning pipeline: input validation, circuit breaker wrapping, parallel topic fan-out, item deduplication, and hallucination filtering. |
| `internal/telemetry` | OpenTelemetry setup, exporters, per-receiver views, and log correlation. |
| `test/e2e` | Headless browser end-to-end tests using Go and Rod to verify Swagger UI operations and interactive execution. |

## Adaptive Plan Sequence

`POST /api/v1/adaptive-plan` runs a multi-stage reasoning pipeline. It combines graph traversal, parallel model inference, and graph-guided output validation.

```mermaid
sequenceDiagram
    autonumber
    actor Caller as Client Service
    participant MW as Middleware Chain
    participant Handler as AdaptivePlanHandler
    participant Service as ReasoningService
    participant Graph as InMemoryGraph
    participant Breaker as Circuit Breaker
    participant Planner
    participant Bedrock as Amazon Bedrock

    Caller->>MW: POST /api/v1/adaptive-plan
    Note over MW: Verify Token (if enabled), Body Limit (64 KiB), Rate Limit (/api/v1 only)

    MW->>Handler: Dispatch Request
    Note over Handler: Bind JSON & set request timeout deadline

    Handler->>Service: GeneratePlan(ctx, req)
    Service->>Service: validateRequest(req)
    Note over Service: Check VARK, student_id, course_id, max topics

    Service->>Graph: ValidateTopics(failedTopics)
    alt Unknown Topic Found
        Graph-->>Service: Unknown topics error
        Service-->>Handler: ValidationError
        Handler-->>Caller: 422 Unprocessable Entity
    end

    Service->>Graph: LocalSubgraphContext(ctx, failedTopics, depth=2)
    Graph-->>Service: Return local GraphTuple triples

    loop Prepare each topic
        Service->>Graph: PrerequisiteChainContext(ctx, topic_i)
        Graph-->>Service: Return the full prerequisite order
        Service->>Service: Exclude mastered entries and check topic and aggregate budgets
    end
    break Curriculum exceeds a budget
        Service-->>Handler: PromptBudgetError
        Handler-->>Caller: 422 curriculum_context_too_large
    end

    par Parallel per-topic fan-out via errgroup
        Service->>Breaker: Execute(plannerCall)
        alt Circuit Open
            Breaker-->>Service: ErrOpenState / ErrTooManyRequests
            Service-->>Handler: ErrCircuitOpen
            Handler-->>Caller: 503 Service Unavailable
        else Circuit Closed / Half-Open
            Breaker->>Planner: GenerateTopic(TopicRequest)
            Planner->>Bedrock: Converse
            alt Upstream Error (throttling returns 503 instead)
                Bedrock-->>Planner: Inference failure
                Planner-->>Breaker: Upstream error
                Breaker-->>Service: ErrUpstream
                Service-->>Handler: ErrUpstream
                Handler-->>Caller: 502 Bad Gateway
            else Upstream Success
                Bedrock-->>Planner: Study plan items
                Planner-->>Breaker: Return items
                Breaker-->>Service: Record success & return items
                Note over Service: Assign to plans[i] (preserves request index)
            end
        end
    end

    Service->>Service: mergeAndDeduplicate(plans)
    Service->>Service: sanitizeOutput(merged, profile)
    Service->>Graph: validateAgainstGraph(mergedItems)
    Note over Service: Retain requested topics and prerequisite closure, replace chains from graph, sort prerequisites before dependents, assign sequential priorities (1..N)

    Service-->>Handler: Return PlanResponse with PipelineMeta
    Handler-->>Caller: 200 OK (PlanResponse)
```

### Pipeline Execution Stages

1. **Request binding and validation**: The handler decodes the JSON body, and `internal/service/validation.go` applies the [validation rules](api.md#validation-rules). They cover the topic counts against `MAX_FAILED_TOPICS` and `MAX_MASTERED_TOPICS`, the optional `vark_profile` (`visual`, `auditory`, `read_write`, `kinesthetic`) and the identifier format. A topic in both `failed_topics` and `mastered_topics` rejects the request with HTTP 400 `validation_error`.
2. **Topic existence verification**: The service checks every topic in `failed_topics` and `mastered_topics` against the in-memory graph (`internal/service/validation.go`). If a topic is absent, execution stops and the response is HTTP 422 `validation_error` with the list of unknown topics.
3. **Curriculum preparation**: The service extracts one depth-two bidirectional neighborhood for all failed topics, including edges that touch depth-two nodes. It computes each topic's full prerequisite chain in post-order and removes mastered entries and those with an [approved explanation](knowledge-graph.md#approved-explanations) from the order sent upstream. The calls of a failed topic with an approved explanation also leave out the other failed topics, because the call of such a topic must explain it. If no prerequisite is left to ask for, the topic needs no model call. A topic that does not fit into one call is [divided into several](configuration.md#long-topics), by the number of its prerequisites and then by size. For a model of Anthropic, a call whose order lists a prerequisite outside the neighborhood also gets the relations of its [distant prerequisites](configuration.md#distant-prerequisites). Before it starts any call, the service checks the [curriculum prompt budget](configuration.md#curriculum-prompt-budget) across all prepared calls.
4. **Parallel topic fan-out**: An `errgroup.Group` starts one goroutine for each failed topic, at most `LLM_MAX_CONCURRENCY` at once (`internal/service/reasoning.go`). Until the [circuit breaker](#circuit-breaker-settings) is closed, the topics run one after the other instead. A topic without a model call skips this stage, so it takes no permit and does not depend on the breaker. Each other topic runs these steps in order:
   1. Acquire a permit from the process-wide weighted semaphore (`LLM_MAX_CONCURRENCY`) within `LLM_QUEUE_TIMEOUT`. If the wait expires, the topic fails. See [Queue Saturation](operations.md#queue-saturation).
   2. Check the shared circuit breaker before dispatch.
   3. Invoke the configured model provider through the adapter (`internal/llm/planner.go`) with a `TopicRequest` (see [Prompt Inputs](#prompt-inputs)). The adapter reads the study items in the reply. `LLM_TIMEOUT` bounds the wait for the planner result (see [Timeouts](#timeouts)).
   4. If the model output has no usable item for the topic, the service logs a `stage.validation` warning and returns `ErrInvalidOutput`. The breaker does not count it as a failure.
   5. After an unusable reply, call the model once more if the [rules for a second try](#second-try-of-a-topic) allow it.
   6. Store the items in `plans[i]`, where `i` is the original request index, so the order does not depend on goroutine completion timing.

   With `service.WithProgress`, the service first reports the topics without a model call, and then calls the progress callback concurrently as each other topic completes. It delivers `domain.TopicProgress` with the topic name, request index, and generated item count, and it leaks no state across calls.
5. **Merge and deduplication**: `mergeAndDeduplicate` in `internal/service/pipeline.go` walks the per-topic results in request order. It tracks visited topic names in a map and drops duplicate concept recommendations.
6. **Output policy enforcement**: `sanitizeOutput` in `internal/service/output.go` enforces the URL, text, length, and VARK resource policies before graph validation. Before that, each topic of the plan with an [approved explanation](knowledge-graph.md#approved-explanations) gets an empty item instead of that of the model (`internal/service/approved_explanations.go`), and the service removes the links of the model from topics with [approved links](knowledge-graph.md#approved-links) (`internal/service/approved_links.go`), or from all topics with `RESOURCE_LINK_APPROVED_ONLY=true`. See the [response contract](api.md#response-contract).
7. **Prerequisite ordering and hallucination validation**: `validateAgainstGraph` in `internal/service/pipeline.go` verifies every study item against the knowledge graph.
   - It keeps only requested canonical topics and their transitive prerequisites (`GetPrerequisiteChain`). It drops non-existent topics, items outside this closure, and items that match mastered topics.
   - When items are dropped, the service logs a `stage.validation` warning with `request_id` and `items_dropped`.
   - If a requested topic has no item after validation, the service logs a `stage.validation` warning with `request_id` and `topic` and returns `ErrInvalidOutput`, which maps to HTTP 502 `bad_gateway`. See [log format](deployment.md#log-format).
   - If a prerequisite that was requested from the model has no item, the plan is still returned. The service logs a `stage.validation` warning with `request_id` and `prerequisites_missing`.
   - Each validated item gets its trusted prerequisite chain from the graph (`GetPrerequisiteChain`), not the chain that the planner invented.
   - Validated items follow the requested topics in request order, each after its prerequisites in the order of its `prerequisite_chain`. A concept keeps its first place. The order of the items in the planner's reply has no effect.
   - Sequential priorities (1, 2, 3...) are assigned after sorting.
   - With `RESOURCE_LINK_CHECK=true`, both HTTP plan routes and the MCP `generate_study_plan` tool, over stdio and in `mcp-http`, then check the links of the items that are left, as described in [Resource link checks](#resource-link-checks).
   - Last, the items get the approved explanations and links of their topics, unchanged, and the fields that name the origin (`addApprovedLinks`). These texts and links pass neither the output policy nor the link check, and never go to the model provider.
8. **Response construction**: The service assembles the final `domain.PlanResponse` with `student_id` and `course_id` echoed from the original HTTP request, the validated and sorted study items, and internal telemetry metrics: `subgraph_tuples`, `topics_processed`, `items_generated`, `items_after_validation`, `items_dropped`, `items_skipped_mastered` when non-zero, `prerequisites_missing` when non-zero, `resources_unreachable` when non-zero, `llm_latency_ms`, and `total_latency_ms`.

### Resource Link Checks

These rules apply when `RESOURCE_LINK_CHECK=true`, after graph validation, to the links of the model in the items of the plan. No request goes to the links of an item that was dropped, nor to any link when the plan fails:

- Each server's checker shares eight permits across plan requests and checks each distinct address once per request. Links that differ only after `#` have the same address. Any other difference, such as a capital letter in the host, makes another one.
- One plan has at most `MAX_FAILED_TOPICS` × (`LLM_MAX_PREREQUISITES` + 1) × 3 checked links, 390 by default. That is every link of the largest plan that the calls ask for. A value of `LLM_MAX_PREREQUISITES` below 12 counts as 12. Links above the limit are dropped without a request and count as unreachable.
- The budget (`RESOURCE_LINK_TIMEOUT`) includes time in the queue, hostname resolution, `HEAD`, a fallback `GET` with `Range: bytes=0-0` on 405 or 501, and up to three redirects across both methods, so one link causes at most five requests. A status that arrives after the budget expires counts as a timeout.
- A permit stays occupied until hostname resolution, dialing, and socket cleanup finish, but for resolution at most until the check's budget expires. The resolver can end its last queries after that. The caller can return on cancellation before the permit is free, and a canceled check skips connection attempts after resolution returns.
- Checks use no environment proxy, cookies, or credentials, identify as `User-Agent: axiom-engine`, and allow `http` and `https` on ports 80 and 443.
- The dialer validates resolved socket addresses at each connection and redirect, and refuses non-public IPv4, IPv6, mapped IPv4, and special-purpose or translation addresses.
- Each removed occurrence increments `_meta.resources_unreachable`.

See [LLM output handling](../SECURITY.md#llm-output-handling) for the trust boundary.

### Streaming Plan Generation

`POST /api/v1/adaptive-plan/stream` (`internal/api/stream.go`) exposes pipeline progress over Server-Sent Events (SSE):

- The endpoint validates and prepares the plan before it starts the SSE stream. Any preparation failure returns a standard JSON error envelope. The stream dispatches the prepared inputs after its initial keepalive.
- **Event buffer**: Request context values and strings are cloned before asynchronous execution. The stream writer buffers completed topic notifications in a bounded per-request channel sized to the number of failed topics.
- **Keepalive and cancellation**: The stream writes an initial `: keepalive` comment, then one every 2 seconds. The first write or flush failure cancels the pipeline context. The service stops waiting for planner results, and each dispatched call holds its permit until the planner returns or unwinds after a panic.
- **Final output**: A successful pipeline emits an `event: plan` frame with the validated `domain.PlanResponse`, assembled through the shared merge, sanitization, and graph validation stages. A pipeline error emits an `event: error` frame with the error envelope and the equivalent numeric HTTP status.

### Prompt Inputs

Upstream model inference isolates learner identity from prompt construction. When `ReasoningService` runs the per-topic fan-out, `TopicRequest` gives the adapter and the model provider four inputs:

- `graph_context`: the shared neighborhood triples (`GraphTuple[]`) around all failed topics, for a model of Anthropic also the relations of [distant prerequisites](configuration.md#distant-prerequisites). A call of a divided topic has only the relations that it needs.
- `target_topic`: the failed concept being evaluated.
- `prerequisite_order`: the topological prerequisite order from the knowledge graph, without mastered concepts and those with an approved explanation.
- `vark_profile`: the requested form of the links (`visual`, `auditory`, `read_write`, or `kinesthetic`), empty if the request has none. The prompt then lists all twelve resource types.

`TopicRequest` excludes the learner identifiers `student_id` and `course_id`, and the prompt asks only for `items`. Response construction takes both identifiers from the incoming HTTP request payload, so upstream responses need neither. Omitting them upstream prevents schema validation parsing failures and HTTP 502 `bad_gateway` responses when an upstream response lacks identifier fields.

`graph_context` keeps the full local graph, and returned items keep their complete graph prerequisite chains.

## Resilience and Operational Limits

Defaults and bounds of each setting are in [Configuration](configuration.md#environment-variables). Fixed values are written in the table.

| Mechanism | Setting | Behavior |
|---|---|---|
| Circuit breaker | fixed | Wraps every model call with `sony/gobreaker/v2` to protect the model provider during failures. See [Circuit Breaker Settings](#circuit-breaker-settings). |
| Healthcheck timeout | fixed, `3s` | Deadline of the HTTP client in the local CLI health check probe. |
| Idempotency storage | `IDEMPOTENCY_TTL`, `IDEMPOTENCY_MAX_ENTRIES`, `REDIS_URL` | Caches successful plan responses per authentication namespace, in bounded memory or shared Redis. See [Idempotency](api.md#idempotency). |
| LLM concurrency bound | `LLM_MAX_CONCURRENCY` | Process-local weighted semaphore that bounds in-flight planner calls across HTTP requests or MCP tool calls in that process. |
| LLM queue timeout | `LLM_QUEUE_TIMEOUT` | Maximum wait for a concurrency permit before the breaker check. See [Queue Saturation](operations.md#queue-saturation). |
| LLM timeout | `LLM_TIMEOUT` | Bounds the wait for an individual planner result. Must fit within `REQUEST_TIMEOUT`. See [Timeouts](#timeouts). |
| Max failed topics | `MAX_FAILED_TOPICS` | Bounds the topics of one plan, and its model calls without second tries. More topics return 400 `validation_error`, more calls 422 `curriculum_context_too_large`. |
| Max mastered topics | `MAX_MASTERED_TOPICS` | Bounds accepted learner history topics. The targets of a study order and the failed topics of a topic check call no model, so the larger of this limit and `MAX_FAILED_TOPICS` bounds them. Exceeding it returns 400 `validation_error`. |
| Rate limiting | `RATE_LIMIT_MAX`, `RATE_LIMIT_WINDOW`, `REDIS_URL` | Sliding-window IP limiter on `/api/v1`, after authentication. Exceeding it returns 429 `rate_limit_exceeded`. See [Rate Limiting](api.md#rate-limiting). |
| Request body limit | fixed, 64 KiB (65,536 bytes) | Fiber application body limit. Exceeding it returns 413 `payload_too_large`. Without a valid token, a chunked body gets 401. |
| Request timeout | `REQUEST_TIMEOUT` | Bounds total HTTP request processing in the reasoning pipeline. Exceeding it returns 504 `gateway_timeout`. |
| Resource link check | `RESOURCE_LINK_CHECK` | Enables outbound HTTP reachability checks in HTTP, stdio MCP and `mcp-http` plan generation. |
| Resource link timeout | `RESOURCE_LINK_TIMEOUT` | Per-link budget for queue wait and outbound checks, which end at the latest 500 ms before `REQUEST_TIMEOUT`. |
| Shutdown timeout | `SHUTDOWN_TIMEOUT` | Maximum time to drain connections on SIGINT, SIGTERM or, without curriculum reloads, SIGHUP. See [Shutdown timing](configuration.md#shutdown-timing). |
| Tenant admission | [Tenant quota settings](configuration.md#shared-tenant-quotas) | After scope and IP admission, charges one unit per protected action before dispatch or replay. |
| Transport idle timeout | fixed, `1m` | Bounds the idle time of a keep-alive connection. |
| Transport read timeout | fixed, `10s` | Bounds the time to read inbound request headers and body. |
| Transport write timeout | `REQUEST_TIMEOUT + 10s` | Bounds the time to send HTTP responses. Startup rejects a `REQUEST_TIMEOUT` that overflows the derived duration. See [Timeouts](#timeouts). |
| Upstream retries | `AWS_MAX_ATTEMPTS`, `AWS_RETRY_MODE` | For `aws-bedrock` only: one retry layer, managed by the AWS SDK. Startup validates both settings. See [Upstream Retries](#upstream-retries). |

### Timeouts

The listener enforces transport read, write, and idle deadlines. Fiber starts its write deadline after the handler returns. With `HTTP_LISTENER=net-http`, the write deadline starts before dispatch, and the HTTP request context carries peer cancellation and the drain signal into the same Fiber middleware and routes. See [HTTP Listener](configuration.md#http-listener).

On Linux and macOS the opt-in HTTP/1 listener checks TCP shutdown without reading from the connection. This allows cancellation after Go buffers a pipelined byte and stops monitoring subsequent reads. HTTP/2 uses the native stream context. [Go HTTP/1 background reads](https://github.com/golang/go/blob/go1.27.4/src/net/http/server.go#L742-L776), [Linux socket polling](https://man7.org/linux/man-pages/man2/poll.2.html), [macOS TCP states](https://github.com/apple-oss-distributions/xnu/blob/main/bsd/netinet/tcp_fsm.h).

The reasoning service enforces these deadlines:

- **Request deadline**: Handlers enforce `REQUEST_TIMEOUT` with context deadlines. Exceeding it returns HTTP 504 `gateway_timeout`.
- **LLM deadline**: `LLM_TIMEOUT` bounds how long the service waits for an individual planner result. The service passes a deadline context to `planner.GenerateTopic` in a separate goroutine. If the deadline expires while the planner still runs, the service returns `context.DeadlineExceeded`, which maps to HTTP 504 `gateway_timeout`. The client has its own limit for the whole call. It is set to 5 seconds after `LLM_TIMEOUT`, so it only ends a call that missed its cancellation.
- **Concurrency permit**: A dispatched planner call holds its permit (`LLM_MAX_CONCURRENCY`) until it returns or unwinds after a panic. This also applies after a deadline or cancellation ends the request's wait. If the breaker rejects a queued topic after it acquires a permit, the service releases the permit without dispatching the planner.

### Circuit Breaker Settings

Each process has one circuit breaker for its configured backend. The `"llm"` breaker in `internal/service/reasoning.go` is shared across topics and callers in that process:

- **Consecutive failures threshold (`ReadyToTrip`)**: Trips to the Open state after 3 consecutive failures (`c.ConsecutiveFailures >= 3`).
- **Open duration (`Timeout`)**: Stays Open for `15s` before it moves to Half-Open.
- **Half-Open concurrency (`MaxRequests`)**: Permits 2 trial requests in the Half-Open state. A plan sends its topics one at a time until the breaker closes, then the rest in parallel.
- **Closed interval (`Interval`)**: Clears the internal counters in the Closed state every four times `LLM_TIMEOUT`, and every `30s` if that is longer. The breaker ignores the result of a call that began before the last clearing, so the interval must be longer than the calls. It has room for three calls that time out one after the other, with pauses shorter than a third of `LLM_TIMEOUT`.
- **Exclusion predicate (`IsExcluded`)**: Uses `errors.Is` to match direct or wrapped errors that the breaker records as exclusions. An exclusion leaves the success and failure counts unchanged. The matched errors are:
  - `context.Canceled` (request or sibling cancellation),
  - `ErrInvalidOutput` (unusable output),
  - `ErrUpstreamRejected` (provider rejection),
  - `ErrPlannerPanic` (a recovered planner panic received while the call context is active),
  - `errLateTopicCut` (`REQUEST_TIMEOUT` ended the call of a later topic before `LLM_TIMEOUT`; a later topic is one that starts only after others of its plan have finished). The request still returns HTTP 504 and the call keeps the outcome `deadline`.
- In the Half-Open state, an exclusion frees a probe slot without advancing recovery.
- `ErrThrottled` (including HTTP 429), `ErrUpstreamUnavailable` (including HTTP 408, HTTP 5xx, and transport errors), and every other `context.DeadlineExceeded` count as failures.

### Upstream Retries

The adapter configures no retry policy of its own. With `LLM_PROVIDER=aws-bedrock`, the AWS SDK alone repeats calls, by the [rules of the service](configuration.md#aws-bedrock-settings). With the default `AWS_MAX_ATTEMPTS=3` and `AWS_RETRY_MODE=standard`, sustained upstream throttling (HTTP 429) results in three total attempts before the call returns `service.ErrThrottled`. Client-side rejections, such as HTTP 403 `AccessDeniedException`, and invalid model outputs fail on the first attempt without retries of the SDK.

For other providers these settings are ignored, and the client configures no retries. For the settings, see [Configuration](configuration.md#aws-bedrock-settings).

### Second Try of a Topic

The service itself repeats a model call in one case only: the model wrote a reply, and it cannot be used. That is a reply that is not the requested JSON, one cut at `LLM_MAX_OUTPUT_TOKENS`, or one without an item for its topic.

The service reads replies itself. It finds the plan in other text and code blocks, and repairs what small models often get wrong: brackets, commas, quotes, comments and a missing end. Between fields it also reads `，` and `：`, the Arabic comma `،`, and no-break and full-width spaces. In a text they stay as they are. An item counts if it has a topic and an explanation, and if the reply does not end within one of its values. An explanation can also be a list of texts. An item without a number as priority never costs one that has a number. So an object with a topic and an explanation around such items is only their group. If a reply has several plans, the last one with the most items counts; items without a number decide only between plans with the same number of others. A single item in the text after a plan is only an example, and a list in a field of an item is part of that item.

For a second try, all of these must be true:

- The call was no second try itself, and the plan has second tries left (`LLM_MAX_RETRIES_PER_PLAN`).
- `REQUEST_TIMEOUT` leaves at least as much time as the first call took.
- The request is still active, the circuit breaker is closed, and a concurrency permit is free. A second try does not wait in the queue, so with a tight `LLM_MAX_CONCURRENCY` there are almost none under load.

If the first reply has items that can be used, the service keeps them and asks only for what is missing: the topic and the prerequisites without an item. There are two such cases:

- **No item for the topic:** All items of the reply count.
- **Cut at `LLM_MAX_OUTPUT_TOKENS`:** All items of its last `items` list count except the last one that began, because nothing shows whether it is complete. A list inside an item is part of that item. Text that is not valid JSON ends the list earlier. If nothing is missing, there is no second call and the plan goes on, but not with `LLM_MAX_RETRIES_PER_PLAN=0`. The log and `axiom_llm_calls_total` still show the first call as failed.

Of a [divided topic](configuration.md#long-topics), only the call with the nearest prerequisites must explain the topic; each other call needs an item for at least one of its prerequisites. The same holds for every call of a topic with an [approved explanation](knowledge-graph.md#approved-explanations). All checks run on both replies together, so the second one need not repeat what the first one had. If the second reply is cut, its items count in the same way, and the plan goes on if both replies together have what the checks ask for. The log and `axiom_llm_calls_total` still show that call as failed, and prerequisites without an item count in `prerequisites_missing`. If no item of the first reply counts, the service sends the same request again.

Every other failure ends the plan as before: a reply without text or stopped by a filter, which can be a refusal, a rejected request, throttling, a connection error, a timeout and a panic. A refusal written as ordinary text looks like any other reply that cannot be read, so it gets a second try. If the second call fails too, its error decides the response, except after a cut reply that brings what was missing. If `REQUEST_TIMEOUT` ends it, the response is HTTP 504, and the breaker does not count the call.

### Error Handling

The adapter classifies each upstream model failure into a typed sentinel error. `internal/llm/client.go` uses the HTTP status and the type of the error, and its errors never contain text of the provider or an address. For Amazon Bedrock, `internal/llm/bedrock.go` does the same with the errors of the AWS SDK and adds the name of the exception. `internal/service/errors.go` defines the sentinels, and each wraps `service.ErrUpstream`:

- `service.ErrThrottled`: upstream rate limiting or capacity exhaustion (HTTP status code 429, `ThrottlingException` or `ModelNotReadyException`), also from a proxy that refuses to open the connection.
- `service.ErrUpstreamUnavailable`: HTTP 408 and 5xx, also from a proxy that refuses to open the connection, connections that fail or break off before the answer is complete, certificates that cannot be verified, missing AWS credentials, and timeouts.
- `service.ErrUpstreamRejected`: upstream client-side rejections other than throttling. They include provider HTTP 401 authentication rejections, HTTP 403 access denials, and SDK exceptions such as `AccessDeniedException`, `ValidationException` or `ServiceQuotaExceededException`. A proxy that refuses to open the connection with any other status is one too, and Bedrock does not repeat that request. The breaker excludes these outcomes.
- `service.ErrInvalidOutput`: unusable output, including malformed 2xx payloads, Anthropic responses without text, parsing errors, replies that did not end normally, for example at the token limit or by a content filter, and missing study items for requested topics.

Classified errors return `*service.UpstreamError`, which wraps the class sentinel and the original error for `errors.Is` while carrying safe log fields (`Reason`, `Exception`, or `Status`). For a proxy that refuses to open the connection to an `https://` address, `internal/llm` keeps its status through `Transport.OnProxyConnectResponse`, because `net/http` alone returns only the text that the proxy wrote after it. The error has the reason `proxy` and that status, and nothing else of the answer. `http://` addresses and SOCKS proxies are not covered. Unrecognized provider failures use the generic upstream error envelope and the `error` trace outcome.


#### HTTP Status Mapping

The adapter checks the context on entry and again immediately before it sends the request. If a dispatched call fails after its context ends, the adapter returns the context error instead of the classified failure. An expired deadline then gives HTTP 504 `gateway_timeout`, a canceled request gives 408 `request_timeout`, and a cancellation by shutdown gives 503 `service_unavailable`.

`ErrThrottled` maps to HTTP 503 `service_unavailable`. `ErrUpstreamUnavailable`, `ErrUpstreamRejected`, `ErrInvalidOutput` and unclassified provider failures map to HTTP 502 `bad_gateway`. `PromptBudgetError` maps to HTTP 422 `curriculum_context_too_large` before any call is dispatched. The [error table](api.md#error-codes-and-http-statuses) in the API reference gives the details text and `Retry-After` value for each cause, including the open circuit breaker, deadlines and cancellation.

## Observability

The service uses an isolated, private Prometheus registry that it creates for each application instance (`internal/metrics/metrics.go`). When metrics are disabled (`METRICS_ENABLED=false`, see [configuration](configuration.md)), the service skips the allocation of collectors and per-call metric state. `axiom-server mcp-http` creates them only when `MCP_METRICS_ADDR` is also set.

HTTP request metrics match only registered route templates, not raw request paths, which prevents label cardinality explosion from unknown or malformed paths. Requests rejected by authentication or rate limiting are still counted under their registered route template. Metrics never record raw URLs, query parameters, authorization tokens, learner identifiers, or error messages as labels.

The service exposes these Prometheus metrics:

- `http_server_requests_total{route,method,status}`: Counter of requests that match registered endpoints, including authentication and rate-limiting responses.
  - `route` is the parameterized Fiber route template, for example `/api/v1/tutor/student/:student_id/cognitive-graph`.
  - `method` is the registered HTTP method or `unmatched`.
  - `status` is the numeric HTTP response status code.
  - Requests that match no route (404, 405, 501), and requests whose headers cannot be read (400, 408, 431), are counted under the fixed labels `route="unmatched"` and `method="unmatched"`. Raw paths never become labels.
  - A request whose body cannot be read (400, 408, 413, 431) counts under its route.
  - With `mcp-http`, `route` is `/mcp`, `metadata` or `unmatched`. For the first two, `method` is a standard HTTP method, or `_OTHER` for any other name.
  - With `mcp-http`, a request with a refused `Host` or `Origin` counts as `unmatched` with status 403, even when its path is `/mcp`. If browser clients are missing under `/mcp`, check `MCP_ALLOWED_ORIGINS`.
  - With `mcp-http`, a request can end before a status is written, usually because the client left. The access record and the counter then both use 408 for a client that left, 503 for a drain that reached its deadline, and 200 otherwise.
  - With `mcp-http`, a failed tool call is an HTTP 200 response, also when it reached `REQUEST_TIMEOUT` or shutdown cut it off. `axiom_llm_calls_total` shows the failed model calls.
- `http_server_request_duration_seconds{route}`: Histogram of HTTP request latency in seconds by route template. Its sample count gives the per-route request volume, and requests that match no registered route use `route="unmatched"`. Buckets are `0.05, 0.1, 0.25, 0.5, 1, 2, 4, 8, 12, 16, 20, 30, 45, 60, 90, 120` seconds.
- `axiom_auth_previous_token_total`: Counter of `/api/v1` requests authenticated with `AXIOM_INTERNAL_TOKEN_PREVIOUS`. It stays at 0 when no previous token is configured.
- `axiom_llm_calls_total{outcome}`: Counter of dispatched upstream planner calls by classified outcome.
  - The fixed outcomes are `ok`, `throttled`, `unavailable`, `rejected`, `invalid_output`, `deadline`, `canceled`, and `error`.
  - Missing usable output for a requested topic is recorded as `invalid_output`.
  - Queue rejections and calls blocked by an open circuit breaker do not dispatch upstream calls, so these counts exclude them.
- `axiom_llm_duration_seconds{outcome}`: Histogram of dispatched upstream call duration in seconds until completion or enforced deadline cancellation. Buckets are `0.05, 0.1, 0.25, 0.5, 1, 2, 4, 8, 12, 16, 20, 30, 45, 60, 90, 120` seconds.
- `axiom_llm_topic_retries_total{result}`: Counter of [second tries](#second-try-of-a-topic), with the result `ok` when the topic then has its item and `failed` otherwise. Both calls also count in `axiom_llm_calls_total`.
- `axiom_llm_tokens_total{direction}`: Counter of the tokens that model providers report for dispatched calls. It does not need tracing. The fixed directions `input` and `output` both start at 0.
  - Each call adds its reported usage once, including a call whose output the service rejects. Attempts that the AWS SDK retries belong to one call and report no usage of their own. The tokens of a canceled call are not counted, although the provider can bill them.
  - A timeout or a cancellation cancels the provider call, which then adds nothing even if the provider bills it. Only a reply that had already arrived is still counted.
  - A provider error, a reply without usage, and a reply that the adapter cannot read, for example one without any choice, add nothing. Servers behind `ollama` and `openai-generic` can omit usage.
  - For `google-ai`, `output` leaves out thinking tokens, which the API reports in a separate field.
  - The counter is not a bill. See [Cost Controls](operations.md#cost-controls).
- `axiom_llm_inflight`: Gauge of upstream calls currently executing, including calls that run past their response deadline. Concurrency semaphore permits stay occupied until execution finishes.
- `axiom_llm_inflight_after_cancel`: Unlabeled gauge of dispatched planner calls that still run locally after the service stops waiting because their call context ended. A call leaves this gauge when it returns or unwinds after a panic.
- `axiom_llm_queue_wait_seconds`: Histogram of the admission wait for an available concurrency slot, including canceled and timed-out waits. Buckets are `0.001, 0.005, 0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1, 2, 5` seconds.
- `axiom_llm_queue_timeouts_total`: Counter of concurrency queue waits that exhausted `LLM_QUEUE_TIMEOUT`. It excludes parent cancellation and request deadline expiration.
- `axiom_graph_reload_success_total` and `axiom_graph_reload_failure_total`: Counters of curriculum replacements that were published and of replacements that failed to load. They exist only when `GRAPH_RELOAD_ENABLED=true`.
- `axiom_plan_prompt_budget_rejections_total`: Counter of plan requests rejected before dispatch for exceeding the curriculum prompt budget. It has no labels.
- `axiom_circuit_breaker_state`: Gauge function, evaluated on each scrape, that returns the circuit breaker state: `0` (closed), `1` (half-open), `2` (open).
- `axiom_plan_items_dropped_total{reason}`: Counter of plan items removed during pipeline processing. The fixed `reason` labels are:
  - `duplicate`: removed during merge deduplication. Each call of a [long topic](configuration.md#long-topics) can explain the topic again, so these are no sign of a problem.
  - `validation`: removed because the topic is unknown to the graph, outside the requested prerequisite closure, or matches a mastered topic.
- `axiom_plan_resources_dropped_total`: Counter of recommended study resources removed by output policy validation.
- `axiom_plan_prerequisites_missing_total`: Counter of prerequisites that were requested from the model and have no item in the returned plan. Each distinct prerequisite counts once per plan.
- `axiom_resource_links_checked_total{result}`: Counter of one outcome per distinct address in each plan request when `RESOURCE_LINK_CHECK=true`. The fixed `result` labels are:
  - `ok`: successful 2xx response.
  - `status`: non-2xx response or excess redirects.
  - `timeout`: deadline expiration or cancellation, including while queued.
  - `refused`: blocked non-public destination or connection failure.
  - `invalid`: URL, scheme, port, or credential refusal.
- `axiom_langsmith_dropped_spans_total{reason}`: Process-wide counter of discarded LangSmith spans. It is present whenever `METRICS_ENABLED=true`, including when LangSmith is disabled. The fixed reasons are `buffer_full`, `group_full`, `missing_parent`, `queue_full`, and `shutdown`. `missing_parent` also covers later children of groups dropped at a cap.
- `axiom_trace_export_failed_spans_total{destination}`: Process-wide counter of the spans in trace export calls that returned an error. It is present whenever `METRICS_ENABLED=true`, including when tracing is disabled. The fixed destinations are `otlp` and `langsmith`. It differs from the drop counter above, which counts spans that never reached an export. See [Exporter Error Handling and Shutdown Flushing](operations.md#exporter-error-handling-and-shutdown-flushing).
- Go runtime (`go_*`) and process (`process_*`) series: The standard Go runtime and process collectors of the private registry. The process collector works only where the operating system platform supports it.

### Distributed Tracing (OpenTelemetry)

AxiomEngine instruments distributed tracing with OpenTelemetry (`internal/telemetry/telemetry.go`):

- **Tracer lifecycle**: When both `TRACING_ENABLED=false` and `LANGSMITH_TRACING=false` (the default), no OpenTelemetry SDK tracer provider is registered, and trace invocations use the standard no-op tracer. When either is enabled, a process-wide `sdktrace.TracerProvider` is configured with the enabled exporters.
- **Dual exporter architecture**: The generic OTLP exporter and the LangSmith exporter run concurrently under a single `TracerProvider`. The generic exporter uses standard SDK batch processing. The LangSmith exporter uses a custom trace processor (`traceProcessor`) that buffers locally started spans until all parent and child spans complete, then delivers complete trace batches in a single protobuf payload. Only groups that contain a model call are exported. See [LangSmith Integration](operations.md#langsmith-integration).
- **Context propagation**: Fiber middleware (`internal/server/tracing.go`) extracts incoming W3C `traceparent` and `tracestate` headers into the request context. Server spans use `SpanKindServer` and are named after the parameterized route template (for example `POST /api/v1/adaptive-plan`), which keeps cardinality consistent. Outgoing responses inject updated W3C headers.
- **Concurrent propagation**: Request context flows across goroutines during the parallel topic fan-out (`internal/service/reasoning.go`). It nests per-topic spans (`plan.topic`) under the server span and links model execution spans (`chat <model>`) directly to their topics.
- **Content capture policies**: The service builds content only when `TRACING_CONTENT_DESTINATIONS` names at least one enabled receiver and `TRACING_CAPTURE_CONTENT` is not `false`. When no receiver is allowed, it builds no content, but while tracing is on it still reads token counts from the model call collector. See [Content Capture](configuration.md#content-capture).
- **Per-receiver views**: Each exporter sits behind a view processor (`internal/telemetry/view.go`). Before the exporter's queue, the processor hands it a detached snapshot of every ended span. The snapshot keeps the structural span data (identity, parent, timing, status, counts, service and scope names) and holds no reference to the source span, so a stalled queue retains only what its receiver may receive. A view never changes the source span or another receiver's copy.
  - The copy for a receiver without consent drops the content attributes from the span, its events and links, and its resource and instrumentation scope, and it drops GenAI message events. [Content Capture](configuration.md#content-capture) lists the content attributes.
  - The copy for an approved receiver applies the value caps that [Content Capture](configuration.md#content-capture) describes.
- **Tokens and content of a call**: The adapter writes the token counts of the answer (`gen_ai.usage.input_tokens`, `gen_ai.usage.output_tokens`) into the span of the call and, when enabled, the prompt and the reply.
- **Bounded shutdown**: Exporter shutdown runs during graceful termination within the remaining post-drain shutdown window (budgeted at signal time + `SHUTDOWN_DRAIN_DELAY` + `SHUTDOWN_TIMEOUT`). The shutdown sequence runs the readiness drain delay, closes the listener, shuts down Fiber connections, and then flushes in-flight spans before the process exits.
  - Every enabled exporter starts shutting down at once with the same deadline, so a generic collector that uses the whole window cannot keep LangSmith running.
  - When shutdown starts, LangSmith stops accepting groups and discards groups that have not finished. It keeps exporting the groups already queued, and cancels that export if the deadline passes first.

## Design Decisions

- **In-memory graph storage**: The curriculum loader enforces [byte, tuple, and concept limits](knowledge-graph.md#curriculum-limits) while it builds the forward and reverse adjacency maps. Graph queries use breadth-first search for local subgraphs and iterative depth-first search for full prerequisite chains.
- **Fiber v3 web framework**: Fiber provides routing, built-in security middlewares (helmet, limiter, cors, recover, requestid), and standard context propagation.
- **Decoupled Planner interface**: `service.ReasoningService` depends on the `service.Planner` interface, not on the adapter. Unit and race tests run deterministically with mock planners and need no AWS credentials or network access.
- **Requests to the providers**: `internal/llm/client.go` sends the requests to every provider except Amazon Bedrock, with one small file for each request format: `openai.go`, `anthropic.go` and `google.go`. Each call is one request on a connection of its own, without a second try. [Connections to the provider](configuration.md#connections-to-the-provider) has the rules for certificates, proxies and redirects. For Amazon Bedrock, `bedrock.go` sends them with the AWS SDK for Go, which signs them and repeats some of them by the [rules of the service](configuration.md#aws-bedrock-settings), and `bedrock_settings.go` finds the credentials and the region. An answer of more than 2 MiB is refused, and so is one with more than 100,000 parts or a plan of more than 10,000 items.
- **Prompt and options**: `internal/llm/prompt.go` writes the same prompt for every provider. Tests compare the requests with fixed ones.
  - The generation options are the output cap `LLM_MAX_OUTPUT_TOKENS`, the [reasoning effort](configuration.md#reasoning-effort) unless it is `default`, a `temperature` for the [providers and models in this table](configuration.md#model-provider-settings), and a check of the finish reason. For `aws-bedrock`, `anthropic`, `google-ai` and `openai` it knows the normal ends, and any other is refused. For `ollama` and `openai-generic`, whose servers use many names, it knows the ends that are refused. A reply without a finish reason is accepted, except with `aws-bedrock`.
- **Indexed slot assignment during fan-out**: Parallel goroutines write directly to pre-allocated slice indices (`plans[i] = items`). This prevents race conditions, and curriculum item priorities depend only on the request topic order, not on goroutine completion speed.
- **Planner panic recovery**: The reasoning service recovers a planner panic inside the goroutine that invokes the planner. The process keeps serving, and only that plan fails. [Planner Panics](operations.md#planner-panics) has the answers, the records and the order of errors.
  - The rest of a topic's work and its link checks recover separately and log `panic.recovered`. A panic there releases the permit and the breaker's probe slot, and the breaker does not count it.
- **Server-enforced prerequisite ordering**: Included study prerequisites come before their dependents in knowledge graph topological order, regardless of request or planner order. Independent topics keep the order of the curriculum and the request, not of the planner. `prerequisite_chain` comes from `graph.GetPrerequisiteChain`, not from the planner.
- **Post-generation hallucination filtering**: LLM responses can invent topic names that the curriculum does not contain. The `validateAgainstGraph` stage filters out non-existent topics before it assigns priorities, which maintains graph integrity.
- **Private Swagger specification copy**: `swag.Spec.ReadDoc()` mutates its receiver during template evaluation. AxiomEngine clones the private specification structure at startup and serves the evaluated JSON statically, which eliminates data races during concurrent documentation requests.
- **Shared limits across replicas**: Replicas that set `REDIS_URL` to the same Redis database share the IP buckets and, when enabled, the idempotency records. See [Replicas and shared storage](deployment.md#replicas-and-shared-storage).
  - On graceful shutdown, the shared Redis client closes after the HTTP listener drains.
  - The stdio MCP process bypasses this HTTP middleware and keeps its own planner limits and breaker.
  - The remote MCP command (`axiom-server mcp-http`) is a separate process with its own listener. Its gate in `internal/server/mcp_gate.go` verifies the token for the MCP resource audience, requires the operation's scope, and charges the same Redis IP bucket as the HTTP API if both use the same `RATE_LIMIT_WINDOW`. For tool invocations it also charges the same issuer-and-tenant bucket, so replicas of both share one quota.
