#!/usr/bin/env bash
# Test stub for curl. Logs the URL to $STUB_DIR/curl.log and writes deterministic content: an archive holds its own URL, a
# checksum file is built from the archive URLs next to it. Line lists in $STUB_DIR: `fail` (URLs that cannot be loaded),
# `wrong` and `missing` (archive names with a wrong or no entry in the checksum file).
set -euo pipefail

args="$*"
url=${!#}
out=''
while [ $# -gt 0 ]; do
  if [ "$1" = -o ]; then out=$2; fi
  shift
done
echo "$url" >>"$STUB_DIR/curl.log"
if [ "$args" != "-fsSL --proto =https --tlsv1.2 --retry 3 -o $out $url" ]; then
  echo "stub curl: unexpected arguments: $args" >&2
  exit 2
fi

listed() { grep -qxF -- "$2" "$STUB_DIR/$1"; }

# sum <archive name> [marker]: the checksum line of an archive in the directory of the requested URL.
sum() {
  local hash
  if listed missing "$1"; then return 0; fi
  hash=$(printf '%s\n' "${url%/*}/$1" | sha256sum)
  hash=${hash%% *}
  if listed wrong "$1"; then hash=$(printf '0%.0s' {1..64}); fi
  printf '%s %s%s\n' "$hash" "${2:- }" "$1"
}

if listed fail "$url"; then exit 22; fi
case $url in
https://nodejs.org/dist/index.json) cat "$STUB_DIR/index.json" ;;
*/SHASUMS256.txt)
  name=${url%/*}
  name="node-${name##*/}-linux"
  sum "$name-x64.tar.xz"
  sum "$name-arm64.tar.xz"
  ;;
*.sha256)
  name=${url##*/}
  sum "${name%.sha256}"
  ;;
*/codebase-memory-mcp/*/checksums.txt)
  sum codebase-memory-mcp-linux-amd64-portable.tar.gz '*'
  sum codebase-memory-mcp-linux-arm64-portable.tar.gz '*'
  ;;
*/gitleaks_*_checksums.txt)
  name=${url##*/}
  name=${name%_checksums.txt}
  sum "${name}_linux_x64.tar.gz"
  sum "${name}_linux_arm64.tar.gz"
  ;;
*) printf '%s\n' "$url" ;;
esac >"$out"
