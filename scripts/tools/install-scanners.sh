#!/usr/bin/env bash
# Pinned scanner binaries (versions and sha256 verified 2026-12-30, each release
# more than a week old, as .github/dependabot.yml waits).
set -euo pipefail
cd "$(dirname "$0")"
./fetch.sh gitleaks v8.30.1 \
  https://github.com/gitleaks/gitleaks/releases/download/v8.30.1/gitleaks_8.30.1_linux_x64.tar.gz \
  551f6fc83ea457d62a0d98237cbad105af8d557003051f41f3e7ca7b3f2470eb gitleaks
./fetch.sh osv-scanner v2.8.1 \
  https://github.com/google/osv-scanner/releases/download/v2.8.1/osv-scanner_linux_amd64 \
  57f5f728d1d2e5fe74c38e9e900d3ce707316b206360cfc3a798eb997d183b1f
./fetch.sh zizmor v1.33.1 \
  https://github.com/zizmorcore/zizmor/releases/download/v1.33.1/zizmor-x86_64-unknown-linux-gnu.tar.gz \
  3e6a301c7a820a2501915f5a9de8c0486da82bdec7965f068477538a98743d43 zizmor
