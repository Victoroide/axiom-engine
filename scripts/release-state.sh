#!/usr/bin/env bash
# Report the GitHub release state for a tag: missing, draft, or published.
# Fails on API errors or when more than one release exists for the tag.
set -euo pipefail

tag=${1:?Pass the release tag, for example v0.1.1}
repo=${GH_REPO:?Set GH_REPO to owner/repo}

drafts=$(RELEASE_TAG="$tag" gh api --paginate "repos/$repo/releases?per_page=100" \
  --jq '.[] | select(.tag_name == env.RELEASE_TAG) | .draft')
case "$drafts" in
  "") echo missing ;;
  true) echo draft ;;
  false) echo published ;;
  *) echo "$tag has more than one release" >&2; exit 1 ;;
esac
