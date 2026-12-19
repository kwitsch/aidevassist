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

# tool_state <command>: prints ok, missing or outdated.
tool_state() {
  local major
  command -v "$1" >/dev/null 2>&1 || {
    echo missing
    return
  }
  if [ "$1" = node ]; then
    major=$(node --version 2>/dev/null) || major=""
    major=${major#v}
    major=${major%%.*}
    case $major in "" | *[!0-9]*) major=0 ;; esac
    if [ "$major" -lt "$NODE_MIN_MAJOR" ]; then
      echo outdated
      return
    fi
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

# Prints the state of every tool, then offers to install what is missing. Fills TO_INSTALL.
check_tools() {
  local entry tool level installable state blocking=()
  TO_INSTALL=()
  log "Tools:"
  for entry in "${TOOLS[@]}"; do
    IFS='|' read -r tool level installable <<<"$entry"
    [ "$level" != base ] || continue
    if [ "$level" = plugin ] && [ "$INSTALL_PLUGIN" = 0 ]; then continue; fi
    state=$(tool_state "$tool")
    printf '  %-22s %-9s %s\n' "$tool" "$level" "$state"
    [ "$state" != ok ] || continue
    if [ "$installable" = yes ] && [ "$INSTALL_TOOLS" = 1 ] && ask_yes_no "Install $tool into ~/.local?"; then
      TO_INSTALL+=("$tool")
    elif [ "$level" = optional ]; then
      warn "$tool is $state; features that need it stay off"
    else
      blocking+=("$tool")
    fi
  done
  if [ ${#blocking[@]} -gt 0 ]; then die "$EXIT_MISSING_TOOL" "required tools are missing or outdated: ${blocking[*]}"; fi
}

# Updates the Claude Code plugin when it is installed, otherwise offers to install it. Claude Code itself must exist (preflight).
install_plugin() {
  [ "$INSTALL_PLUGIN" = 1 ] || return 0
  # claude reads stdin; in `curl | bash` that is the script itself
  if claude plugin list --json </dev/null | grep -Eq "\"id\"[[:space:]]*:[[:space:]]*\"$PLUGIN_ID\""; then
    log "Plugin $PLUGIN_ID is installed: updating (restart Claude Code to apply)"
    claude plugin update "$PLUGIN_ID" </dev/null
  elif ask_yes_no "Install the Claude Code plugin $PLUGIN_ID?"; then
    if ! claude plugin marketplace list --json </dev/null | grep -Eq "\"name\"[[:space:]]*:[[:space:]]*\"$MARKETPLACE_NAME\""; then
      claude plugin marketplace add "$MARKETPLACE_SOURCE" </dev/null
    fi
    claude plugin install "$PLUGIN_ID" </dev/null
  else
    log "Plugin $PLUGIN_ID: plugin not installed (run: claude plugin marketplace add $MARKETPLACE_SOURCE && claude plugin install $PLUGIN_ID)"
  fi
}

main() {
  parse_args "$@"
  preflight
  if [ "$UNINSTALL" = 1 ]; then die "$EXIT_NOT_IMPLEMENTED" "--uninstall is not implemented yet"; fi
  check_tools
  install_plugin
  # The remaining steps (tool installation, download and checksum verification, binary, units, configuration,
  # verification) follow with the installer milestone.
  die "$EXIT_NOT_IMPLEMENTED" "installing aidevassist $VERSION ($ARCH) is not implemented yet"
}

main "$@"
