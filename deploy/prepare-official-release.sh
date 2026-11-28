#!/usr/bin/env bash
set -euo pipefail

number='(0|[1-9][0-9]{0,8})'
official_url=https://github.com/Wei-Shaw/sub2api.git
official=$(curl -fsS --max-time 30 https://api.github.com/repos/Wei-Shaw/sub2api/releases/latest |
  jq -er 'select(.draft == false and .prerelease == false) | .tag_name')
[[ $official =~ ^v$number\.$number\.$number$ ]]
[[ -z $(git status --porcelain) ]]
base=$(git rev-parse HEAD)
git fetch --no-tags "$official_url" "refs/tags/$official"
upstream=$(git rev-parse 'FETCH_HEAD^{commit}')

if git merge-base --is-ancestor "$upstream" "$base"; then
  printf 'Official release `%s` is already included in `custom`; nothing to publish.\n' "$official" >> "$GITHUB_STEP_SUMMARY"
  exit 0
elif [[ $? != 1 ]]; then
  exit 1
fi

previous=''
milestones=$(git tag --list 'v*-c.*' --sort=-version:refname)
while IFS= read -r candidate; do
  if [[ $candidate =~ ^v$number\.$number\.$number-c\.$number\.$number$ ]]; then
    previous=$candidate
    break
  fi
done <<< "$milestones"
if [[ -z $previous ]]; then
  echo '::error::Automatic upstream releases require an existing custom milestone.'
  exit 1
fi
previous_baseline=${previous%-c.*}
if [[ $official == "$previous_baseline" || $(printf '%s\n' "$previous_baseline" "$official" | sort -V | tail -1) != "$official" ]]; then
  echo '::error::Official release is not newer than the latest custom milestone.'
  exit 1
fi
git merge-base --is-ancestor "$previous^{commit}" "$base"

suffix=${previous#*-c.}
revision=$(git rev-list --max-count=1 --first-parent "$previous..$base" --not "$upstream")
if [[ -n $revision ]]; then
  minor=$(( ${suffix#*.} + 1 ))
  (( minor <= 999999999 ))
  suffix="${suffix%%.*}.$minor"
fi
tag="$official-c.$suffix"

git config user.name 'LinkAPI upstream sync'
git config user.email 'linkapi-upstream-sync[bot]@users.noreply.github.com'
if ! git -c core.hooksPath=/dev/null merge --no-ff --no-edit -m "Merge official Sub2API $official" "$upstream"; then
  if [[ -n $(git ls-files -u) ]]; then
    printf 'Official release `%s` conflicts with `custom`. Resolve manually; no refs were pushed.\n' "$official" >> "$GITHUB_STEP_SUMMARY"
    git diff --name-only --diff-filter=U
  fi
  exit 1
fi
git -c core.hooksPath=/dev/null tag -a "$tag" -m "Sync official Sub2API $official" \
  -m "Integrates upstream $official into LinkAPI. Upstream release notes: https://github.com/Wei-Shaw/sub2api/releases/tag/$official" \
  -m "Custom history since $previous: https://github.com/$GITHUB_REPOSITORY/compare/$previous...$tag"
printf 'base=%s\ntag=%s\n' "$base" "$tag" >> "$GITHUB_OUTPUT"
