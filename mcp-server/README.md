# 业问 Octo · 独立 MCP 服务

**新接入优先使用工作区内置 MCP 服务。** 在启用了该功能的工作区中，管理员可在设置页创建 MCP 端点，为端点选择知识库和工具，客户端通过 Streamable HTTP 连接 `/mcp/<endpoint_id>`。不需要安装此目录的 Python 进程。

这里是秒针业问 Octo 为旧部署保留的独立适配器，适用于通过 stdio 启动本地进程或依赖原 SSE、HTTP 路径的宿主。它使用 Octo REST API，工具清单包含写操作，实际权限由服务端校验。它与工作区内置端点、CLI 的只读 MCP 工具集分开配置。

## 快速使用

在 [Octo 仓库](https://github.com/90le/octo-weknora)根目录运行以下命令。通过宿主环境传入 `OCTO_MCP_BASE_URL` 和 `OCTO_MCP_API_KEY`，不要把真实配置写入仓库。

```bash
uv run --project mcp-server --locked octo-mcp-server --check-only
uv run --project mcp-server --locked octo-mcp-server
```

第一条命令检查本地依赖和配置是否存在。第二条命令在 stdio 上等待宿主请求。验证实际连接时，请让宿主完成初始化并调用 `list_knowledge_bases`，核对返回的可见范围。

| 接入需求 | 参考 |
|---|---|
| 安装、构建、旧命令迁移 | [安装指南](INSTALL.md) |
| 宿主 JSON、传输与连接变量 | [配置指南](MCP_CONFIG.md) |
| 常见工具调用 | [使用示例](EXAMPLES.md) |
| 入口、实现与测试 | [维护说明](PROJECT_SUMMARY.md) |

## 工具清单

| 分组 | 工具名 |
|---|---|
| 工作区 | `create_tenant`、`list_tenants` |
| 知识库 | `create_knowledge_base`、`list_knowledge_bases`、`list_shared_knowledge_bases`、`get_knowledge_base`、`delete_knowledge_base`、`hybrid_search` |
| 文档 | `create_knowledge_from_file`、`create_knowledge_from_url`、`create_knowledge_from_text`、`update_knowledge_from_text`、`list_knowledge`、`get_knowledge`、`delete_knowledge` |
| 模型 | `create_model`、`list_models`、`get_model` |
| 会话 | `create_session`、`get_session`、`list_sessions`、`delete_session`、`chat`、`agent_chat` |
| 智能体 | `list_agents`、`get_agent` |
| 分块 | `list_chunks`、`delete_chunk` |
| Wiki | `wiki_search`、`wiki_read_page`、`wiki_index_view`、`wiki_graph` |

当对话被主动停止时，`chat` 和 `agent_chat` 返回已收到的回答及 `"stopped": true`。等待人工输入或审批时，`agent_chat` 返回 `suspended`，其中含 `pending_id`、`kind` 和可选的 `expires_at`。请在业问界面处理待确认事项，再继续原有会话。

两个聊天工具按 SSE 空行组装事件，支持一个事件包含多行 `data:`。连接结束时丢弃未以空行结束的事件。单个事件的数据缓冲上限为 8 MiB，超出时返回错误并关闭连接。

## 来源与兼容

独立适配器基于 [Tencent/WeKnora](https://github.com/Tencent/WeKnora/tree/main/mcp-server) 开发，保留原 [MIT 许可证](LICENSE)。使用本仓源码获取 Octo 入口。上游 PyPI 包和本仓的构建、发布相互独立。
