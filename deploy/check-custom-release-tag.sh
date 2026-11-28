#!/usr/bin/env bash
set -euo pipefail

tag=${1:?milestone tag required}
number='(0|[1-9][0-9]{0,8})'
if [[ ! $tag =~ ^v$number\.$number\.$number-c\.$number\.$number$ ]]; then
  printf '%s\n' 'Expected a milestone tag vX.Y.Z-c.M.N.' >&2
  exit 2
fi
ref="refs/tags/$tag"
if [[ $(git cat-file -t "$ref") != tag || $(git rev-parse "$ref^{commit}") != "$(git rev-parse HEAD)" ]]; then
  printf '%s\n' 'The milestone must be an annotated tag on the checked-out commit.' >&2
  exit 2
fi
notes="$(git for-each-ref --format='%(contents:subject)%0a%0a%(contents:body)' "$ref")"
if [[ ! $notes =~ [^[:space:]] || $(printf %s "$notes" | wc -c) -gt 8192 ]]; then
  printf '%s\n' 'The milestone tag needs release notes of at most 8192 bytes.' >&2
  exit 2
fi
baseline="${tag%-c.*}"
git fetch --no-tags https://github.com/Wei-Shaw/sub2api.git "refs/tags/$baseline"
official="$(git rev-parse 'FETCH_HEAD^{commit}')"
if ! git merge-base --is-ancestor "$official" HEAD; then
  printf 'The commit does not contain the official baseline %s.\n' "$baseline" >&2
  exit 2
fi
if git show-ref --verify --quiet "refs/tags/$baseline"; then
  [[ $(git rev-parse "refs/tags/$baseline^{commit}") == "$official" ]]
else
  git update-ref "refs/tags/$baseline" "$official"
fi
if [[ -n ${2:-} ]]; then
  printf %s "$notes" > "$2"
fi
