# 客户端、CLI 与 SDK

业问 · Octo RAG 提供 Web 工作台、命令行工具 `octo-rag`、Go SDK、独立 MCP Server 与受控浏览器扩展，同时保留原有 IM 渠道接入。各类客户端均严格遵守服务端权限、工作区隔离与沙箱边界。

## Web 前端与嵌入挂件

- **Web 管理与对话台（`frontend/`）**：基于 Vue 3 与 TDesign 构建，提供知识库、数据源、智能体、渠道接入、知识运营工作台与系统设置。开发端口 `5173`（Nginx 生产入口通过反代转发 `/api/`、`/files/` 与 `/mcp/`）。
- **网页嵌入挂件（`/octo-widget.js`）**：面向官网与帮助中心，仍兼容旧版 `/yewen-widget.js` 与 `/weknora-widget.js`（全局对象 `window.Octo`，兼容旧对象 `Yewen` / `WeKnora`），详见[功能参考 — 网页嵌入](features-reference.md#embed-subdomain)。

## Octo RAG CLI（`octo-rag`） <a id="cli"></a>

命令行工具位于独立 Go 模块 `cli/`（详见 [CLI 使用说明](../../cli/README.md)）：

```bash
make -C cli build
./cli/bin/octo-rag version
```

- **安装与兼容别名**：默认构建并安装 `octo-rag`；旧脚本需兼容名称时在 `cli/` 执行 `make compat` 生成 `octo` 与 `weknora`。
- **认证与配置**：支持多 Profile（`$XDG_CONFIG_HOME/weknora/config.yaml` + OS 钥匙串 / `0600` 凭据文件）、`.weknora/project.yaml` 目录绑定（`octo-rag link`）以及无状态环境变量（`OCTO_RAG_HOST`、`OCTO_RAG_API_KEY` / `OCTO_RAG_TOKEN`、`OCTO_RAG_KB_ID`，兼容同后缀 `WEKNORA_*`）。
- **输出与安全门禁**：默认 `--format json`（支持 `--jq` 与 `--format ndjson|text`）。删除、`kb config set`、`api -X DELETE|PUT|PATCH` 等高风险写操作在未传入 `-y` 时以 **exit 10**（`input.confirmation_required`）拒绝执行；支持 `--dry-run` 与 `octo-rag schema` 机器自省。
- **内置 MCP 与技能**：`octo-rag mcp serve` 通过 stdio 暴露 10 个工具（8 个只读检索工具 + `chat` / `session_ask`，无写/删/上传工具）；`octo-rag skills install` 可安装内置 `octo-shared` 与 `octo-rag-search` 技能；`octo-rag doctor` 用于环境与连通自检。

## Go SDK（`client/`） <a id="go-sdk"></a>

Go SDK 位于独立模块 `client/`（模块路径保持 `github.com/Tencent/WeKnora/client` 兼容），覆盖 220+ 公开方法（认证、知识库、文档/批量下载/文件夹、分块、FAQ/Wiki、会话与 SSE 流式问答、智能体、模型、MCP、记忆、技能与个人变量）：

- **初始化**：使用 `client.NewClient(baseURL, client.WithAPIKey(...))` 或 `client.WithBearerToken(...)`，可搭配 `WithTimeout`、`WithTransport`、`WithTenantID`（仅跨租户超管使用）。
- **流式问答与错误处理**：`KnowledgeQAStream`、`AgentQAStreamWithRequest` 与 `ContinueStream` 通过回调逐帧消费 SSE（4 MiB 行缓冲）；非 2xx 响应返回 `*client.APIError`，SSE 终止错误帧返回 `*client.SSEStreamError`（可用 `errors.Is(err, client.ErrSSEStreamTerminal)` 判断）。

## 独立 MCP Server（`mcp-server/`） <a id="mcp-server"></a>

对于仍需独立 Python 进程或 stdio 桥接且需要写入工具的客户端，可使用 `mcp-server/`（包名 `octo-mcp-server`，兼容入口 `weknora-mcp-server`，详见 [独立 MCP 服务说明](../../mcp-server/README.md)）：

- 连接变量优先读取 `OCTO_MCP_BASE_URL`、`OCTO_MCP_API_KEY`（未设置新组时回退 `WEKNORA_*`），上传目录可通过 `MCP_ALLOWED_UPLOAD_DIRS` 限定。
- 若只需纯检索与问答且支持 Streamable HTTP，优先使用工作区内置端点 `/mcp/:endpoint_id`，无需维护额外进程。

## 本机浏览器（BrowserSkill）与扩展 <a id="local-browser"></a>

- **BrowserSkill 本机浏览器**：在智能推理对话开启「本机浏览器」后，通过服务端 `bsk` daemon 与 Chrome/Edge 扩展（0.4.1+）协同执行网页任务。用户在「工具箱 → 浏览器连接」完成一次配对（令牌 90 天有效，设备授权按空间+用户隔离），运行中通过 `tab_borrow` / `request_help` 支持人机协同接管。单实例通过 `BROWSERSKILL_BINARY`、`BROWSERSKILL_EXTENSION_PATH` 配置，多副本集群需共享数据库并配置 `BROWSERSKILL_INTERNAL_URL` 与 `BROWSERSKILL_CLUSTER_SECRET`，且入口代理须屏蔽公共访问 `/api/v1/local-browser/internal`。
- **Chrome 知识管理扩展**：用于网页剪藏与侧边栏快速检索，配合工作区账户使用。

## 退出维护的客户端与迁移 <a id="desktop-migration"></a>

原生桌面安装包（`cmd/desktop`）、微信小程序（`miniprogram/`）与 DeepSeek Harness 专用插件（`dsh-weknora`）已退出主仓维护：

- **从旧桌面客户端迁移**：网页端与 [Lite Web](../LITE.md) 不在员工本机执行宿主命令，也不会自动导入旧桌面数据库或接管本机工程目录。切换前先完整退出旧程序，备份原数据目录（SQLite 数据库、上传文件、配置与 `desktop-prefs.json`），在独立环境验证副本后再开放给他人；切勿让新旧进程同时写同一份 SQLite 文件。
- **从 DeepSeek Harness 插件迁移**：支持 MCP 的宿主改用 `octo-rag mcp serve` 或工作区内置 MCP 端点，并按工作区重新核对 API Key 权限范围。
