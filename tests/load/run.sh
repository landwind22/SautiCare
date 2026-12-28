#!/usr/bin/env bash
# The load test, without the race detector, so that its times mean something:
# 200 callers at once against intake and a real PostgreSQL. Synthetic numbers
# only; no telephone network is involved.
set -euo pipefail
cd "$(dirname "$0")/../.."
# The tests before this one leave writes that the disk still has to do. The first
# commits would wait for them, and every caller for those commits.
TIMEFORMAT="load test: the disk needed %R s for the writes from before"
time sync
go test -tags integration -count=1 -v -run '^TestTwoHundredCallersAtOnce$' ./tests/e2e/
