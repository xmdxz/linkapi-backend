#!/usr/bin/env bash
set -euo pipefail

commit=${1:?release commit required}
repository=${GITHUB_REPOSITORY:?GitHub repository required}
if [[ ! $commit =~ ^[0-9a-f]{40}$ ]]; then
  printf '%s\n' 'A full release commit SHA is required.' >&2
  exit 2
fi

for ((attempt = 1; attempt <= 120; attempt++)); do
  result=$(gh api --method GET "repos/$repository/actions/workflows/backend-ci.yml/runs" \
    -f branch=custom -f event=push -f head_sha="$commit" -F per_page=10)
  run=$(jq -ce --arg sha "$commit" --arg repo "$repository" '
    .workflow_runs
    | if type != "array" then error("Invalid workflow response") else . end
    | map(select(.head_sha == $sha and .event == "push" and .head_branch == "custom"
      and .head_repository.full_name == $repo))
    | max_by(.run_number) // {}' <<< "$result")
  if [[ $(jq -r '.status // empty' <<< "$run") == completed ]]; then
    conclusion=$(jq -r '.conclusion' <<< "$run")
    url=$(jq -r '.html_url' <<< "$run")
    if [[ $conclusion == success ]]; then
      printf 'Required branch CI passed for %s: %s\n' "$commit" "$url"
      exit 0
    fi
    printf 'Required branch CI did not pass for %s (%s): %s\n' "$commit" "$conclusion" "$url" >&2
    exit 1
  fi
  if (( attempt == 1 || attempt % 10 == 0 )); then
    printf 'Waiting for branch CI on custom for %s (%s/120).\n' "$commit" "$attempt"
  fi
  if (( attempt < 120 )); then sleep 30; fi
done

printf 'No successful branch CI for %s on custom within one hour. Push the tagged commit to custom and verify CI before retrying.\n' "$commit" >&2
exit 1
