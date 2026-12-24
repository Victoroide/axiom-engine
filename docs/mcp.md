# Model Context Protocol (MCP)

AxiomEngine provides a Model Context Protocol (MCP) server running over standard input and output (`stdio`). This allows MCP-compliant clients and developer tools to inspect curriculum structures and generate adaptive study plans directly without intermediate HTTP requests. An opt-in command serves the same tools to authenticated remote callers over HTTPS (see [Remote endpoint](#remote-endpoint)).

---

## Server Execution

For an extracted archive, run the `mcp` subcommand through the launcher in the extracted directory (see [Run an extracted archive](../README.md#run-an-extracted-archive)).

```sh
./axiom-server-launch mcp
```

For a source build, copy `scripts/axiom-server-launch` beside the built `axiom-server` in `bin/`, where `make native-baml` writes the library (`libbaml_cffi.dylib` on macOS, `libbaml_cffi.so` on Linux). The launcher uses that library. Then run the launcher from that directory.

### Architecture and Transport

- **Transport**: Standard I/O (`mcp.StdioTransport`) using the official Go SDK (`github.com/modelcontextprotocol/go-sdk`).
- **Standard Output (`stdout`)**: Dedicated exclusively to JSON-RPC protocol frames.
- **Standard Error (`stderr`)**: Dedicated to structured JSON logging via `log/slog`. An error of the MCP library appears at `ERROR` with its text as `msg` and no other field, for example `method invalid during initialization`. An error that ends the session appears as `server.failed`, with the first 128 characters of its text in `error`. The library writes no other records.
- **Implementation Identification**: Server name `axiom-engine`, with the version that `axiom-server version` prints (see `version` in [Log format](deployment.md#log-format)).
- **Trust boundary**. The process launching `axiom-server mcp` serves as the trust boundary. Stdio ignores HTTP authentication settings and the [remote endpoint settings](#remote-endpoint).
- **Backend Services**: Tool calls use the bounded reasoning pipeline and curriculum graph implementation shared with the HTTP API. The MCP process shares its own concurrency limits and circuit breaker across tool calls. With `GRAPH_RELOAD_ENABLED=true`, a `SIGHUP` to that process activates a validated replacement for subsequent tool calls. Reload records go to stderr. [Curriculum rollout](operations.md#curriculum-rollout)

### Shutdown Lifecycle

The server implements a bounded shutdown lifecycle over standard I/O:
- On receipt of a first `SIGINT`, `SIGTERM` or, without curriculum reloads, `SIGHUP`, the default behavior of `SIGINT` and `SIGTERM` is restored, new tool calls are rejected (`service_unavailable`, `"server shutting down"`), and in-flight calls drain within `SHUTDOWN_TIMEOUT` (logging `server.shutdown_started`).
- A drain that completes within the budget closes the transport, logs `server.shutdown_completed` and exits 0.
- When the budget expires, remaining tool work is canceled, pending output is abandoned, and the process logs `server.failed` with `"shutdown: context deadline exceeded"` and exits 1, as the HTTP server does. A client that stopped reading may see an incomplete final frame.
- Stdin `EOF` exits 0 at once and without a log record, also during a drain. A call that is still running is canceled.
- A second `SIGINT` or `SIGTERM` terminates immediately. A later `SIGHUP` is ignored.

### Remote endpoint

`axiom-server mcp-http` serves the seven tools to remote callers over the stateless Streamable HTTP binding of protocol revision 2026-07-28. It also answers [older clients](#older-clients). The ordinary HTTP server and `axiom-server mcp` never open this listener, and stopping the command withdraws remote access. See [MCP Streamable HTTP specification](https://modelcontextprotocol.io/specification/2026-07-28/basic/transports/streamable-http) and [MCP authorization](https://modelcontextprotocol.io/specification/2026-07-28/basic/authorization).

The official TypeScript clients 2.6.0 and 1.32.3 and the Python clients 2.4.1 and 1.30.0 connect with their default settings. The TypeScript client 2.6.0 uses revision 2026-07-28 only with the option `versionNegotiation: { mode: 'auto' }`.

The command checks its settings before binding. It starts only with verified authentication, an enabled Redis tenant quota, TLS files, a public URL, and a successful Redis check. Startup errors for MCP-specific settings name the setting and omit its value. See [Remote endpoint settings](configuration.md#remote-mcp-endpoint).

```sh
export AXIOM_AUTH_MODE=verified AXIOM_AUTH_ISSUER=https://issuer.example/tenant
export AXIOM_AUTH_AUDIENCE=https://api.example/axiom AXIOM_AUTH_JWKS_URL=https://issuer.example/keys
export AXIOM_TENANT_QUOTA_ENABLED=true REDIS_URL=redis://redis.internal:6379
export MCP_PUBLIC_URL=https://mcp.example/mcp MCP_BIND_ADDR=192.0.2.10:8443
export MCP_TLS_CERT_FILE=/etc/axiom/tls.crt MCP_TLS_KEY_FILE=/etc/axiom/tls.key
./axiom-server-launch mcp-http
```

#### Resource and audience

`MCP_PUBLIC_URL` is both the resource identifier and the only accepted token audience. It must be an absolute `https` URL with a lowercase host, no credentials, query, or fragment, and the fixed path `/mcp`. `AXIOM_AUTH_AUDIENCE` stays the HTTP API audience and must differ, so a token issued only for one cannot authorize the other. Issuer, key set, algorithms, and claim mappings are shared with the HTTP API.

#### Discovery and authentication

`GET` and `HEAD` `/.well-known/oauth-protected-resource/mcp` serve public RFC 9728 metadata containing the exact `resource`, the configured issuer in `authorization_servers`, `scopes_supported` (`graph:read`, `plan:generate`), and `bearer_methods_supported` of `header`. A client reads the metadata, requests a token for `resource` from the listed issuer, and retries. See [RFC 6750 §3.1](https://www.rfc-editor.org/rfc/rfc6750#section-3.1) and [RFC 9728](https://www.rfc-editor.org/rfc/rfc9728).

- Missing credentials or one unsupported authentication scheme: HTTP 401 with `WWW-Authenticate: Bearer resource_metadata="<metadata URL>"`.
- Bearer token failing verification: HTTP 401 with the same challenge plus `error="invalid_token"`.
- Malformed authorization header: HTTP 400 with `invalid_request`.
- Bearer token that the server cannot check, because it has no unexpired key set with a usable key: HTTP 503 `service_unavailable` with `Retry-After` from 1 to 30 seconds and no challenge. Retry with the same token.

#### Scopes and methods

Authentication runs first. The server then decodes the request, checks the `Mcp-*` headers against the body, and requires a scope for the decoded operation:

| Operation | Required scope |
|---|---|
| `server/discover`, `tools/list` | Either `graph:read` or `plan:generate` |
| `tools/call` for `generate_study_plan` | `plan:generate` |
| `tools/call` for `get_cognitive_graph`, `get_next_topics`, `get_study_order`, `get_topic_path`, `get_topic_to_check`, `list_topics` | `graph:read` |

A caller lacking a required scope receives HTTP 403 with `WWW-Authenticate: Bearer error="insufficient_scope", scope="<needed scope>", resource_metadata="<metadata URL>"`. Discovery and listing challenges ask for `graph:read`.

Any other method or tool name, including `subscriptions/listen`, is refused with a JSON-RPC error before any work or quota use. Only `POST` is served at `/mcp`, besides CORS preflight `OPTIONS` from an allowed origin. Other methods return HTTP 405.

#### Origin and host

A request without an `Origin` header, as a native client sends, is allowed. A supplied `Origin` must be a single value matching an entry of `MCP_ALLOWED_ORIGINS` (see [Remote MCP endpoint](configuration.md#remote-mcp-endpoint)). Any other `Origin` receives HTTP 403 before authentication, including requests for metadata.

The listener, protocol handler, and SDK enforce the same origin list, and allowed origins receive CORS response headers. A page of such an origin can read `X-Request-ID`, `Retry-After`, `WWW-Authenticate` and the three `X-RateLimit-*` headers. A CORS preflight (`OPTIONS` with `Access-Control-Request-Method`) from an allowed origin returns HTTP 204 with the permitted method and headers and cannot invoke a tool.

The `Host` header must name the public authority. Forwarded host, scheme, and identity headers are ignored. A TLS-terminating proxy can relay to the TLS listener when it sends the expected `Host`.

#### Admission

After the scope check, every operation passes the per-IP budget. Each tool invocation also uses one unit of the issuer-and-tenant budget in the same Redis decision, so HTTP API and MCP requests from one tenant draw on one budget across all replicas. Discovery and listing use only the IP budget. A tool call that is refused for its `Accept` or `Content-Type` header after the token was checked also uses one tenant unit.

A denial by either budget returns HTTP 429 with `Retry-After`. Unavailable storage returns HTTP 503 with `Retry-After: 1`. The client IP is the direct peer unless `TRUSTED_PROXIES` lists it. See [Shared tenant quotas](configuration.md#shared-tenant-quotas).

#### Limits

Bodies are read after authentication under the 10-second read timeout; a body that stalls below the limit receives HTTP 408.

One caller, which is one subject or [registered client](configuration.md#verified-http-authentication) of a tenant, can have up to 64 MiB in the bodies of its open requests, and all callers together up to 128 MiB. With the default settings, 64 MiB is more than 70 of the largest requests. Each caller always has room for one body of the largest size, or for several smaller ones. While a body arrives, it counts with its declared length, but at least 32 KiB; without a declared length it counts as the body limit. After that, it counts with its real length until the request ends. A further request receives HTTP 503 `service_unavailable` with `Retry-After: 1`. Over HTTP/2, a client can have 100 requests open at the same time on one connection.

[Large answers](api.md#large-answers) have a limit of their own, with the same sizes as in the HTTP API. A tool call above it ends with the tool error `service_unavailable`.

The body limit follows from the topic limits: 64 KiB plus 1,539 bytes for each topic that `MAX_FAILED_TOPICS` and `MAX_MASTERED_TOPICS` allow together, and never more than 4 MiB. With the defaults it is 850,426 bytes.

- For up to 2,682 topics, a request fits if it names each topic once, written as in `list_topics`, and the rest stays within 64 KiB. The script of the names and the JSON escaping do not matter.
- A study order and a topic check can have two lists of `MAX_MASTERED_TOPICS` topics, which share this limit. Up to 2,672 topics in each list, they fit if a name takes at most 784 bytes on average as the body writes it. A name of 128 characters needs at most 771 bytes, or more if some of its characters take two `\u` escapes, as emoji do.
- A larger body receives HTTP 413 with a JSON-RPC error that names the limit. Some clients do not show this text; look for `status` 413 in `mcp.access`.

The endpoint also limits how much memory large requests use at the same time. A body of up to 64 KiB never waits for others, unless it has thousands of objects or arrays, which no tool needs. A larger one can wait, and this time counts toward `REQUEST_TIMEOUT`. If its turn does not come within that time, the request receives HTTP 503 `service_unavailable` with `Retry-After: 1`.

A request can nest objects and arrays up to 32 levels deep, with the outermost object as the first level. A deeper one receives HTTP 400 with the JSON-RPC error `-32600`.

The request `id` can have up to 256 bytes, counted as the body writes it, with quotes. A longer one receives HTTP 400 with the JSON-RPC error `-32600`. An error for an ID or a body that is too large has no `id`.

Each tool call is bounded by `REQUEST_TIMEOUT` and then returns a `gateway_timeout` [tool error](#tool-error-handling). Response writes are bounded by `REQUEST_TIMEOUT + 10s`. A client closing its request cancels only that request's reasoning.

`Accept` must allow both `application/json` and `text/event-stream`, otherwise a request for discovery, the tool list or a tool receives HTTP 400. The response is JSON unless `Accept` ranks `text/event-stream` above `application/json`. The default Go client sends both with equal preference and receives JSON. A request that gives another version than 2026-07-28 in both header and metadata receives an unsupported-version error listing this revision.

#### Older clients

The endpoint also answers clients that open with `initialize`, in revision 2025-11-25 or 2025-06-18. The same token, scopes, budgets and limits apply. Nothing is kept between two requests: the endpoint gives out no session ID, and `GET` and `DELETE` receive HTTP 405.

- `initialize`, `ping` and the notifications `initialized`, `cancelled` and `roots/list_changed` need either scope and use the IP budget, like discovery. Some clients send a notification after each tool call, so a call counts twice there.
- A call ends when the client closes its request, or at `REQUEST_TIMEOUT`. `notifications/cancelled` is accepted but does not stop it.
- Older requests have no `Mcp-Method` and `Mcp-Name` headers. If they have one that differs from the body, they receive HTTP 400.
- If a proxy in front of the endpoint allows or limits tools by these headers, let it set `Mcp-Protocol-Version: 2026-07-28` on every request that it forwards. The endpoint then refuses older clients and compares all three headers with the body. A check in the proxy alone is not enough, because a client can name a header in `Connection`, and the proxy then does not forward it.
- While replicas of two versions run, a replica of a version without this part refuses these clients.
- A later release can end this support when the common clients open with 2026-07-28. Its changelog then says so.

#### Providers, reload, shutdown, and privacy

- **Providers**: Model provider credentials stay on the host running the command and are never read from the caller.
- **Curriculum reload**: With `GRAPH_RELOAD_ENABLED=true`, `SIGHUP` publishes a validated replacement from `GRAPH_FILE` for subsequent tool calls (see [Curriculum rollout](operations.md#curriculum-rollout)).
- **Shutdown**: The first `SIGINT`, `SIGTERM` or, without curriculum reloads, `SIGHUP` stops new work and drains admitted calls. [Remote MCP endpoint](deployment.md#remote-mcp-endpoint) has the steps.
- **Privacy**: Logs, errors, Redis keys, and prompts never contain tokens or caller, tenant, or issuer strings. The access record `mcp.access` has [these fields](operations.md#remote-mcp-endpoint).

---

## Client Configuration

Six of the seven tools read only the curriculum and need no model provider. For them, run `axiom-server-launch mcp` from an extracted release archive:

```json
{
  "mcpServers": {
    "axiom-engine": {
      "command": "/absolute/path/axiom-server-launch",
      "args": ["mcp"]
    }
  }
}
```

Use the launcher as the client command, because native diagnostics can appear on stdout and disrupt JSON-RPC framing. It [switches them off](configuration.md#native-logging), and it uses the native library beside it ([Run an archive](deployment.md#run-an-archive)).

With the image, set `command` to `docker` and `args` to `["run", "--rm", "-i", "axiom-engine:local", "mcp"]`, without `env`. Build that image first, or write the name of the published one ([Container image](deployment.md#container-image)).

For your own curriculum, add `"GRAPH_FILE": "/absolute/path/course.json"` to `env`. Without it the tools use the built-in computer science topics. With the image, mount the file and pass its path in the container: add `"-v", "/absolute/path/course.json:/course.json:ro", "-e", "GRAPH_FILE=/course.json"` to `args` before the image name.

`generate_study_plan` calls a model. Add the settings of your [model provider](configuration.md#model-provider-settings), here with an API key:

```json
{
  "mcpServers": {
    "axiom-engine": {
      "command": "/absolute/path/axiom-server-launch",
      "args": ["mcp"],
      "env": {
        "LLM_PROVIDER": "openai",
        "LLM_MODEL": "gpt-6-luna",
        "OPENAI_API_KEY": "your-api-key"
      }
    }
  }
}
```

With the image, keep the provider settings in `env` and add `"-e", "NAME"` to `args` before the image for each setting.

The file then holds your key, so let only your user read it.

To see whether the model fits before you use it, run `axiom-server-launch check-model` with the same settings in the environment: it makes [one model call](configuration.md#model-provider-settings) and prints its result, with the reason of a failure. An assistant shows only a short error, because the reason is in the log of the server.

The TypeScript client gives up after 60 seconds unless a request sets a longer `timeout`, and the default `REQUEST_TIMEOUT` of 55 seconds stays below that. If you raise it for a slow model, check the limit of your client.

Without `LLM_PROVIDER`, the tool uses `aws-bedrock`, so add `AWS_REGION`. Its credentials come from the standard [AWS credential chain](configuration.md#aws-credential-resolution). Without them it returns the error `bad_gateway`.

### Connect an assistant over HTTPS

A client of the [remote endpoint](#remote-endpoint) needs an access token for `MCP_PUBLIC_URL` and one of the protocol revisions 2026-07-28, 2025-11-25 and 2025-06-18. Your issuer decides how a person or an application gets that token. In Claude Code, keep it in an environment variable and add the server once:

```sh
claude mcp add-json --scope user axiom-engine '{"type":"http","url":"https://mcp.example/mcp","headers":{"Authorization":"Bearer ${AXIOM_TOKEN}"}}'
```

Claude Code replaces `${AXIOM_TOKEN}` each time it starts, so the file holds no token. Start `claude` with `AXIOM_TOKEN` set. A server from a `.mcp.json` file of a project works the same way, but Claude Code asks before it uses one.

Tested on 2026-12-24:

| Client | Version | Result |
|---|---|---|
| Claude Code | 2.1.357 | Connects and calls the tools. |
| Cursor, command line | 2026.12.23 | Connects and lists the tools, as an [older client](#older-clients). |
| Gemini CLI | 0.74.1 | Connects, as an older client. |
| MCP Inspector | 2.20.0 | Connects and lists the tools, as an older client. With `--protocol-era auto` it uses revision 2026-07-28. |
| OpenCode | 1.19.6 | Connects and calls the tools, as an older client. |
| OpenCode | 2.6.7 | Connects and lists the tools. |

**A private certificate authority.** If a private authority signed the certificates, both sides need its certificate as a PEM file:

- The service fetches the key set over HTTPS. Without the certificate every caller receives HTTP 503, and `auth.key_refresh_failed` has the class `tls`. Set `SSL_CERT_FILE` to the file. With the image, mount it and add `-e SSL_CERT_FILE=/etc/axiom/ca.pem` to the command of [Remote endpoint in Docker](#remote-endpoint-in-docker).
- Claude Code and other Node.js clients need `NODE_EXTRA_CA_CERTS=/path/ca.pem` in the environment of the client.

#### If the assistant answers without the tools

A client that cannot connect can still answer, from general knowledge and without saying so. The answer is then not an approved text and not the order of your curriculum, and the `instructions` of the server do not reach the model. After a change of the setup, check the connection before you trust an answer. In Claude Code, `claude mcp list` shows `Connected` or the cause:

- `UNABLE_TO_VERIFY_LEAF_SIGNATURE`: the client does not trust the certificate (`NODE_EXTRA_CA_CERTS`).
- `ECONNREFUSED`: the address is wrong or the service is stopped.
- `Server rejected the configured Authorization header (HTTP 401)`: the token is missing, expired or for another audience, or `AXIOM_TOKEN` is not set.
- `HTTP 429` with `rate_limit_exceeded`: the per-IP budget is spent. Connecting and listing the tools use it too.

The `status` and `reason` of the [`mcp.access`](operations.md#remote-mcp-endpoint) records show what the service answered, and the table there names the first check for each status.

---

## Planner Provider

MCP uses the model provider settings of HTTP (see [MCP mode configuration](configuration.md#mcp-mode-configuration)). For Bedrock, set `BEDROCK_REQUIRE_EXPLICIT_REGION=true` to require a valid `AWS_REGION` before the stdio transport starts. Startup logs on stderr include `llm_provider`, `llm_model`, and `aws_region_source`. See [Region resolution](configuration.md#region-resolution).

## Tool Tracing

`TRACING_ENABLED=true` enables the same OTLP exporter and standard `OTEL_*` settings as HTTP (see [Tracing](configuration.md#tracing)). Each admitted `tools/call` creates a server span named `tools/call <registered tool name>`. For an unknown tool name, the span is named `tools/call unmatched`. Plan calls include validation, graph, topic, model-call, and output spans. Tool logs (`mcp.tool`) carry request, trace, and span IDs. Protocol control messages create no tool spans, and stdout stays dedicated to JSON-RPC.

The tracing provider flushes on stdin EOF and signal shutdown. On a signal, tool draining, transport closure, and trace flushing share the remaining `SHUTDOWN_TIMEOUT`; HTTP-only `SHUTDOWN_DRAIN_DELAY` is ignored.

### LangSmith

`LANGSMITH_TRACING=true` enables LangSmith independently of the generic exporter. Tool roots are annotated as `chain` and model calls as `llm`, with request-ID metadata. Only traces containing a model call are exported to LangSmith; graph-only tools and protocol control messages do not consume its export queue.

### Captured Content

`TRACING_CONTENT_DESTINATIONS` and `TRACING_CAPTURE_CONTENT` follow the consent rules, the captured fields, the 32 KiB cap, and the learner-identifier exclusions of HTTP (see [Content capture](configuration.md#content-capture)). Trace export never writes to stdout, which carries only protocol frames.

---

## Available Tools

The MCP server exposes seven tools. `tools/list` returns a title and hints for each, over stdio and over the [remote endpoint](#remote-endpoint).

### Instructions for assistants

The server also sends the field `instructions` of the protocol in the answers to `initialize` and `server/discover`. The text says that an assistant can pass the names of the user as they are and finds the right ones with `list_topics`, which tool finds the missing prerequisite of a failed topic, which tools give the order of study without a model, that the explanations and links in their answers are approved by the operator, that the assistant gives these whole and writes the missing explanations, what `generate_study_plan` costs, and that its links can be unchecked. It is the same for every client, whatever the scopes of its token. The field is optional: a client decides whether its model sees the text.

### Titles and hints

Each tool sends its title as `title` and as `annotations.title`. A client shows `title` first, then `annotations.title`, then the tool name, so one that reads only the annotations still gets a title. The table lists the hints each tool sends in `annotations`.

| Tool | Title | Hints |
| --- | --- | --- |
| `generate_study_plan` | Generate study plan | `readOnlyHint` false, `destructiveHint` false, `idempotentHint` false, `openWorldHint` true |
| `get_cognitive_graph` | Get cognitive graph | `readOnlyHint` true, `idempotentHint` false, `openWorldHint` false |
| `get_next_topics` | Get next topics | `readOnlyHint` true, `idempotentHint` false, `openWorldHint` false |
| `get_study_order` | Get study order | `readOnlyHint` true, `idempotentHint` false, `openWorldHint` false |
| `get_topic_path` | Get topic path | `readOnlyHint` true, `idempotentHint` false, `openWorldHint` false |
| `get_topic_to_check` | Get topic to check | `readOnlyHint` true, `idempotentHint` false, `openWorldHint` false |
| `list_topics` | List topics | `readOnlyHint` true, `idempotentHint` false, `openWorldHint` false |

The six graph tools only read the loaded curriculum. `generate_study_plan` calls the configured model and uses provider tokens, so it is not marked read-only. `destructiveHint` and `idempotentHint` have a meaning only when `readOnlyHint` is false. For the read-only tools the server leaves out the first and sends the second with its default, false.

A hint is information, not a permission. Each client decides how to use it. The hints do not change the [scopes](#scopes-and-methods), the quota, the inputs or the outputs of a tool.

### New fields after an upgrade

A later version can add fields to a result. Ignore fields you do not know.

- The output schemas accept fields they do not describe, in every object, so a client that has the tool list of an older version keeps working after an upgrade.
- While replicas of two versions run, this also holds for a client with the newer list, if the new fields are optional.
- Required fields must still be present, and described fields must have the described type.
- The input schemas still refuse unknown arguments. If a version adds one, as 0.9.0 does with `vark_profile`, upgrade all `mcp-http` replicas together: a client that has the new tool list can send it, and an older replica answers with a tool error. The same holds for more than `MAX_FAILED_TOPICS` entries in `target_topics`, and since 0.10.0 for a plan without `vark_profile` and for optional arguments that are `null`. An older replica refuses a call of a tool that it does not have, such as `get_topic_to_check`, with HTTP 400.
- A client that has the tool list of version 0.4.0 or earlier must call `tools/list` again once, because those schemas refuse new fields.

### Optional arguments

In every tool, an optional argument that is `null` counts as left out, as in the HTTP API, although no input schema offers `null`. A required argument, an argument that the tool does not have and an element of a list still end in a tool error if they are `null`.

### `generate_study_plan`

Generates a prerequisite-ordered study plan for a learner from failed topics.

- **Parameters**:
  - `failed_topics` (array of strings, required): Concepts requiring remediation, matched canonically against the knowledge graph and bounded by `MAX_FAILED_TOPICS`.
  - `mastered_topics` (array of strings, optional): Known concepts, canonically resolved and deduplicated within `MAX_MASTERED_TOPICS`; must not overlap failed topics. Known prerequisites are excluded from generated study items while prerequisite chains remain complete.
  - `vark_profile` (string, optional): Form of the links (`visual`, `auditory`, `read_write`, or `kinesthetic`). Leave it out if the user has no preference; links of every type are then allowed. See [Validation rules](api.md#validation-rules) for what the field does not do.
  - `student_id` (string, optional): Learner identifier.
  - `course_id` (string, optional): Course identifier.
- **Output**: Structured JSON object containing `student_id`, `course_id`, `items` (ordered study items with explanation and learning resources), and `_meta` execution metadata. `explanation_source` and `resources_source` in each item say what a language model wrote and which explanations and links the operator approved (see [Response contract](api.md#response-contract)). The description of the tool asks the assistant to give the user the links of the model too, and to say that a model wrote them and nobody checked them.

The tool checks the [curriculum prompt budget](configuration.md#curriculum-prompt-budget) for all topics before dispatch. Set `PRESERVE_DISPLAY_JOINS=true` in the server environment to preserve contextual joiners and apply grapheme-safe truncation to resource titles and explanations (see [Response contract](api.md#response-contract)).

### `get_cognitive_graph`

Computes a depth-1 concept neighborhood around failed topics, classifying concepts into `failed`, `learning`, `mastered`, or `unassessed`.

- **Parameters**:
  - `topics` (array of strings, required): Concept names to assess.
  - `mastered` (array of strings, optional): Topics the learner has mastered, with the same canonical matching, limit, and overlap validation as the HTTP route. Only these topics get the state `mastered`; every other returned topic that is neither failed nor a prerequisite of a failed one is `unassessed`, with or without this list. Before 0.10.0 they were `mastered` when the list was left out.
  - `target_topic` (string, optional): Focus concept within `topics` to center the depth-1 subgraph around.
- **Output**: Structured JSON object containing `nodes` (`id`, `label`, `cognitive_state`) and `edges` (`source`, `target`, `relation`).

### `get_next_topics`

Lists the topics a learner can study now: topics that are not mastered and whose direct prerequisites are all mastered. It calls no model and stores nothing about the learner. It takes the same input and returns the same output as [`POST /api/v1/topics/next`](api.md#post-apiv1topicsnext), which also defines the search, the order, and the limits.

- **Parameters**:
  - `mastered_topics` (array of strings, optional): Known concepts, canonically resolved and deduplicated within `MAX_MASTERED_TOPICS`. A mastered topic does not make its prerequisites mastered.
  - `target_topics` (array of strings, optional): Goals, within `MAX_FAILED_TOPICS`. Only the targets that are not mastered and their prerequisites are searched. Omit it to search the whole curriculum.
  - `limit` (integer, optional): Number of topics to return, with the range and default of the `limit` field in the [API reference](api.md#post-apiv1topicsnext).
  - `vark_profile` (string, optional): Learning style that selects the approved links (`visual`, `auditory`, `read_write`, or `kinesthetic`). It does not change the topics.
- **Output**: Structured JSON object containing `topics` (objects with `name`, `prerequisites`, `dependents`, for a topic with an [approved explanation](knowledge-graph.md#approved-explanations) `explanation`, and for a topic with [approved links](knowledge-graph.md#approved-links) `resources`) and `total`, the number of matches before `limit` applies. Every list is `[]` when empty.

With `Variables` mastered and `limit` 2, the tool arguments and the `structuredContent` of the result are:

```json
{"mastered_topics": ["Variables"], "limit": 2}
```

```json
{
  "topics": [
    {"name": "Arrays", "prerequisites": [], "dependents": ["Binary Search", "Hash Tables"]},
    {"name": "Functions", "prerequisites": [], "dependents": ["Recursion"]}
  ],
  "total": 4
}
```

### `get_study_order`

Lists everything a learner still has to study to reach the target topics, in the order of a study plan. It calls no model and stores nothing about the learner. It takes the same input and returns the same output as [`POST /api/v1/topics/order`](api.md#post-apiv1topicsorder), which also defines the order, the limits, and what a mastered target does. An assistant can write the explanations that are missing itself, or show the order when `generate_study_plan` fails.

- **Parameters**:
  - `target_topics` (array of strings, required): Topics to reach, for example the failed ones, within the larger of `MAX_FAILED_TOPICS` and `MAX_MASTERED_TOPICS`. With the defaults that is 500, so one call can order the whole example curriculum.
  - `mastered_topics` (array of strings, optional): Known concepts, within `MAX_MASTERED_TOPICS`. They are left out, but their unmastered prerequisites stay.
  - `vark_profile` (string, optional): As in `get_next_topics`.
- **Output**: Structured JSON object containing `topics` (objects as in `get_next_topics`), `[]` when nothing is left to study.

For one target, the tool arguments and the `structuredContent` of the result are:

```json
{"target_topics": ["Recursion"]}
```

```json
{
  "topics": [
    {"name": "Functions", "prerequisites": [], "dependents": ["Recursion"]},
    {"name": "Recursion", "prerequisites": ["Functions"], "dependents": ["Dynamic Programming", "Merge Sort"]}
  ]
}
```

Each approved link adds about 150 bytes. With three links for each topic, an order of 84 topics of the example curriculum has 47 KB instead of 9 KB, and one of all 130 topics 72 KB instead of 13 KB. A client can keep an answer of that length from its model, which then does not see the order. With one link for each topic, the 130 topics have 33 KB. With an [approved explanation](knowledge-graph.md#approved-explanations) of 250 characters for each topic and no links, they have 47 KB, and with one of 1,000 characters 145 KB. The answer goes over the wire twice, as text and as structured data, so 97 KB and 292 KB.

### `get_topic_to_check`

Names the one topic to test a learner on next, to find which prerequisite of a failed topic is missing. After each test, add the topic to one of the two lists and call again, until `start_with` names the topic to begin with. It calls no model and stores nothing about the learner. It takes the same input and returns the same output as [`POST /api/v1/topics/check`](api.md#post-apiv1topicscheck), which also defines the choice, the limits and an example.

If the learner can simply tell you what they know, send that as `mastered_topics` to `get_study_order`; then no check is needed.

- **Parameters**:
  - `failed_topics` (array of strings, required): Failed concepts, and every checked topic that the learner failed, within the larger of `MAX_FAILED_TOPICS` and `MAX_MASTERED_TOPICS`.
  - `mastered_topics` (array of strings, optional): Known concepts, and every checked topic that the learner passed, within `MAX_MASTERED_TOPICS`. A topic in both lists is an error.
- **Output**: Structured JSON object containing `check` and `start_with` (one is an object with `name`, `prerequisites`, and `dependents`, the other `null`), `open_count` (number of topics that can still be the gap), and `known_topics` (array of names).

This tool assumes that a learner who knows a topic also knows its prerequisites. The other tools do not assume this. A mastered topic that requires a failed one is no proof of its prerequisites. `known_topics` shows every topic taken for known. One wrong answer leads to the wrong place, so use a short test for each check, for example two of three questions right, not a single question.

Once the gap is found, `get_study_order` with the topics that the learner failed at the start as `target_topics` and `known_topics` as `mastered_topics` lists everything that is left. The API reference says how to [go on from there](api.md#after-the-gap-is-found), also for a study plan and if a check was misleading.

### `list_topics`

Lists curriculum concepts sorted by stored name with direct prerequisites and direct dependents. The other tools accept these names.

- **Parameters**:
  - `q` (string, optional): Substring filter using canonical matching.
- **Output**: Structured JSON object containing a `topics` array of objects with `name`, `prerequisites`, and `dependents`.

### `get_topic_path`

Resolves a concept canonically and returns its full prerequisite chain in study order alongside direct dependents.

- **Parameters**:
  - `topic` (string, required): Concept name to inspect.
- **Output**: Structured JSON object containing `topic`, `prerequisite_chain` (transitive prerequisites in topological study order excluding the concept itself), and `dependents` (direct dependent concepts).

---

## Tool Error Handling

A failed tool call returns `isError: true` and one text content entry with this JSON:

```json
{
  "error": "validation_error",
  "details": "unknown topic: \"Unknown\""
}
```

An error has no `structuredContent`, because that would have to match the output schema of the tool. Read the error from the text.

If the arguments do not match the input schema, `details` names the wrong argument, for example `invalid tool arguments: required: missing properties: ["failed_topics"]`. This text can repeat a value that the client sent. The reason is cut after 300 characters, and control characters are replaced with spaces.

Tool errors carry no `Retry-After` value. Error codes and causes match the HTTP API (see [Error codes and HTTP statuses](api.md#error-codes-and-http-statuses)), with these MCP-specific details:
- `validation_error`: Also covers arguments that do not match the input schema, unsupported VARK profiles, unknown curriculum concepts, and exceeded topic limits.
- `curriculum_context_too_large`: `details` is `curriculum context exceeds the prompt budget; send fewer failed_topics if there are several, or mastered_topics that the learner already knows; if neither helps, the topic needs a larger prompt budget`.
- `service_unavailable`: Also covers new tool calls rejected during shutdown and, with `mcp-http`, calls that shutdown cuts off (`"server shutting down"`).
- `request_timeout`: Indicates the request was canceled.
- `bad_gateway`, `gateway_timeout`, `internal_error`: Mirror the HTTP API (`internal_error` covers unexpected server errors or a recovered planner panic determining the plan failure).

A panic in a tool returns `internal_error`, unless a cancellation, a deadline, or an earlier error from another topic determines the plan failure. The records `planner.panic` and `panic.recovered` are written also when tracing is disabled (see [Planner panics](operations.md#planner-panics)).

---

## Running in Docker

The commands below run a local build. [Container image](deployment.md#container-image) shows how to build it, how to use the published image instead, and which read-only and privilege-dropping flags to add for production.

Run the MCP server in the container image using standard I/O redirection without allocating a pseudoterminal:

```sh
docker run --rm -i \
  -e AWS_REGION=us-east-1 \
  -e AWS_ACCESS_KEY_ID \
  -e AWS_SECRET_ACCESS_KEY \
  axiom-engine:local mcp
```

The container image preconfigures `BAML_LIBRARY_PATH=/app/libbaml_cffi.so`, `BAML_LIBRARY_DISABLE_DOWNLOAD=true`, and `BAML_LOG=off`. Do not pass `-t` (`--tty`), because allocating a TTY corrupts JSON-RPC framing.

### Remote endpoint in Docker

The image's default command exposes only the HTTP API port. To run the remote endpoint instead:

1. Create a network, so that the container can have a fixed address. If Docker reports an overlap, choose another free range and use an address from it in step 4:

   ```sh
   docker network create --subnet 10.77.0.0/24 axiom
   ```

2. Create `axiom.env` with `touch axiom.env && chmod 600 axiom.env`, so that only you can read it, because it can hold your provider key. Write one `NAME=value` on each line, without `export` and without quotes:
   - `AXIOM_AUTH_MODE`, `AXIOM_AUTH_ISSUER`, `AXIOM_AUTH_AUDIENCE`, `AXIOM_AUTH_JWKS_URL`, `AXIOM_TENANT_QUOTA_ENABLED` and `REDIS_URL`, as in the example under [Remote endpoint](#remote-endpoint). `localhost` in `REDIS_URL` would be the container itself, so name a host that the network `axiom` can reach.
   - The settings of your [model provider](configuration.md#model-provider-settings), which only `generate_study_plan` uses.

3. On Linux, let the container read the key. Its process has the user and group ID 65532, and these commands give access to that group but not to everybody. The group must also be able to enter the directory:

   ```sh
   sudo chown root:65532 /etc/axiom/tls.key
   sudo chmod 640 /etc/axiom/tls.key
   ```

4. Start the endpoint. The command mounts the certificate and key, binds to the container's address, publishes its port, and disables the image's health check, because that check probes the HTTP API:

   ```sh
   docker run --rm --no-healthcheck --stop-timeout 65 -p 8443:8443 -v /etc/axiom:/etc/axiom:ro \
     -e MCP_BIND_ADDR=10.77.0.10:8443 -e MCP_PUBLIC_URL=https://mcp.example/mcp \
     -e MCP_TLS_CERT_FILE=/etc/axiom/tls.crt -e MCP_TLS_KEY_FILE=/etc/axiom/tls.key \
     --env-file axiom.env --network axiom --ip 10.77.0.10 axiom-engine:local mcp-http
   ```

---

## Testing with MCP Inspector

Inspect and run tools interactively with the official MCP Inspector. It passes only a few basic variables, such as `HOME` and `PATH`, from your shell to the server, so give each setting with its own `-e`:

```sh
npx @modelcontextprotocol/inspector \
  -e AWS_REGION=us-east-1 \
  /absolute/path/axiom-server-launch mcp
```

Use the [library of your platform](deployment.md#run-an-archive) and the settings of your [model provider](configuration.md#model-provider-settings). To keep an API key out of the shell history, pass it from a variable, for example `-e OPENAI_API_KEY="$OPENAI_API_KEY"`. While the Inspector runs, the key is still visible in the process list, so do not do this on a machine that you share.

The command above starts the local server. For the remote endpoint, give the URL and the token. With `--protocol-era auto`, the version in the [table](#connect-an-assistant-over-https) uses revision 2026-07-28 instead of an older one:

```sh
npx @modelcontextprotocol/inspector --cli https://mcp.example/mcp --transport http \
  --header "Authorization: Bearer $AXIOM_TOKEN" --protocol-era auto --method tools/list
```

---

## For maintainers

### In-process Streamable HTTP

`internal/mcpserver.NewStreamableHTTPHandler` constructs an `http.Handler` for in-process use with the seven curriculum tools. It accepts `POST` with `Mcp-Protocol-Version: 2026-07-28` and the corresponding JSON-RPC request metadata, returning JSON or request-scoped SSE. It allows an absent `Origin` and checks that a supplied origin matches the request scheme and host. Unlike the remote endpoint, it refuses [older clients](#older-clients), with an error that names the revision. See [MCP Streamable HTTP specification](https://modelcontextprotocol.io/specification/2026-07-28/basic/transports/streamable-http).

Reuse one handler across requests to share `LLM_MAX_CONCURRENCY` and `LLM_QUEUE_TIMEOUT`. The body and the request ID have the [limits](#limits) of the remote endpoint. The handler sets no read deadline, so set `ReadTimeout` on the hosting `http.Server`. Closing a response cancels reasoning and graph traversal for that request. The fixed HTTP registry advertises tool discovery and invocation. The hosting `http.Server` owns graceful shutdown and drains active requests.

Hosts managing a live curriculum can use `NewStreamableHTTPHandlerWithCurriculum` to share snapshots across the same tool registry.

Response writes use the configured HTTP write timeout (`REQUEST_TIMEOUT + 10s`). Middleware wrapping the response writer must forward `SetWriteDeadline` or provide `Unwrap` so the handler can reach the underlying writer. If the handler cannot set the deadline, it returns HTTP 500 before dispatch. See [Go `http.ResponseController`](https://pkg.go.dev/net/http#ResponseController).
