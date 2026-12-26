#!/usr/bin/env bash
set -euo pipefail
cd "$(dirname "$0")/.."
scratch=$(mktemp -d)
trap 'rm -rf "$scratch"' EXIT

workflow_step() {
  awk -v step="$1" '
    $0 == "      - name: "step { found = 1; next }
    found && /^        run: \|/ { body = 1; next }
    body && /^      - / { exit }
    body && /^  [[:alnum:]-]+:/ { exit }
    body { sub(/^          /, ""); print }
  ' .github/workflows/release.yml
}

mkdir "$scratch/bin" "$scratch/digests"
export PATH="$scratch/bin:$PATH"
export RUNNER_TEMP="$scratch" GITHUB_OUTPUT="$scratch/output" GITHUB_RUN_ID=12 GITHUB_RUN_ATTEMPT=1
export REGISTRY_IMAGE=example.invalid/runtime
export RELEASE_CALLS="$scratch/calls" MERGED_INDEX="$scratch/merged.json"
export METADATA_JSON='{"tags":["example.invalid/runtime:v1.2.3","example.invalid/runtime:1.2.3"]}'
export INDEX_DIGEST=sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa
amd=sha256:bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb
arm=sha256:cccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccc
touch "$scratch/digests/${amd#sha256:}" "$scratch/digests/${arm#sha256:}"
# shellcheck disable=SC2016
printf '%s\n' '#!/usr/bin/env bash' 'set -euo pipefail' 'echo "$*" >> "$RELEASE_CALLS"' \
  'if [[ "$*" == "buildx imagetools create --dry-run "* ]]; then cat "$MERGED_INDEX"; fi' \
  'if [[ "$*" == "buildx imagetools inspect "*" --format "* ]]; then printf "%s\n" "$INDEX_DIGEST"; fi' \
  > "$scratch/bin/docker"
chmod +x "$scratch/bin/docker"

if [[ "${1:-merge}" == merge ]]; then
  workflow_step 'Merge platform digests' > "$scratch/merge.sh"
  test -s "$scratch/merge.sh"
  jq -n --arg amd "$amd" '{manifests:[{platform:{os:"linux",architecture:"amd64"},digest:$amd}]}' > "$MERGED_INDEX"
  if bash -euo pipefail "$scratch/merge.sh"; then
    echo 'The merge accepted a missing runtime platform' >&2
    exit 1
  fi
  if grep -q -- '--tag ' "$RELEASE_CALLS"; then
    echo 'Release tags moved to an index without both platforms' >&2
    exit 1
  fi

  : > "$RELEASE_CALLS"
  jq -n --arg amd "$amd" --arg arm "$arm" '{manifests:[{platform:{os:"linux",architecture:"amd64"},digest:$amd},{platform:{os:"linux",architecture:"arm64"},digest:$arm}]}' > "$MERGED_INDEX"
  bash -euo pipefail "$scratch/merge.sh"
  grep -Fxq "digest=$INDEX_DIGEST" "$GITHUB_OUTPUT"
  # shellcheck disable=SC2153
  grep -Fxq "buildx imagetools create --tag $REGISTRY_IMAGE:v1.2.3 --tag $REGISTRY_IMAGE:1.2.3 $REGISTRY_IMAGE@$amd $REGISTRY_IMAGE@$arm" "$RELEASE_CALLS"
  echo 'Release tags move only to an index with both platforms'
fi

if [[ "${1:-gate}" == gate ]]; then
  publishing_jobs=(merge attest sign release publish-archives provenance publish-release)
  # Check whether a publishing job overrides the default success() condition.
  awk -v publishing_jobs="${publishing_jobs[*]}" '
    BEGIN {
      count = split(publishing_jobs, names)
      for (i = 1; i <= count; i++) publishing[names[i]] = 1
    }
    /^jobs:/ { in_jobs = 1; next }
    !in_jobs || /^[[:space:]]*#/ { next }
    /^[^[:space:]]/ { exit }
    /^  [[:alnum:]_-]+:/ {
      job = $1
      sub(/:$/, "", job)
      reading_if = 0
      next
    }
    !(job in publishing) { next }
    /^    [^[:space:]]/ { reading_if = /^    if:/ }
    reading_if {
      line = $0
      sub(/[[:space:]]+#.*$/, "", line)
      conditions[job] = conditions[job] " " line
    }
    END {
      for (job in conditions) {
        if (tolower(conditions[job]) ~ /(^|[^[:alnum:]_.-])(always|failure|cancelled)[[:space:]]*\([[:space:]]*\)/) {
          print "The " job " job condition can run after a failed dependency"
          failed = 1
        }
      }
      exit failed
    }
  ' .github/workflows/release.yml >&2
  awk '
    /^jobs:/ { jobs = 1; next }
    jobs && /^  [[:alnum:]_-]+:$/ { job = $1; sub(/:$/, "", job); next }
    jobs && job != "" && /^    needs:/ {
      sub(/^    needs:[[:space:]]*/, ""); gsub(/[][,]/, " "); print job, $0
    }
  ' .github/workflows/release.yml > "$scratch/needs"
  test -s "$scratch/needs"
  # Archive verification failed while both image builds succeeded.
  skipped=" checksums "
  while :; do
    before=$skipped
    while read -r job dependencies; do
      for dependency in $dependencies; do
        if [[ "$skipped" == *" $dependency "* && "$skipped" != *" $job "* ]]; then
          skipped="$skipped$job "
        fi
      done
    done < "$scratch/needs"
    if [[ "$skipped" == "$before" ]]; then
      break
    fi
  done
  if [[ "$skipped" == *" build "* ]]; then
    echo 'The failed archive check also skipped the image builds' >&2
    exit 1
  fi
  for job in "${publishing_jobs[@]}"; do
    if [[ "$skipped" != *" $job "* ]]; then
      echo "The $job job runs after archive verification fails" >&2
      exit 1
    fi
  done
  echo 'Image promotion and signing wait for archive verification'
fi
