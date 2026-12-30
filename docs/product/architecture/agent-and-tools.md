# 智能体、工具与证据契约

本文描述业问 · Octo RAG 的单智能体运行时、工具注册与分段检索、`delegate_agent` / `delegate_evidence` 分工、答案证据契约、人机审批（HITL）及工作区助手边界。系统总览与 12 条不变量见[架构概览](overview.md#1-核心产品与安全不变量)。

## 1. 单智能体运行时与上下文窗口

- **引擎装配与会话终态**：`AgentService` 按核心、知识、执行三组 `dig.In` 依赖装配（`internal/application/service/agent_service_deps.go`），经 `NewAgentEngineWithOptions` 创建引擎；快速问答通过 `chatpipeline.AnswerStream` 互斥处理完成、失败与停止，IM 快速问答最多等待 4 分钟。

| 终态类型 | 消息持久标记 | 客户端与续播行为 |
|---|---|---|
| 正常完成 | `is_completed=true` | 读取持久化正文、引用、附件与用量；断线后按助手消息编号续播 |
| 快速问答兜底 | `is_fallback=true` | 展示错误提示与结束帧，不计入成功问答，未取号前断流不重发原问 |
| 失败或取消 | `is_completed=false`，`run_state=failed\|cancelled` | 保留已有步骤与用量，不发布 `complete`，不写入历史检索 |
| 等待人工确认 | `run_state=awaiting_input` | 保留审批定位与到期时间；API Key 调用禁止挂起等待用户输入 |

- **历史回放与范围重验**：普通问答与查询改写共用 `chat_pipeline/history_scope.go`。带引用的历史轮次按本轮授权目标、当前文档与分块重新核验，任一引用失效即跳过整轮；跨轮摘要在读取时标明历史属性，不得将其作为新的检索或文件任务依据。明确发送重试指令时，仅恢复最近失败轮次的原题、合法附件引用与结束标记，不回放过期审批确认。
- **执行窗口与摘要压缩**：主智能体、协调者与成员按本次解析模型的实际窗口估算输入（含工具定义、消息、运行时提示、输出与协议预留），可用输入达到 `3/4` 且存在可折叠历史时触发提前整理；自动备选换模后丢弃旧基线。摘要不递归调用智能体工具，带受限来源或工具/成员结果的摘要不持久化；校验引用或单位数值失败时丢弃草稿并保留原始消息。

## 2. 检索工具与大型结果分段读取

- **`search_knowledge` 并发与状态**：`internal/agent/tools/search_knowledge.go` 按目标分别鉴权并保留文档/标签过滤，同模型组单次计算查询向量，最多同时发起 `4` 次混合检索，按来源、文档与版本去重排序。`retrieval_status` 精确区分 `ok`、`empty`、`error`、`denied` 与 `truncated`（被输出限额截断计为 `truncated`）。`search_knowledge_images` 仅在检索授权通过的库内查图，读取原文失败时排除对应图片并标记检索不完整。
- **分段读取（`result://`）**：检索与 `read_document` 在本轮上下文仅展示有界预览；工具集允许 `read_file` 且来源可核验时，模型可按 `result://` 句柄与从零开始的字符偏移 `line_offset` 翻页（每页上限 `8 KiB`）。临时正文缓存仅驻留本轮引擎内（合计最多 `16 MiB` / `64` 份，按 LRU 淘汰，无 10 分钟定时强过期，不原地改写历史工具消息），句柄随回合结束释放；来源证明独立于正文缓存保留，每次后续推理、重试与摘要前重验身份、租户、会话、工具注册与来源授权，仅在真实撤权时阻断，被 LRU 淘汰的句柄返回普通工具提示供重新检索。
- **知识缺口与审核校验**：仅完整且成功的检索未命中时才可提示资料不足；故障、超时、无权或 `complete=false` 不得登记为知识缺口。文档审核（`lifecycle` 的 `submit`/`approve`/`withdraw`/`replace`）将审核记录与审计同事务提交，指纹绑定租户、文档、文件哈希、更新时间与分块修订号；Neo4j 删除按存储方向分批先删关系再删节点。

## 3. `delegate_agent`、`delegate_evidence` 与 `productdocs`

- **精简委派面**：主智能体通过 `delegate_agent` 的 `list` 分别读取内部运行 `members` 与本轮外部名片 `external_members`（名片引用仅限本轮有效，混用内部模板 ID 时拒绝并提示纠正，不自动替换重发）。工具描述保持精简（`≤ 650` 估算 Token）。
- **按需挂载 `delegate_evidence`**：证据与附件操作（`cite`、`read_original`、`include_original`、`read_file`、`deliver_files`、`save_files`）拆分为独立工具 `delegate_evidence`，仅在本轮产出外部证据或附件后动态挂载，未挂载前不在 `delegate_agent` 描述中诱导空转。
- **参数与引导约束**：`timeout_ms` 仅表示 `wait` 单次轮询窗口（`1000–60000 ms`），不代表任务总寿命；`step_id`/`depends_on`/`review_of` 仅限 `internal:` 任务；非法 `intent=request` 只拒绝该次调用并返回结构化引导（`clarify`、`dispatch:"none"` 与 `next`），不再整轮粘性锁死后续只读 `consult`。
- **内置文档与品牌标识**：`docs/octo_guides.go` 仅编译嵌入 8 篇用户向 `docs/product/*.md` 指南（排除 `docs/product/architecture/` 与 `docs/ops/`、`docs/history/`），由 `internal/productdocs` 建库供 `search_weknora_docs` 与 `read_weknora_doc` 检索。服务端与前端品牌常量分别集中于 `internal/brand` 与 `frontend/src/config/octoBrand.ts`。

## 4. 语义与授权分层及答案证据契约

系统遵循**「硬授权 · 软语义 · 显式诊断 · 统一契约」**：服务端负责确定性的「能不能做」（租户、主体、群/子区、角色、渠道开关、冷却、幂等回执、高置信度真凭据/真实 PII/危险命令守卫），**新路径禁止在模型外使用语义/意图正则、去标点否定词或句首动词匹配接管或拦截自然语言**；模型负责「要不要做」并通过结构化参数声明 `intent` / `scope` / `opt_out`。任何因授权或策略过滤导致能力不可用时，必须向模型透传脱敏 `external_reason` 与 `fix_path`（不泄露未授权目标名），禁止静默返回空列表。

| 问题类别 | 期望行为 | 禁止行为 |
|---|---|---|
| 普通业务咨询 | 主智能体结合已授权知识库、内部/外部成员自主检索或委派并综合 | 因通用业务动词强行路由源码查询或重复外发 |
| 源码实现与版本发布 | 使用已授权 `source_browse` 固定提交快照或 `github_release_lookup` 正式发布记录；混合问题按断言分别核验 | 以能力说明、文件名、普通文本或跨仓库记录充当实现/发布证明 |
| 办理结果与文件交付 | 展示对方原始回执、是否经独立核验及逐件投递状态 | 仅凭文本中的“已完成”字样认定已办结或已收件 |

工具注册在 `internal/agent/tools/registry.go` 统一解析并在执行前检查取消信号。`DefaultAllowedTools()` 与网页/IM 默认工具均**不**授予 `source_browse` 与 `github_release_lookup`（须由智能体显式配置并受当轮授权交集约束）；纯资料出处提问在执行与恢复期排除代码仓工具，缺失必要工具时不重试、不用历史结果补证、不记为知识缺口。

## 5. HITL、策略边界、工作区助手与员工接入

- **风险与审批（HITL）**：`internal/agent/policy/` 按工作区、主体、会话与操作范围裁决工具风险上限，MCP 工具标识包含输入结构摘要（`internal/mcp` 保留 JSON 数值精度对比），未标风险的 MCP 工具默认按写操作处理。网页审批通过 `internal/agent/hitl/` 持久化（默认挂起等待 `120` 秒、保存 `7` 天内可恢复），恢复时重验会话、助手权限与未改变的参数；IM 等无交互审批通道遇到需确认工具时直接拒绝。
- **工作区内置助手（`builtin-weknora-assistant`）**：操作目录由 Swagger 显式标注的操作编译而成，每次操作经原路由重新校验当前登录用户、工作区与 RBAC 权限；IM、嵌入页、API Key 与共享只读会话均无法调用工作区管理操作。弹窗编辑器优先隔离底层页面上下文，关闭页面访问或切换工作区时清除旧选择，自动化定时任务（`internal/automation/`）以创建者身份按指定时区调度并继承助手权限上限。
- **员工与应用联合授权**：`internal/middleware/employee_access.go` 在开启 `employee_access`（仅 `signed_token` 模式）的应用上每次请求重验签名主体、成员资格与绑定知识库的非空交集，仅允许列库与检索，不授予会话、下载、维护或外发权限（配置要求见[配置指南](../configuration.md#员工代理检索可选)）。
