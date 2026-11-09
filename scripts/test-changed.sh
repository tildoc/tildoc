#!/usr/bin/env bash
# Runs the test suites a change needs: everything that differs from --base
# (default main), committed or not. --list only names them.
# A path this file doesn't know runs everything.
set -euo pipefail
cd "$(dirname "$0")/.."
BASE=main LIST=
while [ $# -gt 0 ]; do
  case "$1" in
    --base) BASE=$2; shift 2 ;;
    --list) LIST=1; shift ;;
    *) echo "usage: $0 [--base REF] [--list]" >&2; exit 2 ;;
  esac
done

declare -A need=()
add() { for s in "$@"; do need[$s]=1; done; }
while read -r f; do
  [ -n "$f" ] || continue
  case "$f" in
    docs/*|*.md|LICENSE|.github/*|.gitignore) ;;
    web/src/lib/i18n/locales/*) add i18n ;;
    web/*) add web ui ;;
    test/ui/*) add ui ;;
    test/e2e/run.sh) add e2e ;;
    test/e2e/*) add stack ;;
    internal/api/*|internal/core/*|internal/db/*) add go ui ;;
    internal/s3/*|internal/dav/*|internal/sftpd/*|internal/vfs/*) add go e2e ;;
    internal/worker/*) add go ;;
    plugins/*) add plugin stack ;;
    internal/blob/*|internal/config/*|internal/oidc/*|internal/testutil/*|internal/version/*|cmd/*) add go ;;
    *) add all ;;
  esac
done < <(git diff --name-only "$(git merge-base "$BASE" HEAD)"; git ls-files --others --exclude-standard)

run() {
  [ -n "${need[$1]:-}" ] || return 0
  if [ -n "$LIST" ]; then echo "$1"; return; fi
  printf '\n== %s\n' "$1"
  shift
  "$@"
}
if [ -n "${need[all]:-}" ]; then
  if [ -n "$LIST" ]; then echo all; else make test-full; fi
  exit
fi
[ ${#need[@]} -gt 0 ] || { echo "no tests needed"; exit 0; }
web_tests() { (cd web && npm test); }
i18n_check() { (cd web && npm run i18n:check); }
run i18n i18n_check
run web web_tests
run go make test
run plugin bash -c '(cd plugins/tildoc-text && go test ./...) && cd plugins/tildoc-ocr && go test ./...'
run e2e make e2e
run ui test/ui/run.sh
run stack test/e2e/compose.sh
