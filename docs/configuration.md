# Configuration

The service reads its settings once at startup in `internal/config`. The AWS SDK and the OpenTelemetry SDK also read their own variables. The service fails immediately during initialization if any variable violates format constraints, boundaries, or relational rules.

## Environment Variables

- Boolean settings accept exactly `true` or `false`, in lower case and without padding. An empty or unset value uses the default and any other value fails startup.
- Durations use Go syntax, such as `30s`, `1m` or `5m`.

### Server settings

| Variable | Default | Meaning and bounds |
|---|---|---|
| `CORS_ALLOWED_ORIGINS` | `""` (unset) | `*` alone, or comma-separated `http://` or `https://` URLs without path, query or fragment. Unset or empty disables the CORS middleware. See the notes below. |
| `HTTP_BIND_ADDR` | `""` (unset) | One IPv4 or IPv6 address without a port, such as `127.0.0.1`, `::1` or `10.0.0.5`. The HTTP API listens on that address and `PORT` only. Unset, empty or `::` listens on every address, and `0.0.0.0` on every IPv4 address. A name, a zone (`fe80::1%en0`), brackets, a port, a multicast address or white space stops the start. See [Address of the HTTP API](deployment.md#address-of-the-http-api). |
| `HTTP_LISTENER` | `fiber` | `fiber` or `net-http`. An unset or empty value uses Fiber. See [HTTP Listener](#http-listener). |
| `LOG_LEVEL` | `info` | `debug`, `info`, `warn` or `error`, case-insensitive. Minimum level of the structured JSON log on standard output, or on standard error with `axiom-server mcp`. Diagnosing a failed plan and rotating a shared token need `warn` or lower: `planner.failed` and `auth.previous_token_used` are `WARN` records, so at `error` they are never written. |
| `METRICS_ENABLED` | `false` | `true` serves Prometheus metrics at `GET /metrics`. `false` returns HTTP 404 there and allocates no collectors. See the notes below. |
| `PORT` | `8080` | Integer from `1` to `65535`. TCP port on which the HTTP server listens. |
| `REQUEST_TIMEOUT` | `55s` | Positive duration. Total deadline for servicing a request in the reasoning pipeline. Must be at least `LLM_TIMEOUT`. |
| `SHUTDOWN_DRAIN_DELAY` | `0s` | Duration of `0s` or more. Wait after a shutdown signal before the TCP listener closes. See [Shutdown timing](#shutdown-timing). |
| `SHUTDOWN_TIMEOUT` | `max(REQUEST_TIMEOUT + 5s, 11s)` (`60s` with the default `REQUEST_TIMEOUT`) | Duration of at least `11s` in HTTP mode. Time to drain in-flight work on shutdown. See [Shutdown timing](#shutdown-timing). |
| `SWAGGER_ENABLED` | `true` | `true` registers Swagger UI and OpenAPI routes. `false` removes them, so requests return HTTP 404. See the notes below. |
| `TRUSTED_PROXIES` | `""` (unset) | Comma-separated IPv4/IPv6 addresses, without a zone such as `%eth0`, or CIDRs of proxies that Fiber trusts to supply the client IP in `X-Forwarded-For`. Unset ignores proxy headers. |

- `CORS_ALLOWED_ORIGINS=https://*.example.com` allows every subdomain, also deeper ones such as `https://b.a.example.com`, but not `https://example.com` itself. Scheme and port must match, so list `https://*.example.com:8443` for another port. A `*` anywhere else fails startup. The default ports `:443` for `https` and `:80` for `http` are removed, because browsers do not send them.
- **Warning:** `METRICS_ENABLED=true` serves `GET /metrics` without authentication and without consuming rate limit tokens. Restrict access at the network or proxy level.
- `SWAGGER_ENABLED=true` registers `/swagger/*` and `/swagger/doc.json` with a dedicated Content-Security-Policy header. With `false`, the Swagger UI, specification and asset routes return HTTP 404 with the standard `not_found` error envelope.

#### Shutdown timing

- During `SHUTDOWN_DRAIN_DELAY`, `/readyz` returns HTTP 503 while the listener continues accepting traffic. Negative, malformed, or overflowing durations fail startup.
- `SHUTDOWN_TIMEOUT` is the maximum time to drain in-flight HTTP connections during graceful shutdown on `SIGINT`, `SIGTERM` or, without curriculum reloads, `SIGHUP`. The drain delay precedes this window, and trace shutdown flushes within the remaining post-drain deadline.
- In HTTP mode the minimum is `11s`, so a client that holds an incomplete request until the 10-second read timeout cannot push shutdown past its budget. With `HTTP_LISTENER=net-http`, set at least `12s` if clients use HTTP/2: closing the connection of such a request, if it began before the listener closed, takes up to 1.55 seconds more, and shutdown can otherwise end with an error.
- In-flight request work is cancelled shortly before this deadline (see [Graceful shutdown](deployment.md#graceful-shutdown)). With the minimum of `11s`, a running request therefore has 10s to finish, or 9.2s with `HTTP_LISTENER=net-http`.
- `SHUTDOWN_TIMEOUT` also bounds MCP shutdown. See [MCP Mode Configuration](#mcp-mode-configuration).

### Authentication settings

| Variable | Default | Meaning and bounds |
|---|---|---|
| `AXIOM_AUTH_DISABLED` | `false` | `true` accepts requests without authentication and logs `auth.disabled` at startup. Use it only for a trial on your own computer and stop the service afterwards: a web page that is open in a browser on the same computer can reach it too. Leave the mode, both shared tokens and all verified-mode settings unset. |
| `AXIOM_AUTH_MODE` | unset | `shared` or `verified`. `verified` selects [verified access-token authentication](#verified-http-authentication). Unset means shared unless `AXIOM_AUTH_DISABLED=true`. |
| `AXIOM_INTERNAL_TOKEN` | unset | At least 32 visible ASCII characters (`0x21`–`0x7E`). Required verbatim in shared mode, in `X-Internal-Token` or `Authorization: Bearer`. |
| `AXIOM_INTERNAL_TOKEN_PREVIOUS` | unset | Same format as the current token, with a different value. Optional second credential for [shared-token rotation](deployment.md#token-rotation). |

### Rate limit, replay and storage settings

| Variable | Default | Meaning and bounds |
|---|---|---|
| `AXIOM_TENANT_QUOTA_ENABLED` | `false` | `true` enables [shared tenant quotas](#shared-tenant-quotas), which need verified authentication and Redis. |
| `AXIOM_TENANT_QUOTA_MAX` | `50` | `1` to `100000`. Default maximum protected actions per verified tenant within the tenant window. |
| `AXIOM_TENANT_QUOTA_OVERRIDES` | `{}` | JSON object with up to 256 distinct tenant IDs and 64 KiB in total. Maps tenant IDs to integer maxima from `1` to `100000` for the configured issuer. |
| `AXIOM_TENANT_QUOTA_WINDOW` | `1m` | Whole-second duration from `1s` to `1h`. Shared sliding-window duration for the default limit and all overrides. |
| `IDEMPOTENCY_MAX_ENTRIES` | `10000` | Positive integer. Maximum plan responses retained in memory per process replica for replay. At capacity, expired entries are evicted before oldest entries. The size of all stored plans has a [fixed limit](#rate-limit-replay-and-storage-settings) too. A running request does not count and is never evicted. |
| `IDEMPOTENCY_TTL` | `24h` | Duration of `0s` or more. How long successful plan responses are kept for replay when an `Idempotency-Key` is supplied. `0s` disables plan replay and header handling. |
| `RATE_LIMIT_MAX` | `50` | Positive integer. Maximum requests per client IP within `RATE_LIMIT_WINDOW`. See [Rate limits and Redis](#rate-limits-and-redis). |
| `RATE_LIMIT_WINDOW` | `1m` | Whole-second duration of at least `1s`. Sliding window of the IP limit. See [Rate limits and Redis](#rate-limits-and-redis). |
| `REDIS_URL` | `""` (unset) | Valid `redis://` or `rediss://` URL of the optional shared request storage. See [Rate limits and Redis](#rate-limits-and-redis). |

The `IDEMPOTENCY_TTL` period starts when a response completes successfully. It does not time out a running reservation.

Without Redis, the plans stored for an `Idempotency-Key` stay in the memory of the process. They are compressed there. At the default of `10000` plans with explanations of one sentence, they need up to about 20 MB for plans with one topic and 60 MB for plans with ten. They never need much more: all stored plans together have at most 48 MiB when compressed, and above that the oldest ones are dropped first, also if there are fewer than `IDEMPOTENCY_MAX_ENTRIES`. In a container with a small memory limit, lower `IDEMPOTENCY_MAX_ENTRIES` or set `REDIS_URL`. A retry whose plan is no longer stored is a new request: it can call the model again and get a different plan.

With Redis, `IDEMPOTENCY_MAX_ENTRIES` does not apply. A plan stays until `IDEMPOTENCY_TTL` ends and takes about 1.4 times the size of its response. All stored plans of all replicas together have at most 256 MiB, with 1 KiB for the keys of each one. That is enough for about 20,000 plans with ten topics and explanations of one sentence. Above that, the oldest ones are dropped first, and their keys are free again: a retry with such a key is a new request. Give Redis at least 512 MB, so that the plans, the rate limits and the quotas fit. Replicas of 0.16.0 and earlier do not count their plans toward this limit.

#### Rate limits and Redis

- `RATE_LIMIT_MAX` counts authenticated `/api/v1` requests, or every request when `AXIOM_AUTH_DISABLED=true`. Requests beyond it receive HTTP 429 `rate_limit_exceeded` and do not count.
- IPv6 addresses in the same `/64` subnet share a single bucket. See [Rate Limiting](api.md#rate-limiting).
- Without `REDIS_URL`, each process keeps budgets and idempotency records in its own memory. With it, replicas share both in Redis under the `axiom:` prefix, and whole-second sliding windows enforce `RATE_LIMIT_WINDOW` across all of them.
- Startup checks Redis for at most 3 seconds, a fixed limit. If an answer takes too long, the service asks again within that time. When the 3 seconds are over, or on any other failure, startup ends with exit code 1.
- After startup the Redis client does not repeat a command. It tries to open a connection up to 5 times by default, 100 ms apart. The parameters `dialer_retries` and `dialer_retry_timeout` in `REDIS_URL` change the count and the pause.
- Each connection attempt takes at most 1 second, and each read and each write at most 500 ms, also during the startup check. No setting changes these three limits. A request fails with HTTP 503 `service_unavailable` when a read or write exceeds its limit or no connection attempt succeeds.
- In `REDIS_URL`, write special characters of the password percent-encoded, for example `@` as `%40`, `/` as `%2F`, `#` as `%23` and `:` as `%3A`.
- `rediss://` connects with TLS. The certificate must name the host in `REDIS_URL`, and the service trusts [the same authorities](#connections-to-the-provider) as for a model provider, so an internal one needs `SSL_CERT_FILE`. The service has no client certificate, but Redis requires one by default: set `tls-auth-clients no` in Redis. If the port has no TLS, the start fails with `no answer in time`.
- A Redis user of its own needs only the rights below, tested with Redis 7.4 and Valkey 9.2. Write both lines into a file `users.acl`, with a password of your own. The first line turns off the user `default`, who otherwise may do everything without a password. Leave it out if other programs use this Redis without a user.

  ```
  user default off
  user axiom on >change-me resetchannels ~axiom:* +ping +hello +select +client|setinfo +eval +evalsha +time +del +expire +pexpire +hexists +hget +hmget +hset +zadd +zincrby +zrange +zrem +zscore
  ```

  Start Redis with this file, for example with the official image:

  ```sh
  chmod 644 users.acl
  docker run -d --name redis --network axiom -v "$PWD/users.acl:/users.acl:ro" redis:7.4-alpine redis-server --aclfile /users.acl
  ```

  Name the user in the URL, here `redis://axiom:change-me@redis:6379` for a service in the same [network](deployment.md#container-network).

  In a Redis that already runs, enter the second line in `redis-cli` with `ACL SETUSER` in place of `user`. Then save it with `ACL SAVE`, or with `CONFIG REWRITE` if Redis has no ACL file, because otherwise it is gone after a restart. Without an ACL file and a config file, as in the official image, both fail.

  The start checks only the connection. If a right is missing, requests get HTTP 503, and `storage.failed` has the `error_class` `permission`.

- With Redis, pending idempotency reservations are leased for `REQUEST_TIMEOUT + 3s`. In memory they last until the request ends.
- Connection error logs omit credentials and URLs. While the client cannot open a connection, it reports this as `redis.client_failed`, at most one record every 30 seconds. [Log format](deployment.md#log-format)

### Model provider settings

| Variable | Default | Meaning and bounds |
|---|---|---|
| `ANTHROPIC_API_KEY` | `""` (unset) | API key for Anthropic model calls. Required when `LLM_PROVIDER=anthropic`. See the note on API keys below. |
| `GOOGLE_API_KEY` | `""` (unset) | API key for Google AI model calls. Required when `LLM_PROVIDER=google-ai`. See the note on API keys below. |
| `LLM_API_KEY` | `""` (unset) | Optional API key sent to `openai-generic` endpoints. See the note on API keys below. |
| `LLM_BASE_URL` | `""` (`http://localhost:11434/v1` for `ollama`) | Absolute HTTP or HTTPS URL without credentials, query or fragment. Startup logs `llm.api_key.plaintext` at `WARN` with `setting="LLM_BASE_URL"` when an API key is sent over `http://` to a non-loopback host. Only `localhost`, `127.0.0.0/8` and `::1` count as loopback; other spellings, such as `127.1`, also cause the record. See the note below. |
| `LLM_MODEL` | `amazon.nova-micro-v1:0` (`aws-bedrock` only) | Non-empty string without surrounding whitespace. Model identifier passed to the provider. Required for every provider other than `aws-bedrock`. |
| `LLM_PROVIDER` | `aws-bedrock` | `aws-bedrock`, `openai`, `anthropic`, `google-ai`, `ollama` or `openai-generic`. Selects the LLM provider for the reasoning planner. |
| `OPENAI_API_KEY` | `""` (unset) | API key for OpenAI model calls. Required when `LLM_PROVIDER=openai`. See the note on API keys below. |

`LLM_BASE_URL` is the custom API base URL for `openai`, `ollama` and `openai-generic`. It is required for `openai-generic`, optional for `openai` and `ollama`, and not allowed for other providers. Write it up to the path of the API, such as `/v1`, without `/chat/completions`: the service adds the rest, and an address with a `?` or `#`, or with a space at the end, is refused.

Every request limits the reply to `LLM_MAX_OUTPUT_TOKENS`. How it does so, and whether it sets a temperature, depends on the provider:

| `LLM_PROVIDER` | Field for the reply limit | `temperature` |
|---|---|---|
| `anthropic` | `max_tokens` | not sent |
| `aws-bedrock` | `maxTokens` | `0.1`, not sent to Claude and OpenAI GPT models, except `gpt-oss` |
| `google-ai` | `maxOutputTokens` | not sent |
| `ollama`, `openai-generic` | `max_tokens` | `0.1` |
| `openai` | `max_completion_tokens` | not sent |

- Claude 4.7 and later answer a `temperature` of `0.1` with HTTP 400. OpenAI reasoning models can do the same for `temperature` and for `max_tokens`, and later Gemini models for `temperature`. Without `temperature` the default of the model applies, and replies to the same request can vary more.
- An OpenAI-compatible server behind `openai` must know `max_completion_tokens` and end a complete reply with the finish reason `stop`. If it does not, use `openai-generic` and move the key from `OPENAI_API_KEY` to `LLM_API_KEY`. If a server behind `openai-generic` refuses `max_tokens` or `temperature`, because it passes them on to a model that reasons, use `openai` with `LLM_BASE_URL`.
- With `openai`, `openai-generic` and `ollama`, the content of a reply can be a text or a list of parts. Models of Mistral write a list when they reason. The service joins the parts of type `text` in their order and leaves the others out, such as the reasoning (`thinking`).
- On Bedrock, Claude and OpenAI GPT models are recognized by `anthropic.claude` or `openai.gpt-` in `LLM_MODEL`, also with a region prefix such as `us.` or in the ARN of an inference profile. With an ARN that does not name its model, such as that of an application inference profile or of provisioned throughput, `temperature` is sent and a current Claude or GPT model refuses the request. Use the model ID or the system inference profile instead.

The key of the selected provider may contain only visible ASCII characters (`0x21`–`0x7E`). A space or a line break, for example at the end of a key from a file, fails startup. `LLM_API_KEY` may also contain spaces and other characters, but no control characters and no space at either end. Keys of other providers are not read.

`axiom-server check-model` shows with one call whether a model fits these settings and your curriculum. It makes one model call, which a paid provider bills. It needs no token and reads the same settings as `axiom-server mcp`.

- The call is the one with the most prerequisites that a single topic needs, so a short topic cannot hide a limit that is too low.
- It prints one JSON line with the `outcome`, the seconds, the tokens and the limits, and ends with exit code 0 if the reply is complete and explains the topic, otherwise with 1. A reply that was cut at the limit counts as a failure, also if a plan could still use it. [Diagnostic and Mitigation Steps](operations.md#diagnostic-and-mitigation-steps) explains a failure. The `reason` `missing_topic` means that the reply left out the topic itself.
- If every topic has an approved explanation, it prints `{"outcome":"not_needed"}` and makes no call.

#### Connections to the provider

For every provider except `aws-bedrock`:

- **Certificates:** the service trusts the certificate authorities of the system. To trust an internal one too, name its PEM file in `SSL_CERT_FILE`. On Linux, a file that cannot be read is ignored. On macOS, the file replaces the authorities of the system, so it must have every one that you need, and with a file that cannot be read each call fails with `reason` `tls`. The image has the public authorities. Another host needs its package of CA certificates. TLS 1.2 is the minimum.
- **Proxies:** `HTTPS_PROXY` counts for `https://` addresses and `HTTP_PROXY` for `http://`. `ALL_PROXY` counts where the matching one is unset. `NO_PROXY` lists hosts without a proxy, and `localhost` and loopback addresses never use one. The names also work in lower case. The address of a proxy begins with `http://`, `https://` or `socks5://`. Write special characters of its password percent-encoded, for example `@` as `%40`. `HTTPS_PROXY` and `HTTP_PROXY` also count for the key set of `AXIOM_AUTH_JWKS_URL` and the receivers of traces, but `ALL_PROXY` does not. List an internal collector in `NO_PROXY`. Redis is never reached through a proxy.
- **Redirects:** the service follows one only to the same host and port, or from `http://` to `https://` on the default ports, and only with status 307 or 308. The API key never goes to another server.
- **Requests** use HTTP/1.1, open one connection each, and name the service as `User-Agent: axiom-engine/<version>`.

For `aws-bedrock`, the proxies, the authorities of the system, TLS 1.2 and HTTP/1.1 are the same. To trust other authorities, name a PEM file in `AWS_CA_BUNDLE`, which then replaces those of the system. Redirects are not followed, and the metadata addresses of an instance or a container are never asked through a proxy.

The service reads these variables once at startup, and for `aws-bedrock` again [after a minute](#aws-bedrock-settings).

What a provider stores depends on its terms and on your account. The requests hold names of topics and, if one is given, the learning style, but [no learner identifiers](../SECURITY.md#data-handling). Google stores the requests and replies of projects with billing that were created since 26 October 2026, by default for up to 55 days; you can turn this off on the Logs page of Google AI Studio. Without billing, Google may use them to improve its products, except in the European Economic Area, Switzerland and the United Kingdom.

### Planner and request limit settings

| Variable | Default | Meaning and bounds |
|---|---|---|
| `LLM_MAX_CONCURRENCY` | `16` | `1` to `1024`. Maximum simultaneous in-flight provider calls across the entire process. |
| `LLM_MAX_CONTEXT_EDGES` | `256` | Positive integer. Maximum distinct tuples in one model call: the shared local neighborhood, including edges touching depth-two nodes, and added relations of [distant prerequisites](#distant-prerequisites). |
| `LLM_MAX_OUTPUT_TOKENS` | `4096` for the default model, see [Default reply limit](#default-reply-limit) | Integer from `256` to `65536`. Maximum tokens of one model reply, which covers one topic. Explanations in Arabic and Hindi took up to about 430 tokens for each entry, so allow about 6,000 for lists of 12. The model must allow the value. For Ollama, it also sets the part of the context that is reserved for the reply. |
| `LLM_MAX_PREREQUISITES` | `12` (`7` for Ollama) | Positive integer. Maximum prerequisite entries in one model call, after excluding mastered prerequisites and those with an [approved explanation](knowledge-graph.md#approved-explanations). A topic with more gets several calls, see [Long topics](#long-topics). |
| `LLM_MAX_REQUEST_INPUT_BYTES` | `131072` | Integer at least `LLM_MAX_TOPIC_INPUT_BYTES`. Maximum combined accounted input bytes across the calls of one plan request, without second tries. |
| `LLM_MAX_RETRIES_PER_PLAN` | `1` | Integer from `0` to `100`. Maximum second tries of one plan for topics whose model reply cannot be used. Each topic gets at most one. `0` turns them off. See the notes below. |
| `LLM_MAX_TOPIC_INPUT_BYTES` | `16384` (`4480` for Ollama at `4096` context tokens) | Integer at least `3094`. Maximum accounted input bytes for one model call. Ollama also applies its context ceiling. |
| `LLM_OLLAMA_CONTEXT_TOKENS` | `4096` | Integer at least `LLM_MAX_OUTPUT_TOKENS` plus `662`, which is `2710` by default. Provisioned Ollama context that bounds the topic budget when `LLM_PROVIDER=ollama`. Set the same context on the Ollama server. |
| `LLM_QUEUE_TIMEOUT` | `min(2s, LLM_TIMEOUT / 2)` (`2s` with the default `LLM_TIMEOUT`) | Positive duration less than `LLM_TIMEOUT` when set. Maximum wait for a topic's concurrency permit. See the notes below. |
| `LLM_REASONING_EFFORT` | `none` for `ollama`, `default` for every other provider | `default`, `none`, `minimal`, `low`, `medium` or `high`, in lower case. How much a model reasons before it answers. `default` sends nothing, so the model decides. See [Reasoning effort](#reasoning-effort). |
| `LLM_TIMEOUT` | `45s`, or `REQUEST_TIMEOUT` minus `5s` if that is less, but at least `15s` | Positive duration. Maximum wait for an individual planner result after dispatch. Must fit within `REQUEST_TIMEOUT`, so a `REQUEST_TIMEOUT` below `15s` needs `LLM_TIMEOUT` too. See the notes below. |
| `MAX_FAILED_TOPICS` | `10` | Positive integer. Maximum unique failed topics accepted in a single adaptive plan or cognitive graph request, and unique `target_topics` in a next-topics request. It also limits the model calls of a plan: a failed topic needs one, a [long topic](#long-topics) several, and a topic without a missing text [none](knowledge-graph.md#approved-explanations). `LLM_MAX_RETRIES_PER_PLAN` can add more. A study order accepts as many `target_topics`, and a topic check as many `failed_topics`, as the larger of this value and `MAX_MASTERED_TOPICS`. |
| `MAX_MASTERED_TOPICS` | `500` | Positive integer. Maximum unique mastered topics accepted in a single adaptive plan, cognitive graph, next-topics, study-order or topic-check request. It is also the maximum of unique `target_topics` in a study-order request and of unique `failed_topics` in a topic-check request, unless `MAX_FAILED_TOPICS` is higher. With `MAX_FAILED_TOPICS`, it also sets the [body limit of `mcp-http`](mcp.md#limits). |

- On a queue timeout the JSON plan route returns HTTP 503 `service_unavailable` with `Retry-After: 1`. See [Queue Saturation](operations.md#queue-saturation).
- A plan runs at most `LLM_MAX_CONCURRENCY` topics at once. With a limit below the number of topics, the remaining topics start as earlier ones finish. The plan takes longer, and if it does not fit in `REQUEST_TIMEOUT` it ends with HTTP 504. While it runs, other plans can reach `LLM_QUEUE_TIMEOUT`, and so can its own remaining topics. [Queue Saturation](operations.md#queue-saturation) says how to choose the limit.
- `LLM_TIMEOUT` has no maximum. Once the connection to the provider is open, only `LLM_TIMEOUT` and `REQUEST_TIMEOUT` end a model call. Opening it has a fixed limit of 10 seconds. After that the call fails with `reason` `connection`, or with `deadline` if `LLM_TIMEOUT` ends first. Bedrock applies the 10 seconds to each attempt of `AWS_MAX_ATTEMPTS`.
- Keep `LLM_QUEUE_TIMEOUT` plus `LLM_TIMEOUT` within `REQUEST_TIMEOUT`. Otherwise the request deadline can cut a call that waited for a permit, and the circuit breaker counts it as a failure.
- With `LLM_MAX_RETRIES_PER_PLAN`, one unusable reply does not lose the whole plan. A plan then has at most that many model calls more than without it, each with up to `LLM_MAX_TOPIC_INPUT_BYTES` of input and `LLM_MAX_OUTPUT_TOKENS` of output. `LLM_MAX_REQUEST_INPUT_BYTES`, `RATE_LIMIT_MAX` and tenant quotas do not count them. A first call that took more than half of `REQUEST_TIMEOUT` gets no second try, so a slow model needs a higher value there. See [Second Try of a Topic](architecture.md#second-try-of-a-topic).
- `LLM_MAX_OUTPUT_TOKENS` and `LLM_TIMEOUT` also cover the reasoning of a model that reasons before it answers, and the defaults for the models of Anthropic, Google and OpenAI leave room for it. They were tested with stored replies of two Anthropic models, not with models of Google or OpenAI. If the log shows `token_limit` or `deadline`, lower the [reasoning effort](#reasoning-effort) first, because a study plan needs no reasoning. On Bedrock, which does not have this setting, or if that is not enough, raise the limit, `LLM_TIMEOUT` and `REQUEST_TIMEOUT` together: a longer reply also takes more time. With `ollama`, a higher limit also needs more context. For `LLM_MAX_OUTPUT_TOKENS=16000`, set `LLM_OLLAMA_CONTEXT_TOKENS=32768` and load that context in Ollama, because the default of `4096` stops startup with this reply limit.
- `SHUTDOWN_TIMEOUT` rises with `REQUEST_TIMEOUT` unless you set it. With `REQUEST_TIMEOUT=70s` it is `75s`, so the container needs a stop timeout of 80 seconds. In `docker-compose.yml`, set `stop_grace_period: 80s`; with the `65s` there, a stop can cut plans that still run. See [Graceful shutdown](deployment.md#graceful-shutdown).
- Check the timeouts of clients and proxies too. For assistants, see [Client Configuration](mcp.md#client-configuration).
- The byte limits are explained in [Curriculum prompt budget](#curriculum-prompt-budget).

#### Default reply limit

Without `LLM_MAX_OUTPUT_TOKENS`, the limit depends on the model:

| Model | Default |
|---|---|
| `anthropic`, `google-ai`, and `openai` without `LLM_BASE_URL`. `aws-bedrock` if `LLM_MODEL` contains `anthropic.claude` or `openai.gpt-` | `16000` |
| `openai-generic`, and `openai` with `LLM_BASE_URL`. `aws-bedrock` if `LLM_MODEL` contains `amazon.nova-`, as the default model does | `4096` |
| `ollama`, and `aws-bedrock` with any other model, or with an ARN that does not name its model | `2048` |

- The limit is a maximum, and providers bill only the tokens that a model writes.
- A server behind `openai-generic` can refuse a request if the prompt and the reply limit together exceed its context. With a context below about 8,192 tokens, set `LLM_MAX_OUTPUT_TOKENS=2048`.

#### Reasoning effort

The value of `LLM_REASONING_EFFORT` goes unchanged into the field that the provider documents:

| `LLM_PROVIDER` | Added to the request | Refused at startup |
|---|---|---|
| `openai`, `openai-generic`, `ollama` | `"reasoning_effort":"<value>"` | |
| `anthropic` | `low`, `medium`, `high`: `"output_config":{"effort":"<value>"}`. `none`: `"thinking":{"type":"disabled"}` | `minimal` |
| `google-ai` | In `generationConfig`: `"thinkingConfig":{"thinkingLevel":"<value>"}` | `none` |
| `aws-bedrock` | | Every value except `default` |

- A model that does not know the value answers with an error. The plan then fails, and the log shows `planner.failed` with the outcome `rejected` and `status` 400. The service does not try again without the field, so choose another value or `default`. After a change, [`axiom-server check-model`](#model-provider-settings) shows with one call whether the model takes the value.
- Claude models that always think refuse `none`, so every plan fails: Opus 5.5 and 5.6, Sonnet 5.5 and 5.6, and Fable. Use `low` for them. Haiku 5.5 accepts `none`. Haiku 4.5 knows no level and does not think by default, so leave `default` there.
- Other limits on the pages of the providers in December 2026: GPT-6 Luna accepts `none` but not `minimal`, and GPT-6.1 Sol neither of them. Gemini 3.8 Flash refuses `minimal`, and Gemini 2.5 every value except `default`.
- Mistral Small and Medium accept `none`. Mistral Large 4 accepts only `low`, `medium` and `high`, so leave `default` there or set `low`.
- Ollama knows `none` from version 0.12.4 on. Versions from 0.11.5 to 0.12.3 can refuse it: update Ollama, or set `LLM_REASONING_EFFORT=default`. A model that cannot stop reasoning, such as gpt-oss, uses its lowest level instead. Many versions refuse `minimal`.
- Only `none` was tried, with local models. The other values, and the fields for OpenAI, Anthropic and Google, follow the documentation of the providers.

### Response and resource link settings

| Variable | Default | Meaning and bounds |
|---|---|---|
| `PRESERVE_DISPLAY_JOINS` | `false` | `true` keeps contextual joiners and truncates at extended grapheme boundaries in HTTP and MCP resource titles and explanations. See the [response contract](api.md#response-contract). |
| `RESOURCE_LINK_CHECK` | `false` | `true` makes outbound HTTP reachability checks on learning resource URLs before plans return. See the notes below. |
| `RESOURCE_LINK_TIMEOUT` | `3s` | Positive duration. Budget for each distinct URL, counted from when the plan's links are queued. See the notes below. |
| `RESOURCE_LINK_APPROVED_ONLY` | `false` | `true` keeps every link of the model out of the `resources` of a plan. They then hold only the [approved links](knowledge-graph.md#approved-links) of the curriculum, and `[]` for a topic without any. See the notes below. |

- `RESOURCE_LINK_CHECK` checks only links of the model, never approved ones. With `true`, invalid URLs, timeouts, non-2xx statuses and refused destinations drop the resource. Both `RESOURCE_LINK_CHECK` and `RESOURCE_LINK_TIMEOUT` are validated at startup even when checking is disabled.
- `RESOURCE_LINK_TIMEOUT` includes waiting for a permit, the name lookup, redirects, HEAD and fallback GET. Link checks also end 500 ms before `REQUEST_TIMEOUT`, so that the finished plan is still returned. Links without a result by then are dropped like timeouts. The setting is used when `RESOURCE_LINK_CHECK=true`.
- `RESOURCE_LINK_APPROVED_ONLY` does not change plans that Redis already stores for an `Idempotency-Key`: a retry with the same key returns their links of the model until `IDEMPOTENCY_TTL` ends. It also does not remove an address from the text of an `explanation`, neither from one of the model nor from an [approved one](knowledge-graph.md#approved-explanations).

### Curriculum graph settings

| Variable | Default | Meaning and bounds |
|---|---|---|
| `GRAPH_FILE` | `""` (unset) | Path to a readable JSON file within the [curriculum limits](knowledge-graph.md#curriculum-limits). Unset or empty loads the embedded seed graph. |
| `GRAPH_RELOAD_ENABLED` | `false` | `true` reloads `GRAPH_FILE` on `SIGHUP`. Requires a valid, readable local regular file and Linux or macOS. When `false`, `SIGHUP` shuts the process down like `SIGTERM`, unless it was started with `SIGHUP` ignored, as with `nohup`. |

- The embedded seed graph is `internal/graph/seed.json`. An optional larger curriculum is described in [Example Computer Science Curriculum](knowledge-graph.md#example-computer-science-curriculum).
- Reload works for either HTTP listener, stdio MCP and remote MCP. Empty or unset loads the curriculum at startup only. See [Curriculum rollout](operations.md#curriculum-rollout).

### Tracing settings

| Variable | Default | Meaning and bounds |
|---|---|---|
| `LANGSMITH_API_KEY` | `""` (unset) | Secret sent in header `x-api-key`. Required when `LANGSMITH_TRACING=true`; startup then fails if it is missing or contains anything but visible ASCII characters (`0x21`–`0x7E`), such as a space or a line break. Never logged. |
| `LANGSMITH_ENDPOINT` | `https://api.smith.langchain.com` | Absolute HTTPS URL without credentials, query or fragment. HTTP is permitted only for `localhost` or loopback IPs. |
| `LANGSMITH_PROJECT` | `""` (unset) | Optional LangSmith project name sent in header `Langsmith-Project`, without line breaks and other control characters. Unset or empty omits the header. |
| `LANGSMITH_TRACING` | `false` | `true` enables OpenTelemetry tracing and exports model traces over OTLP/HTTP protobuf to `LANGSMITH_ENDPOINT/otel/v1/traces`. Requires `LANGSMITH_API_KEY`. |
| `TRACING_CAPTURE_CONTENT` | unset (same as `true`) | `false` removes content from every receiver. Unset or `true` grants nothing by itself. See [Content Capture](#content-capture). |
| `TRACING_CONTENT_DESTINATIONS` | `""` (unset or empty: no receiver) | Comma-separated `langsmith`, `otlp`, or both: the enabled receivers allowed to receive content. See [Content Capture](#content-capture). |
| `TRACING_ENABLED` | `false` | `true` enables OpenTelemetry tracing and exports traces over OTLP/HTTP protobuf to `OTEL_EXPORTER_OTLP_ENDPOINT` or `OTEL_EXPORTER_OTLP_TRACES_ENDPOINT`. |

- With `TRACING_ENABLED=false` (the default), no generic OTLP exporter is started.

### AWS Bedrock settings

These settings apply when `LLM_PROVIDER=aws-bedrock` and are ignored for other providers. The service was tested with local servers and recorded replies, not with an AWS account. [`axiom-server check-model`](#model-provider-settings) shows with one model call whether it works with yours.

| Variable | Default | Meaning and bounds |
|---|---|---|
| `AWS_ACCESS_KEY_ID` | `""` | IAM access key ID. Long-term key with `bedrock:InvokeModel` permissions. |
| `AWS_BEARER_TOKEN_BEDROCK` | `""` | API key of Amazon Bedrock. Used instead of all other credentials, and only for `https://` addresses. |
| `AWS_CA_BUNDLE` | `""` | Filesystem path. PEM file with the certificate authorities to trust instead of those of the system. If it has no certificate or cannot be read, each call fails with `reason` `tls`. |
| `AWS_CONFIG_FILE` | `$HOME/.aws/config` | Filesystem path. Override path for the shared AWS configuration file, used during region resolution. |
| `AWS_DEFAULT_REGION` | `""` (unset) | AWS region identifier, for example `us-east-1`. Fallback when `AWS_REGION` is unset or empty and `BEDROCK_REQUIRE_EXPLICIT_REGION` is off. |
| `AWS_MAX_ATTEMPTS` | `3` (SDK default) | `1` to `4294967295`. Maximum total attempts per Bedrock call, including the initial attempt. See the notes below. |
| `AWS_PROFILE` | `""` | Named profile. Selects an AWS profile configured in `~/.aws/credentials` or `~/.aws/config`. |
| `AWS_REGION` | `""` | AWS region identifier, for example `us-east-1`. Required when `BEDROCK_REQUIRE_EXPLICIT_REGION=true`. See [Region Resolution](#region-resolution). |
| `AWS_RETRY_MODE` | `standard` | `standard` or `adaptive`. Retry classification and backoff mode. See the notes below. |
| `AWS_SECRET_ACCESS_KEY` | `""` | IAM secret access key that corresponds to `AWS_ACCESS_KEY_ID`. |
| `AWS_SESSION_TOKEN` | `""` | STS session token. Temporary token for assumed roles or temporary STS credentials. |
| `BEDROCK_REQUIRE_EXPLICIT_REGION` | `false` | `true` requires and validates `AWS_REGION` at HTTP and MCP startup. See [Region Resolution](#region-resolution). |

- **Credentials** come from the first of these sources that has some: the two key variables, the selected profile, a web identity (`AWS_WEB_IDENTITY_TOKEN_FILE`), the container, the EC2 instance. If only one of the two key variables is set, the call fails.
- **Missing profile:** a call fails with `reason` `credentials` if the profile in `AWS_PROFILE` is missing or names a `source_profile` that is missing, and other credentials are not tried. Only a profile in `AWS_PROFILE` that is missing itself does no harm if the two key variables or `AWS_BEARER_TOKEN_BEDROCK` are set.
- **Changes:** the variables and files are read at most once a minute, so a new region, profile or key in a file counts after up to a minute, without a restart.
- **Repeated calls:** the service repeats a call after throttling, `ModelNotReadyException`, a request timeout, the status 500, 502, 503 or 504, a connection that did not open, and an answer that broke off. It decides by the status and the name of the error, never by its text, so a refused request is sent once. Before the second attempt it waits up to 1 second, then up to 2, 4 and so on, at most 20.
- Startup validates `AWS_MAX_ATTEMPTS` and `AWS_RETRY_MODE`. An explicitly empty or out-of-range `AWS_MAX_ATTEMPTS`, and an explicitly empty or unrecognized `AWS_RETRY_MODE`, fail startup.
- In `adaptive` retry mode, throttling slows down all calls of the process together, also their first attempts. The delays may accumulate up to `LLM_TIMEOUT`.

## Verified HTTP authentication

Set `AXIOM_AUTH_MODE=verified` to validate signed bearer access tokens before IP rate limiting or JSON replay. Leave both shared secrets unset. The HTTP server validates all settings before binding. The variables below require verified mode.

| Variable | Default | Accepted value |
|---|---|---|
| `AXIOM_AUTH_ALGORITHMS` | `RS256` | A comma-separated subset of `RS256` and `ES256`. Each algorithm may appear once. |
| `AXIOM_AUTH_ALLOW_UNTYPED_TOKENS` | `false` | `true` also accepts tokens with the type `JWT` or without a type. Read [Tokens without a type](#tokens-without-a-type) first. |
| `AXIOM_AUTH_AUDIENCE` | Required | One explicit API resource audience. The token must name this value in `aud`. |
| `AXIOM_AUTH_CLIENT_ID_CLAIM` | Unset | Optional top-level claim containing the stable caller identifier. Requires a registered-client list. |
| `AXIOM_AUTH_ISSUER` | Required | One exact HTTPS issuer URL. The token's `iss` must match it verbatim. |
| `AXIOM_AUTH_JWKS_URL` | Required | One HTTPS key set URL. The server fetches keys from this URL and rejects redirects. |
| `AXIOM_AUTH_REGISTERED_CLIENTS` | Unset | Comma-separated allowlist of up to 256 distinct client IDs. Requires a client ID claim. |
| `AXIOM_AUTH_SCOPE_CLAIM` | `scope` | Top-level claim containing the case-sensitive scopes, as a space-delimited string or as a list of strings. |
| `AXIOM_AUTH_TENANT_CLAIM` | `tenant_id` | Top-level claim containing the stable tenant identifier. |

- By default the caller is the `sub` claim.
- Claim mappings must be distinct and cannot reuse reserved token claims such as `sub`, `iss` or `aud`.
- The [API reference](api.md#verified-mode) lists the required scopes.

### Access token requirements

The HTTP API and `mcp-http` accept a token only if all of these are true. The answer does not say which one failed. The access record of the 401 names the one that the service found first in [`token_check`](deployment.md#log-format), with the word in brackets.

- **Header `typ`** (`type`): `at+jwt` or `application/at+jwt`. A token with `JWT` or without a type is refused unless [a setting](#tokens-without-a-type) allows it. Some issuers write `at+jwt` only [after a change](deployment.md#settings-for-keycloak).
- **Header `kid`** (`key`): the ID of a [usable key](operations.md#http-authentication) in the key set, for the algorithm in `alg`.
- **Header `alg`** (`algorithm`): one of `AXIOM_AUTH_ALGORITHMS`.
- **Signature** (`signature`): made with this key.
- **Other headers** (`format`): none of `jku`, `jwk`, `x5u`, `x5c`, `crit` and `b64`.
- **`iss`** (`issuer`): a string equal to `AXIOM_AUTH_ISSUER`.
- **`aud`** (`audience`): a string of visible ASCII characters, or a list of up to 16 different ones, that names `AXIOM_AUTH_AUDIENCE`. For `mcp-http` it names `MCP_PUBLIC_URL`.
- **Client** (`client`): only for [tokens without a type](#tokens-without-a-type).
- **`exp`** (`expired`): a time in the future, as a number of whole Unix seconds up to the year 9999. If it is missing or no such number, the word is `time`.
- **`nbf` and `iat`** (`time`): optional, of the same type, not in the future and before `exp`.
- **Tenant and caller** (`tenant`, `caller`): case-sensitive strings of 1 to 128 visible ASCII bytes. If `AXIOM_AUTH_CLIENT_ID_CLAIM` is set, that claim must hold an ID of `AXIOM_AUTH_REGISTERED_CLIENTS`, and a `sub`, if the token has one, must equal it.
- **Scope claim** (`scope`): up to 32 different scopes, as a string with one space between them or as a list of strings. Each has at most 128 visible ASCII bytes without `"` and `\`. If the claim is missing or empty, the token is valid without scopes, and every operation refuses it with HTTP 403 `insufficient_scope`.
- **`cnf`** (`sender`): absent. Tokens bound to a sender are not supported.
- **Names** (`format`): none given twice in the header or in the claims.
- **Form and size** (`format`): a signed JWT of three parts and at most 8 KiB. Some issuers give out opaque tokens, which are no JWT.

### Tokens without a type

Some issuers write `JWT` or no type into every token. With `AXIOM_AUTH_ALLOW_UNTYPED_TOKENS=true` the HTTP API and `mcp-http` accept such a token if it names its client in `client_id`, `azp`, `appid` or `cid` and this client is not in `aud`. If the token has several of these claims, this applies to each. Leave the setting off if your issuer can write `at+jwt`.

With the setting, the service no longer knows for certain that a token is an access token. It refuses the usual ID token, which has its client in `aud` or does not name it. It accepts these tokens if they have the audience, a tenant and a scope of the service:

- An ID token that names another client in `azp` than in `aud`, or that uses one of the four claims for something else, for example `cid` for a customer.
- A refresh token that the issuer signs with the same key.

Only the issuer can prevent this:

- Register the service at the issuer as an API of its own, apart from every client, and use its audience for nothing else.
- Grant `graph:read` and `plan:generate` only to clients that may use the service.
- Add neither its audience nor its scopes to ID tokens or refresh tokens.

## Shared tenant quotas

Set `AXIOM_TENANT_QUOTA_ENABLED=true` with `AXIOM_AUTH_MODE=verified` and a working `REDIS_URL`. The IP limit runs first and uses its own settings. Leave the tenant maximum, window and overrides unset when the feature is disabled.

- Overrides use the exact, case-sensitive verified tenant claim. An example policy is `{"school-east":100,"school-west":25}`. Tenant IDs follow the same format as signed claims.
- Startup rejects duplicate JSON member names and invalid limits.
- Use the same issuer, tenant mapping, limits, window and Redis database on all replicas. Restart the replicas together to change policy.
- Each tenant starts a fresh window on its first IP-admitted action when its stored window duration differs from the configured duration or is missing.
- Changes to the default or override maximum keep accrued usage when the window duration is the same.
- See [Deployment details](deployment.md#replicas-and-shared-storage).

## Curriculum prompt budget

JSON, SSE and MCP use the configured provider's inclusive limits. Each topic includes the shared neighborhood, added relations of [distant prerequisites](#distant-prerequisites), target, learning style if the request has one, and full prerequisite order without mastered topics and those with an [approved explanation](knowledge-graph.md#approved-explanations). A topic that needs no model call does not count.

- Accounting includes UTF-8 bytes, JSON escaping, graph lines, numbered prerequisite lines and a 3,072-byte allowance for instructions, the output schema and chat framing.
- The general defaults are 16,384 accounted bytes per model call (`LLM_MAX_TOPIC_INPUT_BYTES`, lower for Ollama as described below) and 131,072 accounted bytes per request (`LLM_MAX_REQUEST_INPUT_BYTES`), for up to ten unique failed topics by default. The request limit applies even when each call fits individually.
- The smallest valid input uses 3,094 accounted bytes for one edge, a one-byte target and the `visual` learning style. Both HTTP and MCP reject lower caps at startup. An input without a learning style uses fewer bytes; the lowest cap is the same.
- A topic that does not fit into one call is divided, see [Long topics](#long-topics). A request that still exceeds a limit returns `curriculum_context_too_large` before dispatch. No accepted request loses a prerequisite.
- For Ollama, the effective per-topic ceiling is 3,072 bytes plus the provisioned context in tokens minus 640 tokens for fixed text and framing and `LLM_MAX_OUTPUT_TOKENS` for the reply. Startup rejects topic caps above the calculated ceiling.
- At 4,096 context tokens, the default per-topic cap is 4,480 bytes and ten topics can account for up to 44,800 bytes together. With `LLM_MAX_OUTPUT_TOKENS=3000` the cap is 3,528 bytes.
- Set `LLM_OLLAMA_CONTEXT_TOKENS` to the loaded context. For a different Ollama selection or template, verify input and completion fit in the provisioned context before setting the limits.

### Long topics

A topic that fits into one model call gets one, with the shared neighborhood and its full prerequisite order. The service divides a topic into several calls if it has more than `LLM_MAX_PREREQUISITES` open prerequisites, which are those that are not mastered and have no [approved explanation](knowledge-graph.md#approved-explanations), or if the call would exceed the byte or edge limits.

- Each call asks for up to 7 prerequisites in study order, or fewer if `LLM_MAX_PREREQUISITES` is lower. A call that still exceeds the byte or edge limit is halved until it fits, for example with long names or names in Arabic or Hindi, which have more bytes for each character. Only if one prerequisite, or the topic alone, does not fit, the plan returns `curriculum_context_too_large`. In a test with a small model, lists of up to 7 were almost complete, while those with 8 to 12 lacked more than half of their entries.
- With Ollama, `LLM_MAX_PREREQUISITES` is 7 by default, so no call has a longer list. For a small model behind `openai-generic`, set it to 7 yourself.
- Instead of the neighborhood, each call carries only the relations between its prerequisites, the topic and the other prerequisites of the topic. A topic without prerequisites keeps one call, with only the relations to its direct neighbors.
- A divided topic does not ask again for prerequisites that an earlier topic of the same plan covers. If it has an approved explanation and nothing is left to ask for, it makes no call.
- All calls count against `LLM_MAX_REQUEST_INPUT_BYTES`, and a plan makes at most `MAX_FAILED_TOPICS` calls, plus second tries. With the default, a single topic can have up to 70 open prerequisites, or fewer if calls are halved. A plan that needs more calls returns `curriculum_context_too_large`: send fewer failed topics if there are several, or the topics that the learner has mastered. If neither helps, raise the limits.
- The calls run at the same time, each with its own concurrency permit. If one fails, the plan fails.
- With an `LLM_MAX_CONCURRENCY` below the number of calls, or a model server that answers one call after the other, the times add up. Four calls of 15 seconds then exceed a `REQUEST_TIMEOUT` of 55 seconds, and the plan returns HTTP 504 after it has paid for calls. Raise the timeouts, or raise `LLM_MAX_PREREQUISITES` so that long topics keep one call.

### Distant prerequisites

The shared neighborhood reaches two steps from the failed topics, with the relations of the concepts there. A prerequisite further away is in the prerequisite order, but no relation of the neighborhood names it. Larger models often leave such a prerequisite out, because the prompt tells them to keep to the relations. The plan is still returned, and [`prerequisites_missing`](api.md#post-apiv1adaptive-plan) counts them.

- **Models of Anthropic**, with `LLM_PROVIDER=anthropic` or a Bedrock model ID that contains `anthropic.claude`: if the order of a call has such a prerequisite, the call also gets all relations of the topic and its prerequisites with each other. In a test, two of these models left out a third to a half of such prerequisites without these relations and none with them.
  - The relations are added last, and only if the call and the whole request stay within the limits. They never divide a topic and never make a request fail.
  - With the general limits, 66 of the 130 topics of the example curriculum get them, 3 relations on average and at most 9, and 5 of the 23 built-in ones.
- **All other models** get the request without them, because it is not known how more relations change their answers, for example the language. An application inference profile on Bedrock does not name its model, so it counts as another one.
- **A setting for all models:** with `LLM_MAX_PREREQUISITES=3`, every topic with a distant prerequisite is [divided](#long-topics), and each call has a relation for every prerequisite that it asks for. One plan of each example topic then takes 360 calls instead of 161, and a single topic up to 8. Only if mastered topics or approved explanations leave 3 or fewer prerequisites to ask for, the topic keeps one call.

### Effect of the default limits

- The 12-entry prerequisite limit keeps the requested output of one call to at most 13 study items by default. With Ollama, the limit of 7 keeps it to 8.
- The [example curriculum](../examples/graphs/computer-science.json) has a longest path of 11 prerequisites, while a full order also includes distinct prerequisites from other branches.
- With the general byte limits, all 130 single-topic requests without mastery are accepted. 113 need one model call and 17 need two to four. `Write Ahead Logging` has 13 prerequisites and two calls, `Sharding` has 24 and four.
- With the 4,480 bytes of Ollama at 4,096 context tokens, all 130 are accepted too. 36 exceed the byte limit with their neighborhood and get smaller calls. 77 need one model call and 53 need two to four: 197 calls for one plan of each topic, or 171 with `LLM_MAX_PREREQUISITES=12`.
- With `LLM_MAX_PREREQUISITES=24`, each of the 130 topics gets one call. Check completion length before raising the limit for production traffic, and raise `LLM_MAX_OUTPUT_TOKENS` if replies do not fit.

### Derivation and fixtures

For Ollama:
- The `mistral:v0.3` calibration measured 630 tokens for the fixed spans with framing. The remaining curriculum allowance budgets up to one token per accounted curriculum byte for this profile.
- The maximum-render fixture used 2,013 input tokens including framing and the leading token. With the default reply limit it uses 4,061 of 4,096 tokens.
- Sources: [Ollama context settings](https://docs.ollama.com/context-length) · [Ollama Mistral v0.3 chat template](https://ollama.com/library/mistral:v0.3/blobs/1ff5b64b61b9) · [Pinned Mistral v0.3 tokenizer](https://huggingface.co/mistralai/Mistral-7B-Instruct-v0.3/blob/c170c70/tokenizer.json)

For the general per-topic cap:
- The template can produce at most 15,545 rendered UTF-8 bytes. The fixed text is 2,246 bytes.
- Each edge or prerequisite line costs at least one more byte in accounting than in the render because the line break is escaped.
- A render with at most 12 such lines has at most 13,027 curriculum bytes, since each line is at most 1,042 bytes and the target and style add at most 523 bytes. With 13 or more lines, subtract at least 13 from the 13,312-byte curriculum allowance.
- A fixture with 13 edges and unescaped four-byte Unicode characters attains the resulting maximum. For the 4,480-byte Ollama cap, one edge suffices to attain the maximum of 3,653 rendered UTF-8 bytes.

The table shows separate escape-heavy fixtures at their accounted limits, with exactly one extra byte rejected before dispatch for each configuration. The JSON payload includes the provider envelope. Each dispatch requests up to `LLM_MAX_OUTPUT_TOKENS` completion tokens. Fit depends on the configured context, tokenizer and chat template.

| Provider and fixture selection | Accounted bytes | Rendered UTF-8 bytes | JSON payload bytes |
|---|---:|---:|---:|
| `anthropic`, `claude-haiku-5-5` | 16,384 | 12,618 | 15,749 |
| `aws-bedrock`, `amazon.nova-micro-v1:0` | 16,384 | 12,618 | 15,794 |
| `google-ai`, `gemini-3.5-flash-lite` | 16,384 | 12,618 | 15,732 |
| `ollama`, `mistral:v0.3` | 4,480 | 3,360 | 3,884 |
| `openai`, `gpt-6-luna` | 16,384 | 12,618 | 15,754 |
| `openai-generic`, `meta-llama/Llama-3.1-8B-Instruct` | 16,384 | 12,618 | 15,757 |

## Tracing

Tracing is controlled independently for generic OTLP collectors (`TRACING_ENABLED`) and LangSmith (`LANGSMITH_TRACING`). When either variable is `true`, the service initializes the OpenTelemetry Go SDK. If both are `false` (the default), no tracer provider is registered and nothing is exported.

### Generic OTLP Exporter

When `TRACING_ENABLED=true`, traces are exported over OTLP/HTTP protobuf to an external OpenTelemetry collector. Standard OpenTelemetry environment variables configure this exporter:

| Variable | Default | Description |
|---|---|---|
| `OTEL_EXPORTER_OTLP_ENDPOINT` | `http://localhost:4318` | Base URL for the generic OTLP/HTTP exporter. The exporter appends `/v1/traces` automatically. It ignores a user and password in the URL; use `OTEL_EXPORTER_OTLP_HEADERS`. See the note below. |
| `OTEL_EXPORTER_OTLP_HEADERS` | `""` (unset) | Comma-separated list of key-value header pairs (`key=value,key2=value2`) sent with generic OTLP export requests. |
| `OTEL_EXPORTER_OTLP_TRACES_ENDPOINT` | `""` (unset) | Overrides the complete trace export URL, including the path (for example `http://collector:4318/v1/traces`). |
| `OTEL_EXPORTER_OTLP_TRACES_HEADERS` | `""` (unset) | Trace-specific header pairs replacing the entire `OTEL_EXPORTER_OTLP_HEADERS` map (does not extend it; users needing both sets must configure all headers here). |
| `OTEL_RESOURCE_ATTRIBUTES` | `""` (unset) | Comma-separated key-value attributes attached to the OpenTelemetry resource. Write `%` as `%25`; otherwise the value stays as written and one `tracing.export_failed` record appears although no export failed. |
| `OTEL_SERVICE_NAME` | `axiom-engine` | Service name attribute associated with all emitted trace spans. |
| `OTEL_TRACES_SAMPLER` | `parentbased_always_on` | Trace sampling strategy evaluated by the OpenTelemetry SDK. See the note below for the supported types. |
| `OTEL_TRACES_SAMPLER_ARG` | `1` | Ratio from 0 to 1 for `traceidratio` and `parentbased_traceidratio`. Without it, both samplers keep every trace, so `traceidratio` alone changes nothing. Other samplers ignore it. |

- When neither endpoint variable is set, the exporter explicitly selects HTTP.
- The exporter speaks only OTLP/HTTP. With `OTEL_EXPORTER_OTLP_PROTOCOL=http/json` it sends JSON, and with any other value, also `grpc`, protobuf. Use the HTTP port of the collector, usually 4318. With the gRPC port, usually 4317, every export fails with `tracing.export_failed`.
- `OTEL_TRACES_SAMPLER` supports the standard sampler types: `always_on`, `always_off`, `traceidratio`, `parentbased_always_on`, `parentbased_always_off` and `parentbased_traceidratio`.
- With tracing on, startup stops with an error that names the variable, but never repeats an endpoint, for:
  - another `OTEL_TRACES_SAMPLER`,
  - an `OTEL_TRACES_SAMPLER_ARG` that is not a number from 0 to 1 when the sampler is one of the two ratio samplers,
  - an endpoint without `http://` or `https://`, without a host or with an invalid port. The general endpoint is checked only when `OTEL_EXPORTER_OTLP_TRACES_ENDPOINT` is unset,
  - an `OTEL_RESOURCE_ATTRIBUTES` entry that is not `name=value`.
- With only LangSmith on, the sampler, its argument and the resource attributes are checked. With both off, nothing is checked.

Standard OpenTelemetry exporter timeout, TLS (`OTEL_EXPORTER_OTLP_INSECURE`, `OTEL_EXPORTER_OTLP_CERTIFICATE`), and compression (`OTEL_EXPORTER_OTLP_COMPRESSION`) settings are evaluated directly by the underlying OTel SDK. Refer to the [OpenTelemetry Specification](https://opentelemetry.io/docs/specs/otel/configuration/sdk-environment-variables/) for additional standard parameters.

### LangSmith Exporter

When `LANGSMITH_TRACING=true`, the service enables a dedicated OTLP/HTTP exporter sending traces directly to LangSmith. Its settings are listed under [Tracing settings](#tracing-settings). The exporter trims trailing slashes from `LANGSMITH_ENDPOINT` and appends `/otel/v1/traces` to the configured path.

### Exporter Isolation

The generic OTLP exporter and LangSmith exporter operate with strict isolation:
- Generic `OTEL_EXPORTER_OTLP_*` variables do not affect LangSmith's endpoint, headers, timeout (fixed 10s), or compression (disabled).
- `LANGSMITH_API_KEY` is sent exclusively to `LANGSMITH_ENDPOINT` and is never attached to generic OTLP headers or emitted to logs.
- When both `TRACING_ENABLED=true` and `LANGSMITH_TRACING=true` are configured, both exporters run concurrently under the shared OpenTelemetry SDK.

### Content Capture

By default both exporters send structure only: span names and hierarchy, timing, route templates, registered tool names, model name and token usage, status, counts and bounded error classes. Prompts, completions, topic text, tool arguments and results, and serialized input/output reach no receiver until an operator names that receiver.

`TRACING_CONTENT_DESTINATIONS` lists the enabled receivers that may receive content, and `TRACING_CAPTURE_CONTENT` is a global switch that can only remove that permission:

| `TRACING_CAPTURE_CONTENT` | `TRACING_CONTENT_DESTINATIONS` | Receivers that get content |
|---|---|---|
| unset or `true` | unset or empty | none |
| unset or `true` | `langsmith`, `otlp`, or `langsmith,otlp` | only the listed receivers |
| `false` | any valid list or empty | none |

- `TRACING_CONTENT_DESTINATIONS` names are lower case and may be padded with spaces. `langsmith` requires `LANGSMITH_TRACING=true` and `otlp` requires `TRACING_ENABLED=true`.
- Startup fails for an unknown name, a repeated name, an empty entry (as in `langsmith,,otlp` or a trailing comma) or a receiver whose exporter is disabled, even when `TRACING_CAPTURE_CONTENT=false`.
- Invalid `TRACING_CAPTURE_CONTENT` values fail startup.

A receiver gets only the values below, each capped at 32 KiB on a UTF-8 boundary. A structured value keeps its shape and each text, byte and key value inside it is capped the same way. A list or map nested more than 64 levels deep is replaced by an empty value, and a representation that cannot be bounded is not sent.

- Downstream model calls (`chat <model>`):
  - `gen_ai.prompt.N.role` and `gen_ai.prompt.N.content`: rendered prompt messages parsed from the underlying model request body across all supported providers (Bedrock, OpenAI, Anthropic, Google AI, Ollama, generic).
  - `gen_ai.completion.0.role` (`assistant`) and `gen_ai.completion.0.content`: the reply of the model as it came.
- Plan request spans (`POST /api/v1/adaptive-plan`, `/api/v1/adaptive-plan/stream`, `tools/call generate_study_plan`):
  - `input.value`: JSON payload containing `failed_topics` and `vark_profile`.
  - `output.value`: JSON payload containing the validated study `items`.
- Per-topic spans (`plan.topic`): `axiom.topic`, the topic name. `axiom.topic.index` is a position, not content, and is always sent.

Other rules:
- Each receiver gets its own detached copy of every span, including its resource and instrumentation scope, so content approved for one receiver is removed from the copy sent to the other.
- The copy for a receiver without consent has all content attributes and GenAI message events removed, including content-named attributes on the resource and instrumentation scope (for example one set through `OTEL_RESOURCE_ATTRIBUTES`).
  - The content attributes are `gen_ai.prompt`, `gen_ai.completion`, `gen_ai.input.messages`, `gen_ai.output.messages`, `gen_ai.system_instructions`, `gen_ai.tool.definitions`, `gen_ai.tool.call.arguments`, `gen_ai.tool.call.result`, `axiom.topic`, and every attribute that starts with `gen_ai.prompt.`, `gen_ai.completion.`, `input.` or `output.`.
  - Structural service, scope, parent, timing and status data stay. Spans are not written to disk.
- When no receiver is allowed, the service does not build prompts, completions, input or output JSON, or topic text. While tracing is on, it still reads the token counts of each reply, because they are structure and not content.
- Credentials, principal claims and learner identifiers (`student_id`, `course_id`) are never added to spans. HTTP authorization headers, internal tokens and provider API keys are never captured in span attributes or logged.
- The setting is read at startup. Remove the list, or set `TRACING_CAPTURE_CONTENT=false`, and restart to stop future capture. Content already sent stays at the receiver.

#### Upgrading from a release before 0.2.0

Before 0.2.0, content was captured when `TRACING_CAPTURE_CONTENT=true`, or when that setting was unset and `LANGSMITH_TRACING=true`. Every enabled exporter received it, including the generic OTLP exporter. Since 0.2.0 no receiver gets content unless `TRACING_CONTENT_DESTINATIONS` names it. To keep content in LangSmith only:

```sh
export TRACING_ENABLED=true
export LANGSMITH_TRACING=true
export LANGSMITH_API_KEY="your-langsmith-key"
export TRACING_CONTENT_DESTINATIONS=langsmith   # the generic OTLP collector keeps structure only
```

The control is the allowlist, so deployments that relied on the old default must add it before upgrading. See [Content Capture and Privacy](operations.md#content-capture-and-privacy) for retention and access guidance.

## HTTP Listener

`HTTP_LISTENER=net-http` opts into a single cleartext listener that accepts HTTP/1.1 and prior-knowledge HTTP/2 on `PORT`. Use `HTTP_LISTENER=fiber` to switch back to the default HTTP/1 listener on restart.

### Header size limits

| Server | HTTP/1.1 | HTTP/2 |
|---|---|---|
| `HTTP_LISTENER=fiber` | About 8 KiB | Not served |
| `HTTP_LISTENER=net-http` | About 12 KiB | About 8 KiB |
| `axiom-server mcp-http` | About 20 KiB | About 16 KiB |
| Its metrics listener (`MCP_METRICS_ADDR`) | About 20 KiB | Not served |

- The limit covers the request line and all headers together. HTTP/2 also counts 32 bytes for each header.
- Over HTTP/1.1, larger requests receive HTTP 431. Over HTTP/2, they receive HTTP 431 or the server closes the connection, for example when a single header is over the limit.
- A verified access token can have up to 8 KiB, but with `fiber`, and with `net-http` over HTTP/2, a token of that size does not fit with the other headers. Keep tokens below about 7.5 KiB there.

### Client disconnects

With `net-http`, a client disconnect cancels the request ([Go request context documentation](https://pkg.go.dev/net/http@go1.27.4#Request.Context)):
- An HTTP/1 connection close or HTTP/2 stream reset cancels the affected request context. Other streams on the same HTTP/2 connection continue.
- Linux and macOS also detect an HTTP/1 close when pipelined requests are waiting.
- A TCP write-half close cancels active reasoning and graph reads too. A client that keeps its read side open may receive the JSON 408 response and responses for subsequent parsed requests in order.
- A reverse proxy must propagate downstream cancellation to the service for it to take effect.

### Responses written by the application

- Both listeners return the application JSON envelope for an oversized body (413) or a body read timeout (408).
- After a 413 over HTTP/1.1, the service still reads up to 4 MiB of the body, within the read timeout of 10 seconds, and then closes the connection. So a client that sends the whole body before it reads gets the answer too. A client that sends more can see a closed connection instead.
- A request whose body cannot be read keeps its headers: a body over the limit, a malformed chunk or trailer, a read timeout, or a connection that ends early. The answer has the request ID of the client, the records name the route, and the normal quota policy applies.
- Both listeners return 400 for malformed trailers and for received trailer fields that Fiber disallows. Oversized and stalled trailers return 431 and 408 respectively.
- A prohibited trailer name in an initial HTTP/1 `Trailer` header is rejected before the body is read. When the declaration reaches application error handling, the response is JSON 400 with a generated request ID and quota remains available.
- Fiber also uses the application envelope for malformed or oversized HTTP headers and incomplete headers that time out.

The service checks the caller of such a request as always. In verified mode, it charges the address and the tenant only when the method and path name a protected operation and the token grants its scope; in shared mode, it charges the address only when the internal token is valid. The answer, the access record and the metrics keep the status of the parser, also when the caller has no valid token or no quota left. Longer bodies without a valid token are the exception:

Over HTTP/1.1, both listeners check the token before they read a body that is longer than 4 KiB or chunked:

- Without a valid token, the service reads at most 4 KiB. Once it knows that the body is longer, it gives the same answer as to a complete request, for example 401, and closes the connection as after a 413. Paths that do not exist or that need no token, such as `/health`, get their usual answer in the same way.
- So a chunked body over 64 KiB gets 401 instead of 413, because its size is not known before its end. A `Content-Length` over 64 KiB still gets 413.
- An error in the first 4 KiB of a chunked body, or in a body that declares at most 4 KiB, keeps the status of the parser. An error later in the body has no effect on the answer. With `fiber`, the size that a chunk declares counts, even if the chunk has not arrived; `net-http` counts what has arrived.
- The body is read as before if the token is valid but lacks the scope, if no keys are available to check it, or with `AXIOM_AUTH_DISABLED=true`.

Over HTTP/2, `net-http` makes these checks before it reads the body. A request without a valid token, scope or quota gets its answer at once, also if the body would fail later. So does a request for a path that does not exist or that needs no token, such as `/health`. Two cases differ: a declared length over 64 KiB still gets 413, and in verified mode a request that announces a credential as a trailer gets 401.

### Responses sent before the application runs

The opt-in HTTP/1 server handles some failures before dispatch. Its native behavior includes:
- plain-text 400 or 431 for malformed or oversized headers,
- plain-text 400 for chunked declarations of `Content-Length`, `Trailer`, and `Transfer-Encoding`,
- an empty 417 for an unsupported `Expect` value,
- a connection close at the incomplete-header deadline.

Those pre-handler outcomes have no application request ID. HTTP/2 framing errors follow the HTTP/2 protocol.

## Derived Transport Timeouts

Both listeners use the transport deadlines derived in `internal/config/config.go`.

- **Read timeout**. The listener has 10 seconds to read request headers and body.
- **Write timeout**. The listener bounds response writes with `REQUEST_TIMEOUT + 10s` (default `65s`). Fiber starts the write deadline after the handler returns. The opt-in listener sets it before dispatch. Config loading rejects `REQUEST_TIMEOUT` values that would cause duration overflow.
- **Idle timeout**. The listener waits up to 1 minute for traffic on a keep-alive connection.

Over HTTP/2, a client can have 100 requests open at the same time on one connection. The service does not limit how many connections a client opens. Limit the open connections of each client address at the reverse proxy.

## AWS Credential Resolution

When `LLM_PROVIDER=aws-bedrock`, the AWS SDK for Go finds the credentials. The other providers need no AWS settings. With `AWS_BEARER_TOKEN_BEDROCK`, no other credentials count. Otherwise the service uses the first of these sources that has some:

1. **Environment variables:** `AWS_ACCESS_KEY_ID`, `AWS_SECRET_ACCESS_KEY`, and optional `AWS_SESSION_TOKEN`.
2. **Profile:** the one that `AWS_PROFILE` selects in `~/.aws/credentials` and `~/.aws/config`. It can have keys, a role with a `source_profile` or `credential_source`, IAM Identity Center (SSO), a web identity, or a `credential_process`. A process gets no input, and what it writes to its error output is dropped. The service can renew an SSO session only if it can write to `~/.aws/sso/cache`.
3. **Web identity token:** `AWS_WEB_IDENTITY_TOKEN_FILE` and `AWS_ROLE_ARN`, as IAM Roles for Service Accounts on EKS sets them.
4. **Container:** `AWS_CONTAINER_CREDENTIALS_RELATIVE_URI` or `AWS_CONTAINER_CREDENTIALS_FULL_URI`, as ECS and EKS Pod Identity set them.
5. **EC2 instance profile,** only with IMDSv2. If the service runs in a container on the instance, set the hop limit of the instance metadata (`HttpPutResponseHopLimit`) to 2. With 1, the answer does not reach the container, and each plan fails with the `reason` `credentials`, after about 4 seconds, or 7 if no region is set.

An expired token gives `status` 403. Renew the credentials at their source. The service reads them again after up to a minute.

### Required IAM Permissions

The IAM principal executing AxiomEngine requires permissions to invoke Amazon Bedrock foundation models:

```json
{
  "Version": "2012-10-17",
  "Statement": [
    {
      "Sid": "BedrockInvokeModel",
      "Effect": "Allow",
      "Action": [
        "bedrock:InvokeModel"
      ],
      "Resource": "arn:aws:bedrock:*::foundation-model/amazon.nova-micro-v1:0"
    }
  ]
}
```

## Region Resolution

Set `BEDROCK_REQUIRE_EXPLICIT_REGION=true` with `LLM_PROVIDER=aws-bedrock` to require an explicit target region.

- HTTP and MCP startup fail if `AWS_REGION` is missing, blank or malformed. Use a lowercase, hyphenated region identifier ending in a numeric segment, such as `us-east-1` or `us-gov-west-1`, with no surrounding whitespace.
- The validated `AWS_REGION` takes precedence over `AWS_DEFAULT_REGION`, the selected profile and instance metadata.
- The service signs every Bedrock request for that region, even if the environment, profile or metadata changes later. Restart HTTP or MCP to change a region pinned with `BEDROCK_REQUIRE_EXPLICIT_REGION=true`.

With the setting off, startup inspects static sources in this order for the diagnostic.

1. Non-empty `AWS_REGION` environment variable.
2. Non-empty `AWS_DEFAULT_REGION` environment variable.
3. The `region` setting in the AWS configuration file specified by `AWS_CONFIG_FILE` (defaulting to `$HOME/.aws/config`), reading the `[profile <name>]` section selected by `AWS_PROFILE`. When `AWS_PROFILE` is unset or `default`, both `[default]` and `[profile default]` are accepted.

When parsing the configuration file:
- Blank lines and whole-line comments starting with `#` or `;` are ignored.
- If `AWS_PROFILE` specifies a named profile that lacks a `region` setting, resolution does not fall back to `[default]`.
- Missing or unreadable configuration files yield no confirmed static source.

In default mode, the first Bedrock call finds the region:
- It takes the region from the environment or the selected AWS profile. If neither has one, it takes the region in the identity document of the EC2 instance, only with IMDSv2.
- A later call can use a different region, because these sources are read again after a minute.
- Startup emits `llm.region.unresolved` at `WARN` when it finds no static source.
- Non-Bedrock providers skip AWS region resolution.

In either mode:
- The `server.started` record reports `aws_region_source`.
- Startup checks the region offline, without resolving credentials or calling Bedrock. Model availability and IAM permissions are determined when Bedrock handles a request. A call can ask the instance metadata for credentials.

## MCP Mode Configuration

When started with `axiom-server mcp`, the server runs in Model Context Protocol mode over standard I/O (`stdio`) instead of starting the HTTP server.

In MCP mode, runtime settings are loaded via `internal/config/mcp.go`:
- **Shared configuration**: `GRAPH_FILE`, `GRAPH_RELOAD_ENABLED`, `LOG_LEVEL`, `REQUEST_TIMEOUT`, `LLM_TIMEOUT`, `LLM_QUEUE_TIMEOUT`, `LLM_MAX_CONCURRENCY`, `LLM_MAX_CONTEXT_EDGES`, `LLM_MAX_OUTPUT_TOKENS`, `LLM_MAX_PREREQUISITES`, `LLM_MAX_TOPIC_INPUT_BYTES`, `LLM_MAX_REQUEST_INPUT_BYTES`, `LLM_MAX_RETRIES_PER_PLAN`, `LLM_OLLAMA_CONTEXT_TOKENS`, `LLM_REASONING_EFFORT`, `MAX_FAILED_TOPICS`, `MAX_MASTERED_TOPICS`, `PRESERVE_DISPLAY_JOINS`, `RESOURCE_LINK_CHECK`, `RESOURCE_LINK_TIMEOUT`, and `RESOURCE_LINK_APPROVED_ONLY` retain their standard default values and bounds.
- **Shutdown timeout**: `SHUTDOWN_TIMEOUT` also bounds MCP shutdown, with the same default. It must be a positive Go duration; the `11s` minimum of HTTP mode is not enforced, because there is no HTTP listener. See [Shutdown Lifecycle](mcp.md#shutdown-lifecycle).
- **HTTP-only settings**: MCP ignores them even when their values would fail HTTP startup validation. These include [HTTP authentication settings](#verified-http-authentication), [tenant quota settings](#shared-tenant-quotas), `HTTP_LISTENER`, `HTTP_BIND_ADDR`, `REDIS_URL`, `IDEMPOTENCY_TTL`, `IDEMPOTENCY_MAX_ENTRIES`, `PORT`, `CORS_ALLOWED_ORIGINS`, `TRUSTED_PROXIES`, `RATE_LIMIT_MAX`, `RATE_LIMIT_WINDOW`, `METRICS_ENABLED`, `SWAGGER_ENABLED`, and `SHUTDOWN_DRAIN_DELAY`.
- **Provider selection**: `LLM_PROVIDER`, `LLM_MODEL`, `LLM_BASE_URL` and provider API keys have the same validation and defaults as HTTP; the selected client registry is shared by all plan tools.
- **Validation**. Bedrock uses the same explicit region setting and AWS retry validation as HTTP.
- **Tracing**: `TRACING_ENABLED` and standard `OTEL_*` settings apply to MCP tool-call spans. See [Tool Tracing](mcp.md#tool-tracing).
- **LangSmith and content**: `LANGSMITH_TRACING`, endpoint, project, key, `TRACING_CAPTURE_CONTENT` and `TRACING_CONTENT_DESTINATIONS` settings apply to MCP just as HTTP. `axiom-server mcp` has no settings of its own.

## Remote MCP Endpoint

`axiom-server mcp-http` serves the MCP tools over HTTPS. It loads every HTTP setting that applies to verified callers, quotas and reasoning, plus the settings below. [Remote endpoint](mcp.md#remote-endpoint)

- Other commands ignore these settings, even when their values would fail `mcp-http` startup.
- `mcp-http` ignores `HTTP_BIND_ADDR`, and it validates `PORT`, `HTTP_LISTENER`, `CORS_ALLOWED_ORIGINS`, `SWAGGER_ENABLED`, `IDEMPOTENCY_TTL`, `IDEMPOTENCY_MAX_ENTRIES` and `SHUTDOWN_DRAIN_DELAY` but does not use them. `MCP_BIND_ADDR` sets its address and port.
- `METRICS_ENABLED=true` has no effect on `mcp-http` until `MCP_METRICS_ADDR` is set. The command then starts without metrics and logs `mcp.metrics_off`.
- The command fails before it binds if a setting is missing or invalid. Errors for the MCP settings below omit their values.

Required HTTP settings:
- `AXIOM_AUTH_MODE=verified` with its issuer, HTTPS key set, algorithms and claim mappings, loaded and validated exactly as for the HTTP API. `AXIOM_AUTH_AUDIENCE` remains the HTTP API's audience and must differ from `MCP_PUBLIC_URL`.
- `AXIOM_TENANT_QUOTA_ENABLED=true` and `REDIS_URL`. Startup checks Redis. [Shared tenant quotas](#shared-tenant-quotas)

| Variable | Default | Description |
|---|---|---|
| `MCP_ALLOWED_ORIGINS` | origin of `MCP_PUBLIC_URL` | Comma-separated exact HTTPS origins, at most 32. An explicit list replaces the default. See the notes below. |
| `MCP_BIND_ADDR` | `127.0.0.1:8443` | A concrete IP address and a port from 1 to 65535. Wildcard (`0.0.0.0`, `::`), host name, multicast and port-0 addresses are rejected. |
| `MCP_METRICS_ADDR` | `""` (unset) | Address of a plaintext listener that serves only `GET /metrics`. Unset opens none. Requires `METRICS_ENABLED=true`. See the notes below. |
| `MCP_PUBLIC_URL` | none, required | Absolute `https` URL with a lowercase host, optional port, no credentials, query or fragment, and the path `/mcp`. See the notes below. |
| `MCP_TLS_CERT_FILE`, `MCP_TLS_KEY_FILE` | none, required | Readable PEM files of at most 1 MiB that hold a matching, unexpired certificate and key. See the notes below. |

- `MCP_ALLOWED_ORIGINS` entries are exact HTTPS origins such as `https://app.example`, with a lowercase host and an optional non-default port. Wildcards, `null`, paths, queries, credentials, duplicates and the default port are rejected.
- `MCP_METRICS_ADDR` follows the address rules of `MCP_BIND_ADDR` and must differ from it. An IPv4-mapped IPv6 address counts as its IPv4 form. A public IP address is accepted, so read the warning in [Remote MCP metrics](deployment.md#remote-mcp-metrics) first.
- An explicit `:443` in `MCP_PUBLIC_URL` is accepted and retained in the exact resource identifier and token audience.
- The endpoint negotiates TLS 1.2 or newer. Plaintext and proxy-terminated modes are not available.

The TLS listener uses `REQUEST_TIMEOUT`, `SHUTDOWN_TIMEOUT` and the HTTP read, idle and write timeouts:
- The metrics listener uses the same read, idle and write timeouts.
- `TRUSTED_PROXIES` applies to IP admission as for the HTTP API; without it the direct peer is the client.
- The command reads the certificate and key at startup, so restart it to rotate them.
- Load-balanced replicas serve the same public URL and share Redis.
