#!/usr/bin/env bash
# coverage-floor.sh: fail when the coverage of the files under a prefix is
# below a floor. A block that several test programs report counts one time.
#
#   scripts/coverage-floor.sh coverage.out github.com/quantumwake/parley/cmd/parley/ 71
set -euo pipefail
usage="usage: coverage-floor.sh <profile> <path prefix> <floor percent>"
profile="${1:?$usage}" prefix="${2:?$usage}" floor="${3:?$usage}"
[[ "$floor" =~ ^[0-9]+([.][0-9]+)?$ ]] || { echo "not a percentage: $floor" >&2; exit 2; }
[ -r "$profile" ] || { echo "no coverage profile: $profile" >&2; exit 2; }

awk -v prefix="$prefix" -v floor="$floor" '
  index($1, prefix) == 1 { size[$1] = $2; if ($3 > 0) ran[$1] = 1 }
  END {
    for (b in size) { all += size[b]; if (b in ran) hit += size[b] }
    if (all == 0) { print "no code under " prefix " in the profile"; exit 2 }
    pct = 100 * hit / all
    printf "coverage of %s: %.1f%%, floor %s%%\n", prefix, pct, floor
    if (pct < floor + 0) { print "below the floor: add tests for the code of this change"; exit 1 }
  }' "$profile"
