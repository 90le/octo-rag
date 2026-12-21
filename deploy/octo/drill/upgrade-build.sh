#!/usr/bin/env bash
# Disposable hosted runner only. No registry credentials, push or host data.
set -euo pipefail
[[ ${GITHUB_ACTIONS:-} == true && ${RUNNER_ENVIRONMENT:-} == github-hosted ]]
[[ $(git -C prior rev-parse HEAD) == 299b8688da7505acd0a7e2aa8b121c1fbcb046a8 ]]
[[ $(git -C candidate rev-parse HEAD) == "$DRILL_CANDIDATE" ]]
df -h /
for tree in prior candidate; do
  test -z "$(git -C "$tree" status --porcelain)"
  (cd "$tree"; python3 -B scripts/octo.py modes --root .)
done
# A builder per component keeps both revisions' shared layers hot but
# releases the build cache before the next pair. Images stay local.
builder=""
cleanup() {
  if [[ -n "$builder" ]]; then docker buildx rm "$builder"; fi
}
trap cleanup EXIT
for part in app docreader frontend; do
  builder=$(docker buildx create --driver docker-container)
  for tree in prior candidate; do
    sha=$(git -C "$tree" rev-parse HEAD)
    version=$(tr -d '[:space:]' < "$tree/VERSION")
    context=$tree
    recipe="$tree/docker/Dockerfile.$part"
    args=(--build-arg "VERSION_ARG=$version" --build-arg "COMMIT_ID_ARG=$sha")
    if [[ $part == frontend ]]; then
      recipe="$tree/frontend/Dockerfile"
      context="$tree/frontend"
      args=(--build-arg "VITE_FRONTEND_COMMIT=$sha")
    elif [[ $part == app ]]; then
      args+=(--build-arg WITH_ANYDOC=1 --build-arg GOPROXY_ARG=https://proxy.golang.org,direct)
    fi
    image="local/octo-upgrade-$part:$sha"
    echo "Building $image"
    docker buildx build --builder "$builder" --progress=plain --load --provenance=false \
      --label "org.opencontainers.image.revision=$sha" -f "$recipe" \
      "${args[@]}" -t "$image" "$context"
    id=$(docker image inspect --format '{{.Id}}' "$image")
    echo "$image $id" | tee -a "$GITHUB_STEP_SUMMARY"
    df -h /
  done
  cleanup
  builder=""
done
