#!/usr/bin/env bash
# Runs the UI smoke test against a fresh dev instance (scripts/dev.sh setup).
# Stops a server on :8080, recreates the dev database, starts tildoc, runs the test.
set -euo pipefail
ROOT="$(cd "$(dirname "$0")/../.." && pwd)"
cd "$ROOT"
for pid in $(ss -ltnp 2>/dev/null | grep -E ':8080 ' | grep -oE 'pid=[0-9]+' | cut -d= -f2); do kill "$pid"; done
sleep 1
# a small translation, so that the test can switch the language; never left in the tree
cp test/ui/fixtures/de-de.json web/src/lib/i18n/locales/de-de.json
trap 'rm -f "$ROOT/web/src/lib/i18n/locales/de-de.json"' EXIT
(cd web && npm run build >/dev/null)
rm -f web/src/lib/i18n/locales/de-de.json
scripts/dev-db.sh
docker exec tildoc-dev-pg psql -U postgres -c "DROP DATABASE IF EXISTS tildoc WITH (FORCE)" -c "CREATE DATABASE tildoc" >/dev/null
rm -rf .data/store
go build -o .data/officestub ./test/officestub
.data/officestub 127.0.0.1:19981 >.data/officestub.log 2>&1 &  # stands in for Collabora, on another origin
STUB=$!
export TILDOC_TEXT_URL=http://127.0.0.1:19991 TILDOC_OCR_URL=http://127.0.0.1:19992
export TILDOC_PLUGIN_DIR="$ROOT/plugins/tildoc-text/manifests:$ROOT/plugins/tildoc-ocr/manifests:$ROOT/test/ui/fixtures/plugins"
TILDOC_DEV_NO_ENV=1 TILDOC_OFFICE_URL=http://127.0.0.1:19981 TILDOC_WOPI_URL=http://localhost:8080 \
  TILDOC_SFTP_ADDR=off scripts/dev.sh >.data/dev.log 2>&1 &  # no SFTP: avoids clashing with a running stack
SRV=$!
trap 'kill $SRV $STUB ${TEXT:-} ${PLUGIN:-} 2>/dev/null; for pid in $(ss -ltnp 2>/dev/null | grep -E ":8080 " | grep -oE "pid=[0-9]+" | cut -d= -f2); do kill $pid; done' EXIT
for i in $(seq 1 120); do curl -sf localhost:8080/api/v1/health >/dev/null && break; sleep 0.5; done
(cd plugins/tildoc-text && go build -o "$ROOT/.data/tildoc-text" .)
(cd plugins/tildoc-ocr && go build -o "$ROOT/.data/tildoc-ocr" .)
PLUGIN_LISTEN=127.0.0.1:19991 TILDOC_URL=http://localhost:8080 .data/tildoc-text >.data/plugin-text.log 2>&1 &
TEXT=$!
PLUGIN_LISTEN=127.0.0.1:19992 TILDOC_URL=http://localhost:8080 .data/tildoc-ocr >.data/plugin-ocr.log 2>&1 &
PLUGIN=$!
cd test/ui && [ -d node_modules ] || npm install --no-audit --no-fund >/dev/null
node smoke.mjs || {
  status=$?
  for f in dev.log plugin-text.log plugin-ocr.log; do # what the server and plugins said, for a failure in CI
    printf '\n== .data/%s (last lines)\n' "$f"
    tail -n 80 "$ROOT/.data/$f" 2>/dev/null
  done
  exit $status
}
