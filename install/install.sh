#!/usr/bin/env bash
# aidevassist installer: guided, per-user installation into ~/.local without root.
#
#   curl -fsSL https://github.com/kwitsch/aidevassist/releases/latest/download/install.sh | bash
#   curl -fsSL .../install.sh | bash -s -- --version v0.2.0 --yes
#
# The whole script is wrapped in functions and started by the last line, so a truncated download runs nothing.
set -euo pipefail

readonly EXIT_MISSING_TOOL=2
readonly EXIT_USAGE=64
readonly EXIT_NOT_IMPLEMENTED=70
readonly NODE_MIN_MAJOR=26
readonly MARKETPLACE_NAME="kwitsch-plugins"
readonly MARKETPLACE_SOURCE="kwitsch/claude-plugins"
readonly PLUGIN_ID="aidevassist@$MARKETPLACE_NAME"

# Pins: upstream versions and sha256 of the linux archives; checked weekly by pins.yml (R3e).
readonly PIN_NODE_VERSION="26.15.1"
readonly PIN_RG_VERSION="16.0.0"
readonly PIN_CBM_VERSION="0.13.0"
readonly PIN_GITLEAKS_VERSION="8.30.1"

# Tools the stack needs: "<command>|<level>|<installable>".
#   level        base: needed by this script, never installed by it; required: the stack does not work without it;
#                plugin: required unless --no-plugin; node is plugin-level because only the plugin and npx-based language servers need it;
#                optional: only some features need it
#   installable  yes: the script can install it into ~/.local after asking; no: it only prints a hint
#                (claude is never installed: the script aborts when Claude Code is missing)
readonly TOOLS=(
  "curl|base|no"
  "tar|base|no"
  "sha256sum|base|no"
  "mktemp|base|no"
  "grep|base|no"
  "systemctl|base|no"
  "git|required|no"
  "rg|required|yes"
  "codebase-memory-mcp|required|yes"
  "claude|plugin|no"
  "node|plugin|yes"
  "gitleaks|optional|yes"
)

VERSION="latest"
ASSUME_YES=0
INSTALL_PLUGIN=1
INSTALL_TOOLS=1
UNINSTALL=0
PURGE=0
CONFIG_VALUES=()
TO_INSTALL=()
PLUGIN_ACTION=""

usage() {
  cat <<'EOF'
Usage: install.sh [options]

Installs aidevassist for the current user: binary in ~/.local/bin, systemd user units,
configuration in ~/.config/aidevassist and the Claude Code plugin. Never uses sudo.

Options:
  --version <tag>     install this release (default: latest)
  --yes               answer every question with yes, install missing tools without asking
  --set <key=value>   set a configuration value instead of being asked for it (repeatable)
  --no-plugin         do not install the Claude Code plugin (also skips node)
  --no-tools          never install missing tools
  --uninstall         remove units, binary and plugin
  --purge             with --uninstall: also remove configuration, state and tools this script installed
  -h, --help          show this help

Exit codes: 1 a step failed after installation started, 2 a required tool is missing or a download failed its checksum, 3 configuration values are missing, 64 usage error.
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
  rg) printf '%s\n' "$PIN_RG_VERSION" ;;
  codebase-memory-mcp) printf '%s\n' "$PIN_CBM_VERSION" ;;
  gitleaks) printf '%s\n' "$PIN_GITLEAKS_VERSION" ;;
  esac
}

# tools_log: path of the installed-tools log (one "tool<TAB>version<TAB>path[,path...]" line per tool this script installed).
tools_log() {
  printf '%s\n' "${XDG_STATE_HOME:-$HOME/.local/state}/aidevassist/installed-tools.tsv"
}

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

# tool_state <command>: prints ok, missing, outdated or update.
#   A tool in the installed-tools log is judged by the log: missing when a logged path is gone, ok at the pin,
#   otherwise update (still usable, the pin has moved on), except codebase-memory-mcp, which must match its pin (outdated).
#   Other tools are looked up in PATH; node must reach NODE_MIN_MAJOR, codebase-memory-mcp must report its pin.
tool_state() {
  local major entry path out logged=()
  entry=""
  if [ -n "$(pin_version "$1")" ]; then entry=$(log_entry "$1"); fi
  if [ -n "$entry" ]; then
    IFS=, read -r -a logged <<<"${entry#*$'\t'}"
    for path in "${logged[@]}"; do
      if [ ! -e "$path" ]; then
        echo missing
        return
      fi
    done
    if [ "${entry%%$'\t'*}" = "$(pin_version "$1")" ]; then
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

preflight() {
  local entry tool level missing=()
  detect_platform
  [ "$(id -u)" != 0 ] || die "$EXIT_USAGE" "do not run this script as root; it installs into your home directory"
  for entry in "${TOOLS[@]}"; do
    IFS='|' read -r tool level _ <<<"$entry"
    if [ "$level" = base ] && [ "$(tool_state "$tool")" != ok ]; then missing+=("$tool"); fi
  done
  if [ ${#missing[@]} -gt 0 ]; then die "$EXIT_MISSING_TOOL" "missing basic tools: ${missing[*]} (install them with your package manager)"; fi
  if [ "$INSTALL_PLUGIN" = 1 ] && [ "$(tool_state claude)" != ok ]; then
    die "$EXIT_MISSING_TOOL" "Claude Code is not installed; install it first (https://claude.com/claude-code) or run with --no-plugin"
  fi
  systemctl --user show-environment >/dev/null 2>&1 || die "$EXIT_MISSING_TOOL" "the systemd user manager is not reachable (systemctl --user)"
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
    if [ "$state" = update ]; then
      logged=$(log_entry "$tool")
      logged=${logged%%$'\t'*}
      if [ "$INSTALL_TOOLS" = 1 ] && ask_yes_no "Update $tool from $logged to $(pin_version "$tool")?"; then
        if plan_tool "$tool"; then continue; fi
        # A refused update is a failed plan, not a declined one: same rules as a missing tool.
        if [ "$level" = optional ]; then
          warn "$tool stays at $logged; the update was not planned"
        else
          blocking+=("$tool")
        fi
        continue
      fi
      log "keeping $tool $logged"
      continue
    fi
    if [ "$installable" = yes ] && [ "$INSTALL_TOOLS" = 1 ] && ask_yes_no "Install $tool $(pin_version "$tool") into ~/.local?" && plan_tool "$tool"; then
      continue
    elif [ "$level" = optional ]; then
      warn "$tool is $state; features that need it stay off"
    else
      blocking+=("$tool")
    fi
  done
  if [ ${#blocking[@]} -gt 0 ]; then die "$EXIT_MISSING_TOOL" "required tools are missing or outdated: ${blocking[*]}"; fi
}

# decide_plugin: decides before anything is written whether the plugin is updated, installed or skipped (PLUGIN_ACTION).
# Claude Code itself must exist (preflight).
decide_plugin() {
  [ "$INSTALL_PLUGIN" = 1 ] || {
    PLUGIN_ACTION=skip
    return 0
  }
  # claude reads stdin; in `curl | bash` that is the script itself
  if claude plugin list --json </dev/null | grep -Eq "\"id\"[[:space:]]*:[[:space:]]*\"$PLUGIN_ID\""; then
    PLUGIN_ACTION=update
  elif ask_yes_no "Install the Claude Code plugin $PLUGIN_ID?"; then
    PLUGIN_ACTION=install
  else
    PLUGIN_ACTION=skip
  fi
}

# install_plugin: carries out the decision of decide_plugin; runs last.
install_plugin() {
  [ "$INSTALL_PLUGIN" = 1 ] || return 0
  case $PLUGIN_ACTION in
  update)
    log "Plugin $PLUGIN_ID is installed: updating (restart Claude Code to apply)"
    claude plugin update "$PLUGIN_ID" </dev/null
    ;;
  install)
    if ! claude plugin marketplace list --json </dev/null | grep -Eq "\"name\"[[:space:]]*:[[:space:]]*\"$MARKETPLACE_NAME\""; then
      claude plugin marketplace add "$MARKETPLACE_SOURCE" </dev/null
    fi
    claude plugin install "$PLUGIN_ID" </dev/null
    ;;
  *)
    log "Plugin $PLUGIN_ID: plugin not installed (run: claude plugin marketplace add $MARKETPLACE_SOURCE && claude plugin install $PLUGIN_ID)"
    ;;
  esac
}

main() {
  parse_args "$@"
  preflight
  if [ "$UNINSTALL" = 1 ]; then die "$EXIT_NOT_IMPLEMENTED" "--uninstall is not implemented yet"; fi
  check_tools
  decide_plugin
  install_plugin
  # The remaining steps (tool installation, download and checksum verification, binary, units, configuration,
  # verification) follow with the installer milestone.
  die "$EXIT_NOT_IMPLEMENTED" "installing aidevassist $VERSION ($ARCH) is not implemented yet"
}

main "$@"
