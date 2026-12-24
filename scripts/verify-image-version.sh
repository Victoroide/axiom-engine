#!/usr/bin/env bash
# Fails unless the SBOM of an exported image names the service with the given
# version. Without it, no scanner can match the image with an advisory.
set -euo pipefail

archive=${1:?usage: verify-image-version.sh OCI_ARCHIVE VERSION}
version=${2:?missing image version}
scratch=$(mktemp -d)
trap 'rm -rf "$scratch"' EXIT
tar -xf "$archive" -C "$scratch"

blob() { printf '%s/blobs/%s' "$scratch" "${1/://}"; }

index=$(jq -er '.manifests[0].digest' "$scratch/index.json")
attestations=$(jq -r '.manifests[]? | select(.annotations["vnd.docker.reference.type"] == "attestation-manifest") | .digest' "$(blob "$index")")
found=
for attestation in $attestations; do
  layers=$(jq -r '.layers[] | select(.annotations["in-toto.io/predicate-type"] == "https://spdx.dev/Document") | .digest' "$(blob "$attestation")")
  for layer in $layers; do
    names=$(jq -r '.predicate.packages[] | select(.name == "github.com/Victoroide/axiom-engine") | .versionInfo // "no version"' "$(blob "$layer")")
    found+=${names:+$names$'\n'}
  done
done
found=$(sort -u <<< "${found%$'\n'}")
if [[ "$found" != "$version" ]]; then
  echo "The image SBOM names axiom-engine with version '${found//$'\n'/, }', want '$version'" >&2
  exit 1
fi
echo "The image SBOM names axiom-engine $version"
