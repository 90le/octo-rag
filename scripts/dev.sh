#!/bin/bash
# 业问 Octo 本地开发。start 只管理开发依赖，app 和 frontend 分别在宿主机运行。

# 设置颜色
GREEN='\033[0;32m'
YELLOW='\033[1;33m'
RED='\033[0;31m'
BLUE='\033[0;34m'
NC='\033[0m' # 无颜色

# 获取项目根目录
SCRIPT_DIR="$( cd "$( dirname "${BASH_SOURCE[0]}" )" && pwd )"
PROJECT_ROOT="$( cd "$SCRIPT_DIR/.." && pwd )"
DEV_SHELL_COMPOSE_PROJECT="${COMPOSE_PROJECT_NAME:-}"

# 日志函数
log_info() {
    printf "%b\n" "${BLUE}[INFO]${NC} $1"
}

log_success() {
    printf "%b\n" "${GREEN}[SUCCESS]${NC} $1"
}

log_error() {
    printf "%b\n" "${RED}[ERROR]${NC} $1"
}

log_warning() {
    printf "%b\n" "${YELLOW}[WARNING]${NC} $1"
}

# 选择可用的 Docker Compose 命令
DOCKER_COMPOSE_BIN=""
DOCKER_COMPOSE_SUBCMD=""

detect_compose_cmd() {
    if docker compose version &> /dev/null; then
        DOCKER_COMPOSE_BIN="docker"
        DOCKER_COMPOSE_SUBCMD="compose"
        return 0
    fi
    if command -v docker-compose &> /dev/null; then
        if docker-compose version &> /dev/null; then
            DOCKER_COMPOSE_BIN="docker-compose"
            DOCKER_COMPOSE_SUBCMD=""
            return 0
        fi
    fi
    return 1
}

show_dev_image_notice() {
    echo "DocReader 和沙箱沿用上游镜像名。验证本地修改前请确认镜像来源，详见 docs/ops/deploy.md。"
}

# 显示帮助信息
show_help() {
    printf "%b\n" "${GREEN}业问 Octo 本地开发${NC}"
    echo "用法: $0 [命令] [选项]"
    echo "在仓库根目录准备 .env，已有文件请保留。首次可执行 cp .env.example .env 并填写开发配置。"
    echo "启动依赖使用 docker-compose.dev.yml。后端和前端请分别在本地运行。"
    show_dev_image_notice
    echo ""
    echo "命令:"
    echo "  start      启动基础设施服务（postgres, redis, docreader, langfuse）"
    echo "  stop       停止开发 Compose 服务，本地前后端需另行停止"
    echo "  restart    重启开发 Compose 服务（可指定 Profile）"
    echo "  check      检查 .env 和本地开发工具"
    echo "  logs       查看开发 Compose 日志"
    echo "  status     查看开发 Compose 状态"
    echo "  app        启动后端应用（本地运行）"
    echo "  frontend   启动前端开发服务器（本地运行）"
    echo "  help       显示此帮助信息"
    echo ""
    echo "可选 Profile（用于 start 和 restart 命令）:"
    echo "  --minio       启动 MinIO 对象存储"
    echo "  --qdrant      启动 Qdrant 向量数据库"
    echo "  --dex         启动 Dex（OIDC 身份认证）"
    echo "  --langfuse    启动 Langfuse（默认已开启）"
    echo "  --no-langfuse 不启动 Langfuse"
    echo "  --odl-hybrid  启动 OpenDataLoader hybrid（Docling，镜像较大，按需启用）"
    echo "  --full        使用 full 配置，包含 Langfuse，不含 odl-hybrid。此选项覆盖其他参数。"
    echo ""
    echo "示例："
    echo "  $0 start                    # 启动基础服务"
    echo "  $0 start --qdrant           # 启动基础服务 + Qdrant"
    echo "  $0 start --dex             # 启动基础服务 + Dex"
    echo "  $0 start --odl-hybrid       # 启动基础服务 + OpenDataLoader hybrid"
    echo "  $0 start --full             # 单独使用 full 配置"
    echo "  make dev-start DEV_ARGS=--odl-hybrid   # 等同于 $0 start --odl-hybrid"
    echo "  $0 app                      # 在另一个终端启动后端"
    echo "  $0 frontend                 # 在另一个终端启动前端"
}

# 加载 .env 与可选的 .env.local（后者覆盖前者）
# 读取时去掉行尾 \r，兼容 Windows 风格(CRLF)换行符，
# 否则 bash source 会把残留的 \r 当成命令导致 "...: $'\r': command not found"。
# 注意：不能用 source <(sed ...)——macOS 自带 Bash 3.2 对 process substitution
# 的 source 不会把变量导入当前 shell；必须落到可 seek 的临时文件再 source。
_source_env_file() {
    local src="$1"
    local tmp rc=0 bom
    bom="$(printf '\357\273\277')"
    tmp="$(mktemp)" || return 1
    awk -v bom="$bom" '
        function find_closing_dquote(s,    i, ch, n) {
            n = length(s)
            for (i = 1; i <= n; i++) {
                ch = substr(s, i, 1)
                if (ch == "\\") { i++; continue }
                if (ch == "\"") return i
            }
            return 0
        }
        {
            if (NR == 1 && substr($0, 1, length(bom)) == bom) {
                $0 = substr($0, length(bom) + 1)
            }
            sub(/\r$/, "", $0)
            if (in_quote != "") {
                print
                if (in_quote == "\x27") {
                    if (index($0, "\x27") > 0) in_quote = ""
                } else {
                    if (find_closing_dquote($0) > 0) in_quote = ""
                }
                next
            }
            if (match($0, /^[[:space:]]*(export[[:space:]]+)?[A-Za-z_][A-Za-z0-9_]*[[:space:]]*[=:]/)) {
                head = substr($0, 1, RLENGTH)
                rest = substr($0, RLENGTH + 1)
                sub(/[[:space:]]*[=:]$/, "=", head)
                if (rest ~ /^[[:space:]]+#/) {
                    sub(/^[[:space:]]+/, " ", rest)
                } else if (rest ~ /^[[:space:]]*$/) {
                    rest = ""
                } else {
                    sub(/^[[:space:]]+/, "", rest)
                    q = substr(rest, 1, 1)
                    if (q == "\x27") {
                        if (index(substr(rest, 2), "\x27") == 0) in_quote = "\x27"
                    } else if (q == "\"") {
                        if (find_closing_dquote(substr(rest, 2)) == 0) in_quote = "\""
                    }
                }
                $0 = head rest
            }
            print
        }
    ' "$src" > "$tmp"
    set -a
    # shellcheck source=/dev/null
    source "$tmp" || rc=$?
    set +a
    rm -f "$tmp"
    return "$rc"
}

load_env_files() {
    if [ -f ".env" ]; then
        _source_env_file .env || return 1
    else
        return 1
    fi

    if [ -f ".env.local" ]; then
        log_info "加载 .env.local 覆盖配置..."
        _source_env_file .env.local || return 1
    fi
    return 0
}

# 检查 Docker
check_docker() {
    if ! command -v docker &> /dev/null; then
        log_error "未安装Docker，请先安装Docker"
        return 1
    fi
    
    if ! detect_compose_cmd; then
        log_error "未检测到 Docker Compose"
        return 1
    fi
    
    if ! docker info &> /dev/null; then
        log_error "Docker服务未运行"
        return 1
    fi
    
    return 0
}

# 检查 .env 是否启用了 hybrid 模式（用于 --odl-hybrid 启动后重建 docreader）
_should_enable_odl_hybrid_from_env() {
    local hybrid="${DOCREADER_ODL_HYBRID:-off}"
    hybrid=$(printf '%s' "$hybrid" | tr '[:upper:]' '[:lower:]' | tr -d '[:space:]')
    case "$hybrid" in
        off|"") return 1 ;;
        *) return 0 ;;
    esac
}

_enable_odl_hybrid_profile() {
    PROFILES="$PROFILES --profile odl-hybrid"
    ENABLED_SERVICES="$ENABLED_SERVICES odl-hybrid"
}

# 等待 odl-hybrid HTTP 健康检查通过（compose 启动后服务可能仍在拉依赖）
_wait_odl_hybrid_ready() {
    local port="${ODL_HYBRID_PORT:-5002}"
    local max_wait="${ODL_HYBRID_STARTUP_WAIT_SEC:-180}"
    local waited=0
    local interval=5

    if ! command -v curl &> /dev/null; then
        log_warning "未安装 curl，跳过 odl-hybrid 就绪等待；请手动检查 http://localhost:${port}/health"
        return 0
    fi

    log_info "等待 odl-hybrid 就绪（最多 ${max_wait}s，首次需构建镜像，可用 docker compose -f docker-compose.dev.yml --profile odl-hybrid build odl-hybrid）..."
    while [ "$waited" -lt "$max_wait" ]; do
        if curl -sf "http://127.0.0.1:${port}/health" >/dev/null 2>&1; then
            log_success "odl-hybrid 已就绪 (http://localhost:${port}/health)"
            return 0
        fi
        sleep "$interval"
        waited=$((waited + interval))
    done
    log_warning "odl-hybrid 在 ${max_wait}s 内未就绪，请查看: docker logs WeKnora-odl-hybrid"
    return 1
}

# 按 Compose .env 语义只读解析 COMPOSE_PROJECT_NAME；兼容 UTF-8 BOM、= / : 赋值与跨行引号值，
# 遇到插值、转义、未闭合引号或无法识别的语法立即报错，绝不静默回退到默认项目。
_parse_compose_project_from_env() {
    local file="$1"
    [ -f "$file" ] || return 0
    local bom
    bom="$(printf '\357\273\277')"
    awk -v bom="$bom" '
        function trim(s) { gsub(/^[[:space:]]+|[[:space:]]+$/, "", s); return s }
        function find_closing_dquote(s,    i, ch, n) {
            n = length(s)
            for (i = 1; i <= n; i++) {
                ch = substr(s, i, 1)
                if (ch == "\\") { i++; continue }
                if (ch == "\"") return i
            }
            return 0
        }
        {
            if (NR == 1 && substr($0, 1, length(bom)) == bom) {
                $0 = substr($0, length(bom) + 1)
            }
            sub(/\r$/, "", $0)
            if (in_quote != "") {
                if (in_quote == "\x27") {
                    if (index($0, "\x27") > 0) in_quote = ""
                } else {
                    if (find_closing_dquote($0) > 0) in_quote = ""
                }
                next
            }
            if ($0 ~ /^[[:space:]]*(#|$)/) next
            if ($0 ~ /^[[:space:]]*(export[[:space:]]+)?COMPOSE_PROJECT_NAME([^A-Za-z0-9_]|$)/) {
                if ($0 !~ /^[[:space:]]*(export[[:space:]]+)?COMPOSE_PROJECT_NAME[[:space:]]*[=:]/) {
                    bad = 1; exit 2
                }
                val = $0
                sub(/^[[:space:]]*(export[[:space:]]+)?COMPOSE_PROJECT_NAME[[:space:]]*[=:]/, "", val)
                val = trim(val)
                if (val == "") { found = 1; value = ""; next }
                q = substr(val, 1, 1)
                if (q == "\"" || q == "\x27") {
                    rest = substr(val, 2)
                    end = (q == "\"") ? find_closing_dquote(rest) : index(rest, "\x27")
                    if (end == 0) { bad = 1; exit 2 }
                    tail = trim(substr(rest, end + 1))
                    if (tail != "" && substr(tail, 1, 1) != "#") { bad = 1; exit 2 }
                    val = substr(rest, 1, end - 1)
                    if (q == "\"" && (index(val, "$") > 0 || index(val, "\\") > 0)) { bad = 1; exit 2 }
                } else {
                    if (val ~ /^#/) { found = 1; value = ""; next }
                    sub(/[[:space:]]+#.*$/, "", val)
                    val = trim(val)
                    if (index(val, "$") > 0 || index(val, "\\") > 0) { bad = 1; exit 2 }
                }
                if (val != "" && val !~ /^[a-zA-Z0-9][a-zA-Z0-9_-]*$/) { bad = 1; exit 2 }
                found = 1
                value = tolower(val)
                next
            }
            if (match($0, /^[[:space:]]*(export[[:space:]]+)?[A-Za-z_][A-Za-z0-9_]*[[:space:]]*[=:]/)) {
                rest = trim(substr($0, RLENGTH + 1))
                q = substr(rest, 1, 1)
                if (q == "\x27") {
                    if (index(substr(rest, 2), "\x27") == 0) in_quote = "\x27"
                } else if (q == "\"") {
                    if (find_closing_dquote(substr(rest, 2)) == 0) in_quote = "\""
                }
            }
        }
        END {
            if (bad || in_quote != "") exit 2
            if (found) printf "%s", value
        }
    ' "$file"
}

_resolve_dev_compose_project() {
    local project=""
    if [ -n "${DEV_SHELL_COMPOSE_PROJECT:-}" ]; then
        project=$(printf '%s' "$DEV_SHELL_COMPOSE_PROJECT" | tr '[:upper:]' '[:lower:]')
        if [[ ! "$project" =~ ^[a-z0-9][a-z0-9_-]*$ ]]; then
            log_error "环境变量 COMPOSE_PROJECT_NAME=${DEV_SHELL_COMPOSE_PROJECT} 非法，已取消操作。" >&2
            return 1
        fi
        printf '%s' "$project"
        return 0
    fi
    local from_env="" from_local=""
    if [ -f ".env" ]; then
        if ! from_env=$(_parse_compose_project_from_env ".env"); then
            log_error "无法可靠解析 .env 中的 COMPOSE_PROJECT_NAME，已取消操作。" >&2
            return 1
        fi
    fi
    if [ -f ".env.local" ]; then
        if ! from_local=$(_parse_compose_project_from_env ".env.local"); then
            log_error "无法可靠解析 .env.local 中的 COMPOSE_PROJECT_NAME，已取消操作。" >&2
            return 1
        fi
    fi
    project="${from_local:-$from_env}"
    if [ -z "$project" ]; then
        project=$(basename "$PROJECT_ROOT" | tr '[:upper:]' '[:lower:]' | sed -E 's/[^a-z0-9_-]+//g; s/^[^a-z0-9]+//')
    fi
    printf '%s' "${project:-octo}"
}

_normalize_dir() {
    local p="${1:-}"
    [ -n "$p" ] || return 0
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

_compose_files_match_only() {
    local files="$1" self_dir="$2" expected="$3"
    [ -n "$files" ] || return 1
    local item norm seen=0
    local -a items=()
    IFS=',' read -r -a items <<< "$files"
    for item in "${items[@]}"; do
        norm=$(_normalize_dir "$item")
        [ -n "$norm" ] || return 1
        seen=1
        if [[ "$norm" != "${self_dir}/${expected}" && "$norm" != "$expected" ]]; then
            return 1
        fi
    done
    [ "$seen" -eq 1 ]
}

# 核对开发项目归属，避免接管或误停旧版根目录 Compose、部署编排或其他工作树的容器。
_check_legacy_root_compose_conflict() {
    local dev_project="$1"
    local self_dir entries cid directory files norm_dir
    local has_dev=0 has_legacy=0 has_foreign=0 first_detail=""
    self_dir=$(_normalize_dir "$PROJECT_ROOT")
    if ! entries=$(docker ps -a --filter "label=com.docker.compose.project=${dev_project}" \
        --format '{{.ID}}|{{.Label "com.docker.compose.project.working_dir"}}|{{.Label "com.docker.compose.project.config_files"}}'); then
        log_error "无法核对 Compose 项目 ${dev_project} 的容器，已取消操作。" >&2
        return 1
    fi
    while IFS='|' read -r cid directory files; do
        [ -n "$cid" ] || continue
        norm_dir=$(_normalize_dir "$directory")
        if [[ -n "$norm_dir" && "$norm_dir" == "$self_dir" ]] && _compose_files_match_only "$files" "$self_dir" "docker-compose.dev.yml"; then
            has_dev=1
            continue
        fi
        if [ -z "$first_detail" ]; then
            first_detail="（${files:-未知}，目录 ${directory:-未知}）"
        fi
        if [[ -n "$norm_dir" && "$norm_dir" == "$self_dir" ]] && _compose_files_match_only "$files" "$self_dir" "docker-compose.yml"; then
            has_legacy=1
        else
            has_foreign=1
        fi
    done <<< "$entries"

    if [ "$has_foreign" -eq 1 ] || { [ "$has_legacy" -eq 1 ] && [ "$has_dev" -eq 1 ]; }; then
        log_error "项目 ${dev_project} 包含混合或非当前开发配置的容器${first_detail}。为保护现有服务和数据卷，已取消操作。" >&2
        cat >&2 <<EOF
请勿直接对整个项目执行 stop/down，避免误影响仍在使用的开发容器、其他工作树或部署环境。
请通过 .env / .env.local 设置独立的 COMPOSE_PROJECT_NAME 后再运行 ./scripts/dev.sh start，或先逐个核实项目内容器归属。
EOF
        return 1
    fi
    if [ "$has_legacy" -eq 1 ]; then
        log_error "项目 ${dev_project} 包含当前目录的旧版 docker-compose.yml 容器${first_detail}。为保护现有服务和数据卷，已取消操作。" >&2
        cat >&2 <<EOF
检测到当前目录的旧版根目录 Compose 服务。先停止旧服务：docker compose -p "${dev_project}" -f docker-compose.yml stop
已停止的容器仍占用项目。确认可移除旧容器后执行（保留数据卷）：
  docker compose -p "${dev_project}" -f docker-compose.yml down
再运行：./scripts/dev.sh start（或 make dev-start / make start-all）
上游隔离对照请使用 make upstream-start / make upstream-stop。
EOF
        return 1
    fi
    return 0
}

# 启动基础设施服务
start_services() {
    log_info "准备业问 Octo 开发依赖（docker-compose.dev.yml）..."
    
    check_docker
    if [ $? -ne 0 ]; then
        return 1
    fi

    cd "$PROJECT_ROOT" || return 1

    # 检查 .env 文件
    if [ ! -f ".env" ]; then
        log_error "请在仓库根目录执行 cp .env.example .env 并填写开发配置"
        return 1
    fi

    load_env_files
    if [ $? -ne 0 ]; then
        log_error "无法加载开发配置，请检查 .env 和 .env.local"
        return 1
    fi

    if [ -n "${DEV_REMOTE_HOST:-}" ]; then
        log_warning "已配置 DEV_REMOTE_HOST=${DEV_REMOTE_HOST}，跳过本地 Docker 基础设施启动"
        log_info "远程服务: PostgreSQL/Redis/DocReader/Langfuse → ${DEV_REMOTE_HOST}"
        log_info "接下来: make dev-app（本地后端）或 make dev-frontend（前端）"
        return 0
    fi
    
    local dev_project
    dev_project="$(_resolve_dev_compose_project)" || return 1
    _check_legacy_root_compose_conflict "$dev_project" || return 1

    # 解析 profile 参数
    shift  # 移除 "start" 命令本身
    # 默认启动基础设施（postgres / redis / docreader）+ langfuse，
    # 其余可选服务通过 --minio / --qdrant / --dex / --full 按需开启。
    local -a start_services=()
    PROFILES="--profile langfuse"
    ENABLED_SERVICES="langfuse"
    while [ $# -gt 0 ]; do
        case "$1" in
            --minio)
                PROFILES="$PROFILES --profile minio"
                ENABLED_SERVICES="$ENABLED_SERVICES minio"
                ;;
            --qdrant)
                PROFILES="$PROFILES --profile qdrant"
                ENABLED_SERVICES="$ENABLED_SERVICES qdrant"
                ;;
            --dex)
                PROFILES="$PROFILES --profile dex"
                ENABLED_SERVICES="$ENABLED_SERVICES dex"
                ;;
            --langfuse)
                PROFILES="$PROFILES --profile langfuse"
                ENABLED_SERVICES="$ENABLED_SERVICES langfuse"
                ;;
            --no-langfuse)
                PROFILES="${PROFILES//--profile langfuse/}"
                ENABLED_SERVICES="${ENABLED_SERVICES//langfuse/}"
                ;;
            --odl-hybrid)
                if [[ "$ENABLED_SERVICES" != *"odl-hybrid"* ]]; then
                    _enable_odl_hybrid_profile
                fi
                ;;
            --full)
                PROFILES="--profile full"
                # Limit the legacy full profile to supported development services.
                start_services=(postgres redis docreader searxng-init searxng minio qdrant opensearch sandbox dex
                                langfuse-db-init langfuse-clickhouse langfuse-minio langfuse-worker langfuse-web)
                ENABLED_SERVICES="minio qdrant dex langfuse"
                break
                ;;
            *)
                log_warning "未知参数: $1"
                ;;
        esac
        shift
    done

    show_dev_image_notice
    # 启动服务（odl-hybrid 单独 --build，避免每次重建 docreader）
    COMPOSE_PROJECT_NAME="$dev_project" "$DOCKER_COMPOSE_BIN" $DOCKER_COMPOSE_SUBCMD -p "$dev_project" -f docker-compose.dev.yml $PROFILES up -d "${start_services[@]}"
    local compose_rc=$?
    if [ "$compose_rc" -eq 0 ] && [[ "$ENABLED_SERVICES" == *"odl-hybrid"* ]]; then
        log_info "构建/更新 odl-hybrid 镜像..."
        COMPOSE_PROJECT_NAME="$dev_project" "$DOCKER_COMPOSE_BIN" $DOCKER_COMPOSE_SUBCMD -p "$dev_project" -f docker-compose.dev.yml $PROFILES up -d --build odl-hybrid
        _wait_odl_hybrid_ready || true
        # docreader 需读取 DOCREADER_ODL_HYBRID；若刚改 .env，强制重建以注入环境变量
        if _should_enable_odl_hybrid_from_env; then
            log_info "重建 docreader 以应用 DOCREADER_ODL_HYBRID=${DOCREADER_ODL_HYBRID} ..."
            COMPOSE_PROJECT_NAME="$dev_project" "$DOCKER_COMPOSE_BIN" $DOCKER_COMPOSE_SUBCMD -p "$dev_project" -f docker-compose.dev.yml up -d --force-recreate docreader
        fi
    fi

    if [ "$compose_rc" -eq 0 ]; then
        log_success "基础设施服务已启动"
        echo ""
        log_info "常用开发服务的默认地址，实际端口以 ./scripts/dev.sh status 为准"
        echo "  - PostgreSQL:    localhost:5432"
        echo "  - Redis:         localhost:6379"
        echo "  - DocReader:     localhost:50051"
        
        # 根据启用的 profile 显示额外服务
        if [[ "$ENABLED_SERVICES" == *"minio"* ]]; then
            echo "  - MinIO:         localhost:9000 (Console: localhost:9001)"
        fi
        if [[ "$ENABLED_SERVICES" == *"qdrant"* ]]; then
            echo "  - Qdrant:        localhost:6333 (gRPC: localhost:6334)"
        fi
        if [[ "$ENABLED_SERVICES" == *"dex"* ]]; then
            echo "  - Dex:           localhost:5556"
        fi
        if [[ "$ENABLED_SERVICES" == *"langfuse"* ]]; then
            echo "  - Langfuse:      http://localhost:${LANGFUSE_WEB_PORT:-3000}"
        fi
        if [[ "$ENABLED_SERVICES" == *"odl-hybrid"* ]]; then
            echo "  - ODL Hybrid:    http://localhost:${ODL_HYBRID_PORT:-5002} (health: /health)"
            echo "                   docreader 需 DOCREADER_ODL_HYBRID=docling-fast"
        fi
        
        echo ""
        log_info "接下来的步骤:"
        printf "%b\n" "${YELLOW}1. 在新终端运行后端:${NC} make dev-app"
        printf "%b\n" "${YELLOW}2. 在新终端运行前端:${NC} make dev-frontend"
        return 0
    else
        log_error "服务启动失败"
        return 1
    fi
}

# 停止服务
stop_services() {
    log_info "停止开发环境服务..."
    
    check_docker
    if [ $? -ne 0 ]; then
        return 1
    fi
    
    cd "$PROJECT_ROOT" || return 1
    local dev_project
    dev_project="$(_resolve_dev_compose_project)" || return 1
    _check_legacy_root_compose_conflict "$dev_project" || return 1
    local -a stop_profiles=()
    if [ "$DOCKER_COMPOSE_SUBCMD" = "compose" ]; then
        stop_profiles=(--profile "*")
    else
        stop_profiles=(--profile full --profile odl-hybrid --profile opensearch-ui)
    fi
    if ! COMPOSE_PROJECT_NAME="$dev_project" "$DOCKER_COMPOSE_BIN" $DOCKER_COMPOSE_SUBCMD -p "$dev_project" -f docker-compose.dev.yml "${stop_profiles[@]}" config >/dev/null 2>&1; then
        log_error "无法解析 docker-compose.dev.yml，已取消停止操作。"
        return 1
    fi
    COMPOSE_PROJECT_NAME="$dev_project" "$DOCKER_COMPOSE_BIN" $DOCKER_COMPOSE_SUBCMD -p "$dev_project" -f docker-compose.dev.yml "${stop_profiles[@]}" down
    
    if [ $? -eq 0 ]; then
        log_success "开发 Compose 停止命令已完成。本地前后端请分别停止。"
        return 0
    else
        log_error "服务停止失败"
        return 1
    fi
}

# 重启服务
restart_services() {
    stop_services || return 1
    sleep 2
    start_services start "$@"
}

# 查看日志
show_logs() {
    check_docker
    if [ $? -ne 0 ]; then
        return 1
    fi

    cd "$PROJECT_ROOT" || return 1
    local dev_project
    dev_project="$(_resolve_dev_compose_project)" || return 1
    COMPOSE_PROJECT_NAME="$dev_project" "$DOCKER_COMPOSE_BIN" $DOCKER_COMPOSE_SUBCMD -p "$dev_project" -f docker-compose.dev.yml logs -f
}

# 查看状态
show_status() {
    check_docker
    if [ $? -ne 0 ]; then
        return 1
    fi

    cd "$PROJECT_ROOT" || return 1
    local dev_project
    dev_project="$(_resolve_dev_compose_project)" || return 1
    COMPOSE_PROJECT_NAME="$dev_project" "$DOCKER_COMPOSE_BIN" $DOCKER_COMPOSE_SUBCMD -p "$dev_project" -f docker-compose.dev.yml ps
}

# 远程开发模式下检查基础设施端口是否可达
check_remote_dev_connectivity() {
    local host="${DEV_REMOTE_HOST:-}"
    if [ -z "$host" ]; then
        return 0
    fi

    local db_port="${DB_PORT:-5432}"
    local redis_port
    redis_port="${REDIS_ADDR#*:}"
    if [ "$redis_port" = "$REDIS_ADDR" ]; then
        redis_port=6379
    fi
    local docreader_port="${DOCREADER_PORT:-50051}"

    log_info "检查远程基础设施连通性 (${host})..."
    local failed=0
    for spec in "PostgreSQL:${host}:${db_port}" "Redis:${host}:${redis_port}" "DocReader:${host}:${docreader_port}"; do
        local name="${spec%%:*}"
        local rest="${spec#*:}"
        local h="${rest%%:*}"
        local p="${rest##*:}"
        if command -v nc &> /dev/null; then
            if nc -z -w 3 "$h" "$p" 2>/dev/null; then
                log_success "${name} ${h}:${p} 可达"
            else
                log_error "${name} ${h}:${p} 不可达 (no route / connection refused)"
                failed=1
            fi
        else
            log_warning "未安装 nc，跳过 ${name} 连通性检查"
        fi
    done

    if [ "$failed" -ne 0 ]; then
        echo ""
        log_error "无法连接远程开发环境 ${host}"
        log_info "排查建议:"
        echo "  1. 确认远程机器 Docker 容器在运行 (postgres/redis/docreader)"
        echo "  2. 确认本机与 ${host} 在同一局域网 (本机: $(ipconfig getifaddr en0 2>/dev/null || echo '未知'))"
        echo "  3. 在远程检查端口映射: docker ps --format 'table {{.Names}}\t{{.Ports}}'"
        echo "  4. 检查远程防火墙是否放行 5432/6379/50051"
        return 1
    fi
    return 0
}

# Host-platform path of the anydoc static archive (built by `make anydoc-lib`).
anydoc_host_archive() {
    case "$(uname -s)-$(uname -m)" in
        Darwin-arm64) echo "$PROJECT_ROOT/third_party/anydoc-go/lib/darwin_arm64/libanydoc_go.a" ;;
        Darwin-x86_64) echo "$PROJECT_ROOT/third_party/anydoc-go/lib/darwin_amd64/libanydoc_go.a" ;;
        Linux-x86_64)
            if [ -f "$PROJECT_ROOT/third_party/anydoc-go/lib/linux_amd64_gnu/libanydoc_go.a" ]; then
                echo "$PROJECT_ROOT/third_party/anydoc-go/lib/linux_amd64_gnu/libanydoc_go.a"
            else
                echo "$PROJECT_ROOT/third_party/anydoc-go/lib/linux_amd64_musl/libanydoc_go.a"
            fi
            ;;
        Linux-aarch64)
            if [ -f "$PROJECT_ROOT/third_party/anydoc-go/lib/linux_arm64_gnu/libanydoc_go.a" ]; then
                echo "$PROJECT_ROOT/third_party/anydoc-go/lib/linux_arm64_gnu/libanydoc_go.a"
            else
                echo "$PROJECT_ROOT/third_party/anydoc-go/lib/linux_arm64_musl/libanydoc_go.a"
            fi
            ;;
        *) echo "" ;;
    esac
}

# Enable the in-process anydoc engine when the archive is present, unless the
# caller already set GO_BUILD_TAGS (including empty, which opts out).
enable_anydoc_build_tag() {
    if [ -n "${GO_BUILD_TAGS+x}" ]; then
        export GO_BUILD_TAGS
        return
    fi
    local archive
    archive="$(anydoc_host_archive)"
    if [ -n "$archive" ] && [ -f "$archive" ]; then
        export GO_BUILD_TAGS=anydoc
        log_info "检测到 anydoc 静态库，已启用 -tags anydoc"
    else
        log_info "未检测到 anydoc 静态库。需要 anydoc 进程内解析时先运行 make anydoc-lib。"
    fi
}

# 启动后端应用（本地）
start_app() {
    log_info "本地启动业问 Octo 后端..."
    
    cd "$PROJECT_ROOT"
    
    # 检查 Go 是否安装
    if ! command -v go &> /dev/null; then
        log_error "Go 未安装"
        return 1
    fi
    
    log_info "加载环境配置..."
    if ! load_env_files; then
        log_error "无法加载开发配置，请检查 .env 和 .env.local。首次使用可复制 .env.example。"
        return 1
    fi
    
    # 本地 docker-compose.dev 模式：把容器服务名映射到宿主机回环地址
    # 远程开发模式（DEV_REMOTE_HOST 或 .env.local 已设地址）则保留 .env/.env.local 中的值
    if [ -n "${DEV_REMOTE_HOST:-}" ]; then
        log_info "远程开发模式: 基础设施 → ${DEV_REMOTE_HOST}"
        export DB_HOST="${DB_HOST:-$DEV_REMOTE_HOST}"
        export REDIS_ADDR="${REDIS_ADDR:-$DEV_REMOTE_HOST:6379}"
        export DOCREADER_ADDR="${DOCREADER_ADDR:-$DEV_REMOTE_HOST:50051}"
        export MINIO_ENDPOINT="${MINIO_ENDPOINT:-$DEV_REMOTE_HOST:9000}"
        export QDRANT_HOST="${QDRANT_HOST:-$DEV_REMOTE_HOST}"
        if [ -z "${LANGFUSE_HOST:-}" ] || [ "$LANGFUSE_HOST" = "http://langfuse-web:3000" ]; then
            export LANGFUSE_HOST="http://${DEV_REMOTE_HOST}:3000"
        fi
    else
        export DB_HOST=127.0.0.1
        export DOCREADER_ADDR=127.0.0.1:50051
        export MINIO_ENDPOINT=127.0.0.1:9000
        export REDIS_ADDR=127.0.0.1:6379
        export QDRANT_HOST=127.0.0.1
    fi
    export DOCREADER_TRANSPORT="${DOCREADER_TRANSPORT:-grpc}"

    if ! check_remote_dev_connectivity; then
        return 1
    fi

    # .env.example uses /data/files for the Docker app container, where a
    # volume is mounted at that path. When the backend runs directly on the
    # host via dev-app, /data is often read-only or missing, so use a repo-local
    # writable directory unless the developer explicitly configured another
    # local storage path.
    if [ -z "${LOCAL_STORAGE_BASE_DIR:-}" ] || [ "$LOCAL_STORAGE_BASE_DIR" = "/data/files" ]; then
        export LOCAL_STORAGE_BASE_DIR="$PROJECT_ROOT/.local-data/files"
    fi
    mkdir -p "$LOCAL_STORAGE_BASE_DIR"
    
    # 确保必要的环境变量已设置
    if [ -z "$DB_DRIVER" ]; then
        log_error "DB_DRIVER 环境变量未设置，请检查 .env 文件"
        return 1
    fi
    
    log_info "环境变量已设置，启动应用..."
    log_info "数据库地址: $DB_HOST:${DB_PORT:-5432}"
    
    export CGO_CFLAGS="-Wno-deprecated-declarations -Wno-gnu-folding-constant"
    if [[ "$(uname)" == "Darwin" ]]; then
      export CGO_LDFLAGS="-Wl,-no_warn_duplicate_libraries"
    fi

    enable_anydoc_build_tag

    # 检查是否安装了 Air（热重载工具）
    if command -v air &> /dev/null; then
        log_success "检测到 Air，使用热重载模式启动..."
        log_info "修改 Go 代码后将自动重新编译和重启"
        air
    else
        log_info "未检测到 Air，使用普通模式启动"
        log_warning "提示: 安装 Air 可以实现代码修改后自动重启"
        log_info "安装命令: go install github.com/air-verse/air@latest"
        LDFLAGS="$(./scripts/get_version.sh ldflags) -X 'google.golang.org/protobuf/reflect/protoregistry.conflictPolicy=warn'"
        go run -tags "${GO_BUILD_TAGS:-}" -ldflags="$LDFLAGS" ./cmd/server
    fi
}

# 启动前端（本地）
start_frontend() {
    log_info "本地启动业问 Octo 前端..."

    cd "$PROJECT_ROOT"
    if [ -f ".env" ] || [ -f ".env.local" ]; then
        load_env_files >/dev/null 2>&1 || true
    fi
    
    cd "$PROJECT_ROOT/frontend"
    
    # 检查 npm 是否安装
    if ! command -v npm &> /dev/null; then
        log_error "npm 未安装"
        return 1
    fi
    
    # 检查依赖是否已安装
    if [ ! -d "node_modules" ]; then
        log_warning "node_modules 不存在，正在安装依赖..."
        npm install
    fi
    
    log_info "启动 Vite 开发服务器..."
    log_info "前端将运行在 http://localhost:5173"
    log_info "前端 API 代理目标: ${VITE_DEV_PROXY_TARGET:-${FRONTEND_BACKEND_URL:-http://localhost:8080}}"
    
    # 运行开发服务器
    npm run dev
}

# 解析命令
CMD="${1:-help}"
case "$CMD" in
    start)
        start_services "$@"
        ;;
    stop)
        stop_services
        ;;
    restart)
        shift
        restart_services "$@"
        ;;
    check)
        exec "$SCRIPT_DIR/check-env.sh"
        ;;
    logs)
        show_logs
        ;;
    status)
        show_status
        ;;
    app)
        start_app
        ;;
    frontend)
        start_frontend
        ;;
    help|--help|-h)
        show_help
        ;;
    *)
        log_error "未知命令: $CMD"
        show_help
        exit 1
        ;;
esac
