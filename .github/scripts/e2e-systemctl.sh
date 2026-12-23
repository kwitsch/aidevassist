#!/usr/bin/env bash
# Usage: systemctl --user [--quiet] <verb> [--now] <unit>
# systemctl stub of the install E2E (.github/scripts/install-e2e.sh), copied into the test image as /opt/e2e/bin/systemctl because
# the container has no systemd user manager. Every call is appended to /tmp/e2e-systemd/calls.log. The socket and service verbs
# install.sh uses start and stop `aidevassist daemon --foreground` (socket path from AIDEVASSIST_SOCKET); any other call fails and
# is also appended to /tmp/e2e-systemd/unexpected.log, which the E2E checks after every run, because install.sh calls systemctl
# inside conditions where a plain failure would read as "inactive".
set -euo pipefail

readonly S=/tmp/e2e-systemd
mkdir -p "$S"
printf '%s\n' "$*" >>"$S/calls.log"

die() {
  printf 'e2e-systemctl: %s\n' "$*" >&2
  exit 1
}

# running: the daemon recorded in $S/pid is alive.
running() {
  [ -f "$S/pid" ] && kill -0 "$(cat "$S/pid")" 2>/dev/null
}

# start_daemon: starts the foreground daemon detached from the caller's stdio and waits up to 10 s for its socket.
start_daemon() {
  local pid i
  : "${AIDEVASSIST_SOCKET:?AIDEVASSIST_SOCKET must be set}"
  rm -f -- "$AIDEVASSIST_SOCKET"
  setsid "$HOME/.local/bin/aidevassist" daemon --foreground </dev/null >>"$S/daemon.log" 2>&1 &
  pid=$!
  printf '%s\n' "$pid" >"$S/pid"
  for ((i = 0; i < 50; i++)); do
    if [ -S "$AIDEVASSIST_SOCKET" ]; then return 0; fi
    kill -0 "$pid" 2>/dev/null || die "the daemon exited during start (see $S/daemon.log)"
    sleep 0.2
  done
  die "the daemon did not create $AIDEVASSIST_SOCKET within 10 s"
}

# stop_daemon: sends SIGTERM to a running daemon and waits up to 10 s for it to exit.
stop_daemon() {
  local pid i
  if running; then
    pid=$(cat "$S/pid")
    kill -TERM "$pid"
    for ((i = 0; i < 50; i++)); do
      kill -0 "$pid" 2>/dev/null || break
      sleep 0.2
    done
    if kill -0 "$pid" 2>/dev/null; then die "the daemon (pid $pid) did not stop within 10 s"; fi
  fi
  rm -f -- "$S/pid"
}

# unexpected: records a call the stub does not know in $S/unexpected.log, which the E2E checks after every run, and fails it.
unexpected() {
  printf '%s\n' "$*" >>"$S/unexpected.log"
  die "unexpected call: systemctl $*"
}

[ "${1:-}" = --user ] || unexpected "$@"
shift
args=()
for a in "$@"; do
  if [ "$a" != --quiet ]; then args+=("$a"); fi
done
case "${args[*]}" in
show-environment | daemon-reload) ;;
"is-enabled aidevassist.socket")
  [ -f "$S/socket.enabled" ]
  ;;
"enable --now aidevassist.socket")
  touch "$S/socket.enabled"
  start_daemon
  ;;
"disable --now aidevassist.socket")
  rm -f -- "$S/socket.enabled"
  stop_daemon
  ;;
"is-active aidevassist.service")
  running
  ;;
# the foreground daemon stands for the socket: a listening socket is a running daemon
"is-active aidevassist.socket")
  running
  ;;
"reset-failed aidevassist.service aidevassist.socket") ;;
"start aidevassist.socket")
  running || start_daemon
  ;;
"restart aidevassist.service")
  stop_daemon
  start_daemon
  ;;
"stop aidevassist.service")
  stop_daemon
  ;;
*)
  unexpected --user "$@"
  ;;
esac
