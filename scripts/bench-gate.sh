#!/usr/bin/env bash
# Benchmark regression gate (docs/benchmarks.md): builds LOTUS at REF and at the current tree on this machine,
# measures both with the current tools/bench, and fails when the current one is slower than the old one by more
# than the limits in ALL of up to 3 attempts (one noisy run does not fail it).
#   scripts/bench-gate.sh [REF]       REF defaults to the newest tag, else HEAD~1
# Both binaries run on the same machine one after the other, so a slow runner slows both. Exit: 0 ok, 3 regression.
set -eu
cd "$(dirname "$0")/.."
REF="${1:-$(git describe --tags --abbrev=0 2>/dev/null || git rev-parse HEAD~1)}"
DUR="${BENCH_DURATION:-3s}"
SCEN="${BENCH_SCENARIOS:-ping,static-1k,static-100k,proxy,tls-ping,h2-ping}"
work="$(mktemp -d)"
trap 'git worktree remove --force "$work/old" >/dev/null 2>&1 || true; rm -rf "$work"' EXIT
echo "== old: $REF"
git worktree add --detach "$work/old" "$REF" >/dev/null
(cd "$work/old" && go build -o "$work/lotus-old" ./cmd/lotus)
echo "== new: $(git rev-parse --short HEAD) (working tree)"
go build -o "$work/lotus-new" ./cmd/lotus
go build -o "$work/bench" ./tools/bench
status=3
for attempt in 1 2 3; do
  echo "== attempt $attempt"
  "$work/bench" -lotus "$work/lotus-old" -only "$SCEN" -duration "$DUR" -idle 0 -json "$work/old.json" >/dev/null
  if "$work/bench" -lotus "$work/lotus-new" -only "$SCEN" -duration "$DUR" -idle 0 -baseline "$work/old.json" -max-rps-drop "${BENCH_MAX_RPS_DROP:-25}" -max-p99-rise "${BENCH_MAX_P99_RISE:-60}"; then
    status=0
    break
  fi
done
exit $status
