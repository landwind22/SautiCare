#!/usr/bin/env bash
# The console image (deploy/console-api/Dockerfile) builds, starts as the user
# it ships with, and serves exactly the files that web/console/dist holds. In CI
# those are the files that the accessibility tests have just used, so another
# Node version or a local leftover in the build context fails here.
#
# Run it after scripts/ci/web.sh or scripts/ci/a11y.sh, which build that folder.
# It needs Docker or Podman, and no database: the server opens a connection only
# when a request needs one. Development sign-in, throwaway keys, 127.0.0.1 only.
set -euo pipefail
cd "$(dirname "$0")/../.."

dist=web/console/dist
[ -s "$dist/index.html" ] || { echo "console-image: no $dist, run scripts/ci/web.sh first" >&2; exit 1; }
engine=$(command -v docker || command -v podman) || { echo "console-image: needs docker or podman" >&2; exit 1; }
image=localhost/sauti-console-api:check
work=$(mktemp -d)
ctr=
trap 'rm -rf "$work"; if [ -n "$ctr" ]; then "$engine" rm -f "$ctr" >/dev/null 2>&1 || true; fi' EXIT

"$engine" build -t "$image" -f deploy/console-api/Dockerfile .

mkdir "$work/devkeys"
SAUTI_ENV=dev go run ./cmd/sautictl dev-keygen --dir "$work/devkeys"
nowhere='postgres://nobody@127.0.0.1:1/none?sslmode=disable'
ctr=$("$engine" create -p 127.0.0.1::8081 \
  -e SAUTI_ENV=dev -e SAUTI_CONSOLE_DEV_AUTH=true -e SAUTI_DEVKEYS_DIR=/tmp/devkeys \
  -e SAUTI_OP_DSN="$nowhere" -e SAUTI_OP_SESSION_DSN="$nowhere" "$image")
# The key file is for its owner only, and the image runs as user 65532.
tar -C "$work" --owner=65532 --group=65532 -cf - devkeys | "$engine" cp - "$ctr:/tmp"
# What the server reads only while ems_phoned_cases is on.
"$engine" cp "$ctr:/app/triage-rules" "$work/"
diff -r triage-rules "$work/triage-rules" || { echo "console-image: the image does not hold the signed rules of triage-rules/" >&2; exit 1; }
"$engine" start "$ctr" >/dev/null

url=http://$("$engine" port "$ctr" 8081/tcp | head -n 1)
if ! curl -fsS --max-time 5 --retry 20 --retry-delay 1 --retry-all-errors -o /dev/null "$url/" 2>/dev/null; then
  echo "console-image: the running image does not serve the console at /. Its log:" >&2
  "$engine" logs "$ctr" >&2
  exit 1
fi

files=0 wrong=0
while IFS= read -r -d '' file; do
  path=${file#"$dist"/}
  files=$((files + 1))
  # The server answers /index.html with a redirect to /.
  if ! curl -fsS --max-time 10 -o "$work/served" "$url/${path/#index.html/}" || ! cmp -s "$file" "$work/served"; then
    echo "console-image: the image does not serve the $path of $dist" >&2
    wrong=$((wrong + 1))
  fi
done < <(find "$dist" -type f -print0)
[ "$wrong" -eq 0 ] || { echo "console-image: $wrong of $files files are missing or differ" >&2; exit 1; }
echo "console image: builds, starts, and serves the same $files files as $dist"
