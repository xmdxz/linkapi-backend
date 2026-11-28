#!/usr/bin/env bash
set -euo pipefail

number='(0|[1-9][0-9]{0,8})'
if [[ $# != 1 || ! $1 =~ ^($number\.$number\.$number)-(c\.$number\.$number|custom\.[1-9][0-9]{0,8})$ ]]; then
  printf '%s\n' 'Usage: deploy/build-custom-image.sh BASE-c.M.N' >&2
  exit 2
fi

version=$1
baseline="v${version%%-*}"
root="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")/.." && pwd)"
commit="$(git -C "$root" rev-parse HEAD)"
if ! git -C "$root" merge-base --is-ancestor "refs/tags/${baseline}" "$commit"; then
  printf '%s\n' "The release must descend from official tag ${baseline}." >&2
  exit 2
fi
if [[ -n $(git -C "$root" status --porcelain) ]]; then
  printf '%s\n' 'Commit the image source before labeling it with a Git commit.' >&2
  exit 2
fi
image="${LINKAPI_IMAGE_REPOSITORY:-ghcr.io/xmdxz/linkapi-backend}:$version"
docker_cli=(docker)
if [[ ${LINKAPI_DOCKER_SUDO:-0} == 1 ]]; then
  docker_cli=(sudo -n docker)
fi

platform=()
if [[ -n ${DOCKER_DEFAULT_PLATFORM:-} ]]; then
  platform=(--platform "$DOCKER_DEFAULT_PLATFORM")
fi

"${docker_cli[@]}" buildx build --load --provenance=false "${platform[@]}" \
  --tag "$image" \
  --build-arg "VERSION=$version" \
  --build-arg "COMMIT=$commit" \
  --build-arg "UPSTREAM_VERSION=$baseline" \
  --build-arg "SOURCE_URL=${LINKAPI_SOURCE_URL:-https://github.com/xmdxz/linkapi-backend}" \
  --build-arg "GOPROXY=${GOPROXY:-https://proxy.golang.org,direct}" \
  --build-arg "GOSUMDB=${GOSUMDB:-sum.golang.org}" \
  --build-arg "NPM_CONFIG_REGISTRY=${NPM_CONFIG_REGISTRY:-}" \
  --file "$root/Dockerfile" "$root"
