#!/usr/bin/env bash
# Usage: changed-plugins.sh <from> <to>   (run in a checkout of <to>)
# Prints the plugin dirs (plugins/<name>) whose files changed between the two commits. Used by pr.yml and release.yml.
set -euo pipefail
files=$(git diff --name-only "$1" "$2")
dirs=$(grep -E '^plugins/[^/]+/' <<<"$files" | cut -d/ -f1-2 || true)
sort -u <<<"$dirs" | while read -r d; do
  if [ -n "$d" ] && bash "$(dirname "$0")/is-plugin.sh" "$d"; then echo "$d"; fi
done
