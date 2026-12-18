#!/usr/bin/env bats
# Runs install.sh with a PATH that holds only stub commands, so the result does not depend on the host.

setup() {
  SCRIPT="$BATS_TEST_DIRNAME/../install.sh"
  BIN="$BATS_TEST_TMPDIR/bin"
  mkdir -p "$BIN"
  stub uname 'case $1 in -s) echo Linux ;; -m) echo x86_64 ;; esac'
  stub id 'echo 1000'
  for tool in curl tar sha256sum mktemp systemctl git rg codebase-memory-mcp claude gitleaks typescript-language-server; do stub "$tool" 'exit 0'; done
  stub node 'echo v26.1.0'
  ln -s "$(command -v cat)" "$BIN/cat"
}

# stub <name> <body>: an executable in the stub PATH.
stub() {
  printf '#!%s\n%s\n' "$BASH" "$2" >"$BIN/$1"
  chmod +x "$BIN/$1"
}

# No controlling terminal (setsid) and only the stubs in PATH.
install() { PATH="$BIN" run "$(command -v setsid)" "$BASH" "$SCRIPT" "$@"; }

@test "the script starts from its last line only" {
  [ "$(tail -n 1 "$SCRIPT")" = 'main "$@"' ]
}

@test "--help prints the options and exits 0" {
  install --help
  [ "$status" -eq 0 ]
  [[ "$output" == *"--no-tools"* ]]
}

@test "an unknown option is a usage error" {
  install --frobnicate
  [ "$status" -eq 64 ]
}

@test "--set needs key=value" {
  install --set novalue
  [ "$status" -eq 64 ]
}

@test "root is refused" {
  stub id 'echo 0'
  install
  [ "$status" -eq 64 ]
  [[ "$output" == *"as root"* ]]
}

@test "a missing basic tool stops the preflight" {
  rm "$BIN/tar"
  install
  [ "$status" -eq 2 ]
  [[ "$output" == *"missing basic tools: tar"* ]]
}

@test "a missing required tool without a terminal exits 2 and names it" {
  rm "$BIN/rg" "$BIN/codebase-memory-mcp"
  install
  [ "$status" -eq 2 ]
  [[ "$output" == *"rg codebase-memory-mcp"* ]]
}

@test "an outdated node counts as missing" {
  stub node 'echo v22.4.0'
  install
  [ "$status" -eq 2 ]
  [[ "$output" == *"outdated"* ]]
}

@test "--no-plugin skips claude and node" {
  rm "$BIN/claude" "$BIN/node"
  install --no-plugin
  [ "$status" -eq 70 ]
}

@test "a missing optional tool only warns" {
  rm "$BIN/gitleaks"
  install
  [ "$status" -eq 70 ]
  [[ "$output" == *"warning: gitleaks is missing"* ]]
}

@test "a missing typescript-language-server only warns: definition and references fall back to text search" {
  rm "$BIN/typescript-language-server"
  install
  [ "$status" -eq 70 ]
  [[ "$output" == *"typescript-language-server"*"missing"* ]]
  [[ "$output" == *"warning: typescript-language-server is missing"* ]]
}

@test "--no-tools never offers an installation" {
  rm "$BIN/rg"
  install --yes --no-tools
  [ "$status" -eq 2 ]
}
