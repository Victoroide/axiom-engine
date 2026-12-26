FROM golang:1.27.5-bookworm@sha256:d545147393d9f53226bb60624f0f53a6173493c9d3eb456ec800e15b9152036e AS builder
WORKDIR /src
ENV CGO_ENABLED=0
COPY go.mod go.sum ./
RUN --mount=type=cache,target=/go/pkg/mod go mod download
COPY . .
ARG VERSION
# With -trimpath, Go leaves the linker flags out of the binary, and scanners read the
# version from them. The recorded paths are those of this stage, the same in every build.
RUN --mount=type=cache,target=/root/.cache/go-build \
    --mount=type=cache,target=/go/pkg/mod \
    set -eu; \
    case "${VERSION:-}" in *[!A-Za-z0-9._+/-]*) echo "VERSION may contain only letters, digits and . _ + / -" >&2; exit 1 ;; esac; \
    go build -ldflags="-s -w -X main.version=${VERSION:-}" -o /out/axiom-server ./cmd/server

FROM builder AS third-party-licenses
WORKDIR /src/tools
# The builder can empty the module mount between two steps, and the tool downloads nothing.
RUN --mount=type=cache,target=/root/.cache/go-build \
    --mount=type=cache,target=/go/pkg/mod \
    go -C /src mod download && \
    go run ./third-party-licenses /out/axiom-server > /out/THIRD_PARTY_LICENSES

FROM gcr.io/distroless/static-debian13:nonroot@sha256:8ce6dd87e9823c5b48dcfb2c8604714ccb351ce59607327bcc4957448da279b5 AS runtime

ARG VERSION=dev
ARG VCS_REF=unknown
ARG BUILD_DATE
LABEL org.opencontainers.image.title="axiom-engine" \
    org.opencontainers.image.description="Adaptive learning reasoning service" \
    org.opencontainers.image.source="https://github.com/Victoroide/axiom-engine" \
    org.opencontainers.image.url="https://github.com/Victoroide/axiom-engine" \
    org.opencontainers.image.licenses="MIT" \
    org.opencontainers.image.version="$VERSION" \
    org.opencontainers.image.revision="$VCS_REF" \
    org.opencontainers.image.created="$BUILD_DATE"

WORKDIR /app
COPY --from=builder /out/axiom-server /app/axiom-server
COPY --from=third-party-licenses /out/THIRD_PARTY_LICENSES /app/THIRD_PARTY_LICENSES
COPY --chmod=0644 LICENSE /app/LICENSE
COPY --chown=0:0 examples/graphs/ /usr/share/axiom-engine/graphs/
ENV PORT=8080
USER 65532:65532
EXPOSE 8080
HEALTHCHECK --interval=10s --timeout=5s --start-period=10s --retries=3 \
    CMD ["/app/axiom-server", "healthcheck"]
ENTRYPOINT ["/app/axiom-server"]
