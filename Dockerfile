ARG BAML_LIB_VERSION=0.226.3
ARG BAML_LIB_SHA256_AMD64=44ffbd33d0c3b3a79a228a815c657b47c3c0151258da9f62b24d62491467d8ac
ARG BAML_LIB_SHA256_ARM64=32cac207efacbb0776479a1c0b6e02a24c56d2adecb796d00fe38ce71c335d64
ARG BAML_LIB_SHA256_DARWIN_AMD64=e19249f734b459b1c05d0b8013dc61b8608da7722769dc8ec3c4adc8ef7939b2
ARG BAML_LIB_SHA256_DARWIN_ARM64=cafd573a3ff40a207fe3999b6a4eff75c747a39269954f55d658f61a15d6e934

FROM golang:1.27.5-bookworm@sha256:d545147393d9f53226bb60624f0f53a6173493c9d3eb456ec800e15b9152036e AS go-base

FROM go-base AS native
ARG BAML_LIB_VERSION
ARG BAML_LIB_SHA256_AMD64
ARG BAML_LIB_SHA256_ARM64
ARG TARGETARCH
RUN set -eu; \
    case "$TARGETARCH" in \
      amd64) triple=x86_64; checksum="$BAML_LIB_SHA256_AMD64" ;; \
      arm64) triple=aarch64; checksum="$BAML_LIB_SHA256_ARM64" ;; \
      *) echo "Unsupported BAML architecture: $TARGETARCH" >&2; exit 1 ;; \
    esac; \
    mkdir -p /out; \
    curl --fail --silent --show-error --location --retry 3 --connect-timeout 10 \
      --speed-limit 1024 --speed-time 30 \
      "https://github.com/boundaryml/baml/releases/download/$BAML_LIB_VERSION/libbaml_cffi-$triple-unknown-linux-gnu.so" \
      --output /out/libbaml_cffi.so; \
    printf '%s  %s\n' "$checksum" /out/libbaml_cffi.so | sha256sum -c -

FROM go-base AS builder
WORKDIR /src
ENV CGO_ENABLED=1
COPY go.mod go.sum ./
RUN --mount=type=cache,target=/go/pkg/mod go mod download
COPY . .
ARG BAML_VERSION
ARG BAML_LIB_VERSION
ARG VERSION
# With -trimpath, Go leaves the linker flags out of the binary, and scanners read the
# version from them. The recorded paths are those of this stage, the same in every build.
RUN --mount=type=cache,target=/root/.cache/go-build \
    --mount=type=cache,target=/go/pkg/mod \
    set -eu; \
    case "${VERSION:-}" in *[!A-Za-z0-9._+/-]*) echo "VERSION may contain only letters, digits and . _ + / -" >&2; exit 1 ;; esac; \
    version="$(sed -n 's/^[[:space:]]*version[[:space:]]*"\([^" ]*\)".*/\1/p' baml_src/generators.baml)"; \
    test -n "$version"; \
    test "${BAML_VERSION:-$version}" = "$version"; \
    test "$BAML_LIB_VERSION" = "$version"; \
    test "$(go list -m -f '{{.Version}}' github.com/boundaryml/baml)" = "v$version"; \
    go build -ldflags="-s -w -X main.version=${VERSION:-}" -o /out/axiom-server ./cmd/server

FROM go-base AS baml-check
WORKDIR /src
COPY go.mod ./
COPY cmd/axiom-baml-check ./cmd/axiom-baml-check
ARG BAML_LIB_VERSION
ARG BAML_LIB_SHA256_AMD64
ARG BAML_LIB_SHA256_ARM64
ARG TARGETARCH
RUN --mount=type=cache,target=/root/.cache/go-build \
    set -eu; \
    case "$TARGETARCH" in \
      amd64) checksum="$BAML_LIB_SHA256_AMD64" ;; \
      arm64) checksum="$BAML_LIB_SHA256_ARM64" ;; \
      *) echo "Unsupported BAML architecture: $TARGETARCH" >&2; exit 1 ;; \
    esac; \
    test "${#checksum}" = 64; \
    CGO_ENABLED=0 go build -buildvcs=false -trimpath \
      -ldflags="-s -w -X main.libraryVersion=$BAML_LIB_VERSION -X main.librarySHA256=$checksum" \
      -o /out/axiom-baml-check ./cmd/axiom-baml-check

FROM builder AS third-party-licenses
WORKDIR /src/tools
# The builder can empty the module mount between two steps, and the tool downloads nothing.
RUN --mount=type=cache,target=/root/.cache/go-build \
    --mount=type=cache,target=/go/pkg/mod \
    go -C /src mod download && \
    go run ./third-party-licenses /out/axiom-server > /out/THIRD_PARTY_LICENSES

FROM builder AS native-inventory
ARG TARGETARCH
WORKDIR /src/tools
COPY --from=native /out/libbaml_cffi.so /out/libbaml_cffi.so
RUN --mount=type=cache,target=/root/.cache/go-build \
    --mount=type=cache,target=/go/pkg/mod \
    go run ./native-inventory -target "linux/$TARGETARCH" write /out/libbaml_cffi.so > /out/baml-native.cdx.json

FROM gcr.io/distroless/cc-debian13:nonroot@sha256:147226966a55b5d45e282d5c504872f2b0abcc2ef2a3a7eba44f8e175f872bdd AS runtime-base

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
COPY --from=native /out/libbaml_cffi.so /app/libbaml_cffi.so
COPY --from=third-party-licenses /out/THIRD_PARTY_LICENSES /app/THIRD_PARTY_LICENSES
COPY --chmod=0644 LICENSE /app/LICENSE
COPY --chown=0:0 examples/graphs/ /usr/share/axiom-engine/graphs/
ENV PORT=8080 \
    BAML_LIBRARY_PATH=/app/libbaml_cffi.so \
    BAML_LIBRARY_DISABLE_DOWNLOAD=true \
    BAML_LOG=off
USER 65532:65532
EXPOSE 8080
HEALTHCHECK --interval=10s --timeout=5s --start-period=10s --retries=3 \
    CMD ["/app/axiom-server", "healthcheck"]
ENTRYPOINT ["/app/axiom-server"]

FROM runtime-base AS runtime-with-baml-check
COPY --from=baml-check /out/axiom-baml-check /app/axiom-baml-check

FROM runtime-base AS runtime-inventory
COPY --from=native-inventory /out/baml-native.cdx.json /app/baml-native.cdx.json

FROM runtime-base AS runtime
