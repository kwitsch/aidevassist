#!/usr/bin/env bash
# Usage: pin-update.sh <rg|node|codebase-memory-mcp|gitleaks> [install.sh]   (default: install/install.sh)
# Moves the pin of one tool to the newest eligible release: stable, at least 7 days old, higher than the current pin; node only
# from the LTS releases of its pinned major. Both archives are downloaded (never unpacked) and their sha256 must match the
# checksum file of the release. Prints `<old version> <new version> <release page URL>` when the file was changed and nothing
# when no update is due. Errors: ::error:: on stderr, exit 1, file untouched.
# Needs curl, jq and, except for node, gh with GH_TOKEN.
set -euo pipefail

tool=${1:?usage: pin-update.sh <tool> [install.sh]}
script=${2:-install/install.sh}

fail() {
  printf '::error::%s: %s\n' "$tool" "$*" >&2
  exit 1
}

# sums: name of the checksum file in the directory of the archive; @file@ and @version@ are filled in below
case $tool in
node) key=NODE repo=nodejs/node prefix=v sums='SHASUMS256.txt' ;;
rg) key=RG repo=BurntSushi/ripgrep prefix='' sums='@file@.sha256' ;;
codebase-memory-mcp) key=CBM repo=DeusData/codebase-memory-mcp prefix=v sums='checksums.txt' ;;
gitleaks) key=GITLEAKS repo=gitleaks/gitleaks prefix=v sums='gitleaks_@version@_checksums.txt' ;;
*) fail "unknown tool" ;;
esac

# shellcheck disable=SC2016 # the literal last line of install.sh, not an expansion
if [ "$(tail -n 1 "$script")" != 'main "$@"' ]; then
  fail "$script: last line is not main \"\$@\"; refusing to source it"
fi
current=$(sed -n -E "s/^readonly PIN_${key}_VERSION=\"([0-9]+\.[0-9]+\.[0-9]+)\"\$/\1/p" "$script")
[[ "$current" =~ ^[0-9]+\.[0-9]+\.[0-9]+$ ]] || fail "$script: no line readonly PIN_${key}_VERSION=\"X.Y.Z\""

dir=$(mktemp -d)
trap 'rm -rf "$dir"' EXIT
copy="$dir/install.sh"

fetch() { curl -fsSL --proto '=https' --tlsv1.2 --retry 3 -o "$2" "$1" </dev/null; }

# The age of a GitHub release counts from its last change: publication or a replaced asset. The node index only has a date.
cutoff=$(date -u -d '7 days ago' +%Y-%m-%dT%H:%M:%SZ)
if [ "$tool" = node ]; then
  index=https://nodejs.org/dist/index.json
  fetch "$index" "$dir/releases.json" || fail "cannot load $index"
  jq -r --arg cutoff "$cutoff" --arg major "${current%%.*}" \
    '.[] | select(.lts != false and (.version | startswith("v" + $major + ".")) and (.date + "T23:59:59Z") <= $cutoff) | .version' \
    "$dir/releases.json" >"$dir/tags" || fail "cannot read $index"
else
  gh api "repos/$repo/releases?per_page=100" >"$dir/releases.json" || fail "cannot load the releases of $repo"
  jq -r --arg cutoff "$cutoff" \
    '.[] | select((.draft or .prerelease) | not) | select(([.published_at] + [.assets[].updated_at] | max) <= $cutoff) | .tag_name' \
    "$dir/releases.json" >"$dir/tags" || fail "cannot read the releases of $repo"
fi
new=$(sed -n -E 's/^v?([0-9]+\.[0-9]+\.[0-9]+)$/\1/p' "$dir/tags" | sort -V | tail -n 1)
[ -n "$new" ] || fail "no eligible release found"
if [ "$(printf '%s\n' "$current" "$new" | sort -V | tail -n 1)" = "$current" ]; then exit 0; fi

# set_pin <VERSION|SHA256_AMD64|SHA256_ARM64> <value>: replaces one pin line of the copy.
set_pin() {
  local line="readonly PIN_${key}_$1=\"$2\""
  sed -i -E "s/^readonly PIN_${key}_$1=\"[^\"]*\"\$/$line/" "$copy"
  grep -qxF -- "$line" "$copy" || fail "$script: cannot set PIN_${key}_$1"
}

# archive_url <arch>: the URL tool_source of the copy gives for the new version; a subshell, because the copy is sourced.
archive_url() (
  # shellcheck source=/dev/null # install.sh without its last line only sets constants and defines functions
  source <(sed '$d' "$copy")
  # shellcheck disable=SC2034 # ARCH is read by the sourced tool_source
  ARCH=$1
  tool_source "$tool"
  printf '%s\n' "$SRC_URL"
)

cp -- "$script" "$copy"
set_pin VERSION "$new"
for arch in amd64 arm64; do
  url=$(archive_url "$arch") || fail "$arch: no archive URL"
  file=${url##*/}
  name=${sums//@file@/"$file"}
  sums_url="${url%/*}/${name//@version@/"$new"}"
  fetch "$url" "$dir/archive" || fail "$arch: download of $url failed"
  fetch "$sums_url" "$dir/sums" || fail "$arch: download of $sums_url failed"
  actual=$(sha256sum <"$dir/archive")
  actual=${actual%% *}
  expected=$(awk -v f="$file" '$2 == f || $2 == "*" f { print $1 }' "$dir/sums")
  [ -n "$expected" ] || fail "$arch: $sums_url has no entry for $file (sha256 $actual)"
  [ "$actual" = "$expected" ] || fail "$arch: sha256 of $file is $actual, $sums_url says $expected"
  set_pin "SHA256_${arch^^}" "$actual"
done

cat -- "$copy" >"$script" # not mv: keeps the mode
printf '%s %s https://github.com/%s/releases/tag/%s%s\n' "$current" "$new" "$repo" "$prefix" "$new"
