#!/usr/bin/env bash
# Tests of coverage-floor.sh.
set -uo pipefail
cd "$(dirname "$0")" || exit 1
tmp="$(mktemp -d)"; trap 'rm -rf "$tmp"' EXIT
cat > "$tmp/c.out" <<'P'
mode: atomic
m/a/x.go:1.1,2.2 6 0
m/a/x.go:1.1,2.2 6 3
m/a/x.go:3.1,4.2 2 0
m/b/y.go:1.1,2.2 12 0
P
fails=0
check() { # <name> <exit code> <text> <args...>
  local name="$1" code="$2" text="$3"; shift 3
  out="$(./coverage-floor.sh "$@" 2>&1)"; got=$?
  if [ "$got" -ne "$code" ] || [[ "$out" != *"$text"* ]]; then echo "FAIL $name: exit $got, want $code: $out"; fails=1; fi
}
check "a block of two programs counts once"  0 "m/a/: 75.0%"       "$tmp/c.out" m/a/ 75
check "below the floor"                      1 "below the floor"   "$tmp/c.out" m/a/ 75.1
check "all of it"                            1 "m/: 30.0%"         "$tmp/c.out" m/ 80
check "a prefix with no code is no pass"     2 "no code under m/z" "$tmp/c.out" m/z/ 0
check "a floor that is no number"            2 "not a percentage"  "$tmp/c.out" m/a/ x
check "no profile"                           2 "no coverage"       "$tmp/none"  m/a/ 1
[ "$fails" -eq 0 ] && echo "coverage-floor: ok"
exit "$fails"
