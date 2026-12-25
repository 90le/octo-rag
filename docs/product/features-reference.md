# 产品能力与功能参考

本文汇总业问 · Octo RAG 的核心功能模块与关键配置边界。工作区日常界面配置见[配置指南](configuration.md)，知识运营与质量闭环见[知识运营工作台](knowledge-ops.md)，数据源工程规格见[数据源与来源读取](datasources.md)，IM 沙箱执行边界见[IM 沙箱](im-sandbox.md)。

## 租户、用户与权限模型 <a id="tenant-auth"></a>

- **多空间与角色**：每个工作区（Tenant）独立管理模型、知识库、智能体与渠道。空间角色从高到低为 `owner`（所有者）、`admin`（管理员）、`contributor`（贡献者，仅可维护本人创建资源）、`viewer`（只读成员）；平台级系统管理员（`SystemAdmin`）独立于空间角色，管理全局设置、用户状态与跨空间队列。
- **注册与加入**：支持公开注册（`self_serve`）、邀请注册（`invite_register`）及仅邀请加入（`invite_only` / `DISABLE_REGISTRATION`），可配 OIDC 登录与默认空间策略。
- **组织共享与受控 API 主体**：可通过组织（Organization）跨空间共享只读/可编辑知识库与只读智能体；空间可配置受限 API Key 及可选的外部用户主体透传（`direct` / `signed_token`），所有请求均由服务端实时核验范围与角色。

## 知识库、文档解析与分块 <a id="knowledge-and-parsing"></a>

- **知识库类型**：支持普通文档库（`document`）与问答对库（`faq`）。未发布或停用文档（草稿）在公共检索、图谱与问答中严格过滤，仅维护者可见。支持按文档启用生效期与双人审核流（`submit` / `approve` / `withdraw` / `replace`）。
- **文档解析（DocReader）**：独立 Python gRPC 服务（`docreader/`）负责版式解析、图片提取、扫描 PDF 渲染与 `PreprocessImage` 几何纠偏，支持 PDF、Word/Excel/PPT、WPS（`.wps`/`.et`/`.dps`）、Markdown、HTML（可选 `DOCREADER_HTML_MAIN_CONTENT` 抽取正文）、EPUB、图片与音频转写（ASR）。旧版二进制 Office（`.doc`/`.xls`/`.ppt`）按文件魔数识别并在无网 `libseccomp` 隔离下转换，隔离不可用时直接失败，不回退无保护转换。
- **多模态与图片向量**：开启多模态解析后，可使用 VLM 生成图片描述并配合 OCR 参与检索；启用「图片向量检索」且向量模型支持图像输入时，可同时写入图片向量按图搜图。
- **分块策略（Chunking）**：支持分隔符、标题结构、父子分块等策略，可在分块调试面板预览效果（`SplitWithDiagnostics`）。调整分块大小、重叠与分隔符仅对后续新入库文档生效。

## 检索引擎、图谱与存储后端 <a id="retrieval-and-storage"></a>

- **检索引擎**：支持多路混合检索（向量检索 + 关键词 BM25 + RRF 融合 + 重排 Rerank + MMR 多样性筛选）。向量与关键词驱动可通过 `RETRIEVE_DRIVER` 切换（PostgreSQL pgvector / ParadeDB `pg_search`、Qdrant、Milvus、Elasticsearch、OpenSearch、Weaviate；Lite 模式使用 SQLite FTS5 + `sqlite-vec`）。
- **知识图谱**：按知识库配置实体与关系抽取（依赖 Neo4j），为复杂关联问答提供结构化补充，草稿实体同样受发布状态过滤。
- **存储后端与文件访问**：支持本地存储及 MinIO、腾讯云 COS、阿里云 OSS、AWS S3、火山引擎 TOS、金山云 KS3、华为云 OBS。解析服务不持有对象存储密钥；对话与检索结果中的内部引用默认返回 `resource://` 句柄（经服务端鉴权代理 `/files` 读取），在授权场景可切换为带时效的直链（`/r/:token` 或预签名 URL）。

## 模型管理与 Runcrate <a id="models"></a>

在「设置 → 模型」统一配置 5 类模型：**对话模型（`KnowledgeQA`）**、**向量模型（`Embedding`）**、**重排模型（`Rerank`）**、**视觉模型（`VLLM`）** 与 **语音识别（`ASR`）**。支持本地 Ollama 与 30+ 远程服务商，并支持以下工程机制：

- **凭据隔离**：模型 API Key 与密文参数使用 `SYSTEM_AES_KEY`（AES-256-GCM）加密落库，保存后仅通过独立 `/credentials` 子资源更新，响应结构永不回传明文密钥。
- **内置模型与目录叠加**：支持通过 `config/builtin_models.yaml` 声明式托管内置模型（支持环境变量插值），并通过 `config/models.json` 或系统管理「模型目录」覆盖厂商地址、协议、思考等级与 `compat` 兼容字段。
- **协议与兼容覆盖（compat JSON）**：按厂商与模型自动选择 `openai-completions`、`openai-responses`、`anthropic-messages` 或 `google-generative-ai`；自建 vLLM / SGLang / 网关可通过行级 `spec.compat` 覆盖 `max_tokens_field`、`thinking_format`、`supports_temperature`、`text_as_messages`、`score_scale`（`probability` vs `logit`）等参数。多模态向量模型已内置 `qwen3-vl-embedding` 与 `WeMM-Embedding` 预设（配套脚本见 `scripts/wemm-transformers/`）。
- **并发闸门**：后台异步任务（摘要、图谱、Wiki、多模态增强）受分布式 Redis/本地按模型并发闸门控制，交互式对话永不被后台任务队列阻塞。

### Runcrate <a id="runcrate"></a>

Runcrate 提供 OpenAI 兼容推理服务，默认地址 `https://api.runcrate.ai/v1`，对话、向量与视觉模型共用同一接入地址。模型名称须填写带厂商前缀的完整模型 ID（如 `deepseek-ai/DeepSeek-V4.1-Flash`、`Qwen/Qwen3-Embedding-8B`）。思考强度通过 `reasoning_effort` 传递，部分固定思考模型不支持关闭档位。

## Agent、MCP 与长期记忆 <a id="agent-and-mcp"></a>

- **智能体引擎**：支持快速问答（RAG）与智能推理（ReAct Agent，内置 `builtin-smart-reasoning`），支持 `@` 提及限定知识库/文档/标签、工具调用追踪与单轮审批门禁（HITL）。系统内建工作区助手（`builtin-weknora-assistant`）按登录用户权限辅助管理与排查。多智能体协作与外部专家转询边界见[配置指南](configuration.md#产品助手转询规则)。
- **双向 MCP 集成**：
  - **业问作为 MCP 客户端**：在「工具箱 → MCP 服务」接入外部 SSE 或 Streamable HTTP 工具服务（出于安全原因禁用 stdio），支持 API Key、Bearer 与每用户隔离的 OAuth 2.0（RFC 9728/8414 发现 + 动态注册 + PKCE + 跨实例刷新租约），支持持久工具目录、按需发现与工具级人工审批。
  - **业问作为 MCP Server**：在「设置 → 发布集成 → MCP Server」创建工作区端点（`/mcp/:endpoint_id`），配置一次性端点令牌、可访问知识库、每分钟限流及暴露工具（检索阅读、`ask`、Wiki、可选写入）；也可用 `octo-rag mcp serve` 或独立 `mcp-server/` 接入本地客户端。
- **跨会话长期记忆**：按用户与空间存储和召回记忆条目与主题，支持确认、拒绝、合并整理与脱敏导出。
- **效果评测与联网搜索**：内置问答评估（`evaluation`）支持数据集批跑与指标对比；联网搜索支持 SearchApi、SearXNG 及厂商内置检索，且始终受空间配置、智能体与渠道区域的逐层开关约束。

## Wiki、对话体验与可观测性 <a id="wiki"></a>

- **Wiki 知识组织**：开启 Wiki 索引后，文档入库异步触发 `wiki:ingest` 与 `wiki:finalize` 管道，生成带来源引用的 `summary`、`entity`、`concept` 与 `index` 页面（支持 `focused`/`standard`/`exhaustive` 抽取粒度与文件夹树），也支持关闭自动生成仅做手工维护。页面具备完整版本快照、历史对比与回滚（保留软上限 50 版、硬上限 200 版），并可从「文档 Wiki 构建结果」按批重试失败项。系统管理员可配置 `WEKNORA_WIKI_REWRITE_MAX_INPUT_BYTES` 与 `WEKNORA_WIKI_REWRITE_AUTO_BATCH`。
- **对话体验**：支持 SSE 断线续播（`continue-stream`）、进度时间线折叠、Mermaid 图表渲染、PDF/Office/音视频引用原位预览与定位（`source_locators`）。
- **可观测性与审计**：内置操作审计日志与知识库活动流；配置 Langfuse（`LANGFUSE_HOST` / 公私钥）可记录每次模型调用与检索 span；系统管理员可在「系统设置」查看 `runtime/queues` 各工作池积压、Wiki 积压与模型实时并发水位。

## 渠道、网页嵌入、数据源与沙箱 <a id="channels-datasources-sandbox"></a>

- **IM 渠道集成**：通过统一 `im.Adapter` 接入 Octo IM（Wukong WebSocket、收件幂等账本、原件重发与受控沙箱）以及飞书、企业微信、钉钉（Stream 模式）、Slack、Telegram、Mattermost、QQ 机器人等第三方渠道。IM 消息执行权限与容器隔离细则见[IM 沙箱](im-sandbox.md)。
- **数据源同步**：支持 GitHub（私有 Git 缓存、文档入库或源码只读快照）、服务器只读资料空间（`/source-roots` 四层授权模型）、飞书/Lark 云盘、Confluence、Seafile 与 Nextcloud（WebDAV），详见[数据源与来源读取](datasources.md)。

### 网页嵌入与宿主域名 <a id="embed-subdomain"></a>

在「设置 → 网页嵌入」生成接入代码，在外部站点嵌入悬浮问答挂件或 iframe：

- 推荐使用安全模式：业务后端持有 `em_` 发布令牌，向 `POST /api/v1/embed/:channel_id/exchange` 换取 30 分钟短效 `ems_` 会话令牌后交给 `/octo-widget.js`（全局 API 为 `window.Octo`，仍兼容旧对象 `Yewen` / `WeKnora`）。
- 必须配置 `allowed_origins` 白名单，Nginx 与服务端对 `/embed/:channelId` 响应通过 `/api/v1/embed-frame-policy` 注入 `frame-ancestors` CSP，并按单 IP 与渠道全局实施滑动窗口限流；支持按访客身份映射恢复历史会话。

### 技能目录与沙箱执行 <a id="skills-sandbox"></a>

- 沙箱后端支持 Docker、CubeSandbox 与 E2B（已移除无隔离的本地宿主机 `local` 后端）；可通过 `docker/Dockerfile.sandbox` 构建 `sandbox`、`cube`、`desktop`、`desktop-cube` 与 `office` 目标镜像，其中 `office` 用于离线受控办公文档验证与渲染。
- 在「工具箱 → 技能管理」上传 ZIP / `SKILL.md` 或从来源导入技能包（单包默认上限 `MAX_SKILL_BUNDLE_SIZE_MB`，支持可选 `octo-runtime.json` 运行依赖声明），安装至指定沙箱后生成快照供智能推理使用；脚本内通过 `OCTO_SKILL_DIR`（兼容 `YEWEN_SKILL_DIR` / `WEKNORA_SKILL_DIR`）访问技能目录。网页聊天侧栏支持沙箱终端与受控产物预览，Octo IM 渠道则受独立开关与无网容器锁屏障约束。
