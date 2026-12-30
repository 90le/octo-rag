#!/bin/bash
# 业问 Octo 保留的上游 Compose 对照入口。解析和授权先于 Docker 探测。
set -eu

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
cd "$SCRIPT_DIR/.."

show_guidance() {
    cat <<'EOF'
./scripts/start_all.sh 与根目录 docker-compose.yml 使用上游 WeKnora 镜像
（wechatopenai/weknora-*），不用于启动业问 Octo。

本地开发（首次复制配置，已有 .env 请保留）：
  cp .env.example .env
  ./scripts/dev.sh start     # 或 make dev-start / make start-all
  ./scripts/dev.sh app       # 或 make dev-app
  ./scripts/dev.sh frontend  # 或 make dev-frontend

团队或生产部署见 docs/ops/deploy.md（deploy/octo/compose.yaml）。
仅在需要上游对照时传入 --upstream-compose 或设置 OCTO_ALLOW_UPSTREAM_COMPOSE=1：
  ./scripts/start_all.sh --upstream-compose --docker  # 或 make upstream-start
  ./scripts/start_all.sh --upstream-compose --pull    # 或 make upstream-pull
EOF
}

show_help() {
    show_guidance
    cat <<'EOF'

用法：./scripts/start_all.sh [--upstream-compose] [操作]
  -h, --help             显示帮助
  -v, --version          显示项目版本和入口说明
  -c, --check            检查本地环境
  -l, --list             列出根目录 Compose 服务
  -s, --stop             停止根目录 Compose 服务
  -o, --ollama           已停用，请独立管理宿主机 Ollama

以下操作需要显式允许上游对照：
  -a, --all              同 --docker（默认）
  -d, --docker           拉取并启动根目录 Compose 服务
  -p, --pull             仅拉取镜像
      --no-pull          从源码构建并启动，构建仍可能下载依赖
  -r, --restart <服务>   构建并重启指定服务
EOF
}

refuse() {
    echo "$1" >&2
    show_guidance >&2
    exit 2
}

export_build_args() {
    local version_env
    version_env=$("$SCRIPT_DIR/get_version.sh" env)
    eval "$version_env"
    if [ -z "${VITE_FRONTEND_COMMIT:-}" ]; then
        export VITE_FRONTEND_COMMIT="${COMMIT_ID:-unknown}"
    fi
    export VERSION_ARG="${VERSION_ARG:-${VERSION:-unknown}}"
    export COMMIT_ID_ARG="${COMMIT_ID_ARG:-${COMMIT_ID:-unknown}}"
    export BUILD_TIME_ARG="${BUILD_TIME_ARG:-${BUILD_TIME:-unknown}}"
    export DOCREADER_VERSION="${DOCREADER_VERSION:-${VERSION:-unknown}}"
    export DOCREADER_COMMIT_ID="${DOCREADER_COMMIT_ID:-${COMMIT_ID:-unknown}}"
}

# 同名工作树也必须分开管理上游容器和数据卷。
default_upstream_project() {
    local slug digest
    slug=$(basename "$PWD" | tr '[:upper:]' '[:lower:]' | sed -E 's/[^a-z0-9_-]+/-/g; s/^[^a-z0-9]+//; s/-+$//')
    slug=${slug:0:24}
    if command -v sha256sum >/dev/null; then
        digest=$(printf '%s' "$PWD" | sha256sum)
    elif command -v shasum >/dev/null; then
        digest=$(printf '%s' "$PWD" | shasum -a 256)
    else
        digest=$(printf '%s' "$PWD" | cksum)
        printf -v digest '%08x' "${digest%% *}"
    fi
    printf '%s-%s-upstream' "${slug:-octo}" "${digest:0:8}"
}

# container_name 是 Docker 全局名称，项目隔离不能避免重名。
check_fixed_container_names() {
    [[ -f docker-compose.yml ]] || return 0
    local fixed containers name project directory
    fixed=$(sed -nE "s/^[[:space:]]*container_name:[[:space:]]*['\"]?([a-zA-Z0-9][a-zA-Z0-9_.-]*)['\"]?[[:space:]]*(#.*)?$/\1/p" docker-compose.yml)
    [[ -n "$fixed" ]] || return 0
    containers=$(docker ps -a --format '{{.Names}}|{{.Label "com.docker.compose.project"}}|{{.Label "com.docker.compose.project.working_dir"}}')
    while IFS='|' read -r name project directory; do
        grep -Fxq -- "$name" <<< "$fixed" || continue
        if [[ "$project" != "$upstream_project" || ( -n "$directory" && "$directory" != "$PWD" ) ]]; then
            echo "容器名 $name 已被项目 ${project:-未知}（目录 ${directory:-未知}）占用，已取消启动。" >&2
            echo "请先在原工作目录停止该服务并移除占名容器，再重试。" >&2
            exit 1
        fi
    done <<< "$containers"
}

allow_upstream=${OCTO_ALLOW_UPSTREAM_COMPOSE:-0}
action=
service=

select_action() {
    if [[ -n "$action" ]]; then
        refuse "一次只能指定一个操作。"
    fi
    action=$1
}

while (( $# )); do
    case "$1" in
        --upstream-compose) allow_upstream=1 ;;
        -h|--help) show_help; exit 0 ;;
        -v|--version)
            echo "业问 Octo $(cat VERSION)"
            show_guidance
            exit 0
            ;;
        -c|--check) select_action check ;;
        -l|--list) select_action list ;;
        -s|--stop) select_action stop ;;
        -o|--ollama)
            refuse "请独立管理宿主机 Ollama，在 .env 配置 OLLAMA_BASE_URL，见 docs/product/getting-started.md。"
            ;;
        -d|--docker|-a|--all) select_action docker ;;
        -p|--pull) select_action pull ;;
        --no-pull) select_action build ;;
        -r|--restart)
            select_action restart
            service=${2:-}
            if [[ ! "$service" =~ ^[a-zA-Z0-9_][a-zA-Z0-9_.-]*$ ]]; then
                refuse "--restart 需要一个有效的 Compose 服务名。"
            fi
            shift
            ;;
        *) refuse "未知选项：$1" ;;
    esac
    shift
done

action=${action:-docker}
case "$action" in
    check) exec "$SCRIPT_DIR/check-env.sh" ;;
    stop|list) ;;  # 不会启动服务或拉取镜像
    *)
        if [[ "$allow_upstream" != 1 ]]; then
            refuse "已拒绝操作：尚未显式允许上游 Compose 对照。"
        fi
        if [[ ! -f .env ]]; then
            echo "根目录 Compose 需要 .env，请先执行 cp .env.example .env 并填写配置。" >&2
            exit 1
        fi
        echo "正在执行上游 Compose 对照（wechatopenai/weknora-*）。" >&2
        ;;
esac

if docker compose version >/dev/null 2>&1; then
    compose=(docker compose)
elif docker-compose version >/dev/null 2>&1; then
    compose=(docker-compose)
else
    echo "未找到 Docker Compose。" >&2
    exit 1
fi
upstream_project=${OCTO_UPSTREAM_COMPOSE_PROJECT:-$(default_upstream_project)}
compose+=(-p "$upstream_project" -f docker-compose.yml)

if [[ "$action" == docker || "$action" == build ]]; then
    check_fixed_container_names
fi

case "$action" in
    list)
        "${compose[@]}" ps
        ;;
    stop)
        "${compose[@]}" stop
        ;;
    docker)
        "${compose[@]}" up --pull always -d
        ;;
    pull)
        "${compose[@]}" pull
        ;;
    build)
        export_build_args
        "${compose[@]}" up --build -d
        ;;
    restart)
        export_build_args
        "${compose[@]}" build "$service"
        "${compose[@]}" up -d --no-deps "$service"
        ;;
esac
