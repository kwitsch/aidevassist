#!/usr/bin/env bash
# Test stub for gh. Logs every call to $STUB_DIR/gh.log with its arguments kept apart (NUL after each, --end-of-call-- after
# the last) and serves $STUB_DIR/releases.json and $STUB_DIR/prs.json. $STUB_DIR/fail lists what is refused: `releases`,
# `pr create`, `api --method PATCH` or the file name of a workflow.
set -euo pipefail

printf '%s\0' "$@" --end-of-call-- >>"$STUB_DIR/gh.log"

refuse_listed() {
  if grep -qxF -- "$1" "$STUB_DIR/fail"; then
    echo "stub gh: $1 refused" >&2
    exit 1
  fi
}

# option <name> <args...>: the value of an option, nothing when it is absent.
option() {
  local name=$1
  shift
  while [ $# -gt 1 ]; do
    if [ "$1" = "$name" ]; then
      printf '%s\n' "$2"
      return 0
    fi
    shift
  done
}

case "$1 $2" in
"api repos/"*"/releases?per_page=100")
  refuse_listed releases
  cat "$STUB_DIR/releases.json"
  ;;
"api --method")
  refuse_listed "api --method PATCH"
  echo '{}'
  ;;
"pr list")
  jq --arg state "$(option --state "$@")" --arg head "$(option --head "$@")" \
    'map(select(($state == "all" or .state == ($state | ascii_upcase) or ($state == "closed" and .state == "MERGED")) and ($head == "" or .headRefName == $head)))' "$STUB_DIR/prs.json"
  ;;
"pr create")
  refuse_listed "pr create"
  echo https://example.test/pull/1
  ;;
"workflow run") refuse_listed "$3" ;;
*) exit 2 ;;
esac
