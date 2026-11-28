#!/usr/bin/env bash
set -euo pipefail

image=${1:?image reference required}
version=${2:?expected version required}
prefix="linkapi-candidate-${BASHPID}-${RANDOM}"
docker_cli=(docker)
if [[ ${LINKAPI_DOCKER_SUDO:-0} == 1 ]]; then
  docker_cli=(sudo -n docker)
fi
run_docker() { "${docker_cli[@]}" "$@"; }
cleanup() {
  run_docker rm -fv "$prefix-app" "$prefix-pg" "$prefix-redis" >/dev/null 2>&1 || true
  run_docker network rm "$prefix" >/dev/null 2>&1 || true
}
trap cleanup EXIT

run_docker network create "$prefix" >/dev/null
run_docker run -d --name "$prefix-pg" --network "$prefix" --network-alias postgres \
  -e POSTGRES_HOST_AUTH_METHOD=trust postgres:18-alpine >/dev/null
run_docker run -d --name "$prefix-redis" --network "$prefix" --network-alias redis \
  redis:8-alpine >/dev/null

ready=false
for (( attempt=1; attempt<=60; attempt++ )); do
  if run_docker exec "$prefix-pg" pg_isready -h 127.0.0.1 -U postgres >/dev/null 2>&1 &&
     run_docker exec "$prefix-redis" redis-cli ping 2>/dev/null | grep -qx PONG; then
    ready=true
    break
  fi
  sleep 1
done
[[ $ready == true ]]

run_docker run -d --pull never --name "$prefix-app" --network "$prefix" \
  -e AUTO_SETUP=true -e SERVER_HOST=0.0.0.0 -e SERVER_PORT=8080 \
  -e DATABASE_HOST=postgres -e DATABASE_USER=postgres -e DATABASE_DBNAME=postgres -e DATABASE_SSLMODE=disable \
  -e REDIS_HOST=redis "$image" >/dev/null

ready=false
for (( attempt=1; attempt<=180; attempt++ )); do
  if run_docker exec "$prefix-app" wget -q -T 3 -O - http://127.0.0.1:8080/health 2>/dev/null |
     jq -e --arg version "$version" '.status == "ok" and .version == $version' >/dev/null; then
    ready=true
    break
  fi
  [[ $(run_docker inspect --format '{{.State.Running}}' "$prefix-app") == true ]]
  sleep 1
done
[[ $ready == true ]]
printf 'Candidate container is healthy at version %s.\n' "$version"
