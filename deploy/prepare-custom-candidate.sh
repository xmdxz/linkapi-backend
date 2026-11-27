#!/usr/bin/env bash
set -euo pipefail

mode=${1:?build mode required}
version=${2:-}
git remote add upstream https://github.com/Wei-Shaw/sub2api.git

case "$mode" in
  push)
    git fetch upstream --tags
    baseline="$(git tag --merged HEAD --sort=-version:refname |
      awk '/^v[0-9]+\.[0-9]+\.[0-9]+$/ && !seen++ { print }')"
    test -n "$baseline"
    ;;
  schedule|upstream)
    report="$RUNNER_TEMP/official-release-check.json"
    python3 deploy/check-upstream-release.py --output "$report"
    baseline="$(jq -er .version "$report")"
    outcome="$(jq -er .result "$report")"
    printf 'Official release `%s` preflight: **%s**.\n' "$baseline" "$outcome" >> "$GITHUB_STEP_SUMMARY"
    if [[ $outcome != clean ]]; then
      exit 0
    fi
    git fetch --no-tags upstream tag "$baseline"
    ;;
  manual)
    [[ "$version" =~ ^[0-9]+\.[0-9]+\.[0-9]+-custom\.[1-9][0-9]{0,8}$ ]]
    baseline="v${version%-custom.*}"
    git fetch --no-tags upstream tag "$baseline"
    ;;
  *)
    exit 2
    ;;
esac

custom="$(git rev-parse HEAD)"
official="$(git rev-parse "refs/tags/${baseline}^{commit}")"
if [[ $mode == schedule || $mode == upstream ]]; then
  git -c user.name='LinkAPI candidate build' -c user.email='candidate-build@localhost' \
    -c core.hooksPath=/dev/null -c commit.gpgsign=false merge --no-ff --no-edit "$official"
  git bundle create "$RUNNER_TEMP/candidate-source.bundle" HEAD "^$custom" "^$official"
fi

if [[ $mode != manual ]]; then
  # Keep automatically assigned revisions above the existing hand-numbered
  # releases. All automatic triggers share the same workflow run sequence.
  [[ $GITHUB_RUN_NUMBER =~ ^[1-9][0-9]{0,6}$ && $GITHUB_RUN_ATTEMPT =~ ^[1-9][0-9]?$ ]]
  revision=$((100000 + GITHUB_RUN_NUMBER * 100 + GITHUB_RUN_ATTEMPT))
  version="${baseline#v}-custom.$revision"
fi

if ! git merge-base --is-ancestor "$official" HEAD; then
  echo "The official baseline $baseline is missing from the build source." >&2
  exit 1
fi
printf 'version=%s\ncommit=%s\nbaseline=%s\n' "$version" "$(git rev-parse HEAD)" "$baseline" >> "$GITHUB_OUTPUT"
if [[ $mode == schedule || $mode == upstream ]]; then
  printf 'merge_key=%s-%s\n' "$official" "$custom" >> "$GITHUB_OUTPUT"
fi
