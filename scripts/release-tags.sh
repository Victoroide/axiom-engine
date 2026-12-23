#!/usr/bin/env bash
# Print the image tags that move to a release, one per line: "latest" when no
# higher version is published, and "<major>.<minor>" when no higher patch of it
# is. A preview version such as v1.0.0-rc.1 moves none of them.
# Only published releases count: a tag alone or a draft holds nothing back.
# Fails on API errors and on a tag that is not a version.
set -euo pipefail

tag=${1:?Pass the release tag, for example v0.1.1}
repo=${GH_REPO:?Set GH_REPO to owner/repo}

number='(0|[1-9][0-9]*)'
version="^v$number\\.$number\\.$number"
if [[ "$tag" =~ $version-[0-9A-Za-z.-]+$ ]]; then
  exit 0
fi
if [[ ! "$tag" =~ $version$ ]]; then
  echo "$tag is not a version tag such as v0.1.1" >&2
  exit 1
fi
major=${BASH_REMATCH[1]} minor=${BASH_REMATCH[2]} patch=${BASH_REMATCH[3]}

published=$(gh api --paginate "repos/$repo/releases?per_page=100" \
  --jq '.[] | select((.draft or .prerelease) | not) | .tag_name')

highest=true
highest_patch=true
while IFS= read -r other; do
  [[ "$other" =~ $version$ ]] || continue
  other_major=${BASH_REMATCH[1]} other_minor=${BASH_REMATCH[2]} other_patch=${BASH_REMATCH[3]}
  if ((other_major == major && other_minor == minor)); then
    if ((other_patch > patch)); then
      highest=false
      highest_patch=false
    fi
  elif ((other_major > major || (other_major == major && other_minor > minor))); then
    highest=false
  fi
done <<< "$published"

if [[ "$highest" == true ]]; then
  echo latest
fi
if [[ "$highest_patch" == true ]]; then
  echo "$major.$minor"
fi
