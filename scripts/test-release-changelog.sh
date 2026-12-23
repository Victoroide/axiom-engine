#!/usr/bin/env bash
set -euo pipefail

tag=${1:?Pass the release tag, for example v0.1.1}
changelog=${2:-CHANGELOG.md}

release_notes() {
  # Read to the end: with an early exit, git show gets a closed pipe and fails.
  awk -v heading="## [${tag#v}]" '
    inside && /^## |^\[[^]]+\]: / { inside = 0 }
    index($0, heading " ") == 1 || $0 == heading { inside = found = 1 }
    inside { print }
    END { if (!found) exit 1 }
  ' "$@"
}

published=$(git show "$tag:CHANGELOG.md" | release_notes)
current=$(release_notes "$changelog")
diff -u --label "$tag" --label "$changelog" <(printf '%s\n' "$published") <(printf '%s\n' "$current")
