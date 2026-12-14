# 开发指南

从 [90le/octo-rag](https://github.com/90le/octo-rag) 检出业问源码，先查阅[仓库协作规范](https://github.com/90le/octo-rag/blob/main/AGENTS.md)和涉及模块的说明。请在仓库根目录运行下面的只读检查，核对实际版本、迁移和改动范围。Windows 没有 `python3` 时可使用 `python`。

```bash
python3 scripts/ai_context.py --summary
python3 scripts/ai_context.py --impact
```

开发环境使用 `docker-compose.dev.yml` 启动依赖服务，并支持独立运行 Go 后端、Web 前端和 docreader。代码修改后按所在模块执行构建与测试，再检查相关集成路径。

## 技术栈与环境要求 <a id="_1-技术栈与环境要求"></a>

下表列出业问的主服务、解析器、前端和独立命令行工具。

| 组件 | 目录 | 语言 / 运行时 | 版本要求（来源） |
| --- | --- | --- | --- |
| 主后端 `app` | `cmd/server` + `internal/` | Go | **Go 1.26.0**（`go.mod` 中 `go 1.26.0`），需 CGO（DuckDB、sqlite-vec 绑定） |
| 文档解析服务 `docreader` | `docreader/` | Python + gRPC | **Python >= 3.13**（`docreader/pyproject.toml` 中 `requires-python`），依赖用 **uv** 管理（仓库含 `uv.lock`，Docker 内 `uv sync --locked`） |
| 前端 `frontend` | `frontend/` | Node.js + Vue 3 | 使用 [前端 CI](https://github.com/90le/octo-rag/blob/main/.github/workflows/frontend.yml) 所指定的 Node.js 和仓库锁文件 |
| CLI | `cli/`（独立 Go module） | Go | Go 1.26（`.github/workflows/cli.yml` 矩阵 `go: ['1.26']`） |

按需准备 Docker Compose、uv、golangci-lint v2 和数据库迁移工具。Swagger 使用仓库锁定的生成器，修改接口注释后运行 `make docs` 和 `make docs-check`。

## 快速开始：开发模式（推荐） <a id="_2-快速开始-开发模式-推荐"></a>

开发模式在 Docker 中运行基础设施，在本地运行 `app` 和 `frontend`。修改应用代码后可直接重启进程，无需重建依赖镜像。入口为 `scripts/dev.sh`，Makefile 的 `dev-*` 目标封装了相应操作。

```bash
# 1. 准备环境变量：dev.sh 会加载 .env（必须存在），再用 .env.local 覆盖（可选）
test -f .env || cp .env.example .env

# 2. 启动基础设施（ParadeDB/Postgres + Redis + docreader，默认还带 Langfuse）
make dev-start                      # 等价 ./scripts/dev.sh start
# 可选，若要附加 Qdrant，改用 make dev-start DEV_ARGS=--qdrant

# 3. 另开终端：本地跑后端（内部执行 go run -ldflags=... ./cmd/server）
make dev-app                        # 等价 ./scripts/dev.sh app

# 4. 再开终端：本地跑前端（cd frontend && npm install && npm run dev）
make dev-frontend                   # 等价 ./scripts/dev.sh frontend

# 其他
make dev-status   # 查看容器状态
make dev-logs     # 查看日志
make dev-stop     # 停止
make dev-restart  # 重启
```

前端 dev server 监听 `5173`（`frontend/vite.config.ts` 中 `server.port: 5173`），把 `/api`、`/files` 与 `/mcp/` 代理到后端。代理目标依次取进程环境变量 `VITE_DEV_PROXY_TARGET`、`FRONTEND_BACKEND_URL`，两者都未设置或为空时使用 `http://localhost:8080`。`DEV_PROXY_TARGET` 是配置文件中的内部常量，不是环境变量。

连接远程后端时，可在仓库根目录的 `.env.local` 中设置（将示例地址替换为实际后端地址）：

```bash
VITE_DEV_PROXY_TARGET=https://kb.example.com
```

然后在仓库根目录运行 `make dev-frontend`；脚本会先加载根目录 `.env`，再用 `.env.local` 覆盖，并将变量导出给 Vite。修改代理目标后需要重启前端开发服务器。

如果直接在 `frontend/` 目录运行 npm 命令，应显式传入环境变量；该方式不会经过脚本加载仓库根目录的环境文件：

```bash
cd frontend
VITE_DEV_PROXY_TARGET=https://kb.example.com npm run dev
```

`vite preview`（端口 `4173`）用生产构建产物起服务，是最接近 release 镜像的验证环境。它使用相同的代理路径和目标选择规则，可在 `frontend/` 目录执行 `npm run build` 后，用 `VITE_DEV_PROXY_TARGET=https://kb.example.com npm run preview` 连接远程后端。

### docker-compose.dev.yml 服务清单 <a id="_2-1-docker-compose-dev-yml-服务清单"></a>

`docker-compose.dev.yml` 只包含依赖服务，不含 `app`/`frontend`。默认启动与 profile 可选服务如下（profile 通过 `dev.sh start` 的参数开启）：

| 服务 | 镜像 | 端口（默认） | 启动条件 |
| --- | --- | --- | --- |
| `postgres` | `paradedb/paradedb:v0.25.11-pg17`（自带 pg_search/BM25） | `5432` | 默认启动 |
| `redis` | `redis:7.0-alpine`（`--requirepass`） | `6379` | 默认启动 |
| `docreader` | 本地构建 `docker/Dockerfile.docreader` | `50051`（gRPC） | 默认启动 |
| `searxng`（+`searxng-init`） | `searxng/searxng:latest` | `127.0.0.1:8888` | `--searxng` / `--full`（compose profile `searxng`） |
| `minio` | `pgsty/minio:latest` | `9000` / 控制台 `9001` | `--minio` / `--full` |
| `qdrant` | `qdrant/qdrant:v1.16.2` | `6333` / `6334` | `--qdrant` / `--full` |
| `opensearch` | `opensearchproject/opensearch:3.3.2`（关闭 security，纯 HTTP） | `9200` | profile `opensearch` / `full` |
| `opensearch-dashboards` | `opensearchproject/opensearch-dashboards:3.3.0` | `5601` | profile `opensearch-ui`（按需单独启动） |
| `milvus` | `milvusdb/milvus:v2.6.11`（standalone，内嵌 etcd） | `19530` / `9091` | profile `milvus` / `full` |
| `neo4j` | `neo4j:latest`（APOC 插件） | `7474` / `7687` | `--neo4j` / `--full` |
| `dex` | `dexidp/dex:latest`（OIDC 测试身份源，配置 `misc/dex-config.yaml`） | `5556` | `--dex` / `--full` |
| `langfuse-web` / `langfuse-worker` / `langfuse-clickhouse` / `langfuse-minio` / `langfuse-db-init` | Langfuse v3 自建栈，复用 dev 的 postgres（独立 `langfuse` 库）与 redis（DB 1） | web `3000`、minio `9100/9101` | `--langfuse`（`dev.sh` 默认开启，`--no-langfuse` 关闭） |
| `odl-hybrid` | 本地构建 `docker/Dockerfile.odl-hybrid`（Docling PDF 后端） | `5002` | `--odl-hybrid`（镜像较大，按需） |
| `sandbox` | `wechatopenai/weknora-sandbox`（Skills 脚本执行沙箱，仅 build/pull，非常驻） | - | profile `full` |

`dev.sh start` 的可选参数：`--minio`、`--qdrant`、`--neo4j`、`--dex`、`--langfuse`（默认开）、`--no-langfuse`、`--odl-hybrid`、`--full`（全部可选服务，不含 odl-hybrid）。通过 Makefile 传参：`make dev-start DEV_ARGS=--odl-hybrid`。

### 本地单独跑 docreader <a id="_2-2-本地单独跑-docreader"></a>

`dev-start` 默认把 docreader 跑在容器里；如需本地调试 Python 代码：

```bash
# 从仓库根目录启动
uv sync --project docreader --locked
uv run --project docreader python -m docreader  # 监听 DOCREADER_GRPC_PORT（默认 50051）
```

docreader 的大量调优参数（PDF 渲染 DPI、扫描件判定、SSRF 白名单、gRPC TLS 等）以 `DOCREADER_*` 环境变量注入，完整清单见 `docker-compose.dev.yml` 的 `docreader.environment` 段。

### Lite 模式（零外部依赖） <a id="_2-3-lite-模式-零外部依赖"></a>

Lite 模式把 SQLite（+sqlite-vec）与内存队列编译进单个二进制，适合快速体验与桌面端：

```bash
make build-lite     # 先构建前端到 web/，再 CGO 构建 Go（tags: sqlite_fts5）；SKIP_FRONTEND=1 跳过前端
make run-lite       # 依赖 .env.lite，构建并启动 Lite
make package-lite   # 打 tarball 发行包（scripts/package-lite.sh）
make package-mac-app  # 打 macOS .app（scripts/package-mac-app.sh）
```

## Makefile 常用目标 <a id="_3-makefile-目标全览"></a>

以下目标定义在根目录 `Makefile`，`make help` 也有一份中文帮助。

### 基础构建与运行 <a id="_3-1-基础构建与运行"></a>

| 目标 | 作用 |
| --- | --- |
| `build` | 构建后端，使用 `BINARY_NAME` 自定义输出名 |
| `run` | 先 `build` 再启动生成的后端程序 |
| `test` | `go test -v ./...` |
| `clean` | `go clean` 并删除二进制 |
| `build-prod` | 生产构建：CGO_ENABLED=1，`-ldflags "-w -s"` 注入 Version/CommitID/BuildTime/GoVersion（`internal/handler` 包变量），并设置 protobuf `conflictPolicy=warn`（规避 qdrant/milvus proto 冲突） |
| `fmt` | `go fmt ./...` |
| `lint` | 全仓检查。日常改动按下方合并基线限定新增问题 |
| `deps` | `go mod download` |
| `docs` | `go run ./scripts/swagger-gen -o ./docs`（固定 `go.mod` 中的 `swag` 版本，含 `./docs/swag.overrides`）生成 `docs/swagger.json` 与 `docs/swagger.yaml`（`docs/docs.go` 通过 `//go:embed swagger.json` 复用） |
| `docs-check` | `go test ./docs/...`，校验 Swagger 生成物与 Go 注解同步及路由/Schema 契约 |
| `install-swagger` | 安装 `swag` CLI |

### Docker 镜像与服务管理 <a id="_3-2-docker-镜像与服务管理"></a>

本地只用 `make dev-start` 启动开发依赖。根目录的 `start-all`、`docker-run` 和相关镜像目标沿用上游名称与编排。业问使用 [`deploy/octo/compose.yaml`](https://github.com/90le/octo-rag/blob/main/deploy/octo/compose.yaml) 与本仓库构建的三类镜像，具体构建入口见[安装部署](../01-getting-started/02-installation.md#octo-deployment)。

### 数据库迁移（详见《数据库与迁移》一章） <a id="_3-3-数据库迁移-详见《数据库与迁移》一章"></a>

下面是开发工具索引。数据库变更先查 `python3 scripts/ai_context.py --migrations`。在隔离库演练迁移，线上迁移需单独授权，生产回滚见[回滚流程](https://github.com/90le/octo-rag/blob/main/docs/ops/rollback.md)。

| 目标 | 作用 |
| --- | --- |
| `migrate-up` / `migrate-down` | `scripts/migrate.sh up / down` |
| `migrate-version` | 查看当前迁移版本 |
| `migrate-create name=xxx` | 创建一对新迁移文件 |
| `migrate-force version=N` | 强制设置版本（dirty state 恢复） |
| `migrate-goto version=N` | 迁移到指定版本 |

### 开发模式与 Lite <a id="_3-4-开发模式与-lite"></a>

| 目标 | 作用 |
| --- | --- |
| `dev-start` / `dev-stop` / `dev-restart` / `dev-logs` / `dev-status` | `scripts/dev.sh start/stop/restart/logs/status`（支持 `DEV_ARGS` 传 profile 参数） |
| `dev-app` | 本地 `go run ./cmd/server`（带版本 ldflags） |
| `dev-frontend` | 本地 `npm run dev` |
| `build-lite` / `run-lite` / `package-lite` / `package-mac-app` | Lite 模式构建/运行/打包（见 2.3） |
| `download_spatial` | `go run cmd/download/duckdb/duckdb.go` 下载 DuckDB spatial 扩展（数据分析工具用） |

### 模型厂商目录 <a id="_3-5-模型厂商目录"></a>

| 目标 | 作用 |
| --- | --- |
| `model-catalog-generate` | `python3 scripts/model-catalog/generate.py`，重新生成厂商目录的元数据与协议覆盖 |
| `model-catalog-check` | 校验生成结果是否最新，并运行 `go test ./internal/models/...`（CI 同样校验） |
| `model-catalog-diff` | 对比 models.dev 输出模型元数据差异报告，仅供人工审阅，不写回文件；可用 `VENDOR=deepseek` 只看单个厂商 |

厂商接入方式见[扩展点](03-extension-points.md)。

## 测试体系 <a id="_4-测试体系"></a>

### Go 单元测试（主模块） <a id="_4-1-go-单元测试-主模块"></a>

```bash
make test          # go test -v ./...
# 或按包运行：
go test ./internal/infrastructure/chunker/...
go test -run TestXxx ./internal/application/service/...
```

主模块测试广泛使用 `go-sqlmock`、`miniredis` 等内存替身（见 `go.mod`），大部分无需真实数据库即可运行。部分包依赖 CGO（DuckDB/sqlite-vec）。

### docreader 测试（Python） <a id="_4-2-docreader-测试-python"></a>

测试位于 `docreader/tests/`，使用标准库 `unittest` 编写（文件内 `unittest.main()`），覆盖解析路由、并发、EPUB/Excel/MHTML/PDF 解析、SSRF 防护等：

```bash
cd docreader
uv sync
uv run python -m unittest discover -s tests -v      # 全部
uv run python -m unittest tests.test_parser_routing  # 单个
```

### CLI 测试与验收测试 <a id="_4-3-cli-测试与验收测试"></a>

`cli/` 是独立 Go module，自带 `cli/Makefile`：

```bash
cd cli
make test            # go test ./...
make test-coverage   # 带覆盖率
go vet ./...
```

跨切面的契约/集成测试集中在 `cli/acceptance/`（见 `cli/acceptance/doc.go`）：

- `cli/acceptance/contract/` — envelope JSON 输出形状 golden 测试 + error.code 注册表一致性；
- `cli/acceptance/e2e/` — 对隔离业问服务器的黑盒测试（testscript 风格），需要环境变量指向测试服务器；CI 侧由 `.github/workflows/cli-e2e.yml` 承载，**按需触发**（`workflow_dispatch` 手动，或给 PR 打 `acceptance-e2e` 标签），使用 secrets `WEKNORA_E2E_HOST` / `WEKNORA_E2E_TOKEN`。

### tests/ 目录与前端测试 <a id="_4-4-tests-目录与前端测试"></a>

- `tests/miniprogram/miniprogram.test.js` — 小程序客户端的集成测试（Node 测试脚本），是 `tests/` 目前唯一内容；
- 前端：`cd frontend && npm run type-check`（vue-tsc）与 `npm test`（`tsx --test`，Node test runner）。

## 代码规范与提交流程 <a id="_5-代码规范与提交流程"></a>

### Go 代码规范 <a id="_5-1-go-代码规范"></a>

仓库根 `.golangci.yml`（golangci-lint v2 配置格式）：

```yaml
version: 2
linters-settings:
  lll:
    line-length: 120
    tab-width: 4
linters:
  enable:
    - lll           # 控制行宽（120 列）
    - govet
    - revive
formatters:
  enable:
    - gofmt
    - gofumpt
```

按改动范围运行检查。以目标分支为合并基线，避免把历史问题混入这次结果。

```bash
golangci-lint run --new-from-merge-base=origin/main ./...
python3 scripts/ai_verify.py
```

Git 钩子可按[上手指南](https://github.com/90le/octo-rag/blob/main/docs/workflow/onboarding.md)选择安装。缺少 CGO 或内存紧张的环境可在本地运行针对性测试，再由 CI 完成完整构建、集成与跨平台验证。

新增或升级第三方依赖、改动随发行物分发的数据文件时，需同步更新 `THIRD_PARTY_NOTICES.md` 与 `licenses/`，并用 `scripts/check-license-bundle.sh` 自检（`app.yml` 会执行同样的检查）。

### CI 与提交流程 <a id="_5-2-ci-与提交流程"></a>

1. 从最新 `origin/main` 创建主题分支。涉及上游功能时，按[上游迁移流程](https://github.com/90le/octo-rag/blob/main/docs/workflow/upstream.md)比较两端代码和测试，复用[现有扩展点](./03-extension-points.md#octo-extensions)。
2. 在同一改动中补回归测试和对应文档。产品变化按用户能感知的结果归并到 `CHANGELOG.md` 的「未发布」，提交号与逐项取舍留在迁移记录中。例行开发保持现有版本号。
3. 按模块运行测试与 `python3 scripts/ai_verify.py`。提交前用 `git diff --check` 检查格式。产品手册改动可单独运行下方检查，核对链接、截图与内置索引。
4. 按模板提交 PR，分别列明源码检查、自动化测试、隔离环境和真实环境的结果。需要真实外发、数据库迁移或切换生产时，先取得本次授权。通过相关检查后以 merge commit 合入主线。

```bash
python scripts/check_docs.py
go test ./internal/productdocs
```

完整前端、后端、CLI、解析器和手册检查见[开发流程](https://github.com/90le/octo-rag/blob/main/docs/workflow/development.md)与[当前工作流](https://github.com/90le/octo-rag/tree/main/.github/workflows)。独立包的发布状态以[业问发布记录](https://github.com/90le/octo-rag/releases)为准。

## 调试技巧 <a id="_6-调试技巧"></a>

### 日志级别 <a id="_6-1-日志级别"></a>

日志实现在 `internal/logger/logger.go`（logrus）。级别由环境变量 `LOG_LEVEL` 控制，取值 `debug` / `info` / `warn`（`warning`）/ `error` / `fatal`，未设置或非法时默认 **debug**（`getLogLevelFromEnv()`）。`LOG_PATH` 控制输出路径；两者在 `main()` 加载 `.env` 后即时生效。docreader 侧同样读取 `LOG_LEVEL`（compose 中透传）。

每个请求带 `X-Request-ID` 贯穿 app 与 docreader 日志（docreader 的 `init_logging_request_id`），排查问题时先抓 request id。

### GIN_MODE 与 Swagger <a id="_6-2-gin-mode-与-swagger"></a>

- `GIN_MODE=release` 时禁用 Swagger UI（`internal/router/router.go`）、并影响 embed channel 的安全行为。本地源码开发可设为 `debug`；Docker Compose 未设置此变量时默认使用 `release`。
- Swagger 由 **app 后端**提供。默认地址为 `http://localhost:8080/swagger/index.html`；Compose 中若修改了 `APP_PORT`，应使用该宿主机映射端口。前端端口（默认 `80`）和 Vite 开发端口（默认 `5173`）没有配置 `/swagger/` 代理。
- 发布镜像已包含 Swagger 文档；只有修改接口注释、需要重新生成文档并构建后端时，才需要运行 `make docs`。

#### 开发环境访问步骤

只在隔离开发环境将 `.env.local` 中的 `GIN_MODE` 设置为 `debug`，再重新运行 `./scripts/dev.sh app`。直接访问后端的 Swagger 页面。业问团队部署模板默认只公开前端，调试时使用独立本地服务。验证结束后恢复开发配置并重启本地进程。

#### 打开后空白或加载失败

先检查请求是否到达后端（下面以默认后端端口 `8080` 为例）：

```bash
curl -i http://localhost:8080/swagger/index.html
curl -i http://localhost:8080/swagger/doc.json
```

正常情况下，两者返回 `200`：前者是包含 `swagger-ui` 的 HTML，后者是包含 `swagger` 和 `paths` 字段的 JSON。

| 现象 | 排查方向 |
| --- | --- |
| 状态码为 `200`，但 HTML 是普通前端页面（含 `<div id="app">`），页面空白或跳到登录页 | 请求落入了前端的 SPA 回退。改用 app 后端映射端口；登录前端不会为它增加 `/swagger/` 代理。 |
| 后端返回 `401` 或 `404`，没有 Swagger UI | 核对访问端口以及容器内实际的 `GIN_MODE`；`release` 模式不注册 Swagger 路由，未匹配的请求可能进入认证中间件。 |
| Swagger UI 出现，但提示无法加载 API 定义 | 单独检查同一后端的 `/swagger/doc.json` 响应；如使用自建反向代理，确保整个 `/swagger/` 路径及静态资源都被转发到 app。 |

### 数据库与迁移调试 <a id="_6-3-数据库与迁移调试"></a>

- `AUTO_MIGRATE=false` 可关闭启动时自动迁移；`AUTO_RECOVER_DIRTY`（默认开启，设为 `false` 关闭）控制 dirty state 自动恢复（`internal/container/container.go`）。迁移失败只告警不阻断启动，注意看启动日志里的 `Database migration failed`。
- `make migrate-version` 快速确认 schema 版本。

### LLM 链路观测（Langfuse） <a id="_6-4-llm-链路观测-langfuse"></a>

`dev.sh start` 默认拉起自建 Langfuse（`http://localhost:3000`）。本地 `go run` 的 app 需要导出：

```bash
export LANGFUSE_HOST=http://localhost:3000
export LANGFUSE_PUBLIC_KEY=pk-lf-xxx
export LANGFUSE_SECRET_KEY=sk-lf-xxx
```

即可在 Langfuse UI 中查看每次会话的模型调用 trace（文档处理 span 亦落库到 `knowledge_processing_spans` 表，前端可视化）。

### pprof <a id="_6-5-pprof"></a>

当前代码中**未内置** `net/http/pprof` 端点（`internal/`、`cmd/` 下无 pprof 引用）。如需性能剖析，可临时在 `cmd/server/main.go` 中 `import _ "net/http/pprof"` 并起一个独立 `http.ListenAndServe("localhost:6060", nil)`，或使用 `go test -bench . -cpuprofile` 针对具体包剖析。

### 分块策略诊断 <a id="_6-6-分块策略诊断"></a>

chunker 提供 `SplitWithDiagnostics()`（`internal/infrastructure/chunker/strategy.go`），返回策略链选择、各 tier 被拒原因与文档画像，配合 `LOG_LEVEL=debug`（`chunker: tier %s rejected` 日志）可排查分块效果问题。

### 云镜像维护脚本 <a id="cloud-image-scripts"></a>

上游的 `scripts/cloud-image/` 用于在专用、可丢弃的 Linux 制作机上准备分发镜像。常规部署使用[安装部署](../01-getting-started/02-installation.md)，不需要运行这些脚本。

- `prepare.sh` 下载 `WEKNORA_REF` 对应的运行文件、拉取镜像并安装 systemd 服务。该引用还用于设置镜像版本，必须确认对应镜像标签存在。随仓库提供的 systemd 单元固定使用 `/opt/WeKnora`，只修改脚本的目录变量不足以迁移安装位置。
- `cleanup.sh` 清除制镜像机的数据、密钥、SSH 授权、日志与 Docker 缓存并关机；其影响不限于 `/opt/WeKnora` 目录，只能用于检查过的专用制作机。
- `firstboot.sh` 在新实例上生成密钥、写入 `.env` 并启动 Compose；完成后禁用首启服务，不会自删除脚本。

制镜像前需检查脚本与所选版本是否匹配。分发前必须用新实例验证启动、服务健康和密钥独立性；本说明不代表当前脚本已通过特定云平台的部署或上架验收。

首启排障查看 `journalctl -u weknora-firstboot`、`/var/log/weknora-firstboot.log` 与 `/opt/WeKnora` 下的 Compose 状态。`.firstboot.done` 在生成密钥之后、启动 Compose 之前写入，标记存在不代表服务健康。启动失败时保留已生成的 `.env` 和标记，修复原因后重新启动 Compose；删除标记重新生成密钥可能造成配置与已初始化数据库不一致。
