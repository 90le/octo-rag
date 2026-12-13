# 业问 Octo 独立 MCP 工具示例

在宿主中[配置服务](MCP_CONFIG.md)后，可先调用 `list_knowledge_bases` 核对可见知识库，再使用返回的 ID。示例中的 `tool` 和 `arguments` 表示工具名称和参数，具体消息封装由宿主负责。请只在授权范围内操作，写入、删除示例使用隔离环境的合成数据。

## MCP 工具使用示例

### 空间管理

#### 创建空间
```json
{
  "tool": "create_tenant",
  "arguments": {
    "name": "我的公司",
    "description": "公司知识管理系统",
    "business": "technology",
    "retriever_engines": {
      "engines": [
        {"retriever_type": "keywords", "retriever_engine_type": "postgres"},
        {"retriever_type": "vector", "retriever_engine_type": "postgres"}
      ]
    }
  }
}
```

#### 列出所有空间
```json
{
  "tool": "list_tenants",
  "arguments": {}
}
```

### 知识库管理

#### 创建知识库
```json
{
  "tool": "create_knowledge_base",
  "arguments": {
    "name": "产品文档库",
    "description": "产品相关文档和资料",
    "embedding_model_id": "text-embedding-ada-002",
    "summary_model_id": "gpt-3.5-turbo"
  }
}
```

#### 列出知识库
```json
{
  "tool": "list_knowledge_bases",
  "arguments": {}
}
```

#### 获取知识库详情
```json
{
  "tool": "get_knowledge_base",
  "arguments": {
    "kb_id": "kb_123456"
  }
}
```

#### 混合搜索
```json
{
  "tool": "hybrid_search",
  "arguments": {
    "kb_id": "kb_123456",
    "query": "如何使用API",
    "vector_threshold": 0.7,
    "keyword_threshold": 0.5,
    "match_count": 10
  }
}
```

### 知识管理

#### 从 URL 创建知识
```json
{
  "tool": "create_knowledge_from_url",
  "arguments": {
    "kb_id": "kb_123456",
    "url": "https://docs.example.com/api-guide",
    "enable_multimodel": true
  }
}
```

#### 从文本创建知识
```json
{
  "tool": "create_knowledge_from_text",
  "arguments": {
    "kb_id": "my-knowledge-base",
    "title": "注意力机制摘要",
    "content": "# 注意力机制\n\n注意力机制允许模型在处理序列时动态分配权重...",
    "status": "publish"
  }
}
```

#### 更新手工知识
```json
{
  "tool": "update_knowledge_from_text",
  "arguments": {
    "knowledge_id": "know_789012",
    "title": "注意力机制摘要（修订版）",
    "content": "# 注意力机制\n\n这里是修订后的 Markdown 内容...",
    "status": "publish"
  }
}
```

省略 `title` 或传空字符串会保留原标题；将 `status` 设为 `draft` 可只保存内容而不重新索引。

#### 列出知识
```json
{
  "tool": "list_knowledge",
  "arguments": {
    "kb_id": "kb_123456",
    "page": 1,
    "page_size": 20
  }
}
```

#### 获取知识详情
```json
{
  "tool": "get_knowledge",
  "arguments": {
    "knowledge_id": "know_789012"
  }
}
```

### 模型管理

#### 创建模型
```json
{
  "tool": "create_model",
  "arguments": {
    "name": "GPT-4 Chat Model",
    "type": "KnowledgeQA",
    "source": "openai",
    "description": "OpenAI GPT-4 模型用于知识问答",
    "base_url": "https://api.openai.com/v1",
    "api_key": "<MODEL_API_KEY>",
    "is_default": true
  }
}
```

#### 列出模型
```json
{
  "tool": "list_models",
  "arguments": {}
}
```

### 会话管理

#### 创建聊天会话

创建会话时无需选择知识库。如需检索，在发送消息时传入 `knowledge_base_ids`。旧版服务端仍可显式传入 `kb_id` 和会话策略。

```json
{
  "tool": "create_session",
  "arguments": {
    "title": "产品咨询"
  }
}
```

#### 获取会话详情
```json
{
  "tool": "get_session",
  "arguments": {
    "session_id": "sess_345678"
  }
}
```

#### 列出会话
```json
{
  "tool": "list_sessions",
  "arguments": {
    "page": 1,
    "page_size": 10
  }
}
```

### 聊天功能

#### 发送聊天消息
```json
{
  "tool": "chat",
  "arguments": {
    "session_id": "sess_345678",
    "query": "请介绍一下产品的主要功能",
    "knowledge_base_ids": ["kb_123456"]
  }
}
```

### 块管理

#### 列出知识块
```json
{
  "tool": "list_chunks",
  "arguments": {
    "knowledge_id": "know_789012",
    "page": 1,
    "page_size": 50
  }
}
```

#### 删除知识块
```json
{
  "tool": "delete_chunk",
  "arguments": {
    "knowledge_id": "know_789012",
    "chunk_id": "chunk_456789"
  }
}
```

### 智能体问答

调用 `list_agents` 获取可用智能体，用 `agent_chat` 提交问题。响应中出现 `suspended` 时，在业问界面处理原会话的待确认事项。

```json
{
  "tool": "agent_chat",
  "arguments": {
    "session_id": "sess_345678",
    "agent_id": "agent_123456",
    "query": "把这份指南的关键限制整理成列表"
  }
}
```

### Wiki

先通过 `wiki_search` 获取页面的 `slug`，使用 `wiki_read_page` 读取正文。查看关联页面时，可将这个 `slug` 作为 `wiki_graph` 的 `center` 参数。

```json
{
  "tool": "wiki_graph",
  "arguments": {
    "kb_id": "kb_123456",
    "mode": "ego",
    "center": "concept/rag",
    "depth": 1
  }
}
```

## 排查连接问题

从仓库根目录运行 `uv run --project mcp-server --locked octo-mcp-server --check-only`，核实选中的配置组。无法连接时确认服务地址包含正确的部署前缀和 `/api/v1`，无法访问资源时核实凭据、工作区及授权范围。HTTP 与 SSE 还要向独立服务提供连接令牌，设置方式见[配置指南](MCP_CONFIG.md#http-与-sse)。
