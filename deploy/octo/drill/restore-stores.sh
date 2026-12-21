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
NEO4J_PASSWORD=$(openssl rand -hex 20)
SYSTEM_AES_KEY=$(openssl rand -hex 16)
export DB_PASSWORD REDIS_PASSWORD NEO4J_PASSWORD SYSTEM_AES_KEY
export OCTO_EMBEDDING_UPSTREAM=https://unused.invalid/v1

# No plugin downloads. The test covers graph data, not APOC installation.
cat > "$tmp/internal.yaml" <<'YAML'
networks:
  octo-network:
    internal: true
services:
  neo4j:
    environment:
      NEO4JLABS_PLUGINS: "[]"
  frontend:
    ports: !reset []
YAML
services=(postgres redis milvus neo4j)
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
graph() {
  compose exec -T neo4j sh -ec '
    export NEO4J_USERNAME="${NEO4J_AUTH%%/*}" NEO4J_PASSWORD="${NEO4J_AUTH#*/}"
    exec cypher-shell -a bolt://localhost:7687 --format plain "$1"' sh "$1"
}
vector() {
  compose exec -T milvus curl -fsS --max-time 30 -H 'Content-Type: application/json' \
    --data-binary "$2" "http://localhost:19530/v2/vectordb/$1" |
    jq -ce 'if .code == 0 then .data else error(.message) end'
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
  sql "INSERT INTO drill_refs VALUES ($key)"
  redis SADD drill:refs "$key" | grep -qx 1
  graph "CREATE (:DrillRef {doc: $key})"
  vector entities/insert "{\"collectionName\":\"drill_refs\",\"data\":[{\"id\":$key,\"vector\":[1,0,0,0]}]}" |
    jq -e '.insertCount==1' >/dev/null
}
verify() {
  local keys=$1 result
  [[ $(sql "SELECT string_agg(id::text,',' ORDER BY id) FROM drill_refs") == "$keys" ]]
  [[ $(redis SMEMBERS drill:refs | sort | paste -sd, -) == "$keys" ]]
  [[ $(graph "MATCH (r:DrillRef) RETURN r.doc AS id ORDER BY id" | grep -E '^[0-9]+$' | paste -sd, -) == "$keys" ]]
  for attempt in {1..45}; do
    if result=$(vector entities/query '{"collectionName":"drill_refs","filter":"id > 0","outputFields":["id","vector"],"consistencyLevel":"Strong"}' |
       jq -er 'if all(.[]; .vector == [1,0,0,0]) then map(.id|tonumber)|sort|join(",") else error("vector mismatch") end') &&
       [[ "$result" == "$keys" ]]; then
      echo "$project: PostgreSQL, Redis, Milvus and Neo4j agree on references $keys"
      return
    fi
    sleep 2
  done
  echo "Missing or unexpected vectors for $project" >&2
  return 1
}

start
sql "CREATE TABLE drill_refs(id integer PRIMARY KEY)"
vector collections/create '{"collectionName":"drill_refs","dimension":4,"autoID":false,"metricType":"IP"}' >/dev/null
insert 1
verify 1
stop
# All four writers are stopped before the first byte is copied. Milvus
# includes its embedded etcd data in the same persistent volume.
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
