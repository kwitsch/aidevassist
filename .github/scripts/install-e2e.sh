#!/usr/bin/env bash
# Usage: bash .github/scripts/install-e2e.sh
# End-to-end test of install/install.sh: builds a v0.0.1 release of this checkout, serves it over local HTTPS (self-signed
# certificate trusted inside the image) and runs the real installer in an ubuntu:26.04 container as a non-root user with
# /usr/local mounted read-only: install, a second install that changes nothing, two installs that repair a config.toml with a removed key
# (daemon running, daemon given up), an install without Claude Code but with opencode (the plugin is installed, no backend is
# switched), --uninstall --purge and a second uninstall.
# systemctl is a stub (.github/scripts/e2e-systemctl.sh) that runs the daemon in foreground mode; opencode and node are stubs that
# only report a version. Tools come from their real upstream URLs. Needs docker, go, pnpm (with its install done), openssl,
# python3, curl, tar, sha256sum and network access.
set -euo pipefail

readonly IMAGE_BASE=ubuntu:26.04
readonly TAG=v0.0.1
readonly PORT=18443
readonly IMAGE=aidevassist-install-e2e
readonly NAME=aidevassist-install-e2e-$$
readonly STUB_DIR=/tmp/e2e-systemd
readonly HOME_DIR=/home/e2e

root=$(cd "$(dirname -- "${BASH_SOURCE[0]}")/../.." && pwd)
work=""
server_pid=""

fail() {
  printf 'install E2E: %s\n' "$*" >&2
  exit 1
}

# cleanup: EXIT trap. On failure it prints the stub call log, the daemon log and the run outputs first, then removes the
# container, stops the server and deletes the work directory.
# shellcheck disable=SC2317,SC2329 # only invoked through the EXIT trap
cleanup() {
  local rc=$? f
  if [ "$rc" != 0 ]; then
    echo "--- diagnostics (exit $rc) ---" >&2
    docker exec "$NAME" sh -c "cat $STUB_DIR/calls.log $STUB_DIR/daemon.log" >&2 || echo "(stub call log or daemon log not available)" >&2
    for f in "$work"/*.out "$work"/server.log; do
      [ -f "$f" ] || continue
      echo "--- ${f##*/} ---" >&2
      cat -- "$f" >&2
    done
  fi
  docker rm -f "$NAME" >/dev/null 2>&1 || echo "(container $NAME was not running)" >&2
  if [ -n "$server_pid" ]; then kill "$server_pid" 2>/dev/null || echo "(server $server_pid had already stopped)" >&2; fi
  if [ -n "$work" ]; then rm -rf -- "$work"; fi
}

# cx <command...>: runs a command in the container as the e2e user.
cx() {
  docker exec "$NAME" "$@"
}

# run <label> <expected exit> <install.sh args...>: runs the installer in the container with empty stub call and unexpected-call logs, keeps its
# output in $work/<label>.out and prints it.
run() {
  local label=$1 want=$2 rc=0
  shift 2
  echo "== $label: install.sh $*"
  cx sh -c "mkdir -p $STUB_DIR && : >$STUB_DIR/calls.log"
  docker exec "$NAME" bash /opt/e2e/install.sh "$@" </dev/null >"$work/$label.out" 2>&1 || rc=$?
  cat -- "$work/$label.out"
  [ "$rc" = "$want" ] || fail "$label exited $rc, expected $want"
  if cx test -s "$STUB_DIR/unexpected.log"; then
    cx cat "$STUB_DIR/unexpected.log" >&2
    fail "$label: unexpected systemctl call (above)"
  fi
}

# expect_rows <label> <"name state">...: the summary of the run has each row.
expect_rows() {
  local label=$1 row
  shift
  for row in "$@"; do
    grep -Eq "^  ${row% *} +${row##* }\$" "$work/$label.out" || fail "$label: no summary row '$row'"
  done
}

# expect_calls <label> <count> <arguments>: the last run called systemctl exactly <count> times with exactly these arguments.
expect_calls() {
  local log n
  log=$(cx cat "$STUB_DIR/calls.log")
  n=$(grep -cxF -- "$3" <<<"$log" || true)
  [ "$n" = "$2" ] || fail "$1: $n calls of 'systemctl $3', expected $2"
}

# add_removed_key: appends the s1 table, which no longer exists in the schema, to the container's config.toml.
add_removed_key() {
  cx sh -c "printf '\n[s1]\nurl = \"http://127.0.0.1:1\"\n' >>$HOME_DIR/.config/aidevassist/config.toml"
}

for tool in docker go openssl python3 curl tar sha256sum pnpm; do
  command -v "$tool" >/dev/null 2>&1 || fail "$tool is required on the host"
done

work=$(mktemp -d)
trap cleanup EXIT
mkdir -p "$work/stage" "$work/web/$TAG" "$work/ctx" "$work/usr-local"

echo "== release $TAG"
arch=$(go env GOARCH)
(cd "$root/services/aidevassist" && CGO_ENABLED=0 GOOS=linux GOARCH="$arch" go build -trimpath -ldflags "-s -w -X github.com/kwitsch/aidevassist/services/aidevassist/internal/api.Version=${TAG#v}" -o "$work/stage/aidevassist" ./cmd/aidevassist)
pnpm --dir "$root" --filter aidevassist-opencode build
cp -r "$root/units" "$root/LICENSE" "$root/THIRD_PARTY_NOTICES.md" "$work/stage/"
cp -r "$root/opencode/aidevassist/dist" "$work/stage/opencode-plugin"
tar -C "$work/stage" -czf "$work/web/$TAG/aidevassist_${TAG#v}_linux_$arch.tar.gz" aidevassist units opencode-plugin LICENSE THIRD_PARTY_NOTICES.md
(cd "$work/web/$TAG" && sha256sum -- *.tar.gz >checksums.txt)

echo "== certificate and HTTPS server on 127.0.0.1:$PORT"
openssl req -x509 -newkey rsa:2048 -nodes -days 1 -subj /CN=127.0.0.1 -addext subjectAltName=IP:127.0.0.1 -keyout "$work/key.pem" -out "$work/ctx/e2e-ca.crt" 2>"$work/openssl.log" || {
  cat -- "$work/openssl.log" >&2
  fail "could not create the test certificate"
}
python3 -I -c '
import ssl
import sys
from functools import partial
from http.server import SimpleHTTPRequestHandler, ThreadingHTTPServer

web, port, cert, key = sys.argv[1], int(sys.argv[2]), sys.argv[3], sys.argv[4]
httpd = ThreadingHTTPServer(("127.0.0.1", port), partial(SimpleHTTPRequestHandler, directory=web))
ctx = ssl.SSLContext(ssl.PROTOCOL_TLS_SERVER)
ctx.load_cert_chain(cert, key)
httpd.socket = ctx.wrap_socket(httpd.socket, server_side=True)
httpd.serve_forever()
' "$work/web" "$PORT" "$work/ctx/e2e-ca.crt" "$work/key.pem" >"$work/server.log" 2>&1 &
server_pid=$!
ready=0
for _ in $(seq 20); do
  if curl -fsS --cacert "$work/ctx/e2e-ca.crt" -o /dev/null "https://127.0.0.1:$PORT/$TAG/checksums.txt" 2>/dev/null; then
    ready=1
    break
  fi
  sleep 0.5
done
[ "$ready" = 1 ] || fail "the local HTTPS server on 127.0.0.1:$PORT did not answer within 10 s (port busy?)"

echo "== image $IMAGE from $IMAGE_BASE"
cp "$root/.github/scripts/e2e-systemctl.sh" "$work/ctx/systemctl"
cp "$root/install/install.sh" "$work/ctx/install.sh"
printf '#!/bin/sh\necho 2.7.0\n' >"$work/ctx/opencode"
printf '#!/bin/sh\necho v26.15.1\n' >"$work/ctx/node"
docker build -t "$IMAGE" --build-arg BASE="$IMAGE_BASE" -f - "$work/ctx" <<'EOF'
ARG BASE
FROM $BASE
RUN apt-get update && apt-get install -y --no-install-recommends curl git ca-certificates && rm -rf /var/lib/apt/lists/*
COPY e2e-ca.crt /usr/local/share/ca-certificates/aidevassist-e2e.crt
RUN update-ca-certificates
COPY --chmod=755 systemctl opencode node /opt/e2e/bin/
COPY --chmod=644 install.sh /opt/e2e/install.sh
RUN useradd -m e2e
USER e2e
WORKDIR /home/e2e
EOF

echo "== container $NAME"
docker run -d --init --name "$NAME" --network host \
  --mount "type=bind,source=$work/usr-local,target=/usr/local,readonly" \
  -e PATH=/opt/e2e/bin:/usr/bin:/bin \
  -e AIDEVASSIST_RELEASE_BASE="https://127.0.0.1:$PORT" \
  -e AIDEVASSIST_SOCKET=/tmp/e2e-run/aidevassist/daemon.sock \
  "$IMAGE" sleep infinity >/dev/null

echo "== preconditions"
[ "$(cx id -u)" != 0 ] || fail "the container user is root"
if cx sh -c "command -v codebase-memory-mcp" >/dev/null; then fail "codebase-memory-mcp is already in the container's PATH"; fi
if cx sh -c "command -v claude" >/dev/null; then fail "claude is in the container's PATH"; fi
mounts=$(cx cat /proc/mounts)
opts=""
while read -r _ mnt _ o _; do
  if [ "$mnt" = /usr/local ]; then opts=$o; fi
done <<<"$mounts"
[[ $opts =~ (^|,)ro(,|$) ]] || fail "/usr/local is not mounted read-only (options: ${opts:-no mount})"
home_before=$(cx find "$HOME_DIR" ! -type d)
sort <<<"$home_before" >"$work/home.before"
diff_before=$(docker diff "$NAME")
sort <<<"$diff_before" >"$work/diff.before"

run install1 0 --version "$TAG" --yes --no-plugin
expect_rows install1 "codebase-memory-mcp installed" "aidevassist installed" "units installed" "config updated"
calls=$(cx cat "$STUB_DIR/calls.log")
grep -qxF -- '--user enable --now aidevassist.socket' <<<"$calls" || fail "install1: the socket was not enabled"
for f in .local/bin/aidevassist .local/bin/codebase-memory-mcp .config/systemd/user/aidevassist.socket .config/systemd/user/aidevassist.service; do
  cx test -f "$HOME_DIR/$f" || fail "install1: $HOME_DIR/$f is missing"
done
pid=$(cx cat "$STUB_DIR/pid") || fail "install1: no daemon PID in $STUB_DIR/pid"

run install2 0 --version "$TAG" --yes --no-plugin
expect_rows install2 "tools unchanged" "aidevassist unchanged" "units unchanged" "config unchanged"
calls=$(cx cat "$STUB_DIR/calls.log")
if grep -E '^--user (enable|disable|start|stop|restart|reload|daemon-reload|reset-failed)( |$)' <<<"$calls"; then
  fail "install2: mutating systemctl call (above)"
fi
[ "$(cx cat "$STUB_DIR/pid")" = "$pid" ] || fail "install2: the daemon was restarted"

add_removed_key
run install3 0 --version "$TAG" --yes --no-plugin
expect_rows install3 "aidevassist unchanged" "units unchanged" "config updated"
grep -qxF '  removed s1.url' "$work/install3.out" || fail "install3: no line 'removed s1.url'"
expect_calls install3 1 '--user restart aidevassist.service'
expect_calls install3 0 '--user reload aidevassist.service'
cx "$HOME_DIR/.local/bin/aidevassist" config show >/dev/null || fail "install3: config show still refuses the file"

# the daemon has already given up on the broken file: service and socket are down, the socket is still enabled
cx systemctl --user stop aidevassist.service
add_removed_key
run install4 0 --version "$TAG" --yes --no-plugin
expect_rows install4 "config updated"
grep -qxF '  removed s1.url' "$work/install4.out" || fail "install4: no line 'removed s1.url'"
expect_calls install4 1 '--user start aidevassist.socket'
expect_calls install4 0 '--user restart aidevassist.service'
expect_calls install4 0 '--user enable --now aidevassist.socket'
pid=$(cx cat "$STUB_DIR/pid") || fail "install4: no daemon PID in $STUB_DIR/pid"

# Without Claude Code, with opencode: the plugin is installed and nothing is switched under --yes.
run install5 0 --version "$TAG" --yes
expect_rows install5 "plugin skipped" "opencode plugin installed" "config unchanged"
for f in index.mjs package.json; do
  cx test -f "$HOME_DIR/.local/share/aidevassist/opencode-plugin/$f" || fail "install5: the plugin file $f is missing"
done
for line in "loop.backend opencode_run" "explore.plan.mode opencode_run" "advise.backend opencode_run" "loop.opencode_run.model <provider/model>" "advise.opencode_run.model <provider/model>"; do
  grep -qF "aidevassist config set $line" "$work/install5.out" || fail "install5: no line 'config set $line'"
done
if cx grep -q opencode_run "$HOME_DIR/.config/aidevassist/config.toml"; then fail "install5: a backend was switched under --yes"; fi

run uninstall1 0 --uninstall --purge --yes
expect_rows uninstall1 "units removed" "aidevassist removed" "plugin skipped" "tools removed" "config removed" "state removed" "opencode plugin removed"
if cx sh -c "kill -0 $pid" 2>/dev/null; then fail "uninstall1: the daemon (pid $pid) is still running"; fi
home_after=$(cx find "$HOME_DIR" ! -type d ! -path "$HOME_DIR/.cache/*")
sort <<<"$home_after" >"$work/home.after"
diff -u "$work/home.before" "$work/home.after" || fail "uninstall1: the files in $HOME_DIR differ from before the installation (diff above)"

run uninstall2 0 --uninstall --purge --yes
grep -qxF 'Nothing to remove.' "$work/uninstall2.out" || fail "uninstall2: no 'Nothing to remove.'"

echo "== changes outside $HOME_DIR and /tmp"
diff_after=$(docker diff "$NAME")
sort <<<"$diff_after" >"$work/diff.after"
outside=""
while read -r _ p; do
  case $p in
  "" | /home | "$HOME_DIR" | /tmp | "$HOME_DIR"/* | /tmp/*) ;;
  *) outside+="$p"$'\n' ;;
  esac
done < <(comm -13 "$work/diff.before" "$work/diff.after")
[ -z "$outside" ] || fail "the container changed outside $HOME_DIR and /tmp:"$'\n'"$outside"

echo "install E2E passed"
