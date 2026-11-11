#!/usr/bin/env bash
# End-to-end test with real clients (aws-cli, rclone s3/webdav/sftp) in
# Docker against a locally built tildoc ("all" mode) and a throwaway
# PostgreSQL container. Usage: test/e2e/run.sh
set -euo pipefail

ROOT="$(cd "$(dirname "$0")/../.." && pwd)"
WORK="$(mktemp -d)"
PG=tildoc-e2e-pg
PGPORT=55433
HTTP=${E2E_HTTP:-127.0.0.1:18080}
S3=${E2E_S3:-127.0.0.1:19000}
SFTP=${E2E_SFTP:-127.0.0.1:12222} # set E2E_SFTP (or E2E_HTTP, E2E_S3) when a port is taken
PASS=e2e-password-1
PID=""

cleanup() {
  [ -n "${HOLD_PID:-}" ] && kill "$HOLD_PID" 2>/dev/null
  [ -n "${TEXT_PID:-}" ] && kill "$TEXT_PID" 2>/dev/null
  [ -n "${PLUGIN_PID:-}" ] && kill "$PLUGIN_PID" 2>/dev/null
  [ -n "$PID" ] && kill "$PID" 2>/dev/null && wait "$PID" 2>/dev/null || true
  docker rm -f "$PG" >/dev/null 2>&1 || true
  if [ "${KEEP:-}" = "" ]; then rm -rf "$WORK"; else echo "work dir: $WORK"; fi
}
trap cleanup EXIT

step() { printf '\n\033[1;34m== %s\033[0m\n' "$*"; }
fail() { printf '\033[1;31mFAIL: %s\033[0m\n' "$*"; [ -f "$WORK/server.log" ] && tail -40 "$WORK/server.log"; exit 1; }

step "build"
(cd "$ROOT" && go build -o "$WORK/tildoc" ./cmd/tildoc)

step "postgres"
docker rm -f "$PG" >/dev/null 2>&1 || true
docker run -d --rm --name "$PG" -p 127.0.0.1:$PGPORT:5432 -e POSTGRES_PASSWORD=e2e -e POSTGRES_DB=tildoc \
  --tmpfs /var/lib/postgresql:rw postgres:18-alpine >/dev/null
for i in $(seq 1 60); do docker exec "$PG" pg_isready -U postgres -d tildoc >/dev/null 2>&1 && break; sleep 0.5; done
sleep 1

export TILDOC_MIGRATE_DATABASE_URL="postgres://postgres:e2e@127.0.0.1:$PGPORT/tildoc?sslmode=disable"
export TILDOC_DB_APP_PASSWORD=e2e-app
export TILDOC_DATABASE_URL="postgres://tildoc_app:e2e-app@127.0.0.1:$PGPORT/tildoc?sslmode=disable"
export TILDOC_MASTER_KEY="$(head -c 32 /dev/urandom | base64)"
export TILDOC_DATA_DIR="$WORK/data"
export TILDOC_HTTP_ADDR=$HTTP TILDOC_S3_ADDR=$S3 TILDOC_SFTP_ADDR=$SFTP
export TILDOC_COOKIE_SECURE=false TILDOC_LOG_LEVEL=debug
export TILDOC_PLUGIN_DIR="$WORK/plugins:$ROOT/plugins/tildoc-text/manifests:$ROOT/plugins/tildoc-ocr/manifests"
export TILDOC_TEXT_URL=http://127.0.0.1:18991 TILDOC_OCR_URL=http://127.0.0.1:18992
mkdir -p "$WORK/plugins"
printf '{"name":"e2e-hold","priority":10,"access":"hold","changes":["access"],"concurrency":1000,"url":"http://127.0.0.1:18993"}
' >"$WORK/plugins/e2e.json"

step "start tildoc"
"$WORK/tildoc" migrate || fail "migrate"
echo "$PASS" | "$WORK/tildoc" user create -username alice -admin >/dev/null
"$WORK/tildoc" all >"$WORK/server.log" 2>&1 &
PID=$!
for i in $(seq 1 50); do curl -sf "http://$HTTP/api/v1/health" >/dev/null && break; sleep 0.2; done
(cd "$ROOT/plugins/tildoc-text" && go build -o "$WORK/tildoc-text" .) || fail "build tildoc-text"
(cd "$ROOT/plugins/tildoc-ocr" && go build -o "$WORK/tildoc-ocr" .) || fail "build tildoc-ocr"
(cd "$ROOT" && go build -o "$WORK/holdplugin" ./test/e2e/holdplugin) || fail "build the test plugin"
"$WORK/holdplugin" "http://$HTTP" 127.0.0.1:18993 >"$WORK/hold.log" 2>&1 &
HOLD_PID=$!
PLUGIN_LISTEN=127.0.0.1:18991 TILDOC_URL="http://$HTTP" "$WORK/tildoc-text" >"$WORK/text.log" 2>&1 &
TEXT_PID=$!
PLUGIN_LISTEN=127.0.0.1:18992 TILDOC_URL="http://$HTTP" "$WORK/tildoc-ocr" >"$WORK/ocr.log" 2>&1 &
PLUGIN_PID=$!
curl -sf "http://$HTTP/api/v1/health" >/dev/null || fail "server did not start"

step "login + access key"
TOKEN=$(curl -sf -X POST "http://$HTTP/api/v1/auth/login" -H 'Content-Type: application/json' \
  -d "{\"username\":\"alice\",\"password\":\"$PASS\"}" | sed -E 's/.*"token":"([^"]+)".*/\1/')
KEYJSON=$(curl -sf -X POST "http://$HTTP/api/v1/me/access-keys" -H "Authorization: Bearer $TOKEN" \
  -H 'Content-Type: application/json' -d '{"label":"e2e"}')
AK=$(echo "$KEYJSON" | sed -E 's/.*"id":"([^"]+)".*/\1/')
SK=$(echo "$KEYJSON" | sed -E 's/.*"secret":"([^"]+)".*/\1/')
[ ${#AK} -eq 20 ] && [ ${#SK} -eq 40 ] || fail "access key: $KEYJSON"

mkdir -p "$WORK/src/Scans/2024" "$WORK/src/Notes"
head -c 12000000 /dev/urandom >"$WORK/src/Scans/2024/big.bin"     # multipart for aws-cli (>8MB)
echo "hello from aws" >"$WORK/src/Notes/hello.txt"
printf 'Übergrößenträger – ünïcödé\n' >"$WORK/src/Notes/ümlaut name.txt"
cp "$WORK/src/Notes/hello.txt" "$WORK/src/Notes/duplicate.txt"
chmod -R a+rwX "$WORK/src"

AWS=(docker run --rm --network host -v "$WORK:/w" -e AWS_ACCESS_KEY_ID="$AK" -e AWS_SECRET_ACCESS_KEY="$SK"
     -e AWS_DEFAULT_REGION=us-east-1 amazon/aws-cli --endpoint-url "http://$S3")

step "aws-cli: ls / sync / cp / mv / rm / presign"
"${AWS[@]}" s3 ls | grep -q alice || fail "aws s3 ls"
"${AWS[@]}" s3 sync /w/src s3://alice/aws >/dev/null || fail "aws sync"
"${AWS[@]}" s3 ls --recursive s3://alice/aws/ | tee "$WORK/ls.txt"
grep -q "aws/Scans/2024/big.bin" "$WORK/ls.txt" || fail "multipart object missing"
grep -q "ümlaut name.txt" "$WORK/ls.txt" || fail "unicode key missing"
"${AWS[@]}" s3 cp s3://alice/aws/Scans/2024/big.bin /w/big.down >/dev/null || fail "aws download"
cmp "$WORK/src/Scans/2024/big.bin" "$WORK/big.down" || fail "multipart content differs"
"${AWS[@]}" s3 mv s3://alice/aws/Notes/hello.txt s3://alice/aws/Notes/renamed.txt >/dev/null || fail "aws mv"
"${AWS[@]}" s3 cp s3://alice/aws/Notes/renamed.txt - | grep -q "hello from aws" || fail "aws cat after mv"
"${AWS[@]}" s3api put-object --bucket alice --key aws/api.txt --body /w/src/Notes/hello.txt --checksum-algorithm CRC32 >/dev/null || fail "put-object crc32"
"${AWS[@]}" s3api head-object --bucket alice --key aws/api.txt >/dev/null || fail "head-object"
URL=$("${AWS[@]}" s3 presign s3://alice/aws/api.txt --expires-in 300)
curl -sf "$URL" | grep -q "hello from aws" || fail "presigned GET"
"${AWS[@]}" s3 rm s3://alice/aws/api.txt >/dev/null || fail "aws rm"
"${AWS[@]}" s3 sync /w/src s3://alice/aws --delete >/dev/null || fail "aws sync 2"

step "same content, two paths (duplicate.txt and hello.txt are two documents)"
SEARCH=$(curl -sf "http://$HTTP/api/v1/search?q=hello" -H "Authorization: Bearer $TOKEN")
echo "$SEARCH" | grep -q '"link_count":2' && fail "equal content must not join documents: $SEARCH"

step "aws-cli: object tagging maps to tildoc tags"
"${AWS[@]}" s3api put-object-tagging --bucket alice --key aws/Notes/duplicate.txt \
  --tagging '{"TagSet":[{"Key":"Steuer 2025","Value":""},{"Key":"Belege","Value":""}]}' || fail "put-object-tagging"
"${AWS[@]}" s3api get-object-tagging --bucket alice --key aws/Notes/duplicate.txt | tee "$WORK/tags.json"
grep -q '"Steuer 2025"' "$WORK/tags.json" && grep -q '"Belege"' "$WORK/tags.json" || fail "get-object-tagging"
curl -sf "http://$HTTP/api/v1/tags" -H "Authorization: Bearer $TOKEN" | grep -q '"name":"Steuer 2025","color":"","count":1' \
  || fail "tag not visible in the API"

RC=(docker run --rm --network host --user "$(id -u):$(id -g)" -v "$WORK:/w" -e RCLONE_CONFIG=/w/rclone.conf rclone/rclone)
cat >"$WORK/rclone.conf" <<EOF
[s3]
type = s3
provider = Other
access_key_id = $AK
secret_access_key = $SK
endpoint = http://$S3
region = us-east-1
directory_markers = true

[dav]
type = webdav
url = http://$HTTP/dav
vendor = other
user = alice
pass = $(docker run --rm rclone/rclone obscure "$SK")

[sftp]
type = sftp
host = ${SFTP%:*}
port = ${SFTP#*:}
user = alice
pass = $(docker run --rm rclone/rclone obscure "$SK")
shell_type = none
known_hosts_file = none
EOF

for R in s3 dav sftp; do
  step "rclone $R: copy / check / moveto / mkdir / rmdir / purge"
  "${RC[@]}" copy /w/src "$R:alice/rc-$R" || fail "rclone $R copy"
  "${RC[@]}" check /w/src "$R:alice/rc-$R" --one-way || fail "rclone $R check"
  "${RC[@]}" moveto "$R:alice/rc-$R/Notes/hello.txt" "$R:alice/rc-$R/Notes/moved.txt" || fail "rclone $R moveto"
  "${RC[@]}" cat "$R:alice/rc-$R/Notes/moved.txt" | grep -q "hello from aws" || fail "rclone $R cat"
  "${RC[@]}" mkdir "$R:alice/rc-$R/EmptyDir" || fail "rclone $R mkdir"
  "${RC[@]}" lsf --dirs-only "$R:alice/rc-$R" | grep -q "EmptyDir/" || fail "rclone $R empty dir not listed"
  "${RC[@]}" rmdir "$R:alice/rc-$R/EmptyDir" || fail "rclone $R rmdir"
  "${RC[@]}" lsf --dirs-only "$R:alice/rc-$R" | grep -q "EmptyDir/" && fail "rclone $R rmdir had no effect"
  # overwrite -> new version
  echo "second version, longer" >"$WORK/v2.txt"
  "${RC[@]}" copyto /w/v2.txt "$R:alice/rc-$R/Notes/moved.txt" || fail "rclone $R overwrite"
  "${RC[@]}" cat "$R:alice/rc-$R/Notes/moved.txt" | grep -q "second version" || fail "rclone $R overwrite content"
  "${RC[@]}" purge "$R:alice/rc-$R" || fail "rclone $R purge"
done

step "versions kept on overwrite (sftp)"
"${RC[@]}" copyto /w/src/Notes/hello.txt sftp:alice/ver.txt
"${RC[@]}" copyto /w/v2.txt sftp:alice/ver.txt
ROOTF=$(curl -sf "http://$HTTP/api/v1/spaces" -H "Authorization: Bearer $TOKEN" | sed -E 's/.*"root_folder_id":"([^"]+)".*/\1/')
curl -sf "http://$HTTP/api/v1/folders/$ROOTF" -H "Authorization: Bearer $TOKEN" | grep -q '"name":"ver.txt"[^}]*"version":2' \
  || fail "expected version 2 for ver.txt"

step "append-only space: every protocol adds, none changes"
SPACE=$(curl -sf "http://$HTTP/api/v1/spaces" -H "Authorization: Bearer $TOKEN" | sed -E 's/^\[\{"id":"([^"]+)".*/\1/')
policy() { curl -sf -X PATCH "http://$HTTP/api/v1/spaces/$SPACE/settings" -H "Authorization: Bearer $TOKEN" \
  -H 'Content-Type: application/json' -d "{\"write_policy\":\"$1\"}" >/dev/null || fail "set policy $1"; }
RC1=("${RC[@]}" --retries 1 --low-level-retries 1)
policy append_only
echo new >"$WORK/ao-new.txt"; echo changed >"$WORK/ao-changed.txt"
"${AWS[@]}" s3 cp /w/ao-new.txt s3://alice/ao-s3.txt >/dev/null || fail "s3 add in append-only"
"${RC1[@]}" copyto /w/ao-new.txt dav:alice/ao-dav.txt || fail "webdav add in append-only"
"${RC1[@]}" copyto --inplace /w/ao-new.txt sftp:alice/ao-sftp.txt || fail "sftp add in append-only"
"${AWS[@]}" s3 cp /w/ao-changed.txt s3://alice/ao-s3.txt >/dev/null 2>&1 && fail "s3 overwrote in append-only"
"${AWS[@]}" s3 rm s3://alice/ao-s3.txt >/dev/null 2>&1 && fail "s3 deleted in append-only"
"${RC1[@]}" copyto /w/ao-changed.txt dav:alice/ao-dav.txt 2>/dev/null && fail "webdav overwrote in append-only"
"${RC1[@]}" deletefile dav:alice/ao-dav.txt 2>/dev/null && fail "webdav deleted in append-only"
"${RC1[@]}" copyto --inplace /w/ao-changed.txt sftp:alice/ao-sftp.txt 2>/dev/null && fail "sftp overwrote in append-only"
"${RC1[@]}" moveto sftp:alice/ao-sftp.txt sftp:alice/ao-moved.txt 2>/dev/null && fail "sftp renamed in append-only"
policy open
"${AWS[@]}" s3 cp s3://alice/ao-s3.txt - | grep -q new || fail "append-only file changed"

step "a plugin that holds: no protocol reads the file until it is done"
curl -sf -X PATCH "http://$HTTP/api/v1/admin/plugins/e2e-hold" -H "Authorization: Bearer $TOKEN" -H 'Content-Type: application/json' -d '{"enabled":true}' >/dev/null || fail "enable plugin"
finish_jobs() {
  sleep 3 # the worker hands jobs over every two seconds
  curl -sf -X POST http://127.0.0.1:18993/finish || fail "complete jobs"
}
finish_jobs
echo "held content" >"$WORK/held.txt"
"${AWS[@]}" s3 cp /w/held.txt s3://alice/held.txt >/dev/null || fail "upload held file"
"${AWS[@]}" s3 cp s3://alice/held.txt - >/dev/null 2>&1 && fail "s3 read a held file"
"${RC1[@]}" cat dav:alice/held.txt 2>/dev/null && fail "webdav read a held file"
"${RC1[@]}" cat sftp:alice/held.txt 2>/dev/null && fail "sftp read a held file"
finish_jobs
"${AWS[@]}" s3 cp s3://alice/held.txt - | grep -q "held content" || fail "released file not readable"
curl -sf -X PATCH "http://$HTTP/api/v1/admin/plugins/e2e-hold" -H "Authorization: Bearer $TOKEN" -H 'Content-Type: application/json' -d '{"enabled":false}' >/dev/null || fail "disable plugin"

step "collections are read-only folders in WebDAV and SFTP"
DOC=$(curl -sf "http://$HTTP/api/v1/search?q=ver.txt" -H "Authorization: Bearer $TOKEN" | sed -E 's/.*"document_id":"([^"]+)".*/\1/')
COLL=$(curl -sf -X POST "http://$HTTP/api/v1/collections" -H "Authorization: Bearer $TOKEN" -H 'Content-Type: application/json' \
  -d '{"name":"Steuer 2025"}' | sed -E 's/.*"id":"([^"]+)".*/\1/')
curl -sf -X POST "http://$HTTP/api/v1/collections/$COLL/items" -H "Authorization: Bearer $TOKEN" -H 'Content-Type: application/json' \
  -d "{\"document_ids\":[\"$DOC\"]}" >/dev/null || fail "add to collection"
for R in dav sftp; do
  "${RC[@]}" lsf "$R:" | grep -q "@collections/" || fail "rclone $R: /@collections missing"
  "${RC[@]}" lsf "$R:@collections/Steuer 2025" | grep -qx "ver.txt" || fail "rclone $R: collection listing"
  "${RC[@]}" cat "$R:@collections/Steuer 2025/ver.txt" | grep -q "second version" || fail "rclone $R: collection read"
  "${RC[@]}" copyto /w/v2.txt "$R:@collections/Steuer 2025/new.txt" 2>/dev/null && fail "rclone $R: wrote into a collection"
done

step "worker processed text files"
for i in $(seq 1 30); do
  curl -sf "http://$HTTP/api/v1/search?q=Übergrößenträger" -H "Authorization: Bearer $TOKEN" | grep -q '"total":[1-9]' && break
  sleep 0.5
done
curl -sf "http://$HTTP/api/v1/search?q=Übergrößenträger" -H "Authorization: Bearer $TOKEN" | grep -q '"total":[1-9]' \
  || fail "full text search did not find extracted text"

step "export / import / backup via CLI and REST"
"$WORK/tildoc" export -user alice -space alice -format zip -o "$WORK/alice.zip" >/dev/null || fail "cli zip export"
python3 -m zipfile -t "$WORK/alice.zip" >/dev/null || fail "zip archive is not valid"
python3 -m zipfile -l "$WORK/alice.zip" | grep -q "alice/ver.txt" || fail "zip lacks the shown structure"
if command -v unzip >/dev/null; then unzip -tq "$WORK/alice.zip" >/dev/null || fail "unzip test"; fi
curl -sf -o "$WORK/rest.tildoc" "http://$HTTP/api/v1/spaces/alice/export?format=bundle" -H "Authorization: Bearer $TOKEN" \
  || curl -sf -o "$WORK/rest.tildoc" "http://$HTTP/api/v1/spaces/$(curl -sf "http://$HTTP/api/v1/spaces" -H "Authorization: Bearer $TOKEN" | sed -E 's/.*"id":"([^"]+)","slug":"alice".*/\1/')/export?format=bundle" -H "Authorization: Bearer $TOKEN" \
  || fail "rest bundle export"
tar -tf "$WORK/rest.tildoc" >"$WORK/bundle.list" || fail "bundle is not a tar archive"
[ "$(sed -n 1p "$WORK/bundle.list")" = "manifest.json" ] || fail "bundle must start with manifest.json"
"$WORK/tildoc" import -user alice -space-name "Kopie" "$WORK/rest.tildoc" | tee "$WORK/import.json"
grep -q '"blobs_new": 0' "$WORK/import.json" || fail "re-import on the same server stored content again"
TR=$(curl -sf -X POST "http://$HTTP/api/v1/transfers?kind=import_bundle&space_name=Rest" -H "Authorization: Bearer $TOKEN" \
  --data-binary "@$WORK/rest.tildoc" | sed -E 's/.*"id":"([^"]+)".*/\1/')
for i in $(seq 1 60); do curl -sf "http://$HTTP/api/v1/transfers/$TR" -H "Authorization: Bearer $TOKEN" | grep -q '"status":"done"' && break; sleep 0.5; done
curl -sf "http://$HTTP/api/v1/transfers/$TR" -H "Authorization: Bearer $TOKEN" | grep -q '"status":"done"' || fail "import transfer"
TILDOC_BACKUP_DIR="$WORK/backups" "$WORK/tildoc" backup full >"$WORK/full.path" || fail "backup full"
echo "after the full backup" | "$WORK/tildoc" user create -username dora >/dev/null
TILDOC_BACKUP_DIR="$WORK/backups" "$WORK/tildoc" backup differential >"$WORK/diff.path" || fail "backup differential"
"$WORK/tildoc" backup verify "$(cat "$WORK/full.path")" "$(cat "$WORK/diff.path")" | grep -q '"users": 2' || fail "backup verify"

grep -q "panic" "$WORK/server.log" && fail "server log contains panic"
printf '\n\033[1;32mE2E PASSED\033[0m\n'
