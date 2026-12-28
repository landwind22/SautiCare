#!/usr/bin/env bash
# The load test, without the race detector, so that its times mean something:
# 200 callers at once against intake and a real PostgreSQL. Synthetic numbers
# only; no telephone network is involved.
set -euo pipefail
cd "$(dirname "$0")/../.."
log=$(mktemp)
trap 'rm -f "$log"' EXIT
# An answer waits for its commits. If an empty commit beside the callers takes half
# of their budget, the disk is busy with something else, and a failed run says
# nothing about Sauti. Then, and only then, the test runs again, at most twice.
for run in 1 2 3; do
  if go test -tags integration -count=1 -v -run '^TestTwoHundredCallersAtOnce$' ./tests/e2e/ | tee "$log"; then
    exit 0
  fi
  grep -q 'the disk stood still' "$log" || exit 1
  echo "load test: run $run failed while the disk stood still"
done
exit 1
