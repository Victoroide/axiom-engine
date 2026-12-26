# Contributing

Read [CODE_OF_CONDUCT.md](CODE_OF_CONDUCT.md) before participating. Report security vulnerabilities privately as described in [SECURITY.md](SECURITY.md), never in a public issue or pull request.

## Prerequisites

- Go 1.27.5, matching `go.mod`.
- A C compiler toolchain (such as `gcc` or `clang`) with CGO enabled, required for BAML native CFFI bindings.
- Docker for container builds and local verification.
- Google Chrome or Chromium for browser end-to-end tests.
- ShellCheck for `make lint`, `jq` for `make lint` and `make test`, and `python3` for `make container-smoke` (see [development prerequisites](docs/development.md#prerequisites)).
- Pinned toolchain and tooling dependencies listed in [docs/development.md](docs/development.md#tooling).

## Development tools

Developer and CI tools (`govulncheck`, `swag`, `goimports`, and `actionlint`) are tracked in `tools/go.mod` with checksums in `tools/go.sum`. See the [tooling guide](docs/development.md#tooling) for invocation commands, version updates, and Dependabot allowlist rules.

## Local setup

Clone the repository and install tool dependencies:

```sh
git clone https://github.com/Victoroide/axiom-engine.git
cd axiom-engine
go mod download
make tools-baml
```

Optionally copy `.env.example` to `.env`:

```sh
cp .env.example .env
```

The `axiom-server` binary reads process environment variables directly and does not load `.env` files automatically. Docker Compose (`docker compose up`) reads `.env` if present.

Run the service locally:

```sh
export PORT=8080
export AXIOM_INTERNAL_TOKEN="$(openssl rand -hex 32)"
export AWS_REGION=us-east-1
make run
```

For architecture, configuration, and test details, see the [development guide](docs/development.md).

## Checks

Run these commands from the repository root before submitting a pull request:

```sh
make baml-check
make lint
make vuln
make test
make test-e2e
make generate-check
make tidy-check
make toolchain-check
make docker-build
```

Verify each result:

- `make baml-check`: confirms BAML generator, module, and Docker pins match.
- `make lint`: reports zero issues.
- `make vuln`: finds zero reachable vulnerabilities.
- `make test`: passes with race detection enabled, including relative Markdown link checks.
- `make test-e2e`: completes browser end-to-end verification.
- `make generate-check` and `make tidy-check`: report a clean git working tree with no modified or untracked generated files.
- `make toolchain-check`: confirms all seven Go version sites match `go.mod`.
- `make docker-build`: builds the non-root container image.

## Commits and pull requests

### Workflow

1. Fork the repository and create a branch from `main`.
2. Keep each branch and pull request focused on a single change.
3. Write clear, atomic commits.

### Commit message format

Commit subjects and pull request titles must follow Conventional Commits:

```text
<type>(<scope>): <subject>
```

Replace `<type>`, `<scope>`, and `<subject>` according to these rules:

- **Types**: `build`, `ci`, `docs`, `feat`, `fix`, `perf`, `refactor`, `test`, `chore`, `revert`.
- **Scope**: lowercase component or package name, such as `api`, `config`, `graph`, `llm`, `server`, `service`, `docker`, `make`, `ci`, or `repo`.
- **Subject**: imperative mood (for example, `reject invalid topic names`), no uppercase first letter, no trailing period.
- **Length**: at most 72 characters for commit subjects and human-authored PR titles. Dependabot PR titles can exceed 72 characters for dependency metadata, but must still pass Conventional Commit type and subject validation.
- **Squash-merging Dependabot PRs**: supply a Conventional Commit title of at most 72 characters and a body without trailers.
- **Trailers**: do not add trailers of any kind, such as `Signed-off-by` or `Co-authored-by`.

### Review expectations

- Submit pull requests against `main`.
- Complete the pull request template with a summary, motivation, implementation notes, and the local checks run.
- Ensure all automated CI workflows pass.
- Include unit tests for new functionality and regression tests for bug fixes.
- A test for speed compares two input sizes or counts steps. Do not give it a limit in seconds: with race detection on a shared runner, code can take over 100 times as long.
- Update relevant documentation and [CHANGELOG.md](CHANGELOG.md) when user-visible behavior changes.
- Address the maintainer's review comments before merging.

## Writing documentation

Keep documentation concise, accurate, and readable on small screens. Never drop a fact to meet a length limit; split the text instead. Diagram `alt` texts are exempt from the length limits because `tools/diagrams/output_test.go` compares them with the renderer. Do not reword released sections in [CHANGELOG.md](CHANGELOG.md).

### Formatting and structure

- Keep each paragraph, list item, or table row on one source line with no internal line break.
- Limit each paragraph to one topic and at most 100 words, stating the main fact first.
- State one requirement per sentence. Split a sentence that contains more than one `if`, `unless`, `when`, or `until`.
- Use a list for three or more parallel items. Keep each item to at most 80 words and nest lists at most two levels.
- Use a numbered list only when order matters. Make each step one action with its command and expected result.
- Use a table only for entries looked up by a key, with at most four columns, at most 160 visible characters per cell, and no empty cells.
- Sort every table by its key. Place behavior that does not fit a cell below the table or in a linked section.
- Write headings of one to eight words that name a task or thing. Do not use bold text as a heading.
- Preserve the slug of every linked heading. If you rename or move a linked heading, place `<a id="old-slug"></a>` on the line before it.

### Content and style

- Start warnings with `**Warning:**`, place them before the step they concern, and state the condition, consequence, and action.
- State every limit with its value, unit, whether it is inclusive, what happens beyond it, and the setting that changes it.
- Keep each fact in one home (listed below) and link to it elsewhere. Write a default only at its home, except in the short settings table in [README.md](README.md) or a one-sentence repeat of a condition whose neglect loses data or opens access.
- Delete padding: omit any sentence without which no reader would set, do, expect, or diagnose anything differently.
- Omit history from guides unless the reader's version changes what they must do; then name the version.
- Do not copy version numbers pinned in a manifest or workflow; name the file instead. The Go version lines checked by `scripts/toolchain-check.sh` are the only exception.
- Give every code block a language tag, no prompt character, and one task. Explain placeholders next to the block.
- Put settings, commands, fields, codes, and error text verbatim in code style. Name the product "AxiomEngine", the binary `axiom-server`, and the image and module `axiom-engine`.
- Address the reader in the present tense using "must", "can", and "do not". Omit "please", "simply", "just", "easily", and "note that".
- Do not add new URLs. Keep an existing external link while the sentence it supports remains, and always keep the two course URLs in [evaluation/quality/README.md](evaluation/quality/README.md).

### Fact homes

| Topic | Home |
| --- | --- |
| Checks before a pull request, commit rules, release steps, writing rules | [CONTRIBUTING.md](CONTRIBUTING.md) |
| Headers, caller auth, client address rules, status codes, `Retry-After`, idempotency, response contract, stream events | [docs/api.md](docs/api.md) |
| Image and archive verification, probes, shutdown order and formula, token rotation, Redis keys and rollback, log records and fields | [docs/deployment.md](docs/deployment.md) |
| Incident steps, planner panics, native library exit codes, curriculum rollout, spans, receiver retention | [docs/operations.md](docs/operations.md) |
| Listener differences, trailers, responses sent before the application runs | [docs/configuration.md](docs/configuration.md#http-listener) |
| MCP tools, stdio lifecycle, remote request rules | [docs/mcp.md](docs/mcp.md) |
| Pipeline stages, breaker constants, upstream error classes, metric names, labels, and buckets | [docs/architecture.md](docs/architecture.md) |
| Provider selection, Bedrock region, AWS credentials, prompt budget | [docs/configuration.md](docs/configuration.md) |
| Remote MCP settings | [docs/configuration.md](docs/configuration.md#remote-mcp-endpoint) |
| Setting names, defaults, bounds, scopes, and which command reads each setting | [docs/configuration.md](docs/configuration.md) |
| Test suites, code regeneration, CI jobs | [docs/development.md](docs/development.md) |
| Tool and action versions | `tools/go.mod`, `Makefile`, `.github/workflows/` |
| Trace content: consent table, receivers, attributes, 32 KiB cap, separate copies | [docs/configuration.md](docs/configuration.md#content-capture) |
| Trust boundaries and private vulnerability reporting | [SECURITY.md](SECURITY.md) |
| Tuple model, naming, validation rules, limits, cognitive states, and algorithm | [docs/knowledge-graph.md](docs/knowledge-graph.md) |
| Version changelog entries | [CHANGELOG.md](CHANGELOG.md) |

## Releasing

Repository releases are automated through `.github/workflows/release.yml`.

### Release workflow

1. **Release commit**: add the `## [X.Y.Z] - YYYY-MM-DD` section and its comparison links to [CHANGELOG.md](CHANGELOG.md), set `version` in [CITATION.cff](CITATION.cff), and update the install examples in [README.md](README.md) and [docs/deployment.md](docs/deployment.md) in one commit on `main`.
2. **Dry-run verification**: before tagging a release, trigger the `Release` workflow via `workflow_dispatch` with `dry_run: true` (the default). Confirm that `Verify release` and both native platform builds, including container smoke tests, pass without publishing images or creating a GitHub release.
3. **Tag creation**: create and push an annotated Git tag with a `v*` prefix (for example, `v0.1.0`) on a commit in `main`. The workflow verifies that the tag commit is an ancestor of `origin/main` (`git merge-base --is-ancestor "$GITHUB_SHA" origin/main`).
4. **Publication**: pushing the tag starts publication automatically. Manual publication via `workflow_dispatch` with `dry_run: false` also works, but requires a `v*` tag whose commit is an ancestor of `main`; unmerged branches are rejected.

### Protected settings

Publishing jobs target the protected `release` GitHub environment. Configure these repository settings before publishing:

- Restrict the `release` environment deployment policy to selected tags matching `v*`.
- Add repository tag protection rulesets so only authorized administrators and maintainers can create tags.
