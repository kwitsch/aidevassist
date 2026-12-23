#!/usr/bin/env bash
# Usage: pin-pr.sh <rg|node|codebase-memory-mcp|gitleaks>   (in the root of a checkout of main whose origin accepts pushes)
# Runs pin-update.sh for one tool in a temporary worktree and presents the result as a pull request: a new one from the branch
# pins/<tool>-<version>, or a further commit on the open one of the tool. Then starts pr.yml and pins.yml on the branch, because
# GitHub starts no pull request checks for events of GITHUB_TOKEN. A person reviews and merges; a pull request closed without a
# merge is not opened again for the same version. Needs git, jq, gh with GH_TOKEN, GITHUB_REPOSITORY and what pin-update.sh needs.
set -euo pipefail

tool=${1:?usage: pin-pr.sh <tool>}
repo=${GITHUB_REPOSITORY:?GITHUB_REPOSITORY is not set}
here=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
readonly BOT='github-actions[bot]'
readonly BOT_MAIL='41898282+github-actions[bot]@users.noreply.github.com'

fail() {
  printf '::error::%s: %s\n' "$tool" "$*" >&2
  exit 1
}

tree=$(mktemp -d)
cleanup() {
  rm -rf "$tree"
  git worktree prune
}
trap cleanup EXIT

# A fork can use the same branch name; its content must never be sourced, so only pull requests of this repository count.
pulls=$(gh pr list --state open --base main --limit 200 --json number,headRefName,isCrossRepository) || fail "cannot list the open pull requests"
pull=$(jq -r --arg head "pins/$tool-" \
  '[.[] | select(.isCrossRepository == false and (.headRefName | startswith($head)))][0] // empty | "\(.number) \(.headRefName)"' <<<"$pulls") ||
  fail "cannot read the open pull requests"
number=${pull%% *}
branch=${pull#* }

start=HEAD
if [ -n "$number" ]; then
  git fetch --quiet --depth 1 origin "refs/heads/$branch" || fail "cannot fetch $branch"
  start=FETCH_HEAD
fi
git worktree add --quiet --detach "$tree" "$start" || fail "cannot check out $start"

result=$(bash "$here/pin-update.sh" "$tool" "$tree/install/install.sh") || exit 1
if [ -z "$result" ]; then
  echo "$tool: up to date"
  exit 0
fi
read -r _ new page <<<"$result"

title="Installer: update the $tool pin to $new"
if [ -z "$number" ]; then
  branch="pins/$tool-$new"
  # An updated pull request keeps the branch name of its first version, so the title tells which version was rejected.
  known=$(gh pr list --state closed --base main --limit 1000 --json headRefName,title,state,isCrossRepository) || fail "cannot list the closed pull requests"
  closed=$(jq --arg head "pins/$tool-" --arg title "$title" \
    'any(.[]; .state == "CLOSED" and .isCrossRepository == false and (.headRefName | startswith($head)) and .title == $title)' <<<"$known") ||
    fail "cannot read the closed pull requests"
  if [ "$closed" = true ]; then
    echo "::notice::$tool $new: pull request was closed without a merge, not opened again"
    exit 0
  fi
fi

GIT_AUTHOR_NAME=$BOT GIT_AUTHOR_EMAIL=$BOT_MAIL GIT_COMMITTER_NAME=$BOT GIT_COMMITTER_EMAIL=$BOT_MAIL \
  git -C "$tree" commit --quiet -m "$title" -- install/install.sh || fail "cannot commit"

pushed=''
if [ -z "$number" ]; then
  pushed=$(git ls-remote origin "refs/heads/$branch") || fail "cannot read the branches of origin"
fi
# A branch without a pull request was pushed by an earlier run that could not open the pull request. Its hashes were true then;
# upstream may have replaced an archive since.
if [ -n "$pushed" ]; then
  git fetch --quiet --depth 1 origin "refs/heads/$branch" || fail "cannot fetch $branch"
  leftover=$(git show FETCH_HEAD:install/install.sh) || fail "cannot read install/install.sh of $branch"
  pins=$(git -C "$tree" show --format= --unified=0 HEAD -- install/install.sh | sed -n 's/^+\(readonly PIN_\)/\1/p')
  while IFS= read -r line; do
    grep -qxF -- "$line" <<<"$leftover" ||
      fail "the branch $branch of an earlier run holds other hashes than the release has now; look into it, then delete the branch"
  done <<<"$pins"
fi
body=$(
  cat <<EOF
Updates the pin of \`$tool\` in \`install/install.sh\` to $new: $page

Both hashes (amd64, arm64) were computed from the downloaded archives and match the upstream checksum file.

To review:

- read the release notes;
- compare the hashes in the diff with the upstream checksum file;
- for \`codebase-memory-mcp\`, also run \`explore\` against the new version.

There is no auto-merge: a person reviews and merges this pull request. Closing it rejects this version.

The checks were started by \`workflow_dispatch\`. If the pull request does not show them, close and reopen it.
EOF
)

# Edited before the push: if either fails, the branch keeps the old version and the next run repeats both.
if [ -n "$number" ]; then
  gh api --method PATCH "repos/$repo/pulls/$number" -f title="$title" -f body="$body" >/dev/null || fail "cannot edit pull request $number"
fi

if [ -z "$pushed" ]; then
  git -C "$tree" push --quiet origin "HEAD:refs/heads/$branch" || fail "cannot push $branch"
fi

if [ -z "$number" ]; then
  gh pr create --base main --head "$branch" --title "$title" --body "$body" ||
    fail "cannot open the pull request; open it by hand: https://github.com/$repo/compare/main...${branch}?expand=1 (or allow GitHub Actions to create pull requests in the repository settings)"
fi

failed=()
for workflow in pr.yml pins.yml; do
  gh workflow run "$workflow" --ref "$branch" || failed+=("$workflow")
done
[ ${#failed[@]} -eq 0 ] || fail "cannot start ${failed[*]} on $branch; close and reopen the pull request to start the checks"
