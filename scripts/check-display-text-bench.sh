#!/usr/bin/env bash
set -euo pipefail

cd -- "$(dirname -- "${BASH_SOURCE[0]}")/.."
export LC_ALL=C

# The coverage counters say how often each statement ran, in this code and in what it
# calls. Unlike a time, that number does not depend on the machine or on its other work.
# They have 32 bits, so the inputs are short and each is cleaned once: even code that looks
# at all characters for each one stays far below an overflow.
module=$(go list -m)
packages=$module/internal/service,$module/internal/graph
packages+=,github.com/clipperhouse/uax29/v2/graphemes,golang.org/x/text/unicode/norm
packages+=,internal/bytealg,slices,strings,unicode,unicode/utf8

work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
go test -c -covermode=count -coverpkg="$packages" -o "$work/service.test" ./internal/service

# measure prints the executed statements, bytes and allocations of one call.
measure() {
  "$work/service.test" -test.run='^$' -test.bench="^BenchmarkStudyDisplayText\$/^$1\$/^$2\$/^$3\$" \
    -test.benchmem -test.benchtime=1x -test.cpu=1 -test.coverprofile="$work/profile" >"$work/output"
  awk '
    FNR == NR { if (FNR > 1) statements += $2 * $3; next }
    /^BenchmarkStudyDisplayText\// { found = 1; bytes = $5; allocs = $7 }
    END { if (!found) exit 1; printf "%.0f %d %d\n", statements, bytes, allocs }
  ' "$work/profile" "$work/output"
}

failed=0
echo "Fixture and policy     8 KiB statements   16 KiB statements  Ratio   B/op  allocs/op"
for fixture in combining emoji filtered; do
  for policy in legacy display; do
    small=$(measure "$fixture" 8KiB "$policy")
    large=$(measure "$fixture" 16KiB "$policy")
    # Twice the text needs twice the statements, or four times as many if each character
    # looks at all others. The rest up to 2.2 is room for a sorted search.
    awk -v name="$fixture $policy" -v small="$small" -v large="$large" '
      BEGIN {
        split(small, s, " ")
        split(large, l, " ")
        printf "%-22s %17.0f  %18.0f  %4.2fx %6d  %9d\n", name, s[1], l[1], l[1] / s[1], l[2], l[3]
        if (l[1] > 2.2 * s[1]) {
          print "Scaling bound failed for " name > "/dev/stderr"
          failed = 1
        }
        if (l[2] > 16384 || l[2] != s[2] || l[3] != s[3]) {
          print "Allocation bound failed for " name > "/dev/stderr"
          failed = 1
        }
        exit failed
      }' || failed=1
  done
done
[[ $failed == 0 ]] && echo "PASS: allocation and scaling bounds"
exit "$failed"
