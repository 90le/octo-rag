# 渠道接入、工作区扩展与沙箱边界

本文说明统一消息渠道契约（`im.Adapter`）、工作区与智能体扩展注册（`workspaceRoutes`、`AgentToolExtensions`）、Octo IM 收件/原件投递链路，以及 Docker/Lite 沙箱与受控项目工作区隔离边界。总览与不变量见[架构概览](overview.md#1-核心产品与安全不变量)，配置操作见[IM 沙箱](../im-sandbox.md)与[配置指南](../configuration.md)。

## 1. `im.Adapter` 契约与平台交互

- **能力发现**：消息渠道以 `im.Adapter` 为必需契约，按需实现 `StreamSender`、`FullOutputProgressSender`、`ProcessingProgressNotifier`、`TeamProgress`、`FileDownloader` 与 `generatedFileSender`。未注册或空工厂禁止启动渠道，接管后缺少工厂须释放租约。
- **回复与分段**：群与子区默认只发一次完整答复。仅当可信调用方确认用户同意、支持引用且已有两份独立审核结论时，才可调用 `SendReplyParts`（每段重验权限、引用同一原消息并固定分段编号，不切分流式文本）。进度卡默认收起，仅按授权投影公开阶段，不输出工具参数、推理或原文。
- **指令与线程隔离**：私聊可直接输入 `/new`、`/clear`，Octo 群与子区须先原生 `@` 机器人；引用正文与附件说明不执行指令。`/tasks`、`/status`、`/stop`、`/files`、`/send`、`/revise` 按用户、原会话、渠道与授权摘要隔离，多候选时不猜测目标。非 Octo 线程复用必须匹配原渠道与当前范围，禁止跨渠道覆盖旧映射。

## 渠道和工作区扩展

业问专有工作区路由与渠道生命周期在 `internal/container/product_extensions.go` 集中装配，扩展之间不得依赖注册顺序，缺少必需依赖时应在依赖解析阶段显式失败：

| 扩展点 | 注册位置与职责 | 边界约束 |
|---|---|---|
| `workspaceRoutes` | 挂载 4 组扩展路由（群与业务、渠道、会话回传与产物、数据源与资料空间） | 复用鉴权与 RBAC 分组，位于 API Key 策略校验前 |
| `imExtensions` / `productTasks` | 加载渠道前注册适配器与会话桥，加载后启动报告任务（标准队列与 Lite 共用） | 关闭时先停任务再逆序释放扩展与 IM 服务 |
| `AgentToolExtensions` | `octo_agent_tools.go` 装配 7 项业务工具、`source_browse`、`github_release_lookup`、检索追踪与文件工具 | 每轮按会话投递能力构建文件工具；业务工具不可自报身份或发送目标 |
| `internal/im/execution_scope.go` | 对照智能体工具列表与渠道允许范围 | 仅未设置列表时继承渠道默认；显式空列表与无交集保持关闭 |
| `internal/application/service/knowledge_process.go` | 通用解析、发布与异步入库管道 | 延续上游共用服务，改动须保留文档有效性、可见性与原版行为 |

## 2. Octo IM 收件、交付与开放原件

- **收件幂等与回读**：入站消息先写入 `octo_message_inbox` 再入队；`Retry` 不重跑模型，人工回复与运营报告外发前均由服务端重验渠道与知识授权并写审计回执。附件回读仅允许平台固定 CDN 的 HTTPS 地址（校验域名、证书、禁跳转与大小上限）。
- **会话成品与重发**：`internal/im/octo_resend.go`、`artifact_input.go`、`octo_original_tools.go` 与 `internal/octobusiness/session_artifacts.go`（`list_session_artifacts` / `deliver_artifact`）统一处理文本与二进制产物登记与发送。`OCTO_RAG_ARTIFACT_RETENTION_DAYS` 控制普通成品保留期（1～3650 天，默认 `30`），预签名上传（GET → 存储 PUT → 原生消息）不带 Bot Token/Cookie。
- **已发布文档原件**。主智能体明确调用 `deliver_artifact` 后，服务端依据本轮 `original://` 引用复核来源、版本和摘要。单件和目录投递引用随轮次失效，长任务无需每两分钟重新选择。版本变更须重新获取。默认发送到当前会话，明确私发给本人、通过原生提及核实的同事或指定 `内部群[群ID]` 时重新授权来源和目的会话。子区不能以“本群”指令扩大收件范围。
- **目录交付**。默认按冻结清单去重后逐件发送，单件读取或发送明确失败时记录文件名，复核授权后继续。超限文件单独计数。撤权或回执不明立即停止，引用原请求继续时跳过已有成功回执的文件。明确要求打包时才以有界 ZIP 交付完整清单和原件。
- **内部取件**。单件超过 20 MiB 或平台明确拒收时可发送一小时有效的取件入口，要求只发附件时禁止改发链接。取件模式写入 `octo_original_pickups` 的快照。按租户、渠道、账号配置了 `OCTO_ORIGINAL_PICKUP_IDENTITIES` 时，要求收件人原生身份与 Web 账号一一绑定，缺失或无效映射拒绝取件。未配置该组合时，持有链接的本租户有效 Web 成员均可取件，无需属于原会话。每人独立记录续传与确认进度。旧快照保留绑定限制，新增映射后旧租户范围链接停止生效。打开时核验投递账本、有效期和站点地址，取件时复核成员、渠道、来源及目标权限、发布状态和 SHA-256，传输每 8 MiB 或 2 秒复核，失败即截断。
- **原件渲染**。指定 PDF 页在无网隔离办公环境按页渲染。

### 三域分离与三道边界

**三域分离**决定在途任务如何响应变化。

- **真实安全撤权**。渠道停用、成员失权、已准入知识库失去全部有效访问途径或必要能力被收回时，立即停止受影响的执行，阻断交付并清除失权来源的派生内容。无法证明授权时一律拒绝放行。
- **合法演进与扩权**。按单调子集复核，当前授权必须覆盖本轮准入范围。本轮仍使用已准入范围。新增授权和生成参数调整在下一轮生效，资料更新在下次授权检索时生效。只要原授权有效，就保留在途任务和多轮历史。
- **运行态卫生与基础设施抖动**。无附件的纯文本问答不因探测目录而唤醒容器。分页缓存淘汰不改写历史工具消息。瞬时故障可有限重试或在原授权内降级，终止时用固定原因码记录诊断，保留仍有权查看的步骤。工作区编辑不代表文件已交付。

**三道边界**分别约束读取、原件发送和生成结果交付。

1. **入站与检索**。私聊先核实创建者、好友或白名单规则及黑名单。群和子区须已验证且允许提问，实时核实群成员和子区成员，机器人还须列入白名单。查询和原件范围均为 `tenant_public ∪ EffectiveBindings`，包括按配置继承的主群绑定。无授权时禁止回退全库。维护授权独立，不能用来扩大可查范围。
2. **已发布原件**。`live` 模式在读取前后核对当前文档和来源。仅接受已绑定的持久有效源文件、已发布手工文档的 Markdown 导出和可核实归属的旧上传。按 SHA-256 校验实际字节，发送和取件时复核目标权限，批量交付还要核对目录和各项版本。草稿、停用、已删除、外部链接和未绑定资源均拒绝。显式关闭文件投递时不得发送，原件授权不启用 Shell 或技能，不适用于会话附件和项目文件。旧版本凭据仍按原快照核验。
3. **AI 产物与普通文本**。主智能体显式调用 `deliver_artifact(workspace_path=...)` 或 `deliver_text_file` 时，输入文件名或格式关键词不限制交付成品。禁止保存、仅保存、禁止发送和旧版仅 Markdown 授权仍生效。被动收集继续按原规则筛选。交付仍须验证渠道、会话、权限和实际依赖的来源，文件还须核验投递能力和目标。`QualityTurn` 超出上限时优先裁剪普通文本分块统计项而非判定撤权，仅当原件、Wiki 或图谱等必需证明缺失或截断时仍拒绝放行；项目交付溯源移除 64 条硬上限并提升至有界上限，普通正文刷新与 Wiki 在原来源文档仍有效时的更新不再中断在途或已有项目交付。

## 3. Docker/Lite 沙箱与受控项目工作区

- **来源与模式隔离**：标准与 Lite 服务端均不链接本地沙箱，不读取宿主机目录或执行宿主命令。`sandbox_origin.go` 隔离 Web 与 IM 沙箱来源。远端工作区按会话隔离，Web/API 从 `sessions` 读取固定配置及所属租户，终端按需启动。Octo IM 仍逐轮核验容器绑定。`WEKNORA_SANDBOX_ALLOW_PRIVATE_ENDPOINTS` 需部署与租户双方授权且不授予 IM 联网权。
- **IM 无网 Docker 硬边界**：由 `internal/sandbox/`（`im_policy.go`、`im_docker_budget.go`、`im_binding.go`、`im_session.go`、`skill_paths.go`）强制执行：`network=none`、丢弃全部 capabilities、只读 rootfs、`/workspace` 512 MiB 与 `/tmp` 256 MiB tmpfs、固定本地不可变镜像 `OCTO_IM_SANDBOX_CLEAN_IMAGE_ID`、单容器上限 `2 CPU / 3 GiB / 384 PIDs`、命令默认 `120s` / 最长 `600s`、普通命令每路 `128 KiB` 首尾截断（原始流上限 `16 MiB`，超时确认终止后保留本轮工作区；内部助手保持严格非截断）。执行前由 `PrepareIMSandboxTurn` 确认旧容器静止，执行中定期复核权限（每 5 秒一次、单次限时 5 秒，明确撤权立即停机，瞬时超时有限重试），收尾由 `SealIMSandboxTurn` 确认停止；单实例最多保留 `128` 个持锁清理任务，停止失败在 Redis 留下不过期隔离标记。
- **受控项目工作区（`/workspace/`）**：活动项目最多 384 MiB，单文件最多 100 MiB，更低的持久化策略优先。`/tmp/` 和 `/workspace/tmp/` 不进快照。含保留前缀的旧项目沿用 `/workspace/project/`。策略由 `TenantSandboxConfigService`（`workspace_policy.go`）读取 `workspace_policies` 计算；项目会话经 `workspace_access.go`、`im_workspace_project.go`（绑定 `im_channel_sessions.metadata`）、`workspace_sources.go`、`workspace_manifest_store.go` 与 `workspace_turn.go` 管理，独立于输入/输出/技能区，通过内置无跟随助手逐组件 `NOFOLLOW` 校验。本地独占写入使用 `CreateWorkspaceObject` 持锁预留磁盘容量，五分钟巡检 `ReconcileWorkspaceWrites` 按持久卷标清理过期暂存；收尾遵循「暂存成品字节 → 封闭写入 → 等待静止 → 核对冻结原容器 → 有界校验提交 → 停止容器」两阶段原语，提交前失租或容器退出直接失败，零模型重发不伪造精确成员绑定。
- **IM 项目交付**　主智能体显式投递时不受输入文件名或格式词表限制；被动自动收集允许通用 PPT 请求交付离线 `.html` 或 `.htm` 演示稿，指定 PPTX 或 PDF 时按指定格式筛选。单附件超过 20 MiB 时，确认保存后提示用户登录网页版会话下载。
- **嵌入渠道与账号登记册**：嵌入渠道禁止沙箱与文件读写，宿主短期令牌与匿名访客完全隔离；站点账号登记册（`internal/application/service/credential/`）默认关闭，需 `SYSTEM_AES_KEY`（32 字节）与 `OCTO_CREDENTIAL_VAULT` 启用，禁止代理、IM、嵌入页与 API Key 读取。
