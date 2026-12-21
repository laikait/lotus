#!/usr/bin/env bash
# Runs every Fuzz target for a while (default 30s each): scripts/fuzz.sh [FUZZTIME]
# Inputs that crash a target are written by Go to testdata/fuzz/<Target>/ in its package; commit them there: plain
# `go test` replays them from then on (the regression corpus). Exit code 1 if any target failed.
set -u
cd "$(dirname "$0")/.."
T="${1:-30s}"
fail=0
while IFS=: read -r file name; do
  pkg="./$(dirname "$file")"
  echo "== $pkg $name ($T)"
  if ! go test -run '^$' -fuzz "^${name}\$" -fuzztime "$T" "$pkg"; then
    echo "FAILED: $pkg $name" >&2
    fail=1
  fi
done < <(grep -rn --include='*_test.go' -E '^func Fuzz[A-Za-z0-9_]*\(' . | sed -E 's|^\./||; s|:[0-9]+:func (Fuzz[A-Za-z0-9_]*)\(.*|:\1|')
exit $fail
