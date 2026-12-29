#!/usr/bin/env bash
# Only fresh GitHub VMs; no arguments, production aliases or external endpoints.
set -euo pipefail
[[ ${GITHUB_ACTIONS:-} == true && ${RUNNER_ENVIRONMENT:-} == github-hosted && $# == 0 ]]
umask 077
tmp=$(mktemp -d "$RUNNER_TEMP/store-drill.XXXXXXXX")
prefix="drill$(openssl rand -hex 6)"
source_project="${prefix}before"
target_project="${prefix}restore"
export DB_USER=drill DB_NAME=drill
DB_PASSWORD=$(openssl rand -hex 20)
REDIS_PASSWORD=$(openssl rand -hex 20)
SYSTEM_AES_KEY=$(openssl rand -hex 16)
export DB_PASSWORD REDIS_PASSWORD SYSTEM_AES_KEY
export OCTO_EMBEDDING_UPSTREAM=https://unused.invalid/v1

cat > "$tmp/internal.yaml" <<'YAML'
networks:
  octo-network:
    internal: true
services:
  frontend:
    ports: !reset []
YAML
services=(postgres redis)
project=$source_project
compose() {
  docker compose --env-file /dev/null -p "$project" -f deploy/octo/compose.yaml -f "$tmp/internal.yaml" "$@"
}
sql() {
  compose exec -T postgres psql -XAtq -U drill -d drill -v ON_ERROR_STOP=1 -c "$1"
}
redis() {
  compose exec -T redis sh -ec 'export REDISCLI_AUTH="$REDIS_PASSWORD"; exec redis-cli --raw "$@"' sh "$@"
}
start() {
  compose up -d --no-deps --wait --wait-timeout 360 "${services[@]}"
  [[ $(docker network inspect -f '{{.Internal}}' "${project}_octo-network") == true ]]
}
stop() {
  compose stop -t 90 "${services[@]}"
  for service in "${services[@]}"; do
    cid=$(compose ps -a -q "$service")
    [[ $(docker inspect -f '{{.State.Status}}' "$cid") == exited ]]
    [[ $(docker inspect -f '{{.State.ExitCode}}' "$cid") != 137 ]]
  done
}
insert() {
  local key=$1
  sql "INSERT INTO drill_refs VALUES ($key, '[1,0,0,0]'); INSERT INTO drill_edges VALUES ($key, 'example')"
  redis SADD drill:refs "$key" | grep -qx 1
}
verify() {
  local keys=$1
  [[ $(sql "SELECT string_agg(id::text,',' ORDER BY id) FROM drill_refs WHERE embedding = '[1,0,0,0]'") == "$keys" ]]
  [[ $(redis SMEMBERS drill:refs | sort | paste -sd, -) == "$keys" ]]
  [[ $(sql "SELECT string_agg(doc_id::text,',' ORDER BY doc_id) FROM drill_edges WHERE entity = 'example'") == "$keys" ]]
  echo "$project: PostgreSQL vectors, graph references and Redis agree on $keys"
}

start
sql "CREATE EXTENSION IF NOT EXISTS vector;
     CREATE TABLE drill_refs(id integer PRIMARY KEY, embedding vector(4) NOT NULL);
     CREATE TABLE drill_edges(doc_id integer PRIMARY KEY REFERENCES drill_refs(id), entity text NOT NULL)"
insert 1
verify 1
stop
# Stop both writers before copying either volume.
for service in "${services[@]}"; do
  vol="${project}_${service}-data"
  test "$(docker volume inspect -f '{{index .Labels "com.docker.compose.project"}}' "$vol")" = "$project"
  docker run --rm --network none -v "$vol:/snapshot:ro" redis:7.0-alpine tar -C /snapshot -cf - . > "$tmp/$service.tar"
done
(cd "$tmp" && sha256sum ./*.tar > checksums)
start
insert 2
verify 1,2
stop
project=$target_project
compose up --no-start --no-deps "${services[@]}"
(cd "$tmp" && sha256sum -c checksums)
for service in "${services[@]}"; do
  vol="${project}_${service}-data"
  test "$(docker volume inspect -f '{{index .Labels "com.docker.compose.project"}}' "$vol")" = "$project"
  docker run -i --rm --network none -v "$vol:/snapshot" redis:7.0-alpine tar -C /snapshot -xf - < "$tmp/$service.tar"
done
start
verify 1
stop
project=$source_project
start
verify 1,2
stop
echo "PASS: restored the offline reference set and kept the later write on the original volumes"
