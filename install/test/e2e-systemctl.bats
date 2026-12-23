#!/usr/bin/env bats
# Runs .github/scripts/e2e-systemctl.sh, the systemctl stub of the container test, without Docker: a copy whose state directory is
# below the test directory, with a fake daemon that only binds the socket.

setup() {
  command -v python3 >/dev/null || skip "python3 is not installed"
  export HOME="$BATS_TEST_TMPDIR/home" AIDEVASSIST_SOCKET="$BATS_TEST_TMPDIR/d.sock"
  STATE="$BATS_TEST_TMPDIR/state"
  CTL="$BATS_TEST_TMPDIR/systemctl"
  mkdir -p "$HOME/.local/bin"
  sed "s|^readonly S=.*|readonly S=$STATE|" "$BATS_TEST_DIRNAME/../../.github/scripts/e2e-systemctl.sh" >"$CTL"
  grep -qxF "readonly S=$STATE" "$CTL"
  cat >"$HOME/.local/bin/aidevassist" <<'EOF'
#!/usr/bin/env bash
exec python3 -I -c '
import socket
import sys
import time

s = socket.socket(socket.AF_UNIX)
s.bind(sys.argv[1])
s.listen()
time.sleep(60)
' "$AIDEVASSIST_SOCKET"
EOF
  chmod +x "$HOME/.local/bin/aidevassist"
}

teardown() {
  if [ -f "$STATE/pid" ]; then kill "$(cat "$STATE/pid")" 2>/dev/null || true; fi
}

# ctl <arguments>: one stub call; fd 3 is closed because the daemon would keep it open and bats waits for it.
ctl() {
  run bash "$CTL" --user "$@" 3>&-
}

@test "e2e systemctl: a reload of the service is an unexpected call" {
  ctl reload aidevassist.service
  [ "$status" -eq 1 ]
  grep -qxF -- '--user reload aidevassist.service' "$STATE/unexpected.log"
}

@test "e2e systemctl: the socket listens while the daemon runs, and starting it twice keeps the daemon" {
  ctl is-active --quiet aidevassist.socket
  [ "$status" -eq 1 ]
  ctl start aidevassist.socket
  [ "$status" -eq 0 ]
  ctl is-active --quiet aidevassist.socket
  [ "$status" -eq 0 ]
  pid=$(cat "$STATE/pid")
  ctl start aidevassist.socket
  [ "$status" -eq 0 ]
  [ "$(cat "$STATE/pid")" = "$pid" ]
  ctl stop aidevassist.service
  [ "$status" -eq 0 ]
  ctl is-active --quiet aidevassist.socket
  [ "$status" -eq 1 ]
  [ ! -e "$STATE/unexpected.log" ]
}

@test "e2e systemctl: reset-failed succeeds without an effect" {
  ctl reset-failed aidevassist.service aidevassist.socket
  [ "$status" -eq 0 ]
  [ ! -e "$STATE/pid" ]
  [ ! -e "$STATE/unexpected.log" ]
}
