# 多智能体协作、策略裁决与外部转询

本文说明多智能体协作运行时、统一协作策略解析（`ResolveCollaborationPolicy`）、外部转询准入（`ResolveExternalAccess` 与 `TurnAuthContext`）、任务租约与控制屏障（`octo_task_refs` / `octo_task_controls`）及跨成员证据复核。总览与不变量见[架构概览](overview.md#1-核心产品与安全不变量)。

## 1. 多智能体协作运行时与资源计量

Web 与 IM 共用 `internal/agent/collaboration` 的任务状态、并发、超时与控制逻辑；Octo 渠道由 `internal/im/octo_collaboration.go` 与 `octo_collaboration_control.go` 负责触发、身份复核与指令控制。主任务持有原会话答复权，子任务只读且仅向内部信箱提交结果，不得继承父会话投递权或借用父级沙箱。

- **成员输出与预算隔离**：委派、等待与团队汇总工具单次成功输出上限为 `1,048,576` Unicode 字符；上下文压缩时额外为本轮成员答复保留最多 `40%`（不超过 `262,144` Token）。模型调用在发起前计入父任务账本，失败或中断不退还额度；`model_call_limit`、`token_limit` 与费用上限（`cost_limit_micros`、`cost_currency`）按维度取更小正值，`0` 表示不限。独立固定团队负责人不占用子任务并发名额；备选切模须同租户且配置一致的非空 `team_tool_contract` 与 `extra_config.team_fallback_ids`。
- **Web 限额配置**：服务端可通过 `WEKNORA_AGENT_WEB_COLLABORATION_MODEL_LIMIT` 与 `WEKNORA_AGENT_COLLABORATION_ENTRY_RESERVE`（默认保留 `2` 次）设置正数有限上限；未设置有限 Web 上限时不再按 `64`/`272` 隐式截断。
- **逻辑步骤与依赖证据**：`step_id`、`depends_on` 与 `review_of` 在 `agent_collaborations` 的 `Group` CAS 内记录稳定步骤与运行映射。前置失败或修订淘汰时阻断下游并关闭旧审批；就绪依赖以只读 `untrusted_evidence` JSON 信封注入（总上限 `32 KiB`、单依赖 `8 KiB`），仅作数据不作授权。`GoalRevision.Affected` 仅淘汰指定步骤及其传递下游，排空运行在租约期内保留并发占位并阻断整组终稿；同组新旧步骤共享完整别名保留集防止冲突。
- **进展守卫与检查点**：`ProgressGuard v2` 区分真进展（外部实答、`read_original`、`cite`、`send_message`、`interrupt`）与空转，触发守卫时先给予一轮无工具强制收尾；在副作用工具前预占动作指纹，进程失租或回执未知时保留待核，禁止自动重放。

## 2. `ResolveCollaborationPolicy` 统一策略解析

智能体设置、Octo IM 渠道设置与运行时共用服务端 `ResolveCollaborationPolicy`，不再各自解释缺省值。

- **合并规则**：输入按系统默认、部署/组织上限、渠道、智能体与本轮收紧层逐字段取更严格正值（显式 `0` 表示不限），并返回生效值、来源、被覆盖项、存量差异与待核对状态；子智能体继承主策略并共享额度，工具/模型/资料权限仍单独求交。
- **新旧兼容与 CAS 保存**：v1.4 新策略默认不限制累计模型调用、Token、费用与内部成员执行时长；存量配置缺失版本或时限时保留旧版 `600` 秒及并发 `3` 的兼容语义并标记待核对，`task_budget` 仅归因自身。设置页通过 `GET /api/v1/agents/:id/collaboration-policy` 与 `POST .../preview` 复用同一解析（不写库、不调模型），保存须带 `expected_revision` 在锁内执行原子 CAS（冲突返回 `409`），保存后回读校验一致才提示成功。

## 3. `ResolveExternalAccess` 与外部产品转询

外部协作由单一服务端入口 `ResolveExternalAccess` 驱动可用性接口、入口模拟与运行时提示（经 `WithProductConsultationReason` 透传白名单 `external_reason` 与 `fix_path`），对非管理端不泄露受限目标名。发现阶段任何候选被过滤或 `RelayCapabilitySummary` 报错须记录脱敏告警，禁止静默丢弃。

- **持久层与规则管理**：目标配置与运行态位于 `internal/octointegration/relay.go` 与 `relay_admin.go`；共享限制存 `octo_expert_policies`（按租户、对象类型与 ID 保存修订，读表失败或异常 fail-closed 拒绝）。入口模拟不联系外部 Bot、不替代逐次实时鉴权。
- **单路与联合转询**：`StartSingleRelay` / `ResumeSingleRelay` 与 `OpenRelayTurn` 按工作区、目标版本、渠道、区域、会话、用户与话题代次生成稳定建区键，每个子区同一时间只允许一个在途轮次。`RunRelayBatch` 复用 `PrepareRelayBatch` 并发起 1～3 个独立子问题，经 `Spawn` / `Progress` / `Deliver` 按来源汇总并标记分歧与缺失，不自动转发附件。历史复用由 `relay_history.go` 校验，`octo_relay_claims` 固定补问前序摘要、子区与终态序号，普通收件排除转询子区以防 Bot 循环。
- **容量护栏与冷却退避**：当前 v1.3 兼容容量护栏为每根任务总计最多 `16` 项派发、固定团队 `12` 项、单批最多 `3` 个外部成员（按剩余额度可追加，随策略配置收敛）。未知或崩溃 `asking` 槽位按 `max(WaitSeconds, 600s)` 有界过期；健康度按 `(request_owner, target)` 去重，非通信错误立即释放半开租约，停用目标不阻断启用目标。
- **Candidate 入库隔离**：外部回复不直接入库；`ReviewRelayCandidate` 须经独立人工审核并核对来源轮次、摘要、目标库授权与有效期，超时或无权不生成知识缺口。

## 4. `TurnAuthContext` 与实时唤醒隔离

- **单轮短效缓存**：外部转询在同一轮次内通过 `TurnAuthContext` / `turnAuthCache` 复用鉴权与成员列表读取（`15s` 短 TTL、以 `(botUID, method, path)` 账号隔离、完整重放分页 HTTP 响应头），**严禁跨轮次缓存**。
- **写前强制刷新**：每次外部写操作（建子区、发问、原会话交付）前强制 `forceFresh=true` 实时复核，失败即刻驱逐缓存。
- **推送仅作唤醒**：入站 WebSocket 命中活跃转询子区时，仅通过 `NotifyRemoteWakeup` 在单一 `select(wakeCh, timer)` 等待窗口内唤醒等待协程并执行核验后的 `SyncReplies`，绝不信任推送载荷本身；多成员结果在外询时限内锁定后，主智能体仅在原任务剩余时间内汇总与投递。

## 5. `octo_task_refs`、`octo_task_controls` 与任务租约闸门

- **入队前登记与确定性解析**：普通问答与协作任务在入队前写入 `octo_task_refs`（按租户、渠道、Bot、智能体、账号、授权范围、群/子区/私聊、会话与任务号多维隔离）。`/tasks`、`/status`、`/stop`、卡片与引用按「可信引用/卡片 → 明确任务号 → 本人唯一活动任务」解析；多候选只列有权摘要，管理员未指定任务号时不自动选中组内他人任务。
- **原子控制 CAS**：`octo_task_controls` 以原消息唯一键在短事务内记录控制版本、动作与时点；重复消息与重复停止返回首次受理结果且不推进版本，过期或参数冲突请求拒绝。
- **租约心跳与 Fail-Closed 闸门**：执行端与入队等待持有带代次与心跳的任务租约（过期租约不能由心跳复活）。服务端在工具调用、模型请求、附件下载/解析、产物登记与文件/平台投递前校验租户、范围、任务、租约代次、未停止状态与有效期，**数据库异常一律 fail-closed 拒绝**；运行期 DB 错误重试超租约 TTL 即取消执行并保留首因。
- **停止屏障与重启巡检**：停止先写持久屏障再取消执行；仅当 worker 实际返回且沙箱容器确认停止后才写静止与隔离解除，否则保持停止中并标记隔离待核。重启巡检将遗留任务对账为待恢复、中断或隔离待核，并从控制账本幂等重放已受理控制；查询与停止优先于长工具队列执行。

## 6. 协作资料复用与交卷再鉴权

- **短期检索排序复用**：同一任务、父执行代次、租户、调用者与有效范围内，对相同单库查询最多复用 `10` 秒候选排序（单条 `≤ 128 KiB`、最多 `64` 项，不缓存原文；跨租户、FAQ、图片、密钥限定及全召回查询绕过）。
- **交付前逐源核验**：检索命中、分段片段与协作记录均携带来源指纹与版本；引擎结束后、交付原会话前使用当前身份与权限重验所有引用与附件摘要，校验失败或必需上下文丢失时舍弃待交付稿并要求重新检索，绝不把失权或过期证据带入新轮次。
