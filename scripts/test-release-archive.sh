#!/usr/bin/env bash
set -euo pipefail

cd "$(dirname "$0")/.."
test_dir=$(cd "${RELEASE_TEST_DIR:-${TMPDIR:-/tmp}}" && pwd -P)
scratch=$(mktemp -d "$test_dir/axiom-release-test.XXXXXX")
trap 'rm -rf "$scratch"' EXIT
export SOURCE_DATE_EPOCH=1700000000

./scripts/release-archive.sh 1.2.3 "$scratch/first"
sleep 1
./scripts/release-archive.sh 1.2.3 "$scratch/second"
name="axiom-engine_1.2.3_$(go env GOHOSTOS)_$(go env GOHOSTARCH)"
archive="$scratch/first/$name.tar.gz"
cmp "$archive" "$scratch/second/$name.tar.gz"
# A build that compiles every package again gives the same program.
GOFLAGS=-a make build BIN_DIR="$scratch/rebuilt"
cmp bin/axiom-server "$scratch/rebuilt/axiom-server"
extracted="$scratch/extracted archive"
mkdir "$extracted"
tar -xzf "$archive" -C "$extracted"
directory="$extracted/$name"
cmp bin/axiom-server "$directory/axiom-server"
cmp scripts/axiom-server-launch "$directory/axiom-server-launch"
test -x "$directory/axiom-server"
test -x "$directory/axiom-server-launch"
cmp LICENSE "$directory/LICENSE"
cmp README.md "$directory/README.md"
go version -m bin/axiom-server | awk '$1 == "dep" { print $2, $3 }' > "$scratch/modules"
test -s "$scratch/modules"
# Without the first, the program can need a C library. Without the second, it has the
# paths of the machine that built it, and a build in another folder is another program.
go version -m bin/axiom-server | awk '$1 == "build" { print $2 }' > "$scratch/settings"
for setting in CGO_ENABLED=0 -trimpath=true; do
  if ! grep -Fxq -e "$setting" "$scratch/settings"; then
    echo "The program was built without $setting" >&2
    exit 1
  fi
done
while IFS= read -r module; do
  if ! grep -Fxq "$module" "$directory/THIRD_PARTY_LICENSES"; then
    echo "THIRD_PARTY_LICENSES does not name $module" >&2
    exit 1
  fi
done < "$scratch/modules"
echo "Third-party licenses name all $(wc -l < "$scratch/modules" | tr -d ' ') modules of the binary"
tar -tvzf "$archive" | awk '{print $1, $NF}' | LC_ALL=C sort > "$scratch/archive-members"
{
  printf 'drwxr-xr-x %s/\n' "$name"
  printf '%s\n' "$name/LICENSE" "$name/README.md" "$name/THIRD_PARTY_LICENSES" | sed 's/^/-rw-r--r-- /'
  printf '%s\n' "$name/axiom-server" "$name/axiom-server-launch" | sed 's/^/-rwxr-xr-x /'
} | LC_ALL=C sort > "$scratch/expected-members"
diff -u "$scratch/expected-members" "$scratch/archive-members"
echo "Archive members and modes verified"
if grep -i baml "$scratch/archive-members" "$scratch/modules"; then
  echo 'The archive still has a part of the model library' >&2
  exit 1
fi
if [[ "$(go env GOHOSTOS)" == linux ]]; then
  if ldd "$directory/axiom-server" > "$scratch/libraries" 2>&1; then
    cat "$scratch/libraries" >&2
    echo 'The server needs shared libraries' >&2
    exit 1
  fi
  grep -F 'not a dynamic executable' "$scratch/libraries"
fi

RELEASE_ARCHIVE_TEST_INSTALL="$directory" CGO_ENABLED=0 \
  go test -trimpath ./cmd/server -run '^TestReleaseArchive' -count=1 -v | tee "$scratch/go-test"
grep -q '^--- PASS: TestReleaseArchive' "$scratch/go-test"
./scripts/release-archive-smoke.sh "$archive"
for token_variable in AXIOM_INTERNAL_TOKEN AXIOM_INTERNAL_TOKEN_PREVIOUS; do
  echo "Checking archive smoke with inherited $token_variable"
  (
    unset AXIOM_INTERNAL_TOKEN AXIOM_INTERNAL_TOKEN_PREVIOUS
    export "$token_variable=archive-smoke-token-0123456789abcdef"
    ./scripts/release-archive-smoke.sh "$archive"
  )
done

echo 'Checking archive smoke with inherited verified authentication'
AXIOM_AUTH_MODE=verified AXIOM_AUTH_ISSUER=https://issuer.example \
  AXIOM_AUTH_AUDIENCE=https://api.example AXIOM_AUTH_JWKS_URL=https://issuer.example/keys \
  AXIOM_AUTH_ALGORITHMS=ES256 AXIOM_AUTH_TENANT_CLAIM=org AXIOM_AUTH_SCOPE_CLAIM=permissions \
  AXIOM_AUTH_CLIENT_ID_CLAIM=client_id AXIOM_AUTH_REGISTERED_CLIENTS=registered \
  ./scripts/release-archive-smoke.sh "$archive"

if ./scripts/release-archive.sh ../invalid "$scratch/invalid" >"$scratch/invalid.log" 2>&1; then
  echo "An unsafe version was accepted" >&2
  exit 1
fi
if SOURCE_DATE_EPOCH=invalid ./scripts/release-archive.sh 1.2.3 "$scratch/invalid" >"$scratch/epoch.log" 2>&1; then
  echo "An invalid archive timestamp was accepted" >&2
  exit 1
fi
echo "Archive contents, repeatability, validation and shutdown checks passed"
