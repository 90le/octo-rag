# 快速开始与部署

使用团队已有的业问 · Octo RAG 工作区时，无需在本机安装服务端，向管理员获取访问地址与账号后即可登录使用。需要自建部署或本地开发时，按部署形态选择对应入口。

## 部署形态与要求

| 用途 | 入口 | 说明 |
|---|---|---|
| 团队部署 | [构建与部署](../ops/deploy.md)（`deploy/octo/compose.yaml`） | 使用本仓构建的镜像、独立数据库、对象存储、Redis 与向量库 |
| 本地源码开发 | `./scripts/dev.sh`（`docker-compose.dev.yml`） | 容器运行依赖服务，本机运行 Go 后端与 Vite 前端 |
| 个人单机使用 | [Lite Web](../LITE.md)（`make run-lite`） | 单进程 SQLite（FTS5 / sqlite-vec）+ 内存队列 |
| 命令行与工具接入 | [客户端、CLI 与 SDK](clients-and-sdk.md) | 通过 `octo-rag` CLI 或内置 MCP Server 连接已有工作区 |

> 根目录 `docker-compose.yml` 与 `./scripts/start_all.sh` 保留上游默认镜像定义，不含业问专属渠道与知识运营能力；业问团队部署请统一使用 `deploy/octo/compose.yaml`。

源码构建需要 Go 1.26（含 CGO 与 C 编译器）、Node.js / npm（前端），以及 Python 3.13 + `uv`（文档解析服务 `docreader`）。至少准备一个对话模型与一个向量模型，并确保模型地址从实际运行后端的节点可达。

## 本机源码运行 <a id="local-development"></a>

以下 Bash 命令均在仓库根目录执行：

```bash
# 1. 准备本地环境文件（保留已有配置）
test -f .env || cp .env.example .env

# 2. 启动基础设施（PostgreSQL/ParadeDB、Redis、docreader 等，加 --no-langfuse 可关闭链路追踪）
./scripts/dev.sh start
./scripts/dev.sh status

# 3. 另开终端启动 Go 后端（默认监听 :8080）
./scripts/dev.sh app

# 4. 再开终端启动前端开发服务（默认 :5173，将 /api、/files、/mcp/ 代理到后端）
cd frontend && npm ci && npm run dev
```

连接远程后端调试前端时，可在根目录 `.env.local` 中设置 `VITE_DEV_PROXY_TARGET`。使用 `curl http://localhost:8080/health` 可确认服务存活；需上传文档并完成问答验证，方可视为端到端可用。结束开发后按 Ctrl+C 停止前后端进程，再运行 `./scripts/dev.sh stop`。

## 首次使用与快速配置 <a id="quickstart"></a>

1. **注册并登录**：公开注册（`self_serve`）开启时，首次注册默认创建个人工作区并设为 Owner。团队环境通常设置 `DISABLE_REGISTRATION=true` 或邀请注册模式。首次配置系统管理员可设置 `WEKNORA_BOOTSTRAP_SYSTEM_ADMIN_EMAIL`。
2. **创建知识库与配置模型**：在「知识库」新建文档库（`document`）或问答库（`faq`），按向导选择对话模型（LLM）与向量模型（Embedding）。后端运行在容器内而 Ollama 在宿主机时，地址填写 `http://host.docker.internal:11434`。更换向量模型后需重建索引。
3. **上传资料与解析**：拖入文件或粘贴网页 URL，等待异步状态完成 `pending → processing → finalizing → completed`。支持 PDF、Office/WPS、Markdown、HTML、EPUB、图片及音频等格式。
4. **提问与核对引用**：在对话页选择知识库后提问，点击引用角标核对原文片段与定位。复杂配置详见[配置指南](configuration.md)，接口调用见[HTTP API 参考](api-reference.md)。

## 环境变量与配置要点 <a id="configuration"></a>

- **核心密钥**：`SYSTEM_AES_KEY`（32 字节）用于加密存储模型、数据源及凭据；`SYSTEM_SIGNING_KEY` 用于嵌入渠道与文件授权签名（未设置时回退到 `SYSTEM_AES_KEY`，多副本部署须一致，切勿为签名为由随意更换 `SYSTEM_AES_KEY` 导致历史密文失效）。
- **外部访问地址**：`APP_EXTERNAL_URL` 用于生成 `/r/:token` 短时资源直链及 MCP OAuth 回调；`FRONTEND_BASE_URL` 用于 OIDC 回调与内部原件取件；`WEKNORA_WEB_DIR` 可在标准版进程内托管已构建的前端静态产物。
- **出站 SSRF 防护**：开启 `SSRF_DNS_WHITELIST_ONLY` 时，仅允许白名单主机出站；需将内部模型或数据源主机加入 `SSRF_WHITELIST` 或 `SSRF_WHITELIST_EXTRA` 后重建 `app` 与 `docreader` 容器。
- **Lite 模式**：复制 `.env.lite.example` 为 `.env.lite`，按需配置后执行 `make run-lite` 或 `make package-lite`，详见 [Lite 说明](../LITE.md)。

## ParadeDB 存量库升级 <a id="paradedb-upgrade"></a>

生产与开发模板使用 `paradedb/paradedb:v0.25.11-pg17`。从 `0.22.x` 同主版本（PostgreSQL 17）升级时，替换镜像后必须同步升级扩展 catalog，否则新二进制与旧 SQL 函数签名不匹配会导致实例崩溃：

1. 停止 `app`、Langfuse 等全部数据库写入方，并在数据卷之外执行逻辑全库备份（`pg_dumpall`）。
2. 仅升级 `postgres` 容器镜像至 `paradedb/paradedb:v0.25.11-pg17` 并等待就绪。
3. 在业务库及所有已安装 `pg_search` 或 `vector` 扩展的库中执行 SQL 升级并核验版本：

```sql
ALTER EXTENSION pg_search UPDATE;
ALTER EXTENSION vector UPDATE;
SELECT extname, extversion FROM pg_extension WHERE extname IN ('pg_search', 'vector');
SELECT * FROM paradedb.version_info();
```

`pg_search` 与 `paradedb.version_info()` 应均为 `0.25.11`，`vector` 为 `0.8.4`。禁止在新镜像上降级扩展或依赖 `down.sql` 回退，回退必须使用升级前备份恢复到独立卷。

## 常见排障 <a id="troubleshooting"></a>

使用 `deploy/octo/compose.yaml` 部署时，可用只读命令核查容器与日志（共享日志前先脱敏）：

```bash
docker compose --env-file "${OCTO_ENV_FILE:?请设置私有配置文件路径}" -f deploy/octo/compose.yaml ps
docker compose --env-file "${OCTO_ENV_FILE:?请设置私有配置文件路径}" -f deploy/octo/compose.yaml logs --tail=200 app docreader
```

| 现象 | 排查方向 |
|---|---|
| 上传后长期处于 `processing` | 检查 `docreader` 容器状态、连通性及日志；核对 `MAX_FILE_SIZE_MB`（默认 50）与 `WEKNORA_DOCUMENT_PROCESS_TIMEOUT` |
| 检索结果为空或无引用 | 确认文档已达 `completed`；核对向量模型一致；必要时调低检索阈值或在知识库检查重建索引 |
| 图片本机可见但跨设备打不开 | 检查返回路径是否指向 `localhost` 或内网地址；确认 `APP_EXTERNAL_URL` 或存储后端预签名配置 |
| 提示「仅允许白名单出站」 | 已开启 `SSRF_DNS_WHITELIST_ONLY`，将目标域名/主机加入 `SSRF_WHITELIST` 或 `SSRF_WHITELIST_EXTRA` |
| 端口冲突返回 HTML 404 | 检查 `SEARXNG_PORT` 是否与 `APP_PORT`（默认 `8080`）冲突 |
| 嵌入页提示签名键未配置 | 检查 `SYSTEM_SIGNING_KEY` / `SYSTEM_AES_KEY` 长度（须 ≥ 16，不得沿用示例占位值） |
| 拉取 MinIO 镜像报 401 | 模板已统一切换为 `pgsty/minio`，自定义编排需同步替换镜像 |

### 数据库迁移失败 <a id="database-migrations"></a>

应用默认仅在显式允许时启动迁移（生产模板固定 `AUTO_MIGRATE=false`、`AUTO_RECOVER_DIRTY=false`）。遇到迁移失败时，**不要假设已自动回滚，也不要删除数据卷或直接跳号**。

1. 先只读检查当前版本与扩展状态（PostgreSQL 迁移在 `migrations/versioned/`，SQLite 迁移在 `migrations/sqlite/`）：

```sql
SELECT version, dirty FROM schema_migrations;
SELECT name, default_version, installed_version FROM pg_available_extensions WHERE name IN ('pg_trgm', 'vector', 'pg_search');
```

2. 若因缺失 `pg_trgm`、`vector` 或 `pg_search` 导致失败，需由数据库管理员安装对应扩展包并在目标库启用。
3. 若出现历史并发建索引中断留下的 `INVALID` 索引（如 `idx_messages_session_created_id`），先确认并 `DROP INDEX CONCURRENTLY IF EXISTS` 清理无效索引，再恢复迁移。
4. 仅在停止写入并确认库结构与上一成功版本完全一致后，使用 `octo-migrate`（或对应迁移命令）修正 `dirty` 状态并继续升级，详见[上线流程](../ops/release-procedure.md)与[运维手册](../ops/runbook.md)。

## 云镜像维护脚本 <a id="cloud-image-scripts"></a>

`scripts/cloud-image/` 中的 `prepare.sh`、`cleanup.sh` 与 `firstboot.sh` 仅用于专用、可丢弃的 Linux 云镜像制作机（`cleanup.sh` 会清除制作机数据、密钥与 SSH 授权并关机）。常规团队或单机部署请直接使用[构建与部署](../ops/deploy.md)与本指南前述流程。
