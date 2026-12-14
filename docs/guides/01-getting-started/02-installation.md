# 安装部署

**使用团队已有的业问 Octo 时，无需在个人电脑上安装服务器。** 向管理员索取入口和工作区权限，然后按[快速上手](./03-quickstart.md)提问。

## 部署形态总览

| 目的 | 入口 | 需要准备 |
| --- | --- | --- |
| 本地开发、评估功能 | [在本机运行源码](#local-development) | Docker Compose、Bash、Go、CGO、Node.js 和 npm |
| 团队部署 | [使用业问编排模板](#octo-deployment) | 本仓库构建的镜像，独立的数据库、存储、网络和模型配置 |
| 个人使用、本地验证 | [Lite 与桌面应用](#lite) | 本机构建，使用 SQLite 和内存队列 |
| 已有服务，只需命令行或工具接入 | [Octo CLI](../05-clients/02-cli.md) 或 [MCP](../03-features/08-mcp.md) | 现有工作区的访问权限 |

> **先确认镜像来源**
根目录 `docker-compose.yml`、`scripts/start_all.sh` 和 `helm/` 的默认配置沿用上游 `wechatopenai/weknora-*` 镜像。启动这些镜像后会看到上游系统，缺少业问专属的群聊、知识运营等改动。业问团队部署使用 `deploy/octo/compose.yaml`，本地开发使用 `docker-compose.dev.yml`。


## 硬件与依赖要求

- 源码构建需要 Go 1.26、可用的 C 工具链和前端依赖。Node.js 版本与[前端 CI](https://github.com/90le/octo-rag/blob/main/.github/workflows/frontend.yml)对齐。单独开发文档解析服务还需 Python 3.13 和 uv。
- 预留数据库、上传文件与索引空间。解析涉及 LibreOffice、浏览器组件或扫描件时，按代表性文件的实测峰值规划内存和并发。本地推理还需单独计算模型开销。
- 准备一个对话模型和一个向量模型。可接入本地 Ollama 或[模型服务](../03-features/06-models.md)。服务地址须从实际调用模型的后端进程可达。

## 在本机运行源码 <a id="local-development"></a>

以下命令使用 Bash。三个终端都从同一个仓库根目录执行。仅使用本机开发库，先检查已有的 `.env` 和 `.env.local`。开发配置可能启用自动迁移，`DEV_REMOTE_HOST` 会让脚本跳过本地基础设施并连接指定环境。

### 1. 获取源码，启动开发依赖 <a id="_1-获取源码-启动开发依赖"></a>

```bash
git clone https://github.com/90le/octo-rag.git
cd octo-rag
test -f .env || cp .env.example .env
```

检查并填写本地配置，保留自己的密钥和密码，不要提交这些文件。已检出仓库时跳过克隆步骤。需要复现已发布版本时，在准备环境前检出[业问发布记录](https://github.com/90le/octo-rag/releases)中的对应标签。

```bash
./scripts/dev.sh start
./scripts/dev.sh status
```

该步骤使用容器提供 PostgreSQL、Redis、docreader 等基础设施。首次构建解析镜像需要时间。如果不做链路观测，可在 `start` 后加 `--no-langfuse`。可选服务和独立运行解析器的方法见[开发指南](../06-development/01-dev-guide.md)。

### 2. 另开终端运行后端 <a id="_2-另开终端运行后端"></a>

```bash
./scripts/dev.sh app
```

脚本会加载 `.env` 和可选的 `.env.local`。本地模式会把容器服务名映射到宿主机回环地址。等后端完成启动，保留该终端观察日志。

### 3. 第三个终端运行前端 <a id="_3-第三个终端运行前端"></a>

```bash
cd frontend
npm ci
npm run dev
```

打开 Vite 输出的地址，默认 `http://localhost:5173`。前端的 `/api` 请求默认代理到 `http://localhost:8080`。如果后端监听地址不同，按[开发指南](../06-development/01-dev-guide.md)设置 `VITE_DEV_PROXY_TARGET`。

### 4. 验证与停止 <a id="_4-验证与停止"></a>

- 先确认开发依赖状态和后端 `/health` 响应。再按[快速上手](./03-quickstart.md)上传测试文档，等待解析完成，提问后打开引用核对原文。
- 只验证知识库问答时，无需连接真实群聊。渠道配置和发送行为可在独立的测试工作区验证。
- 结束开发时，在前后端终端按 Ctrl+C，从仓库根目录执行 `./scripts/dev.sh stop` 停止依赖。保留数据卷供下次使用。

## 使用业问编排模板 <a id="octo-deployment"></a>

[部署模板](https://github.com/90le/octo-rag/tree/main/deploy/octo)编排应用、前端、解析器、PostgreSQL、Redis、Milvus、Neo4j 和向量适配服务。模板仅将前端入口发布到宿主机。外部入口、对象存储和独立沙箱按环境另行配置。

```mermaid
flowchart LR
    User["浏览器或客户端"] --> FE["前端入口"]
    FE --> APP["业问后端"]
    APP --> DR["文档解析服务"]
    APP --> PG[("PostgreSQL")]
    APP --> RD[("Redis")]
    APP --> VDB[("Milvus")]
    APP --> GRAPH[("Neo4j")]
    APP --> MODELS["模型服务与向量适配器"]
```

### 镜像构建

从同一个经过验证的干净提交构建镜像。以下为首次部署时的镜像来源，完整构建参数、子路径设置和存储边界见[构建与部署](https://github.com/90le/octo-rag/blob/main/docs/ops/deploy.md)。

| 配置项 | 构建入口 | 核对项 |
| --- | --- | --- |
| `OCTO_APP_IMAGE` | `docker/Dockerfile.app` | 注入根目录 `VERSION` 和完整提交号，保留 Anydoc |
| `OCTO_UI_IMAGE` | `frontend/Dockerfile` | 构建上下文为 `frontend/`，注入同一提交号 |
| `OCTO_DOCREADER_IMAGE` | `docker/Dockerfile.docreader` | 构建并验证解析器。升级时如果解析器和构建文件都没变，可复用经过验证的镜像 |

### 配置与首次启动

1. 复制 `deploy/octo/compose.env.example` 到未跟踪的私有配置文件，填入上述镜像标识、访问地址、存储和独立凭据。
2. 将 `$OCTO_ENV_FILE` 设置为该文件的实际路径，运行下方命令检查解析结果。`--quiet` 让检查不会把完整环境配置打印到日志。
3. 按[上线流程](https://github.com/90le/octo-rag/blob/main/docs/ops/release-procedure.md)核对依赖、迁移、备份和回滚条件，在隔离环境验证后再安排获批的切换。模板默认 `AUTO_MIGRATE=false`，单独的 `migrate` 服务只在显式选择时执行。
4. 核对应用和前端显示的提交、登录与权限、文档解析、搜索和问答引用。模板解析通过只说明配置可读取。

```bash
docker compose --env-file "${OCTO_ENV_FILE:?请设置私有配置文件路径}" -f deploy/octo/compose.yaml config --quiet
```

### 版本升级

从[更新日志](https://github.com/90le/octo-rag/blob/main/CHANGELOG.md)确认已发布版本与未发布改动，按[上线流程](https://github.com/90le/octo-rag/blob/main/docs/ops/release-procedure.md)准备目标提交和恢复演练。有历史 PostgreSQL 数据时，还需确认数据库镜像与 `pg_search` 扩展的版本，见 [ParadeDB 升级说明](06-paradedb-upgrade.md)。

## Lite 与桌面应用 <a id="lite"></a>

桌面端面向本机与低资源环境，底层都是同一套 Lite 运行时（单进程 + SQLite + 内存队列），只是分发与启动方式不同：**单二进制**（命令行启动，也可作为后台服务）、**桌面应用**（图形界面，双击启动）。知识库与问答能力一致；免注册登录、本机沙箱与绑定本机项目目录只在桌面应用中提供。

### Lite 运行时 <a id="_7-1-lite-运行时-零外部依赖"></a>

Lite 模式通过编译期 `EDITION=lite` 与运行期 `.env.lite` 环境实现「一进程跑全套」：

- **数据库**：`DB_DRIVER=sqlite` + `DB_PATH=./data/weknora.db`，编译加 `-tags "sqlite_fts5"`；
- **检索**：`RETRIEVE_DRIVER=sqlite`，走 SQLite FTS5 全文检索 + sqlite-vec 向量检索，无需任何向量数据库；
- **队列/流**：`STREAM_MANAGER_TYPE=memory`（`internal/stream/factory.go`），不需要 Redis，Asynq 分布式队列在 Lite 模式下为内存/no-op；
- **前端**：`make build-lite` 会把 `frontend/dist` 复制为仓库根的 `web/`，二进制直接内嵌托管静态资源（`WEKNORA_WEB_DIR` 可指定目录，router 的 `serveFrontendStatic` 提供服务）；
- **文档解析**：仍可选连本地 docreader（`DOCREADER_ADDR=127.0.0.1:50051`）；
- **沙箱**：单二进制启动时不预置后端，可在设置页按空间配置 Docker、CubeSandbox 或 E2B；桌面应用的会话在未指定远程沙箱时使用本机操作系统沙箱，见[桌面客户端](../05-clients/05-desktop.md)。

```bash
test -f .env.lite || cp .env.lite.example .env.lite      # 填写 SYSTEM_AES_KEY（openssl rand -hex 16）与 JWT_SECRET
make run-lite                       # 使用 .env.lite 构建并启动 Lite
make package-lite                   # 打包发行 tarball（scripts/package-lite.sh）
```

单二进制通过浏览器访问时，与标准版一样需要注册和登录。桌面应用启动时通过原生桥接取得每进程随机凭据，调用 `POST /auth/auto-setup` 自动创建本地账号并登录；该接口不接受匿名 HTTP 请求。

### 桌面应用（cmd/desktop，Wails v2） <a id="_7-2-桌面应用-cmd-desktop-wails-v2"></a>

桌面应用提供图形界面的本机使用方式：双击启动，进程内自带后端与 SQLite，数据落在系统的应用数据目录；另有端口设置、局域网绑定与更新检查等桌面特有能力。运行时能力与 [Lite 运行时](#_7-1-lite-运行时-零外部依赖) 相同。

本页使用源码构建方式。可下载的产物以[业问发布记录](https://github.com/90le/octo-rag/releases)为准。

macOS 需要 Wails v2 及其构建依赖。`scripts/package-mac-app.sh` 会构建前端和桌面应用，打包所需配置与 SQLite 迁移。入口位于 `cmd/desktop/`，数据目录、启动和更新行为见[桌面客户端](../05-clients/05-desktop.md)。

```bash
make package-mac-app
```

## 标准版可选托管前端

标准版默认仅提供 API，前端由独立服务提供。若希望由同一个标准版进程提供 Web UI，可显式设置 `WEKNORA_WEB_DIR`，指向已构建的前端目录；该目录必须包含 `index.html`。未设置该变量时保持默认行为，目录不存在或缺少 `index.html` 时也不会启用前端托管。

以下命令从仓库根目录执行，要求已安装 Go 1.26、CGO 所需工具与依赖、Node.js 和 npm，并已提供标准版所需的数据库、Redis、存储、模型服务及所用解析服务等配置与依赖：

```bash
(cd frontend && npm ci && npm run build)
make build-prod BINARY_NAME=octo-server
SERVER_HOST=127.0.0.1 WEKNORA_WEB_DIR="$PWD/frontend/dist" ./octo-server
```

启动后通过 `http://127.0.0.1:8080` 访问（使用默认 `SERVER_PORT` 时）。`WEKNORA_WEB_DIR` 目录仅应包含前端构建产物，不要放入数据、配置或密钥；其中的文件会作为静态资源提供。已注册的后端路由（包括 `/mcp/` 端点）优先于静态文件和 SPA 回退，现有 API 的认证与授权规则保持不变。

此选项可省去独立前端服务，不会替代数据库、Redis 等后端依赖。需要 SQLite + 内存队列的最小化无 Docker 部署时，请参考现有的 [Lite 运行时](#_7-1-lite-运行时-零外部依赖)。

## 下一步

- [环境变量和配置文件](./04-configuration.md)
- [快速上手](./03-quickstart.md)
- [常见问题与排查](./05-troubleshooting.md)
