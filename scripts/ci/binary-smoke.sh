#!/usr/bin/env bash
# EV-6: every cmd/ binary builds. Production-facing commands then start with
# SAUTI_ENV=production and must refuse. This is not a production deploy and
# does not start live telephony, OpenBao or SALT serving.
set -euo pipefail
cd "$(dirname "$0")/../.."
mkdir -p bin
go build -o bin/ ./cmd/...
command -v timeout >/dev/null || { echo "binary smoke: timeout is required" >&2; exit 1; }
err=$(mktemp "${TMPDIR:-/tmp}/sauti-binary-smoke.XXXXXX")
trap 'rm -f "$err"' EXIT
refuse_production() {
  local name=$1
  shift
  local bin=bin/$name
  [[ -x $bin ]] || { echo "binary smoke: missing $bin" >&2; exit 1; }
  set +e
  timeout 8s env SAUTI_ENV=production SAUTI_CONFIG_DIR="$PWD/config" "$@" "$bin" >/dev/null 2>"$err"
  local code=$?
  set -e
  if [[ $code -eq 0 || $code -eq 124 ]]; then
    echo "binary smoke: $name did not refuse SAUTI_ENV=production (exit $code): $(tr '\n' ' ' < "$err")" >&2
    exit 1
  fi
}
for dir in cmd/*/; do
  name=$(basename "$dir")
  case $name in
    sautictl) continue ;;
  esac
  refuse_production "$name"
done
echo "binary smoke: built $(find bin -maxdepth 1 -type f | wc -l) commands; production start refused"
