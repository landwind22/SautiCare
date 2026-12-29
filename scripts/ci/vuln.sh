#!/usr/bin/env bash
# Known vulnerabilities (govulncheck: reachable code; OSV-Scanner: every Go,
# frontend and governance dependency), the licence allowlist of Build Prompt §17,
# and unsafe patterns in the CI workflows (zizmor, offline: no token leaves).
set -euo pipefail
cd "$(dirname "$0")/../.."
go tool -modfile=build/tools.mod govulncheck ./...
scripts/tools/install-scanners.sh >/dev/null
bin/osv-scanner scan source --lockfile=go.mod \
  --licenses="MIT,BSD-2-Clause,BSD-3-Clause,Apache-2.0,MPL-2.0,ISC"
bin/osv-scanner scan source --lockfile=web/console/pnpm-lock.yaml \
  --licenses="MIT,MIT-0,BSD-2-Clause,BSD-3-Clause,Apache-2.0,MPL-2.0,ISC,CC0-1.0,BlueOak-1.0.0"
bin/osv-scanner scan source --lockfile=requirements.txt:governance/requirements.txt
bin/zizmor --offline --no-progress .github
