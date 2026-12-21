#!/usr/bin/env bash
# Only for a new GitHub-hosted VM. Never log in, publish or mount host data.
set -euo pipefail
[[ ${GITHUB_ACTIONS:-} == true && ${RUNNER_ENVIRONMENT:-} == github-hosted ]]
revision=$(git rev-parse HEAD)
[[ "$revision" == "$GITHUB_SHA" ]]
version=$(tr -d '[:space:]' < VERSION)
tag="local/octo-drill-$1:$revision"
context=.
args=(--build-arg "VERSION_ARG=$version" --build-arg "COMMIT_ID_ARG=$revision")
case "$1" in
  app)
    recipe=docker/Dockerfile.app
    args+=(--build-arg WITH_ANYDOC=1 --build-arg GOPROXY_ARG=https://proxy.golang.org,direct)
    sha256sum go.mod go.sum scripts/browserskill-release.json ;;
  frontend)
    recipe=frontend/Dockerfile
    context=frontend
    args=(--build-arg "VITE_FRONTEND_COMMIT=$revision")
    sha256sum frontend/package-lock.json ;;
  docreader)
    recipe=docker/Dockerfile.docreader
    sha256sum docreader/uv.lock ;;
  *) exit 2 ;;
esac
sha256sum "$recipe"
build() {
  docker buildx build --load --provenance=false --progress=plain -f "$recipe" \
    --label "org.opencontainers.image.revision=$revision" "${args[@]}" -t "$tag" "$context"
}
build
image=$(docker image inspect --format '{{.Id}}' "$tag")
build 2>&1 | tee "$RUNNER_TEMP/warm.log"
grep -q ' CACHED' "$RUNNER_TEMP/warm.log"
test "$(docker image inspect --format '{{.Id}}' "$tag")" = "$image"
test "$(docker image inspect --format '{{index .Config.Labels "org.opencontainers.image.revision"}}' "$tag")" = "$revision"
echo "$1 / $revision / $image" >> "$GITHUB_STEP_SUMMARY"

if [[ $1 == app ]]; then
  # The real entrypoint grants directory ownership then switches to appuser.
  docker run --rm --network none "$image" bash -ec '
    test "$(id -un)" = appuser && test "$(id -u)" -ne 0 || exit 1
    test -x /app/WeKnora
    test -s config/config.yaml
    test -s config/prompt_templates/agent_system_prompt.yaml
    find config/prompt_templates migrations/versioned dataset/samples -type f -exec cat {} + > /dev/null
    test -x /usr/local/bin/octo-migrate
    migrate -version
    qpdf --empty /tmp/probe.pdf
    qpdf --check /tmp/probe.pdf
  '
  exit
fi

if [[ $1 == frontend ]]; then
  container=$(docker run -d --network none -e APP_HOST=127.0.0.1 "$image")
else
  container=$(docker run -d --network none "$image")
fi
trap 'docker stop "$container"' EXIT
if [[ $1 == frontend ]]; then
  # Fetch through the real Nginx worker and verify asset bytes as its user.
  docker exec -u nginx "$container" sh -ec '
    cd /usr/share/nginx/html
    test "$(id -u)" -ne 0
    for i in $(seq 1 30); do
      if wget -qO /tmp/served.html http://127.0.0.1/; then break; fi
      sleep 1
    done
    cmp index.html /tmp/served.html
    test -s config.js
    for path in assets/*.js; do test -s "$path"; head -c 1 "$path" > /dev/null; done
  '
else
  docker exec -i "$container" /app/.venv/bin/python - "$revision" <<'PY'
import os
import sys
import grpc
from docreader.proto import docreader_pb2 as pb, docreader_pb2_grpc as rpc

assert os.getuid() == 10001
with grpc.insecure_channel("127.0.0.1:50051") as channel:
    grpc.channel_ready_future(channel).result(timeout=90)
    reader = rpc.DocReaderStub(channel)
    assert reader.GetInfo(pb.GetInfoRequest(), timeout=10).commit_id == sys.argv[1]
    response = reader.Read(pb.ReadRequest(file_name="sample.md", file_type="md",
                                          file_content=b"# Octo drill\n\nreference-9317"), timeout=60)
    assert not response.error and "reference-9317" in response.markdown_content
PY
fi
