# 全栈审计与修复解决方案

本文承接 [PRD v2.2.0](PRD.md#2026-12-19-全面审计与目标修正) 的目标 `G20` 与 [实施计划](PLAN.md#v220-全栈审计与治理任务)，给出 2026-12-19 对主线 `2b9a1aea6`（v1.2.1）完成六域只读静态审查后确认的全部实质性问题、精确源码位置、修复设计、并行写入边界与四层验收方案。

本文只记录**待执行方案与审计基线**，不代表任何条目已修复、已通过压测或已在真实环境验证。正式现状以 [架构](../../product/architecture.md) 为准，任务状态以 [progress.json](progress.json) 为准，真实验收以 [验收台账](../../ops/acceptance.md) 为准。

## 一、审计范围与总体原则

### 1.1 六个审查域

1. **核心单智能体运行时与后端编排**：`internal/agent/`、`internal/application/service/agent_service*.go`、`session_agent_qa.go`、`internal/handler/session/`、`internal/types/agent_*.go`。
2. **多智能体团队与协作架构**：`internal/agent/collaboration/`、`internal/application/service/agent_collaboration*.go`、`internal/im/octo_collaboration*.go`、`internal/im/octo_expert_selection.go`、`internal/im/octo_team_*.go`、`frontend/src/views/chat/components/TeamActivity.vue`。
3. **前端智能体架构、流式渲染与 UI/UX**：`frontend/src/views/agent/`、`frontend/src/views/chat/`、`frontend/src/composables/useChatStreamHandler.ts`、`frontend/src/stores/`。
4. **跨渠道一致性与隔离边界**：Web、Octo IM、其他 IM、Embed、API、CLI 与 MCP `ask`。
5. **知识入库、检索、数据源、解析器与模型适配**：`internal/application/service/knowledge*.go`、`internal/application/repository/`、`internal/datasource/`、`docreader/`、`internal/models/`。
6. **平台认证、Octo 运营业务、非智能体前端、部署与 CI**：`internal/middleware/`、`internal/handler/`、`internal/octobusiness/`、`internal/octointegration/`、`deploy/octo/`、`mcp-server/`、`cli/`、`.github/workflows/`。

### 1.2 执行红线与保护清单（Do Not Touch）

以下能力经审查确认设计扎实，修复过程中严禁削弱或推倒重写：

- **安全与权限底盘**：12 条核心产品与安全不变量、服务端实时鉴权、`SessionAllowsWebSandbox` 负门禁、`api_key_gate.go` 默认拒绝清单与启动路由校验、`employee_access.go` 签名身份与 KB 交集、`RegisterOctoRoutes` 强制 `EnableRBAC=true`、`ConsoleContext` 独立管理员校验、`storagePathParts` 方案白名单与 `private, no-store` 代理头。
- **IM 隔离与可靠性**：`octo_message_inbox` 收件幂等账本、分布式 `/stop` 与排队租约 Lua 脚本、IM 沙箱三开关独立默认关闭及 `PrepareIMSandboxTurn` → NOFOLLOW 有界读 → `SealIMSandboxTurn` 锁屏障（仅把等待移出共享 worker 池，绝不提前放锁）。
- **协作状态机围栏**：仅 1 层委派（不做递归子代理）、`ParentOwner`/`Owner` 租约围栏、`Requests[key]` 幂等、`ControlAtVersion` 乐观锁、`GoalPlan` 因果依赖校验、`<agent_message>` 注入转义、`Public(OctoTeamRoleLabel)` 脱敏投影、`internal/octointegration/team_template*.go` 不可变修订与前向兼容守卫。
- **单智能体核心设施**：`builtin_profiles.go` 单一来源校验、`act.go` 只读白名单并发 + 屏障 + panic 恢复、`watchStreamStall` 空闲看门狗、`compaction/` 切点与防循环压缩、`isTransientError` 分级重试、`agent_history.go` 倒序游标、`steer.go` 先持久化再注入。
- **前端基础机制**：`streame.ts` 代际保护与 `continue-stream` 重连、`resourceCache.ts` 单飞与语言快照隔离、`highlight.js/core` 按需语言 + Mermaid 懒加载、`stableHtml.ts` 保留已解码 `<img>`/`<svg>` 节点、`SectionSaveNotice` 显式保存语义标记。
- **解析与外部连接器**：`docreader` ZIP64/拆包检查与无网 seccomp 隔离、`internal/models/api/stream_assembler.go` 取消感知流组装、GitHub/本地目录 `io.LimitReader`、数据源 `mutationEpoch` 围栏、PG 参数化 SQL 与 `CREATE INDEX CONCURRENTLY`、`manual_reply.go` 原子抢占锁。

### 1.3 PR #761–#764 新增抽象复盘

| 对象 | 实际状态 | 治理决策 |
|---|---|---|
| `AgentEditorModal` 13 个分域子组件、`agent_service_deps.go`、`interactionCardRegistry.ts` | 已在生产路径生效 | 保留，补齐 `AgentEditorContext` 类型与编辑器缺陷修复（`T0592`） |
| `internal/types/agent_runtime.go` | 零生产调用（仅单测） | 归入 `T0416`：二选一（真接入 `AgentConfig` 或删除死代码） |
| `internal/types/stream_category.go` | 零生产调用（仅单测） | 归入 `T0416`：二选一（接入 `agent_stream_handler.go` 或删除死代码） |
| `internal/types/qa_turn_bootstrap.go`（`BootstrapAgentTurn`） | `AgentQA` 未传 `SharedAgentReadOnly`/`IMAllow*`，且丢弃 `Capabilities` | 归入 `T0416`：接入完整上下文并复用裁决结果，或删除包装 |
| `internal/types/agent_capabilities.go`（`ResolveEffectiveCapabilities`） | 与运行时存在 5 处语义漂移，`IMAllowMCP` 已弃用 | 归入 `T0416`：对齐运行时（托管沙箱、纯指令技能、非 Octo IM、Web 默认协作、移除 `IMAllowMCP`） |

## 二、执行批次与并行写入边界

共 **16 项任务**（`T0413`–`T0416`、`T0584`–`T0592`、`T0610`–`T0611`、`T0710`），分 4 批推进。**每项任务独立从 `origin/main` 切 `<type>/<topic>` 分支提 PR，按 merge commit 合入；同一批内写入边界互不重叠，可按授权并行。** 凡涉及数据库迁移（如 `T0585` 的 `sync_logs` 唯一部分索引、`T0588` 的 `agent_collaborations` 冷热拆分与索引列），须额外加载 `octo-migration` 技能，PG/SQLite 成对递增并保持 `AUTO_MIGRATE=false`。

| 批次 | 任务 | 优先级 | 前置 | 主要写入边界（互斥） | 验收层级 |
|---|---|---|---|---|---|
| 批 1：P0 止血 | `T0413` | P0 | 无 | `chat_completion_stream.go`、`internal/im/service.go`（关流与沙箱退出等待）、`internal/agent/{engine,options}.go`、`sanitize_messages.go`、`agent_stream_handler.go`（失败态） | I |
| 批 1：P0 止血 | `T0414` | P0 | 无 | `embed_channel.go`、`embed_auth.go`、`mcp_endpoint_tools.go`、`mcpserver/tools_ask.go`、`qa.go`（协作门禁）、`mcp_service.go`、`approval/gate.go`、`oauth_redirect.go`、`auth.go`、`user.go`、`mcp_metadata.go`、`middleware/{auth,error_handler}.go`、`mcp-server/upload_paths.py`、`datasource.go`、`web_search_provider.go`、`vectorstore.go`、`mcp_oauth.go` | I |
| 批 1：P0 止血 | `T0584` | P0 | 无 | `internal/octobusiness/report_delivery_v3.go`、`deploy/octo/sandbox-limit.py`、`OctoReportsCenterView.vue`、`KnowledgeBase.vue`、`FAQEntryManager.vue`、`docreader/{main.py,parser/excel_parser.py,parser/xlsx_repair.py,parser/office_process.py}` | I |
| 批 1：P0 止血 | `T0585` | P0 | 无 | `repository/retriever/postgres/{structs,repository}.go`、`keywords_vector_hybrid_indexer.go`、`knowledge_faq*.go`、`faq_clone_sync.go`、`knowledge_delete.go`、`knowledge_clone_move.go`、`knowledgebase_search_faq.go`、`datasource_service.go`、`datasource/connector/{feishu,nextcloud,confluence}/`、`wiki_recovery.go`（及必要迁移） | I |
| 批 1：P0 止血 | `T0586` | P0 | 无 | `frontend/src/stores/{settings,chatResources,editorResources}.ts`、`frontend/src/views/chat/index.vue`、`frontend/src/composables/useChatStreamHandler.ts`、`frontend/src/api/chat/streame.ts` | A |
| 批 2：P1 提效 | `T0415` | P1 | `T0413` | `internal/agent/{token,context_debug,calibration,think,finalize,observe}.go`、`agent/tools/mcp_exposure.go`、`qa.go`（VLM 条件）、`session_agent_input.go`、`session_agent_qa.go`（沙箱复用）、`agent_service_context.go`、`model.go`、`agent_stream_handler.go`（锁范围） | A |
| 批 2：P1 提效 | `T0587` | P1 | `T0586` | `AgentStreamDisplay.vue`、`utils/{chatMarkdownRenderer,highlight,mermaidShared}.ts`、`composables/useChatStreamHandler.ts`、`internal/im/service.go`（300ms 去重与轮询）、`internal/handler/session/{stream,helpers}.go`、`AgentList.vue`（懒加载） | A |
| 批 2：P1 提效 | `T0588` | P1 | `T0413` | `internal/agent/collaboration/{store,runtime,model_budget}.go`、`internal/application/service/agent_collaboration*.go`（及 PG/SQLite 迁移） | I |
| 批 2：P1 提效 | `T0589` | P1 | `T0413` | `internal/application/service/{im_sandbox_runtime,im_sandbox_grant}.go`、`internal/im/octo_execution_binding.go`、`internal/im/octo/factory.go` | I |
| 批 2：P1 提效 | `T0590` | P1 | `T0585` | `knowledge_housekeeping.go`、`task_inspector.go`、`repository/wiki_page.go`、`handler/wiki_page.go`、`octobusiness/{quality_worker,service,workbench_v3,ops_v4,report_delivery_v3}.go`、`octointegration/relay_admin.go`、`internal/models/{chat/ollama,utils/ollama/ollama}.go` | I |
| 批 3：P1 收敛 | `T0416` | P1 | `T0413,T0414` | `internal/types/{agent_capabilities,agent_runtime,qa_turn_bootstrap,stream_category,custom_agent,im_execution_scope,run_mode}.go`、`session_agent_qa.go`、`agent_service_tools_mcp.go`、`session_knowledge_qa.go`、`internal/agent/think.go` | I |
| 批 3：P1 收敛 | `T0591` | P1 | `T0588,T0416` | `internal/agent/collaboration/{policy,runtime,fixed_team,model_budget}.go`、`internal/agent/tools/member_delegate.go`、`agent_collaboration_channel_coordinator*.go`、`agent_collaboration_skills.go`、`internal/im/{octo_collaboration,octo_expert_selection,octo_team_policy_plan}.go`、`TeamActivity.vue`、`useTeamActivity.ts` | I |
| 批 3：P1 收敛 | `T0592` | P1 | `T0586,T0416` | `frontend/src/views/agent/`、`AgentShareSettings.vue`、`TeamTemplatePicker.vue`、`TeamMemberFields.vue`、`McpServiceDialog.vue`、`OctoIssuesListView.vue`、`OctoWorkbenchView.vue`、`OctoQualitySplitView.vue`、`utils/agentTeam.ts` | A |
| 批 4：P2 收尾 | `T0610` | P2 | 无 | `deploy/octo/{compose.yaml,embedding-adapter.py,release-clean.sh}`、`cli/internal/{cmdutil/authrefresh.go,mcp/tools.go}`、`cli/cmd/mcp/serve.go`、`embed_channel.go`（游标）、`internal/im/service.go`（Lua/thread/`last_request_state`）、`.github/workflows/docker-image.yml` | A |
| 批 4：P2 收尾 | `T0611` | P2 | `T0591,T0592` | `docs/product/`、`CHANGELOG.md`、`docs/swagger.*`、六语词条、`check_octo_identity.py`、`styleGuard.test.mjs` | A |
| 批 4：P2 收尾 | `T0710` | P2 | 全部前项 | 仅测试、隔离验证记录与本文核对表 | I |

## 三、逐任务详细修复解决方案

### 批次 1：P0 可靠性、安全边界与数据正确性止血

#### T0413 · LLM 关流与 IM 池止血

| 问题 | 精确位置 | 根因与影响 | 修复方案与回归验证 |
|---|---|---|---|
| LLM 流静默关闭导致 IM worker 永久死锁 | `internal/application/service/chat_pipeline/chat_completion_stream.go:179-250`、`internal/im/service.go:3219-3224,3528-3598,3717-3880` | `responseChan` 关闭且无 `Done`/`ResponseTypeError` 时仅打日志 `channel_close` 退出；IM 快速问答未关 `done`，5 次耗尽 `defaultWorkers=5` 并持续续租 Redis 占位；Web SSE 无限心跳，MCP `ask` 挂满 4 分钟 | 在 `PluginChatCompletionStream` 退出循环前若未发出终态（`Done` 或 `EventError`），依据 `ctx.Err()` 区分取消与异常断流并显式发射 `EventError`（或保留已产出内容并补 `Done:true, Truncated:true` 经业务判断），IM 侧所有路径均 `defer closeDone()` 并为非流/快速问答加合理兜底超时；补模拟静默关流测试覆盖 IM/Web/MCP |
| `waitForIMSandboxQuiescence` 占死共享 IM worker | `internal/im/service.go:3186-3205,2430-2434` | `SealIMSandboxTurn` 持续失败时在 `qaQueue` worker 内 `for { time.Sleep(1s) }`，无退避、不感知 `stopCh`，5 个故障容器即拖死全副本所有 IM | **保持会话锁绝不提前释放**；将未确认释放的会话锁移交独立的后台清理队列（带指数退避、告警计数、持久化/分布式隔离标记与 `stopCh` 退出），主 worker 立即归还给 `qaQueue`；补 Docker 持续报错时非沙箱问答仍正常的并发测试 |
| IM 流式卡片泄漏、晚取消丢落库与授权复核遗漏 | `internal/im/service.go:3212,3500-3511,3927-3929,2412-2418,2652` | `StartStream` 早于 `CreateMessage`，插库失败未调 `EndStream`；`runQA` 用可取消 `ctx` 调 `UpdateMessage` 致 `/stop` 竞争误删已发文本；流式/回退路径跳过 `req.sources.authorize(ctx)` | 统一用 `defer` 在未进入消费循环前收尾卡片；`runQA` 落库改用 `imOutboundContext(ctx)`；流式与回退发信前补齐 `req.sources.authorize(ctx)` |
| 失败 `Execute` 仍标 `IsCompleted=true` 并双发 `EventError` | `internal/agent/engine.go:511-520,780-787`、`internal/handler/session/agent_stream_handler.go:798-823,887-904`、`session_agent_qa.go:539-550`、`qa.go:2241,2261` | `defer emitCompletion()` 无条件触发 `handleComplete` 把 `IsCompleted` 设为 `true`，随后 engine 和 service 各发一次 `EventError`，`qa.go` 最后又发 `ResponseTypeComplete` 并吞错误 | 给 `AgentCompleteData` 明确 `Failed`/`Cancelled` 终态标志（仅成功非取消时设 `IsCompleted=true`）；`handleError` 去重并清除已完成标记；`qa.go` 对失败态不再发成功 `complete` |
| `WithImageDescriber` 信号量未初始化 | `internal/agent/options.go:103-105`、`internal/agent/engine.go:319-322,1722-1725` | 相比 `SetImageDescriber`，option 版本漏建 `imageDescribeSlots` channel，导致并发工具调用失去 VLM 并发上限 | 提取共用 `initImageDescriber` 或在 `NewAgentEngineWithOptions` 结尾统一初始化；补并发调用上限测试 |
| 循环头取消死分支、空响应重试被遮蔽、`SanitizeMessages` 丢推理 | `internal/agent/engine.go:824-834,1143-1164,1329-1376`、`internal/agent/tools/sanitize_messages.go:45-63` | 循环头取消后调立即返回 `ctx.Err()` 的 `streamFinalAnswerToEventBus` 仍标 `IsComplete=true`；第 3 次空响应先撞 `consecutiveSameContent`；合并连续 assistant 消息丢掉第二条 `ReasoningContent`/`ReasoningSignature`/`ReasoningMetadata` | 取消时不再误标 `IsComplete=true`（仅在未取消或使用 `WithoutCancel` 策略明确时收尾）；调整空响应判定先于重复判定；合并时按顺序保留或拼接推理内容/签名（若供应商不支持多段则拒绝合并） |

#### T0414 · 跨渠道与平台安全边界加固

| 问题 | 精确位置 | 根因与影响 | 修复方案与回归验证 |
|---|---|---|---|
| Embed 匿名访客可触发沙箱、拉满推理成本并伪造 `channel` | `internal/handler/embed_channel.go:943-1002`、`internal/middleware/embed_auth.go:131-149`、`internal/application/service/agent_service.go:396-403,577-592,667-697` | `patchEmbedChatPayload` 未封禁沙箱工具、未剥离 `reasoning_effort` 与 `channel`；`EmbedAuth` 将读接口与 `POST /agent-chat` 共享单一限流桶，无并发上限 | 服务端按 `AuthSourceEmbed` / `PrincipalEmbed*` 显式阻断沙箱工具（shell 与文件读写）；`patchEmbedChatPayload` 删除 `reasoning_effort` 并强制写入 `channel = "embed"`；拆开读接口与聊天限流桶并补会话级并发上限；对齐 `allow_web_search` 与智能体开关说明 |
| MCP `ask` 暴露自定义智能体沙箱/Skills/MCP 与会话缺陷 | `internal/types/mcp_endpoint_tools.go:164-182`、`internal/mcpserver/tools_ask.go:276-324,405-416,464-483` | 放行同租户任意自定义智能体且只关 `WebSearchEnabled`；失败部分输出误存 `IsCompleted:true` 且无 `IsFallback:true`；缺 `RejectSendIfRewinding` 与 `HoldSandboxTurn`；`SetSessionOwnerID` 失败留孤儿会话 | 在 MCP `ask` 执行路径显式禁用沙箱、Skills 与 MCP 服务（仅保留受授权检索与问答）；修正失败落库标志并透出可见错误摘要；补齐回滚与锁保护 |
| Web 非编辑者可覆写 `mode: "required"` | `internal/handler/session/qa.go:362`、`internal/application/service/session_agent_qa_collaboration.go:147-149,199-201` | 仅在 `cfg.Members != nil` 时检查 `CanEditCollaboration`；任意 Viewer 可强迫开启多智能体扇出放大成本 | 对任意高于存储态的协作模式升级（尤其 `auto`/`off` → `required`）及 `max_concurrency`/`timeout_seconds` 越界覆写均要求 `CanEditCollaboration` |
| `ResolveAgentPrompt` 绕过宿主审批校验 | `internal/handler/mcp_service.go:868-924,1013-1045`、`internal/agent/approval/gate.go:740-748,797-837` | `ResolveAgentPrompt` 接收 `kind: "tool_approval"` 但未对齐 `CanManageHostApprovals` 检查，且 `validateToolApprovalResponse` 未校验 `scope`/`access` 枚举及 prompt 是否提供宿主审批 | 抽共用校验函数，两条入口一致执行权限、枚举（`scope ∈ {once,session}`、`access ∈ {read,write}`）与 prompt 能力核验 |
| MCP OAuth `Origin` 信任与 OIDC `redirect_uri` 未校验 | `internal/mcp/oauth_redirect.go:115-133`、`internal/handler/mcp_oauth.go:124-126`、`internal/handler/auth.go:313-336,450-451,677`、`internal/application/service/user.go:484-541` | 未设 `APP_EXTERNAL_URL` 时信任请求头 `Origin` 作为锚点；OIDC `redirect_uri` 仅靠 IdP 拦截；清理 OIDC cookie 硬编码 `secure=false`；`auth.go:677` 未判空 `h.configInfo`/`Tenant` | `APP_EXTERNAL_URL` 缺失时拒绝动态跨源主机（仅允许已配置可信源或本机回环）；OIDC `redirect_uri` 按 `frontendBaseURLFor(cfg)`/显式白名单校验；cookie `secure` 与写入侧一致；补 nil 守卫 |
| 登录/注册/刷新/改密无限流与禁用账号枚举 | `internal/router/routes_auth_tenant.go:239,248,257,265`、`internal/application/service/user.go:277-313` | `Login` 无 IP/账号限流（可暴力猜密与 bcrypt CPU DoS），返回 `"Account is disabled"` 暴露账号存在性 | 复用 `PublicAuthRateLimitWithRedis` 挂到上述四条公开认证路由（支持按 IP + 规范化邮箱限流）；统一登录失败文案避免区分禁用与密码错误 |
| `mcp-server/upload_paths.py` 文件存在性探测与权限/中间件细节 | `mcp-server/upload_paths.py:23-26,62-68`、`internal/handler/mcp_metadata.go:123`、`internal/middleware/auth.go:270-280,540-546,820-824`、`internal/middleware/error_handler.go:18-44` | 先 `isfile` 后判根目录泄漏宿主文件存在性且未使用 `_current_transport()`；`mayWriteSharedMCPMetadata` 允许跨租户 `SystemAdmin` 刷共享目录；JWT/API key 未查 `tenant.Status`；`resolveTenantRole` 在 DB 错时返回 403 而非 503；`ErrorHandler` 未检查 `c.Writer.Written()` | 改为先规范化并检查 `_allowed_upload_roots()` 再查文件存在性并强制校验 transport；`mayWriteSharedMCPMetadata` 对齐 `g.Admin()`；补 `tenant.Status` 检查、503 区分与 `Written()` 守卫 |
| 原始 `err.Error()` 跨处理器外泄 | `internal/handler/{auth,datasource,web_search_provider,vectorstore,mcp_oauth}.go`、`internal/handler/embed_channel.go:1038` | 多处直接回传底层数据库/上游错误（OIDC 回调甚至拼进 URL fragment） | 统一走脱敏错误助手与错误码映射，原始错误仅记录带 trace 的服务端日志 |

#### T0584 · 报告投递、沙箱准入与数据一致性止血

| 问题 | 精确位置 | 根因与影响 | 修复方案与回归验证 |
|---|---|---|---|
| 多目标报告投递缺原子抢占锁、吞落库错误 | `internal/octobusiness/report_delivery_v3.go:633-695` | 仅内存判断 `pending`/`failed`，并发 `send`/`retry` 双发；丢弃 DB `Updates` 错误；`attempt>=10` 用 `rune('0'+attempt)` 变非数字；返回原始 `sendErr.Error()` | 对齐 `manual_reply.go:197-208` 增加原子状态抢占与 `RowsAffected==1` 校验；改用 `strconv.Itoa(attempt)`；显式处理 DB 错误（失败时标 `uncertain` 禁重发）并脱敏错误文案 |
| Docker 准入插件槽位永久泄漏与计数翻倍 | `deploy/octo/sandbox-limit.py:55-75` | `pending` 仅靠 `AuthZRes` 清除，dockerd 崩溃/丢包即永久占槽至重启；前缀匹配导致容器名请求双计；未拒绝负 `Content-Length` | 为 `pending` 增加时间戳 TTL（与容器实际存活核对回收）；精确规范化容器 ID 与运行态匹配；拒绝负/超限 `Content-Length` 并补单测 |
| 报表导出 HTML 标题注入 | `frontend/src/views/integrations/ops/OctoReportsCenterView.vue:951-954,982-986` | `schedule_name` 未转义直接拼入 `<title>`/`<h1>` | 复用 HTML 转义助手对 `title` 转义并补含 `<script>` 标题的回归测试 |
| 知识库移动与 FAQ 轮询卡死/重叠 | `frontend/src/views/knowledge/KnowledgeBase.vue:1804-1832`、`FAQEntryManager.vue:2109-2146` | 吞全部轮询异常无限重试致 `moveSubmitting` 永久锁死；`setInterval` 缺 `inFlight` 守卫与最大时长 | 增加 `inFlight` 锁、连续错误阈值（404/过期即停）和最大轮询超时，异常时恢复按钮可操作并给出提示 |
| `docreader` 优雅停机、子进程内存与表格边界 | `docreader/main.py:436`、`docreader/parser/{office_process.py:65,excel_parser.py:117-262,xlsx_repair.py:216-230}` | `SIGTERM` 处理器内调 `server.stop(0)` 存在死锁与零宽限风险；`communicate` 无限缓冲子进程输出；Excel 无行列上限，DOM+DataFrame+副本叠加占满内存 | 用事件通知主线程调带宽限期的 `server.stop(grace)`；限制子进程 stdout/stderr 读取上限；增加可配置行列/单元格上限并流式/分阶段释放中间对象 |

#### T0585 · PG 向量、FAQ 与数据源同步一致性修复

| 问题 | 精确位置 | 根因与影响 | 修复方案与回归验证 |
|---|---|---|---|
| 纯关键词 PG 入库序列化 `'[]'` 报错 & 存储估算为 0 | `internal/application/repository/retriever/postgres/structs.go:27,46,62-79`、`keywords_vector_hybrid_indexer.go:75-89,162-167,266-303,342-344` | `HalfVector` 值类型空向量编码成 `'[]'` 而非 SQL `NULL`，触发 `halfvec must have at least 1 dimension`；`EstimateStorageSize` 按 `ChunkID` 查表而写入按 `SourceID` | 改用可空指针/自定义 `driver.Valuer` 使空向量写 SQL `NULL` 并校对 GORM tag；统一 `SourceID` 键估算；补纯关键词 PG 集成测试 |
| FAQ `separate` 模式 `SourceID` 不一致导致幽灵向量 | `knowledge_faq.go:438,598,1823-1826,1992`、`knowledge_faq_import.go:1837-2079` | 创建用 `chunkID-%d`，增量更新删/插用 `chunkID-<md5>`，旧向量永不删除；未变行不更新 `TagID`/`IsEnabled`/`IsRecommended`；删除失败仅打 warn 后继续写入 | 统一一套 `SourceID` 规范并兼容清理旧数字后缀；补齐元数据变更回写；删除向量失败时中止或保留重试状态而非直接覆盖 |
| FAQ DB 优先写入导致索引永久失步、缺标签归属校验、`OnlyRecommended` 失效 | `faq_clone_sync.go:19-57,107-160`、`knowledge_faq.go:395-451,651-669,891-907,1005-1066,1295-1304` | 先写 DB 再改向量，失败后重试因 DB 已一致直接早退；`syncFAQChunkStatusBatch` 漏同步 `recommended`；`UpdateFAQEntry` 缺 `validateFAQTagScope` 且 `OnlyRecommended` 从未被检索读取；`DeleteFAQEntries` N+1 先删 DB 后删向量 | 引入显式向量同步待办状态或先删后写/失败不早退；补齐 `validateFAQTagScope`、检索侧 `OnlyRecommended` 过滤（或明确移除该死参数）；批量删除调整顺序并脱敏日志 |
| 数据源删除失败永久丢游标 & 多副本并发同步竞争 | `datasource_service.go:606,639,1374-1400,1656`、`feishu/core/engine.go:143-156,175-187,291-303`、`nextcloud/sync.go:285-296`、`confluence/connector.go:561-575`、`scheduler.go:585` | 删除失败返回 `nil` 错误，导致连接器从游标基线删除该项造成永久孤儿文档；`manualSyncMu` 仅单机生效，无 `sync_logs` 运行态部分唯一索引；Feishu `maybeCheckpoint` 吞错 | 删除失败必须返回可识别错误以保留游标待下轮重试；在 PG/SQLite 迁移中（授权后、配对号）评估添加 `sync_logs(data_source_id) WHERE status='running'` 唯一索引；Feishu `maybeCheckpoint` 传播 `errSyncRunTerminated` |
| 删除/移动/克隆顺序与 PG `CopyIndices`/`DeleteBySourceIDList` 缺陷 | `knowledge_delete.go:258,281-344,712-759`、`knowledge_clone_move.go:942,1566-1657,1790-1794`、`postgres/repository.go:201-213,687-697` | 删除先提交 Wiki tombstone 再等向量/DB 删除；移动先清源数据再更新转移记录；`getOrCreateTagInTarget` 瞬时失败把映射缓存为空串；FAQ 克隆单遍改图漏跨块引用；`CopyIndices` 丢 `TagID`；`DeleteBySourceIDList` 未限定 `knowledge_base_id` | 调整为先完成不可逆前提核验与可重试状态记录；不缓存失败的空 `tagID`；FAQ 克隆对齐双遍改图；`CopyIndices` 补 `TagID`；`DeleteBySourceIDList` 必带 KB 范围 |
| 检索草稿提前截断迭代 & Wiki 失败文档静默跳过 | `knowledgebase_search_faq.go:202-236`、`repository/wiki_recovery.go:195-199` | 迭代检索在过滤草稿前按 `len(uniqueChunks)>=matchCount` 早停；`retryWikiDocument` 在 `d.id IS NULL` 时静默返回 `(false, nil)` | 先过滤已发布状态再计终止数量；对无死信记录的失败 Wiki 文档显式回表/建重跑任务或返回可诊断错误 |

#### T0586 · 聊天与编辑器前端状态止血

| 问题 | 精确位置 | 根因与影响 | 修复方案与回归验证 |
|---|---|---|---|
| `settings` store 污染全局默认与跨租户 `selectedAgentSourceTenantId` 残留 | `frontend/src/stores/settings.ts:215-338,488-506,525-564,633`、`Input-field.vue:260-267` | 进入旧会话后点击任意开关把整个会话态写入 `WeKnora_settings`；`applyLastRequestState` 不清空上一个共享智能体的 `selectedAgentSourceTenantId`；`selectAgent` 与 `Input-field` 双重覆写 KB | 会话态覆盖存在期间只写“明确被用户改动的用户默认字段”或分离 `sessionOverrides` 与 `globalDefaults`；`applyLastRequestState` 总是重置 `selectedAgentSourceTenantId`（直至后端回传）；合并 `selectAgent` 一次写盘 |
| 停止失败卡死、流错误转圈、问助手 `session_id` 恒空与竞态 | `frontend/src/views/chat/index.vue:108-109,642-651,993,1086-1091,1232-1260,1337-1341,1483-1500,2150-2167,2290-2298`、`Input-field.vue:281-298` | `handleStopFailed` 恢复转圈但不重连流也不还原终态；`watch(error)` 未标记末条消息结束；`props.session_id` 恒为 `''`；多处定时器/轮询缺 `sessionVisitGuard` 与去重；乐观消息补 `id` 触发 remount | 失败时重连 `continue-stream` 并还原状态；`watch(error)` 显式收尾末条消息；改用 `session_id.value`；补齐 `sessionVisitGuard`、卸载清理与 in-flight 去重；使用稳定 `clientKey` |
| `useChatStreamHandler` `markRaw` 吞事件、回调乱序与 `streame.ts` 解析容错 | `frontend/src/composables/useChatStreamHandler.ts:361,502-504,785,986-1606,1653-1790`、`frontend/src/api/chat/streame.ts:301-308,347` | `willContinueStream=true` 时仍对数组做 `markRaw` 导致 `.push()` 静默丢实时更新；`complete` 早于 `artifacts`/`usage` 触发回调；`replaySegments` 错误/切会话不清理；`JSON.parse` 无 `try/catch` | 续播消息保持响应式并统一追加助手方法；先填完 `artifacts`/`usage`/`agent_complete` 再发 `onReplyComplete`/`onTurnComplete`；切会话/错误/卸载清空 `replaySegments`；包裹 `JSON.parse` 并给 `agent_query` 前补空闲超时 |
| 资源缓存吞错中毒与单依赖失败关掉编辑器 | `frontend/src/stores/chatResources.ts:107-120`、`editorResources.ts:130-156,323-335`、`AgentEditorModal.vue:2182-2186` | 失败返回 `[]` 并设 `loaded=true`，将瞬时抖动固化成“无沙箱/无技能”；`prefetchAgentEditorDeps` 用 `Promise.all` 一处 403/500 即关闭整弹窗 | 错误不覆盖既有有效缓存且不置 `loaded=true`（记录 `error` 状态供UI重试）；`prefetchAgentEditorDeps` 改为 `Promise.allSettled`，仅核心依赖失败阻断打开，非关键依赖降级提示 |

### 批次 2：P1 高回报性能与效率优化

#### T0415 · 单智能体热循环与重复查询优化

- **去重复 BPE 分词**（`internal/agent/token/estimator.go:118-130`、`context_debug.go:42-143`、`engine.go:971,1015`、`think.go:343`、`calibration.go:56`、`observe.go:124,391-408`、`finalize.go:122,257-300`）：`logContextPrediction` 仅在 debug 开启或低频采样下执行且不二次编码；对未变化的工具 schema 列表按版本/摘要缓存 token 数；单轮复用 `EncodeMessages` 结果；`calibration.go` 补 `opts.RuntimeNotice` 增量。
- **修正压缩顺序**（`internal/agent/engine.go:971-1015`）：将 `drainSteerMessages`、`deliverCollaborationEvents`、wrap-up nudge 与 `injectBackground` 后再做超限复检并更新 `currentTokens`（保留受保护尾部语义）。
- **MCP 按需刷新**（`internal/agent/engine.go:841-844`、`tools/mcp_exposure.go:243-299`、`mcp_service.go:76-91`）：增加目录版本/修改时间戳校验与轮内缓存，未变化时不查库不重建 `MCPRegisteredTool`。
- **消除视觉模型冗余 VLM**（`internal/handler/session/qa.go:1736-1780`、`session_agent_input.go:39-41`）：在 `runVLMAnalysisIfNeeded` 中判断 `qaModeAgent` 且当前对话模型支持视觉时直接跳过同步 VLM 与“已查看图片内容”伪步骤。
- **单轮复用沙箱解析与模型查询、并发化 KB 摘要、缩小 `handleComplete` 锁**（`session_agent_qa.go:88,257,270,391-408`、`agent_service.go:352,401-402,471,507-510`、`agent_service_context.go:36-152,447-480`、`model.go:724-762`、`agent_stream_handler.go:887-1120`）：将本轮已解析的 `layout`/sandbox manager/pin 挂在 turn context；`GetChatModel` 同时返回 `*types.Model` 避免再查；`getKnowledgeBaseInfos` 限制并发且空 FAQ 不查两遍；`pageContextIssues` 按 IDs 下推查询；`handleComplete` 在持锁快照必要状态后释放 `h.mu` 再做 checkpoint/上传/写库。

#### T0587 · 前端 60fps 流式渲染与轮询性能

- **渲染记忆化与 `highlightCode` 缓存**（`AgentStreamDisplay.vue:67-122,143-165,347-422,508-545,1343-1345,2908`、`chatMarkdownRenderer.ts:211-263,505-556`、`highlight.ts:130-168`、`mermaidShared.ts:67-77`）：已完成事件（thinking/压缩/工具/推理卡片）按 `(eventId, contentLen/revision, expanded)` 缓存 HTML；流式答案节流或分块稳定渲染（已闭合块记忆化，只重算尾块）；`highlightCode` 加 LRU 缓存并设流式 `maxAutoChars` 上限避免 41 语言 `highlightAuto` 每帧重跑；模板内 `getToolReferenceItems` 与 `getSandboxDiffStat` 改 `computed`/单次传值。
- **移除 `deep: true` 监听器、强制 reflow 与 O(N²) 扫描**（`AgentStreamDisplay.vue:1739-1810,2263,2287,2317,2836-2848`、`useChatStreamHandler.ts:938-943,1453-1481,1845-1864`）：以 `stream.length` + 尾事件版本号替代两处 `deep: true` watch；`buildFullEventList` 改为单一 `computed` 复用；使用 `ResizeObserver`/节流替代 `nextTick` 内 `scrollHeight`；`turnPromptEvents()` 维护按轮索引 Map；`AgentList.vue` 改为 `defineAsyncComponent` 懒加载 `AgentEditorModal`。
- **流式轮询与 IM 更新去重**（`internal/im/service.go:268,1827-1852,3557-3586`、`internal/handler/session/{stream.go:401,435,helpers.go:392,401}`）：IM `flush()` 与上次 `display` 相同则跳过 `UpdateStreamContent`；单机无 Redis 时放宽 IM 轮询并复用统一取消信号避免双轮询。

#### T0588 · 协作状态表拆冷热与索引查询优化

- **注意**：涉及数据库迁移，实施前须确认迁移编号与授权（加载 `octo-migration`）。
- **拆分 `agent_collaborations.data` 冷热状态**（`internal/agent/collaboration/{store.go:34-55,328-404,runtime.go:99,583-628,761-800,model_budget.go:52-100}`、`agent_collaboration_status.go:17-43,60-104`、`agent_collaboration_recovery.go:421-539,593-607`、`agent_collaboration_mcp_guard.go:34-94`）：保留状态迁移与租约围栏的原子 CAS，将高频 `Progress`/心跳、`ModelBudget.Attempts` 及大体积 `ConfigJSON` 快照/已送达正文拆出主行或独立表；补齐 `parent_message_id`/`child_session_id` 查询索引消灭 `PendingPrompts`/`HistoryStatuses`/`stopChildPrompt` 全表扫描；消除 `tickScopes` 三次重复读取；`prune()` 改按状态+时间游标分批清理（修复 >24h 或 >500 行永久漏清）。
- **跨子任务只读检索缓存**：在同一根任务作用域内按 `(kbID, query, filters, authFingerprint)` 做有界短期检索缓存（严格保留每个子任务的独立鉴权校验，未授权绝不命中）。

#### T0589 · Octo IM 沙箱重校验去重与抗抖动

- 定位：`internal/application/service/{im_sandbox_runtime.go:80-94,404-532,im_sandbox_grant.go:19-93}`、`internal/im/octo_execution_binding.go:102-132`、`internal/im/octo/factory.go:158-329`。
- 方案：合并单次 `revalidate()` 内重复的 `im_channels`/`tenant_sandbox_configs` 读取与 `AggregateChildIssues` N+1 查询；私聊校验跳过仅用于展示的 `/v1/bot/user/info` HTTP GET；给 `withAuthorizationWatch` 增加短周期缓存与明确的错误分级（瞬时超时/5xx 有限重试后再 fail-closed，明确撤权/403 立即终止并停容器）；修复 `checkCtx.Done()` 时后台 `revalidate` goroutine 泄漏；修复 `factory.go:306` 闭包参数捕获错用。

#### T0590 · 检索、Wiki、运营与模型适配器效率修复

- `knowledge_housekeeping.go:188-195,302-318` + `task_inspector.go:331-348`：一次拉取队列活跃任务 ID 集合在内存比对（消除 N+1 Redis 全队列扫描），`runSweep` 加 `Select` 与分页上限。
- `repository/wiki_page.go:1696-1754` + `handler/wiki_page.go:1105-1127`：恢复 FTS/trigram 索引或改写查询避免每行 8 次 `~*` 正则全表扫；映射 `isInvalidWikiSearchQuery` → HTTP 400；明确区分检索端点与管理端对 `draft` 页面的过滤规则。
- `octobusiness/quality_worker.go:177-292`：改为按租户公平轮询/分桶限额，修复单租户积压饿死他租户；显式处理 `scopes` 查询错误。
- `octobusiness/{service.go:415-433,workbench_v3.go:202-230,446-449,599,ops_v4.go:79,174-177,report_delivery_v3.go:253-260,503-538}` + `relay_admin.go:200-238`：实现真正的 SQL 分页与总数、不再吞掉 DB 错误并隐去“未知状态勿重发”提示、`enrichIssuesOps` 与 `fallbackBotDeliveryTargets` 改真批量查询；`relay_admin.go` 加分页、约束 `offset`、容忍单行坏策略并报出告警。
- `internal/models/{chat/ollama.go:90-114,242-336,utils/ollama/ollama.go:49-97}`：为 `OllamaChat.ChatStream` 及包装器增加 `select { case <-ctx.Done(): }` 防止直接调用者死锁；`StartService` 移出锁内无超时 HTTP 调用并复用模型列表；`resolveImageForOllama` 传递 `ctx` 并校验 HTTP 状态码。

### 批次 3：P1 核心理念、真相源与多智能体架构收敛

#### T0416 · 统一能力真相源与死抽象清理

- 统一 `MCPSelectionMode == ""` → `"none"`（对齐 `session_agent_qa.go:639-645`、`agent_service_tools_mcp.go:36-46`、`custom_agent.go:601-697`、`agent_capabilities.go:172`），消灭“注入 `<must_use>` 但无工具”。
- 统一角色开关 `nil` 语义：明确文档化并收敛 `AllowAsEntry`/`AllowAsSubagent`/`AllowAsTeamLead` 在普通委派、技能授权（`agent_collaboration_skills.go:71`）与独立负责人（`agent_collaboration_channel_coordinator.go:75`）中的默认行为（推荐：受权扩展能力显式 opt-in，基础角色在默认创建时写入显式布尔值并兼容旧数据）。
- 对 PR #761–#764 的三处半成品抽象做**二选一**闭环：要么真正接入生产路径（`BootstrapAgentTurn` 传入 `SharedAgentReadOnly`/真实 `IMAllow*` 并驱动裁决；`ResolveEffectiveCapabilities` 补齐 `ManagedSandbox`、纯指令技能、非 Octo IM、Web 默认协作并删除 `IMAllowMCP`；`stream_category.go` 接入 `agent_stream_handler.go`），要么删除未接入的包装避免双轨误导。
- 修复 `think.go:347-355` 硬编码 `parallelToolCalls = true`、`run_mode.go:15-17` 过期注释、非 Octo IM 策略说明；为 `KnowledgeQA` IM 补齐 `IMPublicWebAuthorizer` / `withScopedWebEgress` 并在 `RestrictIMAgentConfig` 中清除 `WebFetchEnabled` 与 `DataAnalysisEnabled`。

#### T0591 · 多智能体成本边界、负责人体验与协作闭环

- **Web 安全上限**：在 `collaboration/policy.go:47-68` 给 Web 挂默认 `TimeoutSeconds`（如 600s）与共享 `ModelBudget`（可配上限）；限制 `touchDeadline` 不再无休止延长已过期/卡死子任务；对齐 `cfg.Collaboration == nil` 的 Web 默认行为与能力预览/产品文档（不再出现“预览关闭但运行主动扇出”）。
- **固定团队负责人修复**（`agent_collaboration_channel_coordinator*.go`、`model_budget.go:64`、`fixed_team.go:51-80`）：保留并透传真实错误类别（停止一律吞成 `ErrScope`）；持久化负责人运行记录供排查；不静默丢弃发布态专家的 KB/MCP/Skills/推理强度/温度（按授权交集收窄并显式说明）；入口综合预留可配置的多步预算（而非硬编码最后 1 次）；`team_results` 不再持锁干等全部最慢成员；对齐 3 个外部产品上限与 12 席位配置说明；运行时补齐多节点 DAG 环检测纵深防御。
- **`delegate_agent` 与 IM 动态选人收敛**（`member_delegate.go:26-189`、`octo_team_policy_plan.go:101-103,144-315`、`octo_expert_selection.go:100-191`、`agent_collaboration_skills.go:27-38`）：隐藏或实现 `send_message`；对齐 schema `maxItems` 与内部批处理约束；保留 `agent_id`、`timeout_ms` 与真实错误文本；精简中英文混合描述与 `action=list` 重复灌入；**禁止用正则数顿号 `、` 切片 `cfg.Members[:intent.count]` 丢弃队尾复核者**；稳定化专家 ID（修复 `expert_17` 全量失败）并仅比对本轮已选中成员（消除无关专家变更中断在途轮次）；修复 `octo_collaboration.go:199` 拦截无库专家与正则误禁沙箱；在 `TeamActivity.vue`/`useTeamActivity.ts` 接入“取消整组”、`Result.Error` 与 `POST /goals` 目标修订，移除 `JSON.stringify` watcher。

#### T0592 · 智能体编辑器与非智能体前端收敛

- **`AgentEditorModal.vue`**：改为在打开/卸载或 composable 中成对绑定/解绑 `keydown` 监听（解决常驻挂载叠加与 `v-if` 提示词框绑不上问题）并清理 `catalogPollTimer`/`highlightClearTimer`/防抖定时器；给 `watch(agentMode)` 加 `isInitializing` 守卫并保护模式切换不静默清工具；修复 `intentEditorValue` 清空弹回；`handleSave()` 使用克隆载荷而非就地改写草稿；`gotoIntegrations()` 经 `modalShell.requestClose` 提示未保存改动；并发修改提示提供“重新加载”；把 `readOnly` 真正透传至 `AgentShareSettings`、`SkillsSandboxSection` 安装/升级、`memory_enabled` 与各提示词框；明确标识 `EffectiveCapabilityPreview` 为“上次保存快照”（或支持草稿预览）；去掉 `AgentEditorContext` 的 `Record<string, any>` 并补齐 `CustomAgentConfig` 缺失字段（如 `web_fetch_enabled`/`web_fetch_top_n` 等）；移除多余 `v-html`；补 `AgentList` 收藏/最近共享权限字段与 `fetchList` 序号守卫；清理死 getter `isAgentReady`/`isNormalModeReady`；在 `TeamMemberFields.vue` 预览专家能力交集并统一区分本地模板与服务端版本化团队模板。
- **非智能体前端**：`OctoIssuesListView`、`OctoWorkbenchView`、`OctoQualitySplitView` 补齐请求序号守卫；`McpServiceDialog.vue` 拦截弹窗被浏览器屏蔽错误并补 `inFlight`/超时；`AgentShareSettings.vue` 去挂载双请求并补序号守卫。

### 批次 4：P2 工程脚本、契约与综合复核收尾

#### T0610 · 部署脚本、CLI 与 CI 加固

- `deploy/octo/compose.yaml:254,313`（Neo4j 密码单引号安全与 Redis 密码移出 argv）；`embedding-adapter.py:95,113-114`（有界读取与错误码）；`release-clean.sh:145,151`（bash `<4.4` 空数组/`grep` 退出码与时间戳排序）；`cli/internal/cmdutil/authrefresh.go:62-67`（原子/先 refresh 后 access 持久化）；`cli/internal/mcp/tools.go:574-579,624-627`（补 `assistant_message_id`）及 `cli/cmd/mcp/serve.go:20`（JWT 模式下无法响应挂起审批时的行为契约）；`embed_channel.go:299-300,484-496`（会话游标分页）；`internal/im/service.go:1519,1539,2224,3062-3130`（包级 Lua 脚本、`last_request_state` 移到入队成功后写入、非 Octo thread session 范围隔离）；`.github/workflows/docker-image.yml:22,68`（显式 `permissions:` 与 action 固定版本）。

#### T0611 · 跨模块文档与接口契约同步

- 在前 3 批代码合入后，同步 `docs/product/{architecture,configuration,knowledge-ops,im-sandbox}.md`、`CHANGELOG.md`（未发布）、Swagger、六语词条、`scripts/check_octo_identity.py` 与 `frontend/src/assets/theme/styleGuard.test.mjs`。

#### T0710 · 全栈治理综合回归与独立复审

- 按四层验证矩阵回放：PG + SQLite 双库回归、Web/IM/Embed/API/CLI/MCP 隔离场景、多智能体预算/超时/取消/接管、FAQ/数据源/DocReader 回归、Chromium 浏览器交互验收与流式渲染前后对照（严格区分 S/A/I/R，正式环境容量仍归 `T0709`）。

## 四、跟进与完成判据

- 进度账本唯一入口为 [progress.json](progress.json)，每次批交接由主代理运行：

```bash
python scripts/octo_roadmap.py audit
python scripts/check_docs.py
python scripts/ai_verify.py
```

- 任一任务只有同时满足“代码合入 `main` 的完整 merge commit SHA + PR + 对应等级（`A`/`I`）可复核证据”才可标为 `completed`；未跑的真实环境项与 `T0709` 正式容量压测保持分开汇报。

## 五、综合回归复核（T0710）

复核基线为前 15 项合入后的 `7903cf0039ab678895011bc791ec007a4c7cc9dd`。下表给出可定位的回归入口。各项合并提交和 CI 运行号见进度账本。

| 范围 | S 源码 | A 自动化入口 | I 隔离验证 |
|---|---|---|---|
| 双库 | 同步中唯一约束、协作版本条件和冷热记录外键 | PG 180、181 与 SQLite 96、97，App 仓储测试 | 临时 PostgreSQL 17 与内存 SQLite 验证存量冲突、回填、拆分后阻止撤销及级联清理。两笔 PostgreSQL 事务分别竞争启动和同版本更新，每组只成功一次 |
| Web、IM、MCP | 流式插件、终态与锁释放顺序 | `TestIMQAClosedProviderStream`、`TestQuickAnswerFailure`、`TestAskReportsFailures` 系列 | 模型替身直接关流。Web 记录回退并结束输出，IM 流式及普通回复均退出，MCP 留下失败状态。模拟容器停止未确认时仍持锁 |
| Embed、API、CLI | 会话归属、访客分页、错误响应和凭据来源 | `TestEmbedHistoryCursorSQLite`、`TestEmbedHistoryCursorPostgres`、`go test ./docs/...`、CLI 和 SDK 测试 | 两个回环实例共享模拟 Redis，断连后同会话跨入口仍受限，其他会话和配置可读。模拟凭据写入中断及存储切换，核对拒用、恢复和写确认 |
| 多智能体 | 单层委派、根预算、执行者租约和按版本控制 | `TestWebModelBudgetSharedAcrossLeasedWorkersAndRecovery`、`TestRetryAndTakeoverFenceOldExecutors`、`TestWebGroupCancelParkedParentSurvivesRestart` | 临时 SQLite 核对重试扣额、到期拒绝迟到结果、取消和接管。窄屏浏览器用模拟接口复核保留成员、仅文字和整组取消 |
| FAQ、数据源和解析 | 来源、标签范围、删除确认、Office 与表格限制 | `TestFAQTagRetryReconcilesSavedRow`、`TestStreamDeletionFailureAlwaysBlocksCheckpoint`、`docreader/tests` | 保存后重试和缺失回执保留游标。回环 gRPC 用合成文档核对解析、流式返回和限制 |
| 浏览器 | 会话默认值、成员权限交集与回答分段 | 按 `frontend/AGENTS.md` 配置 Chromium 和 Playwright，运行 `node --test --test-concurrency=1` 并传入各 `*.browser.test.mjs` 文件 | 11 项通过，另用模拟数据检查切换会话后重载、撤权、目标修订后移除旧附件并保留正文 |

流式对照使用相同浏览器、视口和合成输入。40 个已完成的思考事件后追加一段增长的 Markdown，预热 10 帧，采样 100 帧。通过 `AgentStreamDisplay.browser.test.mjs` 复测时检查 30 个标题和全部 110 个增量顺序，耗时仅输出诊断值。

| 同机样本 | 更新含布局 P95 | 帧间隔 P95 | 结束到末段可见 |
|---|---:|---:|---:|
| 优化前 | 5.5 ms | 22.6 ms | 11.62 s |
| 合入后同脚本复测 | 0.5 ms | 18.6 ms | 0.46 s |

Windows 上部分 Go 隔离用例使用临时纯 Go SQLite 驱动和非目标依赖替身。原生 CGO、PostgreSQL、竞态和容器检查按各 PR 的 Linux CI 核对。DocReader 本机 64 项通过，12 项因系统、转换器或样本条件跳过。Windows 前端全套保留既有 PPTX 文件路径分隔符断言差异，浏览器套件单独启用后计数。

**R 真实环境未验。** 未连接生产数据库、投递真实消息或使用真实账号。上线前需按授权核实同步冲突、备份恢复点及协作存储升级顺序，避免新旧写入端混跑。帧间隔 P95 超过 16.7 ms，不能推定稳定 60fps 或正式容量，容量验收保留在 T0709。
