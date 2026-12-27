# Deployment

## Container image

The service is packaged using a multi-stage [Dockerfile](../Dockerfile) that produces a minimal container based on Google Distroless Debian 13 (`gcr.io/distroless/static-debian13:nonroot`, pinned by digest).

### Build stages

1. **`builder`**:
   - Copies module definitions and downloads Go dependencies.
   - Compiles the stripped service binary, which needs no C library.

2. **`third-party-licenses`**: writes the license texts of the code in the binary.

3. **`runtime`**:
   - Starts from the base image named above.
   - Copies the compiled binary and the license files to `/app`.
   - Sets `PORT=8080`.
   - Executes under non-root numeric user and group `65532:65532`.
   - Supports execution with a read-only root filesystem, all Linux capabilities dropped and `no-new-privileges` enabled, with no writable mount.
   - Exposes port `8080`.
   - Configures container health check: `CMD ["/app/axiom-server", "healthcheck"]`.
   - Sets entrypoint to `["/app/axiom-server"]`.

To build the runtime image locally:

```sh
docker build --target runtime -t axiom-engine:local .
```

The commands below and in the [MCP guide](mcp.md#running-in-docker) name this local image. To run the published image instead, write `ghcr.io/victoroide/axiom-engine:v0.18.2` in its place.

To run the container, first export a new token. Callers send this value in `X-Internal-Token`, so keep it in the shell or store it:

```sh
export AXIOM_INTERNAL_TOKEN="$(openssl rand -hex 32)"
```

Then start the container. `-p 127.0.0.1:8080:8080` publishes the port on loopback only:

```sh
docker run -d \
  --name axiom-engine \
  --stop-timeout 65 \
  --read-only \
  --cap-drop ALL \
  --security-opt no-new-privileges:true \
  --user 65532:65532 \
  -p 127.0.0.1:8080:8080 \
  -e AXIOM_INTERNAL_TOKEN \
  -e AWS_REGION="us-east-1" \
  -e AWS_ACCESS_KEY_ID="your-access-key-id" \
  -e AWS_SECRET_ACCESS_KEY="your-secret-access-key" \
  axiom-engine:local
```

### Container network

Containers started with `docker run` reach each other by name only in a network that you create. Run `docker network create axiom` and start the service, Redis and Prometheus with `--network axiom`. The service then finds Redis as `redis://<container name>:6379`, and Prometheus finds the service as `<container name>:8080`. Compose creates a network itself.

## Docker Compose

The repository includes [docker-compose.yml](../docker-compose.yml) for managing local or staging container deployments:

```sh
docker compose up -d
```

Compose reads configuration from an optional `.env` file in the repository root:

- Shared mode: set `AXIOM_INTERNAL_TOKEN` in `.env`.
- Verified mode: set the [issuer, API audience and key set URL](#verified-access-tokens).

The service runs with `read_only: true`, `cap_drop: [ALL]` and `security_opt: [no-new-privileges:true]`, with no writable mount, and binds port 8080 to loopback only (`127.0.0.1:8080:8080`). Compose fixes container port 8080 and ignores `PORT` and `HTTP_BIND_ADDR` in `.env`; to publish another host port instead of 8080, for example 9090, write this into `docker-compose.override.yml` (Compose 2.24.4 or later):

```yaml
services:
  axiom-engine:
    ports: !override ["127.0.0.1:9090:8080"]
```

To start the published image without a checkout, keep `docker-compose.yml` and `.env` in one folder and write this into `docker-compose.override.yml` there. `docker compose up -d` then pulls the image and builds nothing. Without an `image:` line Compose looks for a `Dockerfile` in the folder and fails with `failed to read dockerfile: open Dockerfile: no such file or directory`.

```yaml
services:
  axiom-engine:
    image: ghcr.io/victoroide/axiom-engine:v0.18.2
```

## Local and OpenAI-compatible providers

AxiomEngine can execute planning without AWS credentials by pointing to a local or hosted OpenAI-compatible model server (such as Ollama, vLLM, or LM Studio).

### Ollama

1. Start Ollama and pull your desired model:

```sh
ollama pull mistral:v0.3
```

2. Run AxiomEngine pointing to Ollama:

```sh
export LLM_PROVIDER=ollama
export LLM_MODEL=mistral:v0.3
# LLM_BASE_URL defaults to http://localhost:11434/v1
export AXIOM_INTERNAL_TOKEN="$(openssl rand -hex 32)"
make run
```

Take a model with about 3 billion parameters or more. In a test with a context of 32,768 tokens, `qwen3.5:4b` gave complete plans for ten topics of the built-in curriculum, each asked twice. The slowest took 43 seconds, so a slower computer needs a higher [`LLM_TIMEOUT`](configuration.md#planner-and-request-limit-settings). With a much smaller one such as `qwen3.5:0.8b`, some plans fail with `model returned no usable item`, and some explanations are wrong. To see whether a model fits, run `make build` and then `bin/axiom-server check-model` with the same settings. It makes [one model call](configuration.md#model-provider-settings).

The default curriculum budget for `mistral:v0.3` fits a 4,096-token context. When provisioning a different context, set `LLM_OLLAMA_CONTEXT_TOKENS` to match it. Confirm the loaded context with `ollama ps`. The service asks Ollama for answers without reasoning, which needs version 0.12.4 or later; `LLM_REASONING_EFFORT=default` [leaves it to the model](configuration.md#reasoning-effort). [Ollama context settings](https://docs.ollama.com/context-length) · [Curriculum prompt budget](configuration.md#curriculum-prompt-budget)

### Ollama with Docker Compose

Inside the container, `localhost` is the container itself, so the default Ollama address does not reach a server on your machine. `docker-compose.yml` maps `host.docker.internal` to the Docker host. This section covers Docker Desktop on macOS and Docker Engine on Linux with its default settings. It does not cover rootless Docker or Podman.

#### What you need

- Ollama with the model pulled: `ollama pull mistral:v0.3`.
- `AXIOM_INTERNAL_TOKEN` in `.env`, as described under [Docker Compose](#docker-compose).

#### Exposure of the model server

**Warning:** Ollama does not require authentication. If you make it listen beyond `127.0.0.1`, anyone who reaches its port can use, add and delete models. Listen on the Docker bridge address instead of `0.0.0.0`, and allow the port in the host firewall only from the subnet of the Compose project's network.

`docker network inspect <project>_default` prints that subnet, where `<project>` is the Compose project name, by default the name of the repository directory. The network exists after the first `docker compose up`. Its subnet and interface name can change after `docker compose down`, so check the subnet again after you recreate it. Allow the subnet, not the interface name and not `docker0`, because requests from the container enter the host through the project's own bridge.

#### Docker Engine on Linux

Docker Desktop on macOS reaches a server that listens on `127.0.0.1`, so this step is not needed there. With Docker Engine on Linux, `host-gateway` resolves by default to the host address on the `docker0` bridge, and Ollama listens only on `127.0.0.1` by default, so the container's requests are refused. If you changed the daemon setting `host-gateway-ip`, use that address below.

1. Print the bridge address:

   ```sh
   ip addr show docker0
   ```

2. The Linux installer runs Ollama as a systemd service, so an `export` in a shell does not reach it. Open an override for the service:

   ```sh
   systemctl edit ollama.service
   ```

3. Add the bridge address in `[Service]`, where `<bridge-address>` is the address from step 1. Ollama uses port 11434 when you give none:

   ```ini
   [Service]
   Environment="OLLAMA_HOST=<bridge-address>"
   ```

4. Reload systemd and restart Ollama:

   ```sh
   systemctl daemon-reload
   systemctl restart ollama
   ```

The `ollama` command reads `OLLAMA_HOST` too and otherwise calls `127.0.0.1`. After this change, `ollama pull` and `ollama ps` fail unless you run them with the same `OLLAMA_HOST`.

#### Settings in `.env`

Set the three provider settings. `.env.example` lists them as commented lines:

```sh
LLM_PROVIDER=ollama
LLM_MODEL=mistral:v0.3
LLM_BASE_URL=http://host.docker.internal:11434/v1
```

For another OpenAI-compatible server, use `host.docker.internal` and that server's port in `LLM_BASE_URL`, and follow [Generic OpenAI-compatible endpoints](#generic-openai-compatible-endpoints) for the other settings. Then review these settings for a local model:

- `LLM_TIMEOUT`: raise it above the time of the slowest answer. The first answer includes loading the model, so it takes longer than later ones. A topic with more than 7 open prerequisites sends [two or more calls](configuration.md#long-topics) at once: if Ollama answers them one after the other, the timeout must cover all of them. A request that exceeds `LLM_TIMEOUT` returns HTTP 504 `gateway_timeout`. A slow model can have more than five minutes, for example `LLM_TIMEOUT=10m` with `REQUEST_TIMEOUT=10m20s`. A proxy between the service and Ollama must then wait at least as long.
- `REQUEST_TIMEOUT`: raise it with `LLM_TIMEOUT`, because it must be at least `LLM_TIMEOUT`. For example, a first answer of 60 seconds needs `LLM_TIMEOUT=90s` and `REQUEST_TIMEOUT=100s`.
- `SHUTDOWN_TIMEOUT`: leave it unset. Its default rises with `REQUEST_TIMEOUT`, and a lower value cuts plans that still run. Raise `stop_grace_period` in `docker-compose.yml` instead, in this example to `110s`, or Compose can kill the container during the drain. See [Graceful shutdown](#graceful-shutdown).
- `LLM_MAX_CONCURRENCY`: leave it at its default. Ollama queues requests itself, and a topic that waits in that queue uses up `LLM_TIMEOUT`.
- `LLM_MAX_PREREQUISITES`: with Ollama, it is 7 by default. Set it to 7 for a small model behind another server too, because small models [leave out much of longer lists](configuration.md#long-topics).
- `LLM_OLLAMA_CONTEXT_TOKENS`: set it to the context loaded in Ollama, as described under [Ollama](#ollama).

Defaults, bounds and effects are in [Planner and request limit settings](configuration.md#planner-and-request-limit-settings).

#### Start and check

Start the service. The service port stays published on loopback only:

```sh
docker compose up --build
```

The container stays healthy when the model server does not answer. Plan requests return HTTP 502 `bad_gateway`, and the log shows `planner.failed` with `outcome="unavailable"` and `reason="connection"`. After three consecutive failures the circuit breaker opens and the next request returns HTTP 503 (see [Circuit breaker trips](operations.md#circuit-breaker-trips)). Check `LLM_BASE_URL`, the address in `OLLAMA_HOST` and the firewall rule.

### Generic OpenAI-compatible endpoints

For vLLM, LM Studio, llama.cpp, or self-hosted model gateways. Use `openai-generic` rather than `openai` with `LLM_BASE_URL`, unless the server knows `max_completion_tokens` (see [Model provider settings](configuration.md#model-provider-settings)). For Qwen and similar models that reason before they answer, set [`LLM_REASONING_EFFORT=none`](configuration.md#reasoning-effort):

```sh
export LLM_PROVIDER=openai-generic
export LLM_MODEL=meta-llama/Llama-3.1-8B-Instruct
export LLM_BASE_URL="http://localhost:8000/v1"
# Set LLM_API_KEY if the endpoint requires bearer authorization:
export LLM_API_KEY="secret-key"
export AXIOM_INTERNAL_TOKEN="$(openssl rand -hex 32)"
make run
```

When using non-Bedrock providers, AWS credentials, regions, and SDK retry options are not required and are ignored at startup. When an API key is sent over plain HTTP to a non-loopback `LLM_BASE_URL`, startup logs one `WARN` record `llm.api_key.plaintext` naming `LLM_BASE_URL` without the address or key, and continues.

## For a class

These steps use [Docker Compose](#docker-compose) with a token in `.env`.

1. Choose the curriculum. The image has one with 130 topics: set `GRAPH_FILE` in `.env` to the path under [Choosing a curriculum](#choosing-a-curriculum). 17 of its topics need two to four model calls for a learner without mastered topics ([Effect of the default limits](configuration.md#effect-of-the-default-limits)). With Ollama, 53 topics do, because it gets shorter lists.

2. For your own curriculum, write a [curriculum file](knowledge-graph.md#graph_file-format-and-validation) and mount its directory in `docker-compose.override.yml`. Here `/srv/axiom/graphs` holds the file `course.json`:

   ```yaml
   services:
     axiom-engine:
       environment:
         GRAPH_FILE: /graphs/course.json
       volumes:
         - /srv/axiom/graphs:/graphs:ro
   ```

   Then [validate it](knowledge-graph.md#validating-a-curriculum). This also shows whether the container's user can read the file:

   ```sh
   docker compose run --rm axiom-engine validate-graph /graphs/course.json
   ```

   The check misses most reversed relations, so [read the relations](knowledge-graph.md#reading-the-relations) as sentences too.

   To choose the texts and links that learners get, add [approved explanations](knowledge-graph.md#approved-explanations) and [approved links](knowledge-graph.md#approved-links) to the file. With `RESOURCE_LINK_APPROVED_ONLY=true` in `.env`, plans have no other links in `resources`.

3. Set your [model provider](configuration.md#model-provider-settings) in `.env`. You can leave it out if every topic has an approved explanation: `topics_without` under `approved_explanations` in the output of `validate-graph` is then empty. The default limits leave room for a model that reasons before it answers. `docker compose run --rm axiom-engine check-model` then makes [one model call](configuration.md#model-provider-settings) and prints `"outcome":"ok"` if the model fits your curriculum. If you raise `REQUEST_TIMEOUT`, raise `stop_grace_period` as in [Planner and request limit settings](configuration.md#planner-and-request-limit-settings). Write it into `docker-compose.override.yml`, because an edited `docker-compose.yml` can stop the checkout of a later version.

4. Compare the load with what one process manages: about `LLM_MAX_CONCURRENCY` × 60 / (seconds per call × failed topics per plan) plans a minute. With the default of 16, 3 topics and calls of 20 seconds, that is 16 plans.
   - When a class asks at the same moment, topics that wait longer than `LLM_QUEUE_TIMEOUT` fail. Of 30 plans with one topic and calls of 5 seconds, 14 get HTTP 503.
   - Repeat those after `Retry-After`, or raise the limits as in [Queue Saturation](operations.md#queue-saturation).

5. Compose opens the port only on this host. A platform on another host needs a reverse proxy with TLS here. The requests then come from one address and share one budget, topic requests included. Raise `RATE_LIMIT_MAX` to the requests of the class in one `RATE_LIMIT_WINDOW`. See [Rate limits and Redis](configuration.md#rate-limits-and-redis).

6. Start with `docker compose up -d --build`. In the log, `server.started` shows `graph_source` as `file`.

## Release images

A pushed `v*` tag starts the release pipeline. The [development guide](development.md#releaseyml) describes its jobs, and [CONTRIBUTING.md](../CONTRIBUTING.md#release-workflow) the steps of a release. The images have these tags:

- `:<tag>` and `:<version>` name one release.
- `:latest`, and the mark "Latest" on GitHub, move only to the highest version, and `:<major>.<minor>` only to the highest patch of that minor version. Only published releases count, so a tag without one holds nothing back, and repeating an older release moves neither.
- A tag with a hyphen such as `v1.0.0-rc.1` is a prerelease. It moves neither.
- `:<commit SHA>-<arch>` names the tested image of one architecture. These two candidate tags stay in the registry.

### Verifying images

Published container images include SLSA build provenance attestations and Cosign signatures attached to the multi-architecture index digest.

The examples use version 0.18.2. Replace it with the release you install.

To verify build provenance using the GitHub CLI:

```sh
gh attestation verify oci://ghcr.io/victoroide/axiom-engine:v0.18.2 --repo Victoroide/axiom-engine \
  --cert-identity 'https://github.com/Victoroide/axiom-engine/.github/workflows/release.yml@refs/tags/v0.18.2'
```

If the check succeeds, the command exits with 0, and in a script it prints nothing. `--repo` alone proves that this repository built the image, not for which release: the same command accepts an image of 0.12.0. `--cert-identity` fixes the release.

With cosign v3 or later (from the release page of the Sigstore project), you can also verify the Cosign signature. The identity expression must name the exact release tag, with each dot written as `[.]`. An expression that ends in `refs/tags/v` also accepts an image that was signed for another release.

```sh
cosign verify ghcr.io/victoroide/axiom-engine:v0.18.2 \
  --certificate-oidc-issuer https://token.actions.githubusercontent.com \
  --certificate-identity-regexp '^https://github[.]com/Victoroide/axiom-engine/[.]github/workflows/release[.]yml@refs/tags/v0[.]18[.]2$'
```

### Supply chain

Release builds attach SLSA build provenance and an SPDX Software Bill of Materials (SBOM) to published container images. Vulnerability scanners read the version of the service from its binary in the image; images up to 0.11.0 do not have it there, so compare their tag with the published security advisories yourself.

## Release archives

Published GitHub releases attach archives for `linux/amd64`, `linux/arm64`, and `darwin/arm64` alongside container images.

Each release attaches:
- `axiom-engine_<version>_<os>_<arch>.tar.gz`: platform archives containing `axiom-server`, `axiom-server-launch`, `LICENSE`, `THIRD_PARTY_LICENSES` (the names, versions and license texts of the Go code in the binary), and `README.md`. The image has both license files in `/app`. `<version>` omits the release tag's leading `v`.
- `checksums.txt`: SHA-256 digests of all three archives.
- `checksums.txt.sigstore.json`: Cosign keyless signature bundle verifying `checksums.txt`.
- `axiom-engine_<version>.sigstore.json`: Sigstore bundle containing SLSA build provenance and verification material for all three archives.
- `axiom-engine_<version>.intoto.jsonl`: DSSE envelope extracted from the Sigstore provenance bundle as a single JSON line.

### Verify a release

The examples use version 0.18.2. Replace it with the release you install. On arm64, write `linux_arm64` for `linux_amd64` in every command.

The checks need `gh` 2.49 or later, the first release with `gh attestation` (the Debian 13 package is 2.46.0 and answers `unknown command "attestation"`), `cosign` v3 or later (from the release page of the Sigstore project; check the file against its `cosign_checksums.txt`) and `curl`. `openssl` is needed for the token in the examples. The archive itself needs only `tar` and `sha256sum`.

To download the release assets using the GitHub CLI:

```sh
gh release download v0.18.2 --repo Victoroide/axiom-engine \
  --pattern 'axiom-engine_*.tar.gz' \
  --pattern 'checksums.txt*' \
  --pattern 'axiom-engine_0.18.2.sigstore.json' \
  --pattern 'axiom-engine_0.18.2.intoto.jsonl'
```

`gh release download` and `gh attestation verify` need `gh auth login` or `GH_TOKEN`, even though the repository is public. Without a GitHub account, open the release page of the tag, copy the link of each file you need and download it with `curl -fLO <link>`. `sha256sum -c` and the `cosign` commands work on these files in the same way; `cosign verify-blob-attestation` replaces `gh attestation verify`.

When validating against the complete checksum list, ensure all archives are downloaded, then verify their checksums:

```sh
sha256sum -c checksums.txt
```

(Use `shasum -a 256 -c checksums.txt` on macOS). If you downloaded only one archive, add `--ignore-missing`.

Authenticate the checksums file using Cosign keyless verification against the workflow identity, substituting the exact escaped release tag:

```sh
cosign verify-blob \
  --bundle checksums.txt.sigstore.json \
  --certificate-identity-regexp '^https://github[.]com/Victoroide/axiom-engine/[.]github/workflows/release[.]yml@refs/tags/v0[.]18[.]2$' \
  --certificate-oidc-issuer https://token.actions.githubusercontent.com \
  checksums.txt
```

Verify build provenance for an archive against the repository attestations using the GitHub CLI:

```sh
gh attestation verify axiom-engine_0.18.2_linux_amd64.tar.gz --repo Victoroide/axiom-engine \
  --cert-identity 'https://github.com/Victoroide/axiom-engine/.github/workflows/release.yml@refs/tags/v0.18.2'
```

Without `--cert-identity` the command proves that this repository built the file, not which release.

Verify the archive against the attached Sigstore provenance bundle using Cosign, substituting the release tag:

```sh
cosign verify-blob-attestation \
  --bundle axiom-engine_0.18.2.sigstore.json \
  --type https://slsa.dev/provenance/v1 \
  --certificate-identity "https://github.com/Victoroide/axiom-engine/.github/workflows/release.yml@refs/tags/v0.18.2" \
  --certificate-oidc-issuer https://token.actions.githubusercontent.com \
  axiom-engine_0.18.2_linux_amd64.tar.gz
```

Verify signatures, checksums, and provenance before extracting or running any release archive.

Three results look like other faults:
- A successful `gh attestation verify` exits with 0. In a script or with its output sent to a file it prints nothing; in a terminal it prints `Verification succeeded`.
- `HTTP 404` from `gh attestation verify` means that GitHub knows no provenance for the digest of this file, so the file is not the release archive. Download it again.
- `invalid signature when validating ASN.1 encoded signature` from `cosign verify-blob` means that `checksums.txt` differs from the signed file. Download it again.

### Run an archive

Extract the matching platform archive and navigate into its directory:

```sh
tar -xzf axiom-engine_0.18.2_linux_amd64.tar.gz
cd axiom-engine_0.18.2_linux_amd64
```

On macOS, a browser marks each file it downloads, and the system can then refuse to start the extracted programs. If your archive passed [the checks](#verify-a-release), remove the mark from the extracted directory only: `xattr -dr com.apple.quarantine ../axiom-engine_0.18.2_darwin_arm64`.

Export the token and the settings of your provider and start `./axiom-server`, as in [Run an extracted archive](../README.md#run-an-extracted-archive).

- **Certificates:** the program uses the trust store of the system. A minimal Linux host needs its package of CA certificates (`ca-certificates` on Debian and Alpine), or every call to an `https://` address fails.
- **Names:** on Linux, the program reads `/etc/hosts` and asks the DNS servers in `/etc/resolv.conf` itself. A name that only another service of the system knows, such as mDNS (`.local`) or LDAP, is not found.
- **Old configurations:** `axiom-server-launch` starts the program beside it with the same arguments. Name `axiom-server` instead, because a later release leaves the script out. An archive up to 0.14.0 needs its script: it also finds the library in that archive.

The binary health probe tests liveness against `/livez`, inheriting the exported environment:

```sh
./axiom-server healthcheck
```

`healthcheck` reads the same settings as the server, `PORT` and the token included, and fails with an error if one is missing or differs: with the server on `PORT=9090`, the probe needs `PORT=9090` too. From another shell, `curl http://127.0.0.1:9090/livez` needs no setting.

`./axiom-server help` lists all commands, and `./axiom-server version` prints the version.

`SIGTERM` starts a [graceful shutdown](#graceful-shutdown). The process exits with status 0 when in-flight requests finish before the deadline.

### Run an archive as a service

A service manager starts the program without the environment of your shell and often without a usable home directory. `axiom-server` needs neither. This example for systemd has the archive in `/opt/axiom-engine`. It was run on Debian 13 with an earlier release, whose start command was `axiom-server-launch`. Run the first commands in the directory where you extracted the archive. The settings go into a file that only root can read, because it holds the token and your provider key. systemd reads it before it starts the service as the user `axiom`, which has no login and no home directory:

```sh
sudo useradd --system --no-create-home --shell /usr/sbin/nologin axiom
sudo cp -r axiom-engine_0.18.2_linux_amd64 /opt/axiom-engine
sudo install -d -m 700 /etc/axiom
sudo install -m 600 /dev/null /etc/axiom/axiom.env
printf 'AXIOM_INTERNAL_TOKEN=%s\n' "$(openssl rand -hex 32)" | sudo tee -a /etc/axiom/axiom.env >/dev/null
```

Add the other settings to `/etc/axiom/axiom.env`, one `NAME=value` on each line, without `export` and without quotes. A file that `GRAPH_FILE` names must be readable by the user `axiom` and lie outside `/etc/axiom`, `/home`, `/root` and `/tmp`, which the service cannot read. Then write the unit, start it and probe it:

```sh
sudo tee /etc/systemd/system/axiom-engine.service >/dev/null <<'EOF'
[Unit]
Description=Axiom Engine
After=network-online.target
Wants=network-online.target

[Service]
User=axiom
Group=axiom
EnvironmentFile=/etc/axiom/axiom.env
ExecStart=/opt/axiom-engine/axiom-server
Restart=on-failure
RestartSec=2
TimeoutStopSec=65
NoNewPrivileges=true
ProtectSystem=strict
ProtectHome=true
PrivateTmp=true
PrivateDevices=true
ProtectKernelTunables=true
ProtectKernelModules=true
ProtectControlGroups=true
RestrictSUIDSGID=true
RestrictAddressFamilies=AF_INET AF_INET6 AF_UNIX
LockPersonality=true
MemoryDenyWriteExecute=true
CapabilityBoundingSet=
SystemCallFilter=@system-service

[Install]
WantedBy=multi-user.target
EOF
sudo systemctl daemon-reload
sudo systemctl enable --now axiom-engine
curl --retry 5 --retry-connrefused http://127.0.0.1:8080/livez
```

- **Network:** without `HTTP_BIND_ADDR`, the service listens on `PORT` on every address of the host. It has no TLS, and every request carries the token, so put a reverse proxy with TLS in front of it and list the proxy in `TRUSTED_PROXIES`. Then set the [address](#address-of-the-http-api) in `/etc/axiom/axiom.env`:
  - Proxy on the same host: `HTTP_BIND_ADDR=127.0.0.1`. Other hosts cannot reach the port.
  - Proxy on another host: the address of a private interface, such as `HTTP_BIND_ADDR=10.0.0.5`. Let only the proxy reach the port in the firewall. The token crosses this network without TLS, so it must be one that you trust.
- **Stop time:** after a stop request, systemd ends the process with `SIGKILL` once `TimeoutStopSec` has passed. Keep it at or above `SHUTDOWN_DRAIN_DELAY + SHUTDOWN_TIMEOUT + 5` seconds, as in [Graceful shutdown](#graceful-shutdown). The 65 seconds fit the defaults, so raise it together with either setting or with `REQUEST_TIMEOUT`, which raises the default of `SHUTDOWN_TIMEOUT`.
- **Crash:** `Restart=on-failure` starts the service again after 2 seconds when the process is killed or exits with an error. It does not after `systemctl stop` or a clean exit.
- **Reload:** without `GRAPH_RELOAD_ENABLED=true`, `SIGHUP` stops the service, so the unit has no `ExecReload`. With it, add `ExecReload=/bin/kill -HUP $MAINPID` under `[Service]` and run `sudo systemctl daemon-reload`. `sudo systemctl reload axiom-engine` then publishes the changed `GRAPH_FILE` and writes `graph.reload` to the journal (see [Curriculum rollout](operations.md#curriculum-rollout)).
- **Restrictions:** the unit ran with all of them, answering `/livez`, `/readyz` and a study order request. A plan that calls a model provider was not tried under them, so check each restriction that you add with your provider.
- **Checks and logs:** use `curl` on `/livez` at the address in `HTTP_BIND_ADDR` (`127.0.0.1` when it is unset) as the probe, because `healthcheck` needs the settings of the service. `journalctl -u axiom-engine` shows the [log records](#log-format).
- **New version:** stop the service and move `/opt/axiom-engine` aside before you copy the new directory there. `cp -r` into an existing directory puts the new one inside it, and the service keeps running the old version.

## Kubernetes

This example runs two replicas behind a service inside the cluster. Create the secret first. It holds the token for your callers:

```sh
kubectl create secret generic axiom-engine \
  --from-literal=AXIOM_INTERNAL_TOKEN="$(openssl rand -hex 32)"
```

Save this as `axiom-engine.yaml`. Replace the three `LLM_` settings with those of your [provider](configuration.md#model-provider-settings), and put its API key into the same secret, with one more `--from-literal` in the command above. The name depends on the provider: `LLM_API_KEY` for `openai-generic` as in this example, `OPENAI_API_KEY` for `openai`. The service does not read the key of another provider.

```yaml
apiVersion: apps/v1
kind: Deployment
metadata:
  name: axiom-engine
spec:
  replicas: 2
  selector:
    matchLabels:
      app: axiom-engine
  template:
    metadata:
      labels:
        app: axiom-engine
    spec:
      terminationGracePeriodSeconds: 70
      automountServiceAccountToken: false
      securityContext:
        runAsNonRoot: true
        seccompProfile:
          type: RuntimeDefault
      containers:
        - name: axiom-engine
          image: ghcr.io/victoroide/axiom-engine:v0.18.2
          ports:
            - containerPort: 8080
          envFrom:
            - secretRef:
                name: axiom-engine
          env:
            - name: SHUTDOWN_DRAIN_DELAY
              value: 5s
            - name: GOMEMLIMIT
              value: 384MiB
            - name: LLM_PROVIDER
              value: openai-generic
            - name: LLM_MODEL
              value: my-model
            - name: LLM_BASE_URL
              value: http://model:8000/v1
          livenessProbe:
            httpGet:
              path: /livez
              port: 8080
          readinessProbe:
            httpGet:
              path: /readyz
              port: 8080
          resources:
            requests:
              cpu: 100m
              memory: 128Mi
            limits:
              memory: 512Mi
          securityContext:
            allowPrivilegeEscalation: false
            readOnlyRootFilesystem: true
            capabilities:
              drop:
                - ALL
---
apiVersion: v1
kind: Service
metadata:
  name: axiom-engine
spec:
  selector:
    app: axiom-engine
  ports:
    - port: 80
      targetPort: 8080
```

```sh
kubectl apply -f axiom-engine.yaml
kubectl rollout status deployment/axiom-engine
```

Two numbers matter most for the requests that arrive or run during an update:

- **`SHUTDOWN_DRAIN_DELAY`, 5 seconds:** Kubernetes sends the stop signal and takes the pod out of the service at the same time, so new connections still reach the pod for a moment. With the default of `0s` it no longer listens by then: in three restarts under 150 requests per second, 88 of 3,674 requests failed. From 1 second on none failed, but the last new connection came up to 0.96 seconds after the signal. 5 seconds leave room for a slower cluster.
- **`terminationGracePeriodSeconds`, 70 seconds:** after this time Kubernetes kills the process. It is the drain delay of 5 seconds, the default `SHUTDOWN_TIMEOUT` of 60 and a reserve of 5, as in [Graceful shutdown](#graceful-shutdown). With the 30 seconds that Kubernetes allows by default, a plan that took 40 seconds was cut off, and its client got a closed connection instead of an answer. If you raise the drain delay, `SHUTDOWN_TIMEOUT` or `REQUEST_TIMEOUT`, raise this number by the same amount.

- **Memory, 512 MiB:** one replica needs far less for a few callers, so the request is 128 MiB. The limit leaves room for many open connections and several large plans at the same time, and for the plans that are stored for a retry. Kubernetes ends a pod that goes above its limit, and the plans that run in it are lost. `GOMEMLIMIT` is three quarters of the limit. If you change one, change the other.

The times were measured with version 0.15.0 on Kubernetes 1.37, with one node and clients inside the cluster. A load balancer outside the cluster can take longer to notice that a pod stops. Then raise both numbers.

- **Wrong setting:** a new pod that refuses its settings never becomes ready, and the old pods keep answering. `kubectl rollout status` then waits, by default for 10 minutes, and ends with an error. `server.failed` in the log of the new pod names the setting.
- **Memory:** a pod used about 14 MB at rest and 46 MB with 10,000 stored plans of one topic. Longer plans need more: see [Production settings](#production-settings).
- **Callers:** they reach port 80 of the service `axiom-engine` inside the cluster and send the token of the secret as `Authorization: Bearer <token>`. This way has no TLS, and without a network policy every pod of the cluster can open it. Let only your callers in, and put an ingress with TLS in front for callers outside the cluster.
- **Two replicas:** without `REDIS_URL`, each pod counts rate limits and stores plans for itself. See [Replicas and shared storage](#replicas-and-shared-storage).

## Upgrade

1. See which version runs: `version` in the record [`server.started`](#log-format), or `axiom-server version`. Versions up to 0.6.0 have neither, so look at the image tag or the name of the archive. An image that Compose built shows `dev`: run `git describe --tags` in the clone.

2. In the [changelog](../CHANGELOG.md), read **Upgrade considerations** of every version after yours, up to the new one. Start with the oldest.
   - Not every version has them, and some actions stand only under **Changed** or **Fixed**. The notes of 0.6.0, for example, say there what to check in a copy of `.env.example`.
   - A test that compares the whole MCP tool list needs only the list of the version you end with; you can skip the notes about the tool list of the versions in between.

3. With `GRAPH_FILE`, run [`validate-graph`](knowledge-graph.md#validating-a-curriculum) of the new version on your file. With Compose, first check out the tag of the new version, then run `docker compose run --rm --build axiom-engine validate-graph <path in the container>`. Without `--build`, the old image checks the file.

4. Start the new version beside the old one, with the same settings and another port. With `REDIS_URL`, both share limits and plan records, so read [Upgrade and rollback](#upgrade-and-rollback) first.
   - Archive: in the new directory, run `PORT=8081 ./axiom-server`.
   - Image: use your `docker run` options with the new image tag, another name and `-p 127.0.0.1:8081:8080`.
   - Compose: check out the tag of the new version and run `docker compose run --rm --build -p 127.0.0.1:8081:8080 axiom-engine`. The running service stays as it is, but the build replaces its image, so the next `docker compose up` starts the new version.
   - `mcp-http`: change `MCP_BIND_ADDR` and `MCP_METRICS_ADDR` instead. In Docker, change `--ip` and the host port in `-p` too.
   - `axiom-server mcp`: it has no port. Change the paths or the image in the [client configuration](mcp.md#client-configuration), restart the client, and skip the next two steps.

5. A refused setting ends the start with exit code 1, and `server.failed` names it. Otherwise [`/readyz`](#probes) answers 200 `{"status":"ok"}` on the new port. Pick a port that no program uses: on macOS, a program that listens only on IPv4, such as on 127.0.0.1 or 0.0.0.0, does not stop the start, and a request to that port can reach it instead. `mcp-http` has no `/readyz`: request its metadata under the public host name, for example with `curl --connect-to mcp.example:443:192.0.2.10:8444 https://mcp.example/.well-known/oauth-protected-resource/mcp`. Startup does not call the model provider: to find a wrong key or model, run `check-model` of the new version with the same settings, which makes [one model call](configuration.md#model-provider-settings).

6. With a proxy that knows both versions, go on with [Without a lost request](#without-a-lost-request). Otherwise stop the trial, then the old version, and start the new one on the usual port. With Compose, `docker compose up -d` does the last two. Requests fail between the stop and the start. Stop a container with `docker stop -t 65`, not `docker rm -f`, so that running plans can finish, also in a container that was started with a shorter stop time. Keep the old archive or image.

To go back, stop the new version and start the old one. Before that, with `REDIS_URL` read the warning in [Upgrade and rollback](#upgrade-and-rollback), and if the curriculum has [approved links](knowledge-graph.md#approved-links), put back the file without them: a version before 0.9.0 does not start with such a file. Versions up to 0.11.0 do not start with [approved explanations](knowledge-graph.md#approved-explanations) either (see [Curriculum rollout](operations.md#curriculum-rollout)). With Compose, check out the old tag and run `docker compose up -d --build`. The old version ignores settings that it does not know. Start an archive up to 0.14.0 with `axiom-server-launch`.

### Without a lost request

For this you need a reverse proxy in front that knows both ports and tries the other one when a connection is refused. In Caddy 2, write this into the block of the site:

```
reverse_proxy 127.0.0.1:8080 127.0.0.1:8081 {
	health_uri /readyz
	health_interval 1s
	lb_try_duration 3s
	lb_try_interval 250ms
}
```

In nginx, give each `server` in the `upstream` the setting `max_fails=0`, as in `server 127.0.0.1:8080 max_fails=0;`. Otherwise nginx leaves a port out for 10 seconds after a refused connection, even if the new version already answers there.

When the new version answers on its port, stop only the old one, as in step 6. The new one stays where it is, and the next update uses the free port.

List the proxy in [`TRUSTED_PROXIES`](configuration.md#server-settings), because otherwise all callers share one IP budget. Caddy sends their addresses itself. nginx needs `proxy_set_header X-Forwarded-For $proxy_add_x_forwarded_for;`.

This was tested with 0.17.1 and 0.18.0 and requests that need no model. In ten changes under load, none of 16,734 requests failed with Caddy, and the slowest took one second. With nginx, none of 20,139 failed. With only the addresses in the Caddy example, 28 % failed.

Without `REDIS_URL`, the new version starts with empty rate limits and without the stored plans of the old one, so a retry with the same `Idempotency-Key` is a new request.

## Operating notes

### Choosing a curriculum

By default, the server loads an embedded seed curriculum of 23 concepts. The container image bundles a larger computer science curriculum (130 concepts) located at `/usr/share/axiom-engine/graphs/computer-science.json`, owned by `root:root` and readable by the non-root runtime user.

To run the container with the bundled curriculum (`axiom-engine:local` is the image that you [built](#build-stages); the published one works too):

**Warning:** `AXIOM_AUTH_DISABLED=true` accepts every request. Keep the port on loopback, use it only for a trial and stop the service afterwards: a web page that is open in a browser on the same computer can reach it too.

```sh
docker run --rm -p 127.0.0.1:8080:8080 \
  -e AXIOM_AUTH_DISABLED=true \
  -e AWS_REGION=us-east-1 \
  -e GRAPH_FILE=/usr/share/axiom-engine/graphs/computer-science.json \
  axiom-engine:local
```

Include AWS provider credentials (`AWS_ACCESS_KEY_ID`, `AWS_SECRET_ACCESS_KEY`) when generating plans.

To validate the bundled curriculum file directly using the container binary:

```sh
docker run --rm axiom-engine:local validate-graph /usr/share/axiom-engine/graphs/computer-science.json
```

To reload a curriculum in a running container, mount its directory and set `GRAPH_FILE` to the path inside that mount. Stage and rename the replacement on the host, then send `docker kill --signal=HUP <container>` to each replica started with `GRAPH_RELOAD_ENABLED=true`. A file mounted alone does not follow the rename, and the old curriculum stays. [Curriculum rollout](operations.md#curriculum-rollout)

### Log format

The service writes structured JSON logs with the Go standard library `log/slog` package to standard output, and `axiom-server mcp` to standard error. `LOG_LEVEL` sets the level (`debug`, `info`, `warn` or `error`).

The JSON logger is configured before the service validates its configuration. It starts at `INFO` and switches to the configured `LOG_LEVEL` once configuration is loaded. If configuration parsing, AWS retry validation, health checks or server initialization fail, the process logs a single `ERROR` record `server.failed` containing `error` and exits with code 1:

```json
{"time":"2026-11-02T22:40:57.539156-04:00","level":"ERROR","msg":"server.failed","error":"PORT must be an integer between 1 and 65535"}
```

When the service starts successfully, it emits `server.started` and `server.listening`, in that order, before it serves requests (subject to `LOG_LEVEL`). With curriculum reload enabled, a `graph.reload` record reports the initial revision before these records. `server.started` alone does not mean success: the service checks Redis and opens its port after it. If one of them fails, `server.failed` follows instead of `server.listening`.

1. `server.started`: reports operational settings and graph metadata while omitting sensitive tokens and secret material. The last two bullets name the fields that the MCP commands ignore and leave out. Fields include:
   - `version`: version of this build, such as `v0.18.2`. A build from an untagged commit shows the commit in it, and a build without version data, such as the image that Docker Compose builds from the source, shows `dev`. An image build takes the version from its build argument `VERSION`. `axiom-server version` prints the same value, and MCP clients see it as the server version. Every command that writes the record has it.
   - `port`: HTTP listener port string.
   - `auth`: authentication configuration (`token`, `token+previous`, `verified`, `verified+untyped` with [tokens without a type](configuration.md#tokens-without-a-type), or `disabled`).
   - `llm_provider`: configured reasoning model provider (`aws-bedrock`, `openai`, `anthropic`, `google-ai`, `ollama`, or `openai-generic`).
   - `llm_model`: configured model identifier string.
   - `swagger_enabled`: boolean indicating whether Swagger documentation routes are active.
   - `metrics_enabled`: boolean indicating whether Prometheus metrics exposition is active.
   - `rate_limit_max`: sliding-window request limit.
   - `rate_limit_window`: rate limit sliding-window duration as a Go duration string.
   - `request_timeout`: request execution timeout duration string.
   - `llm_timeout`: maximum wait for an individual planner result as a Go duration string.
   - `llm_queue_timeout`: queue acquisition timeout duration string.
   - `shutdown_timeout`: graceful shutdown drain timeout duration string.
   - `shutdown_drain_delay`: pre-shutdown listener drain delay duration string.
   - `llm_max_concurrency`: maximum concurrent in-flight LLM calls.
   - `llm_max_output_tokens`: maximum tokens of one model reply.
   - `llm_reasoning_effort`: [reasoning effort](configuration.md#reasoning-effort) in use; `default` leaves it to the model.
   - `max_failed_topics`: maximum accepted unique failed topics.
   - `cors_origins_count`: integer count of allowed CORS origins.
   - `trusted_proxies_count`: integer count of configured trusted proxies.
   - `graph_source`: curriculum graph origin (`embedded` or `file`).
   - `graph_tuples`: count of loaded curriculum graph tuples.
   - `approved_links`: count of [approved links](knowledge-graph.md#approved-links) in the curriculum.
   - `approved_explanations`: count of topics with an [approved explanation](knowledge-graph.md#approved-explanations) in the curriculum.
   - `aws_region_source`: with explicit region validation enabled, `AWS_REGION`. In default Bedrock mode, `AWS_REGION`, `AWS_DEFAULT_REGION`, `profile:<name>` or `""` from static inspection. Empty for other providers.
   - `axiom-server mcp` leaves out `port`, `auth`, `swagger_enabled`, `metrics_enabled`, `rate_limit_max`, `rate_limit_window`, `shutdown_drain_delay`, `cors_origins_count` and `trusted_proxies_count`.
   - `axiom-server mcp-http` leaves out `port`, `swagger_enabled`, `shutdown_drain_delay` and `cors_origins_count`. There `auth` is always `verified` or `verified+untyped`, and `metrics_enabled` is `true` only when `MCP_METRICS_ADDR` serves metrics. The record holds no address, host or key. After this record it writes `mcp.listening` instead of `server.listening`.

```json
{"level":"INFO","msg":"server.started","version":"v0.18.2","port":"8080","auth":"token","llm_provider":"aws-bedrock","llm_model":"amazon.nova-micro-v1:0","swagger_enabled":true,"metrics_enabled":false,"rate_limit_max":50,"rate_limit_window":"1m0s","request_timeout":"55s","llm_timeout":"45s","llm_queue_timeout":"2s","shutdown_timeout":"1m0s","shutdown_drain_delay":"0s","llm_max_concurrency":16,"llm_max_output_tokens":4096,"llm_reasoning_effort":"default","max_failed_topics":10,"cors_origins_count":0,"trusted_proxies_count":0,"graph_source":"embedded","graph_tuples":20,"approved_links":0,"approved_explanations":0,"aws_region_source":"AWS_REGION"}
```

In default Bedrock mode, an empty `aws_region_source` produces the `llm.region.unresolved` warning at `WARN`, subject to `LOG_LEVEL`. Set `BEDROCK_REQUIRE_EXPLICIT_REGION=true` to require `AWS_REGION` before startup can succeed. See [Region Resolution](configuration.md#region-resolution).

```json
{"level":"WARN","msg":"llm.region.unresolved","instance_metadata":"enabled","detail":"instance metadata may still supply a region"}
```

The `instance_metadata` field reports `disabled` when `AWS_EC2_METADATA_DISABLED=true`, or `enabled` otherwise.

If a variable that begins with `BAML_` is set, the servers write `settings.unused` at `WARN` with a sorted list of the names in `names`, never their values. Releases up to 0.14.0 read these variables. They have no effect now, so remove them.

```json
{"level":"WARN","msg":"settings.unused","names":["BAML_LIBRARY_PATH","BAML_LOG"]}
```

2. `server.listening`: emitted after the TCP socket binds:

```json
{"level":"INFO","msg":"server.listening","address":"[::]:8080","listener":"fiber"}
```

Requests that reach the application produce an `http.access` log record with these fields:
- `request_id`: the client's `X-Request-ID` when it matches `^[A-Za-z0-9._:-]{1,128}$`, otherwise a generated 43-character URL-safe token. For a method that the router does not know, such as `PROPFIND`, the generated value is a UUID.
- `method`: HTTP method of the request, for example `GET` or `POST`, or `_OTHER` for a name that is no standard method.
- `path`: the matched route template or `unmatched` when no route was resolved. This applies in every authentication mode and keeps learner identifiers from request paths out of access logs.
- `status`: HTTP response status code. When the client resets the connection before its request is complete, no answer arrives and the record shows 400.
- `duration_ms`: processing duration in milliseconds. For streaming routes the record is emitted when the stream ends, and the duration covers the full connection until the stream closes.
- `ip`: client IP address resolved according to proxy configuration.
- `reason`: only with status 429. It names the budget that ran out, `address` for the budget of the client IP or `tenant` for the quota of the tenant. The answer to the caller is the same for both. [Remote MCP endpoint](operations.md#remote-mcp-endpoint) records the same field in `mcp.access`.
- `token_check`: only with status 401 in verified mode. It names the first check that the access token did not pass, by the word at each [access token requirement](configuration.md#access-token-requirements), or `missing` if the request does not have exactly one Bearer token and no other credential. The answer to the caller is the same for all. `mcp.access` has the same field, but there a request with several credentials gets 400 without it.
- `client_disconnected`: true when the opt-in listener observes peer cancellation or an SSE write or flush fails. For HTTP/1 it can record a TCP write-half close while the client still reads the response. A server body read timeout records its 408 status without this field.

Each recovered panic emits one `ERROR` record with `error_class="internal_error"`, the HTTP or MCP `request_id`, capped at 128 bytes, and `trace_id` and `span_id` when available:

- `planner.panic`: the model call panicked.
- `panic.recovered`: an HTTP handler, which returns HTTP 500 `internal_error`, an event stream, an MCP tool, or a topic outside its planner call panicked.

Standard JSON lines for these records are at most 1024 bytes including the newline. They omit the recovered value and contain zero stack frames. For the responses, see [Planner Panics](operations.md#planner-panics).

Each dispatched model call that fails emits one `WARN` record `planner.failed`, on both the HTTP API and MCP. The plan can [still succeed](architecture.md#second-try-of-a-topic). The record never includes provider text, prompts, or replies. Its fields are `request_id`, `topic` capped at 128 characters, `duration_ms`, and:

- `outcome`: `throttled`, `unavailable`, `rejected`, `invalid_output`, `deadline`, or `error`.
- At most one detail: `reason` (`connection`, `credentials`, `proxy`, `tls`, `token_limit`, `unfinished_reply`, or `unreadable_reply`), `exception` (one of the known Bedrock exception names), or `status` (the provider HTTP status when neither of these applies). With the reason `proxy`, `status` is the HTTP status with which a proxy refused to open the connection to an `https://` model address, and nothing else of its answer is logged. The outcome follows that status: `throttled` for 429, `unavailable` for 408 and 5xx, and `rejected` for every other one.

Canceled calls, recovered panics, queue timeouts, calls rejected by an open circuit breaker, and replies that omit a requested topic write no `planner.failed`.

Other records of a failed or changed plan, each with a `request_id`:

- `request.failed`, for pipeline and upstream failures: `error_class` and, when known, `topic` capped at 128 characters. Its level follows the HTTP status: `ERROR` for 500, 502 and 504, `WARN` for 503, and `INFO` below 500. It omits upstream prompt content and error dumps.
- `stage.validation`, one warning for each case: `items_dropped` when hallucinated topics of the planner are dropped, `topic` when a requested topic has no usable item, and `prerequisites_missing`, a count, when the plan leaves out prerequisites that were requested from the model.
- `stage.output`, a warning: `resources_dropped` when the output policy drops resources.

In verified mode and in `axiom-server mcp-http`, each failed key refresh emits an `auth.key_refresh_failed` record, at most one every 30 seconds per process. Its level is `WARN` while cached keys are usable and `ERROR` when none are. It omits the key set URL, the issuer, key IDs and tokens, and contains:
- `error_class`: `timeout`, `connection` (no connection opened), `proxy` (a proxy refused to open the connection), `tls` (a connection opened but the TLS handshake failed, for example because the certificate cannot be verified), `status` (an HTTP status other than 200) or `key_set` (not a valid key set, or one without a usable key).
- `keys_valid_seconds`: how long the cached keys remain usable, `0` without usable keys.
- `status`: the HTTP status of the key set URL for the class `status`, or of the proxy for the class `proxy`.

```json
{"level":"WARN","msg":"auth.key_refresh_failed","error_class":"status","keys_valid_seconds":300,"status":502}
```

While the Redis client cannot open a connection, it reports each failed attempt, and the service writes these reports as `redis.client_failed` records at `WARN`, at most one every 30 seconds per process. A record holds `error_class` (`timeout`, `tls`, `connection` or `other`) and `suppressed`, the number of reports since the last record, if there were any. It omits the address of Redis, the user and the password.

```json
{"level":"WARN","msg":"redis.client_failed","error_class":"connection","suppressed":41}
```

Each request that Redis could not decide or store emits a `storage.failed` record at `ERROR`. It omits the text of the error, the keys and the user, and contains:
- `operation`: what the service wanted from Redis, for example `rate_limit.consume`.
- `error_class`: `permission` (the user of `REDIS_URL` may not run a command or use a key), `auth` (the password is missing or wrong), `memory` (Redis is full), `read_only` (the server is a replica), `refused` (any other error that Redis answered), `timeout`, `tls`, `connection` (no connection opened, or it was closed) or `other`, for example for a stored plan that cannot be read.

```json
{"level":"ERROR","msg":"storage.failed","operation":"rate_limit.consume","error_class":"permission"}
```

When a termination signal initiates graceful shutdown, the server emits an `INFO` record `server.shutdown_started` containing:
- `signal`: signal name string (`terminated`, `interrupt` or `hangup`).
- `timeout`: configured shutdown budget as a Go duration string (for example, `"1m0s"`).

```json
{"level":"INFO","msg":"server.shutdown_started","signal":"terminated","timeout":"1m0s"}
```

This record includes standard `time`, `level`, and `msg` fields and is suppressed when `LOG_LEVEL` is set to `warn` or `error`.

### Probes

The service provides unauthenticated health probe endpoints:
- `GET /livez`: Liveness probe. Returns HTTP 200 `{"status":"ok"}` when the HTTP server is operational, including during shutdown draining.
- `GET /readyz`: Readiness probe. Returns HTTP 200 `{"status":"ok"}` when the server is ready to accept traffic. Flips to HTTP 503 `{"status":"draining"}` as soon as a shutdown signal arrives.
- `GET /health`: Backwards-compatible alias for `/livez`.

```sh
curl http://127.0.0.1:8080/livez
curl http://127.0.0.1:8080/readyz
```

Both probes check local process state only. They call no upstream dependency, bypass rate limiting and do not evaluate authorization headers. For full endpoint details, see [API reference](api.md).

The CLI subcommand `axiom-server healthcheck` queries `http://<address>:<PORT>/livez`, where `<address>` is `HTTP_BIND_ADDR`, or `127.0.0.1` when that is unset, `0.0.0.0` or `::`, with a 3-second timeout. It reads and checks the same settings as the server first, so a missing token or another `PORT` than the server's makes it fail too. It exits with code 0 on status 200, and with code 1 if the request fails or returns another status. The Docker image uses this command for container health checks, so the container stays healthy while draining.

In Kubernetes, point `livenessProbe` at `/livez` and `readinessProbe` at `/readyz`, and set `SHUTDOWN_DRAIN_DELAY`, so that the pod still answers until the cluster sends it no new connections. [Kubernetes](#kubernetes) has a complete example with values.

If the platform needs an additional pre-stop delay, use native `preStop.sleep`. Do not use an exec hook, because the distroless image contains no shell or `sleep` binary.

### Address of the HTTP API

Unset or empty, `HTTP_BIND_ADDR` lets the HTTP API listen on every address of the host. With an address, it listens there only. The [settings table](configuration.md#server-settings) lists the allowed forms.

- `server.listening` in the log names the address and port that are open.
- An address that the host does not have stops the start with `bind: cannot assign requested address`.
- `mcp-http` has its own setting, `MCP_BIND_ADDR`, and `mcp` opens no port.

Leave the setting empty in the container image. Compose does so itself and ignores the value in `.env`. Docker decides who reaches the port: `-p 127.0.0.1:8080:8080` publishes it on loopback only. With `HTTP_BIND_ADDR=127.0.0.1` inside the container, the published port does not answer, although the health check passes and Docker shows the container as `healthy`.

### Graceful shutdown

The service captures `SIGINT` and `SIGTERM` signals. With `GRAPH_RELOAD_ENABLED=false` it also captures `SIGHUP`, unless the process was started with that signal ignored, as with `nohup`. On receipt of the first signal:
1. The server restores the default behavior of `SIGINT` and `SIGTERM` synchronously, then emits a `server.shutdown_started` record (see [Log format](#log-format)) and cancels the serving context.
2. The server enters the draining state. `/readyz` immediately returns HTTP 503 `{"status":"draining"}` so load balancers stop routing new traffic.
3. The TCP listener stays open and keeps serving requests for `SHUTDOWN_DRAIN_DELAY`. `/livez` keeps returning HTTP 200.
4. After `SHUTDOWN_DRAIN_DELAY` elapses, the server closes the TCP listener to reject new connections.
5. Active requests drain within `SHUTDOWN_TIMEOUT` (see [configuration](configuration.md)). One second before the shutdown deadline, the server cancels in-flight request contexts to reserve time for sending responses. With `HTTP_LISTENER=net-http` it does so 1.8 seconds before the deadline, because closing HTTP/2 connections takes longer. Requests that complete before cancellation keep their normal response. Requests interrupted by cancellation return HTTP 503 `service_unavailable` with `Retry-After: 1`. An open SSE stream keeps HTTP 200 and ends with an `error` event with `status` 503.
6. The process exits with code 0 once all in-flight requests finish cleanly. If the shutdown deadline expires first, it exits with code 1. With `HTTP_LISTENER=net-http` it first closes the connections that are still open and waits up to one second for their requests to end, so that streams it cuts off are still recorded in `http.access`.

A second `SIGINT` or `SIGTERM` after shutdown begins terminates the process immediately. This includes a second signal that was queued before the default dispositions were restored, for example `SIGTERM` followed immediately by `SIGINT`. The server re-delivers it after restoration, and the process terminates without waiting for graceful shutdown. A `SIGHUP` after shutdown begins is ignored. A `SIGINT` or `SIGTERM` that arrives together with a first `SIGHUP` does not cut the drain.

When two different signals are pending at the same time, either one can count as the first, and the process can terminate immediately. The process can then end before the `server.shutdown_started` record is written.

Set container stop timeouts or Kubernetes `terminationGracePeriodSeconds` to satisfy the shutdown budget formula: `terminationGracePeriodSeconds >= SHUTDOWN_DRAIN_DELAY + SHUTDOWN_TIMEOUT + 5` seconds, plus any additional `preStop` delay. The 30 seconds that Kubernetes allows by default are too short for the default settings, which need 65. The [example](#kubernetes) adds a drain delay.

Docker Compose sets `stop_grace_period: 65s`. With `docker run` or `docker stop`, pass `--stop-timeout 65` or `-t 65`; Docker's default of 10 seconds kills the process before the default budget of 60 seconds ends (with the default `REQUEST_TIMEOUT`). Raise these values when `SHUTDOWN_DRAIN_DELAY + SHUTDOWN_TIMEOUT + 5` exceeds 65 seconds.

### Token rotation

To rotate shared-mode credentials without downtime:

1. Generate a new token meeting complexity requirements (`openssl rand -hex 32`).
2. Deploy the service with the new token configured as `AXIOM_INTERNAL_TOKEN` and the existing token configured as `AXIOM_INTERNAL_TOKEN_PREVIOUS` (see [configuration](configuration.md)).
3. After every replica runs the new configuration, update callers to send the new token. During rotation, requests bearing either token authenticate successfully via `X-Internal-Token` or `Authorization: Bearer` (an explicit `X-Internal-Token` header takes precedence). Requests with missing or invalid credentials return HTTP 401 `unauthorized`.
4. Before removing the previous token, check that no caller still sends it. While requests authenticate with the previous token, each replica logs `auth.previous_token_used` at WARN, with the request's `request_id`, at most once per minute per process. Run every replica with `LOG_LEVEL` at `warn` or lower during the rotation, because at `error` the warning never appears. With `METRICS_ENABLED=true`, every such request also increments `axiom_auth_previous_token_total`.
5. When the counter has stopped increasing and no warning has appeared for more than a minute on every replica, remove `AXIOM_INTERNAL_TOKEN_PREVIOUS` and redeploy.

### Verified access tokens

Configure each HTTP replica with the same trusted issuer, resource audience, HTTPS key set URL, signing algorithms and claim mappings. Leave the shared secrets unset and keep authentication enabled.

```sh
export AXIOM_AUTH_MODE=verified
export AXIOM_AUTH_ISSUER=https://identity.example/issuer
export AXIOM_AUTH_AUDIENCE=https://api.example/axiom
export AXIOM_AUTH_JWKS_URL=https://identity.example/keys
```

Configure the issuer to issue signed access tokens for the API audience, with stable tenant and caller claims and the scopes each client needs. The header `typ` of a token must be `at+jwt`. Many issuers write `JWT` unless you change it, and the service answers such a token with 401 and writes `token_check` `type` into the access record. Turn on `at+jwt` as in the settings for some issuers below. If yours cannot write it, read [Tokens without a type](configuration.md#tokens-without-a-type). For every other 401, `token_check` names [the check that failed](configuration.md#access-token-requirements).

Allow the server to reach the configured key set URL over HTTPS. If its certificate comes from a private authority, name the PEM file of that authority in `SSL_CERT_FILE`, as for [a model provider](configuration.md#connections-to-the-provider). Verified HTTP mode uses zero clock skew: if the clock of the issuer is ahead, the service refuses each new token until its own clock has caught up. Synchronize both clocks.

The server handles the key set as follows:
- It loads keys on demand.
- When a request uses a key from a cached set that is at least five minutes old, it renews the set in the background. The request does not wait.
- It starts refresh attempts at least 30 seconds apart and waits at most two seconds per refresh.
- It expires a cached set after ten minutes. Without an unexpired set that has a usable key it returns HTTP 503 until a refresh succeeds.
- It logs each failed refresh as `auth.key_refresh_failed`. [HTTP authentication](operations.md#http-authentication)

To rotate a signing key, publish the new key with a distinct key ID at least 30 seconds before you issue tokens with it. Six minutes also covers one failed refresh while requests arrive. Keep the existing public key available while clients still use tokens signed with that key.

To withdraw a key, publish a set without it:

- The next successful refresh drops the key: with steady requests about five minutes after the last refresh, and at the latest when the cached set expires after ten minutes.
- To drop it at once, restart every replica after you publish the set.
- If the set has no usable key left, the server drops the old key in the same way, logs `auth.key_refresh_failed` with the class `key_set`, and returns HTTP 503 until a refresh finds a usable key.
- A set that cannot be read does not withdraw a key.

Replay survives token rotation for the same issuer, tenant and caller when the new token retains `plan:generate`. The server checks the scopes in the token presented with each request. Previously issued tokens remain usable until expiration while their signing keys are accepted. Each authentication mode uses a separate replay namespace, including on deployments with shared Redis. [Configuration](configuration.md#verified-http-authentication) · [Route scopes](api.md#verified-mode)

#### Settings for Keycloak

Tested with Keycloak 26.8. The issuer is `https://<host>/realms/<realm>`, and the key set URL is the same address with `/protocol/openid-connect/certs` behind it. The tokens of a new client are refused until it has all of these settings:

1. **Token type:** in the client under **Advanced**, turn on **Use "at+jwt" as access token header type**.
2. **Audience:** in the client under **Client scopes**, open the dedicated scope, whose name ends with `-dedicated`, and add a mapper of the type **Audience**. Its **Included Custom Audience** is the value of `AXIOM_AUTH_AUDIENCE`. A client of `mcp-http` gets the value of `MCP_PUBLIC_URL` instead.
3. **Tenant:** in the same place, add a mapper for the claim `tenant_id` of the type String. For a platform with one tenant, take **Hardcoded claim**. For people, take **User Attribute**, and first create the attribute in the realm settings under **User profile**, because Keycloak drops attributes that it does not know without an error.
4. **Scopes:** create the client scopes `graph:read` and `plan:generate` with **Include in token scope** turned on, and add those that the client needs to it as **Default**.

Leave `AXIOM_AUTH_CLIENT_ID_CLAIM` unset. The `sub` of a client is the ID of its service account and not its client ID, so with `azp` as the claim every token is refused.

To rotate the key, add a key provider to the realm with **Active** turned off and a **Priority** above that of the old one. This publishes the key. Turn **Active** on after the wait that [key rotation](#verified-access-tokens) needs. If the provider is active at once, new tokens can be refused for up to 30 seconds.

#### Settings for Ory Hydra

Tested with Ory Hydra 26.2. It writes the type `JWT` into every token, so the service needs `AXIOM_AUTH_ALLOW_UNTYPED_TOKENS=true`. First read [what this setting asks of you](configuration.md#tokens-without-a-type).

1. **Token form:** set `strategies.access_token` to `jwt`.
2. **Audience:** allow the value of `AXIOM_AUTH_AUDIENCE` at the client, or `MCP_PUBLIC_URL` for a client of `mcp-http`. The client also names it in each token request.
3. **Tenant:** list `tenant_id` in `allowed_top_level_claims`, and let the token hook add the claim.
4. **Scopes:** set `AXIOM_AUTH_SCOPE_CLAIM=scp` for the service.

#### Settings for Microsoft Entra ID

These settings follow the documentation of Entra ID and are not tried. They work for the HTTP API only: the audience is always a client ID, and `mcp-http` needs its URL there. Entra ID writes the type `JWT`, so the service needs `AXIOM_AUTH_ALLOW_UNTYPED_TOKENS=true`. First read [what this setting asks of you](configuration.md#tokens-without-a-type).

1. **Token version:** set `requestedAccessTokenVersion` to 2 in the registration of the service.
2. **Issuer and key set:** take both from the v2.0 configuration of your directory. One service accepts one directory.
3. **Audience:** `AXIOM_AUTH_AUDIENCE` is the client ID of the service.
4. **Tenant:** set `AXIOM_AUTH_TENANT_CLAIM=tid`. For the token of a person, the client also requests `profile`.
5. **Scopes:** for programs, create the app roles `graph:read` and `plan:generate` and set `AXIOM_AUTH_SCOPE_CLAIM=roles`. For people, create scopes with these names and set `AXIOM_AUTH_SCOPE_CLAIM=scp`.

#### Settings for Okta

These settings follow the documentation of Okta and are not tried. Okta writes no type, so the service needs `AXIOM_AUTH_ALLOW_UNTYPED_TOKENS=true`. First read [what this setting asks of you](configuration.md#tokens-without-a-type).

1. **Audience:** create a custom authorization server with the value of `AXIOM_AUTH_AUDIENCE`, or `MCP_PUBLIC_URL` for `mcp-http`.
2. **Tenant:** add a claim `tenant_id` to its access tokens.
3. **Scopes:** add the scopes `graph:read` and `plan:generate`, and set `AXIOM_AUTH_SCOPE_CLAIM=scp` for the service.

#### Amazon Cognito

By the documentation of Cognito, its tokens for programs have no `aud`, so the service refuses them.

### Remote MCP endpoint

Run `axiom-server mcp-http` as its own process or container to serve the MCP tools to remote clients. The default invocation, the HTTP server and `axiom-server mcp` open no remote listener, and stopping the command withdraws remote access.

1. Run the HTTP API in verified mode with `AXIOM_TENANT_QUOTA_ENABLED=true` and one Redis database, as in [Verified access tokens](#verified-access-tokens). Give the endpoint the same issuer, key set, algorithms and claim mappings. `AXIOM_AUTH_AUDIENCE` stays the API's audience.
2. Choose the public URL, for example `https://mcp.example/mcp`, and configure the issuer to issue tokens for that exact resource with `graph:read`, `plan:generate` or both. The URL is the token audience and must differ from the API audience.
3. Issue a certificate for the public host and mount the certificate and key. Set `MCP_TLS_CERT_FILE`, `MCP_TLS_KEY_FILE` and `MCP_PUBLIC_URL`. The service must trust the certificate of the key set URL too. [A private authority](mcp.md#connect-an-assistant-over-https) needs `SSL_CERT_FILE`.
4. Bind a concrete address with `MCP_BIND_ADDR`. Wildcard addresses are rejected. A load balancer or reverse proxy must connect to the TLS listener, send the public host in `Host` and add no unlisted `Origin`. Behind a proxy, list it in `TRUSTED_PROXIES`. Otherwise the service sees only the address of the proxy, and all callers share one IP budget.
5. Add every browser origin that may call the endpoint to `MCP_ALLOWED_ORIGINS`. Without it only the endpoint's own origin and native clients without an `Origin` header are allowed.
6. Start the command. It checks Redis and every setting before it binds. Probe readiness with `GET /.well-known/oauth-protected-resource/mcp` over TLS, which needs no credential and does not use Redis. The image's built-in health check probes the HTTP API port, so start its container with `docker run --no-healthcheck`.

Replicas serve the same public URL and share quota through Redis. The key set rotation steps for verified access tokens apply unchanged. Restart the command to rotate the certificate.

`RATE_LIMIT_MAX` counts every authorized request, so discovery and tool listing count too. A conversation of an assistant sends both first and then one request for each tool call: with three tool calls it costs five requests, so the default of 50 per minute allows ten of them from one address. A class behind one address can run out of budget, and the assistants then answer without the tools. Set `RATE_LIMIT_MAX` for the number of conversations per minute that you expect from one address.

A stopped replica refuses connections at once, so a proxy that does not retry gives the caller an error for each request it sent to that replica. Let it try the other replicas. In Caddy 2, also send the public host with `header_up`, because without it the service answers HTTP 403 for an unexpected host:

```
reverse_proxy https://10.0.0.11:8443 https://10.0.0.12:8443 {
	header_up Host {hostport}
	lb_try_duration 3s
	lb_try_interval 250ms
}
```

The first `SIGINT`, `SIGTERM` or, without curriculum reloads, `SIGHUP` starts the shutdown. `mcp-http` does not use `SHUTDOWN_DRAIN_DELAY`.

1. The listener closes, new tool calls are rejected and admitted calls drain.
2. The server cancels the calls still running 2.1 seconds before `SHUTDOWN_TIMEOUT` ends. They return a `service_unavailable` tool error (`"server shutting down"`).
3. When the timeout ends, the server closes the connections that are still open, for example of a client that reads a large answer slowly. It waits up to one second until these requests are recorded in `mcp.access`, and exits with code 1.

A second `SIGINT` or `SIGTERM` ends the process at once. A later `SIGHUP` is ignored. For metrics, see [Remote MCP metrics](#remote-mcp-metrics). [Remote endpoint](mcp.md#remote-endpoint) · [Configuration](configuration.md#remote-mcp-endpoint)

### Metrics

When `METRICS_ENABLED=true` is configured (see [configuration](configuration.md)), the server exposes Prometheus text exposition at `GET /metrics`. The endpoint requires no authentication token and does not consume API rate limit budget. Restrict access to `/metrics` at the network or reverse-proxy level rather than relying on application authentication.

Scrape configuration example:

```yaml
scrape_configs:
  - job_name: axiom-engine
    metrics_path: /metrics
    static_configs:
      - targets: ['axiom-engine:8080']
```

#### Remote MCP metrics

`axiom-server mcp-http` serves `GET /metrics` on a second listener when `METRICS_ENABLED=true` and `MCP_METRICS_ADDR` are set. Its TLS listener never serves metrics. [Settings](configuration.md#remote-mcp-endpoint) · [Labels](architecture.md#observability)

**Warning:** The metrics listener has no TLS and no authentication. Anyone who can reach it can read traffic volume, token use, and Go and process data. Bind it to loopback or to a private address, and do not publish its port.

```yaml
scrape_configs:
  - job_name: axiom-engine-mcp
    static_configs:
      - targets: ['10.77.0.10:9090']
```

`10.77.0.10` is the container address from [Remote endpoint in Docker](mcp.md#remote-endpoint-in-docker). Replace it and the port with your `MCP_METRICS_ADDR`.

- The response holds no token, issuer, tenant, caller or learner value.
- Scrapes use no request budget and write no access record.
- The listener accepts at most 16 open connections at a time; further connections wait until one closes. A connection without a complete request closes after 10 seconds, an idle one after a minute. A client that holds 16 connections can delay the scraper, so let only the scraper reach the port. Limits for each client of the TLS listener belong in the reverse proxy or firewall.
- An address that cannot be bound stops startup with exit code 1. The `error` of `server.failed` then starts with `metrics listen:`.
- During shutdown the listener answers until admitted tool calls have drained. It then closes every connection at once, so a slow scraper does not delay shutdown.

These log records report the listener:
- `mcp.metrics_listening` at `INFO`: the listener is bound. `address` is its address and port. The record precedes `mcp.listening`.
- `mcp.metrics_off` at `WARN`: `METRICS_ENABLED=true` is set without `MCP_METRICS_ADDR`. `detail` names the missing setting.
- `mcp.metrics_failed` at `ERROR`: the listener stopped while the command was running. `error` is the cause. The endpoint keeps serving tools, so restart the command to restore metrics.

Example Prometheus alert rules for the `axiom-engine` and `axiom-engine-mcp` jobs are in [axiom-engine.rules.yml](../examples/prometheus/axiom-engine.rules.yml). See [Alert rules](operations.md#alert-rules) for how to load and tune them.

### Replicas and shared storage

In deployments running multiple service replicas behind a load balancer, configure `REDIS_URL` with a shared Redis endpoint (`redis://` or TLS `rediss://`) reachable by all instances:

- **Shared quotas**: Replicas share the sliding-window IP rate limit budget (`RATE_LIMIT_MAX` per `RATE_LIMIT_WINDOW`) using an atomic Redis Lua script under key prefix `axiom:rate:`. Quota evaluation uses Redis server time for consistent whole-second window rotation.
- **Shared idempotency records**: Replicas share plan reservations and responses under key prefix `axiom:idempotency:`. Successful responses are cached for `IDEMPOTENCY_TTL`, up to [256 MiB in total](configuration.md#rate-limit-replay-and-storage-settings). A pending reservation is leased for `REQUEST_TIMEOUT + 3s`, so the response TTL does not time out an active reasoning execution, and abandoned reservations expire after a replica fails.
- **Fail-closed availability**: If Redis is unreachable at startup, the process exits 1 after the startup check fails. At runtime, storage errors return HTTP 503 `service_unavailable` with `Retry-After: 1`. The [`storage.failed`](#log-format) log names the operation, such as `rate_limit.consume`, `tenant_quota.consume`, `idempotency.begin`, `idempotency.complete` or `idempotency.abort`, and the reason. Admission resumes when Redis recovers.
- **Local health endpoints**: Health probes (`/health`, `/livez`, `/readyz`) stay process-local and do not query Redis.
- **Tenant quotas**: Shared tenant quotas are off by default. [Tenant quota settings](configuration.md#shared-tenant-quotas)
  - With verified HTTP authentication, set `AXIOM_TENANT_QUOTA_ENABLED=true` on all replicas. Keep policy settings and the Redis database consistent across the rollout.
  - The tenant key uses `axiom:tenant-rate:v1:` followed by a SHA-256 digest of the issuer and tenant, each prefixed with its byte length. Redis evaluates IP then tenant in one atomic operation.
  - Each tenant bucket counts admissions in the current window and adds the previous count weighted by the remaining fraction of the current window, rounded up. This whole-second approximation expires buckets after the end of the following window.

Planner permits and circuit breakers are process-local with shared Redis. See the [replica concurrency budget](operations.md#replica-concurrency-budget) for provider and gateway sizing.

#### Upgrade and rollback

Versions from 0.2.0 on read and write the same plan records, so you can upgrade replicas that share Redis one after the other. This was tried with 0.5.0, 0.7.0 and 0.8.0 beside 0.9.0: requests with one `Idempotency-Key` to both versions gave one plan, and both replayed it. For 0.2.0 to 0.4.0 it follows from the code that stores and reads the records, which has the same format (`plan-v1`) in all of them.

Upgrade these replicas together:
- Replicas of 0.1.1 or earlier, for the reason in the warning below. Upgraded replicas can still replay the records that these replicas wrote, until the TTL of each record ends.
- `mcp-http` replicas, if the new version adds a tool or an argument, or makes an argument optional, as 0.9.0 and 0.10.0 do. See [New fields after an upgrade](mcp.md#new-fields-after-an-upgrade).

Versions up to 0.4.0 use other keys for the IP rate limit. While they run beside a later version, each group counts for itself, so an address can get up to twice `RATE_LIMIT_MAX` requests through in a window. The old keys expire by themselves.

**Warning:** Do not roll a replica back to 0.1.1 or earlier while shared or anonymous plan records written by this version remain in Redis. The earlier reader sends the stored body unchanged, so a retry receives only `items` and `_meta`, without `student_id` and `course_id`.

Before an earlier release serves retries, do one of these:
- Let those records expire after `IDEMPOTENCY_TTL`.
- Give the earlier release a different Redis database.
- Delete the keys under `axiom:idempotency:` after new keyed requests stop and pending reservations expire.

Draining or isolating the records ends replay for them. A retry with the same `Idempotency-Key` then runs a new model inference.

### Text written by a model

The explanations and links of a study plan that you have not [approved](knowledge-graph.md#approved-explanations) come from a language model. Nobody has checked them, and they can be wrong. Tell learners so where they read them. The fields `explanation_source` and `resources_source` of each item say what comes from a model (see [Response contract](api.md#response-contract)).

In the European Union, the AI Act (Regulation (EU) 2024/1689, Article 50) has rules for telling people about AI systems and for marking generated text. Whether and how they apply to your service depends on how you offer it. These fields give your application the information; they are not a watermark, and they do not make your service compliant. Ask a lawyer.

The study order, the next topics and the topic paths come from your curriculum without a model.

### Production settings

If the container has a memory limit:

- Set `GOMEMLIMIT` to about three quarters of it, for example `GOMEMLIMIT=384MiB` for 512 MB. The Go runtime then frees memory earlier when little is left.
- Leave about 60 MB for the plans stored for an `Idempotency-Key`. See [Rate limit, replay and storage settings](configuration.md#rate-limit-replay-and-storage-settings).
- Leave room for large answers if the curriculum has thousands of topics. All requests for the whole topic list share one copy, about 4 MB for 20,000 topics. A search, a study order or a cognitive graph can be as large or larger, and needs memory of its own until the client has read it. See [Large answers](api.md#large-answers) for the limit.

The service does not limit how many connections a client opens. Limit them for each client address at the reverse proxy. See [Derived Transport Timeouts](configuration.md#derived-transport-timeouts).

Limit the size of the logs. The service writes an access record for every request, also for a refused one, and Docker keeps the logs of a container without a limit by default. For the `json-file` driver, set `max-size` and `max-file`.

Set `SWAGGER_ENABLED=false` in production (see [configuration](configuration.md)). It disables the Swagger UI, the OpenAPI specification endpoints and the static asset routes. When disabled, `/swagger/index.html`, `/swagger/doc.json` and the static assets are not registered and return HTTP 404 with the standard `not_found` error envelope.

When enabled (`SWAGGER_ENABLED=true`, the default), the Swagger routes stay public and send a restricted `Content-Security-Policy` header:

```http
default-src 'self'; script-src 'self' 'unsafe-inline'; style-src 'self' 'unsafe-inline'; img-src 'self' data:; connect-src 'self'; font-src 'self'; base-uri 'none'; form-action 'self'
```

This policy blocks third-party Google Fonts requests, so the interface renders with native fallback fonts. Local scripts, styles and the interactive "Try it out" feature keep working. `base-uri 'none'` and `form-action 'self'` stop injected markup from changing the page's base URL or submitting forms to another origin.

### Operational runbook

For troubleshooting, see the [Operations Runbook](operations.md).
