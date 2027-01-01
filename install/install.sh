#!/usr/bin/env bash
# aidevassist installer: guided, per-user installation into ~/.local without root.
#
#   curl -fsSL https://github.com/kwitsch/aidevassist/releases/latest/download/install.sh | bash
#   curl -fsSL .../install.sh | bash -s -- --version v0.2.0 --yes
#
# The whole script is wrapped in functions and started by the last line, so a truncated download runs nothing.
set -euo pipefail

readonly EXIT_FAILED=1
readonly EXIT_MISSING_TOOL=2
readonly EXIT_CONFIG=3
readonly EXIT_USAGE=64
readonly NODE_MIN_MAJOR=26
readonly MARKETPLACE_NAME="kwitsch-plugins"
readonly MARKETPLACE_SOURCE="kwitsch/claude-plugins"
readonly PLUGIN_ID="aidevassist@$MARKETPLACE_NAME"
readonly RELEASE_REPO_URL="https://github.com/kwitsch/aidevassist"

# Pins: upstream versions and sha256 of the linux archives; checked weekly by pins.yml, updated by pull requests of pin-update.yml.
readonly PIN_NODE_VERSION="26.15.1"
readonly PIN_NODE_SHA256_AMD64="382e7f8a496c242fcfa2063d23d7904cb5b0629a6cb059e26548f047511e41ae"
readonly PIN_NODE_SHA256_ARM64="47740c479c839dec174bfffccda8207540211c4d33031759fa168472f2fa6420"

readonly PIN_CBM_VERSION="0.13.0"
readonly PIN_CBM_SHA256_AMD64="1d5faa15a19db9237fc5ccba5820f9c8c097b9e5001e28e99df7af98614c7681"
readonly PIN_CBM_SHA256_ARM64="499af48ba7988bb32c5a416bb7eadf1d199224fa9f0f05133d83bb6da300e558"

# Tools the stack needs: "<command>|<level>|<installable>".
#   level        base: needed by this script, never installed by it; required: the stack does not work without it;
#                plugin: required unless --no-plugin; node is plugin-level because only the plugin and npx-based language servers need it
#   installable  yes: the script can install it into ~/.local after asking; no: it only prints a hint
#                (claude is never installed: the script aborts when Claude Code and opencode are both missing)
readonly TOOLS=(
  "curl|base|no"
  "tar|base|no"
  "sha256sum|base|no"
  "mktemp|base|no"
  "grep|base|no"
  "cmp|base|no"
  "timeout|base|no"
  "systemctl|base|no"
  "git|required|no"
  "codebase-memory-mcp|required|yes"
  "claude|plugin|no"
  "node|plugin|yes"
)

# Tool paths written into the daemon configuration: "<tool in the installed-tools log>|<file name>|<config key>".
# The file is picked from the log entry by its basename (node's first logged path is the tree directory). git and claude are never
# installed by this script and have no row here.
readonly CONFIG_TOOL_KEYS=(
  "codebase-memory-mcp|codebase-memory-mcp|explore.bin.cbm"
  "node|node|explore.bin.node"
  "node|npx|explore.bin.npx"
)

# Keys that fall back to the absolute path of the command found in PATH when the log has no path for them: "<command>|<config key>".
# The daemon's PATH is the unit's (/usr/local/bin:/usr/bin:/bin), so a bare default name would not find a tool kept elsewhere.
readonly CONFIG_PATH_KEYS=(
  "git|explore.bin.git"
  "codebase-memory-mcp|explore.bin.cbm"
  "node|explore.bin.node"
  "claude|explore.bin.claude"
  "opencode|explore.bin.opencode"
  "npx|explore.bin.npx"
  "go|explore.bin.go"
)

# Keys that decide who does the child work; without Claude Code each can go to opencode (configure_opencode).
readonly CHILD_KEYS=(loop.backend explore.plan.mode advise.backend)

VERSION="latest"
ASSUME_YES=0
INSTALL_PLUGIN=1
INSTALL_TOOLS=1
UNINSTALL=0
PURGE=0
CONFIG_VALUES=()
TO_INSTALL=()
PLUGIN_ACTION=""
PLUGIN_RETRY="" # the command to repeat by hand when a claude call of install_plugin failed
DL_DIR=""
INSTALLED_VERSION=""
SUMMARY=()       # "name<TAB>state" per step, filled by record_step
CONFIG_CHANGED=0 # 1 when configure_repair changed the file or the `config show` snapshot differs after configure
CONFIG_ERROR=""  # message of the last failed config set or config unset
CHECK_OUT=""     # output of the last config_check
GIVEN_VALUE=""   # value of the --set last found by config_value_given
ENTRY_VALUE=""   # value and source of the key last found by config_entry
ENTRY_SOURCE=""
# uninstall plan, filled by plan_uninstall: 1 when ~/.local/bin/aidevassist exists
RM_BINARY=0
# uninstall plan: the existing unit files
RM_UNITS=()
# uninstall plan: 1 when claude lists the plugin
RM_PLUGIN=0
# uninstall plan: 1 when the directory of the opencode plugin exists
RM_OPENCODE=0
# uninstall plan: why the plugin is left alone (claude is missing, or it cannot list its plugins)
PLUGIN_NOTE=""
# uninstall plan: 1 when `claude plugin list` failed, so that nobody knows whether the plugin is installed
PLUGIN_UNKNOWN=0
# uninstall plan (--purge): the existing configuration and state directories
RM_DIRS=()
# uninstall plan (--purge): logged tool paths that pass purge_path_ok and exist
RM_TOOLS=()

# binary_path: where the installer puts the aidevassist binary.
binary_path() { printf '%s\n' "$HOME/.local/bin/aidevassist"; }

# opencode_plugin_dir: where the plugin of opencode goes. It is taken from the release archive as it is.
opencode_plugin_dir() { printf '%s\n' "$HOME/.local/share/aidevassist/opencode-plugin"; }

usage() {
  cat <<'EOF'
Usage: install.sh [options]

Installs aidevassist for the current user: binary in ~/.local/bin, systemd user units,
configuration in ~/.config/aidevassist and the plugins for Claude Code and opencode. Never uses sudo.

Options:
  --version <tag>     install this release, vX.Y.Z (default: latest)
  --yes               answer every question with yes, install missing tools without asking
  --set <key=value>   set a configuration value instead of being asked for it (repeatable)
  --no-plugin         do not install the Claude Code plugin and the opencode plugin (also skips node)
  --no-tools          never install missing tools
  --uninstall         remove the units, the binary and the plugin (asks first)
  --purge             with --uninstall: also remove configuration, state and the tools this script installed
  -h, --help          show this help

Exit codes: 1 a step failed after installation started or the uninstall could not tell whether the plugin is installed, 2 a required tool is missing or a download failed its checksum, 3 configuration values are missing or invalid, 64 usage error, or a removal that was declined or could not be confirmed without a terminal.
EOF
}

log() { printf '%s\n' "$*"; }
warn() { printf 'warning: %s\n' "$*" >&2; }
die() {
  local code=$1
  shift
  printf 'error: %s\n' "$*" >&2
  exit "$code"
}

# record_step <name> <state>: remembers one line of the final summary.
record_step() {
  SUMMARY+=("$1"$'\t'"$2")
}

# The script usually runs as `curl ... | bash`: stdin is the pipe, so questions go to the terminal itself.
have_tty() {
  { : >/dev/tty; } 2>/dev/null
}

# ask_yes_no <question>: 0 for yes. Without a terminal the answer is no.
ask_yes_no() {
  local answer
  if [ "$ASSUME_YES" = 1 ]; then return 0; fi
  if ! have_tty; then return 1; fi
  printf '%s [Y/n] ' "$1" >/dev/tty
  read -r answer </dev/tty || return 1
  case $answer in "" | [Yy] | [Yy][Ee][Ss]) return 0 ;; *) return 1 ;; esac
}

# ask_opt_in <question>: 0 only for a typed y or yes. Enter, --yes and a missing terminal mean no.
ask_opt_in() {
  local answer
  if [ "$ASSUME_YES" = 1 ] || ! have_tty; then return 1; fi
  printf '%s [y/N] ' "$1" >/dev/tty
  read -r answer </dev/tty || return 1
  case $answer in [Yy] | [Yy][Ee][Ss]) return 0 ;; *) return 1 ;; esac
}

have_claude() { command -v claude >/dev/null 2>&1; }
have_opencode() { command -v opencode >/dev/null 2>&1; }

parse_args() {
  while [ $# -gt 0 ]; do
    case $1 in
    --version)
      [ $# -ge 2 ] || die "$EXIT_USAGE" "--version needs a release tag"
      VERSION=$2
      shift
      ;;
    --set)
      [ $# -ge 2 ] || die "$EXIT_USAGE" "--set needs key=value"
      case $2 in ?*=*) CONFIG_VALUES+=("$2") ;; *) die "$EXIT_USAGE" "--set needs key=value, got '$2'" ;; esac
      shift
      ;;
    --yes) ASSUME_YES=1 ;;
    --no-plugin) INSTALL_PLUGIN=0 ;;
    --no-tools) INSTALL_TOOLS=0 ;;
    --uninstall) UNINSTALL=1 ;;
    --purge) PURGE=1 ;;
    -h | --help)
      usage
      exit 0
      ;;
    *) die "$EXIT_USAGE" "unknown option '$1' (see --help)" ;;
    esac
    shift
  done
  if [ "$PURGE" = 1 ] && [ "$UNINSTALL" = 0 ]; then die "$EXIT_USAGE" "--purge needs --uninstall"; fi
}

# Sets ARCH to the release architecture name.
detect_platform() {
  [ "$(uname -s)" = Linux ] || die "$EXIT_USAGE" "only Linux is supported"
  case $(uname -m) in
  x86_64 | amd64) ARCH=amd64 ;;
  aarch64 | arm64) ARCH=arm64 ;;
  *) die "$EXIT_USAGE" "unsupported architecture $(uname -m)" ;;
  esac
}

# pin_version <tool>: prints the pinned version of a tool this script installs, nothing for other tools.
pin_version() {
  case $1 in
  node) printf '%s\n' "$PIN_NODE_VERSION" ;;
  codebase-memory-mcp) printf '%s\n' "$PIN_CBM_VERSION" ;;
  esac
}

# tool_source <tool>: sets SRC_VERSION, SRC_URL, SRC_FILE (basename of the URL), SRC_SHA256 and SRC_MEMBER
# (path inside the archive of the binary or of the tree root) for the pinned linux archive of ARCH.
tool_source() {
  local token
  case $1 in
  node)
    SRC_VERSION=$PIN_NODE_VERSION
    case $ARCH in
    amd64) token=x64 SRC_SHA256=$PIN_NODE_SHA256_AMD64 ;;
    arm64) token=arm64 SRC_SHA256=$PIN_NODE_SHA256_ARM64 ;;
    esac
    SRC_URL="https://nodejs.org/dist/v$SRC_VERSION/node-v$SRC_VERSION-linux-$token.tar.xz"
    SRC_MEMBER="node-v$SRC_VERSION-linux-$token"
    ;;
  codebase-memory-mcp)
    SRC_VERSION=$PIN_CBM_VERSION
    case $ARCH in
    amd64) token=codebase-memory-mcp-linux-amd64-portable.tar.gz SRC_SHA256=$PIN_CBM_SHA256_AMD64 ;;
    arm64) token=codebase-memory-mcp-linux-arm64-portable.tar.gz SRC_SHA256=$PIN_CBM_SHA256_ARM64 ;;
    esac
    SRC_URL="https://github.com/DeusData/codebase-memory-mcp/releases/download/v$SRC_VERSION/$token"
    SRC_MEMBER=codebase-memory-mcp
    ;;
  *) die "$EXIT_USAGE" "no source for $1" ;;
  esac
  SRC_FILE=${SRC_URL##*/}
}

# state_dir: the directory of the installed-tools log and the restart marker (the daemon keeps its trust store, journal and log
# there); follows XDG_STATE_HOME.
state_dir() { printf '%s\n' "${XDG_STATE_HOME:-$HOME/.local/state}/aidevassist"; }

# tools_log: path of the installed-tools log (one "tool<TAB>version<TAB>path[,path...]" line per tool this script installed).
tools_log() { printf '%s\n' "$(state_dir)/installed-tools.tsv"; }

# log_entry <tool>: prints "version<TAB>paths" from the tool's line in the installed-tools log, or nothing.
# A line without exactly three non-empty fields counts as absent; lines of other tools are ignored.
log_entry() {
  local log t v p
  log=$(tools_log)
  [ -f "$log" ] || return 0
  while IFS=$'\t' read -r t v p; do
    [ "$t" = "$1" ] || continue
    if [ -z "$v" ] || [ -z "$p" ]; then continue; fi
    case $p in *$'\t'*) continue ;; esac
    printf '%s\t%s\n' "$v" "$p"
    return 0
  done <"$log"
}

# log_without <tool>: prints the lines of the installed-tools log that belong to every other tool.
log_without() {
  local log line
  log=$(tools_log)
  [ -f "$log" ] || return 0
  while IFS= read -r line; do
    [ "${line%%$'\t'*}" = "$1" ] || printf '%s\n' "$line"
  done <"$log"
}

# write_log_entry <tool> <version> <paths>: replaces the tool's line in the installed-tools log through a temporary file
# in the same directory. Called only after the tool is placed and its version check passed.
write_log_entry() {
  local log dir tmp
  log=$(tools_log)
  dir=${log%/*}
  mkdir -p "$dir"
  tmp=$(mktemp "$dir/.installed-tools.XXXXXX")
  log_without "$1" >"$tmp"
  printf '%s\t%s\t%s\n' "$1" "$2" "$3" >>"$tmp"
  mv -f "$tmp" "$log"
}

# tool_state <command>: prints ok, missing, outdated or update.
#   A tool in the installed-tools log is judged by the log: missing when a logged path is gone, ok at the pin,
#   otherwise update (still usable, the pin has moved on), except codebase-memory-mcp, which must match its pin (outdated).
#   Other tools are looked up in PATH; node must reach NODE_MIN_MAJOR, codebase-memory-mcp must report its pin.
tool_state() {
  local major entry path out pin logged=()
  entry=""
  pin=$(pin_version "$1")
  if [ -n "$pin" ]; then entry=$(log_entry "$1"); fi
  if [ -n "$entry" ]; then
    IFS=, read -r -a logged <<<"${entry#*$'\t'}"
    for path in "${logged[@]}"; do
      if [ ! -e "$path" ]; then
        echo missing
        return
      fi
    done
    if [ "${entry%%$'\t'*}" = "$pin" ]; then
      echo ok
    elif [ "$1" = codebase-memory-mcp ]; then
      echo outdated
    else
      echo update
    fi
    return
  fi
  command -v "$1" >/dev/null 2>&1 || {
    echo missing
    return
  }
  if [ "$1" = node ]; then
    major=$(node --version </dev/null 2>/dev/null) || major=""
    major=${major#v}
    major=${major%%.*}
    case $major in "" | *[!0-9]*) major=0 ;; esac
    if [ "$major" -lt "$NODE_MIN_MAJOR" ]; then
      echo outdated
      return
    fi
  fi
  if [ "$1" = codebase-memory-mcp ]; then
    out=$(codebase-memory-mcp --version </dev/null 2>&1) || out=""
    case $out in
    *"$PIN_CBM_VERSION"*) ;;
    *)
      echo outdated
      return
      ;;
    esac
  fi
  echo ok
}

# check_user: refuses a HOME that the log format cannot hold and refuses root.
check_user() {
  case $HOME in *,* | *$'\t'* | *$'\n'*) die "$EXIT_USAGE" "HOME must not contain a comma, tab or newline" ;; esac
  [ "$(id -u)" != 0 ] || die "$EXIT_USAGE" "do not run this script as root; it installs into your home directory"
}

preflight() {
  local entry tool level missing=()
  detect_platform
  check_user
  for entry in "${TOOLS[@]}"; do
    IFS='|' read -r tool level _ <<<"$entry"
    if [ "$level" = base ] && [ "$(tool_state "$tool")" != ok ]; then missing+=("$tool"); fi
  done
  if [ ${#missing[@]} -gt 0 ]; then die "$EXIT_MISSING_TOOL" "missing basic tools: ${missing[*]} (install them with your package manager)"; fi
  if [ "$INSTALL_PLUGIN" = 1 ] && ! have_claude && ! have_opencode; then
    die "$EXIT_MISSING_TOOL" "Claude Code is not installed, and neither is opencode; install one of them first (https://claude.com/claude-code, https://opencode.ai) or run with --no-plugin"
  fi
  user_manager_reachable || die "$EXIT_MISSING_TOOL" "the systemd user manager is not reachable (systemctl --user)"
}

# tool_targets <tool>: the absolute paths the tool occupies once installed, one per line.
tool_targets() {
  case $1 in
  node) printf '%s\n' "$HOME/.local/share/aidevassist/tools/node-$PIN_NODE_VERSION" "$HOME/.local/bin/node" "$HOME/.local/bin/npm" "$HOME/.local/bin/npx" ;;
  *) printf '%s\n' "$HOME/.local/bin/$1" ;;
  esac
}

# foreign_target <tool>: prints the first target that exists but is not listed in the tool's log entry; fails when there is none.
foreign_target() {
  local entry path
  entry=$(log_entry "$1")
  while IFS= read -r path; do
    if [ -e "$path" ] || [ -L "$path" ]; then
      case ",${entry#*$'\t'}," in
      *",$path,"*) ;;
      *)
        printf '%s\n' "$path"
        return 0
        ;;
      esac
    fi
  done < <(tool_targets "$1")
  return 1
}

# cbm_hint: warns when another codebase-memory-mcp setup (MCP entry or hooks) exists; informational only.
cbm_hint() {
  if grep -qs codebase-memory-mcp "$HOME/.claude/settings.json" </dev/null ||
    { command -v claude >/dev/null 2>&1 && claude mcp list </dev/null 2>/dev/null | grep -q codebase-memory-mcp; }; then
    warn "an existing codebase-memory-mcp setup (MCP entry or hooks) was found; aidevassist runs its own pinned copy, consider removing the other entry"
  fi
}

# plan_tool <tool>: adds the tool to TO_INSTALL; fails when a target belongs to someone else or node cannot be unpacked.
plan_tool() {
  local path
  if path=$(foreign_target "$1"); then
    warn "$path exists and was not installed by this script; remove it or install $1 yourself"
    return 1
  fi
  if [ "$1" = node ] && ! command -v xz >/dev/null 2>&1; then
    warn "xz is needed to unpack node"
    return 1
  fi
  if [ "$1" = codebase-memory-mcp ]; then cbm_hint; fi
  TO_INSTALL+=("$1")
}

# Prints the state of every tool and asks what to install or update; nothing is written. Fills TO_INSTALL.
check_tools() {
  local entry tool level installable state logged blocking=()
  TO_INSTALL=()
  log "Tools:"
  for entry in "${TOOLS[@]}"; do
    IFS='|' read -r tool level installable <<<"$entry"
    [ "$level" != base ] || continue
    if [ "$level" = plugin ] && [ "$INSTALL_PLUGIN" = 0 ]; then continue; fi
    state=$(tool_state "$tool")
    printf '  %-22s %-9s %s\n' "$tool" "$level" "$state"
    [ "$state" != ok ] || continue
    # opencode can take the place of Claude Code; preflight made sure that one of them is there.
    if [ "$tool" = claude ] && have_opencode; then continue; fi
    if [ "$state" = update ]; then
      logged=$(log_entry "$tool")
      logged=${logged%%$'\t'*}
      if [ "$INSTALL_TOOLS" = 1 ] && ask_yes_no "Update $tool from $logged to $(pin_version "$tool")?"; then
        # A refused update is a failed plan, not a declined one: same rules as a missing tool.
        plan_tool "$tool" || blocking+=("$tool")
        continue
      fi
      log "keeping $tool $logged"
      continue
    fi
    if [ "$installable" = yes ] && [ "$INSTALL_TOOLS" = 1 ] && ask_yes_no "Install $tool $(pin_version "$tool") into ~/.local?" && plan_tool "$tool"; then
      continue
    fi
    blocking+=("$tool")
  done
  if [ ${#blocking[@]} -gt 0 ]; then die "$EXIT_MISSING_TOOL" "required tools are missing or outdated: ${blocking[*]}"; fi
}

# plugin_installed: 0 when Claude Code lists the aidevassist plugin, 1 when it does not, 2 when `claude plugin list` failed.
plugin_installed() {
  local out
  # claude reads stdin; in `curl | bash` that is the script itself
  out=$(claude plugin list --json </dev/null) || return 2
  grep -Eq "\"id\"[[:space:]]*:[[:space:]]*\"$PLUGIN_ID\"" <<<"$out" || return 1
}

# decide_plugin: decides before anything is written whether the plugin is updated, installed or skipped (PLUGIN_ACTION).
# Claude Code itself must exist: without it the plugin is skipped (preflight accepts opencode in its place).
decide_plugin() {
  if [ "$INSTALL_PLUGIN" != 1 ] || ! have_claude; then
    PLUGIN_ACTION=skip
    return 0
  fi
  if plugin_installed; then
    PLUGIN_ACTION=update
  elif ask_yes_no "Install the Claude Code plugin $PLUGIN_ID?"; then
    PLUGIN_ACTION=install
  else
    PLUGIN_ACTION=skip
  fi
}

# plugin_failed <failed command> [<command to repeat>]: a claude call of install_plugin failed. The binary, the units and the
# configuration are in place, so the run goes on: verify prints the summary and the command to repeat (default: the failed one),
# then ends with exit 1.
plugin_failed() {
  warn "$1 failed"
  PLUGIN_RETRY=${2:-$1}
  record_step plugin failed
}

# install_plugin: carries out the decision of decide_plugin; runs after the configuration so that the plugin finds a working daemon.
# A failing claude call does not end the run here (plugin_failed).
install_plugin() {
  if [ "$INSTALL_PLUGIN" != 1 ] || ! have_claude; then
    record_step plugin skipped
    return 0
  fi
  case $PLUGIN_ACTION in
  update)
    log "Plugin $PLUGIN_ID is installed: updating (restart Claude Code to apply)"
    if claude plugin update "$PLUGIN_ID" </dev/null; then
      record_step plugin updated
    else
      plugin_failed "claude plugin update $PLUGIN_ID"
    fi
    ;;
  install)
    if ! claude plugin marketplace list --json </dev/null | grep -Eq "\"name\"[[:space:]]*:[[:space:]]*\"$MARKETPLACE_NAME\""; then
      if ! claude plugin marketplace add "$MARKETPLACE_SOURCE" </dev/null; then
        plugin_failed "claude plugin marketplace add $MARKETPLACE_SOURCE" "claude plugin marketplace add $MARKETPLACE_SOURCE && claude plugin install $PLUGIN_ID"
        return 0
      fi
    fi
    if claude plugin install "$PLUGIN_ID" </dev/null; then
      record_step plugin installed
    else
      plugin_failed "claude plugin install $PLUGIN_ID"
    fi
    ;;
  *)
    log "Plugin $PLUGIN_ID: plugin not installed (run: claude plugin marketplace add $MARKETPLACE_SOURCE && claude plugin install $PLUGIN_ID)"
    record_step plugin skipped
    ;;
  esac
}

# plugin_same <src> <dir>: succeeds when both hold the same entries with the same bytes. Globs and cmp only, so the check needs
# no program beyond the ones the script already uses; an extra entry in <dir> counts as a difference.
plugin_same() {
  local entry
  for entry in "$1"/* "$1"/.[!.]* "$1"/..?*; do
    [ -e "$entry" ] || [ -L "$entry" ] || continue
    cmp -s "$entry" "$2/${entry##*/}" || return 1
  done
  for entry in "$2"/* "$2"/.[!.]* "$2"/..?*; do
    [ -e "$entry" ] || [ -L "$entry" ] || continue
    [ -e "$1/${entry##*/}" ] || [ -L "$1/${entry##*/}" ] || return 1
  done
  return 0
}

# install_opencode_plugin: with opencode there and without --no-plugin, puts opencode-plugin/ of the archive in its place (staged next
# to it, then moved) and prints the entry for opencode's configuration, which this script never edits. An archive without index.mjs
# or package.json ends the run before the installed plugin is touched.
install_opencode_plugin() {
  local src="$DL_DIR/release/opencode-plugin" dir staged result=installed
  if [ "$INSTALL_PLUGIN" != 1 ] || ! have_opencode; then return 0; fi
  if [ ! -d "$src" ]; then
    record_step "opencode plugin" skipped
    return 0
  fi
  if [ ! -f "$src/index.mjs" ] || [ ! -f "$src/package.json" ]; then
    die "$EXIT_FAILED" "the opencode plugin in the archive has no index.mjs or package.json; the installed plugin is left as it is"
  fi
  dir=$(opencode_plugin_dir)
  if plugin_same "$src" "$dir"; then
    result=unchanged
  else
    if [ -e "$dir" ] || [ -L "$dir" ]; then result=updated; fi
    staged="$dir.new"
    mkdir -p "${dir%/*}" || die "$EXIT_FAILED" "could not create ${dir%/*}"
    rm -rf -- "$staged" || die "$EXIT_FAILED" "could not remove $staged"
    cp -R "$src" "$staged" || die "$EXIT_FAILED" "could not copy the opencode plugin to $staged"
    rm -rf -- "$dir" || die "$EXIT_FAILED" "could not remove $dir"
    mv -T "$staged" "$dir" || die "$EXIT_FAILED" "could not place $dir"
  fi
  log "opencode plugin: add this entry to plugins in the configuration of opencode, if it is not there yet: \"$dir\""
  record_step "opencode plugin" "$result"
}

# cleanup: EXIT trap; removes the temporary download directory.
# shellcheck disable=SC2317,SC2329 # only invoked through the EXIT trap set by fetch_release
cleanup() {
  [ -z "$DL_DIR" ] || rm -rf -- "$DL_DIR"
}

# binary_version <path>: prints the version the binary reports through `version --json` (no leading v), or nothing.
binary_version() {
  local out
  [ -x "$1" ] || return 0
  out=$("$1" version --json </dev/null 2>/dev/null) || return 0
  case $out in *'"version":"'*) ;; *) return 0 ;; esac
  out=${out#*'"version":"'}
  printf '%s\n' "${out%%\"*}"
}

# resolve_version: sets VERSION to a release tag vX.Y.Z (latest comes from the releases/latest redirect) and INSTALLED_VERSION
# to the version of the installed binary (empty when there is none). Writes nothing.
resolve_version() {
  local url tag_re='^v[0-9]+\.[0-9]+\.[0-9]+$'
  if [ "$VERSION" = latest ]; then
    url=$(curl -fsSLI --proto '=https' --tlsv1.2 -o /dev/null -w '%{url_effective}' "$RELEASE_REPO_URL/releases/latest" </dev/null) ||
      die "$EXIT_MISSING_TOOL" "could not look up the latest release of aidevassist"
    VERSION=${url##*/}
    [[ $VERSION =~ $tag_re ]] || die "$EXIT_MISSING_TOOL" "could not determine the latest release of aidevassist (got '$url')"
  else
    [[ $VERSION =~ $tag_re ]] || die "$EXIT_USAGE" "--version needs a release tag like v1.2.3 or latest, got '$VERSION'"
  fi
  INSTALLED_VERSION=$(binary_version "$(binary_path)")
  log "Release: aidevassist $VERSION${INSTALLED_VERSION:+ (installed: $INSTALLED_VERSION)}"
}

# fetch_release: downloads the release tarball and checksums.txt into the temporary directory DL_DIR (created here, removed
# by the EXIT trap), checks the tarball against its checksums.txt line and unpacks it to $DL_DIR/release. Writes nothing below HOME.
fetch_release() {
  local file base name want="" sum
  DL_DIR=$(mktemp -d)
  trap cleanup EXIT
  file="aidevassist_${VERSION#v}_linux_$ARCH.tar.gz"
  base="${AIDEVASSIST_RELEASE_BASE:-$RELEASE_REPO_URL/releases/download}/$VERSION"
  for name in "$file" checksums.txt; do
    curl -fsSL --proto '=https' --tlsv1.2 -o "$DL_DIR/$name" "$base/$name" </dev/null ||
      die "$EXIT_MISSING_TOOL" "download of $name failed: $base/$name"
  done
  while read -r sum name; do
    if [ "${name#\*}" = "$file" ]; then
      want=$sum
      break
    fi
  done <"$DL_DIR/checksums.txt"
  if [ -z "$want" ] || [ "$(sha256_of "$DL_DIR/$file")" != "$want" ]; then die "$EXIT_MISSING_TOOL" "checksum mismatch for $file"; fi
  mkdir "$DL_DIR/release"
  tar -xf "$DL_DIR/$file" -C "$DL_DIR/release" </dev/null || die "$EXIT_MISSING_TOOL" "cannot unpack $file"
  for name in aidevassist units/aidevassist.socket units/aidevassist.service; do
    [ -f "$DL_DIR/release/$name" ] || die "$EXIT_MISSING_TOOL" "unexpected archive content: $file has no $name"
  done
}

APPROVED_UNIT_STATE=() # per unit: the state check_unit approved (see unit_state)

# units_dir: where the systemd user units live.
units_dir() { printf '%s\n' "${XDG_CONFIG_HOME:-$HOME/.config}/systemd/user"; }

# check_units: a unit file that exists, differs from the release and is not the content this script logged (per-file sha256
# in the `units` line of the installed-tools log) is foreign: ask before it is overwritten. Runs before any write;
# no terminal or a "no" aborts with exit 64, --yes overwrites.
check_units() {
  local dir
  dir=$(units_dir)
  case $dir in *,* | *$'\t'* | *$'\n'*) die "$EXIT_USAGE" "the systemd user unit directory must not contain a comma, tab or newline" ;; esac
  check_unit aidevassist.socket 0
  check_unit aidevassist.service 1
}

# unit_state <path>: prints the sha256 of a unit file, "absent" when it does not exist, "unhashable" when it cannot be hashed.
unit_state() {
  local target=$1 sum
  if [ ! -e "$target" ] && [ ! -L "$target" ]; then
    printf 'absent\n'
  elif sum=$(sha256_of "$target" 2>/dev/null) && [ -n "$sum" ]; then
    printf '%s\n' "$sum"
  else
    printf 'unhashable\n'
  fi
}

# check_unit <unit> <index>: the per-file test of check_units; index is the unit's position in the logged hash list.
# Once the file passes (or the user agrees), its state is recorded in APPROVED_UNIT_STATE so that install_units asks again
# only when the file changed since.
check_unit() {
  local unit=$1 i=$2 target entry sum logged=()
  target=$(units_dir)/$unit
  entry=$(log_entry units)
  IFS=, read -r -a logged <<<"${entry%%$'\t'*}" # per-file sha256 this script installed: socket, service
  if [ -e "$target" ] || [ -L "$target" ]; then
    # a target that cannot be hashed (a dangling symlink) leaves sum empty, which never matches a logged hash
    sum=$(sha256_of "$target" 2>/dev/null) || sum=""
    if ! cmp -s "$DL_DIR/release/units/$unit" "$target" && { [ -z "$sum" ] || [ "$sum" != "${logged[i]:-}" ]; }; then
      ask_yes_no "$target differs from the release and was not installed by this script. Overwrite it?" ||
        die "$EXIT_USAGE" "$target was not overwritten"
    fi
  fi
  APPROVED_UNIT_STATE[i]=$(unit_state "$target")
}

# archive_complete <tool>: the unpacked archive in $DL_DIR/<tool> holds SRC_MEMBER (for node: bin/node, bin/npm and bin/npx below it).
archive_complete() {
  local root="$DL_DIR/$1/$SRC_MEMBER" x
  [ -e "$root" ] || return 1
  [ "$1" = node ] || return 0
  for x in node npm npx; do
    [ -e "$root/bin/$x" ] || return 1
  done
}

# sha256_of <file>: prints the hex sha256.
sha256_of() {
  local sum
  sum=$(sha256sum <"$1")
  printf '%s\n' "${sum%% *}"
}

# fetch_tools: downloads every planned tool into DL_DIR (created by fetch_release), checks it against its pinned sha256
# and unpacks it there. Writes nothing below HOME. A tool that fails ends the run.
fetch_tools() {
  local tool
  [ ${#TO_INSTALL[@]} -gt 0 ] || return 0
  for tool in "${TO_INSTALL[@]}"; do
    tool_source "$tool"
    curl -fsSL --proto '=https' --tlsv1.2 -o "$DL_DIR/$SRC_FILE" "$SRC_URL" </dev/null ||
      die "$EXIT_MISSING_TOOL" "download of $tool failed: $SRC_URL"
    [ "$(sha256_of "$DL_DIR/$SRC_FILE")" = "$SRC_SHA256" ] || die "$EXIT_MISSING_TOOL" "checksum mismatch for $SRC_FILE"
    mkdir "$DL_DIR/$tool"
    tar -xf "$DL_DIR/$SRC_FILE" -C "$DL_DIR/$tool" </dev/null || die "$EXIT_MISSING_TOOL" "cannot unpack $SRC_FILE"
    archive_complete "$tool" || die "$EXIT_MISSING_TOOL" "unexpected archive content for $tool"
  done
}

# place_tool <tool>: stages the fetched tool next to its target, checks the staged version, then moves it into place
# (a failed check leaves the existing installation and its log entry unchanged) and records it in the installed-tools log. Never runs the install subcommand of codebase-memory-mcp.
place_tool() {
  local tool=$1 entry path out tree old staged probe joined=""
  local bin="$HOME/.local/bin" tools_dir="$HOME/.local/share/aidevassist/tools"
  tool_source "$tool"
  if path=$(foreign_target "$tool"); then die "$EXIT_FAILED" "$path appeared during the installation; not overwritten"; fi
  entry=$(log_entry "$tool")
  mkdir -p "$bin"
  # stage the new files next to their targets and check the staged binary before anything existing is touched
  if [ "$tool" = node ]; then
    tree="$tools_dir/node-$SRC_VERSION"
    staged="$tools_dir/.node-$SRC_VERSION.new"
    mkdir -p "$tools_dir"
    rm -rf -- "$staged"
    mv "$DL_DIR/node/$SRC_MEMBER" "$staged"
    probe="$staged/bin/node"
  else
    staged="$bin/.$tool.new"
    cp "$DL_DIR/$tool/$SRC_MEMBER" "$staged"
    chmod 0755 "$staged"
    probe="$staged"
  fi
  out=$("$probe" --version </dev/null 2>&1) || out=""
  case $out in
  *"$SRC_VERSION"*) ;;
  *)
    rm -rf -- "$staged"
    die "$EXIT_FAILED" "$tool --version does not report $SRC_VERSION"
    ;;
  esac
  if [ "$tool" = codebase-memory-mcp ] && [ -n "$entry" ] && systemctl --user is-active --quiet aidevassist.service </dev/null; then
    systemctl --user stop aidevassist.service </dev/null || {
      rm -rf -- "$staged"
      die "$EXIT_FAILED" "systemctl --user stop aidevassist.service failed"
    }
  fi
  if [ "$tool" = node ]; then
    # foreign_target passed, so an existing tree of this version is the one this script logged
    if [ -e "$tree" ]; then rm -rf -- "$tree"; fi
    mv -T "$staged" "$tree"
    for out in node npm npx; do
      ln -sfn "$tree/bin/$out" "$bin/.$out.new"
      mv -fT "$bin/.$out.new" "$bin/$out"
    done
  else
    mv -f "$staged" "$bin/$tool"
  fi
  if [ "$tool" = node ] && [ -n "$entry" ]; then
    old=${entry#*$'\t'}
    old=${old%%,*}
    if [ "$old" != "$tree" ]; then
      case $old in
      "$tools_dir"/node-*/* | *..*) ;;
      "$tools_dir"/node-*) rm -rf -- "$old" ;;
      esac
    fi
  fi
  while IFS= read -r path; do joined=${joined:+$joined,}$path; done < <(tool_targets "$tool")
  write_log_entry "$tool" "$SRC_VERSION" "$joined"
  if [ -n "$entry" ]; then
    log "  $tool $SRC_VERSION updated"
    record_step "$tool" updated
  else
    log "  $tool $SRC_VERSION installed"
    record_step "$tool" installed
  fi
}

# install_tools: places every fetched tool, in TOOLS order. The first write below HOME happens here.
install_tools() {
  local tool
  if [ ${#TO_INSTALL[@]} -eq 0 ]; then record_step tools unchanged; fi
  for tool in "${TO_INSTALL[@]}"; do place_tool "$tool"; done
}

# restart_marker: path of the file that says a daemon restart is due. It lies next to the installed-tools log.
restart_marker() { printf '%s\n' "$(state_dir)/restart-pending"; }

# mark_restart: records that the running daemon has to be restarted. Called before each change that needs it, so that a run that stops
# after the change leaves the restart to the next run (start_units removes the file). A failure ends the installation (exit 1).
mark_restart() {
  local marker
  marker=$(restart_marker)
  { mkdir -p "${marker%/*}" && : >"$marker"; } || die "$EXIT_FAILED" "could not write $marker"
}

# install_binary: stages the release binary next to its target, checks that it reports the release version, then moves it
# into place (the probe runs next to the target because the temporary directory may be mounted noexec). A byte-equal
# installed binary is left alone. Marks a restart before the replacement.
install_binary() {
  local bin="$HOME/.local/bin" staged="$HOME/.local/bin/.aidevassist.new" had=0
  if [ -e "$bin/aidevassist" ] && [ -x "$bin/aidevassist" ] && cmp -s "$DL_DIR/release/aidevassist" "$bin/aidevassist"; then
    log "  aidevassist ${VERSION#v} unchanged"
    record_step aidevassist unchanged
    return 0
  fi
  if [ -e "$bin/aidevassist" ]; then had=1; fi
  mkdir -p "$bin"
  cp "$DL_DIR/release/aidevassist" "$staged"
  chmod 0755 "$staged"
  if [ "$(binary_version "$staged")" != "${VERSION#v}" ]; then
    rm -f -- "$staged"
    die "$EXIT_FAILED" "the downloaded aidevassist does not report version ${VERSION#v}"
  fi
  mark_restart
  mv -fT "$staged" "$bin/aidevassist"
  if [ "$had" = 1 ]; then
    log "  aidevassist ${VERSION#v} updated${INSTALLED_VERSION:+ (was $INSTALLED_VERSION)}"
    record_step aidevassist updated
  else
    log "  aidevassist ${VERSION#v} installed"
    record_step aidevassist installed
  fi
}

# user_systemctl <args>: a systemctl --user call whose failure ends the installation (exit 1).
user_systemctl() {
  systemctl --user "$@" </dev/null || die "$EXIT_FAILED" "systemctl --user $* failed"
}

# install_units: replaces only the unit files that differ from the release (stage next to the target, then mv -f) and reloads systemd when
# a file changed; start_units activates them after the configuration. The units line of the installed-tools log is written last and only
# when its value changes.
install_units() {
  local dir unit verb changed=0 sums paths result=unchanged i=-1
  dir=$(units_dir)
  mkdir -p "$dir"
  for unit in aidevassist.socket aidevassist.service; do
    i=$((i + 1))
    if [ -e "$dir/$unit" ] && cmp -s "$DL_DIR/release/units/$unit" "$dir/$unit"; then
      log "  $unit unchanged"
      continue
    fi
    verb=installed
    if [ -e "$dir/$unit" ] || [ -L "$dir/$unit" ]; then verb=updated; fi
    # ask again only when the file changed since check_units approved it
    if [ "$(unit_state "$dir/$unit")" != "${APPROVED_UNIT_STATE[i]:-}" ]; then check_unit "$unit" "$i"; fi
    cp "$DL_DIR/release/units/$unit" "$dir/.$unit.new"
    mark_restart
    mv -fT "$dir/.$unit.new" "$dir/$unit"
    changed=1
    log "  $unit $verb"
    if [ "$verb" = updated ] || [ "$result" = unchanged ]; then result=$verb; fi
  done
  if [ "$changed" = 1 ]; then user_systemctl daemon-reload; fi
  sums="$(sha256_of "$dir/aidevassist.socket"),$(sha256_of "$dir/aidevassist.service")"
  paths="$dir/aidevassist.socket,$dir/aidevassist.service"
  if [ "$(log_entry units)" != "$(printf '%s\t%s' "$sums" "$paths")" ]; then write_log_entry units "$sums" "$paths"; fi
  record_step units "$result"
}

# start_units: makes sure that the socket is enabled and listening, and restarts an active daemon once if a restart is due.
start_units() {
  local active=0 marker
  marker=$(restart_marker)
  if systemctl --user is-active --quiet aidevassist.service </dev/null; then active=1; fi
  if ! systemctl --user is-enabled --quiet aidevassist.socket </dev/null; then
    user_systemctl enable --now aidevassist.socket
  elif [ "$active" = 0 ] && ! systemctl --user is-active --quiet aidevassist.socket </dev/null; then
    # A daemon that kept failing, for example on an invalid config.toml, takes its socket down with it. reset-failed clears the
    # start limit; it fails for a unit that is not loaded, which has no limit to clear, so only start decides.
    systemctl --user reset-failed aidevassist.service aidevassist.socket </dev/null 2>/dev/null || true
    user_systemctl start aidevassist.socket
    log "  aidevassist.socket started"
  fi
  if [ -e "$marker" ]; then
    if [ "$active" = 1 ]; then
      user_systemctl restart aidevassist.service
      log "  aidevassist.service restarted"
    fi
    rm -f -- "$marker"
  fi
}

# config_snapshot: prints the full `config show` output (key TAB value TAB source TAB class TAB note per line); a failure ends the
# installation, the message of the binary stays on the terminal.
config_snapshot() {
  local out
  out=$("$(binary_path)" config show </dev/null) || die "$EXIT_FAILED" "aidevassist config show failed (see the message above)"
  printf '%s\n' "$out"
}

# config_entry <key>: sets ENTRY_VALUE and ENTRY_SOURCE (daemon = set in the file, default otherwise) and returns 0 when `config show`
# lists the key; returns 1 when the key is absent. Parameter expansion instead of `read` with a tab IFS, which would collapse empty fields.
# The result goes through globals, not stdout: a `$(...)` call could not tell a failed `config show` (exit) from an absent key.
config_entry() {
  local snap line rest
  snap=$(config_snapshot) || exit "$EXIT_FAILED"
  while IFS= read -r line; do
    [ "${line%%$'\t'*}" = "$1" ] || continue
    rest=${line#*$'\t'}
    ENTRY_VALUE=${rest%%$'\t'*}
    rest=${rest#*$'\t'}
    ENTRY_SOURCE=${rest%%$'\t'*}
    return 0
  done <<<"$snap"
  return 1
}

# config_set_raw <key> <value>: an unconditional `config set`, with a restart marked first; CONFIG_ERROR holds the message of a failed call.
config_set_raw() {
  mark_restart
  CONFIG_ERROR=$("$(binary_path)" config set "$1" "$2" </dev/null 2>&1) || return 1
}

# config_put <key> <value>: like config_set_raw, but a key that is explicit in the file with an equal value is left alone.
config_put() {
  if config_entry "$1" && [ "$ENTRY_SOURCE" = daemon ] && [ "$ENTRY_VALUE" = "$2" ]; then return 0; fi
  config_set_raw "$1" "$2"
}

# logged_path <tool> <basename>: prints the path of the tool's log entry whose basename matches; nothing otherwise.
logged_path() {
  local entry p paths=()
  entry=$(log_entry "$1")
  [ -n "$entry" ] || return 0
  IFS=, read -r -a paths <<<"${entry#*$'\t'}"
  for p in "${paths[@]}"; do
    if [ "${p##*/}" = "$2" ]; then
      printf '%s\n' "$p"
      return 0
    fi
  done
}

# config_value_given <key>: succeeds when a --set names the key and sets GIVEN_VALUE to the value of the last one.
config_value_given() {
  local kv rc=1
  GIVEN_VALUE=""
  for kv in "${CONFIG_VALUES[@]}"; do
    if [ "${kv%%=*}" = "$1" ]; then
      GIVEN_VALUE=${kv#*=}
      rc=0
    fi
  done
  return "$rc"
}

# config_check: runs `config check --format tsv` and stores its findings in CHECK_OUT, one line each: "invalid TAB key TAB reason" or
# "missing TAB key TAB default TAB prompt". Exit 0 (none) and 3 (some) are answers, any other code is a step failure.
config_check() {
  local rc=0
  CHECK_OUT=$("$(binary_path)" config check --format tsv </dev/null) || rc=$?
  case $rc in
  0 | 3) ;;
  *) die "$EXIT_FAILED" "aidevassist config check failed (exit $rc)" ;;
  esac
}

# configure_repair: the daemon and `config show` refuse a file with an unknown or invalid key, so these go first. A key named by --set gets
# that value; the others are listed and removed after one question (--yes removes without asking, but never a data_classes key: it exits 3). A declined removal, or no terminal
# without --yes, exits 3 and removes nothing. Only keys `config check` calls invalid are removed.
configure_repair() {
  local line key rest i hint keys=() reasons=()
  config_check
  while IFS= read -r line; do
    case $line in invalid$'\t'*) ;; *) continue ;; esac
    rest=${line#*$'\t'}
    key=${rest%%$'\t'*}
    if config_value_given "$key"; then
      config_set_raw "$key" "$GIVEN_VALUE" || die "$EXIT_USAGE" "--set $key=$GIVEN_VALUE: $CONFIG_ERROR"
      CONFIG_CHANGED=1
      log "  $key replaced by --set"
      continue
    fi
    keys+=("$key")
    reasons+=("${rest#*$'\t'}")
  done <<<"$CHECK_OUT"
  [ ${#keys[@]} -gt 0 ] || return 0
  log "  The configuration file has keys this version does not accept:"
  for i in "${!keys[@]}"; do log "    ${keys[i]}: ${reasons[i]}"; done
  for i in "${!keys[@]}"; do
    case ${keys[i]} in data_classes | data_classes.*) ;; *) continue ;; esac
    if [ "$ASSUME_YES" = 1 ]; then
      # `config set` refuses a key outside the schema, and a key below a scalar data_classes.
      case ${reasons[i]}:${keys[i]} in
      'unknown key:data_classes') hint="remove it with aidevassist config unset data_classes, then set data_classes.c2 or data_classes.c3 with aidevassist config set" ;;
      'unknown key:'*) hint="set data_classes.c2 or data_classes.c3 with aidevassist config set and remove this one with aidevassist config unset ${keys[i]}" ;;
      *) hint="correct it with aidevassist config set or pass --set ${keys[i]}=value" ;;
      esac
      die "$EXIT_CONFIG" "${keys[i]} is invalid (${reasons[i]}); --yes does not remove it, because that lifts a confidentiality restriction; $hint"
    fi
    log "  Removing ${keys[i]} lifts its confidentiality restriction: files it covers may be sent to other recipients."
  done
  if [ "$ASSUME_YES" != 1 ] && ! have_tty; then
    die "$EXIT_CONFIG" "invalid configuration keys: ${keys[*]} (run the installer in a terminal or with --yes to remove them, or repair them with aidevassist config set or aidevassist config unset)"
  fi
  ask_yes_no "Remove them? Removed settings fall back to their defaults." ||
    die "$EXIT_CONFIG" "the daemon does not start with these keys: ${keys[*]}; repair them with aidevassist config set or aidevassist config unset"
  for key in "${keys[@]}"; do
    mark_restart
    CONFIG_ERROR=$("$(binary_path)" config unset "$key" </dev/null 2>&1) || die "$EXIT_FAILED" "config unset $key failed: $CONFIG_ERROR"
    CONFIG_CHANGED=1
    log "  removed $key"
  done
  config_check
  case $'\n'$CHECK_OUT in *$'\n'invalid$'\t'*) die "$EXIT_FAILED" "aidevassist config check still reports invalid keys" ;; esac
}

# configure_tools: writes the paths of the tools in the installed-tools log. A key named by --set wins; a path that is not executable
# is skipped with a warning; explore.bin.npx is skipped without a message when the binary does not know the key. Then every key of
# CONFIG_PATH_KEYS that is still unset (not given, not in the log, not set in the configuration file, known to the binary) gets the
# absolute path of `command -v <command>` when it resolves to an executable file.
configure_tools() {
  local row tool file key path cmd
  for row in "${CONFIG_TOOL_KEYS[@]}"; do
    IFS='|' read -r tool file key <<<"$row"
    path=$(logged_path "$tool" "$file")
    [ -n "$path" ] || continue
    if config_value_given "$key"; then continue; fi
    if [ ! -x "$path" ]; then
      warn "$path is not executable; $key is not set"
      continue
    fi
    if [ "$key" = explore.bin.npx ] && ! config_entry "$key"; then continue; fi
    config_put "$key" "$path" || die "$EXIT_FAILED" "config set $key failed: $CONFIG_ERROR"
  done
  for row in "${CONFIG_PATH_KEYS[@]}"; do
    IFS='|' read -r cmd key <<<"$row"
    if config_value_given "$key"; then continue; fi
    config_entry "$key" || continue
    if [ "$ENTRY_SOURCE" = daemon ]; then continue; fi
    path=$(command -v "$cmd" 2>/dev/null) || continue
    case $path in /*) ;; *) continue ;; esac
    [ -x "$path" ] || continue
    config_set_raw "$key" "$path" || die "$EXIT_FAILED" "config set $key failed: $CONFIG_ERROR"
  done
}

# config_unset_key <key>: succeeds when the binary knows the key and neither the file nor a --set has a value for it.
config_unset_key() {
  if config_value_given "$1"; then return 1; fi
  config_entry "$1" || return 1
  [ "$ENTRY_SOURCE" != daemon ]
}

# configure_opencode: without Claude Code the default backends cannot work. Offers opencode for the keys of CHILD_KEYS that are
# still open; the provider of the chosen model then gets code, so only a typed yes switches them, never --yes. Otherwise it prints
# the commands. configure_missing asks for the model.
configure_opencode() {
  local key open=()
  if have_claude || ! have_opencode || ! config_entry loop.opencode_run.model; then return 0; fi
  for key in "${CHILD_KEYS[@]}"; do
    if config_unset_key "$key"; then open+=("$key"); fi
  done
  [ ${#open[@]} -gt 0 ] || return 0
  if ask_opt_in "Claude Code is not installed. Let opencode do the child work? Code then goes to the provider of the model you choose."; then
    for key in "${open[@]}"; do
      config_set_raw "$key" opencode_run || die "$EXIT_FAILED" "config set $key failed: $CONFIG_ERROR"
    done
    return 0
  fi
  log "  Claude Code is not installed. To let opencode do its work, run (child work fails until then):"
  for key in "${open[@]}"; do log "    aidevassist config set $key opencode_run"; done
  for key in loop.opencode_run.model advise.opencode_run.model; do
    if config_unset_key "$key"; then log "    aidevassist config set $key <provider/model>"; fi
  done
}

# configure_values: passes every --set key=value to `config set`; the binary alone judges the value (every failure is a usage error).
configure_values() {
  local kv
  for kv in "${CONFIG_VALUES[@]}"; do
    config_put "${kv%%=*}" "${kv#*=}" || die "$EXIT_USAGE" "--set $kv: $CONFIG_ERROR"
  done
}

# ask_value <key> <default> <prompt>: asks on the terminal until the binary accepts the answer. Enter takes the default (the prompt
# text comes from the binary, this adds only the default); an empty answer without a default and a rejected value are asked again.
# There is no decline: Ctrl-C aborts and a re-run continues, because every step is idempotent.
ask_value() {
  local key=$1 default=$2 prompt=$3 answer
  while :; do
    printf '%s%s: ' "$prompt" "${default:+ [$default]}" >/dev/tty
    read -r answer </dev/tty || die "$EXIT_CONFIG" "no answer for $key; pass --set $key=value"
    answer=${answer:-$default}
    [ -n "$answer" ] || continue
    if config_set_raw "$key" "$answer"; then return 0; fi
    printf '%s\n' "$CONFIG_ERROR" >/dev/tty
  done
}

# configure_missing: loops over the "missing TAB key TAB default TAB prompt" lines of config_check until there is none; each round is a
# question round. A line of any other kind is a step failure. Without --yes and without a terminal it dies before
# asking anything and lists every key of the round. A key that is still reported after its config set is a failure (progress guard).
configure_missing() {
  local asked=" " round line key rest default prompt keys=()
  while :; do
    config_check
    [ -n "$CHECK_OUT" ] || return 0
    keys=()
    while IFS= read -r line; do
      case $line in missing$'\t'*) ;; *) die "$EXIT_FAILED" "unexpected output of aidevassist config check: $line" ;; esac
      rest=${line#*$'\t'}
      keys+=("${rest%%$'\t'*}")
    done <<<"$CHECK_OUT"
    if [ "$ASSUME_YES" != 1 ] && ! have_tty; then
      die "$EXIT_CONFIG" "configuration values are missing: ${keys[*]} (pass --set key=value for each, or run the installer in a terminal)"
    fi
    round=" "
    while IFS= read -r line; do
      rest=${line#*$'\t'}
      key=${rest%%$'\t'*}
      case $round in *" $key "*) continue ;; esac
      rest=${rest#*$'\t'}
      default=${rest%%$'\t'*}
      prompt=${rest#*$'\t'}
      case $asked in *" $key "*) die "$EXIT_FAILED" "config set $key did not satisfy config check" ;; esac
      if [ "$ASSUME_YES" = 1 ]; then
        [ -n "$default" ] || die "$EXIT_CONFIG" "no default for $key; pass --set $key=value"
        config_set_raw "$key" "$default" || die "$EXIT_FAILED" "default for $key rejected: $CONFIG_ERROR"
      else
        ask_value "$key" "$default" "$prompt"
      fi
      round+="$key "
    done <<<"$CHECK_OUT"
    asked+=${round# }
  done
}

# configure: repairs a file the binary refuses, writes tool paths and --set values through the binary and asks for or defaults the keys
# `config check` still reports. The first `config show` snapshot is possible only after the repair, so the summary reports a change when the
# repair changed the file or the snapshots differ. Every step is idempotent: a second run writes nothing. start_units restarts the daemon.
configure() {
  local before after marker due=0
  log "Configuration:"
  CONFIG_CHANGED=0
  marker=$(restart_marker)
  if [ -e "$marker" ]; then due=1; fi
  configure_repair
  before=$(config_snapshot)
  configure_tools
  configure_opencode
  configure_values
  configure_missing
  after=$(config_snapshot)
  if [ "$after" != "$before" ]; then CONFIG_CHANGED=1; fi
  if [ "$CONFIG_CHANGED" = 1 ]; then
    log "  configuration updated"
    record_step config updated
  else
    # config_set_raw marks before it writes; a write that changed nothing needs no restart.
    if [ "$due" = 0 ]; then rm -f -- "$marker"; fi
    log "  configuration unchanged"
    record_step config unchanged
  fi
}

# warm_lsp: `aidevassist lsp warm` fills the caches the language servers start from (npx, and Go's build cache for gopls). Skipped for --no-plugin, without npx (neither
# ~/.local/bin/npx nor npx in PATH) and when `config show` has no explore.bin.npx (a binary without the key). Exit 2 means the binary has
# no such subcommand (skipped); any other failure, including the 300 s timeout (124), only warns. It never fails the installation.
# npx is a script with `#!/usr/bin/env node`, and this script's PATH lacks ~/.local/bin, so it runs with it prepended.
warm_lsp() {
  local bin rc=0
  if [ "$INSTALL_PLUGIN" != 1 ] ||
    { [ ! -x "$HOME/.local/bin/npx" ] && ! command -v npx >/dev/null 2>&1; } ||
    ! config_entry explore.bin.npx; then
    record_step "language servers" skipped
    return 0
  fi
  log "Language servers: warming their caches (up to 5 minutes)"
  bin=$(binary_path)
  PATH="$HOME/.local/bin:$PATH" timeout 300 "$bin" lsp warm </dev/null || rc=$?
  case $rc in
  0)
    log "  language servers warmed"
    record_step "language servers" warmed
    ;;
  2) record_step "language servers" skipped ;;
  *)
    warn "language servers will be downloaded on first use"
    record_step "language servers" failed
    ;;
  esac
}

# print_summary: the "Summary:" block with one row per recorded step.
print_summary() {
  local entry
  log ""
  log "Summary:"
  for entry in "${SUMMARY[@]}"; do
    printf '  %-18s %s\n' "${entry%%$'\t'*}" "${entry#*$'\t'}"
  done
}

# verify: the last step. Prints the installed version, requires the daemon to answer on its socket within 10 s (socket activation
# starts it with this call), shows `doctor` for information, then prints the PATH hint, the per-step summary and the next steps.
# A plugin step that failed (PLUGIN_RETRY) ends the run here with exit 1, after everything was printed.
verify() {
  local bin v err nl=$'\n' no_path=0
  bin=$(binary_path)
  v=$(binary_version "$bin")
  [ -n "$v" ] || die "$EXIT_FAILED" "the installed aidevassist does not report a version"
  log "aidevassist $v"
  err=$(timeout 10 "$bin" cli health </dev/null 2>&1 >/dev/null) ||
    die "$EXIT_FAILED" "aidevassist did not answer on its socket: $err${nl}  systemctl --user status aidevassist.socket${nl}  journalctl --user-unit aidevassist -n 20"
  "$bin" doctor </dev/null || warn "doctor reported problems (informational, the installation is complete)"
  case ":$PATH:" in *":$HOME/.local/bin:"*) ;; *) no_path=1 ;; esac
  if [ "$no_path" = 1 ]; then log "$HOME/.local/bin is not in your PATH, so new shells will not find aidevassist"; fi
  print_summary
  log ""
  log "Next steps:"
  if [ -n "$PLUGIN_RETRY" ]; then
    log "  - Repeat the plugin step: $PLUGIN_RETRY"
  elif [ "$PLUGIN_ACTION" != skip ]; then
    log "  - Restart Claude Code to load the plugin"
  fi
  if have_claude; then log "  - Run claude and log in if you have not done so yet"; fi
  if [ "$no_path" = 1 ]; then log "  - Add ~/.local/bin to your PATH: export PATH=\"\$HOME/.local/bin:\$PATH\""; fi
  [ -z "$PLUGIN_RETRY" ] || exit "$EXIT_FAILED"
}

# drop_log_entry <tool>: removes the tool's line from the installed-tools log (temporary file in the same directory, then mv -f);
# no log, no change.
drop_log_entry() {
  local log tmp
  log=$(tools_log)
  [ -f "$log" ] || return 0
  tmp=$(mktemp "${log%/*}/.installed-tools.XXXXXX")
  log_without "$1" >"$tmp"
  mv -f "$tmp" "$log"
}

# user_manager_reachable: the systemd user manager answers.
user_manager_reachable() {
  command -v systemctl >/dev/null 2>&1 && systemctl --user show-environment >/dev/null 2>&1
}

# remove_units: stops and disables the units, removes the unit files and drops the units line of the log. Every systemctl call is
# guarded per unit so that a half-removed installation still succeeds. A dangling socket link cannot be disabled: systemd may still
# hold the socket, so it is only stopped, and the enable link is removed here. Without a reachable user manager the files are removed
# with a warning. Nothing to do (no unit file) is recorded as absent.
remove_units() {
  local dir path wants reachable=0
  if [ ${#RM_UNITS[@]} -eq 0 ]; then
    record_step units absent
    return 0
  fi
  dir=$(units_dir)
  if user_manager_reachable; then
    reachable=1
    if [ -e "$dir/aidevassist.socket" ]; then
      user_systemctl disable --now aidevassist.socket
    elif [ -L "$dir/aidevassist.socket" ] && systemctl --user is-active --quiet aidevassist.socket </dev/null; then
      user_systemctl stop aidevassist.socket
    fi
    if systemctl --user is-active --quiet aidevassist.service </dev/null; then user_systemctl stop aidevassist.service; fi
  else
    warn "systemd user manager not reachable: unit files are removed without stopping the daemon"
  fi
  for path in "${RM_UNITS[@]}"; do
    rm -f -- "$path" || die "$EXIT_FAILED" "could not remove $path"
  done
  # normally gone after disable; if it stayed, a later installation would take the socket for enabled
  wants="$dir/sockets.target.wants/aidevassist.socket"
  rm -f -- "$wants" || die "$EXIT_FAILED" "could not remove $wants"
  if [ "$reachable" = 1 ]; then user_systemctl daemon-reload; fi
  drop_log_entry units
  record_step units removed
}

# logged_paths: every path of every line of the installed-tools log except the units line (the units step owns those), one per
# line. Line rules as in log_entry: three non-empty fields, no tab in the paths; other lines count as absent.
logged_paths() {
  local log line t v p rest path paths=() tab=$'\t'
  log=$(tools_log)
  [ -f "$log" ] || return 0
  while IFS= read -r line; do
    case $line in *"$tab"*"$tab"*) ;; *) continue ;; esac
    t=${line%%"$tab"*}
    rest=${line#*"$tab"}
    v=${rest%%"$tab"*}
    p=${rest#*"$tab"}
    [ "$t" != units ] || continue
    if [ -z "$t" ] || [ -z "$v" ] || [ -z "$p" ]; then continue; fi
    case $p in *"$tab"*) continue ;; esac
    IFS=, read -r -a paths <<<"$p"
    for path in "${paths[@]}"; do
      if [ -n "$path" ]; then printf '%s\n' "$path"; fi
    done
  done <"$log"
}

# purge_path_ok <path>: a logged path may be removed only where the installer writes tools: $HOME/.local/bin/<name> or
# $HOME/.local/share/aidevassist/tools/node-<x>, no further components, no "..", never the bin directory itself.
purge_path_ok() {
  local bin="$HOME/.local/bin" tools="$HOME/.local/share/aidevassist/tools"
  case $1 in
  *..*) return 1 ;;
  "$bin"/.) return 1 ;;
  "$bin"/*/*) return 1 ;;
  "$bin"/?*) return 0 ;;
  "$tools"/node-*/*) return 1 ;;
  "$tools"/node-*) return 0 ;;
  *) return 1 ;;
  esac
}

# purge_config_dir: the daemon's configuration directory; follows XDG_CONFIG_HOME.
purge_config_dir() { printf '%s\n' "${XDG_CONFIG_HOME:-$HOME/.config}/aidevassist"; }

# plan_purge: adds the existing logged tool paths and the existing configuration and state directories to the plan. A logged path
# outside the install places and a relative directory are left alone with a warning.
plan_purge() {
  local path dir logged
  logged=$(logged_paths) || die "$EXIT_FAILED" "could not read the installed-tools log; nothing was removed"
  while IFS= read -r path; do
    [ -n "$path" ] || continue
    if ! purge_path_ok "$path"; then
      warn "$path is listed in the installed-tools log but not where this script installs tools; it is left alone"
      continue
    fi
    if [ -e "$path" ] || [ -L "$path" ]; then RM_TOOLS+=("$path"); fi
  done <<<"$logged"
  for dir in "$(purge_config_dir)" "$(state_dir)"; do
    case $dir in
    /?*) ;;
    *)
      warn "$dir is not an absolute path; it is left alone"
      continue
      ;;
    esac
    if [ -e "$dir" ] || [ -L "$dir" ]; then RM_DIRS+=("$dir"); fi
  done
}

# remove_dir <step name> <dir>: removes the directory when the plan lists it, then records the step.
remove_dir() {
  local name=$1 dir=$2 planned
  for planned in "${RM_DIRS[@]}"; do
    if [ "$planned" = "$dir" ]; then
      rm -rf -- "$dir" || die "$EXIT_FAILED" "could not remove $dir"
      record_step "$name" removed
      return 0
    fi
  done
  record_step "$name" absent
}

# purge: --purge. The logged tool paths first (each re-checked right before its removal), then the configuration directory, then
# the state directory, which holds the log, so the log goes last.
purge() {
  local path
  for path in "${RM_TOOLS[@]}"; do
    if ! purge_path_ok "$path"; then
      warn "$path is not where this script installs tools; it is left alone"
      continue
    fi
    if [ -e "$path" ] || [ -L "$path" ]; then
      rm -rf -- "$path" || die "$EXIT_FAILED" "could not remove $path"
    fi
  done
  if [ ${#RM_TOOLS[@]} -gt 0 ]; then record_step tools removed; else record_step tools absent; fi
  remove_dir config "$(purge_config_dir)"
  remove_dir state "$(state_dir)"
}

# plan_uninstall: fills the RM_* globals from what exists on disk; writes nothing.
plan_uninstall() {
  local dir unit bin listed=0
  RM_BINARY=0
  RM_PLUGIN=0
  RM_OPENCODE=0
  RM_UNITS=()
  RM_DIRS=()
  RM_TOOLS=()
  PLUGIN_NOTE=""
  PLUGIN_UNKNOWN=0
  dir=$(units_dir)
  for unit in aidevassist.socket aidevassist.service; do
    if [ -e "$dir/$unit" ] || [ -L "$dir/$unit" ]; then RM_UNITS+=("$dir/$unit"); fi
  done
  bin=$(binary_path)
  if [ -e "$bin" ] || [ -L "$bin" ]; then RM_BINARY=1; fi
  if command -v claude >/dev/null 2>&1; then
    plugin_installed || listed=$?
    case $listed in
    0) RM_PLUGIN=1 ;;
    2)
      PLUGIN_UNKNOWN=1
      PLUGIN_NOTE="claude plugin list failed: the plugin is left alone"
      ;;
    esac
  else
    PLUGIN_NOTE="claude not found: the plugin is left alone"
  fi
  dir=$(opencode_plugin_dir)
  if [ -e "$dir" ] || [ -L "$dir" ]; then RM_OPENCODE=1; fi
  if [ "$PURGE" = 1 ]; then plan_purge; fi
}

# nothing_to_remove: succeeds when the plan is empty.
nothing_to_remove() {
  [ "$RM_BINARY" = 0 ] || return 1
  [ "$RM_PLUGIN" = 0 ] || return 1
  [ "$RM_OPENCODE" = 0 ] || return 1
  [ ${#RM_UNITS[@]} -eq 0 ] || return 1
  [ ${#RM_TOOLS[@]} -eq 0 ] || return 1
  [ ${#RM_DIRS[@]} -eq 0 ] || return 1
  return 0
}

# show_plan: prints everything that the removal will delete, one item per line, and why the plugin is left alone.
show_plan() {
  local item
  log "Will remove:"
  for item in "${RM_UNITS[@]}"; do log "  $item"; done
  if [ "$RM_BINARY" = 1 ]; then log "  $(binary_path)"; fi
  if [ "$RM_PLUGIN" = 1 ]; then log "  Claude Code plugin $PLUGIN_ID"; fi
  if [ "$RM_OPENCODE" = 1 ]; then log "  $(opencode_plugin_dir)"; fi
  for item in "${RM_TOOLS[@]}"; do log "  $item"; done
  for item in "${RM_DIRS[@]}"; do log "  $item"; done
  if [ -n "$PLUGIN_NOTE" ]; then log "Note: $PLUGIN_NOTE"; fi
}

# remove_binary: removes ~/.local/bin/aidevassist when the plan lists it.
remove_binary() {
  local path
  path=$(binary_path)
  if [ "$RM_BINARY" = 1 ]; then
    rm -f -- "$path" || die "$EXIT_FAILED" "could not remove $path"
    record_step aidevassist removed
  else
    record_step aidevassist absent
  fi
}

# remove_plugin: `claude plugin uninstall` when the plan lists the plugin (a failure ends the run with exit 1: the units and the
# binary are already gone and a rerun retries only the plugin); skipped when claude is missing or cannot list its plugins, absent when it is not listed.
# The marketplace stays.
remove_plugin() {
  if [ "$RM_PLUGIN" = 1 ]; then
    claude plugin uninstall "$PLUGIN_ID" </dev/null || die "$EXIT_FAILED" "claude plugin uninstall $PLUGIN_ID failed"
    record_step plugin removed
  elif [ -n "$PLUGIN_NOTE" ]; then
    record_step plugin skipped
  else
    record_step plugin absent
  fi
}

# remove_opencode_plugin: removes the directory of the opencode plugin when the plan lists it; no row otherwise. The entry in
# opencode's configuration is the user's.
remove_opencode_plugin() {
  local dir
  [ "$RM_OPENCODE" = 1 ] || return 0
  dir=$(opencode_plugin_dir)
  rm -rf -- "$dir" || die "$EXIT_FAILED" "could not remove $dir"
  record_step "opencode plugin" removed
  log "Remove the entry \"$dir\" from plugins in the configuration of opencode"
}

# check_plugin_unknown: ends the uninstall with a warning and exit 1 when `claude plugin list` failed: the plugin may still be installed.
check_plugin_unknown() {
  [ "$PLUGIN_UNKNOWN" = 1 ] || return 0
  warn "claude plugin list failed, so the plugin may still be installed; remove it by hand: claude plugin uninstall $PLUGIN_ID"
  exit "$EXIT_FAILED"
}

# uninstall_hints: what stays behind.
uninstall_hints() {
  log ""
  if [ "$PURGE" != 1 ]; then log "Kept: configuration, state and installed tools (--purge removes them)"; fi
  log "The npm cache of the language servers (default ~/.npm/_npx) is shared and kept; remove it with: rm -rf ~/.npm/_npx"
}

# uninstall: --uninstall. One plan, one confirmation (--yes skips it; no terminal without --yes and a declined answer exit 64
# before anything is removed), then the steps. An empty plan is success (a second run changes nothing).
# An unknown plugin state is reported last, with exit 1; a rerun then removes only the plugin.
uninstall() {
  check_user
  plan_uninstall
  if nothing_to_remove; then
    check_plugin_unknown
    log "Nothing to remove."
    return 0
  fi
  show_plan
  if [ "$ASSUME_YES" != 1 ]; then
    have_tty || die "$EXIT_USAGE" "no terminal to confirm the removal; run with --yes to remove without asking"
    ask_yes_no "Remove all of this?" || die "$EXIT_USAGE" "nothing was removed"
  fi
  remove_units
  remove_binary
  remove_plugin
  remove_opencode_plugin
  if [ "$PURGE" = 1 ]; then purge; fi
  print_summary
  uninstall_hints
  check_plugin_unknown
}

main() {
  parse_args "$@"
  if [ "$UNINSTALL" = 1 ]; then
    uninstall
    return 0
  fi
  preflight
  check_tools
  decide_plugin
  resolve_version
  fetch_release
  check_units
  fetch_tools
  install_tools
  install_binary
  install_units
  configure
  start_units
  warm_lsp
  install_plugin
  install_opencode_plugin
  verify
}

main "$@"
