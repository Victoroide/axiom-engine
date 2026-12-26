# AxiomEngine

[![CI](https://github.com/Victoroide/axiom-engine/actions/workflows/ci.yml/badge.svg)](https://github.com/Victoroide/axiom-engine/actions/workflows/ci.yml)
[![CodeQL](https://github.com/Victoroide/axiom-engine/actions/workflows/codeql.yml/badge.svg)](https://github.com/Victoroide/axiom-engine/actions/workflows/codeql.yml)
[![OpenSSF Scorecard](https://api.scorecard.dev/projects/github.com/Victoroide/axiom-engine/badge)](https://scorecard.dev/viewer/?uri=github.com/Victoroide/axiom-engine)
[![Go Version](https://img.shields.io/badge/go-1.27.5-blue.svg)](https://golang.org)
[![Go Reference](https://pkg.go.dev/badge/github.com/Victoroide/axiom-engine.svg)](https://pkg.go.dev/github.com/Victoroide/axiom-engine)
[![Latest Release](https://img.shields.io/github/v/release/Victoroide/axiom-engine)](https://github.com/Victoroide/axiom-engine/releases)
[![License: MIT](https://img.shields.io/badge/license-MIT-green.svg)](LICENSE)

AxiomEngine is a Go microservice that generates personalized, prerequisite-ordered adaptive study plans from student assessment deficits. It combines an in-memory curriculum knowledge graph with model inference through a generated BAML client.

The model provider is configurable: Amazon Bedrock by default, or OpenAI, Anthropic, Google AI, Ollama or a generic OpenAI-compatible endpoint.

The service exposes HTTP endpoints for study plan generation, real-time Server-Sent Events (SSE) streaming, cognitive shadow graph visualization, curriculum topic queries and health probes. It also runs as a Model Context Protocol (MCP) server with reasoning and curriculum tools: `axiom-server mcp` serves local clients over standard input and output, and `axiom-server mcp-http` serves authenticated remote callers.

Where to start:

- [Try it without a model account](#without-a-model-account)
- [Run it for a class](docs/deployment.md#for-a-class)
- [Connect an assistant](docs/mcp.md#client-configuration)
- [Upgrade](docs/deployment.md#upgrade)

## Features

- **Knowledge-graph reasoning**: prerequisite chains (depth-first search) and local subgraphs (breadth-first search) over an immutable in-memory graph.
- **Configurable model providers**: `aws-bedrock` (default), `openai`, `anthropic`, `google-ai`, `ollama` or `openai-generic`, called through BAML. See [model provider settings](docs/configuration.md#model-provider-settings).
- **Links in the form a learner prefers**: optionally videos, audio, texts or exercises.
- **Bounded fan-out**: parallel per-topic model calls, bounded per request and by a process-wide concurrency limit, behind a circuit breaker.
- **Plan streaming**: concept progress and the completed plan over SSE. A failed write to the client cancels the request.
- **Idempotent plans**: a repeated request with the same `Idempotency-Key` header replays the stored response without repeating model inference.
- **Shared Redis storage**: with `REDIS_URL`, replicas share sliding-window rate limit budgets and plan idempotency records.
- **Curriculum queries**: topic lists, prerequisite chains, the topics to study next, a study order and the topic to check first after a failure, without model provider calls.
- **Mastery filtering**: concepts a learner has mastered are left out of the recommendations, and the prerequisite chains stay complete.
- **Cognitive shadow graphs**: graph neighborhoods that classify each concept as failed, learning, mastered or unassessed.
- **MCP**: reasoning and curriculum tools over stdio and, for authenticated remote callers, over TLS.
- **Distributed tracing**: OpenTelemetry traces over OTLP/HTTP to generic collectors or LangSmith, with correlated span hierarchies. Prompt and completion content goes only to receivers named in `TRACING_CONTENT_DESTINATIONS`.
- **Hallucination validation**: concepts that are not in the graph, or that lie outside the requested topics and their prerequisites, are dropped before priorities are assigned.
- **HTTP token authentication**: a shared token with rotation support, or signed access tokens with route scopes and caller-isolated replay.
- **Approved explanations and links**: the curriculum can have a text and learning resources that you approve for a topic. Plans, study orders and next topics then give these instead of those of the model.
- **Resource link validation**: with `RESOURCE_LINK_CHECK=true`, outbound `HEAD` and `GET` checks with SSRF protections drop unreachable links.

## Request Path

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="docs/assets/diagrams/request-path-dark.svg">
  <img src="docs/assets/diagrams/request-path-light.svg" alt="HTTP clients pass through Fiber middleware and the protected API to JSON or SSE plan handlers. JSON supports Idempotency-Key replay in memory or Redis. MCP over stdio calls the same ReasoningService implementation directly. The service validates input, extracts graph context, generates topics with concurrency and circuit-breaker limits, then merges and validates output. The graph uses an embedded seed or GRAPH_FILE. The BAML registry selects Amazon Bedrock by default, or OpenAI, Anthropic, Google, Ollama or an OpenAI-compatible provider. Public probes and optional Swagger and metrics bypass API authentication. Topic routes read the graph. Optional OTLP and LangSmith exporters receive traces. Motion follows an HTTP request, then an MCP request.">
</picture>

## Installation

The examples use version 0.14.0. Replace it with the release you install.

### Container Image

Multi-architecture container images (`linux/amd64` and `linux/arm64`) are published to GitHub Packages at `ghcr.io/victoroide/axiom-engine`. Published releases include these tag formats:

- Full release tag: `ghcr.io/victoroide/axiom-engine:v0.14.0`
- Semantic version tag: `ghcr.io/victoroide/axiom-engine:0.14.0`
- Minor version tag: `ghcr.io/victoroide/axiom-engine:0.14`

Pull an image:

```sh
docker pull ghcr.io/victoroide/axiom-engine:v0.14.0
```

To verify the image first, use the two checks in [Verifying images](docs/deployment.md#verifying-images). To run it, follow the [Quick Start](#without-a-model-account).

### Release Archives

Each GitHub release attaches standalone native executable archives for `linux/amd64`, `linux/arm64` and `darwin/arm64`. An archive contains the `axiom-server-launch` launcher, the stripped `axiom-server` binary, the verified native BAML CFFI shared library, `LICENSE`, `THIRD_PARTY_LICENSES` and `README.md`.

The Linux archives need glibc 2.34 or later, for example Debian 12, Ubuntu 22.04 or RHEL 9. On other systems, such as Debian 11, Ubuntu 20.04 or Alpine, use the image. The macOS archive declares macOS 13 as its minimum, the oldest version that the Go release of this project supports.

[Verify a release](docs/deployment.md#verify-a-release) lists the attached assets and the checksum, signature and provenance checks. Run them before you extract an archive. An archive does not contain the `docs/` directory. If you read this file from an extracted archive, open its links in the GitHub repository, at the tag of your release.

#### Run an extracted archive

Verify the archive, extract it and change to the extracted directory. On macOS, an archive that a browser downloaded needs [one more step](docs/deployment.md#run-an-archive). The launcher uses the native library that lies beside it and downloads nothing; [Run an archive](docs/deployment.md#run-an-archive) says when to name it yourself, for example with 0.12.1 and earlier.

Set up authentication. For shared-mode HTTP, set `AXIOM_INTERNAL_TOKEN` to a secret of at least 32 visible ASCII characters, for example from `openssl rand -hex 32`. For verified HTTP, configure the issuer, the API audience and the key set URL. See [Verified HTTP authentication](docs/configuration.md#verified-http-authentication).

**Warning:** On the raw `axiom-server` binary with the bundled native library, an unset `BAML_LOG` or `warning` activates INFO logging, and native logging can expose full prompts and responses on failed calls even at `warn`. Start the server through the launcher.

The launcher switches native logging and native tracing off. You can leave `BAML_LOG` unset; a value other than `off`, `error`, `warn` or `warning` fails startup. See [Native logging](docs/configuration.md#native-logging).

Configure your [model provider](docs/configuration.md#model-provider-settings) and start the server. Without a model account, leave the provider out: only plans for topics without an approved explanation need it.

```sh
./axiom-server-launch
```

### Building from Source

Build requirements: the Go version in `go.mod` and a C compiler (`gcc` or `clang`) with CGO enabled.

1. Clone the repository and download the Go dependencies:

   ```sh
   git clone https://github.com/Victoroide/axiom-engine.git
   cd axiom-engine
   go mod download
   ```

2. Download and verify the native BAML CFFI library for your platform:

   ```sh
   make native-baml
   ```

3. Compile the service binary. The binary is written to `bin/axiom-server`. Running it directly requires `BAML_LIBRARY_PATH` and `BAML_LIBRARY_DISABLE_DOWNLOAD=true`, so prefer [`make run`](#local-development):

   ```sh
   make build
   ```

## Quick Start

### Without a Model Account

The shortest way is the published image. Only the plan routes call a model provider, and only for topics without an [approved explanation](docs/knowledge-graph.md#approved-explanations); the topic and cognitive graph routes read the in-memory graph.

1. Create a token and start the image:

   ```sh
   export AXIOM_INTERNAL_TOKEN="$(openssl rand -hex 32)"
   docker run -d --name axiom-engine -p 127.0.0.1:8080:8080 -e AXIOM_INTERNAL_TOKEN ghcr.io/victoroide/axiom-engine:v0.14.0
   ```

2. In the same terminal, ask for the study order up to `Recursion`:

   ```sh
   curl http://localhost:8080/api/v1/topics/order \
     -H "X-Internal-Token: $AXIOM_INTERNAL_TOKEN" \
     -H "Content-Type: application/json" \
     -d '{"target_topics":["Recursion"]}'
   ```

   Response:

   ```json
   {
     "topics": [
       {"name": "Functions", "prerequisites": [], "dependents": ["Recursion"]},
       {"name": "Recursion", "prerequisites": ["Functions"], "dependents": ["Dynamic Programming", "Merge Sort"]}
     ]
   }
   ```

3. For study plans without a model, write a curriculum with an approved explanation for every topic. This one is complete:

   ```sh
   cat > course.json <<'EOF'
   [
     {"subject": "Recursion", "relation": "depends_on", "object": "Functions"},
     {"topic": "Functions", "explanation": "A function is a named piece of code. It takes values, does one job and can give back a result."},
     {"topic": "Recursion", "explanation": "A recursive function solves a problem with a smaller copy of the same problem. A base case ends the calls."}
   ]
   EOF
   ```

   [Check the file](docs/knowledge-graph.md#validating-a-curriculum) with the image. It prints a summary, or the first mistake with its line:

   ```sh
   docker run --rm -v "$PWD/course.json:/course.json:ro" ghcr.io/victoroide/axiom-engine:v0.14.0 validate-graph /course.json
   ```

   Start the image again with this file. It needs a version later than 0.11.0; the others refuse the file.

   ```sh
   docker rm -f axiom-engine
   docker run -d --name axiom-engine -p 127.0.0.1:8080:8080 -e AXIOM_INTERNAL_TOKEN \
     -e GRAPH_FILE=/course.json -v "$PWD/course.json:/course.json:ro" ghcr.io/victoroide/axiom-engine:v0.14.0
   ```

   Ask for a plan:

   ```sh
   curl http://localhost:8080/api/v1/adaptive-plan \
     -H "X-Internal-Token: $AXIOM_INTERNAL_TOKEN" \
     -H "Content-Type: application/json" \
     -d '{"failed_topics":["Recursion"]}'
   ```

   Response:

   ```json
   {
     "student_id": "",
     "course_id": "",
     "items": [
       {
         "topic": "Functions",
         "priority": 1,
         "prerequisite_chain": [],
         "explanation": "A function is a named piece of code. It takes values, does one job and can give back a result.",
         "explanation_source": "approved",
         "resources": []
       },
       {
         "topic": "Recursion",
         "priority": 2,
         "prerequisite_chain": ["Functions"],
         "explanation": "A recursive function solves a problem with a smaller copy of the same problem. A base case ends the calls.",
         "explanation_source": "approved",
         "resources": []
       }
     ],
     "_meta": {
       "subgraph_tuples": 1,
       "topics_processed": 1,
       "items_generated": 0,
       "items_after_validation": 2,
       "items_dropped": 0,
       "llm_latency_ms": 0,
       "total_latency_ms": 0
     }
   }
   ```

4. [Which request to use](#which-request-to-use) lists the other requests. They work without a model account for every curriculum.

5. To stop the service and free the port, run `docker rm -f axiom-engine`. For plans, start it again with each setting of your [model provider](docs/configuration.md#model-provider-settings) as `-e`.

To run it from the source instead, follow the steps below. Without a model account, set only `AXIOM_INTERNAL_TOKEN` and leave out the provider credentials.

### Docker Compose

1. Clone the repository and create `.env` from the example:

   ```sh
   git clone https://github.com/Victoroide/axiom-engine.git
   cd axiom-engine
   cp .env.example .env
   ```

2. In `.env`, uncomment `AXIOM_INTERNAL_TOKEN` and set it to a new value:

   ```sh
   openssl rand -hex 32
   ```

3. In `.env`, uncomment and set the credentials for your model provider. For the default `aws-bedrock` provider, set `AWS_REGION`, `AWS_ACCESS_KEY_ID` and `AWS_SECRET_ACCESS_KEY`. For other providers, set `LLM_PROVIDER`, `LLM_MODEL` and the matching API key, such as `OPENAI_API_KEY`. The defaults for the [reply limit and the timeouts](docs/configuration.md#planner-and-request-limit-settings) leave room for models that reason before they answer. For Ollama or another model server on the same machine, which needs no account or key, follow [Ollama with Docker Compose](docs/deployment.md#ollama-with-docker-compose).

4. Build and start the container:

   ```sh
   docker compose up --build
   ```

The container runs as non-root UID/GID `65532:65532` with a read-only filesystem, dropped capabilities and port 8080 bound to loopback (`http://127.0.0.1:8080`); see [Docker Compose](docs/deployment.md#docker-compose). Without a checkout, an `image:` line in `docker-compose.override.yml` starts the published image instead of building one; the same section shows it.

### Local Development

Prerequisites: Go 1.27.5, a C compiler, `curl`, `shasum`, `openssl`, provider credentials and a clone of the repository, as in step 1 of [Docker Compose](#docker-compose). The first `make run` downloads the native library.

1. Set the provider credentials and the service token:

   ```sh
   export AXIOM_INTERNAL_TOKEN="$(openssl rand -hex 32)"
   export AWS_REGION=us-east-1
   export AWS_ACCESS_KEY_ID="your-access-key-id"
   export AWS_SECRET_ACCESS_KEY="your-secret-access-key"
   echo "$AXIOM_INTERNAL_TOKEN"
   ```

   The last line shows the token. Copy it, because the service keeps this terminal busy and requests from another one [need it](#usage).

2. Start the service:

   ```sh
   make run
   ```

The server listens on `:8080` on all interfaces (`http://0.0.0.0:8080`). With `SWAGGER_ENABLED=true` (the default), interactive documentation is at `http://127.0.0.1:8080/swagger/index.html`.

## Configuration Summary

The service reads environment variables. The table lists the most important ones with their defaults. [Environment variables](docs/configuration.md#environment-variables) lists every variable with its bounds, and [AWS credential resolution](docs/configuration.md#aws-credential-resolution) describes the credential sources. HTTP and MCP adaptive plans apply the [curriculum prompt budget](docs/configuration.md#curriculum-prompt-budget) before they dispatch topic calls.

| Variable | Default | Meaning |
|---|---|---|
| `AXIOM_AUTH_DISABLED` | `false` | `true` disables API authentication. Leave `AXIOM_AUTH_MODE`, both shared tokens and all verified-mode settings unset. |
| `AXIOM_AUTH_MODE` | `""` (unset) | `shared` for internal tokens, or `verified` for [issuer-signed access tokens](docs/configuration.md#verified-http-authentication). Unset means shared. |
| `AXIOM_INTERNAL_TOKEN` | `""` (unset) | Required in shared mode. Send it in `X-Internal-Token` or `Authorization: Bearer` on API routes. |
| `AXIOM_INTERNAL_TOKEN_PREVIOUS` | `""` (unset) | Previous secret accepted during zero-downtime token rotation. |
| `AXIOM_TENANT_QUOTA_ENABLED` | `false` | With verified authentication and Redis, enables a shared tenant admission budget. See [tenant quota settings](docs/configuration.md#shared-tenant-quotas). |
| `BEDROCK_REQUIRE_EXPLICIT_REGION` | `false` | Requires a valid `AWS_REGION` at HTTP and MCP startup when using Bedrock. |
| `GRAPH_FILE` | `""` (unset) | Path to a custom curriculum JSON file. Unset uses the embedded seed graph. |
| `GRAPH_RELOAD_ENABLED` | `false` | Enables `SIGHUP` reloads of a local `GRAPH_FILE` on Linux or macOS. |
| `HTTP_LISTENER` | `fiber` | `net-http` propagates HTTP/1 disconnects and HTTP/2 stream resets to reasoning and graph reads. |
| `IDEMPOTENCY_TTL` | `24h` | How long idempotent study plan replay responses are kept. `0s` disables replay. |
| `LANGSMITH_TRACING` | `false` | `true` exports model traces to LangSmith and requires `LANGSMITH_API_KEY`. |
| `LLM_BASE_URL` | `""` (`http://localhost:11434/v1` for `ollama`) | Custom API base URL for `openai`, `ollama` or `openai-generic`. Required for `openai-generic`. |
| `LLM_MAX_CONCURRENCY` | `16` | Maximum simultaneous in-flight provider calls across the process. |
| `LLM_MAX_OUTPUT_TOKENS` | `4096` (`aws-bedrock`) | Maximum tokens of one model reply, including reasoning. The default [depends on the model](docs/configuration.md#default-reply-limit). |
| `LLM_MODEL` | `amazon.nova-micro-v1:0` (`aws-bedrock`) | Model identifier passed to the provider. Required for providers other than `aws-bedrock`. |
| `LLM_PROVIDER` | `aws-bedrock` | `aws-bedrock`, `openai`, `anthropic`, `google-ai`, `ollama` or `openai-generic`. |
| `LLM_REASONING_EFFORT` | `default` (`none` for `ollama`) | [How much a model reasons](docs/configuration.md#reasoning-effort) before it answers: `default` (the model decides), `none`, `minimal`, `low`, `medium` or `high`. |
| `LLM_TIMEOUT` | `45s` | Maximum wait for an individual planner result after dispatch. |
| `LOG_LEVEL` | `info` | Minimum level of the structured JSON log: `debug`, `info`, `warn` or `error`. |
| `METRICS_ENABLED` | `false` | `true` serves Prometheus metrics at `GET /metrics` without authentication. |
| `PORT` | `8080` | TCP port on which the HTTP server listens. |
| `PRESERVE_DISPLAY_JOINS` | `false` | `true` keeps contextual joiners and truncates resource titles and explanations at whole grapheme clusters in HTTP and MCP responses. |
| `RATE_LIMIT_MAX` | `50` | Maximum requests from a client IP within `RATE_LIMIT_WINDOW`. |
| `RATE_LIMIT_WINDOW` | `1m` | Sliding window of the IP rate limit. |
| `REDIS_URL` | `""` (unset) | Redis URL for rate limits and plan idempotency shared across replicas. |
| `REQUEST_TIMEOUT` | `55s` | Maximum deadline for servicing an incoming HTTP reasoning request. |
| `RESOURCE_LINK_CHECK` | `false` | `true` verifies recommended resource URLs with outbound HTTP checks before plans are returned. |
| `RESOURCE_LINK_APPROVED_ONLY` | `false` | `true` keeps links of the model out of the `resources` of a plan, so that they have only [approved links](docs/knowledge-graph.md#approved-links). |
| `SWAGGER_ENABLED` | `true` | `true` serves Swagger UI and OpenAPI documentation at `/swagger/*`. |
| `TRACING_CAPTURE_CONTENT` | unset | `false` removes content from every receiver. Unset or `true` grants nothing without `TRACING_CONTENT_DESTINATIONS`. |
| `TRACING_CONTENT_DESTINATIONS` | `""` (none) | Enabled receivers that may receive prompt, completion and input/output content: `langsmith`, `otlp` or `langsmith,otlp`. Unset sends structure only. |
| `TRACING_ENABLED` | `false` | `true` exports OpenTelemetry traces over OTLP/HTTP to an external collector. |

## Usage

The examples send the token from the shell variable `AXIOM_INTERNAL_TOKEN`. In each terminal where you run them, set the variable to the value that the service uses. With Docker Compose, that is the value in `.env`:

```sh
export AXIOM_INTERNAL_TOKEN="your-internal-token"
```

### Which Request to Use

Only the study plan calls a model, for the topics without an [approved explanation](docs/knowledge-graph.md#approved-explanations). The other requests read the curriculum.

| You want to know | Request |
|---|---|
| Which topics there are | [`GET /api/v1/topics`](#curriculum-topics) |
| What one topic requires, whatever the learner knows | [`GET /api/v1/topics/{topic}/path`](#curriculum-topics) |
| Everything a learner still has to study for certain topics, in order | [`POST /api/v1/topics/order`](docs/api.md#post-apiv1topicsorder) |
| What a learner can study right now | [`POST /api/v1/topics/next`](docs/api.md#post-apiv1topicsnext) |
| Which prerequisite is missing after a failure, if nobody knows it: one topic to test at a time | [`POST /api/v1/topics/check`](docs/api.md#post-apiv1topicscheck) |
| How the failed topics and their neighbors are connected, for a picture | [`GET /api/v1/tutor/student/{student_id}/cognitive-graph`](#cognitive-shadow-graph) |
| The study order with an explanation and links for each topic | [`POST /api/v1/adaptive-plan`](#adaptive-study-plan) |

### Health Check

`/health` and `/livez` report process liveness and `/readyz` reports traffic readiness. The three probes need no authentication.

```sh
curl -i http://localhost:8080/health
```

Response:

```json
{"status":"ok"}
```

### Cognitive Shadow Graph

Inspect concept mastery and prerequisite states for a learner. A topic is `mastered` only if you list it in `mastered`; one with no evidence is `unassessed`:

```sh
curl -i "http://localhost:8080/api/v1/tutor/student/student-42/cognitive-graph?topics=Polymorphism,Recursion" \
  -H "X-Internal-Token: $AXIOM_INTERNAL_TOKEN"
```

Response:

```json
{
  "nodes": [
    {"id": "Classes", "label": "Classes", "cognitive_state": "learning"},
    {"id": "Design Patterns", "label": "Design Patterns", "cognitive_state": "unassessed"},
    {"id": "Dynamic Programming", "label": "Dynamic Programming", "cognitive_state": "unassessed"},
    {"id": "Functions", "label": "Functions", "cognitive_state": "learning"},
    {"id": "Generics", "label": "Generics", "cognitive_state": "unassessed"},
    {"id": "Inheritance", "label": "Inheritance", "cognitive_state": "learning"},
    {"id": "Interfaces", "label": "Interfaces", "cognitive_state": "unassessed"},
    {"id": "Merge Sort", "label": "Merge Sort", "cognitive_state": "unassessed"},
    {"id": "Polymorphism", "label": "Polymorphism", "cognitive_state": "failed"},
    {"id": "Recursion", "label": "Recursion", "cognitive_state": "failed"}
  ],
  "edges": [
    {"source": "Design Patterns", "target": "Interfaces", "relation": "depends_on"},
    {"source": "Design Patterns", "target": "Polymorphism", "relation": "depends_on"},
    {"source": "Dynamic Programming", "target": "Recursion", "relation": "depends_on"},
    {"source": "Generics", "target": "Polymorphism", "relation": "depends_on"},
    {"source": "Inheritance", "target": "Classes", "relation": "depends_on"},
    {"source": "Merge Sort", "target": "Recursion", "relation": "depends_on"},
    {"source": "Polymorphism", "target": "Inheritance", "relation": "depends_on"},
    {"source": "Recursion", "target": "Functions", "relation": "depends_on"}
  ]
}
```

### Adaptive Study Plan

Generate a personalized study plan for failed concepts. Send an `Idempotency-Key` header to retry safely. A later request with the same key and payload replays the cached response, with `Idempotent-Replayed: true`, without repeating model inference.

```sh
curl -i -X POST http://localhost:8080/api/v1/adaptive-plan \
  -H "X-Internal-Token: $AXIOM_INTERNAL_TOKEN" \
  -H "Idempotency-Key: plan-2026-11-06-001" \
  -H "Content-Type: application/json" \
  -d '{
    "student_id": "student-42",
    "course_id": "cs101",
    "failed_topics": ["Polymorphism"],
    "mastered_topics": ["Variables", "Objects", "Classes"],
    "vark_profile": "visual"
  }'
```

Response:

```json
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

### Adaptive Study Plan Streaming

Stream plan generation progress over Server-Sent Events (SSE). The stream emits a `topic` event as each concept plan completes, then a final validated `plan` or `error` event:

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

The server sends `: keepalive` comments every 2 seconds. A failed write or flush cancels the request context. Each dispatched planner call holds its concurrency slot until it returns or unwinds after a panic, and work that continues after cancellation can still consume tokens.

### Curriculum Topics

List curriculum concepts with their direct prerequisites and dependents:

```sh
curl -i "http://localhost:8080/api/v1/topics?q=poly" \
  -H "X-Internal-Token: $AXIOM_INTERNAL_TOKEN"
```

Inspect the study-ordered prerequisite chain for a concept:

```sh
curl -i "http://localhost:8080/api/v1/topics/Polymorphism/path" \
  -H "X-Internal-Token: $AXIOM_INTERNAL_TOKEN"
```

Write a space in a topic name as `%20`, here and in `topics=` of the cognitive graph: `/api/v1/topics/Siglo%20de%20Oro/path`.

### Model Context Protocol (MCP) Stdio Server

From an extracted archive, load the bundled library using the [archive setup](#run-an-extracted-archive) and start the server over standard input and output (`stdio`):

```sh
./axiom-server-launch mcp
```

For a source build, see [Server Execution](docs/mcp.md#server-execution).

The server exposes the tools `generate_study_plan`, `get_cognitive_graph`, `get_next_topics`, `get_study_order`, `get_topic_to_check`, `list_topics` and `get_topic_path` over JSON-RPC.

Tracing works as in the HTTP API. See [Tool Tracing](docs/mcp.md#tool-tracing) and [Content Capture](docs/configuration.md#content-capture).

For client configuration examples and tool schemas, see [docs/mcp.md](docs/mcp.md). To run it in a container, see [Running in Docker](docs/mcp.md#running-in-docker).

## Limitations

- **Rate limiting**: each replica keeps its own IP budget in memory unless `REDIS_URL` is set, and Redis shares IP budgets and plan idempotency records across replicas. IPv6 addresses share one budget per `/64` prefix in both modes. Verified HTTP deployments can also set a shared budget per tenant. See [shared tenant quotas](docs/configuration.md#shared-tenant-quotas).
- **Client disconnects**: with the default Fiber listener, JSON reasoning continues after the client closes the connection, until the work finishes or a deadline expires. SSE detects failed writes through its two-second keepalives. `HTTP_LISTENER=net-http` cancels reasoning on an HTTP/1 connection close or an HTTP/2 stream reset. See the [listener configuration](docs/configuration.md#http-listener) for pipelined requests and half-closed connections.
- **HTTP authorization**: shared tokens grant the same access to every holder. Verified tokens authorize route scopes and isolate replay by issuer, tenant and caller. The calling platform authorizes access to individual learners.
- **Native library initialization**: the BAML CFFI library loads during package initialization, before `main`. A missing or mismatched library panics in plain text on `stderr`, before the structured JSON logger exists. See [native library failures](docs/operations.md#native-library-failures).
- **Bedrock region resolution**: `BEDROCK_REQUIRE_EXPLICIT_REGION=true` validates `AWS_REGION` at startup and uses it for every Bedrock call until the process restarts. By default each call resolves the region from the environment, the selected AWS profile or EC2 instance metadata, so a changed source can change the region of later calls. See [Region Resolution](docs/configuration.md#region-resolution).
- **Resource link reachability**: links of the model are not checked by default, and approved links never. `RESOURCE_LINK_CHECK=true` enables outbound HTTP reachability checks that drop non-resolving or refused resources before plans are returned.
- **Curriculum updates**: the curriculum follows the process lifecycle by default. For a local `GRAPH_FILE`, operators can opt into `SIGHUP` reloads and activate each replica separately. See [curriculum rollout](docs/operations.md#curriculum-rollout).
- **MCP transport scope**: `axiom-server mcp` serves local clients over `stdio`. `axiom-server mcp-http` serves authenticated remote callers over TLS and requires verified tokens, a Redis tenant quota and its own resource audience. The ordinary HTTP server opens no MCP listener. See [Remote endpoint](docs/mcp.md#remote-endpoint).

For diagnostic procedures and troubleshooting, see the [Operations Runbook](docs/operations.md).

## Documentation

| Document | Contents |
|---|---|
| [API Reference](docs/api.md) | Authentication schemes, common headers, error envelopes and endpoint specifications |
| [Architecture](docs/architecture.md) | Package layout, component topology, sequence diagrams, resilience parameters, metrics, tracing and design decisions |
| [Configuration](docs/configuration.md) | Every environment variable and AWS credential resolution |
| [Deployment](docs/deployment.md) | Multi-stage Docker build, non-root execution, compose configuration, setup for a class, upgrades and operating instructions |
| [Development](docs/development.md) | Prerequisites, make targets, BAML and Swagger generation, and test suite execution |
| [Knowledge Graph](docs/knowledge-graph.md) | Subject-Relation-Object data model, relation semantics, seed graph, file schemas and shadow computation |
| [Model Context Protocol](docs/mcp.md) | Stdio and remote MCP setup, client configuration, tool specifications, error handling and testing |
| [Operations Runbook](docs/operations.md) | Diagnostic runbooks for open breakers, throttling, credential errors, native library panics and production metrics |

## Contributing and Support

- [CONTRIBUTING.md](CONTRIBUTING.md): contribution guidelines and coding standards.
- [SUPPORT.md](SUPPORT.md): support requests, bug reports and general questions.
- [SECURITY.md](SECURITY.md): security policy and vulnerability disclosures.
- [CODE_OF_CONDUCT.md](CODE_OF_CONDUCT.md): community standards.
- [CHANGELOG.md](CHANGELOG.md): release history.

## Citation

To cite AxiomEngine in publications or research metadata, see [CITATION.cff](CITATION.cff).

## Acknowledgements

AxiomEngine is built on open-source libraries and systems:

- [Fiber](https://gofiber.io/) (`github.com/gofiber/fiber/v3`) - HTTP framework
- [BAML](https://github.com/boundaryml/baml) (`github.com/boundaryml/baml`) - structured generation runtime and client generator
- [Model Context Protocol Go SDK](https://github.com/modelcontextprotocol/go-sdk) (`github.com/modelcontextprotocol/go-sdk`) - MCP server implementation
- [OpenTelemetry Go SDK](https://opentelemetry.io/) (`go.opentelemetry.io/otel`) - distributed tracing and telemetry
- [go-redis](https://github.com/redis/go-redis) (`github.com/redis/go-redis/v9`) - Redis client for distributed state
- [gobreaker](https://github.com/sony/gobreaker) (`github.com/sony/gobreaker/v2`) - circuit breaker implementation
- [Prometheus Go client](https://prometheus.io/) (`github.com/prometheus/client_golang`) - Prometheus metrics collection and exposition
- [Swag](https://github.com/swaggo/swag) (`github.com/swaggo/swag`) - Swagger and OpenAPI specification generator

## License

This project is licensed under the MIT License. See [LICENSE](LICENSE) for details.
