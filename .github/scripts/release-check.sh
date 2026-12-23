#!/usr/bin/env bash
# Usage: bash .github/scripts/release-check.sh <vX.Y.Z|latest>   (in a checkout, on a CI machine only)
# Verifies the attestations of all files of a published release, then installs it the way the README says (curl | bash from
# GitHub) under the real systemd user manager of the machine, with Claude Code and the plugin from the marketplace, uses it,
# installs it again and removes it. It writes to $HOME and purges the configuration, so it refuses to run outside CI. Needs
# claude, curl, gh (with GH_TOKEN), git, jq and a running user manager.
set -euo pipefail

readonly VERSION=${1:?usage: release-check.sh <vX.Y.Z|latest>}
readonly BIN="$HOME/.local/bin/aidevassist"
readonly URL=https://github.com/kwitsch/aidevassist/releases/latest/download/install.sh
readonly REPO=kwitsch/aidevassist
# The last release without attestations; every later one must verify.
readonly LAST_UNATTESTED=v0.2.0

[ "${CI:-}" = true ] || {
  echo "release-check.sh changes \$HOME and only runs in CI" >&2
  exit 1
}

work=$(mktemp -d)

fail() {
  printf 'release check: %s\n' "$*" >&2
  systemctl --user status aidevassist.socket aidevassist.service --no-pager >&2 || true
  journalctl --user-unit aidevassist -n 50 --no-pager >&2 || true
  exit 1
}

# run <label> <install.sh args...>: pipes the published script into bash, as a user does, and keeps its output.
run() {
  local label=$1
  shift
  echo "== $label: install.sh $*"
  curl -fsSL "$URL" | bash -s -- "$@" >"$work/$label.out" 2>&1 || {
    cat -- "$work/$label.out"
    fail "$label failed"
  }
  cat -- "$work/$label.out"
}

# expect <label> <extended regex>: the output of the run has a matching line.
expect() { grep -Eq -- "$2" "$work/$1.out" || fail "$1: no line matches '$2'"; }

main_pid() { systemctl --user show aidevassist.service -p MainPID --value; }

echo "== user manager: $(systemctl --user is-system-running || true)"
[ ! -e "$BIN" ] || fail "$BIN exists already"

echo "== attestations"
tag=$VERSION
if [ "$tag" = latest ]; then
  tag=$(gh release view --repo "$REPO" --json tagName --jq .tagName) || fail "cannot resolve the latest release"
fi
[[ "$tag" =~ ^v[0-9]+(\.[0-9]+)+$ ]] || fail "$tag is no release version"
if [ "$(printf '%s\n' "$LAST_UNATTESTED" "$tag" | sort -V | tail -n 1)" = "$LAST_UNATTESTED" ]; then
  echo "skipped: $tag was released before attestations"
else
  gh release download "$tag" --repo "$REPO" --dir "$work/release" || fail "cannot download the files of $tag"
  for file in "$work"/release/*; do
    gh attestation verify "$file" --repo "$REPO" --signer-workflow "$REPO/.github/workflows/binary-release.yml" --source-ref "refs/tags/$tag" ||
      fail "${file##*/} of $tag has no valid attestation"
  done
fi

run install --version "$VERSION" --yes
expect install '^  aidevassist +installed$'
expect install '^  units +installed$'
expect install '^  plugin +installed$'

echo "== units"
systemctl --user is-active --quiet aidevassist.socket || fail "the socket is not active"
systemctl --user is-enabled --quiet aidevassist.socket || fail "the socket is not enabled"

echo "== doctor"
"$BIN" doctor || fail "doctor reported a failed check"

echo "== explore"
jq -n '{task: "release check", lenses: [
  {id: "text", kind: "text", query: "Mod entry of the plugin"},
  {id: "outline", kind: "outline", query: "register", at: {path: "plugins/aidevassist/src/mod/register.ts", line: 1}}]}' |
  "$BIN" cli explore --project "$PWD" >"$work/explore.json" || fail "explore failed"
jq -c '.lenses[] | [.id, .status, .backends, .gaps]' "$work/explore.json"
jq -e 'all(.lenses[]; .status == "resolved") and any(.lenses[]; .backends | index("lsp"))' "$work/explore.json" >/dev/null || fail "a lens is not resolved, or no language server answered"

echo "== Claude Code starts the MCP server of the installed plugin"
# Claude Code starts no server in a folder nobody has trusted; there is no command for it.
config="$HOME/.claude.json"
[ -f "$config" ] || echo '{}' >"$config"
jq --arg dir "$PWD" '.projects[$dir].hasTrustDialogAccepted = true' "$config" >"$work/claude.json"
cp -- "$work/claude.json" "$config"
claude mcp list | tee "$work/mcp.out"
grep -E 'aidevassist.*Connected' "$work/mcp.out" >/dev/null || fail "the MCP server of the plugin is not connected"

echo "== the daemon comes back after a crash"
pid=$(main_pid)
kill -9 "$pid"
"$BIN" cli health >/dev/null || fail "no answer after kill -9"
[ "$(main_pid)" != "$pid" ] || fail "the daemon was not replaced"

pid=$(main_pid)
run again --version "$VERSION" --yes
expect again '^  aidevassist +unchanged$'
expect again '^  units +unchanged$'
[ "$(main_pid)" = "$pid" ] || fail "the second installation restarted the daemon"

run uninstall --uninstall --purge --yes
[ ! -e "$BIN" ] || fail "$BIN is still there"
if systemctl --user cat aidevassist.socket >/dev/null 2>&1; then fail "the units are still there"; fi
if kill -0 "$pid" 2>/dev/null; then fail "the daemon is still running"; fi
[ ! -e "$HOME/.config/aidevassist" ] || fail "the configuration is still there"

rm -rf -- "$work"
echo "release check passed"
