#!/usr/bin/env bash
# Print a short introduction and the changelog section of a release tag. In a
# workflow, relative links become links to the files of that tag, because a
# release page cannot resolve them.
set -euo pipefail

tag=${1:?Pass the release tag, for example v0.1.1}
changelog=${2:-CHANGELOG.md}
base=
if [[ -n "${GITHUB_REPOSITORY:-}" ]]; then
  base="${GITHUB_SERVER_URL:?}"
  base="${base%/}/$GITHUB_REPOSITORY/blob/$tag/"
fi
introduction="AxiomEngine is a service that turns the topics a student failed into a study plan in the right order.\
 **New here?** Take the archive for your system (\`darwin_arm64\`, \`linux_amd64\` or \`linux_arm64\`)\
 or the image \`ghcr.io/victoroide/axiom-engine:$tag\`, and follow the [README](README.md#installation).\
 The checksum, signature and provenance files are for [checking the download](docs/deployment.md#verify-a-release).\
 **Upgrading?** Read the changes below."

awk -v heading="## [${tag#v}] - " -v base="$base" -v introduction="$introduction" '
  index($0, heading) == 1 { found = 1; next }
  found && /^(## |\[[^]]+\]: )/ { exit }
  found && !NF { if (text) blanks = blanks "\n"; next }
  found {
    if (text) printf "%s", blanks
    else print (base != "" ? rewrite(introduction) : introduction) "\n"
    blanks = ""
    text = 1
    if (base != "") $0 = rewrite($0)
    print
  }
  function rewrite(line,   out, at) {
    while ((at = index(line, "](")) > 0) {
      out = out substr(line, 1, at + 1); line = substr(line, at + 2)
      if (line !~ /^([A-Za-z][A-Za-z0-9+.-]*:|\/\/|#)/) out = out base
    }
    return out line
  }
  END { exit !text }
' "$changelog" || { echo "$changelog has no section for ${tag#v}" >&2; exit 1; }
