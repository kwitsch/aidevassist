#!/usr/bin/env bash
# Usage: pins.sh [install.sh]   (default: install/install.sh, relative to the current directory)
# Downloads every pinned tool archive of install.sh for amd64 and arm64 and compares its sha256 with the pin. URLs and hashes
# come from install.sh itself (TOOLS and tool_source), sourced without its last line `main "$@"`. Downloads go to a fresh
# temporary directory and are never unpacked. Prints `ok <tool> <arch> <file>` per match and a GitHub ::error:: annotation per
# mismatch or failed download; every archive is always tried. Exit 0: all match; 1: any failure.
set -euo pipefail

script=${1:-install/install.sh}
# shellcheck disable=SC2016 # the literal last line of install.sh, not an expansion
if [ "$(tail -n 1 "$script")" != 'main "$@"' ]; then
  echo "::error::$script: last line is not main \"\$@\"; refusing to source it"
  exit 1
fi
# shellcheck source=/dev/null # install.sh without its last line only sets constants and defines functions
source <(sed '$d' "$script")

dir=$(mktemp -d)
trap 'rm -rf "$dir"' EXIT
fail=0
for entry in "${TOOLS[@]}"; do
  IFS='|' read -r tool _ installable <<<"$entry"
  [ "$installable" = yes ] || continue
  # shellcheck disable=SC2034 # ARCH is read by the sourced tool_source
  for ARCH in amd64 arm64; do
    tool_source "$tool"
    if ! curl -fsSL --proto '=https' --tlsv1.2 --retry 3 -o "$dir/$SRC_FILE" "$SRC_URL" </dev/null; then
      echo "::error::$tool $ARCH: download of $SRC_URL failed"
      fail=1
      rm -f -- "$dir/$SRC_FILE"
      continue
    fi
    actual=$(sha256sum <"$dir/$SRC_FILE")
    actual=${actual%% *}
    if [ "$actual" = "$SRC_SHA256" ]; then
      echo "ok $tool $ARCH $SRC_FILE"
    else
      echo "::error::$tool $ARCH: sha256 $actual, pinned $SRC_SHA256 ($SRC_URL)"
      fail=1
    fi
    rm -f -- "$dir/$SRC_FILE"
  done
done
exit "$fail"
