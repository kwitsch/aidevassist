#!/usr/bin/env bats
# Runs install.sh with a PATH that holds only stub commands, so the result does not depend on the host.

setup() {
  SCRIPT="$BATS_TEST_DIRNAME/../install.sh"
  BIN="$BATS_TEST_TMPDIR/bin"
  export HOME="$BATS_TEST_TMPDIR/home" TMPDIR="$BATS_TEST_TMPDIR/tmp"
  unset XDG_STATE_HOME XDG_CONFIG_HOME XDG_DATA_HOME
  mkdir -p "$BIN" "$HOME" "$TMPDIR"
  stub uname 'case $1 in -s) echo Linux ;; -m) echo x86_64 ;; esac'
  stub id 'echo 1000'
  for tool in curl systemctl git rg claude gitleaks; do stub "$tool" 'exit 0'; done
  stub codebase-memory-mcp "echo codebase-memory-mcp $(pin CBM_VERSION)"
  stub node 'echo v26.1.0'
  stub sudo "echo \"\$*\" >>'$BATS_TEST_TMPDIR/sudo.log'; exit 1"
  for tool in cat grep tar sha256sum mktemp mkdir mv rm cp chmod ln gzip xz; do ln -s "$(command -v "$tool")" "$BIN/$tool"; done
}

# No test may reach sudo: the script never calls it.
teardown() {
  [ ! -e "$BATS_TEST_TMPDIR/sudo.log" ]
}

# stub <name> <body>: an executable in the stub PATH.
stub() {
  printf '#!%s\n%s\n' "$BASH" "$2" >"$BIN/$1"
  chmod +x "$BIN/$1"
}

# pin <NAME>: the value of `readonly PIN_<NAME>="..."` in the script under test.
pin() {
  local line
  line=$(grep "^readonly PIN_$1=" "$SCRIPT")
  line=${line#*=\"}
  printf '%s\n' "${line%\"}"
}

# row <tool> <state>: the tool table printed a row for <tool> in <state>.
row() {
  grep -Eq "^  $1 +[a-z]+ +$2\$" <<<"$output"
}

# seed_log <tool> <version> <paths>: appends a line to the installed-tools log at its default location.
seed_log() {
  mkdir -p "$HOME/.local/state/aidevassist"
  printf '%s\t%s\t%s\n' "$1" "$2" "$3" >>"$HOME/.local/state/aidevassist/installed-tools.tsv"
}

# put_file <path> <content>: an executable file with this content, parent directories included.
put_file() {
  mkdir -p "${1%/*}"
  printf '%s\n' "$2" >"$1"
  chmod +x "$1"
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
  [[ "$output" != *"  node "* ]]
  [[ "$output" != *"  claude "* ]]
}

@test "a missing optional tool only warns" {
  rm "$BIN/gitleaks"
  install
  [ "$status" -eq 70 ]
  [[ "$output" == *"warning: gitleaks is missing"* ]]
}

@test "the installer no longer checks the TypeScript language server" {
  local tsls=typescript-language
  tsls+=-server
  install
  [ "$status" -eq 70 ]
  [[ "$output" != *"$tsls"* ]]
}

@test "--help says that --no-plugin also skips node and documents exit code 1" {
  install --help
  [ "$status" -eq 0 ]
  [[ "$output" == *"do not install the Claude Code plugin (also skips node)"* ]]
  [[ "$output" == *"Exit codes: 1 a step failed after installation started, 2 a required tool is missing or a download failed its checksum, 3 configuration values are missing, 64 usage error."* ]]
}

@test "--no-tools never offers an installation" {
  rm "$BIN/rg"
  install --yes --no-tools
  [ "$status" -eq 2 ]
}

# claude_stub <plugin list json> <marketplace list json>: logs every call to $CLAUDE_LOG and answers the two list queries.
claude_stub() {
  CLAUDE_LOG="$BATS_TEST_TMPDIR/claude.log"
  printf '%s' "$1" >"$BATS_TEST_TMPDIR/plugins.json"
  printf '%s' "$2" >"$BATS_TEST_TMPDIR/marketplaces.json"
  : >"$CLAUDE_LOG"
  stub claude "echo \"\$*\" >>'$CLAUDE_LOG'
case \"\$*\" in
  'plugin list --json') cat '$BATS_TEST_TMPDIR/plugins.json' ;;
  'plugin marketplace list --json') cat '$BATS_TEST_TMPDIR/marketplaces.json' ;;
esac"
}

@test "a missing claude aborts hard, even with --yes, and does not try to install it" {
  rm "$BIN/claude"
  install --yes
  [ "$status" -eq 2 ]
  [[ "$output" == *"Claude Code is not installed"* ]]
  [[ "$output" != *"Install claude"* ]]
}

@test "--no-plugin does not need claude" {
  rm "$BIN/claude"
  install --no-plugin
  [ "$status" -eq 70 ]
  [[ "$output" != *"Claude Code is not installed"* ]]
}

@test "an installed plugin is updated, not installed again" {
  claude_stub '[{"id": "aidevassist@kwitsch-plugins", "version": "0.1.0"}]' '[{"name": "kwitsch-plugins"}]'
  install
  [ "$status" -eq 70 ]
  grep -qx 'plugin update aidevassist@kwitsch-plugins' "$CLAUDE_LOG"
  ! grep -q 'plugin install' "$CLAUDE_LOG"
}

@test "a missing plugin is installed with --yes, adding the marketplace first when it is absent" {
  claude_stub '[{"id": "other@somewhere"}]' '[]'
  install --yes
  [ "$status" -eq 70 ]
  grep -qx 'plugin marketplace add kwitsch/claude-plugins' "$CLAUDE_LOG"
  grep -qx 'plugin install aidevassist@kwitsch-plugins' "$CLAUDE_LOG"
  ! grep -q 'plugin update' "$CLAUDE_LOG"
}

@test "a missing plugin is installed without re-adding a known marketplace" {
  claude_stub '[]' '[{"name": "kwitsch-plugins"}]'
  install --yes
  grep -qx 'plugin install aidevassist@kwitsch-plugins' "$CLAUDE_LOG"
  ! grep -q 'marketplace add' "$CLAUDE_LOG"
}

@test "a missing plugin is not installed when the question is not answered with yes" {
  claude_stub '[]' '[{"name": "kwitsch-plugins"}]'
  install
  [ "$status" -eq 70 ]
  ! grep -q 'plugin install' "$CLAUDE_LOG"
  [[ "$output" == *"plugin not installed"* ]]
}

@test "--no-plugin never touches the plugin" {
  claude_stub '[]' '[]'
  install --yes --no-plugin
  ! grep -q 'plugin' "$CLAUDE_LOG"
}

@test "every tool has a pinned version, codebase-memory-mcp is pinned to 0.13.0" {
  local name
  for name in NODE RG CBM GITLEAKS; do
    [[ "$(pin "${name}_VERSION")" =~ ^[0-9]+\.[0-9]+\.[0-9]+$ ]]
  done
  [ "$(pin CBM_VERSION)" = 0.13.0 ]
  [[ "$(pin NODE_VERSION)" == 26.* ]]
}

@test "a codebase-memory-mcp in PATH that does not report the pin is outdated" {
  stub codebase-memory-mcp 'echo codebase-memory-mcp 0.0.1'
  install
  [ "$status" -eq 2 ]
  row codebase-memory-mcp outdated
}

@test "a tool recorded in the installed-tools log is ok even when ~/.local/bin is not in PATH" {
  rm "$BIN/rg"
  put_file "$HOME/.local/bin/rg" 'logged rg'
  seed_log rg "$(pin RG_VERSION)" "$HOME/.local/bin/rg"
  install
  [ "$status" -eq 70 ]
  row rg ok
}

@test "XDG_STATE_HOME moves the installed-tools log" {
  export XDG_STATE_HOME="$BATS_TEST_TMPDIR/state"
  rm "$BIN/rg"
  put_file "$HOME/.local/bin/rg" 'logged rg'
  mkdir -p "$XDG_STATE_HOME/aidevassist"
  printf 'rg\t%s\t%s\n' "$(pin RG_VERSION)" "$HOME/.local/bin/rg" >"$XDG_STATE_HOME/aidevassist/installed-tools.tsv"
  install
  [ "$status" -eq 70 ]
  row rg ok
}

@test "a logged tool whose file is gone is missing, even when another copy is in PATH" {
  seed_log rg "$(pin RG_VERSION)" "$HOME/.local/bin/rg"
  install
  [ "$status" -eq 2 ]
  row rg missing
}

@test "a logged tool at another version is an update; a logged codebase-memory-mcp at another version is outdated" {
  rm "$BIN/gitleaks" "$BIN/codebase-memory-mcp"
  put_file "$HOME/.local/bin/gitleaks" 'old gitleaks'
  put_file "$HOME/.local/bin/codebase-memory-mcp" 'old cbm'
  seed_log gitleaks 0.0.1 "$HOME/.local/bin/gitleaks"
  seed_log codebase-memory-mcp 0.0.1 "$HOME/.local/bin/codebase-memory-mcp"
  install
  [ "$status" -eq 2 ]
  row gitleaks update
  row codebase-memory-mcp outdated
}

@test "malformed log lines and unknown tools in the log are ignored" {
  rm "$BIN/rg"
  put_file "$HOME/.local/bin/rg" 'rg'
  seed_log units 1 "$HOME/unit"
  printf 'rg\t%s\n' "$(pin RG_VERSION)" >>"$HOME/.local/state/aidevassist/installed-tools.tsv"
  install
  [ "$status" -eq 2 ]
  row rg missing
}
