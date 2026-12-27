# Changelog

All notable changes to this project will be documented in this file.

The format is based on [Keep a Changelog](https://keepachangelog.com/en/1.1.0/), and this project adheres to [Semantic Versioning](https://semver.org/spec/v2.0.0.html).

## [Unreleased]

### Fixed

- A tuple written as a list, or a number as the name of a topic, gives an error in plain words: `must be an object` or `has a wrong type at /subject`.
- A number without an end in a curriculum file, such as `7.`, no longer gives a wrong reason, such as `a comma is missing`.

## [0.18.3] - 2026-12-27

### Fixed

- A curriculum reload that fails says why: the `graph.reload` record has an `error_class`, such as `not_found`, `permission` or `invalid`. The guides warn that a file mounted alone into a container does not follow a rename, so the reload keeps the old curriculum. See [Curriculum rollout](docs/operations.md#curriculum-rollout).
- An error about invalid JSON in a curriculum file says what is wrong, for example `a comma is missing` or `quotation marks around keys and texts must be straight ones (")`. An error about a second entry for a topic says that its explanation and its resources belong in one. See [Validation rules](docs/knowledge-graph.md#validation-rules).

## [0.18.2] - 2026-12-27

### Fixed

- `mcp-http` reads `X-Forwarded-For` exactly like the HTTP API. An address with a zone, such as `fe80::1%eth0`, or with characters other than blanks and tabs around it no longer counts as an address there.

## [0.18.1] - 2026-12-26

### Changed

- The guides show how to change the version without a lost request, with a reverse proxy that knows the old and the new one. See [Without a lost request](docs/deployment.md#without-a-lost-request).
- The guides give the Redis user of the service as a file, because `ACL SAVE` and `CONFIG REWRITE` fail in the official container image, and turn off the user `default`. See [Rate limits and Redis](docs/configuration.md#rate-limits-and-redis).
- The steps for verified access tokens name the token type that the service needs and `SSL_CERT_FILE` for a private authority. See [Verified access tokens](docs/deployment.md#verified-access-tokens).

## [0.18.0] - 2026-12-26

**Upgrade considerations:**

- **Log records and alerts:** An alert on `connection` or `unavailable` for a proxy that refuses a request needs the new words: `reason` `proxy` and its `status`. A proxy that refuses with 403 or 407 is `rejected` now, so it no longer opens the circuit breaker. Nothing else to do.

### Added

- The access records `http.access` and `mcp.access` have the new field `token_check` when an access token is refused with 401. It names the check that failed, for example `type`, `audience`, `tenant` or `expired`. Until now, nothing in the log told why. The answer to the caller stays the same. See [Access token requirements](docs/configuration.md#access-token-requirements).
- With the new setting `AXIOM_AUTH_ALLOW_UNTYPED_TOKENS=true`, the HTTP API and `mcp-http` also accept access tokens with the type `JWT` or without a type, as Ory Hydra, Okta and Microsoft Entra ID write them. `server.started` then shows `auth` as `verified+untyped`. The setting is off by default. Before you turn it on, read [Tokens without a type](docs/configuration.md#tokens-without-a-type).
- The scope claim may also be a list of strings. This needs no setting. Until now, such a token got 401.

### Changed

- A proxy that refuses to open the connection to an `https://` model address, also with Bedrock, is named now. `planner.failed` and `axiom-server check-model` show `reason` `proxy` and the `status` of the proxy, and nothing else of its answer. The outcome follows the status: `throttled` for 429, `unavailable` for 408 and 5xx, and `rejected` for every other one. Until now it was `unavailable` with `connection`. Bedrock does not repeat a `rejected` request. `auth.key_refresh_failed` has the new `error_class` `proxy` with `status`, for a proxy that refuses the connection to the key set. See [Log format](docs/deployment.md#log-format).
- `tracing.export_failed` has the new fields `destination` (`otlp` or `langsmith`) and `reason` (`connection`, `tls`, `timeout`, `refused` or `partial`), and the service writes at most one record a minute for each receiver, not one for both together. Until now the record did not say which receiver failed or why. An error of the SDK itself keeps only `error_class`. See [Exporter Error Handling and Shutdown Flushing](docs/operations.md#exporter-error-handling-and-shutdown-flushing).

### Fixed

- With Redis 6.2, `storage.failed` says `permission` when a command inside a script is refused for a missing right, and `memory` when Redis is full. Until now it said `refused`. Redis 7 and Valkey were not affected.

## [0.17.1] - 2026-12-26

### Changed

- `storage.failed` has the new field `error_class`, which tells why Redis did not answer or refused a request, for example `permission`, `auth`, `memory` or `connection`. Until now, the log did not show that the user of `REDIS_URL` lacks a right or that Redis is full. See [Log format](docs/deployment.md#log-format).

### Fixed

- If Redis refuses the TLS connection, for example because it requires a client certificate, the start says so, and `redis.client_failed` has the class `tls`. Until now they said `no connection` and `connection`.

## [0.17.0] - 2026-12-26

**Upgrade considerations:**

- If your own curriculum has Mongolian text, run `axiom-server validate-graph <file>` of the new version on it before you upgrade. A file with several variation selectors in a row no longer loads. The message names the line, the character and its place. Delete the character.

### Changed

- Over HTTP/1.1, the service checks the token before it reads a body that is longer than 4 KiB or chunked, as it already does over HTTP/2. A caller without a valid token gets the answer sooner, and the connection is closed. A chunked body over 64 KiB then gets 401 instead of 413; a `Content-Length` over 64 KiB still gets 413. See [Responses written by the application](docs/configuration.md#responses-written-by-the-application).
- `mcp-http` answers a request that it refuses before the body, for example with 401, at once over HTTP/1.1 and then closes the connection. Until now it waited for the rest of the body. See [Limits](docs/mcp.md#limits).
- With `RESOURCE_LINK_CHECK=true`, only the links of items in the plan are checked. Before, the service also requested links of items that it dropped afterwards, such as topics that are not in the curriculum. `_meta.resources_unreachable` counts only links of items in the plan, too.
- With `RESOURCE_LINK_CHECK=true`, links that differ only after `#` are requested once, and one plan has at most 390 checked links with the default settings. See [Resource link checks](docs/architecture.md#resource-link-checks).
- Titles and explanations of the model lose the invisible characters that a curriculum may not contain either, such as U+3164 or a variation selector where it changes nothing. No plan is refused for them. See the [response contract](docs/api.md#response-contract).
- In a curriculum, Mongolian text may no longer have several variation selectors in a row, as was already the case for other text. Only the first one has an effect.

### Fixed

- With `PRESERVE_DISPLAY_JOINS=true`, the flags of England, Scotland and Wales stay whole in texts of the model. Before, they became black flags.
- With Redis, storing several large plans at the same time takes less time when the [limit for stored plans](docs/configuration.md#rate-limit-replay-and-storage-settings) is reached. Each replica now drops an old plan once, and not once for each request. In a test with one replica, 16 plans of 594 KB at once and 167,000 small ones stored, the median time went from 1.9 to 0.1 seconds. The test had no time limit; the service waits at most one second.

## [0.16.1] - 2026-12-26

**Upgrade considerations:**

- If you have your own curriculum, run `axiom-server validate-graph <file>` of the new version on it before you upgrade. This version refuses more invisible characters, and a file that has one does not load. The message names the entry, the line, the character and its place. Delete the character.
- If you use Redis, give it at least 512 MB. The stored plans can take up to 256 MiB of it, and the rate limits and quotas need room beside them.
- If you copied the Kubernetes example, set the memory limit to `512Mi`, `GOMEMLIMIT` to `384MiB` and the request to `128Mi`.

### Changed

- A curriculum may no longer contain characters that nobody can see, such as U+3164, or a variation selector or a second joiner where it changes nothing. In names, U+2028 and U+2029 are refused too, as they already are in explanations. Emoji, Chinese characters with variants, and Mongolian, Myanmar, Persian and Indic text stay allowed. See [Node naming](docs/knowledge-graph.md#node-naming).
- An answer of a model server may have up to 2 MiB instead of 8 MB, with up to 100,000 parts and 10,000 items. The longest reply that `LLM_MAX_OUTPUT_TOKENS` allows stays below all three. A plan whose reply exceeds one of them gets HTTP 502 `bad_gateway`, as for any reply that cannot be used.
- The prerequisite chains of all items of one plan can have at most 4 MiB together. A plan above that gets HTTP 422 `curriculum_context_too_large` before any call. With names of 20 characters, that is a chain of about 600 topics. See [Response contract](docs/api.md#response-contract).
- The plans stored for an `Idempotency-Key` have a limit for their size, not only for their number: 48 MiB of compressed plans in memory, or 256 MiB in Redis for all replicas together. 10,000 plans with ten topics and explanations of one sentence need less. Above the limit the oldest plans are dropped first, and a retry with such a key is a new request. The records in Redis have the same format as before. See [Rate limit, replay and storage settings](docs/configuration.md#rate-limit-replay-and-storage-settings).
- A new plan of at least 256 KiB for which no model was called now counts toward the limit for open [large answers](docs/api.md#large-answers), over HTTP and MCP. Above the limit it gets HTTP 503 `service_unavailable`, and a plan in a stream the `error` event with this status.
- The Kubernetes example has a memory limit of 512 MiB instead of 128, which leaves room for many connections and large plans at the same time. See [Kubernetes](docs/deployment.md#kubernetes).
- The access record writes `_OTHER` for a method that is no standard one, as the metrics and `mcp-http` do.
- An error about `CORS_ALLOWED_ORIGINS` or `TRUSTED_PROXIES` names the place of the wrong entry instead of repeating it.
- The release builds the image with fixed versions of BuildKit and of the SBOM generator.

### Fixed

- With `google-ai` and `aws-bedrock`, a long reply in many parts is now read in one pass, so it needs much less processor time and memory.
- An approved explanation can have the flags of England, Scotland and Wales. Earlier versions refuse them.

## [0.16.0] - 2026-12-26

### Added

- `HTTP_BIND_ADDR` sets the address on which the HTTP API listens: one IPv4 or IPv6 address without a port, such as `127.0.0.1`, `::1` or `10.0.0.5`. Empty or unset listens on every address, as before. `0.0.0.0` listens on every IPv4 address and on no IPv6 address. Any other form stops the start with a message. `axiom-server healthcheck` asks at the same address. `mcp-http`, `mcp` and Compose ignore the setting; leave it empty in the image. See [Address of the HTTP API](docs/deployment.md#address-of-the-http-api).
- The deployment guide has a complete example for Kubernetes, with measured values for `SHUTDOWN_DRAIN_DELAY` and `terminationGracePeriodSeconds`. See [Kubernetes](docs/deployment.md#kubernetes).

### Fixed

- A second model reply that has the missing topic, begins another item and then reaches `LLM_MAX_OUTPUT_TOKENS` is now used. Before, the plan failed with HTTP 502 although the topic was there. Small models that add more items than asked for cause this.

## [0.15.1] - 2026-12-26

**Upgrade considerations:**

- If your `.env` has `SHUTDOWN_TIMEOUT=25s`, taken from the example, remove the line. The default is 60 seconds, and with 25 a stop cuts plans that run longer.
- If you copied the `docker run` command of the deployment guide, change `--stop-timeout 30` to `65`. With 30 seconds, a stop cuts plans that run longer.

### Changed

- Two messages say what to do: a `REQUEST_TIMEOUT` below 15 seconds needs `LLM_TIMEOUT` too, and an unsupported relation in a curriculum names the two allowed ones.
- Update the Redis storage module to 3.7.0.

### Fixed

- The settings guide said that models of Mistral that reason do not work. They do since 0.15.0.
- The guides name `check-model` where a model is set up, say that an archive listens on every address without TLS, and have the missing command for the key directory of `mcp-http` in Docker.

## [0.15.0] - 2026-12-26

**Upgrade considerations:**

- **Before you replace the old version:** The model library is gone, and the service now sends every request to the model itself. Run `axiom-server check-model` of the new version with your settings first. It makes one model call, which a paid provider bills. The way back is 0.14.0.
- **Archive:** It has one program, and the library file `libbaml_cffi` beside it is gone, so take that file out of copy steps. Change service units, client commands and scripts from `axiom-server-launch` to `axiom-server`. The old name still works in this release, and a later one leaves it out. The Linux programs need no C library, so they also run on Alpine and on older distributions.
- **Settings of the model library:** Variables that begin with `BAML_` or `BOUNDARY_` have no effect. Remove them. The log record `settings.unused` names those with `BAML_` that are still set, and an invalid `BAML_LOG` no longer stops the start.
- **Image:** `/app/libbaml_cffi.so` and the three `BAML_` variables are gone, and the base no longer has a C library, `libstdc++`, OpenSSL or zlib. Act only if you build an image `FROM` this one and add a program that needs them: bring them along.
- **Host names on Linux:** The program reads `/etc/hosts` and asks the servers in `/etc/resolv.conf` itself. A name that only another service of the system knows, such as mDNS (`.local`) or LDAP, is no longer found. Use a DNS name, an address or an entry in `/etc/hosts`.
- **Metrics on macOS:** `/metrics` no longer has `process_resident_memory_bytes` and `process_virtual_memory_bytes` there. Linux keeps them.
- **Own builds:** `make build` and `make run` need only Go. `make native-baml`, `make generate`, `BAML_DIAGNOSTIC` and `RELEASE_NATIVE_INVENTORY` are gone, and so are the image stages `runtime-with-baml-check` and `runtime-inventory` and the build argument `BAML_VERSION`.
- **Connections to the model provider:** The service now opens them itself, see [Connections to the provider](docs/configuration.md#connections-to-the-provider).
  - Certificates: the trust store of the system counts, no longer a list inside the model library. The image has one. On another host, install its package of CA certificates. Without it, every call to an `https://` address fails with the `reason` `tls`. A model server with a certificate of an internal authority now works: name the PEM file of the authority in `SSL_CERT_FILE`. If this variable is already set on macOS, check that its file has every authority that you need, because there it replaces those of the system.
  - Proxies: `HTTP_PROXY`, `HTTPS_PROXY`, `ALL_PROXY` and `NO_PROXY` count as before, but `localhost` and loopback addresses never use a proxy.
  - Redirects: only those to the same server are followed. For any other, `planner.failed` shows its `status`, such as 307. Set `LLM_BASE_URL` to the final address.
  - Firewalls and gateways: requests use HTTP/1.1 and name the service as `User-Agent: axiom-engine/<version>`.
- **Amazon Bedrock:** The service now uses the AWS SDK for Go. This was tested with local servers and recorded replies, not with an AWS account, so do not leave out `check-model` here. Nothing to do if keys, profile and region are set as the [guide](docs/configuration.md#aws-bedrock-settings) says. What can be different:
  - Profiles: if `AWS_PROFILE` names a profile that is missing, or a profile names a `source_profile` that is missing, the call fails with the `reason` `credentials`. Before, the service silently used other credentials. Unset `AWS_PROFILE` where that profile does not exist, for example in a container on ECS or EKS. The two key variables still work without it. A `credential_process` no longer gets the input of the service.
  - Values that the SDK does not accept: `AWS_USE_FIPS_ENDPOINT=1` instead of `true`, or `max_attempts = abc` in the profile, now fail every call with the `reason` `credentials`. Before, the service ignored them. Correct or remove them.
  - Region of an EC2 instance: it comes from the identity document of the instance. A filter for the metadata service must allow `/latest/dynamic/instance-identity/document`.
  - Changes without a restart: a new region, profile or key in a file counts after up to a minute, no longer with the next call.
  - Certificates: name the PEM file of an internal authority in `AWS_CA_BUNDLE`, which then replaces the trust store of the system. Before, this variable had no effect. If it names a file that is missing or has no certificate, every call now fails with the `reason` `tls`, so unset it or correct it. Redirects are not followed, and the requests carry the `User-Agent` of the SDK.
  - Addresses: `AWS_ENDPOINT_URL_STS`, `AWS_IGNORE_CONFIGURED_ENDPOINT_URLS` and a `services` section in the AWS configuration file now count. Check them if you use a private endpoint. An API key in `AWS_BEARER_TOKEN_BEDROCK` is only sent to `https://` addresses.
- **Log records:** Nothing to do. `planner.failed` has a new `reason`, `tls`, for a certificate that cannot be verified, so an alert on `connection` for that case needs `tls` too. For Bedrock it shows the real `status`, such as 400 instead of 401 and 502 instead of 500, so an alert on 401 for bad requests needs 400. `server.started` no longer has `baml_version`.

### Changed

- The service now sends the requests to OpenAI, Anthropic, Google, Ollama and compatible servers itself, no longer with the model library, whose version line has ended. The content of the requests is the same.
- The service now sends the requests to Amazon Bedrock with the AWS SDK for Go, no longer with the model library. Their content, the settings and the number of attempts are the same.
  - **Replies:** one without token counts, or with counts that cannot be read, is now accepted from every provider and adds nothing to `axiom_llm_tokens_total`. If a model of Anthropic, Google or Amazon Bedrock used up all tokens for reasoning, the `reason` is now `token_limit` instead of `unreadable_reply`, and its tokens count. An answer of more than 8 MB is refused.
- The program, the archives and the image no longer contain the model library. The downloads are about half as large: an archive has 17 to 19 MB instead of 35 to 38 MB, and the image for arm64 19 MB instead of 47 MB.
- The image is built on a base without a C library, `gcr.io/distroless/static-debian13`.

### Removed

- `axiom-baml-check` and the optional inventory of the native library, which had only the library to check.

### Fixed

- With models of Mistral that reason, every plan failed with `unreadable_reply`, because they write the reply as a list of parts with the reasoning first. With `openai`, `openai-generic` and `ollama` the service now reads the parts with text in their order and leaves the others out.

## [0.14.0] - 2026-12-26

**Upgrade considerations:**

- **Older MCP clients:** `mcp-http` now also answers clients that open with `initialize`.
  - Proxies: nothing to do, unless a proxy in front of it allows or limits tools by the headers `Mcp-Method` or `Mcp-Name`, which these clients do not send. Let such a proxy set `Mcp-Protocol-Version: 2026-07-28` on every request that it forwards, and the endpoint refuses older clients as before.
  - Replicas: upgrade all of them before such a client connects, because a replica of an earlier version refuses it.
- **Reasoning with Ollama:** Act only with `LLM_PROVIDER=ollama`. A model that reasons before it answers no longer does so, which is faster. `LLM_REASONING_EFFORT=default` keeps the old way. Ollama knows the value from version 0.12.4 on. Versions from 0.11.5 to 0.12.3 can refuse it, so update Ollama or set `default`.

### Added

- `mcp-http` answers clients of protocol revisions 2025-11-25 and 2025-06-18. Gemini CLI 0.74.1, OpenCode 1.19.6 and the TypeScript client with its default setting could not connect before. The same tokens, scopes, budgets and limits apply, and nothing is kept between two requests. `mcp.access` marks these requests with `older_revision`. See [Older clients](docs/mcp.md#older-clients).
- `LLM_REASONING_EFFORT` sets how much a model reasons before it answers: `default`, `none`, `minimal`, `low`, `medium` or `high`. It works for every provider except `aws-bedrock`. Without it, `ollama` gets `none`, and every other provider gets no value, so the model decides as before. With Ollama and the small model `qwen3.5:0.8b`, no plan came back in time before. Only `none` was tried, with local models; the rest follows the documentation of the providers. A model that does not know a value refuses every request, for example Claude Opus 5.6 and Sonnet 5.6 with `none`. See [Reasoning effort](docs/configuration.md#reasoning-effort).
- The `server.started` log record has the new field `llm_reasoning_effort`.
- `axiom-server check-model` shows with one model call whether a model fits the settings and the curriculum. It takes the topic with the most prerequisites that one call can have, prints one JSON line with the outcome, the time, the tokens and the limits, and ends with exit code 0 or 1. A paid provider bills this call. See [Model provider settings](docs/configuration.md#model-provider-settings).

### Changed

- A topic name typed in another character width or with the digits of another script is found now: `圆(第24章)` finds `圆（第２４章）`, and `الدرس 12` finds `الدرس ١٢`. This applies to requests, to the topic search and to the replies of a model, and only if no name matches as before and exactly one topic fits. Names that were found before mean the same topic. See [Node Naming](docs/knowledge-graph.md#node-naming).
- Topic names can contain the joiners U+200C and U+200D between letters, which Persian and Indic scripts need. Older versions refuse a curriculum with such names. The error for other invisible characters in a curriculum says that they can be deleted.
- `validate-graph` warns about two names that differ only in character width or in the script of their digits (`similar_names`). It no longer warns about names that differ only in a Chinese numeral from 一 to 十, such as `一次函数` and `二次函数`.
- The input schemas of the MCP tools name one type for each argument, for example `array` instead of `null` or `array`, because some clients accept only one. An optional argument can still be `null`, and a required list still cannot, with a new error text. The part of the tool list that a model reads is 99 bytes shorter.
- More items of small models count. An item without a priority, or with a word there, is no longer lost: the service writes its own number. An explanation can be a list of texts, and between fields `，`, `：`, the Arabic comma and full-width spaces are read too.

### Fixed

- After a reply that was cut at `LLM_MAX_OUTPUT_TOKENS`, an extra field with the name `items` in an item no longer makes the service ask for the whole plan again.
- An item in an extra field of another item is no longer an item of the plan.

## [0.13.1] - 2026-12-26

### Changed

- The service now reads every reply of the model itself, no longer with the model library. With small local models, study plans lose fewer items: a reply with a wrong bracket, a comma too many or a missing quote keeps its other items and its links more often. An item in which the reply ends no longer counts, even if the provider reports a normal end: before, its explanation could stop in the middle of a sentence. The size limit of 256 KB for such replies is gone.

### Fixed

- A single long topic could get HTTP 422 `curriculum_context_too_large` if its names have many bytes, as in Arabic and Hindi, mostly with the limits for Ollama. The service divided a topic by the number of prerequisites only. It now divides a part that is too large again, until each one fits. In a curriculum of 130 topics with Hindi names, 14 topics were refused and none is now. Plans that worked before make the same calls. The advice in the error now also fits a request with one topic.

## [0.13.0] - 2026-12-24

**Upgrade considerations:**

- **Default limits:** Nothing to do if you set `LLM_MAX_OUTPUT_TOKENS`, `LLM_TIMEOUT` and `REQUEST_TIMEOUT` yourself. `LLM_MAX_OUTPUT_TOKENS=2048`, `LLM_TIMEOUT=15s` and `REQUEST_TIMEOUT=20s` keep the old way.
  - Stop times: a container, systemd unit or pod now needs at least 65 seconds before it is killed. Otherwise a stop can cut plans that run longer than your old limit. `docker-compose.yml` has the new time.
  - Clients and proxies: if the provider does not answer, a plan now fails after up to 55 seconds instead of 20. Check that they wait that long.
  - `openai-generic`: a server that refuses a request when the prompt and the reply limit together exceed its context can refuse it now. With a context below about 8,192 tokens, set `LLM_MAX_OUTPUT_TOKENS=2048`.
  - Costs: the limit is a maximum, and only written tokens are billed. A plan with ten topics can now write up to 160,000 tokens at OpenAI, Anthropic and Google.
- **Requests to the models of Anthropic:** Nothing to do. Also on Bedrock, those for topics with distant prerequisites are a little longer, so a test that compares whole requests needs the new one. Requests to all other models are the same.
- **Log records:** Nothing to do. `auth.key_refresh_failed` has a new `error_class`, `tls`, for a certificate that cannot be verified, so an alert on `connection` for that case needs `tls` too. The access records of a 429 have a `reason`, and the lines of the Redis client are JSON records now.

### Changed

- The default limits now fit models that reason before they answer. In a test with stored replies of two Anthropic models, 15 of 26 plans failed with the defaults of 0.12.2 and none with the new ones. A value that you set still wins.
  - `LLM_MAX_OUTPUT_TOKENS` was 2,048 and now depends on the model: 16,000 for the models of Anthropic, Google and OpenAI, 4,096 for Amazon Nova and OpenAI-compatible servers, and still 2,048 for Ollama and other models on Bedrock. See [Default reply limit](docs/configuration.md#default-reply-limit).
  - `REQUEST_TIMEOUT` is 55 seconds instead of 20, and `LLM_TIMEOUT` 45 seconds instead of 15, or less if you set a shorter `REQUEST_TIMEOUT`. `SHUTDOWN_TIMEOUT` follows with 60 seconds.
- The guides name current models. `gpt-4.1-mini`, which was in the example for assistants, is shut down on 14 January 2027.
- Replies that are valid JSON are now read by the service itself. The model library only repairs the others, up to 256 KB; a larger one counts as `unreadable_reply` and gets the second try.

### Fixed

- With models of Anthropic, also on Bedrock, study plans could lack the most basic prerequisites of a topic, those furthest away from it. `Design Patterns` came back without `Variables` and `Objects`, and `_meta.prerequisites_missing` counted them. The request listed these topics, but none of its relations named them. It now also has the relations of such prerequisites, as far as the input limits leave room, and no request is refused because of them. For other models, the guide names a setting that avoids the gap. See [Distant prerequisites](docs/configuration.md#distant-prerequisites).
- `auth.key_refresh_failed` named a certificate that the service cannot verify, as with a private authority, the same as a refused connection (`connection`). Its class is `tls` now, also for other failures of the TLS handshake.
- `mcp.access` and `http.access` with status 429 did not say which budget ran out. They have `"reason":"address"` for the budget of the client IP and `"reason":"tenant"` for the quota of the tenant. The answer to the caller is the same as before.
- While Redis could not be reached, the Redis client wrote plain text lines between the JSON records, one for each failed attempt. They are `redis.client_failed` records at `WARN` now, at most one every 30 seconds, with the class of the error and without the address or the password.

## [0.12.2] - 2026-12-24

**Upgrade considerations:**

- **Requests to the model:** Nothing to do. With `openai`, `openai-generic` and `google-ai` they are slightly different now, so a test that compares whole requests needs the new one.

### Changed

- A model reply that is cut at `LLM_MAX_OUTPUT_TOKENS` is no longer lost, except with `LLM_MAX_RETRIES_PER_PLAN=0`. The service keeps its complete entries and asks only for the rest, instead of sending the same request again. If nothing is missing, there is no second call. The rules for a second try, the log and the metrics stay as they are.

### Fixed

- With `LLM_PROVIDER=openai-generic`, every plan failed if the server ran a Qwen 3.5 or 3.6 model, with `No user query found in messages`, and the chat template of Gemma 3 dropped the prompt. For `openai` and `openai-generic` the prompt is now a message with the role `user` instead of `system`, as for the other providers. A model that reasons before it answers can still reach the reply limit, and the plan fails with the reason `token_limit`. Switching off the reasoning at the model server prevents that.
- Requests to `google-ai` no longer have a `temperature`, because Google asks to remove it and later Gemini models can refuse it. The default of the model applies instead. The trace span has no `gen_ai.request.temperature` for them.
- `axiom-server-launch` now uses the native library beside it when `BAML_LIBRARY_PATH` is unset or empty and exactly one `libbaml_cffi*.so` or `libbaml_cffi*.dylib` lies there, and sets `BAML_LIBRARY_DISABLE_DOWNLOAD=true` unless it is set. Before, an extracted archive downloaded the library again (48 MB) when `HOME` was set, and ended with a Go stack trace that did not name the setting without a usable home directory, as under a service manager. A value that you set stays, and with no such file or with two the launcher changes nothing. The guides no longer ask for the two settings.

## [0.12.1] - 2026-12-24

**Upgrade considerations:**

- **Prompt:** Nothing to do. Every request to the model has a slightly different text now, so a test that compares whole requests needs the new one.

### Fixed

- Study plans for a curriculum in another language than English often came back in English, and the prompt said that every curriculum is about computer science. It now fits every subject and asks for explanations and resource titles in the language of the topic names. In a test with a Spanish curriculum, 51 of 88 explanations of one model were in English before and none after. A small model that always answered in English still did so for 11 of 44. See [Language](docs/knowledge-graph.md#language).
- The error for an approved explanation that is too long now gives its length (`explanation has 1176 characters, at most 1000 are allowed`) and says characters instead of runes.

## [0.12.0] - 2026-12-24

**Upgrade considerations:**

- **Approved explanations:** Nothing to do without them. Versions up to 0.11.0 refuse a curriculum file that has one. Upgrade every replica before you add the first text, and keep a file without texts for a return.
  - `explanation_source` can now be `approved`, but only for topics with such a text.
  - Only with approved explanations: `items_generated` in `_meta` can be 0 and smaller than `items_after_validation`. Check a dashboard that divides by it.
- **MCP tool list:** It changes for everybody, also without approved explanations. `get_study_order`, `get_next_topics` and `generate_study_plan` have new descriptions and output schemas, and the `instructions` of the server have a new text. A contract test that compares the whole `tools/list` or the instructions needs the new version, and a client that asks before it accepts changed tools can ask again.
- **Ollama:** Act only with `LLM_PROVIDER=ollama` and without `LLM_MAX_PREREQUISITES`. A topic with 8 to 12 open prerequisites now takes two model calls instead of one. `LLM_MAX_PREREQUISITES=12` keeps the old way.
  - Time: if Ollama answers one call after the other, `LLM_TIMEOUT` and `REQUEST_TIMEOUT` must cover both.
  - Errors: a plan makes at most `MAX_FAILED_TOPICS` calls, so more plans can get HTTP 422 `curriculum_context_too_large`. With the default of 10, these are plans with seven or more failed topics and a context well above 4,096 tokens. If you lowered it, fewer failed topics are enough: with `MAX_FAILED_TOPICS=1`, every topic with more than 7 open prerequisites gets this error.
- **Image scanners:** Nothing to do. A scan of the new image can report security advisories for this service. A scan of an image up to 0.11.0 cannot, so compare its tag with the published advisories yourself.

### Added

- The object of a topic in the curriculum file can have an `explanation`, a text of at most 1,000 characters that you approve. Study plans then have this text, unchanged, instead of one of the model, with `"explanation_source": "approved"`. The study order and the next topics, over HTTP and MCP, return it in the new field `explanation`, without a model. Such a topic has only approved links. `validate-graph` names the topics without a text, and the start record counts those with one. See [Approved explanations](docs/knowledge-graph.md#approved-explanations).
- Study plans call the model only for missing explanations. A failed topic with a text needs no call for a prerequisite that is a failed topic too. A plan that has a text for all its topics makes no model call: it works without a provider account, while the provider is down and while the circuit breaker is open. The README has [an example](README.md#without-a-model-account).

### Changed

- With `LLM_PROVIDER=ollama`, `LLM_MAX_PREREQUISITES` is now 7 by default instead of 12. Small models leave out many entries of longer lists: in a test with one, plans for topics with 8 to 12 prerequisites lacked 69 of 117 of them, and those with up to 7 lacked 1 of 84. A value that you set still counts, and nothing changes for other providers. See [Long topics](docs/configuration.md#long-topics).

### Fixed

- Vulnerability scanners and the SBOM of the container image now see which version of the service it contains. The archives already showed it.

## [0.11.0] - 2026-12-24

**Upgrade considerations:**

- **Plans with an unusable model reply:** The service now calls the model once more for one topic of such a plan. No setting needs to change, and `LLM_MAX_RETRIES_PER_PLAN=0` keeps the behavior of 0.10.0.
  - Costs: a plan makes at most one model call more than without a second try. Its other topics go on during that call, while before, the first unusable reply stopped them. Rate limits, tenant quotas and `LLM_MAX_REQUEST_INPUT_BYTES` do not count the extra call.
  - Errors: a plan that still fails gets its answer later, and it can be the 503 or 504 of the second call instead of 502.
  - Records: `planner.failed`, and `stage.validation` with a `topic`, no longer mean that the plan failed. Count failed plans by `request.failed` or by their status.
  - Alerts: the example rule `AxiomEngineModelCallsFailing` counts calls, so it can fire although plans succeed. `axiom_llm_topic_retries_total` shows how often the second call helped.
- **Plans for topics with many prerequisites:** No setting needs to change. All requests that got a plan before are sent to the model as before.
  - Costs: a request that got HTTP 422 `curriculum_context_too_large`, and cost nothing, can now succeed. In the example curriculum a long topic makes two to four model calls. The most for one plan is still `MAX_FAILED_TOPICS` calls and the second tries. Rate limits and tenant quotas count the plan once.
  - `LLM_MAX_PREREQUISITES` no longer refuses a topic, it divides it. If you raised it for long topics, they keep one call each. If you lowered it to save costs, long topics now cost more calls; only `MAX_FAILED_TOPICS` and `LLM_MAX_REQUEST_INPUT_BYTES` still limit them.
  - Slow or local models: the calls of a topic share the time of one request. If they run one after the other, raise `LLM_TIMEOUT` and `REQUEST_TIMEOUT`.
  - Errors: the `details` of `curriculum_context_too_large` have a new text that says what to send instead. The code stays.

### Changed

- One unusable model reply no longer loses the whole plan. If a reply cannot be read, was cut at `LLM_MAX_OUTPUT_TOKENS` or has no item for its topic, the service calls the model once more for that topic. A plan makes at most one such call by default. The new setting `LLM_MAX_RETRIES_PER_PLAN` sets the number, and `0` turns it off. The new metric `axiom_llm_topic_retries_total` counts these calls by result. See [Second Try of a Topic](docs/architecture.md#second-try-of-a-topic).
- A topic with more open prerequisites than `LLM_MAX_PREREQUISITES`, or with a neighborhood that exceeds the prompt budget, no longer returns HTTP 422. The service divides it into several model calls with up to 7 prerequisites each and joins the replies to one plan. With the default settings, every topic of the example curriculum now gets a plan; before, 17 of 130 did not. See [Long topics](docs/configuration.md#long-topics).

## [0.10.0] - 2026-12-24

**Upgrade considerations:**

- **Cognitive graph without `mastered`:** Act if your own code reads `cognitive_state` from `GET /api/v1/tutor/student/{student_id}/cognitive-graph` or `get_cognitive_graph` and does not send `mastered`. A topic that is neither failed nor a prerequisite of a failed topic is now `unassessed` instead of `mastered`. Handle `unassessed`, for example in a color map, a count, a filter or a test, or send the topics that the learner has mastered. To keep the old picture, show `unassessed` as `mastered` for these calls only. Nothing changes for a call with a list, even an empty one. `unassessed` has been in the OpenAPI description since 0.1.0.
  - Several replicas: until all of them run this version, the same call can get either state.
  - MCP tool list: `get_cognitive_graph` has a new description and a new text for `mastered`. A contract test that compares the whole `tools/list` needs the new list, and a client that asks before it accepts changed tools can ask again.
- **Origin fields in a study plan:** Act only if a client refuses unknown fields. Each item of a plan has the new field `explanation_source`, and `resources_source` if it has links. Let such a client accept them. A plan stored under an `Idempotency-Key` before the upgrade is replayed without them until its time ends.
  - Several replicas: until all of them run this version, a new plan can come with or without the fields. After a return to an earlier version, plans that this version stored are still replayed with them.
  - MCP tool list: the output schema of `generate_study_plan` describes both fields as optional, and its description says what to do with links of the model.
- **New MCP tool and new server instructions:** The tool list has the additional tool `get_topic_to_check`, and the `instructions` of the server have a new text. A contract test that compares the whole `tools/list` or the instructions needs the new version. A client that lets only named tools through does not offer the new one until you add it. With `axiom-server mcp-http`, every token with `graph:read` can call it.
  - Several replicas: upgrade all `mcp-http` replicas together. An assistant that has the new tool list can call `get_topic_to_check`, or leave out `vark_profile`, at once, and an earlier replica refuses both. In the HTTP API, an earlier replica answers `POST /api/v1/topics/check` with 404, so upgrade every replica before a client uses it.
- **Limit for large answers:** Act if one client opens many answers of 256 KiB or more at the same time, which needs a curriculum of about a thousand topics or more. Above 64 MiB of them for one caller, or 128 MiB for all callers together, a further one now gets HTTP 503 `service_unavailable` with `Retry-After: 1`, or the same error from an MCP tool. Let the client read each answer to its end, ask for fewer at the same time, and repeat a refused request after a second. In shared mode a caller is a client address, so all clients behind a proxy that is not in `TRUSTED_PROXIES` share one limit. There is no setting for it. See [Large answers](docs/api.md#large-answers).
- **Study plan without `vark_profile`:** Nothing to do if your requests have the field: they get the same plan from the same prompt. A request without it, which ended with HTTP 400 before, now calls the model. Client code generated from the OpenAPI description can turn the field into an optional type.
  - Several replicas: until all of them run this version, and after a return to an earlier one, a request without the field can still get HTTP 400, or a tool error over MCP.
  - MCP tool list: `generate_study_plan` no longer requires `vark_profile` and has a new text for it.

### Added

- Each item of a study plan says where its content comes from, in the JSON answer, in the stream and in `generate_study_plan`. `explanation_source` is `model`, because a language model writes every explanation. `resources_source` is `approved` for links of the curriculum file and `model` for links of the model, and absent if the item has no links. Show learners which text a model wrote. Give them the links of the model too, and say that a model wrote them and nobody checked them; the description of `generate_study_plan` now asks assistants for the same. See [Response contract](docs/api.md#response-contract) and [Text written by a model](docs/deployment.md#text-written-by-a-model).
- `POST /api/v1/topics/check` and the MCP tool `get_topic_to_check` find the missing prerequisite of a failed topic. Each call names one topic to test; the caller adds it to `mastered_topics` or `failed_topics` and asks again, until `start_with` names the topic to begin with. No model is called and nothing is stored. A mastered topic counts here as proof of its prerequisites, unless one of them was failed, and `known_topics` lists what counts as known. In verified mode both need the scope `graph:read`. See the [API reference](docs/api.md#post-apiv1topicscheck).

### Changed

- Without the list `mastered`, the cognitive graph route and `get_cognitive_graph` now give a topic with no evidence the state `unassessed`, as they do with an empty list. Before, it was `mastered`, although nobody assessed it. The `[]` that 0.9.0 asked for still works, but is no longer needed. See [`get_cognitive_graph`](docs/mcp.md#get_cognitive_graph).
- With a curriculum of thousands of topics, the answers need less memory and processor time. All requests for the whole topic list share one copy, and the MCP tools no longer encode an answer several times. The answers are the same.
- Large answers that are open at the same time now have a limit for each caller and for all callers together, see **Upgrade considerations**. The whole topic list and new study plans never count. With the default rate limit, one client address can reach the limit only with answers of more than about 1.3 MB, which need a curriculum of several thousand topics. Each caller always has room for one.
- `vark_profile` is now optional in `POST /api/v1/adaptive-plan`, `POST /api/v1/adaptive-plan/stream` and `generate_study_plan`, as it already is in the study order and the next topics. Without it, a plan can have links of all twelve resource types, still at most three for each item, and a topic with approved links has its first three. Any other text than the four values, also an empty one, still gets HTTP 400. The guides now also say what the field does not do: there is no good evidence that material in a preferred form improves learning. See [Validation rules](docs/api.md#validation-rules).
- The server instructions for assistants now also say when to use `get_topic_to_check`. To stay short, they no longer say to ask the user for the exact names if `list_topics` is not allowed.
- Over MCP, an optional argument that is `null` now counts as left out in every tool, as in the HTTP API, instead of ending in a tool error. A required argument, an unknown one and a `null` inside a list are still refused.
- Without Redis, the plans stored for an `Idempotency-Key` are now compressed in memory. 10,000 plans with ten topics need about a third of the memory, and those with one topic about two thirds. A replayed plan is the same as before. See [Rate limit, replay and storage settings](docs/configuration.md#rate-limit-replay-and-storage-settings).
- The search in the topic list needs less processor time: with 2,000 topics about a twentieth, with the built-in curriculum about half. The answers are the same.

### Security

- With a curriculum of thousands of topics, a caller with a valid token and several client addresses could make the service use up its memory with large answers that it did not read. This affected the HTTP API in versions 0.1.0 to 0.9.2 and `axiom-server mcp-http` in versions 0.2.0 to 0.9.2. Such answers now have a limit for each caller and for all callers together.

## [0.9.2] - 2026-12-23

**Upgrade considerations:**

- **`SWAGGER_ENABLED=true`, the default:** Upgrade promptly if clients that you do not fully trust can reach the service. If you cannot upgrade yet, set `SWAGGER_ENABLED=false`.
- **`axiom-server mcp-http`:** A caller that has more than 64 MiB of request bodies in open requests gets HTTP 503, now also while its requests wait, run or are answered. With the default rate limit, one client address cannot reach this.

### Changed

- In `mcp-http`, the body of a request now counts until the request ends toward the 64 MiB that one caller can have at the same time, and toward the 128 MiB of all callers together. Before, a body counted only while it was arriving. Each caller always has room for one body of the largest size, or for several smaller ones. A further request gets HTTP 503 `service_unavailable` with `Retry-After: 1`, as before. See [Limits](docs/mcp.md#limits).
- With `SWAGGER_ENABLED=true`, the API reference page needs less memory and processor time. The answers are the same.
- With `HTTP_LISTENER=net-http`, a client that reads a large answer slowly over HTTP/1.1 costs less processor time.

### Security

- With `SWAGGER_ENABLED=true`, which is the default, a client without a token could make the service use up its memory with requests for the files of the API reference page. On the default listener this took more than a hundred connections and affected versions 0.1.0 to 0.9.1. With `HTTP_LISTENER=net-http`, a few HTTP/2 connections were enough, in versions 0.1.1 to 0.9.1. All requests for a file now share one copy.
- In `axiom-server mcp-http`, versions 0.2.0 to 0.9.1, a caller with a valid token and several client addresses could do the same with many large requests at the same time. A request now counts toward the limits for request bodies until it ends.

## [0.9.1] - 2026-12-23

**Upgrade considerations:**

- **`HTTP_LISTENER=net-http`:** Upgrade promptly if clients that you do not fully trust can reach the service over HTTP/2. If you cannot upgrade yet, use the default listener, or a reverse proxy that speaks HTTP/1.1 to the service and limits the connections of each client address.
- **`axiom-server mcp-http`:** Upgrade promptly if callers that you do not fully trust have access tokens. A caller that sends more than 64 MiB of request bodies at the same time gets HTTP 503. The MCP client library for Go does not repeat such a call.
- **Dashboards:** Over HTTP/2, `net-http` now records some requests as 401, 404 or 429 that were 400, 408 or 413 before.

The next points correct or complete the notes of 0.7.1 and 0.9.0.

- **From 0.7.0 or earlier, example alert rule:** If you copied `AxiomEngineServerErrors`, add `|metadata` to the end of the pattern in its three `route!~` lists. The notes of 0.7.1 say so only under Fixed.
- **From 0.7.0 or earlier, timeouts of the model:** Since 0.7.1, more plans get HTTP 503 at once instead of 504 after `LLM_TIMEOUT` while the provider times out. Check alerts and clients that react to these statuses.
- **From 0.8.0 or earlier, `mcp-http` with several replicas:** Upgrade them together. An assistant that has read the tool list of a 0.9.0 replica can send `vark_profile`, or more than `MAX_FAILED_TOPICS` entries in `target_topics`, to a replica of 0.8.0 or earlier. Over MCP that replica answers with a tool error, not with the 400 that the notes of 0.9.0 name for the HTTP API.

### Changed

- With `HTTP_LISTENER=net-http`, the service checks the token, the scope, the rate limit and the tenant quota of an HTTP/2 request before it reads the body. A refused request gets its answer at once, and so does a request for a path that does not exist or needs no token. Before, the answer came after the body, and a body that failed changed it to 400, 408 or 413. A declared length over 64 KiB still gets 413. In verified mode, a request that only announces a credential as a trailer now gets 401. HTTP/1.1 works as before.
- `mcp-http` accepts at most 64 MiB of request bodies from one caller at the same time, which is more than 70 of the largest requests with the default settings, and 128 MiB from all callers together. A caller that sends no other body is always admitted. A further request gets HTTP 503 `service_unavailable` with `Retry-After: 1`. There is no new setting. See [Limits](docs/mcp.md#limits).
- With `HTTP_LISTENER=net-http` and in `mcp-http`, a client can have 100 requests open at the same time on one HTTP/2 connection. Before, the limit was 250. The largest HTTP/2 frame is 16 KiB, before 1 MiB. Clients read both values when they connect.

### Fixed

- The errors for a curriculum file now help to repair two common mistakes, at startup and in `validate-graph`. See [Validation Rules](docs/knowledge-graph.md#validation-rules).
  - Invalid JSON: the error also names the line of the mistake, for example of a comma too many. Before, it named only the line where the object starts, and an object with approved links can have many lines. A file that is cut off and a file with a byte order mark now have an error of their own.
  - An unknown `resource_type` of an approved link: the error lists the allowed types for each learning style, and so does the [guide](docs/knowledge-graph.md#approved-links).
  - A script that compares the whole text of these two errors needs a change.

### Security

- With `HTTP_LISTENER=net-http`, a client without a valid token could make the service use up its memory over a few HTTP/2 connections, because the service read request bodies before it checked the token. It now checks the token first. This affected versions 0.1.1 to 0.9.0. The default listener was not affected.
- In `axiom-server mcp-http`, versions 0.2.0 to 0.9.0, a caller with a valid token could do the same. The bodies that arrive at the same time now have a limit for each caller and for all callers together.

## [0.9.0] - 2026-12-23

**Upgrade considerations:**

- **`axiom-server mcp-http`:** Upgrade promptly if callers that you do not fully trust have access tokens. In earlier versions such a caller can use much memory and processor time with large or deeply nested requests. See the limits under Changed.
- **Approved links:** Nothing to do unless you add them. All earlier versions refuse a curriculum file with approved links, so upgrade every replica before you add the first one, and keep the previous file for a return to an older version. Earlier versions also ignore `RESOURCE_LINK_APPROVED_ONLY`, so their plans have links of the model again.
- **MCP tool list:** `tools/list` still has six tools with the same names, but new descriptions for `get_cognitive_graph`, `get_next_topics` and `get_study_order`, and the new fields `vark_profile` and `resources` for the last two. The text of `instructions` is new too. A contract test that compares the whole result needs the new list, and a client that asks before it accepts changed tools can ask again.
- **Clients of the study order and the next topics:** The field `resources` appears only after you add approved links. A client whose own schema refuses unknown fields needs it before that. A client generated from the OpenAPI description gets the type `StudyTopic` instead of `Topic` for these two answers. Upgrade every replica before a client sends `vark_profile` or more than `MAX_FAILED_TOPICS` targets, because earlier versions answer with 400.

### Added

- The curriculum file can list approved links for each topic, in objects with `topic` and `resources` next to the tuples. A plan then has only these links for the topic, never one of the model: those that fit the learning style, or the first three if none does. They are not opened, not even with `RESOURCE_LINK_CHECK=true`. A curriculum without such objects gives the same answers as before. See [Approved links](docs/knowledge-graph.md#approved-links).
- `POST /api/v1/topics/order`, `POST /api/v1/topics/next` and the MCP tools `get_study_order` and `get_next_topics` return at most three approved links of a topic in the new field `resources`, without a call to a model. The new optional field `vark_profile` of the request selects them as in a plan and changes nothing else. The texts for assistants say that the operator approved these links.
- `RESOURCE_LINK_APPROVED_ONLY=true` keeps every link of the model out of the `resources` of a plan. The default is `false`. An address that the model writes into the text of an `explanation` stays. Plans already stored for an `Idempotency-Key` keep their links until `IDEMPOTENCY_TTL` ends, with Redis also after a restart.
- `validate-graph` counts the approved links and names the topics without any, and the startup record has the new field `approved_links`. A wrong entry stops the start, and a reload keeps the curriculum that is loaded.

### Changed

- One study order can now have up to 500 `target_topics` by default instead of 10, enough for all 130 topics of the example curriculum. This applies to `POST /api/v1/topics/order` and the MCP tool `get_study_order`. The limit is the larger of `MAX_FAILED_TOPICS` and `MAX_MASTERED_TOPICS`; before, it was `MAX_FAILED_TOPICS`. Plans, the cognitive graph and `POST /api/v1/topics/next` keep their limits. The [body limit](docs/mcp.md#limits) of `mcp-http` and the 64 KiB of the HTTP API do not change, and both lists share them. See [Configuration](docs/configuration.md#environment-variables).
- The `instructions` of the MCP server tell assistants to pass the topic names of the user as they are, and to use `list_topics` when a name is unknown. Before, they told them to take every name from `list_topics`, and assistants searched once for each name.
- `mcp-http` now limits how much memory large requests use at the same time. A request with a body over 64 KiB can wait for others; a smaller one waits only if it has thousands of objects or arrays. The wait counts toward `REQUEST_TIMEOUT`. A request whose turn does not come within that time gets HTTP 503 `service_unavailable` with `Retry-After: 1`. There is no new setting. See [Limits](docs/mcp.md#limits).
- `mcp-http` accepts requests that nest objects and arrays up to 32 levels deep. Before, the limit was 1,000. The tools need fewer than ten. A deeper request gets HTTP 400 with the JSON-RPC error `-32600`.

### Fixed

- The texts for assistants now prevent a false statement: that a learner has mastered topics that nobody assessed. Without the list `mastered`, `get_cognitive_graph` shows topics that are not prerequisites as `mastered` without any evidence, and assistants left the list out. The texts of the tool now say so and ask for `[]` when no mastered topic is known. The states do not change: if your own code calls the tool or `GET /api/v1/tutor/student/{student_id}/cognitive-graph`, send an empty list to get `unassessed` for such topics. The guides and the OpenAPI description now say this too. See [`get_cognitive_graph`](docs/mcp.md#get_cognitive_graph).
- `LLM_TIMEOUT` above five minutes now works with every provider. Before, the native model library ended each call after 300 seconds, except with `aws-bedrock`. The topic then failed with `outcome` `unavailable`, mostly with the misleading `reason` `connection`, and the request got HTTP 502 `bad_gateway`.
- A connection to the model that breaks during the answer now has the `reason` `connection` in `planner.failed`. Before, it had none. With `aws-bedrock` it was `invalid_output` with `unreadable_reply`, so the circuit breaker did not count it.
- A resource link keeps an encoded separator such as `%2F` when its path or fragment also has a character that the service encodes. Before, `%2F` became `/`, which can be another page.

## [0.8.0] - 2026-12-23

**Upgrade considerations:**

- **Requests whose body cannot be read:** This means a body that is too large, malformed, too late or incomplete. With a valid credential such a request now always counts against the rate limit and the tenant quota, so a client that repeats it gets a 429 for its other requests earlier. With or without a valid credential, `http.access`, the metrics and the traces now name its real route instead of `unmatched`. No setting needs to change, but check dashboards and alerts that look for these statuses:
  - 400, 408, 413 and 431 under `route="unmatched"`: look at the real routes too.
  - 401: with the internal token, some of these requests were recorded as 401 when the token was missing or wrong. They now have the status that the client received, so there are fewer 401.
  - 502: a connection that the client resets before its request is complete is now recorded as 400, so there are fewer 502. This also applies to the example alert rule `AxiomEngineServerErrors`.

### Added

- The release archives and the container image now contain `THIRD_PARTY_LICENSES`, with the license texts and notices of the Go modules and of the Go standard library in the binary. In the image it is in `/app`, and `LICENSE` is now there too.

### Changed

- A request with a valid credential now also counts against the rate limit, and with tenant quotas against the quota, when its body has a malformed chunk, is over the limit in chunks, arrives too late or ends early. Before, only a body with a declared length over the limit or a wrong trailer counted. Such an answer carries the `X-RateLimit-*` headers, also with status 408.
- `http.access`, `http_server_requests_total`, `http_server_request_duration_seconds` and the traces now name the route of a request whose body cannot be read, for example `/api/v1/adaptive-plan` with status 413. Before, the route was `unmatched`.

### Fixed

- The answer to a request whose body cannot be read now has the `X-Request-ID` that the client sent, and `http.access` has the method and the address of the client. Before, a malformed chunk, a chunked body over the limit, a read timeout or an early end of the connection gave a generated ID, and the record showed `GET` and the address of the proxy. This applies to both values of `HTTP_LISTENER`.
- `http.access` and the metrics now show the status that the client received when a body cannot be read, also without a valid internal token and for a CORS preflight. Before, they could show 401 or 204 while the client got 400, 408, 413 or 431.
- A client that resets its connection before its request is complete is now recorded with status 400 instead of 502, and no longer with the error record `request.failed`.
- When the body cannot be read, a request with a method that the router does not know, such as `PROPFIND`, is now answered and recorded like any other: with the `X-Request-ID` of the client and the security headers.
- A client that sends its whole body before it reads now gets the 413 for bodies of up to about 4 MiB. Before, the service closed the connection while the client was still sending, so with `HTTP_LISTENER=fiber` larger bodies often, and from 1 MiB almost always, ended in a broken connection. With `HTTP_LISTENER=net-http` this happened from about 1 MiB. See [Responses written by the application](docs/configuration.md#responses-written-by-the-application).
- The OpenAPI description now lists status 400 for `GET /api/v1/topics` and `GET /api/v1/topics/{topic}/path`, and the `X-RateLimit-*` headers for the statuses 408 and 431.

## [0.7.1] - 2026-12-23

### Fixed

- Model calls that time out now open the circuit breaker much more reliably. While it is open, plans get a 503 at once and do not wait for the provider. Before, the breaker cleared its counts every 30 seconds and ignored calls that began earlier. Timeouts of 30 seconds or more never counted, and shorter ones, also the default of 15 seconds, often did not add up to three when plans came one after the other. Each plan then waited for the whole timeout and each call was sent to the provider. The breaker now counts over four times `LLM_TIMEOUT`, at least 30 seconds; with the default that is 60 seconds. With pauses between the calls of more than a third of `LLM_TIMEOUT`, it can still stay closed. With a provider that fails often but not always, it can open more often than before.
- The example alert rule `AxiomEngineServerErrors` leaves out the metadata route of `axiom-server mcp-http`, which its readiness probe requests. Before, these requests counted as successful traffic, so with few tool calls the share of errors looked smaller than it was. The rule also needs ten requests in ten minutes, and the probes no longer count for that, so it stays silent when there are fewer. If you copied the rule, add `metadata` to its three `route!~` lists.
- `http_server_request_duration_seconds` and `axiom_llm_duration_seconds` have the additional buckets 45, 60, 90 and 120 seconds. Before, a quantile of calls longer than 30 seconds always read 30 seconds. The other buckets stay, so existing queries keep working. Each route and each outcome has four more time series.
- The error for an `LLM_BASE_URL` with a space at the end of the host, such as `"http://localhost:11434 "`, now names the space.

## [0.7.0] - 2026-12-23

### Added

- `axiom-server version` prints the version of the build as one line on standard output and exits with 0, and so does `axiom-server --version`. It reads no `AXIOM_` or provider setting, but like every command it loads the native BAML library first, so with an archive, set the two `BAML_LIBRARY_*` variables first. The record `server.started` of `axiom-server`, `axiom-server mcp` and `axiom-server mcp-http` has the same value in the new field `version`. It is the version that MCP clients already see: the release, a version with the commit for a build from an untagged commit, or `dev` without version data, as in an image that Docker Compose builds from the source. See [Log format](docs/deployment.md#log-format).

### Fixed

- `axiom-server mcp-http` now writes `mcp.access` for the requests that are still open when `SHUTDOWN_TIMEOUT` ends, for example of a client that reads a large answer slowly. Before, the process could end first, and the record was missing. For this it waits up to one second after it closed their connections. With `HTTP_LISTENER=net-http`, `axiom-server` does the same for `http.access` and a plan stream whose client stopped reading. The stop timeout of the container does not change: `SHUTDOWN_TIMEOUT + 5` seconds, and for `axiom-server` also `SHUTDOWN_DRAIN_DELAY`. See [Remote MCP endpoint](docs/deployment.md#remote-mcp-endpoint).
- The startup error for `LLM_BASE_URL` with a `?`, a `#` or a space after its path now says where the address has to end: at the path of the API, such as `/v1`, without `/chat/completions`. It does not repeat the address. The error for `TRUSTED_PROXIES` with an IPv4-mapped network shorter than `/96`, such as `::ffff:10.0.0.0/8`, now says to write the IPv4 network, as in `10.0.0.0/8`.
- The image tags `latest` and `<major>.<minor>`, such as `0.6`, now move only to the highest published version. Before, they moved to the release that finished last, so repeating an older release could move them back. They also move only after the image is signed. A preview version such as `v1.0.0-rc.1` moves neither tag and is marked as a prerelease on GitHub. See [Release images](docs/deployment.md#release-images).
- The macOS archive now declares macOS 13 as its minimum version, the oldest that the Go release of the project supports. Before, it declared the version of the build machine, macOS 15. The bundled native library declares macOS 11.

## [0.6.0] - 2026-12-23

**Upgrade considerations:**

- **Settings that stop startup:** These values were accepted before and are now refused with the name of the setting. Check them before the upgrade:
  - `OPENAI_API_KEY`, `ANTHROPIC_API_KEY`, `GOOGLE_API_KEY` and `LANGSMITH_API_KEY` with a space, a line break or a character outside visible ASCII, and `LLM_API_KEY` with a line break or another control character, or with a space at the start or the end. Only a key that is in use is checked. A key with a space at the start or the end usually worked before; remove the space.
  - `LANGSMITH_PROJECT` with a line break or another control character, when `LANGSMITH_TRACING=true`.
  - `LLM_BASE_URL` and `LANGSMITH_ENDPOINT` with a `?` or `#`, also at the end, or with a space at the end. `LANGSMITH_ENDPOINT` is checked even when tracing is off. A full address in `LLM_BASE_URL` such as `https://host/v1/chat/completions#` worked before; write the part before `/chat/completions`.
  - `CORS_ALLOWED_ORIGINS` with an origin that has no host, such as `https://:8443`, or a `%` in its host. Such entries never matched. `axiom-server mcp-http` does not use this setting but checks it, so there a `*` in the wrong place, such as `https://*`, is also new as an error.
  - `RATE_LIMIT_WINDOW` with a fraction of a second. `500ms` and `1500ms` both worked as `1s`; write whole seconds.
  - `TRUSTED_PROXIES` with an IPv6 zone, such as `fe80::1%eth0` (write `fe80::1`), or with an IPv4-mapped network shorter than `/96`, such as `::ffff:10.0.0.0/8` (write `10.0.0.0/8`). The first was never trusted, the second covered no IPv4 address.
- **Trace settings:** With `TRACING_ENABLED=true`, startup now also stops for an `OTEL_TRACES_SAMPLER` that is not one of the six standard names, for an `OTEL_TRACES_SAMPLER_ARG` that is not a number from 0 to 1 with a ratio sampler, and for an OTLP endpoint without `http://` or `https://`, without a host or with an invalid port. `OTEL_EXPORTER_OTLP_ENDPOINT` is checked only when `OTEL_EXPORTER_OTLP_TRACES_ENDPOINT` is unset. With only LangSmith on, the sampler and its argument are checked. None of these values worked before: correct or unset them.
- **Requests to OpenAI and Anthropic models:** Requests no longer set `temperature` for `LLM_PROVIDER=openai` and `anthropic`, and for Claude and OpenAI GPT models on Bedrock, except `gpt-oss`. Replies of these models to the same request can vary more than before. `openai` now sends the reply limit as `max_completion_tokens` instead of `max_tokens`. If `LLM_BASE_URL` points `openai` at a compatible server that does not know this field, set `LLM_PROVIDER=openai-generic`, whose requests do not change, and move the key from `OPENAI_API_KEY` to `LLM_API_KEY`. The span attribute `gen_ai.request.temperature` is left out for the models without `temperature` too.
- **Unfinished replies:** A plan now ends with HTTP 502 `model returned no usable item` when the provider ended the reply of the model early, for example by its content filter. A stream ends with an `error` event of status 502, and an MCP call with a tool error. Before, the caller could get HTTP 200 with a plan that was cut off. In `planner.failed`, `reason` has the new value `unfinished_reply`; some of these replies had `unreadable_reply` before. With `LLM_PROVIDER=openai` and `LLM_BASE_URL`, a complete reply must end with the finish reason `stop` or none; use `openai-generic` for a server with other names.
- **Tool list changes:** `tools/list` over stdio and `mcp-http` now returns six tools, with `get_study_order` new. A client or contract test that counts the tools or compares the whole result needs the new list. No existing tool changes. A token with `graph:read` can also call `get_study_order` and `POST /api/v1/topics/order`. Both answers that open a connection, `initialize` and `server/discover`, have the new field `instructions`.
- **Size of MCP requests:** `mcp-http` now accepts bodies of up to 850,426 bytes with the default settings (4 MiB before) and request IDs of up to 256 bytes. A request that names every allowed topic once still fits, and the official SDKs send much shorter IDs. Only a client with a larger body has to change, for example one that repeats many topics or adds more than 64 KiB of other data: it has to send less, or you raise `MAX_MASTERED_TOPICS`, which also raises the limit, up to 4 MiB. After the upgrade, `mcp.access` shows such requests with `status` 413. See [Limits](docs/mcp.md#limits).
- **Log records of the MCP library:** `axiom-server mcp-http` and `axiom-server mcp` no longer write seven records of the library, for example `server session connected` and `failed to write response`. A log filter or an alert that reads one of them needs a change. The entry under Changed names all of them. To follow requests to `mcp-http`, read `mcp.access`.

### Added

- Add `LLM_MAX_OUTPUT_TOKENS`, from `256` to `65536` with the default `2048`, to raise the limit of a model reply for topics with many prerequisites and for models that reason, whose reasoning counts toward the limit. For Ollama, it also changes the part of the context that is reserved for the reply. `server.started` shows the value as `llm_max_output_tokens`. See [Planner and request limit settings](docs/configuration.md#planner-and-request-limit-settings).
- Add the counter `axiom_trace_export_failed_spans_total{destination}` for the spans in trace export calls that returned an error. `destination` is `otlp` or `langsmith`, and both series start at 0 with `METRICS_ENABLED=true`. The example alert rule `AxiomEngineTraceExportFailing` uses it. See [Exporter Error Handling and Shutdown Flushing](docs/operations.md#exporter-error-handling-and-shutdown-flushing).
- Add `warnings` to the output of `axiom-server validate-graph`, `[]` when there are none. A `similar_names` warning names two concepts that are one character apart, such as `Loop` and `Loops`, because one wrong letter splits a topic in two. The exit code stays 0, and [Similar Names](docs/knowledge-graph.md#similar-names) has the rules.
- Add `POST /api/v1/topics/order` and the MCP tool `get_study_order`, which give the study order of a plan without calling a model. They take failed or other topics as `target_topics` and optional `mastered_topics`, and return every topic that is still to learn, each after its prerequisites. They also answer when a plan fails or is refused with `curriculum_context_too_large`. Verified mode requires `graph:read` for both, and each request uses one tenant quota unit. See the [API reference](docs/api.md#post-apiv1topicsorder).
- Send `instructions` to MCP clients, over stdio and in `mcp-http`: a short text for the assistant on where topic names come from, which tools give the order of study without a model, and what `generate_study_plan` costs. See [Instructions for assistants](docs/mcp.md#instructions-for-assistants).

### Changed

- `mcp-http` derives its body limit from `MAX_FAILED_TOPICS` and `MAX_MASTERED_TOPICS` and limits the request `id` to 256 bytes. HTTP 413 now carries a JSON-RPC error that names the limit, instead of plain text.
- `axiom-server mcp-http` and `axiom-server mcp` write only the records that the guides name. The records `server connecting`, `server session connected`, `session initialized`, `client log level set`, `server session disconnected`, `failed to write response` and `request cancelled by the peer` of the MCP library are gone, and its errors have no fields besides their text. When an error ends a stdio session, `error` in `server.failed` has the first 128 characters of its text. In `mcp.access`, `client_disconnected: true` marks an answer that did not arrive. See [Remote MCP endpoint](docs/operations.md#remote-mcp-endpoint).

### Fixed

- Plans work with OpenAI reasoning models and with Claude 4.7 and later, also on Bedrock. The OpenAI models refuse `max_tokens` and `temperature: 0.1`, the Claude models refuse `temperature: 0.1`, and every request had both. Every plan failed with HTTP 502, and `planner.failed` had `status` 400, or `exception` `ValidationException` on Bedrock. Many of these models reason before they answer: raise `LLM_MAX_OUTPUT_TOKENS`, `LLM_TIMEOUT` and `REQUEST_TIMEOUT` for them. See [Model provider settings](docs/configuration.md#model-provider-settings).
- A reply that the model provider did not finish, because of its content filter, a refusal or a full context window, is no longer returned as a finished plan or stored for its `Idempotency-Key`. Before, an explanation could end in the middle of a sentence without a record in the log. The guide also names what to check for a wrong Google key (400) and for used-up credit (402). See [Diagnostic and Mitigation Steps](docs/operations.md#diagnostic-and-mitigation-steps).
- The evaluation tools under `evaluation/` now refuse repeated keys and keys in another case, such as `Disputes`, in their input files, and name the file and the place. Such files loaded before, and a second `critical_error` or `disputes` could hide the first; correct them. `coverage-report` also refuses a stray argument, which made it ignore all flags after it.
- An optional setting that you uncomment in `.env` and leave empty is now empty. In `.env.example`, 18 settings without a value had a comment on the same line, and Docker Compose takes such a comment as the value. `LLM_API_KEY`, for example, was then sent as `# optional for openai-generic`. These comments now stand above their setting. If you copied `.env.example` before, check your `.env` for lines such as `REDIS_URL=  # ...`.
- Settings that cannot work now stop startup with an error that names the setting and never shows a key or an endpoint: API keys, `LANGSMITH_PROJECT`, `LLM_BASE_URL`, `LANGSMITH_ENDPOINT`, `CORS_ALLOWED_ORIGINS`, `RATE_LIMIT_WINDOW`, `TRUSTED_PROXIES` and the trace settings; the upgrade considerations list the values. Before, the service started and every plan or trace export failed, a sampling ratio such as `10%` exported everything, or a wrong `*` in `CORS_ALLOWED_ORIGINS` ended the process with a stack trace. The error for `OTEL_RESOURCE_ATTRIBUTES` now names the variable. See [Configuration](docs/configuration.md).
- `https://a.example:443` and `http://a.example:80` now match; browsers leave out the default port, so they never did. The guide now describes `https://*.example.com`, which allows all subdomains. See [Server settings](docs/configuration.md#server-settings).
- `axiom-server healthcheck` now works with a `PORT` such as `+8080`, which the server already accepted.
- Write `server.started` and `llm.region.unresolved` in `axiom-server mcp-http`, as the guides said it does, so that a missing AWS region and the limits in use show up in its log. The record leaves out `port`, `swagger_enabled`, `shutdown_drain_delay` and `cors_origins_count`, which the command ignores, and repeats no address, host or key. Its `auth` is `verified`, and `metrics_enabled` is `true` only when `MCP_METRICS_ADDR` serves metrics. See [Log format](docs/deployment.md#log-format).
- Name `GRAPH_FILE` in the startup error for a curriculum file that is missing or cannot be read.
- A page in a browser can now read `Retry-After`, `WWW-Authenticate` and the three `X-RateLimit-*` headers of the HTTP API when its origin is in `CORS_ALLOWED_ORIGINS`. With `axiom-server mcp-http`, for origins in `MCP_ALLOWED_ORIGINS`, it can now also read `X-Request-ID` and the `X-RateLimit-*` headers. Before, the headers were sent, but the browser hid them. See [Common Headers](docs/api.md#common-headers).
- With `axiom-server mcp-http`, the `X-Request-ID` of an answer now also stands in the records and spans that belong to the tool call, for example `planner.failed`, `stage.validation` and `mcp.tool`. Before, it was only in `mcp.access`, and the others had an ID of their own. See [Remote MCP endpoint](docs/operations.md#remote-mcp-endpoint).
- `mcp.access` of `axiom-server mcp-http` now has `client_disconnected: true` when the client left before the answer was written, or when writing it failed, for example at the write timeout. Before, such a record could show `status` 200 and nothing else. A missing field is no proof of delivery: a failure to send a JSON answer of up to about 4 KB is not recorded. See [Remote MCP endpoint](docs/operations.md#remote-mcp-endpoint).

## [0.5.0] - 2026-12-22

**Upgrade considerations:**

- **MCP clients:** `generate_study_plan` returns the new field `_meta.prerequisites_missing` when a plan has missing prerequisites. A client that checks results against the tool list of 0.4.0 or earlier refuses such a plan. Upgrade all `mcp-http` replicas together, then reconnect the clients or let them call `tools/list` again, once. From this version on, the output schemas accept new fields. A contract test that compares the whole `tools/list` result needs the new list.
- **Curriculum files:** A file with a repeated key, or with a key in another case such as `Subject`, loaded before and is now refused at startup and at reload. Run `axiom-server validate-graph <file>` of the new version on your `GRAPH_FILE` before the upgrade.
- **IP rate limit with Redis:** While instances of this version and of 0.4.0 or earlier run together, each group counts for itself. An address can then get up to twice `RATE_LIMIT_MAX` requests through in a window. You do not have to do anything about that, and the old keys expire by themselves. Services with different values of `RATE_LIMIT_WINDOW` no longer share the budget of an address. Give them the same value if they should share it.
- **Access tokens in verified mode:** A valid token without scopes now gets HTTP 403 instead of 401. With a key set without a usable key, a request with an access token gets HTTP 503 instead of 401; a request without a token, or with one whose header is refused, still gets 401. Check alerts and clients that react to these statuses.
- **Compose:** The `axiom-engine` service now runs with a read-only file system and without Linux capabilities. If your override file makes the service write files, for example into a directory inside the container, add a volume or a `tmpfs` for that path.
- **Order of plan items:** Items can come in another order than before for the same request. A test that compares a whole plan needs the new order. Stored replays keep the order they were stored with.
- **Shutdown:** With `HTTP_LISTENER=net-http`, shutdown cuts off running HTTP API requests 1.8 seconds before `SHUTDOWN_TIMEOUT` instead of one second. If you set `SHUTDOWN_TIMEOUT` yourself, make it at least `REQUEST_TIMEOUT` plus two seconds, and at least `12s` if clients use HTTP/2. With the default `REQUEST_TIMEOUT` the default of `25s` needs no change. When reloading is off, `SIGHUP` now ends the service like `SIGTERM`: running requests finish first.
- **Logs of the stdio server:** The record `server.started` of `axiom-server mcp` no longer has the nine fields that only the HTTP API uses, such as `port` and `auth`. A filter that reads them there needs a change.

### Added

- Add `prerequisites_missing` to `_meta` in plan answers over HTTP and MCP. It counts the prerequisites that were requested from the model and have no study item, and is left out when zero. The plan is still returned. The service also writes a `stage.validation` warning with the count and adds it to the new counter `axiom_plan_prerequisites_missing_total`. See [POST /api/v1/adaptive-plan](docs/api.md#post-apiv1adaptive-plan).
- Log one `WARN` record, `llm.api_key.plaintext`, at startup in the HTTP API, `mcp` and `mcp-http` when a model provider sends an API key over `http://` to a non-loopback `LLM_BASE_URL`. The record names `LLM_BASE_URL` without the address, host or key, and startup accepts the configuration as before. See [Model provider settings](docs/configuration.md#model-provider-settings).
- Limit the `MCP_METRICS_ADDR` listener of `axiom-server mcp-http` to at most 16 open connections at a time; further connections wait until one closes. See [Remote MCP metrics](docs/deployment.md#remote-mcp-metrics).

### Changed

- Accept additional fields in every object of the MCP output schemas, so that a client can check results of a later version against the tool list it already has. Apart from the new field `prerequisites_missing`, the described fields, the required fields and the input schemas do not change. See [New fields after an upgrade](docs/mcp.md#new-fields-after-an-upgrade).
- Run the `axiom-engine` service in [docker-compose.yml](docker-compose.yml) with `read_only: true`, `cap_drop: [ALL]` and `security_opt: [no-new-privileges:true]`, with no writable mount. Document that Compose fixes container port `8080`, ignores `PORT` in `.env` and replaces `ports` via an override file, and list `jq` and `python3` in the prerequisites.
- The default of `MAX_MASTERED_TOPICS` is now `500` instead of `100`, so a learner can master every topic of the shipped curricula. The largest one has 130 topics. Set the variable to `100` to keep the old limit.

### Fixed

- With `HTTP_LISTENER=net-http`, the HTTP API no longer ends with `shutdown: context deadline exceeded` when all requests were answered but a client keeps its HTTP/2 connection open. To leave time to close it, shutdown now cuts off running requests 1.8 seconds before `SHUTDOWN_TIMEOUT` instead of one second. The default listener still does so one second before it. Set `SHUTDOWN_TIMEOUT` to at least `12s` if clients use HTTP/2 (see [configuration](docs/configuration.md)).
- A panic in a topic of a plan outside the model call, or in a link check, now fails only that plan with `internal_error` and writes one `panic.recovered` record. Before, it ended the process and every request in it.
- A panic in the event stream or in an MCP tool, over stdio or `mcp-http`, no longer ends the process. The stream ends with an `internal_error` event, or closes without a final event if the code that writes it panics. The tool returns `internal_error`. One `panic.recovered` record is written.
- `SIGHUP` with `GRAPH_RELOAD_ENABLED=false` now shuts the HTTP API, `mcp` and `mcp-http` down like `SIGTERM`: running requests finish, `server.shutdown_started` is logged and pending traces are sent. A `SIGHUP` during the shutdown is ignored. Before, the process ended at once. In `mcp` this holds while stdin stays open. A process started with `nohup` keeps ignoring the signal.
- A curriculum file in which an object repeats a key, for example two times `object`, is now refused with the tuple, the line and the key. Before, the last value won, the other prerequisite was lost, and `validate-graph` reported no error. Keys in another case, such as `Subject`, are refused too. The error text for an unknown key is now `tuple 41 at line 44 has an unknown key "extra"`.
- The items of a plan now follow the failed topics in the order of the request, each after its prerequisites in the order of its `prerequisite_chain`. Before, prerequisites that do not depend on each other came in the order of the model's reply, so the same request could give another order, and the order could differ from `prerequisite_chain`. Prerequisites came first before and still do.
- In verified mode and `mcp-http`, a valid access token whose scope claim is missing or empty now gets HTTP 403 `insufficient_scope` with the scope to request, as the guides say. Before, it got HTTP 401, which tells a client that the token is no good. A scope claim that is not a string or is malformed still gets 401. The settings now list what an access token must have, and the steps for a 401 start with its type, `at+jwt`. See [Access token requirements](docs/configuration.md#access-token-requirements).
- A key set without a key that the service can use, for example an empty one or one with keys for other algorithms only, is now reported: the service writes `auth.key_refresh_failed` with the class `key_set` and returns HTTP 503 with `Retry-After` until a refresh finds a usable key. Before, every token got HTTP 401 and nothing in the log named the reason. Such a set still ends the cached keys, so withdrawing the only key takes no longer than before. See [Verified access tokens](docs/deployment.md#verified-access-tokens).
- A client that keeps sending at or above `RATE_LIMIT_MAX` is no longer refused until it slows down. Requests that the limit for the client IP refuses do not count any more, so about `RATE_LIMIT_MAX` requests pass in every window. This applies to the HTTP API, with and without Redis, and to `axiom-server mcp-http`. See [Rate limiting](docs/api.md#rate-limiting).
- With Redis, a changed `RATE_LIMIT_WINDOW` applies from the next request. Before, an address could stay refused for the rest of the old window, for example for an hour after a change from `1h` to `1m`. Services with different windows on one Redis no longer share the budget of an address. See [HTTP Rate-Limit Storage](docs/operations.md#http-rate-limit-storage).
- The access record `mcp.access` of `axiom-server mcp-http` now has the status that `http_server_requests_total` counts when a request ends before an answer is written: 408 if the client left, 503 if the shutdown ended it. Before, it had `"status":0`.
- `axiom-server mcp-http` now tells a client that starts with the older `initialize` request which protocol revision it needs: the answer is the JSON-RPC error `-32022` with the supported revision in its text and data. Before, the client showed only `Mcp-Protocol-Version must appear once and match the request body`. The guide names the client settings that work. See [Remote endpoint](docs/mcp.md#remote-endpoint).
- `axiom-server validate-graph` now prints both relation types in `relations`, `0` for a type without tuples. Before, a file with only `depends_on` had no `is_a`, so a script that reads `relations.is_a` found nothing. The two plan streams in the API reference now show what the service sends: `subgraph_tuples` 3 instead of 8 and 4, `items_generated` 2 instead of 1 in both topic events, and in the first plan also the item for `Recursion`. The reference for `mastered_topics` now says that a list of only blank entries returns HTTP 400.
- `axiom-server help`, `-h` and `--help` now print a table of the commands `healthcheck`, `mcp`, `mcp-http` and `validate-graph` and exit with code 0. An unknown command prints the same table on stderr and exits with code 1. Before, the answer named only `healthcheck`, and without a token in the environment it was an error about the token. The table is printed before any setting is read.
- The startup record `server.started` of `axiom-server mcp` no longer has `port`, `auth`, `swagger_enabled`, `metrics_enabled`, `rate_limit_max`, `rate_limit_window`, `shutdown_drain_delay`, `cors_origins_count` and `trusted_proxies_count`. The command works over stdio and reads none of them, and `"auth":"disabled"` was a false alarm. The record of the HTTP API is the same.
- The published image now reports its release, for example `v0.5.0`, as the server version to MCP clients, the same text as the release archive. Before, it reported `dev`. The image build passes its `VERSION` argument to the compiler; a build without it reports what it did before. `VERSION` may contain only letters, digits and `. _ + / -`; the build stops on any other character.

## [0.4.0] - 2026-12-22

**Upgrade considerations:**

- **MCP tool errors:** MCP tool errors no longer have `structuredContent`. Read the same JSON from the text content.
- **MCP tool list:** `tools/list` has new descriptions and lists the accepted values of `vark_profile`. A contract test that compares the whole result needs the new list. No tool name or output schema changes. A `vark_profile` that is not accepted is still a `validation_error`, but its `details` have a new text.
- **Log filters:** `request.failed` is logged at `ERROR` only for HTTP 500, 502 and 504. To watch model calls, use the new record `planner.failed`.
- **Error texts:** A script that matches these texts needs the new ones:
  - Curriculum errors about one tuple name the line: `tuple 41 is a self loop` is now `tuple 41 at line 44 is a self loop`. `has an empty field` names the field, for example `has an empty relation`.
  - With `GRAPH_RELOAD_ENABLED=true`, a refused first `GRAPH_FILE` gives `initial GRAPH_FILE is not usable:` and the reason.
  - A wrong setting in verified mode no longer starts with `AXIOM_AUTH_MODE=verified: auth:`.

### Added

- Add `MCP_METRICS_ADDR`, which opens a second, plaintext listener for `GET /metrics` with `axiom-server mcp-http`. It is off by default and requires `METRICS_ENABLED=true`. The address must be an IP address with a port, not a wildcard, and must differ from `MCP_BIND_ADDR`. The listener has no authentication, so bind it to loopback or to a private address. With `METRICS_ENABLED=true` and no address, the command starts as before and logs `mcp.metrics_off`. See [Remote MCP metrics](docs/deployment.md#remote-mcp-metrics).
- Add example Prometheus alert rules in [examples/prometheus/axiom-engine.rules.yml](examples/prometheus/axiom-engine.rules.yml) covering target availability, HTTP 5xx share, model call failures, circuit breaker state, throttling, queue timeouts, calls outliving canceled requests, and curriculum reload failures for both the HTTP API and remote MCP jobs. Thresholds are starting points; see [Alert rules](docs/operations.md#alert-rules).
- Describe every parameter of the MCP tools in `tools/list`, say that topic names come from `list_topics`, and list the accepted values of `vark_profile`. No input that was valid before is refused.
- Write one `WARN` log record, `planner.failed`, for each dispatched model call that fails over HTTP or MCP. It records `outcome`, `request_id`, `topic`, `duration_ms`, and the provider `status`, Bedrock `exception` name, or fixed `reason` (`connection`, `credentials`, `token_limit`, or `unreadable_reply`), without logging any text from the provider. See [Circuit Breaker Trips](docs/operations.md#circuit-breaker-trips) and [Log format](docs/deployment.md#log-format).

### Changed

- Log `request.failed` at `ERROR` only for HTTP 500, 502 and 504, at `WARN` for HTTP 503, and at `INFO` below 500 (such as 408 canceled requests and 422 `curriculum_context_too_large`). Log filters or alerts matching `level=ERROR` on `request.failed` no longer receive 4xx or 503 records.
- Curriculum errors name the line on which the failing object starts and the empty field, for example `decode graph tuple 41 at line 44: invalid JSON syntax` and `tuple 41 at line 44 has an empty relation`. The tuple number still counts from zero. `axiom-server validate-graph` and startup print the same text. A refused reload logs no error text, so run `validate-graph` on the file. Before, an empty field was reported as `tuple 41 has an empty field`.

### Fixed

- Every MCP client can now read the reason of a failed tool call. The structured copy of the error did not match the output schema of the tool, so some clients, such as the 1.x TypeScript client, reported a schema error instead of, for example, `unknown topic: "Recusion"`. The structured copy is gone over stdio and `mcp-http`.
- An MCP tool error for wrong arguments now names the argument and what is wrong with it, for example `invalid tool arguments: required: missing properties: ["vark_profile"]`. The reason is cut after 300 characters. Before, `details` was always `invalid tool arguments`.
- With `axiom-server mcp-http`, a tool call that reaches `REQUEST_TIMEOUT` now returns the tool error `gateway_timeout`, and a call that shutdown cuts off returns the tool error `service_unavailable` with `server shutting down`. Before, the client could get an empty HTTP 200 response.
- `axiom-server mcp-http` no longer ends with `shutdown: context deadline exceeded` when all calls were answered but a client keeps its HTTP/2 connection open. To leave time to close it, shutdown now cuts off running tool calls 2.1 seconds before `SHUTDOWN_TIMEOUT` instead of one second, and every other request 1.8 seconds before it instead of 0.7.
- Accept about 8 KiB of request headers over HTTP/2 with `HTTP_LISTENER=net-http`. The limit was about 4 KiB, about half of the HTTP/1.1 limit, so a request with a larger valid access token received HTTP 431 or a closed connection. The HTTP/1.1 limit of this listener rises from about 8 to about 12 KiB. The configuration guide now states the limits.
- With `RESOURCE_LINK_CHECK=true`, slow link checks no longer discard a finished plan. They end 500 ms before `REQUEST_TIMEOUT`, and the plan is returned without the links that have no result by then. Before, the request ended with HTTP 504 or an MCP tool error, and a retry called the model again.
- With `RESOURCE_LINK_CHECK=true`, a name lookup ends with the `RESOURCE_LINK_TIMEOUT` of its link. Before, lookups that got no answer kept their places in the shared link checks for longer, and good links of other requests were dropped.
- Correct the security guide: `RESOURCE_LINK_CHECK=true` also makes `axiom-server mcp-http` send requests to resource links.
- Startup errors name the setting and the cause:
  - In verified mode, a wrong setting is named with its rule, for example `AXIOM_AUTH_ISSUER must be an https URL of at most 1024 visible ASCII characters, without credentials, query or fragment`.
  - A failed Redis check says why, for example `redis startup ping failed: authentication failed`. This applies to the HTTP API and `axiom-server mcp-http`.
  - With `GRAPH_RELOAD_ENABLED=true`, an invalid `GRAPH_FILE` is refused with the reason, as without reload.
- `axiom-server validate-graph ""` prints the usage line and exits with code 1. Before, it checked the built-in curriculum and reported success.

## [0.3.2] - 2026-12-22

**Upgrade considerations:**

- **Plans with several topics:** Upgrade if you send plans with three or more topics. In earlier versions such plans can stay refused with HTTP 503 after a short outage of the model provider, until a restart or until plans with one or two topics succeed.
- **HTTP 503 instead of 401:** In verified mode, the HTTP API and `axiom-server mcp-http` return HTTP 503 `service_unavailable` with `Retry-After` (1 to 30 seconds) while they have no unexpired key set, for example when the key set URL is down for more than ten minutes. Before, they returned HTTP 401. A client that asks for a new token after HTTP 401 should retry with the same token after 503.
- **HTTP 504 instead of 503:** A plan whose topics do not fit in `REQUEST_TIMEOUT` can now end with HTTP 504, which has no `Retry-After`, where it got HTTP 503 before. This concerns plans with more topics than `LLM_MAX_CONCURRENCY` and the first plans after an outage. Right after an outage, plans with two slow topics can also end with 504, although they could succeed before. A client that retries only after 503 should retry after 504 too.

### Fixed

- A repeated `Idempotency-Key` no longer generates a second plan because the in-memory replay store is full. Without `REDIS_URL`, newer requests with other keys could evict the reservation of a plan that was still running, so a retry ran the model again and returned a different plan. `IDEMPOTENCY_MAX_ENTRIES` now counts only stored responses. This affected all releases since 0.1.0.
- While requests arrive steadily, verified mode no longer refuses valid access tokens for up to 30 seconds when a single request for the key set fails. The server now renews the key set after half of its ten minutes, so it can try again before the keys expire. If no usable key set can be loaded, it returns HTTP 503 `service_unavailable` (`access token keys temporarily unavailable`) with `Retry-After` instead of HTTP 401, because the token was not checked. Each failed refresh writes one `auth.key_refresh_failed` record with the reason in `error_class`, at level `WARN` while cached keys are usable and `ERROR` when none are. See the [log format](docs/deployment.md#log-format). This applies to the HTTP API and `axiom-server mcp-http`, versions 0.2.0 to 0.3.1.
- A plan with three or more topics can succeed again when the model provider works after an outage. Since 0.1.0, three failed model calls could leave the circuit breaker half-open: every plan with three or more topics then canceled its own test calls and got HTTP 503 with `Retry-After: 1`, until a restart or smaller plans closed the breaker. A plan now sends its topics one at a time until the breaker is closed, so the first plan after an outage takes longer. If its topics do not fit in `REQUEST_TIMEOUT`, it ends with HTTP 504, and a later plan can succeed.
- A plan with more topics than `LLM_MAX_CONCURRENCY` no longer fails with HTTP 503 because its last topics waited longer than `LLM_QUEUE_TIMEOUT` behind the plan's own calls. This affected all releases since 0.1.0. The remaining topics now start as earlier ones finish. If they do not fit in `REQUEST_TIMEOUT`, the plan ends with HTTP 504. While such a plan runs, other plans can wait longer for a free call. The default limits do not lead to this case.

## [0.3.1] - 2026-12-22

**Upgrade considerations:**

- **Verified mode:** Upgrade promptly if you run `axiom-server mcp-http`, or the HTTP API in verified mode with `HTTP_LISTENER=net-http`. Versions 0.2.0 to 0.3.0 can refuse valid access tokens for up to 30 seconds. No setting needs to change.

### Fixed

- Ask Redis again at startup when an answer takes longer than 500 ms, until the check has used its 3 seconds, so a short pause of Redis or its host during a rollout no longer ends startup with `redis startup ping failed`. This applies to the HTTP API with `REDIS_URL` and to `axiom-server mcp-http`. A refused connection, an error reply and a Redis that is slow for the whole 3 seconds still end startup with exit code 1, and the Redis limits for requests do not change.

### Security

- Verified mode no longer refuses valid access tokens with HTTP 401 for up to 30 seconds after another request ended while the key set was being fetched. The shared key refresh now finishes or reaches its own time limit, and its keys serve later requests. This affected `axiom-server mcp-http` and the HTTP API with `HTTP_LISTENER=net-http` in versions 0.2.0 to 0.3.0. The default listener was not affected.

## [0.3.0] - 2026-12-22

**Upgrade considerations:**

- **Tool list changes:** `tools/list` over stdio and `mcp-http` now returns five tools, with `get_next_topics` new, and a `title` and `annotations` on every tool. A client or contract test that counts the tools or compares the whole result needs the new list. No existing tool name, input or output changes. A token with `graph:read` can also call `get_next_topics` and `POST /api/v1/topics/next`.
- **New metric series:** With `METRICS_ENABLED=true`, `/metrics` shows two series of `axiom_llm_tokens_total`, both from 0 at startup. No existing series changes.

### Added

- Add `POST /api/v1/topics/next`, which lists the topics a learner can study now: topics that are not mastered and whose direct prerequisites are all mastered. It calls no model and stores no learner data.
  - The body takes optional `mastered_topics` (at most `MAX_MASTERED_TOPICS`), `target_topics` (at most `MAX_FAILED_TOPICS`) and `limit` (1 to 100, default 20). The response has `topics` and `total`, the number of matches before `limit`.
  - An unknown topic returns HTTP 422 `validation_error`. A longer list or an invalid `limit` returns HTTP 400 `validation_error`.
  - Verified mode requires `graph:read`, and each request uses one tenant quota unit. See the [API reference](docs/api.md#post-apiv1topicsnext).
- Add the MCP tool `get_next_topics` over stdio and `mcp-http`, with the input and output of `POST /api/v1/topics/next`. On `mcp-http` it requires `graph:read`.
- Send a `title` and `annotations` for every MCP tool in `tools/list`. `list_topics`, `get_topic_path`, `get_cognitive_graph` and `get_next_topics` send `readOnlyHint` true and `openWorldHint` false. `generate_study_plan` sends `readOnlyHint` false, `destructiveHint` false and `openWorldHint` true, because it calls a model. Hints are information, not permissions.
- Add the Prometheus counter `axiom_llm_tokens_total{direction="input"|"output"}`, which counts the tokens that model providers report. It needs `METRICS_ENABLED=true`, not tracing. A call that times out, is canceled, fails or reports no usage adds nothing, so it is not a bill. See [Reported Token Use](docs/operations.md#reported-token-use).
- Reach Ollama or another model server on the Docker host from Docker Compose: `docker-compose.yml` now maps `host.docker.internal` to the host. The [deployment guide](docs/deployment.md#ollama-with-docker-compose) shows the settings, the listen address that Ollama needs with Docker Engine on Linux, the risk of a model server without authentication, and the timeouts to review. No default changes, and the service port stays on `127.0.0.1`.

## [0.2.1] - 2026-12-22

### Fixed

- List the required fields, the allowed `vark_profile` and `resource_type` values and the minimum of one entry in `failed_topics` in the OpenAPI schema, so generated clients treat every field the server always returns as present and offer only the accepted values. Regenerating a client can change fields from optional to required. The schema now also says that `telemetry` is accepted for compatibility and is not stored, logged or exported. The server behaves as before.
- Stop `/api/v1/topics`, `/api/v1/topics/{topic}/path` and `/api/v1/tutor/student/{student_id}/cognitive-graph` reads when the request is canceled. A read that shutdown cancels returns HTTP 503 `service_unavailable` (`server shutting down`, `Retry-After: 1`). A client cancellation ends as HTTP 408 `request_timeout` (`request canceled`), only with `HTTP_LISTENER=net-http`, because the default listener does not detect it.
- Stop reporting a canceled request as a Redis failure in the shared rate limiter and tenant quotas. A shutdown returns HTTP 503 `service_unavailable` (`server shutting down`, `Retry-After: 1`). A client cancellation returns HTTP 408 `request_timeout` (`request canceled`) over remote MCP and, with `HTTP_LISTENER=net-http`, over the HTTP API. Neither writes a `storage.failed` record. Redis failures are still recorded, and keep their response while the request is active.
- Report a request that the HTTP parser rejects, such as an oversized body (413) or an invalid trailer (400), with the same status in the response, the access log, the request metrics and the trace span when the IP limiter also refuses it, and omit `Retry-After`. Before, an HTTP 413 response could carry `Retry-After` and be recorded as 429 or 503. Charging of the IP budget does not change.
- Correct statements in the guides that did not match the service: `AWS_MAX_ATTEMPTS` and `AWS_RETRY_MODE` apply only to `aws-bedrock`, and the service configures no retries for other providers; the causes of HTTP 408, 502 and 503; the shutdown of `axiom-server mcp` and `axiom-server mcp-http`; and which settings these two commands use.

### Security

- Require the exact release tag in the image signature check of the deployment guide. The earlier `cosign verify` example there also accepted an image that was signed for another release. If you copied it, use the new expression.
- Publish the port on loopback in the `docker run` examples of the deployment guide. The earlier examples opened it on every interface, one of them with authentication disabled. If you started a container from them, publish the port as `127.0.0.1:8080:8080`.

## [0.2.0] - 2026-12-22

**Upgrade considerations:**

- **Trace content is off until a receiver is named:** Prompts, completions, topic names and input/output values are sent to no trace receiver unless `TRACING_CONTENT_DESTINATIONS` lists it. Earlier releases captured content whenever `LANGSMITH_TRACING=true` unless `TRACING_CAPTURE_CONTENT=false`, and sent it to every enabled exporter when `TRACING_CAPTURE_CONTENT=true`. To keep content in LangSmith only, set `TRACING_CONTENT_DESTINATIONS=langsmith`. See [Content Capture](docs/configuration.md#content-capture).
- **Redis-backed replicas move together:** Keyed plan replays now store only `items` and `_meta` in Redis, and 0.1.1 replays a stored body unchanged, so a retry served by 0.1.1 lacks `student_id` and `course_id`. Upgrade all replicas that share a Redis database together. Before rolling back, let the new records expire after `IDEMPOTENCY_TTL` or remove them. See [Replicas and shared storage](docs/deployment.md#replicas-and-shared-storage).

### Added

- Add `BAML_DIAGNOSTIC=1` to bundle `axiom-baml-check` in custom release archives and images for offline verification before startup.
- Add `BEDROCK_REQUIRE_EXPLICIT_REGION=true` to require a valid `AWS_REGION` at HTTP and MCP startup and use it for every Bedrock request.
- Reload a local curriculum on `SIGHUP` with `GRAPH_RELOAD_ENABLED=true`. In-flight HTTP and MCP calls finish on their pinned revision, and a failed replacement keeps the last valid curriculum serving.
- Add opt-in `AXIOM_AUTH_MODE=verified` for signed HTTP access tokens, route scopes, and JSON response replay isolated by issuer, tenant and caller.
- Add opt-in Redis quotas for verified tenants, shared across replicas and applied after the IP limit.
- Add an opt-in CycloneDX inventory for the pinned BAML native library in release archives and images.
- Add `TRACING_CONTENT_DESTINATIONS` (`langsmith`, `otlp` or `langsmith,otlp`) to name the enabled trace receivers allowed to receive prompt, completion and input/output content. Startup rejects unknown or repeated names, empty entries and receivers whose exporter is disabled. Each exporter now receives its own copy of every span, so content approved for one receiver is removed from the other's copy. Document seven-day receiver retention for approved content.
- Add the opt-in `axiom-server mcp-http` command, which serves the four MCP tools over TLS with verified tokens for its own resource audience (`MCP_PUBLIC_URL`), protected resource metadata, exact allowed origins, per-tool scopes, and the shared IP and tenant quotas. The ordinary HTTP server and `axiom-server mcp` open no remote listener and behave as before.

### Changed

- Send structure only by default from both trace exporters. An unset or empty list sends no content, `TRACING_CAPTURE_CONTENT=true` alone grants nothing, and `TRACING_CAPTURE_CONTENT=false` removes content from every receiver. Without an allowed receiver the service no longer builds prompts, completions, input/output JSON or topic names for spans, and no longer reads prompts or completions from the model call collector.
- Build and smoke-test the default amd64 image once in release dry runs with native inventories disabled.
- Update root, tooling, and GitHub Actions dependencies, including Fiber v3.8.0, `fasthttp` v1.83.0, the MCP Go SDK v1.9.1, `go-redis` v9.24.1, and OpenTelemetry v1.48.0.

### Fixed

- Report HTTP 429 `Retry-After` from the in-memory limiter as the first second at which a retry can be admitted, up to twice `RATE_LIMIT_WINDOW`.
- Return a `Retry-After` value in the shared Redis rate limiter that reflects the earliest whole second a retry can be admitted, combining the IP and tenant waits on tenant refusals while keeping `X-RateLimit-Reset` as the time left in the current window.
- Share eight outbound resource checks across concurrent plan requests. Check each sanitized URL once per request, include queue time in the link timeout, and count every removed occurrence in `_meta.resources_unreachable`.
- Smoke-test inventory-enabled release images with the expected native inventory file in dry runs and before publication.

### Security

- Update the Debian runtime image to ship `libc6` 2.41-12+deb13u6 and `libssl3t64` 3.5.10-1~deb13u1 on amd64 and arm64 to resolve the reported glibc and OpenSSL vulnerabilities.
- Build the service and development tools with Go 1.27.5 and update `golang.org/x/net` to v0.65.0 in both modules to resolve GO-2026-7037, GO-2026-7038, GO-2026-7039, GO-2026-7049, GO-2026-7051, and GO-2026-7052.
- Update the runtime image to Debian's `libzstd1` 1.5.7+dfsg-1+deb13u1 on amd64 and arm64 to fix CVE-2026-124851.

## [0.1.1] - 2026-11-24

**Upgrade considerations:**

- **Startup graph limits:** `GRAPH_FILE` inputs exceeding 8 MiB (8,388,608 bytes), 50,000 input tuples (including duplicates), or 20,000 distinct concepts that were previously accepted now fail startup and `validate-graph`.
- **Prompt-budget rejection:** Adaptive plan requests exceeding the default curriculum prompt budget (`LLM_MAX_CONTEXT_EDGES=256`, `LLM_MAX_PREREQUISITES=12`, `LLM_MAX_TOPIC_INPUT_BYTES=16384` or `4480` for Ollama at 4,096 context tokens, `LLM_MAX_REQUEST_INPUT_BYTES=131072`) are rejected before dispatch with HTTP 422 `curriculum_context_too_large` (before SSE streaming begins) or the matching MCP tool error. In `examples/graphs/computer-science.json`, 17 of 130 single-topic requests without mastered topics exceed the 12-prerequisite default. Validate custom graphs and configure prompt-budget or `LLM_OLLAMA_CONTEXT_TOKENS` settings before upgrading.

### Added

- Add an in-process stateless MCP Streamable HTTP handler for the July 2026 protocol.
- Add a standalone `internal/auth` package (`auth.Verifier`) verifying `at+jwt` (`application/at+jwt`) signed access tokens (`RS256` and `ES256`) against a configured HTTPS issuer, resource audience, JWKS refresh cache, and tenant, caller, and scope claim mapping. The package is not wired into the deployed transports yet; the HTTP listener continues using shared-secret token authentication (`AXIOM_INTERNAL_TOKEN`) and the MCP server continues running over stdio.
- Add a `plan.queue.wait` trace span for topic requests that encounter an occupied reasoning permit.
- Expose `axiom_llm_inflight_after_cancel` for planner calls that still occupy a local slot after cancellation or a deadline.
- Expose the unlabeled HTTP counter `axiom_plan_prompt_budget_rejections_total` for adaptive plan requests rejected before dispatch for exceeding the curriculum prompt budget.
- Add the opt-in `HTTP_LISTENER=net-http` setting so HTTP/1 disconnects and HTTP/2 stream resets cancel queued or running reasoning. HTTP/1 cancellation also works with pipelined requests waiting on Linux and macOS. A client that closes only its write side may still read a 408 response. Release canceled idempotency reservations while storage is available.

### Changed

- Reject adaptive plans that exceed the curriculum prompt budget before dispatch. Both HTTP routes return 422 `curriculum_context_too_large`, and MCP returns the same error code in a tool error. If the request deadline expires during `POST /api/v1/adaptive-plan/stream` preparation before streaming begins, the route returns HTTP 504 `gateway_timeout` as JSON. Ollama uses a smaller default input budget for a 4,096-token context.
- Limit curriculum JSON at startup and in `validate-graph` to 8 MiB, 50,000 input tuples including duplicates, and 20,000 distinct concepts. Prerequisite traversal supports full chains within those limits using an explicit stack.
- Redraw the request path, package and seed graph diagrams on a compact grid with right-angle connectors, opaque light and dark backgrounds and paced motion that is static under reduced motion. The package diagram shows a layered view without redundant arrows, the seed graph uses evenly spaced circles grouped by connected component, and the pages show the images at their natural width.
- Make `make diagrams-check` stricter: placement files reject unknown fields, geometry, text fit and contrast are checked, stale output fails, and the diagrams must match the registered routes, package imports and seed curriculum in both directions. Application behavior is unchanged.
- Update root, tooling, and GitHub Actions dependencies (including Fiber v3.7.0, `fasthttp` v1.79.0, `actions/setup-go` v7.1.0, and `actions/dependency-review-action` v5.0.1), align operational documentation with runtime panic recovery, permit retention, shared Redis storage, and HTTP/MCP resource-link checks, expand provider-error, cancellation, and real-socket conformance coverage alongside listener JSON latency benchmarks, and stabilize resource-link and shared Redis budget test fixtures.

### Fixed

- Allow `PRESERVE_DISPLAY_JOINS=true` to keep contextual Persian, Indic and emoji joins and truncate titles and explanations at grapheme boundaries in HTTP and MCP responses.
- Skip provider dispatch when the call context has already ended, including during adapter setup. Treat malformed completion envelopes and Anthropic responses without text as invalid output so they leave the circuit breaker state unchanged.

### Security

- Ship `axiom-server-launch` in release archives with both native BAML loggers off and native trace sinks disabled. The launcher accepts `off`, `error`, `warn`, and `warning` as `BAML_LOG` input. Verbose and invalid levels fail before startup.
- Disable native trace export for planner calls so provider diagnostics stay out of exported traces.
- Omit recovered panic values and stacks from recovery logs and exported traces. Keep request correlation for late HTTP planner panics and MCP tool calls with tracing disabled. Contain panics in trace shutdown and exporter diagnostics.
- Build the service and development tools with Go 1.27.4 to resolve GO-2026-6859 in the standard library.
- Update the Debian runtime image to ship libc6 2.41-12+deb13u5 on amd64 and arm64.

## [0.1.0] - 2026-11-09

### Added

- Accept an optional previous internal token (`AXIOM_INTERNAL_TOKEN_PREVIOUS`) on `/api/v1` routes during rotation; requests that use it are logged as `auth.previous_token_used` (WARN, at most once per minute per process) and counted in `axiom_auth_previous_token_total` when metrics are enabled.
- Make Swagger UI and OpenAPI specification routes optional via `SWAGGER_ENABLED` (default `true`), returning HTTP 404 when disabled and enforcing a dedicated Content-Security-Policy header when enabled; the policy also sets `base-uri 'none'` and `form-action 'self'`.
- Bound concurrent Bedrock calls across requests with a process-wide limit (`LLM_MAX_CONCURRENCY`, default 16); a topic that waits longer than `LLM_QUEUE_TIMEOUT` (default `min(2s, LLM_TIMEOUT/2)`) returns HTTP 503 `service_unavailable` with `Retry-After: 1`.
- Liveness (`/livez`) and readiness (`/readyz`) probe endpoints with backwards-compatible `/health` liveness alias, readiness that reports draining with HTTP 503 on shutdown, configurable `SHUTDOWN_DRAIN_DELAY`, and `/livez` binary container healthcheck.
- Prometheus metrics exposition at `/metrics` controlled by `METRICS_ENABLED`, tracking route-template HTTP request counts and latency distributions, LLM call outcomes, duration, in-flight executions, queue wait times, circuit breaker state, dropped items, and Go and process runtime series.
- Upstream response classification mapping malformed 2xx responses and truncated model outputs to HTTP 502 `bad_gateway`.
- BAML v0.226.3 client generation with pinned CFFI native libraries for `linux/amd64`, `linux/arm64`, `darwin/amd64`, and `darwin/arm64`.
- Host native library verification target `make native-baml` with SHA256 checksum validation and cached asset verification.
- Fiber v3 HTTP application with structured JSON logging (`http.access`), request ID tracing, panic recovery (`panic.recovered`), and helmet security headers.
- Constant-time internal token authentication via `X-Internal-Token` or `Authorization: Bearer <token>` for `/api/v1` routes with case-insensitive scheme matching.
- Topic validation against curriculum graph taxonomy, bounding maximum unique topics via `MAX_FAILED_TOPICS`, student ID validation regex, and VARK style validation.
- In-memory knowledge graph loaded from embedded `seed.json` with fallback support for an external `GRAPH_FILE`.
- Circuit breaker protection and bounded timeouts for Bedrock LLM reasoning calls, excluding `context.Canceled` sibling calls from tripping or resetting breaker state.
- Graph-derived prerequisite chain enforcement and stable prerequisite ranking for adaptive plan items.
- Server transport deadlines: `ReadTimeout` (10s), `IdleTimeout` (1m), and `WriteTimeout` (`REQUEST_TIMEOUT + 10s`).
- Swagger 2.0 interactive documentation at `/swagger/index.html` with thread-safe specification delivery at `/swagger/doc.json`.
- Browser end-to-end test suite using Rod and headless Chrome/Chromium (`make test-e2e`).
- Multi-stage Docker build producing a non-root runtime container on `distroless/cc-debian13:nonroot` with built-in CLI health probe (`axiom-server healthcheck`).
- CI workflows for linting, race-enabled tests, generated code verification, vulnerability scanning, container smoke testing, and browser end-to-end tests.
- Workflows for CodeQL security scanning, pull request dependency reviews, Conventional Commit PR title validation, SLSA build provenance attestation, and multi-architecture container releases to GitHub Container Registry.
- Repository configuration including Dependabot, issue templates, pull request template, CODEOWNERS, and MIT license.
- Validate workflow files with actionlint, including ShellCheck on `run:` steps, as part of the lint gate; `make lint` now requires `shellcheck` on PATH.
- Exercise runtime container image behavior, privacy, throttling, and shutdown through a local Bedrock fixture; a negative check confirms that a root-user image and an unclean stop are rejected.
- Check Go version consistency across both modules, the builder image and documentation with `make toolchain-check`, enforced by CI.
- Detect goroutine leaks in service, server and Bedrock adapter tests, and use fake time for service deadline and ordering tests.
- Public OpenSSF Scorecard results, a README badge, and SARIF uploaded under category 'scorecard' by a weekly and main-push workflow.
- Emit structured JSON records on standard output for startup configuration (`server.started`) and listener binding (`server.listening`) without secrets, and log configuration validation and startup failures as `server.failed` JSON records.
- Report the static AWS region source (`aws_region_source`) in `server.started` and emit an `llm.region.unresolved` warning at startup when no static region is configured.
- Operations runbook (`docs/operations.md`) covering circuit breaker trips, Bedrock throttling, queue saturation, credential and region resolution, native library failures, cost controls, and production metrics.
- Authenticated curriculum topic listing (`GET /api/v1/topics`) and prerequisite path inspection (`GET /api/v1/topics/{topic}/path`) endpoints providing canonical substring filtering, direct prerequisite and dependent sets, and study-ordered prerequisite chains without model provider calls.
- Attach native release archives for Linux and macOS, signed checksums, and SLSA build provenance to published releases, with build and smoke verification coverage in dry-run mode.
- Accept optional learner history on adaptive plan (`mastered_topics`) and cognitive graph (`mastered`) requests to omit mastered prerequisites from study recommendations and distinguish unassessed concepts, bounded by `MAX_MASTERED_TOPICS` (default 100).
- Optional outbound resource link checking controlled by `RESOURCE_LINK_CHECK` (default `false`) and `RESOURCE_LINK_TIMEOUT` (default `3s`), removing unreachable or non-2xx links with HEAD/GET fallback, enforcing socket-level SSRF dial protections, reporting `_meta.resources_unreachable`, and tracking results via `axiom_resource_links_checked_total` metrics.
- Replay successful adaptive study plan responses for repeated requests with an optional `Idempotency-Key` header, scoped by credential and backed by a bounded in-memory store configured by `IDEMPOTENCY_TTL` (default `24h`) and `IDEMPOTENCY_MAX_ENTRIES` (default `10000`), returning HTTP 409 `idempotency_key_in_progress` for concurrent requests and HTTP 422 `idempotency_key_mismatch` on payload differences.
- Share IP sliding-window rate limit budgets and adaptive plan idempotency records across replicas when `REDIS_URL` is configured, failing closed with HTTP 503 `service_unavailable` and `Retry-After: 1` on storage failures.
- Stream adaptive study plan progress and final plan or error payloads via Server-Sent Events on `POST /api/v1/adaptive-plan/stream`, detecting client disconnects with 2-second keepalive pings to cancel downstream topic reasoning and observe disconnects in access logs.
- Model Context Protocol (MCP) stdio server command (`axiom-server mcp`) exposing curriculum and study-plan tools (`generate_study_plan`, `get_cognitive_graph`, `list_topics`, `get_topic_path`) over JSON-RPC with structured tool responses, stderr logging, and caller trust boundary.
- Curriculum validation subcommand (`axiom-server validate-graph <file>`) reporting concept counts, relation counts, roots, and longest prerequisite chains without credentials or server startup, alongside an optional 130-concept computer science curriculum (`examples/graphs/computer-science.json`).
- Select the planner model provider (`LLM_PROVIDER`, defaulting to `aws-bedrock`) and model (`LLM_MODEL`) at startup with support for `aws-bedrock`, `openai`, `anthropic`, `google-ai`, `ollama`, and `openai-generic`, using a dynamic BAML client registry, provider API keys (`OPENAI_API_KEY`, `ANTHROPIC_API_KEY`, `GOOGLE_API_KEY`, `LLM_API_KEY`), and custom endpoints via `LLM_BASE_URL`; rename the circuit breaker to `llm`, log `llm_provider` and `llm_model` in `server.started`, and bypass AWS retry settings and region inspection for non-Bedrock providers.
- OpenTelemetry distributed tracing exported over OTLP/HTTP protobuf (`TRACING_ENABLED=true`, defaulting to `http://localhost:4318`), creating route-template server spans with W3C trace context propagation (active only when an exporter is configured), unknown method normalization (`HTTP` span name and `_OTHER` method), GenAI semantic conventions (`aws.bedrock`, `gcp.gemini`, `openai`, `anthropic`), structured log correlation (`trace_id` and `span_id`), rate-limited export error reporting (`tracing.export_failed` at WARN, at most once per minute), and child spans for validation, subgraph extraction, per-topic fan-out, model calls, and output validation, flushed after listener shutdown within the remaining post-drain shutdown deadline.
- LangSmith trace export over OTLP/HTTP protobuf (`LANGSMITH_TRACING=true`) with API key authentication (`LANGSMITH_API_KEY`), optional project tagging (`LANGSMITH_PROJECT`), filtering to model-bearing traces, re-rooting of remote caller parents, independent grouping per local request, bounded buffering (2048 total spans, 256 per group, 128 queued groups) with dropped span tracking via `axiom_langsmith_dropped_spans_total{reason}`, lower-case run kinds (`chain`, `llm`), and content capture (`TRACING_CAPTURE_CONTENT`, default true when LangSmith is enabled) recording rendered prompts, raw completions, and privacy-filtered plan input and output capped at 32 KiB.

### Changed

- **Breaking:** Authenticate `/api/v1` requests before rate limiting: requests with a missing or invalid token receive HTTP 401 without consuming quota and without `X-RateLimit-*` headers, and the service no longer throttles them. IPv6 clients in the same `/64` now share one bucket, and IPv4-mapped IPv6 addresses share their IPv4 bucket.
- **Breaking:** Require every requested topic to retain a study item after validation; return HTTP 502 `bad_gateway` with details `model returned no usable item` instead of HTTP 200 with an empty item list when model output lacks a usable item for a requested topic. Unparseable model output also reports `model returned no usable item` (previously `upstream reasoning failed`).
- **Breaking:** `SHUTDOWN_TIMEOUT` defaults to `max(REQUEST_TIMEOUT + 5s, 11s)` (25s with the default request timeout) instead of 10s, and values below 11s, including an explicit `10s`, now fail startup. In-flight requests are cancelled 1 second before the deadline and answered with HTTP 503 `service_unavailable` (`Retry-After: 1`, details `server shutting down`) instead of a dropped connection. A second `SIGINT` or `SIGTERM` during shutdown stops the process immediately, and Docker Compose now waits 30 seconds before killing the container.
- **Breaking:** Remove `StudentID` and `CourseID` from `service.TopicRequest`, generated BAML function signatures, and generated output types, preventing learner identifiers from being transmitted upstream to Bedrock; upstream responses omitting identifiers parse cleanly without schema validation failures, while HTTP request validation and response correlation of learner identifiers remain unchanged.
- **Breaking:** Require `AXIOM_INTERNAL_TOKEN` at startup unless `AXIOM_AUTH_DISABLED=true` is explicitly configured, and bind the Docker Compose published HTTP port to loopback (`127.0.0.1:8080:8080`).
- **Breaking:** Reject short, whitespace-containing, control-containing, and non-ASCII internal tokens at startup; `AXIOM_INTERNAL_TOKEN` must be at least 32 visible ASCII characters (`0x21`–`0x7E`) without surrounding or embedded whitespace.
- **Breaking:** Enforce strict JSON decoding for `POST /api/v1/adaptive-plan`; require media type `application/json` (returning HTTP 415 `unsupported_media_type` otherwise) and reject unknown fields, duplicate keys, case-mismatched keys, null array elements, non-object payloads, and trailing data with HTTP 400 `invalid_request_body`.
- Gate release publication on verification, support safe dry-run execution, and build and smoke-test each runtime platform natively before pushing, merging, attesting and signing the index.
- Advertise `Retry-After` on every HTTP 503: 15 seconds for an open circuit, 1 second while the half-open circuit's probe slots are taken, and 5 seconds for upstream throttling, which moves from HTTP 502 to HTTP 503 with details `upstream throttled`.
- Migrated HTTP server framework to Fiber v3 with validated configuration and standardized JSON error envelope containing `error` and `details`.
- Replaced wildcard CORS default (`*`) with disabled CORS unless origins are explicitly configured in `CORS_ALLOWED_ORIGINS`.
- Mapped reasoning pipeline failures to HTTP 502 (`bad_gateway`), 503 (`service_unavailable`), and 504 (`gateway_timeout`), and unknown topics to HTTP 422 (`validation_error`).
- Scoped sliding-window rate limiting exclusively to `/api/v1` routes, ensuring `/health` and `/swagger/*` are unthrottled and do not consume rate limit tokens.
- Suppressed verbose BAML prompt logs in the runtime container and Make by defaulting `BAML_LOG=off`, emitting bounded failure logs (`error_class`, `request_id`, topic capped at 128 characters) and logging warning records when hallucinated items are dropped.
- Added configuration environment variables: `REQUEST_TIMEOUT`, `LLM_TIMEOUT`, `SHUTDOWN_TIMEOUT`, `RATE_LIMIT_MAX`, `RATE_LIMIT_WINDOW`, `MAX_FAILED_TOPICS`, `GRAPH_FILE`, `LOG_LEVEL`, and `TRUSTED_PROXIES`.
- Replaced unbounded fan-out with deterministic pipeline execution, deduplication, and graph-ordered topic planning.
- Enforced 64 KiB request body limit returning HTTP 413 (`payload_too_large`).
- Pinned development and compilation toolchain to versions specified in the [development guide](docs/development.md#pinned-tool-versions).
- Updated `make lint` to vet both standard and e2e build tags before running `golangci-lint`.
- Surface BAML releases in a separate Dependabot group and apply a three-day default cooldown to version updates.
- Pin developer tool dependency graphs and checksums in a dedicated module, have Dependabot update it, and scan the tools for vulnerabilities daily.
- CI reuses main runtime-image layers through a GHA buildx cache while PRs only read that cache.
- **Breaking:** Enforce addressable node name constraints during knowledge graph loading; subject and object node names must be at most 128 Unicode runes and cannot contain commas, Unicode control characters (`Cc`), format characters (`Cf`), or the Unicode replacement character U+FFFD (including invalid UTF-8 sequences replaced during JSON decoding). Previously accepted `GRAPH_FILE` inputs containing these names fail startup validation and must be corrected before startup.
- Browser CI requires preinstalled Chrome and retains screenshots and HTML from failing browser tests.
- **Breaking:** Define cognitive graph query semantics for `GET /api/v1/tutor/student/:student_id/cognitive-graph`: merge repeated `topics` query parameters with comma-separated values into a single union, enforce canonical deduplication and `MAX_FAILED_TOPICS` limits across all values, reject repeated `target_topic` parameters with HTTP 400 `validation_error` (`target_topic must not be repeated`), and require a known non-empty `target_topic` to belong to the resolved `topics` set (`target_topic must be one of topics`, returning HTTP 400). Existing single-value requests specifying a target from `topics` continue to work unchanged.
- Link the private vulnerability reporting form from the security policy.
- Documentation diagrams are self-contained animated vectors in both themes, below 80 KB per SVG, with outlined text, reduced-motion support and deterministic generation checked in CI.

### Removed

- Removed shell test scripts and ad-hoc test payload files.
- Removed obsolete deployment configuration files.
- Removed obsolete documentation from `docs/reference/`.

### Fixed

- Replace invalid or oversized client `X-Request-ID` headers with a generated 43-character request ID before response and log emission, accepting only identifiers matching `^[A-Za-z0-9._:-]{1,128}$`.
- Reject cyclic `depends_on` and `is_a` prerequisite graphs during startup with a deterministic cycle path.
- Remove nested BAML retries to bound Bedrock throttle calls to the SDK attempt count and avoid retrying non-retryable upstream rejection.
- Resolve topic inputs across case, whitespace, and Unicode composition variants, returning stored graph node names consistently.
- Exclude invalid upstream output and rejected requests from circuit breaker health counts so non-availability failures do not trip the circuit for unrelated topics.
- Enforce the LLM timeout autonomously in the reasoning service when downstream calls block, returning HTTP 504 `gateway_timeout` while holding concurrency capacity until the call completes.
- Drop generated study items outside the requested topic prerequisite closure during graph validation and report the discarded count in pipeline metadata.
- Restore default signal behavior synchronously on the first termination signal before canceling the serving context, re-deliver queued signals so back-to-back `SIGTERM` and `SIGINT` terminate the process immediately, and emit `server.shutdown_started` with the signal and unit-bearing shutdown timeout.
- Return the standard JSON error envelope and a request ID for unimplemented HTTP methods, with correlated access logs and unmatched HTTP metrics.
- Quote and bound echoed topic values in unknown-topic and `target_topic` validation errors using Go string escaping (`strconv.Quote`), escaping non-printable characters and invalid bytes while preserving printable Unicode, capping echoed values to 128 runes with an ellipsis (`…`), and summarizing lists of unknown topics after ten items with ` (+N more)`.
- Document all returned HTTP status codes (including HTTP 408 and 431 across all endpoints, HTTP 400 and 413 on probes, HTTP 413 on the cognitive graph, and HTTP 500 on API routes), response headers (`X-Request-ID`, `Retry-After`, and `X-RateLimit-*`), and integer millisecond latency fields in Swagger documentation.
- Resolve Cherokee names consistently across letter case and repeated canonicalization.
- Recover a planner panic as HTTP 500 `internal_error` with a `planner.panic` log record instead of stopping the process; the panic does not count against the circuit breaker.

### Security

- Enforced constant-time token comparison using SHA-256 digests on all `/api/v1` routes unless `AXIOM_AUTH_DISABLED=true`.
- Restricted `X-Forwarded-For` evaluation to explicitly allowed IP addresses and CIDRs to prevent client IP spoofing.
- Validated all incoming topics against the curriculum graph to prevent prompt injection and unauthorized topic processing.
- Excluded canceled sibling errgroup calls from circuit breaker failure and success counters, ensuring multi-topic outages trip the breaker as expected.
- Pinned all GitHub Actions to verified immutable commit hashes.
- Executed container runtime as non-root user `65532:65532` on `distroless/cc-debian13:nonroot` with read-only root compatibility.
- Enforce an output policy on model-generated resources and text: accept only absolute HTTP(S) URLs with an IP or ASCII DNS host and no userinfo, return them re-encoded and at most 2048 characters long, collapse whitespace and remove other control and format characters in text, bound explanations to 1000 and titles to 200 characters, and restrict resource types to the learner's VARK profile with at most 3 resources per item.
- Move the runtime container base image to distroless Debian 13 pinned by digest to remediate fixable OpenSSL advisories in the Debian 12 runtime.
- Scan Go dependencies and the runtime container image daily and on manual dispatch, uploading SARIF reports to GitHub Security.
- Update `golang.org/x/net` to v0.62.0 in the root and tools modules to remediate GO-2026-6860 and GO-2026-6866.
- Update BAML to v0.226.3, whose native runtime rejects the distrusted eMudhra intermediate certificates in TLS verification, including AWS credential discovery.
- **Breaking:** Reject invalid or explicitly empty `BAML_LOG` settings at startup to prevent native logging from silently falling back to INFO and exposing prompt text.
- Send the standard security headers (`X-Content-Type-Options`, `X-Frame-Options`, `Referrer-Policy` and the cross-origin policies) on HTTP 501 responses for unimplemented methods, matching every other response.
- Require `golang.org/x/crypto v0.58.1-0.20261009181718-2f1f834330b2`, removing the module-version finding for GO-2026-5932; the affected OpenPGP package is not imported by the service.
- Pin the distroless runtime base to a digest that ships zlib1g 1:1.3.dfsg+really1.3.1-1+deb13u1, fixing CVE-2026-76844, CVE-2026-85091 and CVE-2026-27171.

[Unreleased]: https://github.com/Victoroide/axiom-engine/compare/v0.18.3...HEAD
[0.18.3]: https://github.com/Victoroide/axiom-engine/compare/v0.18.2...v0.18.3
[0.18.2]: https://github.com/Victoroide/axiom-engine/compare/v0.18.1...v0.18.2
[0.18.1]: https://github.com/Victoroide/axiom-engine/compare/v0.18.0...v0.18.1
[0.18.0]: https://github.com/Victoroide/axiom-engine/compare/v0.17.1...v0.18.0
[0.17.1]: https://github.com/Victoroide/axiom-engine/compare/v0.17.0...v0.17.1
[0.17.0]: https://github.com/Victoroide/axiom-engine/compare/v0.16.1...v0.17.0
[0.16.1]: https://github.com/Victoroide/axiom-engine/compare/v0.16.0...v0.16.1
[0.16.0]: https://github.com/Victoroide/axiom-engine/compare/v0.15.1...v0.16.0
[0.15.1]: https://github.com/Victoroide/axiom-engine/compare/v0.15.0...v0.15.1
[0.15.0]: https://github.com/Victoroide/axiom-engine/compare/v0.14.0...v0.15.0
[0.14.0]: https://github.com/Victoroide/axiom-engine/compare/v0.13.1...v0.14.0
[0.13.1]: https://github.com/Victoroide/axiom-engine/compare/v0.13.0...v0.13.1
[0.13.0]: https://github.com/Victoroide/axiom-engine/compare/v0.12.2...v0.13.0
[0.12.2]: https://github.com/Victoroide/axiom-engine/compare/v0.12.1...v0.12.2
[0.12.1]: https://github.com/Victoroide/axiom-engine/compare/v0.12.0...v0.12.1
[0.12.0]: https://github.com/Victoroide/axiom-engine/compare/v0.11.0...v0.12.0
[0.11.0]: https://github.com/Victoroide/axiom-engine/compare/v0.10.0...v0.11.0
[0.10.0]: https://github.com/Victoroide/axiom-engine/compare/v0.9.2...v0.10.0
[0.9.2]: https://github.com/Victoroide/axiom-engine/compare/v0.9.1...v0.9.2
[0.9.1]: https://github.com/Victoroide/axiom-engine/compare/v0.9.0...v0.9.1
[0.9.0]: https://github.com/Victoroide/axiom-engine/compare/v0.8.0...v0.9.0
[0.8.0]: https://github.com/Victoroide/axiom-engine/compare/v0.7.1...v0.8.0
[0.7.1]: https://github.com/Victoroide/axiom-engine/compare/v0.7.0...v0.7.1
[0.7.0]: https://github.com/Victoroide/axiom-engine/compare/v0.6.0...v0.7.0
[0.6.0]: https://github.com/Victoroide/axiom-engine/compare/v0.5.0...v0.6.0
[0.5.0]: https://github.com/Victoroide/axiom-engine/compare/v0.4.0...v0.5.0
[0.4.0]: https://github.com/Victoroide/axiom-engine/compare/v0.3.2...v0.4.0
[0.3.2]: https://github.com/Victoroide/axiom-engine/compare/v0.3.1...v0.3.2
[0.3.1]: https://github.com/Victoroide/axiom-engine/compare/v0.3.0...v0.3.1
[0.3.0]: https://github.com/Victoroide/axiom-engine/compare/v0.2.1...v0.3.0
[0.2.1]: https://github.com/Victoroide/axiom-engine/compare/v0.2.0...v0.2.1
[0.2.0]: https://github.com/Victoroide/axiom-engine/compare/v0.1.1...v0.2.0
[0.1.1]: https://github.com/Victoroide/axiom-engine/compare/v0.1.0...v0.1.1
[0.1.0]: https://github.com/Victoroide/axiom-engine/releases/tag/v0.1.0
