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

normalize_dir() {
    local p="${1:-}"
    [[ -n "$p" ]] || return 0
    if command -v cygpath >/dev/null 2>&1; then
        p=$(cygpath -u "$p" 2>/dev/null || printf '%s' "$p")
    fi
    p=${p//\\//}
    if [[ "$p" =~ ^([A-Za-z]):/(.*)$ ]]; then
        local drive
        drive=$(printf '%s' "${BASH_REMATCH[1]}" | tr '[:upper:]' '[:lower:]')
        p="/${drive}/${BASH_REMATCH[2]}"
    fi
    while [[ "$p" == */ && "$p" != "/" ]]; do
        p=${p%/}
    done
    printf '%s' "$p"
}

# 从 Compose 实际解析的配置提取本次生效服务的 container_name（自动处理 .env、注释、插值与 COMPOSE_PROFILES）。
active_fixed_container_names() {
    local target="${1:-}" resolved
    if ! resolved=$("${compose[@]}" config 2>/dev/null); then
        echo "无法解析 docker-compose.yml（请检查 .env 和 COMPOSE_PROFILES 配置），已取消操作。" >&2
        exit 1
    fi
    awk -v target="$target" '
        /^services:[[:space:]]*$/ { in_services = 1; next }
        in_services && /^[^[:space:]]/ { exit }
        in_services && /^  [a-zA-Z0-9_.-]+:[[:space:]]*$/ {
            svc = $0; sub(/^  /, "", svc); sub(/:$/, "", svc); next
        }
        in_services && svc != "" && /^    container_name:[[:space:]]*/ {
            if (target != "" && svc != target) next
            cname = $0
            sub(/^    container_name:[[:space:]]*/, "", cname)
            gsub(/^["'\'' ]+|["'\'' ]+$/, "", cname)
            if (cname != "") print cname
        }
    ' <<< "$resolved"
}

compose_files_match_only() {
    local files="$1" self_dir="$2" expected="$3"
    [[ -n "$files" ]] || return 1
    local item norm seen=0
    local -a items=()
    IFS=',' read -r -a items <<< "$files"
    for item in "${items[@]}"; do
        norm=$(normalize_dir "$item")
        [[ -n "$norm" ]] || return 1
        seen=1
        if [[ "$norm" != "${self_dir}/${expected}" && "$norm" != "$expected" ]]; then
            return 1
        fi
    done
    [[ "$seen" -eq 1 ]]
}

# 升级后直接运行 --stop / --list 时，如隔离项目为空但本目录存在旧项目容器，核验该项目全部容器归属后再提示。
check_legacy_root_project() {
    local verb="$1" own_entries all_entries proj directory files self_dir norm_dir
    local legacy_proj="" mixed=0
    self_dir=$(normalize_dir "$PWD")
    own_entries=$(docker ps -a --filter "label=com.docker.compose.project=${upstream_project}" --format '{{.ID}}' 2>/dev/null || true)
    [[ -z "$own_entries" ]] || return 0
    all_entries=$(docker ps -a --format '{{.Label "com.docker.compose.project"}}|{{.Label "com.docker.compose.project.working_dir"}}|{{.Label "com.docker.compose.project.config_files"}}' 2>/dev/null || true)
    while IFS='|' read -r proj directory files; do
        [[ -n "$proj" && "$proj" != "$upstream_project" ]] || continue
        norm_dir=$(normalize_dir "$directory")
        if [[ "$norm_dir" == "$self_dir" ]] && compose_files_match_only "$files" "$self_dir" "docker-compose.yml"; then
            legacy_proj="$proj"
            break
        fi
    done <<< "$all_entries"
    [[ -n "$legacy_proj" ]] || return 0
    while IFS='|' read -r proj directory files; do
        [[ "$proj" == "$legacy_proj" ]] || continue
        norm_dir=$(normalize_dir "$directory")
        if [[ -z "$norm_dir" || "$norm_dir" != "$self_dir" ]] || ! compose_files_match_only "$files" "$self_dir" "docker-compose.yml"; then
            mixed=1
            break
        fi
    done <<< "$all_entries"
    echo "检测到当前工作目录仍有旧版根目录 Compose 项目 ${legacy_proj} 的容器（而非隔离项目 ${upstream_project}）。" >&2
    if [[ "$mixed" -eq 1 ]]; then
        echo "该项目同时包含非根目录 Compose 或其他工作目录的容器，请勿对整项目执行停止，先运行 docker ps -a --filter label=com.docker.compose.project=${legacy_proj} 逐个核查。" >&2
    else
        echo "请显式操作旧项目：docker compose -p \"${legacy_proj}\" -f docker-compose.yml ${verb}" >&2
    fi
    exit 1
}

# 核对上游项目标签归属，避免同名项目误操作开发依赖或其他工作树的容器。
check_upstream_project_ownership() {
    local entries cid directory files self_dir norm_dir
    self_dir=$(normalize_dir "$PWD")
    if ! entries=$(docker ps -a --filter "label=com.docker.compose.project=${upstream_project}" \
        --format '{{.ID}}|{{.Label "com.docker.compose.project.working_dir"}}|{{.Label "com.docker.compose.project.config_files"}}'); then
        echo "无法核对 Compose 项目 ${upstream_project} 的容器归属，已取消操作。" >&2
        exit 1
    fi
    while IFS='|' read -r cid directory files; do
        [[ -n "$cid" ]] || continue
        norm_dir=$(normalize_dir "$directory")
        if [[ -z "$norm_dir" || "$norm_dir" != "$self_dir" ]] || ! compose_files_match_only "$files" "$self_dir" "docker-compose.yml"; then
            echo "项目 ${upstream_project} 包含无法确认归属、非当前工作目录或非根目录 Compose（${files:-未知}，目录 ${directory:-未知}）的容器，已取消操作。" >&2
            echo "请使用独立项目名 OCTO_UPSTREAM_COMPOSE_PROJECT 或在原工作目录操作对应环境。" >&2
            exit 1
        fi
    done <<< "$entries"
}

# container_name 是 Docker 全局名称，项目隔离不能避免重名。
check_fixed_container_names() {
    local target="${1:-}"
    [[ -f docker-compose.yml ]] || return 0
    local fixed containers name project directory self_dir norm_dir
    fixed=$(active_fixed_container_names "$target")
    [[ -n "$fixed" ]] || return 0
    self_dir=$(normalize_dir "$PWD")
    containers=$(docker ps -a --format '{{.Names}}|{{.Label "com.docker.compose.project"}}|{{.Label "com.docker.compose.project.working_dir"}}')
    while IFS='|' read -r name project directory; do
        grep -Fxq -- "$name" <<< "$fixed" || continue
        norm_dir=$(normalize_dir "$directory")
        if [[ "$project" != "$upstream_project" || -z "$norm_dir" || "$norm_dir" != "$self_dir" ]]; then
            echo "容器名 $name 已被项目 ${project:-未知}（目录 ${directory:-未知}）占用，已取消操作。" >&2
            echo "请先在原工作目录停止该服务并移除占名容器，再重试。" >&2
            exit 1
        fi
    done <<< "$containers"
}

# 停止上游项目：存在 .env 时覆盖全部 Profile 并先校验配置；缺少 .env 时仅停止已核验归属的运行中容器。
stop_upstream_services() {
    local -a stop_profiles=()
    if [[ "${compose[0]}" == "docker" ]]; then
        stop_profiles=(--profile "*")
    else
        stop_profiles=(--profile full --profile odl-hybrid --profile milvus --profile weaviate --profile doris)
    fi
    if [[ ! -f .env ]]; then
        local ids_raw cid
        local -a running_ids=()
        if ! ids_raw=$(docker ps -q --filter "label=com.docker.compose.project=${upstream_project}"); then
            echo "无法查询项目 ${upstream_project} 的运行中容器，已取消停止操作。" >&2
            exit 1
        fi
        while IFS= read -r cid; do
            [[ -n "$cid" ]] && running_ids+=("$cid")
        done <<< "$ids_raw"
        if (( ${#running_ids[@]} > 0 )); then
            docker stop "${running_ids[@]}"
        fi
        return 0
    fi
    if ! "${compose[@]}" "${stop_profiles[@]}" config >/dev/null 2>&1; then
        echo "无法解析 docker-compose.yml（请检查 .env 和配置），已取消停止操作。" >&2
        exit 1
    fi
    "${compose[@]}" "${stop_profiles[@]}" stop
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
upstream_project=$(printf '%s' "$upstream_project" | tr '[:upper:]' '[:lower:]')
if [[ ! "$upstream_project" =~ ^[a-z0-9][a-z0-9_-]*$ ]]; then
    echo "无效的上游 Compose 项目名：${upstream_project}（仅允许小写字母、数字、下划线和连字符，且须以字母或数字开头）。" >&2
    exit 1
fi
export COMPOSE_PROJECT_NAME="$upstream_project"
compose+=(-p "$upstream_project" -f docker-compose.yml)

if [[ "$action" == docker || "$action" == build || "$action" == restart || "$action" == stop ]]; then
    check_upstream_project_ownership
fi
if [[ "$action" == stop ]]; then
    check_legacy_root_project stop
elif [[ "$action" == list ]]; then
    check_legacy_root_project ps
elif [[ "$action" == docker || "$action" == build ]]; then
    check_fixed_container_names
elif [[ "$action" == restart ]]; then
    check_fixed_container_names "$service"
    if ! "${compose[@]}" ps --services | grep -Fxq -- "$service"; then
        echo "项目 ${upstream_project} 中未找到运行中的 Compose 服务 '${service}'，已取消重启。" >&2
        exit 1
    fi
fi

case "$action" in
    list)
        "${compose[@]}" ps
        ;;
    stop)
        stop_upstream_services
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
