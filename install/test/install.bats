#!/usr/bin/env bats
# Runs install.sh with a PATH that holds only stub commands, so the result does not depend on the host.

setup() {
  SCRIPT="$BATS_TEST_DIRNAME/../install.sh"
  BIN="$BATS_TEST_TMPDIR/bin"
  export HOME="$BATS_TEST_TMPDIR/home" TMPDIR="$BATS_TEST_TMPDIR/tmp"
  MARKER="$HOME/.local/state/aidevassist/restart-pending"
  unset XDG_STATE_HOME XDG_CONFIG_HOME XDG_DATA_HOME
  mkdir -p "$BIN" "$HOME" "$TMPDIR"
  stub uname 'case $1 in -s) echo Linux ;; -m) echo x86_64 ;; esac'
  stub id 'echo 1000'
  for tool in curl systemctl git claude; do stub "$tool" 'exit 0'; done
  stub codebase-memory-mcp "echo codebase-memory-mcp $(pin CBM_VERSION)"
  stub node 'echo v26.1.0'
  stub sudo "echo \"\$*\" >>'$BATS_TEST_TMPDIR/sudo.log'; exit 1"
  for tool in cat grep tar sha256sum mktemp mkdir mv rm cp chmod ln gzip xz cmp; do ln -s "$(command -v "$tool")" "$BIN/$tool"; done
  # The real timeout is never used: no sleeps, hermetic. A control file timeout.exit.<duration> forces that exit code for calls with that duration.
  stub timeout "T='$BATS_TEST_TMPDIR'
$(
    cat <<'EOF'
echo "$*" >>"$T/timeout.log"
if [ -e "$T/timeout.exit.$1" ]; then exit "$(<"$T/timeout.exit.$1")"; fi
shift
exec "$@"
EOF
  )"
  release_fixture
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

# refute_grep <ere> <file>: succeeds when the file is absent or no line matches (a bare `! grep` never fails a bats test).
refute_grep() {
  if [ -f "$2" ] && grep -qE -- "$1" "$2"; then return 1; fi
  return 0
}

# put_binary <path> <version>: an executable whose `version --json` reports <version> (compact JSON like the Go encoder).
put_binary() {
  mkdir -p "${1%/*}"
  printf '#!%s\ncase "$*" in\n"version --json") echo %q ;;\nesac\n' "$BASH" "{\"version\":\"$2\",\"commit\":\"c\",\"date\":\"d\",\"protocol\":1}" >"$1"
  chmod +x "$1"
}

# curl_stub: logs every call to curl.log and order.log and serves https://<path> from $BATS_TEST_TMPDIR/web/<path>;
# exits 22 for an unknown URL, like curl -f on a 404. With -w <fmt> it prints the content of web/<path>.effective
# instead of a download (the redirect target of a `curl -I -w '%{url_effective}'` lookup), exit 22 when that file is missing.
curl_stub() {
  ORDER_LOG="$BATS_TEST_TMPDIR/order.log"
  mkdir -p "$BATS_TEST_TMPDIR/web"
  stub curl "LOG='$BATS_TEST_TMPDIR/curl.log' ORDER='$ORDER_LOG' WEB='$BATS_TEST_TMPDIR/web'
$(
    cat <<'EOF'
echo "$*" >>"$LOG"
echo "curl $*" >>"$ORDER"
out='' url='' fmt=''
while [ $# -gt 0 ]; do
  case $1 in
  -o)
    out=$2
    shift
    ;;
  -w)
    fmt=$2
    shift
    ;;
  https://*) url=$1 ;;
  esac
  shift
done
if [ -n "$fmt" ]; then
  [ -n "$url" ] && [ -f "$WEB/${url#https://}.effective" ] || exit 22
  cat "$WEB/${url#https://}.effective"
  exit 0
fi
[ -n "$url" ] && [ -f "$WEB/${url#https://}" ] || exit 22
cp "$WEB/${url#https://}" "$out"
EOF
  )"
}

# release_dir [<version>]: the directory below web/ that serves the default fake release (tarballs and checksums.txt).
release_dir() {
  printf '%s\n' "$BATS_TEST_TMPDIR/web/github.com/kwitsch/aidevassist/releases/download/v${1:-0.1.0}"
}

# release_src [<arch>]: the tree the fake release tarball of <arch> was built from.
release_src() {
  printf '%s\n' "$BATS_TEST_TMPDIR/src/release-${1:-amd64}"
}

# fake_release <version> <arch> [<dir below web/>]: builds a release tarball for <arch> and serves it like a GitHub release
# (default dir github.com/kwitsch/aidevassist/releases/download). The tree holds the executable `aidevassist`, units/aidevassist.socket,
# units/aidevassist.service, LICENSE and THIRD_PARTY_NOTICES.md. The binary is ONE byte-stable script (the only build-time knob is FAKE_REPORT, the version it
# reports, default <version>); everything else is driven at run time by control files in $BATS_TEST_TMPDIR so that a second run sees
# the same bytes. It appends its arguments to aidevassist.calls and "aidevassist <args>" to order.log and answers:
#   version --json      compact JSON; fake.version-fail-from=N: from the Nth `version --json` call on it prints nothing and exits 1
#   config show         one line per schema key: key TAB value TAB source TAB class TAB (source daemon when set in fake.config, else default);
#                       stderr + exit 1 while fake.show-fail exists or fake.invalid has lines
#   config set <k> <v>  unknown key (schema: decide.url embed.url explore.bin.git explore.bin.claude explore.bin.cbm explore.bin.node,
#                       plus explore.bin.npx while fake.npx-key exists, plus explore.bin.opencode loop.backend explore.plan.mode
#                       advise.backend loop.opencode_run.model advise.opencode_run.model while fake.opencode-keys exists): "<k>: unknown key", exit 1; key or value
#                       listed in fake.reject: "<k>: rejected", exit 1; key listed in fake.ignore-set: exit 0 without writing;
#                       otherwise removes the key from fake.invalid and writes "k TAB v" into fake.config, where one trailing "/" of the
#                       value is dropped, as the real binary stores 0.90 as 0.9
#   config unset <k>    key listed in fake.reject: "<k>: rejected", exit 1; key listed in fake.ignore-unset: exit 0 without writing;
#                       otherwise removes the key from fake.invalid and fake.config; exit 1 when it is in neither
#   config check --format tsv   prints "invalid TAB <line>" for every line of fake.invalid (key TAB reason) and "missing TAB <line>" for the
#                       lines of fake.required (key TAB default TAB prompt) whose key is not in fake.config; exits 3 when it printed any,
#                       else 0; fake.check-exit forces its content as exit code (stderr message); fake.check-raw is printed as it is, exit 3
#   lsp warm            writes $PATH to lsp.path; fake.lsp: absent = stderr + exit 2, fail = exit 1, else exit 0
#   cli health          exit 1 with stderr "daemon unreachable" while fake.health-fail exists, else JSON
#   doctor              prints one line, exit code from fake.doctor-exit (default 0)
# The tree also holds opencode-plugin/ (index.mjs and package.json). Other env knobs: FAKE_UNIT_REV = text revision of both units (default 1),
# FAKE_PLUGIN_REV = text revision of the opencode plugin (default 1), FAKE_OMIT = one archive member to leave out (FAKE_OMIT=opencode-plugin
# leaves out the directory, with its files).
# checksums.txt is REGENERATED over every *.tar.gz of the directory plus an unrelated install.sh line, so calling this for amd64 and
# then arm64 keeps both lines. latest.effective always points at <version>.
fake_release() {
  local version=$1 arch=$2 dir=${3:-github.com/kwitsch/aidevassist/releases/download} src web latest
  src="$BATS_TEST_TMPDIR/src/release-$arch"
  web="$BATS_TEST_TMPDIR/web/$dir/v$version"
  rm -rf "$src"
  mkdir -p "$src/units" "$src/opencode-plugin" "$web"
  {
    printf '#!%s\nT=%q\nREPORT=%q\n' "$BASH" "$BATS_TEST_TMPDIR" "{\"version\":\"${FAKE_REPORT:-$version}\",\"commit\":\"c\",\"date\":\"d\",\"protocol\":1}"
    cat <<'EOF'
echo "$*" >>"$T/aidevassist.calls"
echo "aidevassist $*" >>"$T/order.log"
schema="decide.url embed.url explore.bin.git explore.bin.claude explore.bin.cbm explore.bin.node"
if [ -e "$T/fake.npx-key" ]; then schema="$schema explore.bin.npx"; fi
if [ -e "$T/fake.opencode-keys" ]; then schema="$schema explore.bin.opencode loop.backend explore.plan.mode advise.backend loop.opencode_run.model advise.opencode_run.model"; fi
cfg="$T/fake.config"

# stored <key>: prints the value written by `config set`; fails when the key is not in fake.config.
stored() {
  local k v
  [ -f "$cfg" ] || return 1
  while IFS=$'\t' read -r k v; do
    if [ "$k" = "$1" ]; then
      printf '%s\n' "$v"
      return 0
    fi
  done <"$cfg"
  return 1
}

# listed <file> <word>: the word is one of the whitespace-separated words of the file.
listed() {
  local w
  [ -f "$1" ] || return 1
  for w in $(<"$1"); do
    if [ "$w" = "$2" ]; then return 0; fi
  done
  return 1
}

# control <name> <default>: the content of $T/<name>, or the default when the file is absent.
control() {
  if [ -f "$T/$1" ]; then printf '%s\n' "$(<"$T/$1")"; else printf '%s\n' "$2"; fi
}

# drop_line <file> <key>: removes the lines of <key> from a "key TAB ..." file; fails when there is none.
drop_line() {
  local line found=1
  [ -f "$1" ] || return 1
  : >"$1.new"
  while IFS= read -r line; do
    if [ "${line%%$'\t'*}" = "$2" ]; then found=0; else printf '%s\n' "$line" >>"$1.new"; fi
  done <"$1"
  mv -f "$1.new" "$1"
  return "$found"
}

case "$1" in
version)
  n=0
  while IFS= read -r line; do
    if [ "$line" = "version --json" ]; then n=$((n + 1)); fi
  done <"$T/aidevassist.calls"
  if [ -f "$T/fake.version-fail-from" ] && [ "$n" -ge "$(<"$T/fake.version-fail-from")" ]; then exit 1; fi
  echo "$REPORT"
  ;;
config)
  case "$2" in
  show)
    if [ -e "$T/fake.show-fail" ] || [ -s "$T/fake.invalid" ]; then
      echo "config: invalid configuration file" >&2
      exit 1
    fi
    for key in $schema; do
      if value=$(stored "$key"); then src=daemon; else value=""; src=default; fi
      printf '%s\t%s\t%s\tstrict\t\n' "$key" "$value" "$src"
    done
    ;;
  set)
    case " $schema " in
    *" $3 "*) ;;
    *)
      echo "$3: unknown key" >&2
      exit 1
      ;;
    esac
    if listed "$T/fake.reject" "$3" || listed "$T/fake.reject" "$4"; then
      echo "$3: rejected" >&2
      exit 1
    fi
    if listed "$T/fake.ignore-set" "$3"; then exit 0; fi
    drop_line "$T/fake.invalid" "$3" || true
    drop_line "$cfg" "$3" || true
    printf '%s\t%s\n' "$3" "${4%/}" >>"$cfg"
    ;;
  unset)
    if listed "$T/fake.reject" "$3"; then
      echo "$3: rejected" >&2
      exit 1
    fi
    if listed "$T/fake.ignore-unset" "$3"; then exit 0; fi
    found=0
    if drop_line "$T/fake.invalid" "$3"; then found=1; fi
    if drop_line "$cfg" "$3"; then found=1; fi
    if [ "$found" = 0 ]; then
      echo "$3: not set in config.toml" >&2
      exit 1
    fi
    ;;
  check)
    if [ -f "$T/fake.check-exit" ]; then
      echo "config check: cannot read the configuration" >&2
      exit "$(<"$T/fake.check-exit")"
    fi
    if [ -f "$T/fake.check-raw" ]; then
      printf '%s\n' "$(<"$T/fake.check-raw")"
      exit 3
    fi
    findings=0
    if [ -f "$T/fake.invalid" ]; then
      while IFS= read -r line; do
        printf 'invalid\t%s\n' "$line"
        findings=1
      done <"$T/fake.invalid"
    fi
    if [ -f "$T/fake.required" ]; then
      while IFS= read -r line; do
        [ -n "$line" ] || continue
        if ! stored "${line%%$'\t'*}" >/dev/null; then
          printf 'missing\t%s\n' "$line"
          findings=1
        fi
      done <"$T/fake.required"
    fi
    [ "$findings" = 0 ] || exit 3
    ;;
  esac
  ;;
lsp)
  echo "$PATH" >"$T/lsp.path"
  case "$(control fake.lsp ok)" in
  absent)
    echo "aidevassist: unknown command lsp" >&2
    exit 2
    ;;
  fail)
    echo "lsp warm: download failed" >&2
    exit 1
    ;;
  *) echo "language servers warmed" ;;
  esac
  ;;
cli)
  if [ -e "$T/fake.health-fail" ]; then
    echo "daemon unreachable" >&2
    exit 1
  fi
  echo '{"status":"ok"}'
  ;;
doctor)
  echo "doctor: all checks passed"
  exit "$(control fake.doctor-exit 0)"
  ;;
esac
exit 0
EOF
  } >"$src/aidevassist"
  chmod +x "$src/aidevassist"
  printf '[Socket]\nListenStream=%%t/aidevassist/test.sock\n# rev %s\n' "${FAKE_UNIT_REV:-1}" >"$src/units/aidevassist.socket"
  printf '[Service]\nExecStart=%%h/.local/bin/aidevassist daemon\n# rev %s\n' "${FAKE_UNIT_REV:-1}" >"$src/units/aidevassist.service"
  printf 'license\n' >"$src/LICENSE"
  printf 'notices\n' >"$src/THIRD_PARTY_NOTICES.md"
  printf 'export default { id: "aidevassist" }; // rev %s\n' "${FAKE_PLUGIN_REV:-1}" >"$src/opencode-plugin/index.mjs"
  printf '{"type":"module"}\n' >"$src/opencode-plugin/package.json"
  if [ -n "${FAKE_OMIT:-}" ]; then rm -rf "${src:?}/$FAKE_OMIT"; fi
  tar -czf "$web/aidevassist_${version}_linux_$arch.tar.gz" -C "$src" .
  { (cd "$web" && sha256sum -- *.tar.gz); printf '%064d  install.sh\n' 0; } >"$web/checksums.txt"
  latest="$BATS_TEST_TMPDIR/web/github.com/kwitsch/aidevassist/releases"
  mkdir -p "$latest"
  printf 'https://github.com/kwitsch/aidevassist/releases/tag/v%s' "$version" >"$latest/latest.effective"
}

# seed_required <key> <default> <prompt>: the fake `config check` reports this key until `config set` wrote it.
seed_required() {
  printf '%s\t%s\t%s\n' "$1" "$2" "$3" >>"$BATS_TEST_TMPDIR/fake.required"
}

# seed_invalid <key> <reason>: the fake `config check` reports this key as invalid, and `config show` fails, until it is removed or set.
seed_invalid() {
  printf '%s\t%s\n' "$1" "$2" >>"$BATS_TEST_TMPDIR/fake.invalid"
}

# release_fixture: the default fake release 0.1.0 for both architectures behind the logging curl stub; called by setup().
release_fixture() {
  curl_stub
  fake_release 0.1.0 amd64
  fake_release 0.1.0 arm64
}

# file_sha <file>: the hex sha256 of a file.
file_sha() {
  local sum
  sum=$(sha256sum <"$1")
  printf '%s\n' "${sum%% *}"
}

# units_logged: the installed-tools log holds the units line with the sha256 and the path of both unit files as they are on disk.
units_logged() {
  local dir="$HOME/.config/systemd/user"
  grep -qxF -- "$(printf 'units\t%s,%s\t%s,%s' "$(file_sha "$dir/aidevassist.socket")" "$(file_sha "$dir/aidevassist.service")" "$dir/aidevassist.socket" "$dir/aidevassist.service")" "$HOME/.local/state/aidevassist/installed-tools.tsv"
}

# systemctl_stub [<failing subcommand>]: logs every call to systemctl.log and order.log (and to systemctl.bin while ~/.local/bin/aidevassist exists).
# Tests create the control files: is-enabled succeeds only while systemctl.enabled exists; is-active of the service only while
# systemctl.active exists; is-active of the socket only while systemctl.enabled exists and systemctl.socket-down does not (an enabled
# socket that systemd gave up on). A successful `start aidevassist.socket` deletes systemctl.socket-down.
# The named subcommand (for example daemon-reload) exits 1.
systemctl_stub() {
  stub systemctl "echo \"\$*\" >>'$BATS_TEST_TMPDIR/systemctl.log'
echo \"systemctl \$*\" >>'$BATS_TEST_TMPDIR/order.log'
if [ -e \"\$HOME/.local/bin/aidevassist\" ]; then echo \"\$*\" >>'$BATS_TEST_TMPDIR/systemctl.bin'; fi
case \"\$*\" in
  '--user ${1:-no-such-command}'*) exit 1 ;;
  '--user is-enabled'*) [ -e '$BATS_TEST_TMPDIR/systemctl.enabled' ] ;;
  '--user is-active'*aidevassist.socket) [ -e '$BATS_TEST_TMPDIR/systemctl.enabled' ] && [ ! -e '$BATS_TEST_TMPDIR/systemctl.socket-down' ] ;;
  '--user is-active'*) [ -e '$BATS_TEST_TMPDIR/systemctl.active' ] ;;
  '--user start aidevassist.socket') rm -f '$BATS_TEST_TMPDIR/systemctl.socket-down' ;;
esac"
}

# systemctl_calls <arguments>: how often systemctl was called with exactly these arguments.
systemctl_calls() {
  local n
  n=$(grep -cxF -- "$1" "$BATS_TEST_TMPDIR/systemctl.log" || true)
  printf '%s\n' "$n"
}

# tool_lines: the installed-tools log without its units line, so tool assertions stay about tools.
tool_lines() {
  local line
  while IFS= read -r line; do
    [ "${line%%$'\t'*}" = units ] || printf '%s\n' "$line"
  done <"$HOME/.local/state/aidevassist/installed-tools.tsv"
}

# home_snapshot: every path below HOME, sorted; compare two snapshots for "HOME unchanged".
home_snapshot() {
  find "$HOME" -mindepth 1 | sort
}

# fake_exe <path> <name> <report>: an executable that appends its arguments to <name>.calls and prints "<name> <report>".
fake_exe() {
  mkdir -p "${1%/*}"
  printf '#!%s\necho "$*" >>%q\necho %q\n' "$BASH" "$BATS_TEST_TMPDIR/$2.calls" "$2 $3" >"$1"
  chmod +x "$1"
}

# fake_tool <tool> [amd64|arm64] [reported version]: builds a fake archive at the URL path install.sh requests
# (templates mirror tool_source in install.sh) and records its sha256 for patched_script. Sets WEB_FILE.
fake_tool() {
  local tool=$1 arch=${2:-amd64} report=${3:-} name version token url member dir
  case $tool in
  node) name=NODE ;;
  codebase-memory-mcp) name=CBM ;;
  esac
  version=$(pin "${name}_VERSION")
  report=${report:-$version}
  case $tool:$arch in
  node:amd64) token=x64 ;;
  node:arm64) token=arm64 ;;
  codebase-memory-mcp:amd64) token=codebase-memory-mcp-linux-amd64-portable.tar.gz ;;
  codebase-memory-mcp:arm64) token=codebase-memory-mcp-linux-arm64-portable.tar.gz ;;
  esac
  case $tool in
  node)
    url="nodejs.org/dist/v$version/node-v$version-linux-$token.tar.xz"
    member="node-v$version-linux-$token/bin/node"
    ;;
  codebase-memory-mcp)
    url="github.com/DeusData/codebase-memory-mcp/releases/download/v$version/$token"
    member=codebase-memory-mcp
    ;;
  esac
  dir="$BATS_TEST_TMPDIR/src/$tool-$arch"
  rm -rf "$dir"
  mkdir -p "$dir"
  fake_exe "$dir/$member" "$tool" "$report"
  if [ "$tool" = node ]; then
    fake_exe "$dir/${member%/node}/npm" npm "$report"
    fake_exe "$dir/${member%/node}/npx" npx "$report"
  fi
  WEB_FILE="$BATS_TEST_TMPDIR/web/$url"
  mkdir -p "${WEB_FILE%/*}"
  case $url in
  *.tar.xz) tar -cJf "$WEB_FILE" -C "$dir" . ;;
  *) tar -czf "$WEB_FILE" -C "$dir" . ;;
  esac
  printf '%s_SHA256_%s %s\n' "$name" "${arch^^}" "$(file_sha "$WEB_FILE")" >>"$BATS_TEST_TMPDIR/shas"
}

# tamper <file>: adds one byte so the file no longer matches its recorded sha256.
tamper() {
  printf 'x' >>"$1"
}

# patched_script: a copy of install.sh whose sha256 pins are those of the fake archives; install() runs it.
patched_script() {
  local name sha
  RUN_SCRIPT="$BATS_TEST_TMPDIR/install.sh"
  cp "$SCRIPT" "$RUN_SCRIPT"
  while read -r name sha; do
    sed -i "s/^readonly PIN_$name=\"[0-9a-f]*\"\$/readonly PIN_$name=\"$sha\"/" "$RUN_SCRIPT"
  done <"$BATS_TEST_TMPDIR/shas"
}

# No controlling terminal (setsid) and only the stubs in PATH. RUN_SCRIPT is the patched copy (patched_script) when set.
install() { PATH="$BIN" run "$(command -v setsid)" "$BASH" "${RUN_SCRIPT:-$SCRIPT}" "$@"; }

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
  rm "$BIN/codebase-memory-mcp" "$BIN/node"
  install
  [ "$status" -eq 2 ]
  [[ "$output" == *"codebase-memory-mcp node"* ]]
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
  [ "$status" -eq 0 ]
  [[ "$output" != *"  node "* ]]
  [[ "$output" != *"  claude "* ]]
}

@test "the installer no longer checks the TypeScript language server" {
  local tsls=typescript-language
  tsls+=-server
  install
  [ "$status" -eq 0 ]
  [[ "$output" != *"$tsls"* ]]
}

@test "--help says that --no-plugin also skips node and documents exit code 1" {
  install --help
  [ "$status" -eq 0 ]
  [[ "$output" == *"do not install the Claude Code plugin and the opencode plugin (also skips node)"* ]]
  [[ "$output" == *"Exit codes: 1 a step failed after installation started or the uninstall could not tell whether the plugin is installed, 2 a required tool is missing or a download failed its checksum, 3 configuration values are missing or invalid, 64 usage error, or a removal that was declined or could not be confirmed without a terminal."* ]]
  [[ "$output" == *"--uninstall         remove the units, the binary and the plugin (asks first)"* ]]
  [[ "$output" == *"--purge             with --uninstall: also remove configuration, state and the tools this script installed"* ]]
}

@test "--no-tools never offers an installation" {
  rm "$BIN/codebase-memory-mcp"
  install --yes --no-tools
  [ "$status" -eq 2 ]
}

# claude_stub <plugin list json> <marketplace list json>: logs every call to $CLAUDE_LOG and answers the two list queries;
# `plugin list --json` exits 1 while claude.fail-list exists in $BATS_TEST_TMPDIR; `plugin uninstall` empties the plugin list, or exits 1
# while claude.fail-uninstall exists there. A call whose arguments start with the content of claude.fail exits 7.
claude_stub() {
  CLAUDE_LOG="$BATS_TEST_TMPDIR/claude.log"
  printf '%s' "$1" >"$BATS_TEST_TMPDIR/plugins.json"
  printf '%s' "$2" >"$BATS_TEST_TMPDIR/marketplaces.json"
  : >"$CLAUDE_LOG"
  stub claude "echo \"\$*\" >>'$CLAUDE_LOG'
echo \"claude \$*\" >>'$BATS_TEST_TMPDIR/order.log'
if [ -e '$BATS_TEST_TMPDIR/claude.fail' ] && [[ \"\$*\" == \"\$(<'$BATS_TEST_TMPDIR/claude.fail')\"* ]]; then exit 7; fi
case \"\$*\" in
  'plugin list --json')
    [ ! -e '$BATS_TEST_TMPDIR/claude.fail-list' ] || exit 1
    cat '$BATS_TEST_TMPDIR/plugins.json' ;;
  'plugin marketplace list --json') cat '$BATS_TEST_TMPDIR/marketplaces.json' ;;
  'plugin uninstall'*)
    [ ! -e '$BATS_TEST_TMPDIR/claude.fail-uninstall' ] || exit 1
    printf '[]' >'$BATS_TEST_TMPDIR/plugins.json' ;;
esac"
}

@test "a missing claude aborts hard, even with --yes, and does not try to install it" {
  rm "$BIN/claude"
  install --yes
  [ "$status" -eq 2 ]
  [[ "$output" == *"Claude Code is not installed"* ]]
  [[ "$output" == *"opencode"* ]]
  [[ "$output" == *"--no-plugin"* ]]
  [[ "$output" != *"Install claude"* ]]
}

@test "--no-plugin does not need claude" {
  rm "$BIN/claude"
  install --no-plugin
  [ "$status" -eq 0 ]
  [[ "$output" != *"Claude Code is not installed"* ]]
}

# opencode_only: opencode 2.7.0 is installed, Claude Code is not, and the binary knows the keys of opencode_run.
opencode_only() {
  rm -f "$BIN/claude"
  stub opencode 'echo 2.7.0'
  touch "$BATS_TEST_TMPDIR/fake.opencode-keys"
}

@test "opencode: without a terminal nothing is switched and the commands are printed" {
  opencode_only
  install
  [ "$status" -eq 0 ]
  row claude missing
  grep -qx "config set explore.bin.opencode $BIN/opencode" "$BATS_TEST_TMPDIR/aidevassist.calls"
  refute_grep 'opencode_run' "$BATS_TEST_TMPDIR/aidevassist.calls"
  for key in loop.backend explore.plan.mode advise.backend; do [[ "$output" == *"aidevassist config set $key opencode_run"* ]]; done
  [[ "$output" == *"aidevassist config set loop.opencode_run.model <provider/model>"* ]]
  [[ "$output" == *"aidevassist config set advise.opencode_run.model <provider/model>"* ]]
  [[ "$output" == *"child work fails until then"* ]]
  grep -Eq '^  plugin +skipped$' <<<"$output"
  [[ "$output" != *"Restart Claude Code"* ]]
  [[ "$output" != *"Run claude"* ]]
  [[ "$output" != *"claude plugin"* ]]
}

@test "opencode: --yes switches nothing and prints the commands" {
  opencode_only
  install --yes
  [ "$status" -eq 0 ]
  refute_grep 'opencode_run' "$BATS_TEST_TMPDIR/aidevassist.calls"
  [[ "$output" == *"aidevassist config set loop.backend opencode_run"* ]]
}

@test "opencode: the answer y sets the three keys and the model is asked" {
  command -v script >/dev/null || skip "util-linux script is not installed"
  opencode_only
  seed_required loop.opencode_run.model '' 'opencode model for generative work (provider/model)'
  tty_install 'y\nacme/fast\n'
  [ "$status" -eq 0 ]
  [[ "$output" == *"Claude Code is not installed. Let opencode do the child work? Code then goes to the provider of the model you choose. [y/N]"* ]]
  for key in loop.backend explore.plan.mode advise.backend; do grep -qxF "$key"$'\topencode_run' "$BATS_TEST_TMPDIR/fake.config"; done
  grep -qxF $'loop.opencode_run.model\tacme/fast' "$BATS_TEST_TMPDIR/fake.config"
}

@test "opencode: Enter and any other answer mean no" {
  command -v script >/dev/null || skip "util-linux script is not installed"
  opencode_only
  for answer in '\n' 'n\n' 'yep\n'; do
    tty_install "$answer"
    [ "$status" -eq 0 ]
    refute_grep 'opencode_run' "$BATS_TEST_TMPDIR/fake.config"
    [[ "$output" == *"aidevassist config set loop.backend opencode_run"* ]]
  done
}

@test "opencode: a key that is given or set is neither asked for nor changed" {
  command -v script >/dev/null || skip "util-linux script is not installed"
  opencode_only
  tty_install 'YES\n' --set loop.backend=route
  [ "$status" -eq 0 ]
  grep -qxF $'loop.backend\troute' "$BATS_TEST_TMPDIR/fake.config"
  grep -qxF $'explore.plan.mode\topencode_run' "$BATS_TEST_TMPDIR/fake.config"
  install
  [ "$status" -eq 0 ]
  [[ "$output" != *"config set loop.backend opencode_run"* ]]
  [[ "$output" != *"child work"* ]]
}

@test "opencode: with Claude Code, or a binary without the keys, nothing is asked or printed" {
  stub opencode 'echo 2.7.0'
  touch "$BATS_TEST_TMPDIR/fake.opencode-keys"
  install
  [ "$status" -eq 0 ]
  [[ "$output" != *"child work"* ]]
  opencode_only
  rm "$BATS_TEST_TMPDIR/fake.opencode-keys"
  install
  [ "$status" -eq 0 ]
  [[ "$output" != *"child work"* ]]
}

@test "opencode: --no-plugin works without claude and the next steps do not name it" {
  rm "$BIN/claude"
  install --no-plugin
  [ "$status" -eq 0 ]
  [[ "$output" != *"Run claude"* ]]
}

@test "an installed plugin is updated, not installed again" {
  claude_stub '[{"id": "aidevassist@kwitsch-plugins", "version": "0.1.0"}]' '[{"name": "kwitsch-plugins"}]'
  install
  [ "$status" -eq 0 ]
  grep -qx 'plugin update aidevassist@kwitsch-plugins' "$CLAUDE_LOG"
  refute_grep 'plugin install' "$CLAUDE_LOG"
}

@test "a missing plugin is installed with --yes, adding the marketplace first when it is absent" {
  claude_stub '[{"id": "other@somewhere"}]' '[]'
  install --yes
  [ "$status" -eq 0 ]
  grep -qx 'plugin marketplace add kwitsch/claude-plugins' "$CLAUDE_LOG"
  grep -qx 'plugin install aidevassist@kwitsch-plugins' "$CLAUDE_LOG"
  refute_grep 'plugin update' "$CLAUDE_LOG"
}

@test "a missing plugin is installed without re-adding a known marketplace" {
  claude_stub '[]' '[{"name": "kwitsch-plugins"}]'
  install --yes
  grep -qx 'plugin install aidevassist@kwitsch-plugins' "$CLAUDE_LOG"
  refute_grep 'marketplace add' "$CLAUDE_LOG"
}

@test "a missing plugin is not installed when the question is not answered with yes" {
  claude_stub '[]' '[{"name": "kwitsch-plugins"}]'
  install
  [ "$status" -eq 0 ]
  refute_grep 'plugin install' "$CLAUDE_LOG"
  [[ "$output" == *"plugin not installed"* ]]
}

@test "a failing claude plugin update warns, still verifies and summarizes, and exits 1" {
  claude_stub '[{"id": "aidevassist@kwitsch-plugins"}]' '[{"name": "kwitsch-plugins"}]'
  printf 'plugin update' >"$BATS_TEST_TMPDIR/claude.fail"
  install
  [ "$status" -eq 1 ]
  [[ "$output" == *"warning: claude plugin update aidevassist@kwitsch-plugins failed"* ]]
  grep -qx 'cli health' "$BATS_TEST_TMPDIR/aidevassist.calls"
  [[ "$output" == *"Summary:"* ]]
  step plugin failed
  [[ "$output" == *"  - Repeat the plugin step: claude plugin update aidevassist@kwitsch-plugins"* ]]
  [[ "$output" != *"Restart Claude Code to load the plugin"* ]]
}

@test "a failing claude plugin install warns, still verifies and summarizes, and exits 1" {
  claude_stub '[]' '[{"name": "kwitsch-plugins"}]'
  printf 'plugin install' >"$BATS_TEST_TMPDIR/claude.fail"
  install --yes
  [ "$status" -eq 1 ]
  [[ "$output" == *"warning: claude plugin install aidevassist@kwitsch-plugins failed"* ]]
  grep -qx 'cli health' "$BATS_TEST_TMPDIR/aidevassist.calls"
  [[ "$output" == *"Summary:"* ]]
  step plugin failed
  [[ "$output" == *"  - Repeat the plugin step: claude plugin install aidevassist@kwitsch-plugins"* ]]
  [[ "$output" != *"Restart Claude Code to load the plugin"* ]]
}

@test "a failing claude plugin marketplace add skips the plugin install, still verifies and summarizes, and exits 1" {
  claude_stub '[]' '[]'
  printf 'plugin marketplace add' >"$BATS_TEST_TMPDIR/claude.fail"
  install --yes
  [ "$status" -eq 1 ]
  [[ "$output" == *"warning: claude plugin marketplace add kwitsch/claude-plugins failed"* ]]
  refute_grep 'plugin install' "$CLAUDE_LOG"
  grep -qx 'cli health' "$BATS_TEST_TMPDIR/aidevassist.calls"
  [[ "$output" == *"Summary:"* ]]
  step plugin failed
  [[ "$output" == *"  - Repeat the plugin step: claude plugin marketplace add kwitsch/claude-plugins && claude plugin install aidevassist@kwitsch-plugins"* ]]
}

@test "--no-plugin never touches the plugin" {
  claude_stub '[]' '[]'
  install --yes --no-plugin
  refute_grep 'plugin' "$CLAUDE_LOG"
}

@test "opencode plugin: it is installed with and without Claude Code, and the entry is printed" {
  local dir="$HOME/.local/share/aidevassist/opencode-plugin"
  stub opencode 'echo 2.7.0'
  install
  [ "$status" -eq 0 ]
  step 'opencode plugin' installed
  cmp "$(release_src)/opencode-plugin/index.mjs" "$dir/index.mjs"
  cmp "$(release_src)/opencode-plugin/package.json" "$dir/package.json"
  [[ "$output" == *"\"$dir\""* ]]
  [ ! -e "$dir.new" ]
  opencode_only
  install
  [ "$status" -eq 0 ]
  step 'opencode plugin' unchanged
  step plugin skipped
  FAKE_PLUGIN_REV=2 fake_release 0.1.0 amd64
  touch "$dir/stale"
  install
  [ "$status" -eq 0 ]
  step 'opencode plugin' updated
  cmp "$(release_src)/opencode-plugin/index.mjs" "$dir/index.mjs"
  [ ! -e "$dir/stale" ]
}

@test "opencode plugin: an archive without it is skipped" {
  stub opencode 'echo 2.7.0'
  FAKE_OMIT=opencode-plugin fake_release 0.1.0 amd64
  install
  [ "$status" -eq 0 ]
  step 'opencode plugin' skipped
  [ ! -e "$HOME/.local/share/aidevassist/opencode-plugin" ]
}

@test "opencode plugin: an archive without index.mjs or package.json fails and leaves the installed plugin as it is" {
  local dir="$HOME/.local/share/aidevassist/opencode-plugin" member
  stub opencode 'echo 2.7.0'
  install
  [ "$status" -eq 0 ]
  cp "$dir/index.mjs" "$BATS_TEST_TMPDIR/old-index.mjs"
  cp "$dir/package.json" "$BATS_TEST_TMPDIR/old-package.json"
  for member in index.mjs package.json; do
    FAKE_OMIT=opencode-plugin/$member fake_release 0.1.0 amd64
    install
    [ "$status" -eq 1 ]
    [[ "$output" == *"the opencode plugin in the archive has no index.mjs or package.json"* ]]
    cmp "$BATS_TEST_TMPDIR/old-index.mjs" "$dir/index.mjs"
    cmp "$BATS_TEST_TMPDIR/old-package.json" "$dir/package.json"
    [ ! -e "$dir.new" ]
  done
}

@test "opencode plugin: a file in the installed directory that the archive lacks is removed by an update" {
  local dir="$HOME/.local/share/aidevassist/opencode-plugin"
  stub opencode 'echo 2.7.0'
  install
  [ "$status" -eq 0 ]
  put_file "$dir/extra.mjs" 'extra'
  install
  [ "$status" -eq 0 ]
  step 'opencode plugin' updated
  [ ! -e "$dir/extra.mjs" ]
  cmp "$(release_src)/opencode-plugin/index.mjs" "$dir/index.mjs"
}

@test "opencode plugin: no row and no directory without opencode or with --no-plugin" {
  install
  [ "$status" -eq 0 ]
  [[ "$output" != *opencode* ]]
  stub opencode 'echo 2.7.0'
  install --no-plugin
  [ "$status" -eq 0 ]
  [[ "$output" != *"opencode plugin"* ]]
  [ ! -e "$HOME/.local/share/aidevassist/opencode-plugin" ]
}

@test "uninstall: the opencode plugin is listed and removed without --purge" {
  local dir="$HOME/.local/share/aidevassist/opencode-plugin"
  seed_installed
  put_file "$dir/index.mjs" 'x'
  install --uninstall
  [ "$status" -eq 64 ]
  [[ "$output" == *"  $dir"* ]]
  [ -e "$dir" ]
  install --uninstall --yes
  [ "$status" -eq 0 ]
  step 'opencode plugin' removed
  [[ "$output" == *"Remove the entry \"$dir\" from plugins in the configuration of opencode"* ]]
  [ ! -e "$dir" ]
  [ -d "$HOME/.local/share/aidevassist/tools/node-26.15.1" ]
  # It counts as something to remove on its own.
  put_file "$dir/index.mjs" 'x'
  install --uninstall --yes
  [ "$status" -eq 0 ]
  step 'opencode plugin' removed
  install --uninstall
  [[ "$output" == *"Nothing to remove."* ]]
}

@test "every tool has a pinned version, node stays on major 26" {
  local name
  for name in NODE CBM; do
    [[ "$(pin "${name}_VERSION")" =~ ^[0-9]+\.[0-9]+\.[0-9]+$ ]]
  done
  [[ "$(pin NODE_VERSION)" == 26.* ]]
}

@test "a codebase-memory-mcp in PATH that does not report the pin is outdated" {
  stub codebase-memory-mcp 'echo codebase-memory-mcp 0.0.1'
  install
  [ "$status" -eq 2 ]
  row codebase-memory-mcp outdated
}

@test "a tool recorded in the installed-tools log is ok even when ~/.local/bin is not in PATH" {
  rm "$BIN/codebase-memory-mcp"
  put_file "$HOME/.local/bin/codebase-memory-mcp" 'logged cbm'
  seed_log codebase-memory-mcp "$(pin CBM_VERSION)" "$HOME/.local/bin/codebase-memory-mcp"
  install
  [ "$status" -eq 0 ]
  row codebase-memory-mcp ok
}

@test "XDG_STATE_HOME moves the installed-tools log" {
  export XDG_STATE_HOME="$BATS_TEST_TMPDIR/state"
  rm "$BIN/codebase-memory-mcp"
  put_file "$HOME/.local/bin/codebase-memory-mcp" 'logged cbm'
  mkdir -p "$XDG_STATE_HOME/aidevassist"
  printf 'codebase-memory-mcp\t%s\t%s\n' "$(pin CBM_VERSION)" "$HOME/.local/bin/codebase-memory-mcp" >"$XDG_STATE_HOME/aidevassist/installed-tools.tsv"
  install
  [ "$status" -eq 0 ]
  row codebase-memory-mcp ok
}

@test "a logged tool whose file is gone is missing, even when another copy is in PATH" {
  seed_log codebase-memory-mcp "$(pin CBM_VERSION)" "$HOME/.local/bin/codebase-memory-mcp"
  install
  [ "$status" -eq 2 ]
  row codebase-memory-mcp missing
}

@test "a logged tool at another version is an update; a logged codebase-memory-mcp at another version is outdated" {
  rm "$BIN/node" "$BIN/codebase-memory-mcp"
  put_file "$HOME/.local/bin/node" 'old node'
  put_file "$HOME/.local/bin/codebase-memory-mcp" 'old cbm'
  seed_log node 0.0.1 "$HOME/.local/bin/node"
  seed_log codebase-memory-mcp 0.0.1 "$HOME/.local/bin/codebase-memory-mcp"
  install
  [ "$status" -eq 2 ]
  row node update
  row codebase-memory-mcp outdated
}

@test "malformed log lines and unknown tools in the log are ignored" {
  rm "$BIN/codebase-memory-mcp"
  put_file "$HOME/.local/bin/codebase-memory-mcp" 'cbm'
  seed_log units 1 "$HOME/unit"
  printf 'codebase-memory-mcp\t%s\n' "$(pin CBM_VERSION)" >>"$HOME/.local/state/aidevassist/installed-tools.tsv"
  install
  [ "$status" -eq 2 ]
  row codebase-memory-mcp missing
}

@test "a foreign file at a required tool's target blocks before anything is downloaded or written" {
  rm "$BIN/codebase-memory-mcp"
  put_file "$HOME/.local/bin/codebase-memory-mcp" 'foreign cbm'
  before=$(home_snapshot)
  install --yes
  [ "$status" -eq 2 ]
  [[ "$output" == *"$HOME/.local/bin/codebase-memory-mcp exists and was not installed by this script; remove it or install codebase-memory-mcp yourself"* ]]
  [ "$(cat "$HOME/.local/bin/codebase-memory-mcp")" = 'foreign cbm' ]
  [ "$(home_snapshot)" = "$before" ]
  [ ! -e "$BATS_TEST_TMPDIR/curl.log" ]
}

@test "a declined update keeps the logged tool and does not block" {
  rm "$BIN/node"
  put_file "$HOME/.local/bin/node" 'old node'
  seed_log node 0.0.1 "$HOME/.local/bin/node"
  install
  [ "$status" -eq 0 ]
  row node update
  [[ "$output" == *"keeping node 0.0.1"* ]]
}

@test "a required update whose target is foreign blocks instead of keeping the logged tool" {
  rm "$BIN/node"
  put_file "$HOME/elsewhere/node" 'old node'
  seed_log node 0.0.1 "$HOME/elsewhere/node"
  put_file "$HOME/.local/bin/node" 'foreign node'
  before=$(home_snapshot)
  install --yes
  [ "$status" -eq 2 ]
  row node update
  [[ "$output" == *"$HOME/.local/bin/node exists and was not installed by this script"* ]]
  [[ "$output" == *"required tools are missing or outdated: node"* ]]
  [[ "$output" != *"keeping node"* ]]
  [ "$(cat "$HOME/.local/bin/node")" = 'foreign node' ]
  [ "$(home_snapshot)" = "$before" ]
  [ ! -e "$BATS_TEST_TMPDIR/curl.log" ]
}

@test "node is not planned without xz, and a required node then blocks" {
  rm "$BIN/node" "$BIN/xz"
  install --yes
  [ "$status" -eq 2 ]
  [[ "$output" == *"xz is needed to unpack node"* ]]
}

@test "codebase-memory-mcp in the Claude settings prints a hint when codebase-memory-mcp is planned" {
  rm "$BIN/codebase-memory-mcp"
  mkdir -p "$HOME/.claude"
  printf '{"hooks": {"PreToolUse": [{"command": "codebase-memory-mcp hook"}]}}\n' >"$HOME/.claude/settings.json"
  install --yes
  [[ "$output" == *"an existing codebase-memory-mcp setup (MCP entry or hooks) was found; aidevassist runs its own pinned copy, consider removing the other entry"* ]]
}

@test "a codebase-memory-mcp MCP server known to claude prints a hint" {
  rm "$BIN/codebase-memory-mcp"
  stub claude 'case "$*" in "mcp list") echo "codebase-memory-mcp: /usr/bin/codebase-memory-mcp - Connected" ;; esac'
  install --yes
  [[ "$output" == *"an existing codebase-memory-mcp setup"* ]]
}

@test "every pin is a plain readonly line: a version and two 64-digit sha256 values per tool" {
  local name
  [ "$(grep -cE '^readonly PIN_(NODE|CBM)_(VERSION|SHA256_AMD64|SHA256_ARM64)=' "$SCRIPT")" -eq 6 ]
  for name in NODE CBM; do
    [[ "$(pin "${name}_SHA256_AMD64")" =~ ^[0-9a-f]{64}$ ]]
    [[ "$(pin "${name}_SHA256_ARM64")" =~ ^[0-9a-f]{64}$ ]]
  done
}

@test "a missing required tool without a terminal downloads nothing and leaves HOME unchanged" {
  rm "$BIN/codebase-memory-mcp"
  before=$(home_snapshot)
  install
  [ "$status" -eq 2 ]
  [ "$(home_snapshot)" = "$before" ]
  [ ! -e "$BATS_TEST_TMPDIR/curl.log" ]
}

@test "downloads use https with TLS 1.2 only and the temporary directory is removed" {
  rm "$BIN/codebase-memory-mcp"
  fake_tool codebase-memory-mcp
  patched_script
  install --yes
  [ "$status" -eq 0 ]
  grep -q -- '-fsSL --proto =https --tlsv1.2 -o ' "$BATS_TEST_TMPDIR/curl.log"
  grep -q "https://github.com/DeusData/codebase-memory-mcp/releases/download/v$(pin CBM_VERSION)/codebase-memory-mcp-linux-amd64-portable.tar.gz" "$BATS_TEST_TMPDIR/curl.log"
  [ -z "$(ls -A "$TMPDIR")" ]
}

@test "a tampered archive stops the run with a checksum mismatch before anything is written" {
  rm "$BIN/codebase-memory-mcp"
  fake_tool codebase-memory-mcp
  tamper "$WEB_FILE"
  patched_script
  before=$(home_snapshot)
  install --yes
  [ "$status" -eq 2 ]
  [[ "$output" == *"checksum mismatch for codebase-memory-mcp-linux-amd64-portable.tar.gz"* ]]
  [ "$(home_snapshot)" = "$before" ]
  [ -z "$(ls -A "$TMPDIR")" ]
}

@test "a tampered archive stops the run before a verified tool is placed" {
  rm "$BIN/codebase-memory-mcp" "$BIN/node"
  fake_tool codebase-memory-mcp
  fake_tool node
  tamper "$WEB_FILE"
  patched_script
  before=$(home_snapshot)
  install --yes
  [ "$status" -eq 2 ]
  [[ "$output" == *"checksum mismatch for node-v$(pin NODE_VERSION)-linux-x64.tar.xz"* ]]
  [ "$(home_snapshot)" = "$before" ]
}

@test "a failed download of a required tool exits 2 without writing below HOME" {
  rm "$BIN/codebase-memory-mcp"
  before=$(home_snapshot)
  install --yes
  [ "$status" -eq 2 ]
  [[ "$output" == *"download of codebase-memory-mcp failed: https://github.com/DeusData/codebase-memory-mcp/releases/download/"* ]]
  [ "$(home_snapshot)" = "$before" ]
}

# unpackable <NAME>: replaces the fake archive in WEB_FILE with bytes that tar cannot unpack and records their sha256 as the pin of <NAME>.
unpackable() {
  printf 'not an archive\n' >"$WEB_FILE"
  printf '%s_SHA256_AMD64 %s\n' "$1" "$(file_sha "$WEB_FILE")" >>"$BATS_TEST_TMPDIR/shas"
}

@test "a verified archive of a required tool that cannot be unpacked exits 2 naming it, without writing below HOME" {
  rm "$BIN/codebase-memory-mcp"
  fake_tool codebase-memory-mcp
  unpackable CBM
  patched_script
  before=$(home_snapshot)
  install --yes
  [ "$status" -eq 2 ]
  [[ "$output" == *"error: cannot unpack codebase-memory-mcp-linux-amd64-portable.tar.gz"* ]]
  [ "$(home_snapshot)" = "$before" ]
}

@test "a verified archive without the tool exits 2 naming it, without writing below HOME" {
  rm "$BIN/codebase-memory-mcp"
  fake_tool codebase-memory-mcp
  printf 'no tool\n' >"$BATS_TEST_TMPDIR/readme"
  tar -czf "$WEB_FILE" -C "$BATS_TEST_TMPDIR" readme
  printf 'CBM_SHA256_AMD64 %s\n' "$(file_sha "$WEB_FILE")" >>"$BATS_TEST_TMPDIR/shas"
  patched_script
  before=$(home_snapshot)
  install --yes
  [ "$status" -eq 2 ]
  [[ "$output" == *"error: unexpected archive content for codebase-memory-mcp"* ]]
  [ "$(home_snapshot)" = "$before" ]
}

@test "aarch64 downloads the arm64 archives" {
  stub uname 'case $1 in -s) echo Linux ;; -m) echo aarch64 ;; esac'
  rm "$BIN/codebase-memory-mcp"
  fake_tool codebase-memory-mcp arm64
  patched_script
  install --yes
  [ "$status" -eq 0 ]
  grep -q 'codebase-memory-mcp-linux-arm64-portable' "$BATS_TEST_TMPDIR/curl.log"
}

@test "the plugin question is answered before the first download and the plugin is installed after it" {
  rm "$BIN/codebase-memory-mcp"
  fake_tool codebase-memory-mcp
  patched_script
  claude_stub '[]' '[{"name": "kwitsch-plugins"}]'
  install --yes
  [ "$status" -eq 0 ]
  fetch=$(order_line '^curl ')
  [ "$(order_line '^claude plugin list')" -lt "$fetch" ]
  [ "$fetch" -lt "$(order_line '^claude plugin install')" ]
}

@test "--yes installs a missing codebase-memory-mcp into ~/.local/bin and logs it" {
  rm "$BIN/codebase-memory-mcp"
  fake_tool codebase-memory-mcp
  patched_script
  install --yes
  [ "$status" -eq 0 ]
  [ -x "$HOME/.local/bin/codebase-memory-mcp" ]
  [[ "$output" == *"codebase-memory-mcp $(pin CBM_VERSION) installed"* ]]
  expected=$(printf 'codebase-memory-mcp\t%s\t%s' "$(pin CBM_VERSION)" "$HOME/.local/bin/codebase-memory-mcp")
  [ "$(tool_lines)" = "$expected" ]
}

@test "codebase-memory-mcp is only asked for its version, never installed into Claude Code" {
  rm "$BIN/codebase-memory-mcp"
  fake_tool codebase-memory-mcp
  patched_script
  install --yes
  [ "$status" -eq 0 ]
  [ "$(cat "$BATS_TEST_TMPDIR/codebase-memory-mcp.calls")" = '--version' ]
}

@test "a codebase-memory-mcp in PATH at another version is replaced by the pinned copy in ~/.local/bin" {
  stub codebase-memory-mcp 'echo codebase-memory-mcp 0.0.1'
  fake_tool codebase-memory-mcp
  patched_script
  install --yes
  [ "$status" -eq 0 ]
  row codebase-memory-mcp outdated
  [ -x "$HOME/.local/bin/codebase-memory-mcp" ]
  grep -q "^codebase-memory-mcp"$'\t'"$(pin CBM_VERSION)"$'\t' "$HOME/.local/state/aidevassist/installed-tools.tsv"
}

@test "a second run finds the installed tools without ~/.local/bin in PATH and downloads no tool again" {
  rm "$BIN/codebase-memory-mcp"
  fake_tool codebase-memory-mcp
  patched_script
  install --yes
  [ "$status" -eq 0 ]
  calls=$(wc -l <"$BATS_TEST_TMPDIR/curl.log")
  logged=$(cat "$HOME/.local/state/aidevassist/installed-tools.tsv")
  install --yes
  [ "$status" -eq 0 ]
  row codebase-memory-mcp ok
  # the latest lookup, the release tarball and checksums.txt; no tool archive
  [ "$(wc -l <"$BATS_TEST_TMPDIR/curl.log")" -eq $((calls + 3)) ]
  tail -n 3 "$BATS_TEST_TMPDIR/curl.log" >"$BATS_TEST_TMPDIR/curl.last"
  refute_grep '(DeusData|nodejs\.org)' "$BATS_TEST_TMPDIR/curl.last"
  [ "$(cat "$HOME/.local/state/aidevassist/installed-tools.tsv")" = "$logged" ]
}

@test "updating a logged codebase-memory-mcp stops the running service before the binary is replaced" {
  rm "$BIN/codebase-memory-mcp"
  put_file "$HOME/.local/bin/codebase-memory-mcp" 'old cbm'
  seed_log codebase-memory-mcp 0.0.1 "$HOME/.local/bin/codebase-memory-mcp"
  fake_tool codebase-memory-mcp
  patched_script
  stub systemctl "echo \"\$*\" >>'$BATS_TEST_TMPDIR/systemctl.log'
case \"\$*\" in '--user stop aidevassist.service') cat '$HOME/.local/bin/codebase-memory-mcp' >>'$BATS_TEST_TMPDIR/systemctl.log' ;; esac
exit 0"
  install --yes
  [ "$status" -eq 0 ]
  grep -qx -- '--user is-active --quiet aidevassist.service' "$BATS_TEST_TMPDIR/systemctl.log"
  [ "$(grep -A 1 -x -- '--user stop aidevassist.service' "$BATS_TEST_TMPDIR/systemctl.log" | tail -n 1)" = 'old cbm' ]
}

@test "a running service that cannot be stopped exits 1 naming the command and keeps the logged codebase-memory-mcp" {
  rm "$BIN/codebase-memory-mcp"
  put_file "$HOME/.local/bin/codebase-memory-mcp" 'old cbm'
  seed_log codebase-memory-mcp 0.0.1 "$HOME/.local/bin/codebase-memory-mcp"
  fake_tool codebase-memory-mcp
  patched_script
  stub systemctl "case \"\$*\" in '--user stop aidevassist.service') exit 7 ;; esac
exit 0"
  install --yes
  [ "$status" -eq 1 ]
  [[ "$output" == *"error: systemctl --user stop aidevassist.service failed"* ]]
  [ "$(cat "$HOME/.local/bin/codebase-memory-mcp")" = 'old cbm' ]
  [ ! -e "$HOME/.local/bin/.codebase-memory-mcp.new" ]
  [ "$(cat "$HOME/.local/state/aidevassist/installed-tools.tsv")" = "$(printf 'codebase-memory-mcp\t0.0.1\t%s' "$HOME/.local/bin/codebase-memory-mcp")" ]
}

@test "a binary that does not report the pinned version is not placed and not logged" {
  rm "$BIN/codebase-memory-mcp"
  fake_tool codebase-memory-mcp amd64 0.0.0-wrong
  patched_script
  install --yes
  [ "$status" -eq 1 ]
  [[ "$output" == *"codebase-memory-mcp --version does not report $(pin CBM_VERSION)"* ]]
  [ ! -e "$HOME/.local/bin/codebase-memory-mcp" ]
  [ ! -e "$HOME/.local/state/aidevassist/installed-tools.tsv" ]
}

@test "a failed version check on an update keeps the existing tool and its log entry" {
  rm "$BIN/node"
  put_file "$HOME/.local/bin/node" 'old node'
  seed_log node 0.0.1 "$HOME/.local/bin/node"
  fake_tool node amd64 0.0.0-wrong
  patched_script
  install --yes
  [ "$status" -eq 1 ]
  [ "$(cat "$HOME/.local/bin/node")" = 'old node' ]
  [ ! -e "$HOME/.local/share/aidevassist/tools/.node-$(pin NODE_VERSION).new" ]
  [ "$(cat "$HOME/.local/state/aidevassist/installed-tools.tsv")" = "$(printf 'node\t0.0.1\t%s' "$HOME/.local/bin/node")" ]
}

@test "node is unpacked below ~/.local/share/aidevassist/tools and linked into ~/.local/bin" {
  install_fake_node
  install --yes
  [ "$status" -eq 0 ]
  version=$(pin NODE_VERSION)
  tree="$HOME/.local/share/aidevassist/tools/node-$version"
  [ -x "$tree/bin/node" ]
  for x in node npm npx; do
    [ "$(readlink "$HOME/.local/bin/$x")" = "$tree/bin/$x" ]
  done
  expected=$(printf 'node\t%s\t%s,%s,%s,%s' "$version" "$tree" "$HOME/.local/bin/node" "$HOME/.local/bin/npm" "$HOME/.local/bin/npx")
  [ "$(tool_lines)" = "$expected" ]
}

@test "a node update removes the old tree it installed" {
  rm "$BIN/node"
  old="$HOME/.local/share/aidevassist/tools/node-0.0.1"
  put_file "$old/bin/node" 'old node'
  mkdir -p "$HOME/.local/bin"
  for x in node npm npx; do ln -s "$old/bin/node" "$HOME/.local/bin/$x"; done
  seed_log node 0.0.1 "$old,$HOME/.local/bin/node,$HOME/.local/bin/npm,$HOME/.local/bin/npx"
  fake_tool node
  patched_script
  install --yes
  [ "$status" -eq 0 ]
  row node update
  [ ! -e "$old" ]
  [ -x "$HOME/.local/share/aidevassist/tools/node-$(pin NODE_VERSION)/bin/node" ]
  [[ "$output" == *"node $(pin NODE_VERSION) updated"* ]]
  tree="$HOME/.local/share/aidevassist/tools/node-$(pin NODE_VERSION)"
  [ "$(tool_lines)" = "$(printf 'node\t%s\t%s,%s,%s,%s' "$(pin NODE_VERSION)" "$tree" "$HOME/.local/bin/node" "$HOME/.local/bin/npm" "$HOME/.local/bin/npx")" ]
}

@test "a node update never removes a logged tree outside the tools directory" {
  rm "$BIN/node"
  old="$HOME/precious"
  put_file "$old/bin/node" 'precious'
  mkdir -p "$HOME/.local/bin"
  for x in node npm npx; do ln -s "$old/bin/node" "$HOME/.local/bin/$x"; done
  seed_log node 0.0.1 "$old,$HOME/.local/bin/node,$HOME/.local/bin/npm,$HOME/.local/bin/npx"
  fake_tool node
  patched_script
  install --yes
  [ "$status" -eq 0 ]
  [ "$(cat "$old/bin/node")" = 'precious' ]
}

@test "cmp is a base tool" {
  rm "$BIN/cmp"
  install
  [ "$status" -eq 2 ]
  [[ "$output" == *"missing basic tools: cmp"* ]]
}

@test "the stub curl answers a -w request from the .effective file of the URL" {
  PATH="$BIN" run curl -fsSLI --proto '=https' --tlsv1.2 -o /dev/null -w '%{url_effective}' https://github.com/kwitsch/aidevassist/releases/latest
  [ "$status" -eq 0 ]
  [ "$output" = 'https://github.com/kwitsch/aidevassist/releases/tag/v0.1.0' ]
}

@test "fake_release keeps one checksums.txt line per architecture and an unrelated install.sh line" {
  sums="$(release_dir)/checksums.txt"
  grep -q '  aidevassist_0.1.0_linux_amd64.tar.gz$' "$sums"
  grep -q '  aidevassist_0.1.0_linux_arm64.tar.gz$' "$sums"
  grep -q '  install.sh$' "$sums"
  [ "$(grep -c . "$sums")" -eq 3 ]
}

@test "a --version that is not a release tag is a usage error before any network call or write" {
  local v
  before=$(home_snapshot)
  for v in 1.2.3 v1.2 v1.2.3-rc1 'v1.2.3/../x' ''; do
    install --version "$v"
    [ "$status" -eq 64 ]
    [[ "$output" == *"--version needs a release tag like v1.2.3 or latest"* ]]
  done
  [ ! -e "$BATS_TEST_TMPDIR/curl.log" ]
  [ "$(home_snapshot)" = "$before" ]
}

@test "the default version is the latest release, taken from the redirect of releases/latest" {
  fake_release 0.2.0 amd64
  install
  [ "$status" -eq 0 ]
  grep -qF -- '-fsSLI --proto =https --tlsv1.2 -o /dev/null -w %{url_effective} https://github.com/kwitsch/aidevassist/releases/latest' "$BATS_TEST_TMPDIR/curl.log"
  [[ "$output" == *"Release: aidevassist v0.2.0"* ]]
  grep -qF 'https://github.com/kwitsch/aidevassist/releases/download/v0.2.0/aidevassist_0.2.0_linux_amd64.tar.gz' "$BATS_TEST_TMPDIR/curl.log"
}

@test "--version v0.1.0 makes no latest lookup and --version latest behaves like the default" {
  fake_release 0.2.0 amd64
  install --version v0.1.0
  [ "$status" -eq 0 ]
  [[ "$output" == *"Release: aidevassist v0.1.0"* ]]
  refute_grep 'releases/latest' "$BATS_TEST_TMPDIR/curl.log"
  install --version latest
  [ "$status" -eq 0 ]
  [[ "$output" == *"Release: aidevassist v0.2.0"* ]]
  grep -qF 'releases/latest' "$BATS_TEST_TMPDIR/curl.log"
}

@test "a latest redirect that does not end in a release tag exits 2 and writes nothing" {
  printf 'https://github.com/kwitsch/aidevassist/releases' >"$BATS_TEST_TMPDIR/web/github.com/kwitsch/aidevassist/releases/latest.effective"
  before=$(home_snapshot)
  install
  [ "$status" -eq 2 ]
  [[ "$output" == *"could not determine the latest release of aidevassist"* ]]
  [ "$(home_snapshot)" = "$before" ]
}

@test "a failing latest lookup exits 2 and writes nothing" {
  rm "$BATS_TEST_TMPDIR/web/github.com/kwitsch/aidevassist/releases/latest.effective"
  before=$(home_snapshot)
  install
  [ "$status" -eq 2 ]
  [[ "$output" == *"could not look up the latest release of aidevassist"* ]]
  [ "$(home_snapshot)" = "$before" ]
}

@test "a tampered release tarball stops the run with a checksum mismatch before anything is written" {
  tamper "$(release_dir)/aidevassist_0.1.0_linux_amd64.tar.gz"
  before=$(home_snapshot)
  install
  [ "$status" -eq 2 ]
  [[ "$output" == *"checksum mismatch for aidevassist_0.1.0_linux_amd64.tar.gz"* ]]
  [ "$(home_snapshot)" = "$before" ]
  [ -z "$(ls -A "$TMPDIR")" ]
}

@test "a checksums.txt without the tarball line is a checksum mismatch" {
  printf '%064d  install.sh\n' 0 >"$(release_dir)/checksums.txt"
  before=$(home_snapshot)
  install
  [ "$status" -eq 2 ]
  [[ "$output" == *"checksum mismatch for aidevassist_0.1.0_linux_amd64.tar.gz"* ]]
  [ "$(home_snapshot)" = "$before" ]
}

@test "a release archive without the binary or a unit file is refused before anything is written" {
  local member
  for member in units/aidevassist.service aidevassist; do
    FAKE_OMIT=$member fake_release 0.1.0 amd64
    before=$(home_snapshot)
    install
    [ "$status" -eq 2 ]
    [[ "$output" == *"unexpected archive content: aidevassist_0.1.0_linux_amd64.tar.gz has no $member"* ]]
    [ "$(home_snapshot)" = "$before" ]
  done
}

@test "a missing release tarball exits 2 and the temporary directory is removed" {
  rm "$(release_dir)/aidevassist_0.1.0_linux_amd64.tar.gz"
  install
  [ "$status" -eq 2 ]
  [[ "$output" == *"download of aidevassist_0.1.0_linux_amd64.tar.gz failed: https://github.com/kwitsch/aidevassist/releases/download/v0.1.0/aidevassist_0.1.0_linux_amd64.tar.gz"* ]]
  [ -z "$(ls -A "$TMPDIR")" ]
}

@test "AIDEVASSIST_RELEASE_BASE replaces the download base of the release" {
  export AIDEVASSIST_RELEASE_BASE=https://mirror.test/rel
  fake_release 0.1.0 amd64 mirror.test/rel
  install --version v0.1.0
  [ "$status" -eq 0 ]
  grep -qF 'https://mirror.test/rel/v0.1.0/aidevassist_0.1.0_linux_amd64.tar.gz' "$BATS_TEST_TMPDIR/curl.log"
  grep -qF 'https://mirror.test/rel/v0.1.0/checksums.txt' "$BATS_TEST_TMPDIR/curl.log"
  refute_grep 'github.com/kwitsch/aidevassist/releases/download' "$BATS_TEST_TMPDIR/curl.log"
}

@test "aarch64 requests the arm64 release tarball" {
  stub uname 'case $1 in -s) echo Linux ;; -m) echo aarch64 ;; esac'
  install --version v0.1.0
  [ "$status" -eq 0 ]
  grep -qF 'aidevassist_0.1.0_linux_arm64.tar.gz' "$BATS_TEST_TMPDIR/curl.log"
  refute_grep 'linux_amd64' "$BATS_TEST_TMPDIR/curl.log"
}

@test "the release is downloaded before the first tool archive" {
  rm "$BIN/codebase-memory-mcp"
  fake_tool codebase-memory-mcp
  patched_script
  install --yes
  [ "$status" -eq 0 ]
  [ "$(order_line 'aidevassist_0\.1\.0_linux_amd64\.tar\.gz')" -lt "$(order_line '^curl .*codebase-memory-mcp-linux')" ]
}

@test "a tool checksum failure leaves HOME unchanged although the release itself is valid" {
  rm "$BIN/codebase-memory-mcp"
  fake_tool codebase-memory-mcp
  tamper "$WEB_FILE"
  patched_script
  before=$(home_snapshot)
  install --yes
  [ "$status" -eq 2 ]
  [[ "$output" == *"checksum mismatch for codebase-memory-mcp-"* ]]
  grep -qF 'aidevassist_0.1.0_linux_amd64.tar.gz' "$BATS_TEST_TMPDIR/curl.log"
  [ "$(home_snapshot)" = "$before" ]
  [ -z "$(ls -A "$TMPDIR")" ]
}

@test "--help describes --version as a release tag" {
  install --help
  [ "$status" -eq 0 ]
  [[ "$output" == *"--version <tag>     install this release, vX.Y.Z (default: latest)"* ]]
}

@test "the installed version is reported, and a broken installed binary is ignored" {
  put_binary "$HOME/.local/bin/aidevassist" 0.0.9
  install
  [ "$status" -eq 0 ]
  [[ "$output" == *"Release: aidevassist v0.1.0 (installed: 0.0.9)"* ]]
  put_file "$HOME/.local/bin/aidevassist" "#!$BASH"$'\n''exit 3'
  install
  [ "$status" -eq 0 ]
  [[ "$output" == *"Release: aidevassist v0.1.0"* ]]
  [[ "$output" != *"(installed:"* ]]
}

@test "a unit file that differs from the release and was not installed by this script aborts with 64 before anything is written" {
  dir="$HOME/.config/systemd/user"
  put_file "$dir/aidevassist.service" 'hand written'
  before=$(home_snapshot)
  install
  [ "$status" -eq 64 ]
  [[ "$output" == *"$dir/aidevassist.service was not overwritten"* ]]
  [ "$(cat "$dir/aidevassist.service")" = 'hand written' ]
  [ "$(home_snapshot)" = "$before" ]
  [ ! -e "$HOME/.local/bin/aidevassist" ]
}

@test "a unit file equal to the release is no question" {
  dir="$HOME/.config/systemd/user"
  mkdir -p "$dir"
  cp "$(release_src amd64)/units/aidevassist.socket" "$(release_src amd64)/units/aidevassist.service" "$dir/"
  install
  [ "$status" -eq 0 ]
}

@test "a unit file this script installed earlier is no question when the release changed" {
  dir="$HOME/.config/systemd/user"
  mkdir -p "$dir"
  printf 'old socket\n' >"$dir/aidevassist.socket"
  printf 'old service\n' >"$dir/aidevassist.service"
  seed_log units "$(file_sha "$dir/aidevassist.socket"),$(file_sha "$dir/aidevassist.service")" "$dir/aidevassist.socket,$dir/aidevassist.service"
  install
  [ "$status" -eq 0 ]
}

@test "a unit file edited by hand after the installation counts as foreign" {
  dir="$HOME/.config/systemd/user"
  mkdir -p "$dir"
  printf 'old socket\n' >"$dir/aidevassist.socket"
  printf 'old service\n' >"$dir/aidevassist.service"
  seed_log units "$(file_sha "$dir/aidevassist.socket"),$(file_sha "$dir/aidevassist.service")" "$dir/aidevassist.socket,$dir/aidevassist.service"
  printf 'edited\n' >>"$dir/aidevassist.service"
  install
  [ "$status" -eq 64 ]
  [[ "$output" == *"$dir/aidevassist.service was not overwritten"* ]]
  [ "$(tail -n 1 "$dir/aidevassist.service")" = edited ]
}

@test "a dangling symlink at a unit path counts as foreign and aborts with 64 before anything is written" {
  dir="$HOME/.config/systemd/user"
  mkdir -p "$dir"
  ln -s "$BATS_TEST_TMPDIR/nowhere" "$dir/aidevassist.socket"
  before=$(home_snapshot)
  install
  [ "$status" -eq 64 ]
  [[ "$output" == *"$dir/aidevassist.socket was not overwritten"* ]]
  [ -L "$dir/aidevassist.socket" ]
  [ "$(readlink "$dir/aidevassist.socket")" = "$BATS_TEST_TMPDIR/nowhere" ]
  [ "$(home_snapshot)" = "$before" ]
}

@test "a unit directory path with a comma is refused" {
  export XDG_CONFIG_HOME="$BATS_TEST_TMPDIR/a,b"
  install
  [ "$status" -eq 64 ]
  [[ "$output" == *"the systemd user unit directory must not contain a comma, tab or newline"* ]]
}

@test "a fresh install places the release binary with mode 755 and probes the staged copy" {
  install
  [ "$status" -eq 0 ]
  [[ "$output" == *"aidevassist 0.1.0 installed"* ]]
  [ "$(stat -c %a "$HOME/.local/bin/aidevassist")" = 755 ]
  cmp "$(release_src amd64)/aidevassist" "$HOME/.local/bin/aidevassist"
  [ ! -e "$HOME/.local/bin/.aidevassist.new" ]
  grep -qx 'version --json' "$BATS_TEST_TMPDIR/aidevassist.calls"
}

@test "a second run with the same release leaves the binary unchanged" {
  install
  [ "$status" -eq 0 ]
  before=$(stat -c %Y-%i "$HOME/.local/bin/aidevassist")
  install
  [ "$status" -eq 0 ]
  [[ "$output" == *"aidevassist 0.1.0 unchanged"* ]]
  [[ "$output" == *"Release: aidevassist v0.1.0 (installed: 0.1.0)"* ]]
  [ "$(stat -c %Y-%i "$HOME/.local/bin/aidevassist")" = "$before" ]
}

@test "an older installed binary is replaced and the update names the old version" {
  put_binary "$HOME/.local/bin/aidevassist" 0.0.9
  install
  [ "$status" -eq 0 ]
  [[ "$output" == *"aidevassist 0.1.0 updated (was 0.0.9)"* ]]
  cmp "$(release_src amd64)/aidevassist" "$HOME/.local/bin/aidevassist"
}

@test "a release binary that reports another version is refused, the existing binary stays and no staging file is left" {
  put_binary "$HOME/.local/bin/aidevassist" 0.0.9
  old=$(cat "$HOME/.local/bin/aidevassist")
  FAKE_REPORT=0.0.0-wrong fake_release 0.1.0 amd64
  install
  [ "$status" -eq 1 ]
  [[ "$output" == *"the downloaded aidevassist does not report version 0.1.0"* ]]
  [ "$(cat "$HOME/.local/bin/aidevassist")" = "$old" ]
  [ ! -e "$HOME/.local/bin/.aidevassist.new" ]
}

@test "a fresh install places both units and enables the socket after the binary exists" {
  systemctl_stub
  install
  [ "$status" -eq 0 ]
  dir="$HOME/.config/systemd/user"
  cmp "$(release_src amd64)/units/aidevassist.socket" "$dir/aidevassist.socket"
  cmp "$(release_src amd64)/units/aidevassist.service" "$dir/aidevassist.service"
  [ ! -e "$dir/.aidevassist.socket.new" ]
  [ ! -e "$dir/.aidevassist.service.new" ]
  [[ "$output" == *"aidevassist.socket installed"* ]]
  [[ "$output" == *"aidevassist.service installed"* ]]
  [ "$(order_line '^systemctl --user daemon-reload$')" -lt "$(order_line '^systemctl --user enable --now aidevassist\.socket$')" ]
  grep -qx -- '--user daemon-reload' "$BATS_TEST_TMPDIR/systemctl.bin"
  grep -qx -- '--user enable --now aidevassist.socket' "$BATS_TEST_TMPDIR/systemctl.bin"
  refute_grep 'restart' "$BATS_TEST_TMPDIR/systemctl.log"
}

@test "XDG_CONFIG_HOME moves the units and nothing is created below ~/.config" {
  export XDG_CONFIG_HOME="$BATS_TEST_TMPDIR/xdg"
  install
  [ "$status" -eq 0 ]
  cmp "$(release_src amd64)/units/aidevassist.socket" "$XDG_CONFIG_HOME/systemd/user/aidevassist.socket"
  cmp "$(release_src amd64)/units/aidevassist.service" "$XDG_CONFIG_HOME/systemd/user/aidevassist.service"
  [ ! -e "$HOME/.config" ]
}

@test "a second run changes nothing: no reload, no enable, no restart, same units line" {
  systemctl_stub
  install
  [ "$status" -eq 0 ]
  logged=$(cat "$HOME/.local/state/aidevassist/installed-tools.tsv")
  : >"$BATS_TEST_TMPDIR/systemctl.log"
  touch "$BATS_TEST_TMPDIR/systemctl.enabled" "$BATS_TEST_TMPDIR/systemctl.active"
  install
  [ "$status" -eq 0 ]
  [[ "$output" == *"aidevassist 0.1.0 unchanged"* ]]
  [[ "$output" == *"aidevassist.socket unchanged"* ]]
  [[ "$output" == *"aidevassist.service unchanged"* ]]
  refute_grep 'daemon-reload|enable --now|restart|--user (start|reset-failed)' "$BATS_TEST_TMPDIR/systemctl.log"
  [ ! -e "$MARKER" ]
  [ "$(cat "$HOME/.local/state/aidevassist/installed-tools.tsv")" = "$logged" ]
}

@test "a changed binary restarts the service only when it is active" {
  installed_before
  touch "$BATS_TEST_TMPDIR/systemctl.active"
  fake_release 0.2.0 amd64
  install
  [ "$status" -eq 0 ]
  [[ "$output" == *"aidevassist 0.2.0 updated (was 0.1.0)"* ]]
  grep -qx -- '--user restart aidevassist.service' "$BATS_TEST_TMPDIR/systemctl.log"
  refute_grep 'daemon-reload' "$BATS_TEST_TMPDIR/systemctl.log"
  rm "$BATS_TEST_TMPDIR/systemctl.active"
  : >"$BATS_TEST_TMPDIR/systemctl.log"
  fake_release 0.3.0 amd64
  install
  [ "$status" -eq 0 ]
  refute_grep 'restart' "$BATS_TEST_TMPDIR/systemctl.log"
}

@test "a changed unit with an unchanged binary reloads systemd and restarts an active service" {
  installed_before
  touch "$BATS_TEST_TMPDIR/systemctl.active"
  FAKE_UNIT_REV=2 fake_release 0.1.0 amd64
  install
  [ "$status" -eq 0 ]
  [[ "$output" == *"aidevassist 0.1.0 unchanged"* ]]
  [[ "$output" == *"aidevassist.socket updated"* ]]
  [[ "$output" == *"aidevassist.service updated"* ]]
  grep -qx -- '--user daemon-reload' "$BATS_TEST_TMPDIR/systemctl.log"
  grep -qx -- '--user restart aidevassist.service' "$BATS_TEST_TMPDIR/systemctl.log"
  refute_grep 'enable --now' "$BATS_TEST_TMPDIR/systemctl.log"
}

@test "the units line holds the sha256 of both installed files and their paths, and tool lines stay intact" {
  rm "$BIN/codebase-memory-mcp"
  fake_tool codebase-memory-mcp
  patched_script
  install --yes
  [ "$status" -eq 0 ]
  units_logged
  [ "$(tool_lines)" = "$(printf 'codebase-memory-mcp\t%s\t%s' "$(pin CBM_VERSION)" "$HOME/.local/bin/codebase-memory-mcp")" ]
}

@test "a foreign unit file is overwritten with --yes and the marker is written" {
  dir="$HOME/.config/systemd/user"
  put_file "$dir/aidevassist.service" 'hand written'
  install --yes
  [ "$status" -eq 0 ]
  cmp "$(release_src amd64)/units/aidevassist.service" "$dir/aidevassist.service"
  [[ "$output" == *"aidevassist.service updated"* ]]
  units_logged
}

@test "a unit this script installed earlier is replaced without a question when the release changed it" {
  install
  [ "$status" -eq 0 ]
  FAKE_UNIT_REV=2 fake_release 0.1.0 amd64
  install
  [ "$status" -eq 0 ]
  dir="$HOME/.config/systemd/user"
  cmp "$(release_src amd64)/units/aidevassist.socket" "$dir/aidevassist.socket"
  cmp "$(release_src amd64)/units/aidevassist.service" "$dir/aidevassist.service"
  units_logged
}

@test "a failing daemon-reload exits 1 naming the command and writes no units line" {
  systemctl_stub daemon-reload
  install
  [ "$status" -eq 1 ]
  [[ "$output" == *"systemctl --user daemon-reload failed"* ]]
  [ ! -e "$HOME/.local/state/aidevassist/installed-tools.tsv" ]
}

@test "the plugin step runs after the binary and the units are in place" {
  stub claude "case \"\$*\" in
  'plugin list --json') echo '[{\"id\": \"aidevassist@kwitsch-plugins\"}]' ;;
  'plugin update'*)
    [ -e '$HOME/.local/bin/aidevassist' ] && echo binary >>'$BATS_TEST_TMPDIR/plugin.state'
    [ -e '$HOME/.config/systemd/user/aidevassist.service' ] && echo unit >>'$BATS_TEST_TMPDIR/plugin.state'
    ;;
esac
exit 0"
  install
  [ "$status" -eq 0 ]
  grep -qx binary "$BATS_TEST_TMPDIR/plugin.state"
  grep -qx unit "$BATS_TEST_TMPDIR/plugin.state"
}

@test "timeout is a base tool" {
  rm "$BIN/timeout"
  install
  [ "$status" -eq 2 ]
  [[ "$output" == *"missing basic tools: timeout"* ]]
}

@test "the timeout stub logs the call, runs the command without its duration, and a control file forces the exit code" {
  stub hello 'echo hi'
  PATH="$BIN" run timeout 7 hello
  [ "$status" -eq 0 ]
  [ "$output" = hi ]
  grep -qx '7 hello' "$BATS_TEST_TMPDIR/timeout.log"
  echo 124 >"$BATS_TEST_TMPDIR/timeout.exit.7"
  PATH="$BIN" run timeout 7 hello
  [ "$status" -eq 124 ]
  PATH="$BIN" run timeout 8 hello
  [ "$status" -eq 0 ]
}

@test "the fake aidevassist keeps its config in fake.config, validates keys and lists the npx key only on demand" {
  fake="$(release_src amd64)/aidevassist"
  run "$fake" config set decide.url http://one
  [ "$status" -eq 0 ]
  run "$fake" config show
  [ "$status" -eq 0 ]
  grep -qxF -- $'decide.url\thttp://one\tdaemon\tstrict\t' <<<"$output"
  grep -qxF -- $'embed.url\t\tdefault\tstrict\t' <<<"$output"
  run "$fake" config set nope 1
  [ "$status" -eq 1 ]
  [[ "$output" == *"nope: unknown key"* ]]
  run "$fake" config set explore.bin.npx /x
  [ "$status" -eq 1 ]
  touch "$BATS_TEST_TMPDIR/fake.npx-key"
  run "$fake" config set explore.bin.npx /x
  [ "$status" -eq 0 ]
  echo bad >"$BATS_TEST_TMPDIR/fake.reject"
  run "$fake" config set embed.url bad
  [ "$status" -eq 1 ]
  [[ "$output" == *"embed.url: rejected"* ]]
  touch "$BATS_TEST_TMPDIR/fake.show-fail"
  run "$fake" config show
  [ "$status" -eq 1 ]
}

@test "the fake aidevassist reports required keys until they are written and obeys its control files" {
  fake="$(release_src amd64)/aidevassist"
  seed_required decide.url http://d1 'Decide URL'
  run "$fake" config check --format tsv
  [ "$status" -eq 3 ]
  [ "$output" = $'missing\tdecide.url\thttp://d1\tDecide URL' ]
  "$fake" config set decide.url http://d1
  run "$fake" config check --format tsv
  [ "$status" -eq 0 ]
  [ -z "$output" ]
  echo 1 >"$BATS_TEST_TMPDIR/fake.check-exit"
  run "$fake" config check --format tsv
  [ "$status" -eq 1 ]
  echo absent >"$BATS_TEST_TMPDIR/fake.lsp"
  run "$fake" lsp warm
  [ "$status" -eq 2 ]
  touch "$BATS_TEST_TMPDIR/fake.health-fail"
  run "$fake" cli health
  [ "$status" -eq 1 ]
  [[ "$output" == *"daemon unreachable"* ]]
  echo 1 >"$BATS_TEST_TMPDIR/fake.doctor-exit"
  run "$fake" doctor
  [ "$status" -eq 1 ]
  echo 2 >"$BATS_TEST_TMPDIR/fake.version-fail-from"
  run "$fake" version --json
  [ "$status" -eq 0 ]
  run "$fake" version --json
  [ "$status" -eq 1 ]
}

@test "the fake aidevassist reports invalid keys and refuses config show until they are removed or set" {
  fake="$(release_src amd64)/aidevassist"
  seed_invalid s1.url 'unknown key'
  seed_invalid decide.url 'not a URL'
  seed_required decide.url http://d1 'Decide URL'
  run "$fake" config show
  [ "$status" -eq 1 ]
  run "$fake" config check --format tsv
  [ "$status" -eq 3 ]
  [ "$output" = $'invalid\ts1.url\tunknown key\ninvalid\tdecide.url\tnot a URL\nmissing\tdecide.url\thttp://d1\tDecide URL' ]
  run "$fake" config unset s1.url
  [ "$status" -eq 0 ]
  run "$fake" config unset s1.url
  [ "$status" -eq 1 ]
  [[ "$output" == *"s1.url: not set in"* ]]
  run "$fake" config set decide.url http://d2
  [ "$status" -eq 0 ]
  run "$fake" config check --format tsv
  [ "$status" -eq 0 ]
  [ -z "$output" ]
  run "$fake" config show
  [ "$status" -eq 0 ]
}

# step <name> <state>: the summary printed a line for this step in this state.
step() {
  grep -Eq "^  $1 +$2\$" <<<"$output"
}

@test "verify prints the installed version, asks the daemon under a 10 second budget and shows doctor" {
  install
  [ "$status" -eq 0 ]
  grep -qx 'aidevassist 0.1.0' <<<"$output"
  grep -qE '^10 .*/\.local/bin/aidevassist cli health$' "$BATS_TEST_TMPDIR/timeout.log"
  grep -qx 'cli health' "$BATS_TEST_TMPDIR/aidevassist.calls"
  grep -qx 'doctor' "$BATS_TEST_TMPDIR/aidevassist.calls"
  [[ "$output" == *"doctor: all checks passed"* ]]
}

@test "an unreachable daemon exits 1 with both hints, and so does a health call that times out" {
  touch "$BATS_TEST_TMPDIR/fake.health-fail"
  install
  [ "$status" -eq 1 ]
  [[ "$output" == *"aidevassist did not answer on its socket: daemon unreachable"* ]]
  [[ "$output" == *"systemctl --user status aidevassist.socket"* ]]
  [[ "$output" == *"journalctl --user-unit aidevassist -n 20"* ]]
  rm "$BATS_TEST_TMPDIR/fake.health-fail"
  echo 124 >"$BATS_TEST_TMPDIR/timeout.exit.10"
  install
  [ "$status" -eq 1 ]
  [[ "$output" == *"aidevassist did not answer on its socket"* ]]
  [[ "$output" == *"systemctl --user status aidevassist.socket"* ]]
  [[ "$output" == *"journalctl --user-unit aidevassist -n 20"* ]]
}

@test "a failing doctor only warns and the installation still ends with exit 0" {
  echo 1 >"$BATS_TEST_TMPDIR/fake.doctor-exit"
  install
  [ "$status" -eq 0 ]
  [[ "$output" == *"warning: doctor reported problems (informational, the installation is complete)"* ]]
  [[ "$output" == *"Summary:"* ]]
}

@test "an installed binary that reports no version at verify time exits 1" {
  echo 2 >"$BATS_TEST_TMPDIR/fake.version-fail-from"
  install
  [ "$status" -eq 1 ]
  [[ "$output" == *"the installed aidevassist does not report a version"* ]]
}

@test "the PATH hint appears when ~/.local/bin is not in PATH and the next steps carry the export line" {
  install
  [ "$status" -eq 0 ]
  [[ "$output" == *"$HOME/.local/bin is not in your PATH"* ]]
  [[ "$output" == *'export PATH="$HOME/.local/bin:$PATH"'* ]]
}

@test "no PATH hint when ~/.local/bin is in PATH" {
  PATH="$BIN:$HOME/.local/bin" run "$(command -v setsid)" "$BASH" "$SCRIPT"
  [ "$status" -eq 0 ]
  [[ "$output" != *"is not in your PATH"* ]]
  [[ "$output" != *"export PATH="* ]]
}

@test "the summary names every step that ran with its state" {
  rm "$BIN/codebase-memory-mcp"
  fake_tool codebase-memory-mcp
  patched_script
  claude_stub '[]' '[{"name": "kwitsch-plugins"}]'
  install --yes
  [ "$status" -eq 0 ]
  [[ "$output" == *"Summary:"* ]]
  step codebase-memory-mcp installed
  step aidevassist installed
  step units installed
  step plugin installed
  install --yes
  [ "$status" -eq 0 ]
  step tools unchanged
  step aidevassist unchanged
  step units unchanged
}

@test "an updated tool, an updated plugin and a skipped plugin are named in the summary" {
  rm "$BIN/node"
  put_file "$HOME/.local/bin/node" 'old node'
  seed_log node 0.0.1 "$HOME/.local/bin/node"
  fake_tool node
  patched_script
  claude_stub '[{"id": "aidevassist@kwitsch-plugins"}]' '[]'
  install --yes
  [ "$status" -eq 0 ]
  step node updated
  step plugin updated
  install --yes --no-plugin
  [ "$status" -eq 0 ]
  step plugin skipped
}

@test "a plugin that is not installed because nobody answered yes is a skipped step" {
  claude_stub '[]' '[]'
  install
  [ "$status" -eq 0 ]
  step plugin skipped
}

@test "next steps: restart Claude Code only when the plugin was installed or updated" {
  claude_stub '[{"id": "aidevassist@kwitsch-plugins"}]' '[]'
  install
  [ "$status" -eq 0 ]
  [[ "$output" == *"Next steps:"* ]]
  [[ "$output" == *"Restart Claude Code to load the plugin"* ]]
  [[ "$output" == *"Run claude and log in if you have not done so yet"* ]]
  install --no-plugin
  [ "$status" -eq 0 ]
  [[ "$output" == *"Run claude and log in if you have not done so yet"* ]]
  [[ "$output" != *"Restart Claude Code to load the plugin"* ]]
}

# calls_of <ere>: the number of lines of aidevassist.calls that match.
calls_of() {
  local n
  n=$(grep -cE -- "$1" "$BATS_TEST_TMPDIR/aidevassist.calls" || true)
  printf '%s\n' "$n"
}

@test "configure writes the paths of the tools this script installed, node by its link and never explore.bin.tsls" {
  rm "$BIN/codebase-memory-mcp" "$BIN/node"
  fake_tool codebase-memory-mcp
  fake_tool node
  patched_script
  install --yes
  [ "$status" -eq 0 ]
  calls="$BATS_TEST_TMPDIR/aidevassist.calls"
  grep -qx "config set explore.bin.cbm $HOME/.local/bin/codebase-memory-mcp" "$calls"
  grep -qx "config set explore.bin.node $HOME/.local/bin/node" "$calls"
  refute_grep 'explore.bin.tsls' "$calls"
  refute_grep 'explore.bin.npx' "$calls"
  step config updated
}

@test "tools that are not in the installed-tools log get the absolute path found in PATH, git and claude included, never tsls" {
  install
  [ "$status" -eq 0 ]
  calls="$BATS_TEST_TMPDIR/aidevassist.calls"
  for k in git:git claude:claude cbm:codebase-memory-mcp node:node; do
    grep -qx "config set explore.bin.${k%%:*} $BIN/${k#*:}" "$calls"
  done
  refute_grep 'explore.bin.tsls' "$calls"
  refute_grep 'explore.bin.npx' "$calls"
  step config updated
}

@test "a tool that is neither logged nor in PATH gets no config set" {
  rm "$BIN/claude"
  install --no-plugin
  [ "$status" -eq 0 ]
  refute_grep 'explore.bin.claude' "$BATS_TEST_TMPDIR/aidevassist.calls"
}

@test "a PATH fallback does not replace a value that is already in the configuration file" {
  printf 'explore.bin.git\t/mine/git\n' >"$BATS_TEST_TMPDIR/fake.config"
  install
  [ "$status" -eq 0 ]
  refute_grep '^config set explore\.bin\.git ' "$BATS_TEST_TMPDIR/aidevassist.calls"
}

@test "a --set value wins over the PATH fallback" {
  install --set explore.bin.git=/custom/git
  [ "$status" -eq 0 ]
  [ "$(calls_of '^config set explore\.bin\.git ')" -eq 1 ]
  grep -qx 'config set explore.bin.git /custom/git' "$BATS_TEST_TMPDIR/aidevassist.calls"
}

@test "--set values are passed to config set" {
  install --set decide.url=http://x --set embed.url=http://y
  [ "$status" -eq 0 ]
  grep -qx 'config set decide.url http://x' "$BATS_TEST_TMPDIR/aidevassist.calls"
  grep -qx 'config set embed.url http://y' "$BATS_TEST_TMPDIR/aidevassist.calls"
  grep -qxF $'decide.url\thttp://x' "$BATS_TEST_TMPDIR/fake.config"
  step config updated
}

@test "a --set value that contains an equals sign keeps everything after the first one" {
  install --set decide.url=http://x/?a=b
  [ "$status" -eq 0 ]
  grep -qx 'config set decide.url http://x/?a=b' "$BATS_TEST_TMPDIR/aidevassist.calls"
}

@test "an unknown --set key exits 64 with the message of the binary after the binary and units were installed" {
  install --set bad=1
  [ "$status" -eq 64 ]
  [[ "$output" == *"--set bad=1: bad: unknown key"* ]]
  [ -x "$HOME/.local/bin/aidevassist" ]
}

@test "a --set value the binary rejects exits 64" {
  echo decide.url >"$BATS_TEST_TMPDIR/fake.reject"
  install --set decide.url=http://x
  [ "$status" -eq 64 ]
  [[ "$output" == *"--set decide.url=http://x: decide.url: rejected"* ]]
}

@test "a failing config set for a tool path exits 1 naming the key" {
  rm "$BIN/codebase-memory-mcp"
  fake_tool codebase-memory-mcp
  patched_script
  echo explore.bin.cbm >"$BATS_TEST_TMPDIR/fake.reject"
  install --yes
  [ "$status" -eq 1 ]
  [[ "$output" == *"config set explore.bin.cbm failed: explore.bin.cbm: rejected"* ]]
}

@test "a failing config show exits 1" {
  touch "$BATS_TEST_TMPDIR/fake.show-fail"
  install
  [ "$status" -eq 1 ]
  [[ "$output" == *"aidevassist config show failed"* ]]
  [[ "$output" == *"invalid configuration file"* ]]
}

@test "a key named by --set is not overwritten by the tool-path step" {
  rm "$BIN/codebase-memory-mcp"
  fake_tool codebase-memory-mcp
  patched_script
  install --yes --set explore.bin.cbm=/custom/cbm
  [ "$status" -eq 0 ]
  grep -qx 'config set explore.bin.cbm /custom/cbm' "$BATS_TEST_TMPDIR/aidevassist.calls"
  [ "$(calls_of '^config set explore\.bin\.cbm ')" -eq 1 ]
}

@test "a second run makes no config set, no reload and no restart and reports every step unchanged" {
  systemctl_stub
  rm "$BIN/codebase-memory-mcp"
  fake_tool codebase-memory-mcp
  patched_script
  install --yes --no-plugin --set decide.url=http://x
  [ "$status" -eq 0 ]
  first=$(calls_of '^config set')
  [ "$first" -eq 5 ]
  touch "$BATS_TEST_TMPDIR/systemctl.enabled" "$BATS_TEST_TMPDIR/systemctl.active"
  : >"$BATS_TEST_TMPDIR/systemctl.log"
  install --yes --no-plugin --set decide.url=http://x
  [ "$status" -eq 0 ]
  [ "$(calls_of '^config set')" -eq "$first" ]
  refute_grep 'reload|restart|--user (start|reset-failed)' "$BATS_TEST_TMPDIR/systemctl.log"
  step tools unchanged
  step aidevassist unchanged
  step units unchanged
  step config unchanged
}

# installed_before: a completed installation with a logging systemctl stub; the logs are empty afterwards.
installed_before() {
  systemctl_stub
  install
  [ "$status" -eq 0 ]
  touch "$BATS_TEST_TMPDIR/systemctl.enabled"
  clear_logs
}

clear_logs() {
  : >"$BATS_TEST_TMPDIR/systemctl.log"
  : >"$ORDER_LOG"
}

@test "a changed binary and a changed configuration give one restart, after the last config set, and no reload of the service" {
  installed_before
  touch "$BATS_TEST_TMPDIR/systemctl.active"
  fake_release 0.2.0 amd64
  install --set decide.url=http://x
  [ "$status" -eq 0 ]
  [ "$(systemctl_calls '--user restart aidevassist.service')" -eq 1 ]
  [ "$(last_order_line '^aidevassist config set')" -lt "$(order_line '^systemctl --user restart aidevassist.service$')" ]
  refute_grep 'reload aidevassist' "$BATS_TEST_TMPDIR/systemctl.log"
  [[ "$output" == *"  aidevassist.service restarted"* ]]
  [ ! -e "$MARKER" ]
}

@test "a changed configuration alone restarts an active service once and does not reload it" {
  installed_before
  touch "$BATS_TEST_TMPDIR/systemctl.active"
  install --set decide.url=http://x
  [ "$status" -eq 0 ]
  [ "$(systemctl_calls '--user restart aidevassist.service')" -eq 1 ]
  [ "$(last_order_line '^aidevassist config set')" -lt "$(order_line '^systemctl --user restart aidevassist.service$')" ]
  refute_grep 'reload' "$BATS_TEST_TMPDIR/systemctl.log"
  [ ! -e "$MARKER" ]
}

@test "a value the binary stores in another spelling does not restart the service again" {
  installed_before
  touch "$BATS_TEST_TMPDIR/systemctl.active"
  install --set decide.url=http://x/
  [ "$status" -eq 0 ]
  [ "$(systemctl_calls '--user restart aidevassist.service')" -eq 1 ]
  clear_logs
  install --set decide.url=http://x/
  [ "$status" -eq 0 ]
  step config unchanged
  refute_grep 'restart' "$BATS_TEST_TMPDIR/systemctl.log"
  [ ! -e "$MARKER" ]
}

@test "a run without a configuration change keeps the marker of an earlier run" {
  installed_before
  touch "$BATS_TEST_TMPDIR/systemctl.active"
  install --set decide.url=http://x/
  [ "$status" -eq 0 ]
  clear_logs
  : >"$MARKER"
  install --set decide.url=http://x/
  [ "$status" -eq 0 ]
  step config unchanged
  [ "$(systemctl_calls '--user restart aidevassist.service')" -eq 1 ]
  [ ! -e "$MARKER" ]
}

@test "an inactive service with a listening socket is neither restarted nor is its socket started" {
  installed_before
  install --set decide.url=http://x
  [ "$status" -eq 0 ]
  refute_grep '--user (restart|start|reset-failed|enable|reload)' "$BATS_TEST_TMPDIR/systemctl.log"
  [ ! -e "$MARKER" ]
}

@test "a failing restart exits 1 and the next run restarts the active service" {
  installed_before
  touch "$BATS_TEST_TMPDIR/systemctl.active"
  systemctl_stub restart
  install --set decide.url=http://x
  [ "$status" -eq 1 ]
  [[ "$output" == *"systemctl --user restart aidevassist.service failed"* ]]
  [ -e "$MARKER" ]
  systemctl_stub
  clear_logs
  install
  [ "$status" -eq 0 ]
  [ "$(systemctl_calls '--user restart aidevassist.service')" -eq 1 ]
  [ ! -e "$MARKER" ]
}

@test "a run that ends with exit 3 after a binary change leaves the restart to the next run" {
  installed_before
  touch "$BATS_TEST_TMPDIR/systemctl.active"
  fake_release 0.2.0 amd64
  seed_required decide.url http://d1 'Decide URL'
  install
  [ "$status" -eq 3 ]
  refute_grep 'restart' "$BATS_TEST_TMPDIR/systemctl.log"
  [ -e "$MARKER" ]
  # the value comes from elsewhere, so only the marker of the binary can cause the restart
  printf 'decide.url\thttp://x\n' >>"$BATS_TEST_TMPDIR/fake.config"
  install
  [ "$status" -eq 0 ]
  [[ "$output" == *"aidevassist 0.2.0 unchanged"* ]]
  [ "$(systemctl_calls '--user restart aidevassist.service')" -eq 1 ]
  [ ! -e "$MARKER" ]
}

@test "a fresh installation that ends with exit 3 leaves the socket disabled and the next run enables it" {
  systemctl_stub
  seed_required decide.url http://d1 'Decide URL'
  install
  [ "$status" -eq 3 ]
  refute_grep '--user (enable|start|restart)' "$BATS_TEST_TMPDIR/systemctl.log"
  install --set decide.url=http://x
  [ "$status" -eq 0 ]
  [ "$(systemctl_calls '--user enable --now aidevassist.socket')" -eq 1 ]
  [ ! -e "$MARKER" ]
}

@test "a restart marker that cannot be written exits 1 before the binary is replaced" {
  mkdir -p "$HOME/.local"
  printf 'a file\n' >"$HOME/.local/state"
  install
  [ "$status" -eq 1 ]
  [[ "$output" == *"could not write $MARKER"* ]]
  [ ! -e "$HOME/.local/bin/aidevassist" ]
}

@test "socket: a run with nothing to change starts an enabled socket that is down" {
  installed_before
  touch "$BATS_TEST_TMPDIR/systemctl.socket-down"
  install
  [ "$status" -eq 0 ]
  [ "$(systemctl_calls '--user reset-failed aidevassist.service aidevassist.socket')" -eq 1 ]
  [ "$(systemctl_calls '--user start aidevassist.socket')" -eq 1 ]
  [ "$(order_line '^systemctl --user reset-failed ')" -lt "$(order_line '^systemctl --user start ')" ]
  refute_grep 'restart|enable --now' "$BATS_TEST_TMPDIR/systemctl.log"
  [[ "$output" == *"  aidevassist.socket started"* ]]
  [ ! -e "$BATS_TEST_TMPDIR/systemctl.socket-down" ]
}

@test "socket: after a failing restart that left the service and the socket down the next run starts the socket" {
  installed_before
  touch "$BATS_TEST_TMPDIR/systemctl.active"
  systemctl_stub restart
  install --set decide.url=http://x
  [ "$status" -eq 1 ]
  systemctl_stub
  rm "$BATS_TEST_TMPDIR/systemctl.active"
  touch "$BATS_TEST_TMPDIR/systemctl.socket-down"
  clear_logs
  install
  [ "$status" -eq 0 ]
  [ "$(systemctl_calls '--user start aidevassist.socket')" -eq 1 ]
  refute_grep 'restart' "$BATS_TEST_TMPDIR/systemctl.log"
  [ ! -e "$MARKER" ]
}

@test "socket: a failing start exits 1 naming the command and the marker stays" {
  installed_before
  touch "$BATS_TEST_TMPDIR/systemctl.socket-down"
  systemctl_stub start
  install --set decide.url=http://x
  [ "$status" -eq 1 ]
  [[ "$output" == *"systemctl --user start aidevassist.socket failed"* ]]
  [ -e "$MARKER" ]
}

@test "socket: a failing reset-failed is ignored, the start decides" {
  installed_before
  touch "$BATS_TEST_TMPDIR/systemctl.socket-down"
  systemctl_stub reset-failed
  install
  [ "$status" -eq 0 ]
  [ "$(systemctl_calls '--user start aidevassist.socket')" -eq 1 ]
}

@test "socket: a repaired configuration brings back the socket of a daemon that had given up" {
  installed_before
  touch "$BATS_TEST_TMPDIR/systemctl.socket-down"
  seed_invalid s1.url 'unknown key'
  install --yes
  [ "$status" -eq 0 ]
  [ "$(systemctl_calls '--user reset-failed aidevassist.service aidevassist.socket')" -eq 1 ]
  [ "$(systemctl_calls '--user start aidevassist.socket')" -eq 1 ]
  [ "$(order_line '^aidevassist config unset s1.url$')" -lt "$(order_line '^systemctl --user reset-failed ')" ]
  [ "$(order_line '^systemctl --user reset-failed ')" -lt "$(order_line '^systemctl --user start ')" ]
  refute_grep 'restart|enable --now' "$BATS_TEST_TMPDIR/systemctl.log"
  [ ! -e "$MARKER" ]
}

# tty_install <answers> [<install.sh option>...]: runs install.sh on a pseudo terminal (util-linux script) and feeds the answers
# (printf %b escapes) to it. The tests that use it skip themselves when script is not installed.
tty_install() {
  local answers=$1
  shift
  run bash -c 'printf "%b" "$1" | "$2" -qec "$3" /dev/null' _ "$answers" "$(command -v script)" "PATH=$BIN $BASH ${RUN_SCRIPT:-$SCRIPT} $*"
}

@test "missing required keys without a terminal and without --yes exit 3, name every key and ask nothing" {
  seed_required decide.url http://decide.default 'Decide URL'
  seed_required embed.url http://embed.default 'Embed URL'
  install
  [ "$status" -eq 3 ]
  [[ "$output" == *"configuration values are missing: decide.url embed.url (pass --set key=value for each, or run the installer in a terminal)"* ]]
  refute_grep '^config set (decide|embed)\.url' "$BATS_TEST_TMPDIR/aidevassist.calls"
}

@test "--yes takes the default of every missing required key" {
  seed_required decide.url http://decide.default 'Decide URL'
  seed_required embed.url http://embed.default 'Embed URL'
  install --yes
  [ "$status" -eq 0 ]
  grep -qx 'config check --format tsv' "$BATS_TEST_TMPDIR/aidevassist.calls"
  grep -qxF $'decide.url\thttp://decide.default' "$BATS_TEST_TMPDIR/fake.config"
  grep -qxF $'embed.url\thttp://embed.default' "$BATS_TEST_TMPDIR/fake.config"
  step config updated
}

@test "--set for every missing key completes without a terminal and without a question" {
  seed_required decide.url http://decide.default 'Decide URL'
  seed_required embed.url http://embed.default 'Embed URL'
  install --set decide.url=http://a --set embed.url=http://b
  [ "$status" -eq 0 ]
  grep -qxF $'decide.url\thttp://a' "$BATS_TEST_TMPDIR/fake.config"
  grep -qxF $'embed.url\thttp://b' "$BATS_TEST_TMPDIR/fake.config"
  [ "$(calls_of '^config set decide\.url ')" -eq 1 ]
}

@test "--yes with a required key that has no default exits 3 and names the remedy" {
  seed_required decide.url '' 'Decide URL'
  install --yes
  [ "$status" -eq 3 ]
  [[ "$output" == *"no default for decide.url; pass --set decide.url=value"* ]]
}

@test "--yes with a default the binary rejects exits 1" {
  seed_required decide.url http://decide.default 'Decide URL'
  echo http://decide.default >"$BATS_TEST_TMPDIR/fake.reject"
  install --yes
  [ "$status" -eq 1 ]
  [[ "$output" == *"default for decide.url rejected: decide.url: rejected"* ]]
}

@test "a config check that fails with exit 1 is a step failure, never a question round" {
  echo 1 >"$BATS_TEST_TMPDIR/fake.check-exit"
  install --yes
  [ "$status" -eq 1 ]
  [[ "$output" == *"aidevassist config check failed (exit 1)"* ]]
  refute_grep '^config set decide' "$BATS_TEST_TMPDIR/aidevassist.calls"
}

@test "a key that stays missing after a successful config set exits 1 instead of looping" {
  seed_required decide.url http://decide.default 'Decide URL'
  echo decide.url >"$BATS_TEST_TMPDIR/fake.ignore-set"
  install --yes
  [ "$status" -eq 1 ]
  [[ "$output" == *"config set decide.url did not satisfy config check"* ]]
  [ "$(calls_of '^config set decide\.url ')" -eq 1 ]
}

@test "repair: --yes removes and logs each invalid key, touches no other key and continues" {
  install
  [ "$status" -eq 0 ]
  printf 'embed.url\thttp://keep\n' >>"$BATS_TEST_TMPDIR/fake.config"
  seed_invalid s1.url 'unknown key'
  seed_invalid decide.timeout_ms '1 is outside 100..60000'
  install --yes
  [ "$status" -eq 0 ]
  [[ "$output" == *"  The configuration file has keys this version does not accept:"* ]]
  grep -qxF '    s1.url: unknown key' <<<"$output"
  grep -qxF '    decide.timeout_ms: 1 is outside 100..60000' <<<"$output"
  grep -qxF '  removed s1.url' <<<"$output"
  grep -qxF '  removed decide.timeout_ms' <<<"$output"
  [ "$(calls_of '^config unset ')" -eq 2 ]
  grep -qx 'config unset s1.url' "$BATS_TEST_TMPDIR/aidevassist.calls"
  grep -qx 'config unset decide.timeout_ms' "$BATS_TEST_TMPDIR/aidevassist.calls"
  grep -qxF $'embed.url\thttp://keep' "$BATS_TEST_TMPDIR/fake.config"
  step config updated
}

@test "repair: without a terminal and without --yes the run exits 3, names the keys and removes nothing" {
  seed_invalid s1.url 'unknown key'
  seed_invalid decide.timeout_ms '1 is outside 100..60000'
  install
  [ "$status" -eq 3 ]
  [[ "$output" == *"invalid configuration keys: s1.url decide.timeout_ms (run the installer in a terminal or with --yes to remove them, or repair them with aidevassist config set or aidevassist config unset)"* ]]
  [ "$(calls_of '^config unset')" -eq 0 ]
}

@test "repair: an upgrade removes the two keys of the former gitleaks process and keeps its logged copy" {
  local log="$HOME/.local/state/aidevassist/installed-tools.tsv"
  put_file "$HOME/.local/bin/gitleaks" 'old gitleaks'
  seed_log gitleaks 8.30.1 "$HOME/.local/bin/gitleaks"
  seed_invalid explore.bin.gitleaks 'unknown key'
  seed_invalid egress.gitleaks 'unknown key'
  install
  [ "$status" -eq 3 ]
  [[ "$output" == *"invalid configuration keys: explore.bin.gitleaks egress.gitleaks (run the installer"* ]]
  [ "$(calls_of '^config unset')" -eq 0 ]
  install --yes
  [ "$status" -eq 0 ]
  grep -qxF '  removed explore.bin.gitleaks' <<<"$output"
  grep -qxF '  removed egress.gitleaks' <<<"$output"
  refute_grep '^config set .*gitleaks' "$BATS_TEST_TMPDIR/aidevassist.calls"
  grep -qx 'old gitleaks' "$HOME/.local/bin/gitleaks"
  grep -qxF "$(printf 'gitleaks\t8.30.1\t%s' "$HOME/.local/bin/gitleaks")" "$log"
  step config updated
}

@test "repair: an upgrade removes the two keys of the former rg process and keeps its logged copy" {
  local log="$HOME/.local/state/aidevassist/installed-tools.tsv"
  put_file "$HOME/.local/bin/rg" 'old rg'
  seed_log rg 16.0.0 "$HOME/.local/bin/rg"
  seed_invalid explore.bin.rg 'unknown key'
  seed_invalid explore.limits.rg 'unknown key'
  install
  [ "$status" -eq 3 ]
  [[ "$output" == *"invalid configuration keys: explore.bin.rg explore.limits.rg (run the installer"* ]]
  [ "$(calls_of '^config unset')" -eq 0 ]
  install --yes
  [ "$status" -eq 0 ]
  grep -qxF '  removed explore.bin.rg' <<<"$output"
  grep -qxF '  removed explore.limits.rg' <<<"$output"
  refute_grep '^config set .*rg( |$)' "$BATS_TEST_TMPDIR/aidevassist.calls"
  refute_grep 'BurntSushi' "$BATS_TEST_TMPDIR/curl.log"
  grep -qx 'old rg' "$HOME/.local/bin/rg"
  grep -qxF "$(printf 'rg\t16.0.0\t%s' "$HOME/.local/bin/rg")" "$log"
  step config updated
}

@test "repair: an upgrade removes the key of the former shell language server" {
  seed_invalid explore.lsp.shell.package 'unknown key'
  install
  [ "$status" -eq 3 ]
  [[ "$output" == *"invalid configuration keys: explore.lsp.shell.package (run the installer"* ]]
  [ "$(calls_of '^config unset')" -eq 0 ]
  install --yes
  [ "$status" -eq 0 ]
  grep -qxF '  removed explore.lsp.shell.package' <<<"$output"
  step config updated
}

@test "repair: on a terminal Enter removes the invalid keys" {
  command -v script >/dev/null || skip "util-linux script is not installed"
  seed_invalid s1.url 'unknown key'
  tty_install '\n' --no-plugin
  [ "$status" -eq 0 ]
  [[ "$output" == *"Remove them? Removed settings fall back to their defaults. [Y/n] "* ]]
  [[ "$output" == *"  removed s1.url"* ]]
  [ "$(calls_of '^config unset s1\.url$')" -eq 1 ]
}

@test "repair: on a terminal n exits 3, removes nothing and restarts nothing" {
  command -v script >/dev/null || skip "util-linux script is not installed"
  installed_before
  touch "$BATS_TEST_TMPDIR/systemctl.active"
  seed_invalid s1.url 'unknown key'
  tty_install 'n\n' --no-plugin
  [ "$status" -eq 3 ]
  [[ "$output" == *"the daemon does not start with these keys: s1.url; repair them with aidevassist config set or aidevassist config unset"* ]]
  [ "$(calls_of '^config unset')" -eq 0 ]
  refute_grep 'restart' "$BATS_TEST_TMPDIR/systemctl.log"
  [ ! -e "$MARKER" ]
}

@test "repair: a --set for an invalid key replaces it at once with the last value, without a question" {
  seed_invalid decide.url 'not a URL'
  install --set decide.url=http://a --set decide.url=http://b
  [ "$status" -eq 0 ]
  [[ "$output" == *"  decide.url replaced by --set"* ]]
  [[ "$output" != *"does not accept"* ]]
  [ "$(calls_of '^config unset')" -eq 0 ]
  [ "$(grep -m 1 '^config set decide.url ' "$BATS_TEST_TMPDIR/aidevassist.calls")" = 'config set decide.url http://b' ]
  grep -qxF $'decide.url\thttp://b' "$BATS_TEST_TMPDIR/fake.config"
  step config updated
}

@test "repair: a rejected --set value for an invalid key exits 64 with the message of the binary" {
  seed_invalid decide.url 'not a URL'
  echo decide.url >"$BATS_TEST_TMPDIR/fake.reject"
  install --set decide.url=http://x
  [ "$status" -eq 64 ]
  [[ "$output" == *"--set decide.url=http://x: decide.url: rejected"* ]]
}

@test "repair: --yes removes an invalid needed key and then takes its default" {
  seed_invalid decide.url 'not a URL'
  seed_required decide.url http://decide.default 'Decide URL'
  install --yes
  [ "$status" -eq 0 ]
  [[ "$output" == *"  removed decide.url"* ]]
  grep -qxF $'decide.url\thttp://decide.default' "$BATS_TEST_TMPDIR/fake.config"
}

@test "repair: a failing config unset exits 1 naming the key" {
  seed_invalid s1.url 'unknown key'
  echo s1.url >"$BATS_TEST_TMPDIR/fake.reject"
  install --yes
  [ "$status" -eq 1 ]
  [[ "$output" == *"config unset s1.url failed: s1.url: rejected"* ]]
}

@test "repair: a key that is still reported after its removal exits 1" {
  seed_invalid s1.url 'unknown key'
  echo s1.url >"$BATS_TEST_TMPDIR/fake.ignore-unset"
  install --yes
  [ "$status" -eq 1 ]
  [[ "$output" == *"aidevassist config check still reports invalid keys"* ]]
  [ "$(calls_of '^config unset ')" -eq 1 ]
}

@test "a config check line of an unknown kind exits 1 instead of looping" {
  printf 'decide.url\thttp://d\tDecide URL\n' >"$BATS_TEST_TMPDIR/fake.check-raw"
  install --yes
  [ "$status" -eq 1 ]
  [[ "$output" == *"unexpected output of aidevassist config check: decide.url"* ]]
}

@test "repair: a removal alone restarts an active service once, after the config unset" {
  installed_before
  touch "$BATS_TEST_TMPDIR/systemctl.active"
  seed_invalid s1.url 'unknown key'
  install --yes
  [ "$status" -eq 0 ]
  [ "$(systemctl_calls '--user restart aidevassist.service')" -eq 1 ]
  [ "$(order_line '^aidevassist config unset s1.url$')" -lt "$(order_line '^systemctl --user restart aidevassist.service$')" ]
  [ ! -e "$MARKER" ]
}

@test "on a terminal Enter takes the default and a typed value is written" {
  command -v script >/dev/null || skip "util-linux script is not installed"
  seed_required decide.url http://decide.default 'Decide URL'
  seed_required embed.url http://embed.default 'Embed URL'
  tty_install '\nhttp://typed.example\n' --no-plugin
  [ "$status" -eq 0 ]
  [[ "$output" == *"Decide URL [http://decide.default]: "* ]]
  [[ "$output" == *"Embed URL [http://embed.default]: "* ]]
  grep -qxF $'decide.url\thttp://decide.default' "$BATS_TEST_TMPDIR/fake.config"
  grep -qxF $'embed.url\thttp://typed.example' "$BATS_TEST_TMPDIR/fake.config"
}

@test "on a terminal a value the binary rejects is explained and asked again" {
  command -v script >/dev/null || skip "util-linux script is not installed"
  seed_required decide.url http://decide.default 'Decide URL'
  echo bad >"$BATS_TEST_TMPDIR/fake.reject"
  tty_install 'bad\nhttp://good\n' --no-plugin
  [ "$status" -eq 0 ]
  [[ "$output" == *"decide.url: rejected"* ]]
  grep -qxF $'decide.url\thttp://good' "$BATS_TEST_TMPDIR/fake.config"
}

@test "on a terminal an empty answer without a default is asked again" {
  command -v script >/dev/null || skip "util-linux script is not installed"
  seed_required decide.url '' 'Decide URL'
  tty_install '\nhttp://v\n' --no-plugin
  [ "$status" -eq 0 ]
  [[ "$output" == *"Decide URL: "* ]]
  grep -qxF $'decide.url\thttp://v' "$BATS_TEST_TMPDIR/fake.config"
}

# order_line <ere>: the number of the first line of order.log that matches; fails when there is none.
order_line() {
  local hit
  hit=$(grep -nE -- "$1" "$ORDER_LOG" | head -n 1)
  [ -n "$hit" ] || return 1
  printf '%s\n' "${hit%%:*}"
}

# last_order_line <ere>: the number of the last line of order.log that matches; fails when there is none.
last_order_line() {
  local hit
  hit=$(grep -nE -- "$1" "$ORDER_LOG" | tail -n 1)
  [ -n "$hit" ] || return 1
  printf '%s\n' "${hit%%:*}"
}

# install_fake_node: node, npm and npx come from the install script (the fake archive) instead of the node stub.
install_fake_node() {
  rm "$BIN/node"
  fake_tool node
  patched_script
}

@test "a full --yes run configures, warms the language servers, installs the plugin last, verifies and summarizes" {
  rm "$BIN/codebase-memory-mcp" "$BIN/node"
  fake_tool codebase-memory-mcp
  fake_tool node
  patched_script
  touch "$BATS_TEST_TMPDIR/fake.npx-key"
  claude_stub '[]' '[{"name": "kwitsch-plugins"}]'
  systemctl_stub
  install --yes
  [ "$status" -eq 0 ]
  units=$(order_line '^systemctl --user enable --now')
  configure=$(last_order_line '^aidevassist config set')
  lsp=$(order_line '^aidevassist lsp warm')
  plugin=$(order_line '^claude plugin install')
  health=$(order_line '^aidevassist cli health')
  doctor=$(order_line '^aidevassist doctor')
  [ "$configure" -lt "$units" ]
  [ "$units" -lt "$lsp" ]
  [ "$lsp" -lt "$plugin" ]
  [ "$plugin" -lt "$health" ]
  [ "$health" -lt "$doctor" ]
  step codebase-memory-mcp installed
  step node installed
  step aidevassist installed
  step units installed
  step config updated
  step "language servers" warmed
  step plugin installed
  [[ "$output" == *"Next steps:"* ]]
}

@test "without the npx key in config show nothing is configured and nothing is warmed" {
  install_fake_node
  install --yes
  [ "$status" -eq 0 ]
  refute_grep 'explore.bin.npx' "$BATS_TEST_TMPDIR/aidevassist.calls"
  refute_grep '^lsp warm' "$BATS_TEST_TMPDIR/aidevassist.calls"
  step "language servers" skipped
}

@test "with the npx key the npx path is configured and lsp warm runs under a 300 second budget with ~/.local/bin first in PATH" {
  touch "$BATS_TEST_TMPDIR/fake.npx-key"
  install_fake_node
  install --yes
  [ "$status" -eq 0 ]
  grep -qx "config set explore.bin.npx $HOME/.local/bin/npx" "$BATS_TEST_TMPDIR/aidevassist.calls"
  grep -qE '^300 .*/\.local/bin/aidevassist lsp warm$' "$BATS_TEST_TMPDIR/timeout.log"
  [[ "$(cat "$BATS_TEST_TMPDIR/lsp.path")" == "$HOME/.local/bin:"* ]]
  step "language servers" warmed
}

@test "without any npx the language servers are skipped even when the key exists" {
  touch "$BATS_TEST_TMPDIR/fake.npx-key"
  install --yes
  [ "$status" -eq 0 ]
  refute_grep '^lsp warm' "$BATS_TEST_TMPDIR/aidevassist.calls"
  step "language servers" skipped
}

@test "--no-plugin never warms the language servers" {
  touch "$BATS_TEST_TMPDIR/fake.npx-key"
  install_fake_node
  install --yes
  [ "$status" -eq 0 ]
  : >"$BATS_TEST_TMPDIR/aidevassist.calls"
  install --yes --no-plugin
  [ "$status" -eq 0 ]
  refute_grep '^lsp warm' "$BATS_TEST_TMPDIR/aidevassist.calls"
  step "language servers" skipped
}

@test "a binary without lsp warm (exit 2) is skipped without a warning" {
  touch "$BATS_TEST_TMPDIR/fake.npx-key"
  echo absent >"$BATS_TEST_TMPDIR/fake.lsp"
  install_fake_node
  install --yes
  [ "$status" -eq 0 ]
  step "language servers" skipped
  [[ "$output" != *"downloaded on first use"* ]]
}

@test "a failing lsp warm and a lsp warm that times out only warn" {
  touch "$BATS_TEST_TMPDIR/fake.npx-key"
  echo fail >"$BATS_TEST_TMPDIR/fake.lsp"
  install_fake_node
  install --yes
  [ "$status" -eq 0 ]
  [[ "$output" == *"warning: language servers will be downloaded on first use"* ]]
  step "language servers" failed
  rm "$BATS_TEST_TMPDIR/fake.lsp"
  echo 124 >"$BATS_TEST_TMPDIR/timeout.exit.300"
  install --yes
  [ "$status" -eq 0 ]
  [[ "$output" == *"warning: language servers will be downloaded on first use"* ]]
  step "language servers" failed
}

@test "the plugin is installed after the language servers are warmed" {
  touch "$BATS_TEST_TMPDIR/fake.npx-key"
  install_fake_node
  claude_stub '[{"id": "aidevassist@kwitsch-plugins"}]' '[]'
  install --yes
  [ "$status" -eq 0 ]
  [ "$(order_line '^aidevassist lsp warm')" -lt "$(order_line '^claude plugin update')" ]
}

# ---- uninstall ----

# seed_installed: a complete installation below HOME as install.sh leaves it, plus things it must never touch:
# binary, both unit files, config dir, state dir with trust store, a logged rg of an earlier version, a logged node tree with its three links, a
# units line in the log, an unlogged gitleaks, an unrelated tool, an unlogged node-other tree, a claude that lists the plugin
# and a systemctl stub.
seed_installed() {
  local tree="$HOME/.local/share/aidevassist/tools/node-26.15.1" n
  put_binary "$HOME/.local/bin/aidevassist" 0.1.0
  mkdir -p "$HOME/.config/systemd/user" "$HOME/.config/aidevassist" "$HOME/.local/state/aidevassist"
  printf '[Socket]\n' >"$HOME/.config/systemd/user/aidevassist.socket"
  printf '[Service]\n' >"$HOME/.config/systemd/user/aidevassist.service"
  printf 'key = 1\n' >"$HOME/.config/aidevassist/config.toml"
  printf '{}\n' >"$HOME/.local/state/aidevassist/trust.json"
  put_file "$HOME/.local/bin/rg" 'rg'
  seed_log rg 16.0.0 "$HOME/.local/bin/rg"
  for n in node npm npx; do
    put_file "$tree/bin/$n" "$n"
    ln -s "$tree/bin/$n" "$HOME/.local/bin/$n"
  done
  seed_log node 26.15.1 "$tree,$HOME/.local/bin/node,$HOME/.local/bin/npm,$HOME/.local/bin/npx"
  seed_log units "sum1,sum2" "$HOME/.config/systemd/user/aidevassist.socket,$HOME/.config/systemd/user/aidevassist.service"
  put_file "$HOME/.local/bin/gitleaks" 'foreign gitleaks'
  put_file "$HOME/.local/bin/other" 'other'
  put_file "$HOME/.local/share/aidevassist/tools/node-other/marker" 'keep'
  claude_stub '[{"id": "aidevassist@kwitsch-plugins"}]' '[{"name": "kwitsch-plugins"}]'
  systemctl_stub
}

@test "uninstall: without --yes and without a terminal the plan is printed, nothing is removed and the exit code is 64" {
  local before
  seed_installed
  before=$(home_snapshot)
  install --uninstall
  [ "$status" -eq 64 ]
  [[ "$output" == *"Will remove:"* ]]
  [[ "$output" == *"  $HOME/.local/bin/aidevassist"* ]]
  [[ "$output" == *"no terminal to confirm the removal; run with --yes to remove without asking"* ]]
  [ "$(home_snapshot)" = "$before" ]
}

@test "uninstall: --yes removes the binary without a terminal or a question and keeps configuration, state and tools" {
  seed_installed
  install --uninstall --yes
  [ "$status" -eq 0 ]
  [ ! -e "$HOME/.local/bin/aidevassist" ]
  [ -f "$HOME/.config/aidevassist/config.toml" ]
  [ -f "$HOME/.local/state/aidevassist/trust.json" ]
  [ -f "$HOME/.local/bin/rg" ]
  [ -d "$HOME/.local/share/aidevassist/tools/node-26.15.1" ]
  step aidevassist removed
  [[ "$output" == *"Summary:"* ]]
  [[ "$output" == *"Kept: configuration, state and installed tools (--purge removes them)"* ]]
  [[ "$output" == *"remove it with: rm -rf ~/.npm/_npx"* ]]
  [[ "$output" != *"Remove all of this?"* ]]
}

@test "uninstall: an answer of n at the terminal declines with exit 64 and removes nothing" {
  command -v script >/dev/null || skip "util-linux script is not installed"
  seed_installed
  tty_install 'n\n' --uninstall
  [ "$status" -eq 64 ]
  [[ "$output" == *"Remove all of this?"* ]]
  [[ "$output" == *"nothing was removed"* ]]
  [ -e "$HOME/.local/bin/aidevassist" ]
}

@test "uninstall: an answer of y at the terminal confirms the removal" {
  command -v script >/dev/null || skip "util-linux script is not installed"
  seed_installed
  tty_install 'y\n' --uninstall
  [ "$status" -eq 0 ]
  [ ! -e "$HOME/.local/bin/aidevassist" ]
}

@test "uninstall: a plain Enter at the terminal confirms the removal" {
  command -v script >/dev/null || skip "util-linux script is not installed"
  seed_installed
  tty_install '\n' --uninstall
  [ "$status" -eq 0 ]
  [ ! -e "$HOME/.local/bin/aidevassist" ]
}

@test "uninstall: with nothing to remove it says so and exits 0 without a terminal and without --yes" {
  local before
  before=$(home_snapshot)
  install --uninstall
  [ "$status" -eq 0 ]
  [[ "$output" == *"Nothing to remove."* ]]
  [[ "$output" != *"Will remove:"* ]]
  [ "$(home_snapshot)" = "$before" ]
}

@test "uninstall: a second run after a complete removal has nothing to remove" {
  seed_installed
  install --uninstall --yes
  [ "$status" -eq 0 ]
  install --uninstall
  [ "$status" -eq 0 ]
  [[ "$output" == *"Nothing to remove."* ]]
}

@test "uninstall: needs neither the base tools, nor Claude Code, nor a systemd user manager" {
  seed_installed
  rm "$BIN/tar" "$BIN/curl" "$BIN/systemctl" "$BIN/claude"
  install --uninstall --yes
  [ "$status" -eq 0 ]
  [ ! -e "$HOME/.local/bin/aidevassist" ]
}

@test "uninstall: root is refused before anything is removed" {
  seed_installed
  stub id 'echo 0'
  install --uninstall --yes
  [ "$status" -eq 64 ]
  [[ "$output" == *"as root"* ]]
  [ -e "$HOME/.local/bin/aidevassist" ]
}

@test "uninstall: --purge without --uninstall is still a usage error" {
  install --purge
  [ "$status" -eq 64 ]
  [[ "$output" == *"--purge needs --uninstall"* ]]
}

@test "uninstall: the script has no exit code 70 any more" {
  refute_grep 'EXIT_NOT_IMPLEMENTED|exit 70' "$SCRIPT"
}

@test "uninstall: the socket is disabled, an active service is stopped, systemd is reloaded and both unit files are removed, in that order" {
  seed_installed
  : >"$BATS_TEST_TMPDIR/systemctl.active"
  install --uninstall --yes
  [ "$status" -eq 0 ]
  [ ! -e "$HOME/.config/systemd/user/aidevassist.socket" ]
  [ ! -e "$HOME/.config/systemd/user/aidevassist.service" ]
  [ "$(order_line '^systemctl --user disable --now aidevassist.socket$')" -lt "$(order_line '^systemctl --user stop aidevassist.service$')" ]
  [ "$(order_line '^systemctl --user stop aidevassist.service$')" -lt "$(order_line '^systemctl --user daemon-reload$')" ]
  step units removed
}

@test "uninstall: a service that is not active is not stopped" {
  seed_installed
  install --uninstall --yes
  [ "$status" -eq 0 ]
  grep -qx -- '--user disable --now aidevassist.socket' "$BATS_TEST_TMPDIR/systemctl.log"
  refute_grep 'stop aidevassist.service' "$BATS_TEST_TMPDIR/systemctl.log"
}

@test "uninstall: the units line leaves the log, the tool lines stay and configuration and state are kept" {
  seed_installed
  install --uninstall --yes
  [ "$status" -eq 0 ]
  refute_grep $'^units\t' "$HOME/.local/state/aidevassist/installed-tools.tsv"
  grep -q $'^rg\t' "$HOME/.local/state/aidevassist/installed-tools.tsv"
  grep -q $'^node\t' "$HOME/.local/state/aidevassist/installed-tools.tsv"
  [ -f "$HOME/.config/aidevassist/config.toml" ]
  [ -f "$HOME/.local/state/aidevassist/trust.json" ]
}

@test "uninstall: the plan lists the unit files and an unconfirmed removal makes no systemctl call" {
  seed_installed
  install --uninstall
  [ "$status" -eq 64 ]
  [[ "$output" == *"  $HOME/.config/systemd/user/aidevassist.socket"* ]]
  [[ "$output" == *"  $HOME/.config/systemd/user/aidevassist.service"* ]]
  [ -e "$HOME/.config/systemd/user/aidevassist.socket" ]
  [ -e "$HOME/.config/systemd/user/aidevassist.service" ]
  [ ! -e "$BATS_TEST_TMPDIR/systemctl.log" ]
}

@test "uninstall: with only the service file present the socket is not disabled, the file is removed and a second run succeeds" {
  seed_installed
  rm "$HOME/.config/systemd/user/aidevassist.socket"
  install --uninstall --yes
  [ "$status" -eq 0 ]
  [ ! -e "$HOME/.config/systemd/user/aidevassist.service" ]
  refute_grep 'disable' "$BATS_TEST_TMPDIR/systemctl.log"
  grep -qx -- '--user daemon-reload' "$BATS_TEST_TMPDIR/systemctl.log"
  install --uninstall --yes
  [ "$status" -eq 0 ]
}

@test "uninstall: with only the socket file present it is disabled, the file is removed and a second run succeeds" {
  seed_installed
  rm "$HOME/.config/systemd/user/aidevassist.service"
  install --uninstall --yes
  [ "$status" -eq 0 ]
  [ ! -e "$HOME/.config/systemd/user/aidevassist.socket" ]
  grep -qx -- '--user disable --now aidevassist.socket' "$BATS_TEST_TMPDIR/systemctl.log"
  grep -qx -- '--user daemon-reload' "$BATS_TEST_TMPDIR/systemctl.log"
  install --uninstall --yes
  [ "$status" -eq 0 ]
}

@test "uninstall: a second run after the units are gone makes no systemctl call" {
  seed_installed
  install --uninstall --yes
  [ "$status" -eq 0 ]
  rm -f "$BATS_TEST_TMPDIR/systemctl.log"
  install --uninstall --yes
  [ "$status" -eq 0 ]
  [[ "$output" == *"Nothing to remove."* ]]
  [ ! -e "$BATS_TEST_TMPDIR/systemctl.log" ]
}

@test "uninstall: a failing disable exits 1 naming the command and leaves the binary and the unit files" {
  seed_installed
  systemctl_stub disable
  install --uninstall --yes
  [ "$status" -eq 1 ]
  [[ "$output" == *"systemctl --user disable --now aidevassist.socket failed"* ]]
  [ -e "$HOME/.local/bin/aidevassist" ]
  [ -e "$HOME/.config/systemd/user/aidevassist.socket" ]
}

# dangling_socket: turns the seeded socket unit into a link without a target and adds the link `systemctl enable` creates.
dangling_socket() {
  local dir="$HOME/.config/systemd/user"
  rm "$dir/aidevassist.socket"
  ln -s "$BATS_TEST_TMPDIR/nowhere" "$dir/aidevassist.socket"
  mkdir -p "$dir/sockets.target.wants"
  ln -s "$dir/aidevassist.socket" "$dir/sockets.target.wants/aidevassist.socket"
}

@test "uninstall: a dangling socket link is removed with its enable link and without a disable call" {
  seed_installed
  dangling_socket
  systemctl_stub disable
  install --uninstall --yes
  [ "$status" -eq 0 ]
  [ ! -L "$HOME/.config/systemd/user/aidevassist.socket" ]
  [ ! -L "$HOME/.config/systemd/user/sockets.target.wants/aidevassist.socket" ]
  [ ! -e "$HOME/.config/systemd/user/aidevassist.service" ]
  [ ! -e "$HOME/.local/bin/aidevassist" ]
  refute_grep '--user (disable|stop)' "$BATS_TEST_TMPDIR/systemctl.log"
  [ "$(systemctl_calls '--user daemon-reload')" -eq 1 ]
  step units removed
}

@test "uninstall: a socket that systemd still holds behind a dangling link is stopped before the service" {
  seed_installed
  dangling_socket
  touch "$BATS_TEST_TMPDIR/systemctl.enabled" "$BATS_TEST_TMPDIR/systemctl.active"
  install --uninstall --yes
  [ "$status" -eq 0 ]
  refute_grep 'disable' "$BATS_TEST_TMPDIR/systemctl.log"
  [ "$(order_line '^systemctl --user stop aidevassist.socket$')" -lt "$(order_line '^systemctl --user stop aidevassist.service$')" ]
}

@test "uninstall: the enable link is removed without a reachable user manager" {
  seed_installed
  dangling_socket
  systemctl_stub show-environment
  install --uninstall --yes
  [ "$status" -eq 0 ]
  [ ! -L "$HOME/.config/systemd/user/aidevassist.socket" ]
  [ ! -L "$HOME/.config/systemd/user/sockets.target.wants/aidevassist.socket" ]
}

@test "uninstall: an enable link that cannot be removed exits 1 naming it" {
  seed_installed
  mkdir -p "$HOME/.config/systemd/user/sockets.target.wants/aidevassist.socket"
  install --uninstall --yes
  [ "$status" -eq 1 ]
  [[ "$output" == *"could not remove $HOME/.config/systemd/user/sockets.target.wants/aidevassist.socket"* ]]
}

@test "uninstall: an unreachable systemd user manager only warns, the files are removed and no unit is touched through systemctl" {
  seed_installed
  systemctl_stub show-environment
  install --uninstall --yes
  [ "$status" -eq 0 ]
  [[ "$output" == *"warning: systemd user manager not reachable: unit files are removed without stopping the daemon"* ]]
  [ ! -e "$HOME/.config/systemd/user/aidevassist.socket" ]
  [ ! -e "$HOME/.config/systemd/user/aidevassist.service" ]
  [ ! -e "$HOME/.local/bin/aidevassist" ]
  refute_grep 'disable|stop|daemon-reload' "$BATS_TEST_TMPDIR/systemctl.log"
}

@test "uninstall: the plugin is uninstalled after the units, the marketplace stays" {
  seed_installed
  install --uninstall --yes
  [ "$status" -eq 0 ]
  grep -qx 'plugin uninstall aidevassist@kwitsch-plugins' "$CLAUDE_LOG"
  refute_grep 'marketplace (add|remove)' "$CLAUDE_LOG"
  step plugin removed
  [ "$(order_line '^systemctl --user daemon-reload$')" -lt "$(order_line '^claude plugin uninstall ')" ]
}

@test "uninstall: the summary lists units, binary and plugin in that order" {
  local rows
  seed_installed
  install --uninstall --yes
  [ "$status" -eq 0 ]
  rows=$(grep -E '^  (units|aidevassist|plugin) ' <<<"$output" | tr -s ' ' | tr '\n' ';')
  [ "$rows" = " units removed; aidevassist removed; plugin removed;" ]
}

@test "uninstall: an unconfirmed removal lists the plugin and does not uninstall it" {
  seed_installed
  install --uninstall
  [ "$status" -eq 64 ]
  [[ "$output" == *"  Claude Code plugin aidevassist@kwitsch-plugins"* ]]
  refute_grep 'plugin uninstall' "$CLAUDE_LOG"
}

@test "uninstall: without claude the plugin step is skipped with a note and everything else is removed" {
  seed_installed
  rm "$BIN/claude"
  install --uninstall --yes
  [ "$status" -eq 0 ]
  [ ! -e "$HOME/.local/bin/aidevassist" ]
  step plugin skipped
  [[ "$output" == *"claude not found: the plugin is left alone"* ]]
}

@test "uninstall: a plugin that is not listed is not uninstalled and the step is absent" {
  seed_installed
  claude_stub '[]' '[{"name": "kwitsch-plugins"}]'
  install --uninstall --yes
  [ "$status" -eq 0 ]
  refute_grep 'plugin uninstall' "$CLAUDE_LOG"
  step plugin absent
}

@test "uninstall: a failing claude plugin uninstall exits 1 after the units and the binary are gone, a rerun removes the plugin only" {
  seed_installed
  : >"$BATS_TEST_TMPDIR/claude.fail-uninstall"
  install --uninstall --yes
  [ "$status" -eq 1 ]
  [[ "$output" == *"claude plugin uninstall aidevassist@kwitsch-plugins failed"* ]]
  [ ! -e "$HOME/.local/bin/aidevassist" ]
  [ ! -e "$HOME/.config/systemd/user/aidevassist.socket" ]
  rm "$BATS_TEST_TMPDIR/claude.fail-uninstall"
  install --uninstall --yes
  [ "$status" -eq 0 ]
  [[ "$output" != *"$HOME/.local/bin/aidevassist"* ]]
  step units absent
  step aidevassist absent
  step plugin removed
}

PLUGIN_WARNING='warning: claude plugin list failed, so the plugin may still be installed; remove it by hand: claude plugin uninstall aidevassist@kwitsch-plugins'

@test "uninstall: a failing claude plugin list warns with the command and exits 1 after everything else, a rerun removes the plugin" {
  seed_installed
  : >"$BATS_TEST_TMPDIR/claude.fail-list"
  install --uninstall --yes
  [ "$status" -eq 1 ]
  grep -qxF "$PLUGIN_WARNING" <<<"$output"
  [[ "$output" == *"Note: claude plugin list failed: the plugin is left alone"* ]]
  step units removed
  step aidevassist removed
  step plugin skipped
  [ ! -e "$HOME/.local/bin/aidevassist" ]
  [ ! -e "$HOME/.config/systemd/user/aidevassist.socket" ]
  refute_grep 'plugin uninstall' "$CLAUDE_LOG"
  rm "$BATS_TEST_TMPDIR/claude.fail-list"
  install --uninstall --yes
  [ "$status" -eq 0 ]
  step units absent
  step aidevassist absent
  step plugin removed
}

@test "uninstall: a failing claude plugin list with nothing else to remove warns and exits 1" {
  claude_stub '[]' '[]'
  : >"$BATS_TEST_TMPDIR/claude.fail-list"
  install --uninstall
  [ "$status" -eq 1 ]
  grep -qxF "$PLUGIN_WARNING" <<<"$output"
  [[ "$output" != *"Nothing to remove."* ]]
}

@test "uninstall: --purge is complete although claude plugin list fails" {
  seed_installed
  : >"$BATS_TEST_TMPDIR/claude.fail-list"
  install --uninstall --purge --yes
  [ "$status" -eq 1 ]
  grep -qxF "$PLUGIN_WARNING" <<<"$output"
  [ ! -e "$HOME/.config/aidevassist" ]
  [ ! -e "$HOME/.local/state/aidevassist" ]
  [ ! -e "$HOME/.local/bin/rg" ]
  step tools removed
  step config removed
  step state removed
}

@test "a failing claude plugin list during the installation still counts as a plugin that is not installed" {
  claude_stub '[]' '[{"name": "kwitsch-plugins"}]'
  : >"$BATS_TEST_TMPDIR/claude.fail-list"
  install --yes
  [ "$status" -eq 0 ]
  grep -qx 'plugin install aidevassist@kwitsch-plugins' "$CLAUDE_LOG"
}

@test "uninstall: a second run after a complete removal makes no plugin uninstall and no systemctl call" {
  seed_installed
  install --uninstall --yes
  [ "$status" -eq 0 ]
  : >"$CLAUDE_LOG"
  rm -f "$BATS_TEST_TMPDIR/systemctl.log"
  install --uninstall --yes
  [ "$status" -eq 0 ]
  [[ "$output" == *"Nothing to remove."* ]]
  refute_grep 'plugin uninstall' "$CLAUDE_LOG"
  [ ! -e "$BATS_TEST_TMPDIR/systemctl.log" ]
}

@test "uninstall: --purge --yes removes units, binary, plugin, configuration, state and exactly the logged tools and leaves foreign files byte-equal" {
  seed_installed
  cp "$HOME/.local/bin/gitleaks" "$BATS_TEST_TMPDIR/gitleaks.orig"
  cp "$HOME/.local/bin/other" "$BATS_TEST_TMPDIR/other.orig"
  cp "$HOME/.local/share/aidevassist/tools/node-other/marker" "$BATS_TEST_TMPDIR/marker.orig"
  install --uninstall --purge --yes
  [ "$status" -eq 0 ]
  [ ! -e "$HOME/.config/systemd/user/aidevassist.socket" ]
  [ ! -e "$HOME/.config/systemd/user/aidevassist.service" ]
  [ ! -e "$HOME/.local/bin/aidevassist" ]
  [ ! -e "$HOME/.config/aidevassist" ]
  [ ! -e "$HOME/.local/state/aidevassist" ]
  [ ! -e "$HOME/.local/bin/rg" ]
  [ ! -e "$HOME/.local/share/aidevassist/tools/node-26.15.1" ]
  [ ! -L "$HOME/.local/bin/node" ]
  [ ! -L "$HOME/.local/bin/npm" ]
  [ ! -L "$HOME/.local/bin/npx" ]
  cmp "$HOME/.local/bin/gitleaks" "$BATS_TEST_TMPDIR/gitleaks.orig"
  cmp "$HOME/.local/bin/other" "$BATS_TEST_TMPDIR/other.orig"
  cmp "$HOME/.local/share/aidevassist/tools/node-other/marker" "$BATS_TEST_TMPDIR/marker.orig"
  grep -qx 'plugin uninstall aidevassist@kwitsch-plugins' "$CLAUDE_LOG"
  refute_grep 'marketplace remove' "$CLAUDE_LOG"
  step units removed
  step aidevassist removed
  step plugin removed
  step tools removed
  step config removed
  step state removed
  [[ "$output" != *"Kept:"* ]]
  [[ "$output" == *"remove it with: rm -rf ~/.npm/_npx"* ]]
}

@test "uninstall: --purge removes a gitleaks that an earlier version installed" {
  seed_installed
  put_file "$HOME/.local/bin/gitleaks" 'logged gitleaks'
  seed_log gitleaks 8.30.1 "$HOME/.local/bin/gitleaks"
  [ -f "$HOME/.local/bin/gitleaks" ]
  install --uninstall --purge --yes
  [ "$status" -eq 0 ]
  [ ! -e "$HOME/.local/bin/gitleaks" ]
  [ -e "$HOME/.local/bin/other" ]
  step tools removed
}

@test "uninstall: without a terminal --purge lists configuration, state and tool paths and removes nothing" {
  local before
  seed_installed
  before=$(home_snapshot)
  install --uninstall --purge
  [ "$status" -eq 64 ]
  [[ "$output" == *"  $HOME/.config/aidevassist"* ]]
  [[ "$output" == *"  $HOME/.local/state/aidevassist"* ]]
  [[ "$output" == *"  $HOME/.local/bin/rg"* ]]
  [[ "$output" == *"  $HOME/.local/share/aidevassist/tools/node-26.15.1"* ]]
  [ "$(home_snapshot)" = "$before" ]
  [ ! -e "$BATS_TEST_TMPDIR/systemctl.log" ]
  refute_grep 'plugin uninstall' "$CLAUDE_LOG"
}

@test "uninstall: --purge twice succeeds both times and the second run has nothing to remove" {
  seed_installed
  install --uninstall --purge --yes
  [ "$status" -eq 0 ]
  : >"$CLAUDE_LOG"
  rm -f "$BATS_TEST_TMPDIR/systemctl.log"
  install --uninstall --purge --yes
  [ "$status" -eq 0 ]
  [[ "$output" == *"Nothing to remove."* ]]
  refute_grep 'plugin uninstall' "$CLAUDE_LOG"
  [ ! -e "$BATS_TEST_TMPDIR/systemctl.log" ]
}

@test "uninstall: a purge after a plain uninstall removes the leftovers, which keep their tool lines" {
  seed_installed
  install --uninstall --yes
  [ "$status" -eq 0 ]
  [ -f "$HOME/.local/bin/rg" ]
  install --uninstall --purge --yes
  [ "$status" -eq 0 ]
  [ ! -e "$HOME/.local/bin/rg" ]
  [ ! -e "$HOME/.local/share/aidevassist/tools/node-26.15.1" ]
  [ ! -e "$HOME/.config/aidevassist" ]
  [ ! -e "$HOME/.local/state/aidevassist" ]
  step units absent
  step aidevassist absent
  step tools removed
}

@test "uninstall: tools that are not in the log and malformed log lines are never removed" {
  local log="$HOME/.local/state/aidevassist/installed-tools.tsv"
  claude_stub '[]' '[]'
  systemctl_stub
  put_file "$HOME/.local/bin/rg" 'user rg'
  put_file "$HOME/.local/bin/gitleaks" 'user gitleaks'
  put_file "$HOME/.local/bin/junk-a" 'a'
  put_file "$HOME/.local/bin/junk-b" 'b'
  put_file "$HOME/.local/bin/codebase-memory-mcp" 'cbm'
  seed_log codebase-memory-mcp 0.13.0 "$HOME/.local/bin/codebase-memory-mcp"
  printf 'gitleaks\t8.30.1\n' >>"$log"
  printf 'junk\t1\t%s\t%s\n' "$HOME/.local/bin/junk-a" "$HOME/.local/bin/junk-b" >>"$log"
  install --uninstall --purge --yes
  [ "$status" -eq 0 ]
  grep -qx 'user rg' "$HOME/.local/bin/rg"
  grep -qx 'user gitleaks' "$HOME/.local/bin/gitleaks"
  [ -f "$HOME/.local/bin/junk-a" ]
  [ -f "$HOME/.local/bin/junk-b" ]
  [ ! -e "$HOME/.local/bin/codebase-memory-mcp" ]
}

@test "uninstall: a tampered log never removes a path outside the places where the installer writes tools" {
  local tools="$HOME/.local/share/aidevassist/tools"
  claude_stub '[]' '[]'
  systemctl_stub
  put_file "$HOME/.local/bin/rg" 'rg'
  seed_log rg 16.0.0 "$HOME/.local/bin/rg"
  put_file "$HOME/outside/file" 'keep'
  put_file "$HOME/.local/x" 'keep'
  put_file "$HOME/.local/bin/d/f" 'keep'
  mkdir -p "$tools/node-9"
  put_file "$HOME/.local/outside2" 'keep'
  put_file "$BATS_TEST_TMPDIR/outside3" 'keep'
  seed_log evil 1 "$HOME/outside/file,$HOME/.local/bin/../x,$HOME/.local/bin/d/f,$tools/node-9/../../../../outside2,$BATS_TEST_TMPDIR/outside3,$HOME/.local/bin,$HOME/.local/bin/."
  install --uninstall --purge --yes
  [ "$status" -eq 0 ]
  [ -f "$HOME/outside/file" ]
  [ -f "$HOME/.local/x" ]
  [ -f "$HOME/.local/bin/d/f" ]
  [ -f "$HOME/.local/outside2" ]
  [ -f "$BATS_TEST_TMPDIR/outside3" ]
  [ -d "$HOME/.local/bin" ]
  [ ! -e "$HOME/.local/bin/rg" ]
  [[ "$output" == *"warning: $HOME/outside/file is listed in the installed-tools log but not where this script installs tools; it is left alone"* ]]
  [[ "$output" == *"warning: $HOME/.local/bin/. is listed in the installed-tools log but not where this script installs tools; it is left alone"* ]]
}

@test "uninstall: a logged path that is a symlink to a foreign directory loses the link only" {
  claude_stub '[]' '[]'
  systemctl_stub
  mkdir -p "$HOME/foreign-dir" "$HOME/.local/bin"
  printf 'data\n' >"$HOME/foreign-dir/file"
  ln -s "$HOME/foreign-dir" "$HOME/.local/bin/linked"
  seed_log linked 1 "$HOME/.local/bin/linked"
  install --uninstall --purge --yes
  [ "$status" -eq 0 ]
  [ ! -L "$HOME/.local/bin/linked" ]
  grep -qx data "$HOME/foreign-dir/file"
}

@test "uninstall: XDG_CONFIG_HOME and XDG_STATE_HOME move the units, the configuration, the state and the log, and the default locations stay" {
  export XDG_CONFIG_HOME="$HOME/xc" XDG_STATE_HOME="$HOME/xs"
  claude_stub '[]' '[]'
  systemctl_stub
  mkdir -p "$XDG_CONFIG_HOME/systemd/user" "$XDG_CONFIG_HOME/aidevassist" "$XDG_STATE_HOME/aidevassist" "$HOME/.config/aidevassist"
  printf '[Socket]\n' >"$XDG_CONFIG_HOME/systemd/user/aidevassist.socket"
  printf '[Service]\n' >"$XDG_CONFIG_HOME/systemd/user/aidevassist.service"
  printf 'x\n' >"$XDG_CONFIG_HOME/aidevassist/config.toml"
  printf 'x\n' >"$HOME/.config/aidevassist/config.toml"
  put_file "$HOME/.local/bin/rg" 'rg'
  printf 'rg\t16.0.0\t%s\n' "$HOME/.local/bin/rg" >"$XDG_STATE_HOME/aidevassist/installed-tools.tsv"
  install --uninstall --purge --yes
  [ "$status" -eq 0 ]
  [ ! -e "$XDG_CONFIG_HOME/systemd/user/aidevassist.socket" ]
  [ ! -e "$XDG_CONFIG_HOME/systemd/user/aidevassist.service" ]
  [ ! -e "$XDG_CONFIG_HOME/aidevassist" ]
  [ ! -e "$XDG_STATE_HOME/aidevassist" ]
  [ ! -e "$HOME/.local/bin/rg" ]
  [ -f "$HOME/.config/aidevassist/config.toml" ]
}

@test "uninstall: a relative XDG_STATE_HOME is skipped with a warning while the rest is purged" {
  claude_stub '[]' '[]'
  systemctl_stub
  mkdir -p "$HOME/.config/aidevassist" "$HOME/.local/state/aidevassist"
  printf 'x\n' >"$HOME/.config/aidevassist/config.toml"
  export XDG_STATE_HOME=relative-state
  install --uninstall --purge --yes
  [ "$status" -eq 0 ]
  [[ "$output" == *"warning: relative-state/aidevassist is not an absolute path; it is left alone"* ]]
  [ ! -e "$HOME/.config/aidevassist" ]
  [ -d "$HOME/.local/state/aidevassist" ]
}

@test "repair: --yes never removes an invalid data_classes key and removes nothing else" {
  seed_invalid s1.url 'unknown key'
  seed_invalid data_classes.c2 '? is not supported, use * instead'
  install --yes
  [ "$status" -eq 3 ]
  [[ "$output" == *"data_classes.c2 is invalid (? is not supported, use * instead); --yes does not remove it"* ]]
  [[ "$output" == *"aidevassist config set"* ]]
  [ "$(calls_of '^config unset')" -eq 0 ]
}

@test "repair: --yes names config unset for an unknown data_classes key" {
  seed_invalid data_classes.c33 'unknown key'
  install --yes
  [ "$status" -eq 3 ]
  [[ "$output" == *"aidevassist config unset data_classes.c33"* ]]
  [[ "$output" != *"--set data_classes.c33="* ]]
  [ "$(calls_of '^config unset')" -eq 0 ]
}

@test "repair: --yes says to unset a scalar data_classes key before setting one below it" {
  seed_invalid data_classes 'unknown key'
  install --yes
  [ "$status" -eq 3 ]
  [[ "$output" == *"aidevassist config unset data_classes, then set"* ]]
  [[ "$output" != *"--set data_classes="* ]]
  [ "$(calls_of '^config unset')" -eq 0 ]
}

@test "repair: on a terminal the removal of a data_classes key says that it lifts the restriction" {
  command -v script >/dev/null || skip "util-linux script is not installed"
  seed_invalid data_classes.c33 'unknown key'
  tty_install 'n\n' --no-plugin
  [ "$status" -eq 3 ]
  [[ "$output" == *"Removing data_classes.c33 lifts its confidentiality restriction"* ]]
  [ "$(calls_of '^config unset')" -eq 0 ]
}
