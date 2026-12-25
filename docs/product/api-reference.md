# HTTP API 参考

业问 · Octo RAG 对外提供 RESTful HTTP API 与 SSE 流式对话接口，全部业务路由统一挂载在 `/api/v1` 前缀下，完整接口契约与模型定义以 OpenAPI 规范 [swagger.yaml](../swagger.yaml)（对应 [swagger.json](../swagger.json)）为准。

## 基础约定与文档入口

- **健康检查**：`GET /health`（无需认证），返回 `{"status":"ok"}`。
- **Swagger UI**：当后端以非 `release` 模式启动（`GIN_MODE != release`）时，可在后端端口直接访问 `/swagger/index.html` 与 `/swagger/doc.json`。生产编排默认 `release` 模式不注册该路由。
- **特殊文件与协议路径**：`GET|HEAD /r/:token`（短时效资源授权直链）、`GET /files`（鉴权文件代理）、`GET|HEAD /api/v1/files/presigned`（HMAC 签名直链）、`/mcp/:endpoint_id`（内置 MCP Streamable HTTP 端点）。

## 认证、空间与权限（RBAC） <a id="auth-and-rbac"></a>

请求鉴权由 `internal/middleware/auth.go`、`rbac.go` 与 `api_key_gate.go` 统一执行：

| 认证方式 | 请求头 / 用法 | 适用场景与边界 |
|---|---|---|
| JWT Bearer | `Authorization: Bearer <access_token>` | 浏览器与用户会话；可通过 `POST /api/v1/auth/login`、`refresh` 获取与续期。多空间用户可附带 `X-Tenant-ID: <id>` 切换当前空间；未加入任何空间且调用非白名单接口时返回 409 `TENANT_REQUIRED` |
| API Key | `X-API-Key: <api_key>` | 服务端与自动化集成；空间 Key 绑定单一工作区，平台 Key 须携带 `X-Tenant-ID`（`/system/admin/*` 等除外）。采用**默认拒绝**策略：受限 Key 严格受能力集合（`retrieve`、`ingest`、`chat`、`read_agents`、`manage_kbs`、`manage_agents` 等）与 `knowledge_base_ids` 白名单限制 |
| 外部用户主体 | `X-External-User-ID` / `X-External-User-Token` | 空间开启 `api-principal-config` 后由已授权应用传入；`signed_token` 模式校验 HS256 JWT（`aud=weknora`、`exp`、一致的 `tenant_id` 与 `sub`） |
| 嵌入渠道 | `Authorization: Embed <publish_or_session_token>` | 仅限 `/api/v1/embed/:channel_id/*`；安全模式先经服务端 `POST /exchange` 换取 30 分钟 `ems_` 令牌，会话接口配合 `X-Embed-Session` |
| MCP 端点令牌 | `Authorization: Bearer <endpoint_token>` | 专用于 `/mcp/:endpoint_id`，受端点绑定的知识库与工具清单限制 |

空间角色从高到低为 `owner` > `admin` > `contributor` > `viewer`；平台级 `SystemAdmin` 独立校验 `/api/v1/system/admin/*`。所有 API Key 均不绕过路由声明的能力门禁与 KB 权限检查。

## 响应格式、错误码与分页

多数接口使用统一 JSON 包装：

```json
{ "success": true, "data": {} }
```

失败时返回错误码与提示信息（部分中间件与鉴权拦截返回 `{"error":"..."}` 或含 `"code":"TENANT_REQUIRED"`）：

```json
{ "success": false, "error": { "code": 1003, "message": "...", "details": null } }
```

| 错误码 | 含义 | HTTP 状态 |
|---|---|---|
| `1000` / `1010` | 请求错误 / 参数校验失败 | 400 |
| `1001` / `1002` | 未认证 / 无权限 | 401 / 403 |
| `1003` / `1005` | 资源不存在 / 冲突（如 `409`） | 404 / 409 |
| `1006` | 限流或配额超限 | 429 |
| `1007` / `1008` / `1009` | 内部错误 / 暂不可用 / 超时 | 500 / 503 / — |
| `2000–2201` | 空间、Agent 参数、向量库绑定类业务校验错误 | 400/403/404/409 |

列表接口默认支持 `page`（≥1）与 `page_size`（1–100，默认 20）；审计日志、运行时任务、嵌入会话等采用游标分页（`after_id` / `cursor`、`next_cursor`、`has_more`）。公开邀请接口限流 30 次/分钟/IP，代理链路仅信任 `WEKNORA_TRUSTED_PROXIES` 配置的 `X-Forwarded-For`。

## 流式对话（SSE）与文件引用 <a id="sse-and-resources"></a>

对话接口 `POST /api/v1/knowledge-chat/:session_id`、`POST /api/v1/agent-chat/:session_id` 与断线续播 `GET /api/v1/sessions/continue-stream/:session_id?message_id=...` 返回 `text/event-stream`：

- 事件格式为 `event: message`，`data:` 为 `StreamResponse` JSON，主要 `response_type` 包括：`answer`、`references`、`thinking`、`tool_call`、`tool_result`、`session_title`、`agent_query`、`artifacts_pending`、`memory_recalled`、`context_compacted`、`tool_approval_required`、`tool_approval_resolved`、`mcp_oauth_required`、`mcp_oauth_resolved`、`error`、`complete`。
- `references` 中的 `source_locators` 提供原文档定位（`pdf` 页码与坐标、`docx` 段落、`slide` 页、`sheet` 行号、`text` 字符区间、`time` 毫秒区间、`section` 章节）。
- **文件引用模式（`resource_urls`）**：默认返回 `resource://<handle>`（通过 `/files` 鉴权读取）。问答、检索与加载接口支持 `?resource_urls=public`（或全局 `RESOURCE_URL_MODE=public`）将授权范围内图片改写为有时效的直链（`/r/:token` 或预签名 URL）。限定知识库的 API Key 禁止使用 `public` 模式（返回 403）；嵌入渠道强制保持 `handle`。

## 检索接口对比 <a id="retrieval-api"></a>

| 对比维度 | `POST /api/v1/knowledge-search`（推荐） | `POST /api/v1/knowledge-bases/:id/hybrid-search` |
|---|---|---|
| 典型用途 | 与产品内问答一致的检索排序 | 底层召回评估或携带预计算向量 `query_embedding` |
| 跨库检索 | 支持多个不同 Embedding 模型的知识库 | 仅支持相同 Embedding 模型的知识库 |
| 重排（`rerank`） | 默认开启（支持覆盖 `enabled`/`model_id`/`top_k`/`threshold`） | 默认关闭，显式传 `rerank` 时启用 |
| 上下文合并 | 自动合并父/邻分块进结果正文 | 默认返回独立上下文行（可设 `skip_context_enrichment`） |
| 诊断信息 | 总是返回 `meta.rerank`（含 `outcome`） | 传入 `rerank` 时返回 `meta.rerank` |

## 端点分组总览 <a id="endpoint-groups"></a>

全部端点细节、请求体与响应结构请对照 [swagger.yaml](../swagger.yaml)：

| 模块 | 主要路径前缀（均位于 `/api/v1` 下） | 说明 |
|---|---|---|
| 认证与用户 | `/auth/*`、`/me/invitations` | 登录、注册、刷新、切换空间、OIDC、密码修改 |
| 空间与成员 | `/tenants/*` | 空间信息、成员角色、API Key 管理、`api-principal-config`、KV 默认配置 |
| 组织与共享 | `/organizations/*`、`/shared-*`、`/knowledge-bases/:id/shares`、`/agents/:id/shares` | 组织成员、邀请与跨空间知识库/智能体共享 |
| 知识库与知识 | `/knowledge-bases/*`、`/knowledge/*`、`/chunks/*`、`/tags/*` | 建库、上传/URL/手工文档、文件夹、分块、标签与生命周期审核 |
| FAQ 与 Wiki | `/knowledge-bases/:id/faq/*`、`/knowledgebase/:kb_id/wiki/*`、`/wiki-search` | FAQ 批量导入导出、Wiki 页面、目录、图谱、版本与失败重试 |
| 会话与问答 | `/sessions/*`、`/messages/*`、`/knowledge-chat/*`、`/agent-chat/*`、`/knowledge-search` | 会话管理、消息搜索、流式问答、续播与停止 |
| 模型与初始化 | `/models/*`、`/initialization/*`、`/evaluation/*` | 模型 CRUD、`/credentials`、调试器、目录解析、Ollama 与连通性测试 |
| 基础设施与数据源 | `/vector-stores/*`、`/storage-backends/*`、`/web-search-providers/*`、`/datasource/*` | 向量库、存储状态检查、数据源配置、同步日志与只读快照浏览 |
| 智能体、MCP 与技能 | `/agents/*`、`/mcp-services/*`、`/mcp-endpoints/*`、`/sandbox-configs/*`、`/skills/*`、`/me/env-vars`、`/memory/*` | 智能体与协作策略预览、MCP 接入/OAuth/端点、沙箱与技能目录、长期记忆 |
| 渠道与文件服务 | `/im-channels/*`、`/embed-channels/*`、`/embed/*`、`/files`、`/r/:token` | 第三方 IM、网页嵌入交换与会话、文件代理 |
| Octo 专属扩展 | `/octo/relay/*`、`/octo/open-knowledge/*`、`/octo/knowledge-bases/*`、`/octo/ops/*` | 外部转询管理、内部开放知识库、文档生命周期与知识运营工作台 |
| 平台管理 | `/system/info`、`/system/capabilities`、`/system/admin/*` | 系统版本与迁移状态、全局设置、用户管理、平台审计日志、队列与 Wiki 恢复 |
