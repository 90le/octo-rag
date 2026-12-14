# 从 DeepSeek Harness 插件迁移到知识接口

主仓已停止分发专用插件。现有本地安装、工具前缀、配置与凭据不会被自动删除或迁移。支持 MCP 的宿主可以启动 `octo-rag mcp serve`，其他客户端可通过 CLI 或 REST 使用同一知识服务。先确认登录身份、工作区及知识库授权，再按下表替换调用。以下参数为示意，实际 ID 来自当前授权范围。

| 原操作 | CLI | CLI 内置 MCP | REST |
|---|---|---|---|
| 列出知识库 | `octo-rag kb list` | `kb_list` | `GET /api/v1/knowledge-bases` |
| 查询正文 | `octo-rag search chunks "问题" --kb <库ID>` | `search_chunks` | `POST /api/v1/knowledge-search` |
| 查询标题 | `octo-rag search docs "关键词" --kb <库ID>` | `doc_list` 的 `keyword` | `GET /api/v1/knowledge/search`，按目标库复核命中范围 |
| 阅读文档 | `octo-rag doc view <文档ID>` 和 `octo-rag chunk list --doc <文档ID> --all-pages` | `doc_view` 和 `chunk_list` | `GET /api/v1/knowledge/<文档ID>` 和 `GET /api/v1/chunks/<文档ID>` |
| 带引用问答 | `octo-rag chat "问题" --kb <库ID> --reference` | `chat`，设 `reference=true` | `POST /api/v1/sessions` 后调用 `POST /api/v1/knowledge-chat/<会话ID>` |
| 指定智能体追问 | `octo-rag session ask --agent <智能体ID> --session <会话ID> --reference "追问"` | `session_ask`，传入 `agent_id`、`session_id` 和 `reference=true` | `POST /api/v1/agent-chat/<会话ID>` |

正文检索与标题查询分开调用。按 `chunk_index` 阅读原文，`chunk_list` 最多取首批 1000 块，返回 `truncated_at_limit` 时用 CLI 或 REST 按页继续。CLI 的 `--all-pages` 仍受 `--limit` 限制。普通问答可带 `--session` 接续原会话。新工具名与返回结构不同，引用按知识库与分块索引核验。

员工检索身份仅可列库及检索，读取文档和写入会话需要单独授权。使用受控资源句柄。旧客户端若明确请求公开链接，只有服务端明确拒绝这一模式时才改用句柄，其他拒绝不得更换身份重试。切换时按同一工作区核对分页、引用、续问和越权拒绝，失败先恢复原宿主配置。不要复制其他人的令牌。
