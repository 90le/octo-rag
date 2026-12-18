# 六个项目怎样组织智能体协作

**主智能体验收要求。** 落实研究结论时，沿普通消息入口追到实际工具调用。验收保留一个无需协作的反例和一个无产品名的混编任务，检查谁选择成员、谁审阅证据、谁交付文件。独立分类器、模拟路由与界面截图不能代替这些证据。

[配置与界面研究](#配置和操作体验) · [产品要求](PRD.md#72-多智能体协作) · [业问方案](experts-and-access.md#方案总览) · [产品子智能体](knowledge-relay.md#产品子智能体如何接任务) · [实施与验收](PLAN.md#产品子智能体修订与恢复顺序)

**研究范围**　2026-12-15 对照六个项目的固定提交，12-16 复核交互、上游议题和协议。OMP 指 oh-my-pi，Orca 指 Stably 的开发工具。记录公开文档、源码和讨论的证据，未运行第三方产品、横评性能或验证实际部署。业问取舍供评审，验收另见[实施计划](PLAN.md#统一协作验收矩阵)。

## 先看结论

**业问建议**　员工只找一个入口，由入口理解需求、委派子问题、验收结果并交付。企业资料权限、知识时效、原题关联、跨群可见性和原件收件仍由业问核验。

| 项目 | 长期保存什么 | 一次工作如何组织 | 最适合借鉴 | 直接照搬会发生什么 |
|---|---|---|---|---|
| Multica | 智能体、运行环境、编组、事项 | 编组先唤醒组长，成员按需参与 | 轻量组队、区分职责与授权 | 将事项流程设为提问前提会增加员工操作 |
| Orca | 具名 Bot、会话、工作区 | 询问、转交责任和状态通知有不同含义 | 跨主体提问、回复关联、人工接管 | 共享拥有者权限不符合企业群的逐人授权 |
| T3 Code | 父子线程、执行和事件 | 应用委派与底层模型服务原生委派并存 | 操作按能力显示、结果合并、重启对账 | 只观察到活动也展示可停止或已完成 |
| Codex | 可复用角色配置、线程 | 父级给分工，子线程并行，父级收集 | 角色配置、隔离和审批归属 | 原样复制完整会话会向产品群带入无关资料 |
| OMP | 专家定义、子会话和工作记录 | 按模型角色用不同模型，运行中可补充指令 | 分开职责、当前活动和后续纠偏 | 仅按行拆分会漏掉一句话里的多个目标 |
| OpenCode | 智能体配置、会话关系 | 异步委派与追问共用一个工具 | 每轮报告先保存再通知 | 仅凭会话号关联会忽略 IM 的用户和受众边界 |

## Multica 深读

### 为什么它最值得参考

**组队只需名称和一名智能体组长。** Multica 的项目负责人表示项目归属。独立的 Squad 负责分工，组长自动入组，可增补人或智能体、职责说明和团队指令。职责供组长判断，不授予权限，也不自动增加并发。创建时无需编排依赖、预算或审批。见 [项目与负责人](https://github.com/multica-ai/multica/blob/9fd6afeb7b6666e88dd52cfc752f053fc34eb424/apps/docs/content/docs/projects.mdx#L45-L107)、[Squad 的组成与派发](https://github.com/multica-ai/multica/blob/9fd6afeb7b6666e88dd52cfc752f053fc34eb424/apps/docs/content/docs/squads.mdx#L9-L45)。

**身份和运行状态分开。** 智能体的 Description 只供展示，Instructions 随运行生效。技能按智能体挂接，修改影响后续运行。运行环境决定可用性（在线、不稳定、离线），执行记录决定负载（工作中、排队、空闲）。离线时排队任务可继续等待。见 [智能体配置和生命周期](https://github.com/multica-ai/multica/blob/9fd6afeb7b6666e88dd52cfc752f053fc34eb424/apps/docs/content/docs/agents.mdx#L13-L100)、[技能挂接和生效时间](https://github.com/multica-ai/multica/blob/9fd6afeb7b6666e88dd52cfc752f053fc34eb424/apps/docs/content/docs/skills.mdx#L84-L111)。

**日志权限有边界。** 开启 [Restrict tool details](https://github.com/multica-ai/multica/blob/9fd6afeb7b6666e88dd52cfc752f053fc34eb424/apps/docs/content/docs/agents.mdx#L68-L79) 后，服务端对智能体所有者和工作区所有者、管理员以外的查看者移除工具输入输出，标记 `details_hidden: true`。工具名称、耗时、思考内容和回复仍可见。

**业问取舍**　团队负责人可留空，由入口协调。区分展示介绍、选人依据和可信指令。群卡按受众权限和设置显示成员分工、阶段、耗时和工具摘要，排除原始参数、工具原文、内部推理、凭据与费用。

### 指派之后发生什么

1. **先找组长。** 指派给 Squad 时，组长得到任务、名单、职责和协作说明。成员按角色收到材料。评论点名与整项改派含义不同。见 [不同角色收到的材料](https://github.com/multica-ai/multica/blob/9fd6afeb7b6666e88dd52cfc752f053fc34eb424/apps/docs/content/docs/squads.mdx#L30-L60)。
2. **选择交接方式。** 默认由组长根据成员回复决定下一步。直接交接模式允许成员点名下一人，反复往返等异常再交回组长。见 [协作模式与回到负责人的条件](https://github.com/multica-ai/multica/blob/9fd6afeb7b6666e88dd52cfc752f053fc34eb424/apps/docs/content/docs/squads.mdx#L61-L113)。
3. **等待阶段结束。** `child_done` 规则按阶段或全部子事项关闭唤醒负责人。关闭包含取消，负责人需判断原目标是否达成。见 [父事项唤醒机制](https://github.com/multica-ai/multica/blob/9fd6afeb7b6666e88dd52cfc752f053fc34eb424/server/internal/service/issue_wakeup_system.go#L23-L249)。
4. **区分改派与重试。** 改派排队任务会重查状态、合并补充。已领取的任务另行处理，完成时按状态决定后续动作。见 [排队改派](https://github.com/multica-ai/multica/blob/9fd6afeb7b6666e88dd52cfc752f053fc34eb424/server/internal/service/task_reassign.go#L65-L313)、[执行终态处理](https://github.com/multica-ai/multica/blob/9fd6afeb7b6666e88dd52cfc752f053fc34eb424/server/internal/service/task.go#L5220-L5261)。
5. **检查调用者。** 管理与调用分别鉴权，转派时考虑最初发起人。输入附件与结果附件分开显示。见 [调用检查](https://github.com/multica-ai/multica/blob/9fd6afeb7b6666e88dd52cfc752f053fc34eb424/server/internal/handler/agent_access.go#L16-L152)、[附件与子事项](https://github.com/multica-ai/multica/blob/9fd6afeb7b6666e88dd52cfc752f053fc34eb424/apps/docs/content/docs/issues.mdx#L132-L154)。

Multica 的[渠道交互](https://github.com/multica-ai/multica/blob/9fd6afeb7b6666e88dd52cfc752f053fc34eb424/apps/docs/content/docs/channels.mdx#L28-L85)区分普通对话与创建事项。**业问取舍**　员工直接提问，入口协调求助、核对原件版本和群受众，更新同一张进度卡并统一答复。外部文字中的点名不触发派发。等待时释放执行槽，避免唯一槽位被等待方占用。

### 四个唤醒议题的处理结果

截至 2026-12-16，以下四项均为已关闭的 GitHub Issue。右栏为业问待验证的场景。

| 议题与关闭状态 | 上游处理结果 | 业问如何验证 |
|---|---|---|
| [#9139](https://github.com/multica-ai/multica/issues/9139) 已完成 | [已合并的 #9202](https://github.com/multica-ai/multica/pull/9202) 查明单批规则上限使状态通知积压，改为分批交替处理新输入与到期检查。调查排除了源任务快速结束导致丢失的推测 | 制造积压和延迟，重启后按已保存的结果补处理，不重复派发 |
| [#11890](https://github.com/multica-ai/multica/issues/11890) 已完成 | 指定回复位置曾让被唤醒者成为原讨论的共同负责人，普通回复会触发两人。[已合并的 #11891](https://github.com/multica-ai/multica/pull/11891) 在判定归属时排除此类关联及其重跑、重试 | 成员回报后员工继续追问，只有入口接单，重放同一消息只处理一次 |
| [#10790](https://github.com/multica-ai/multica/issues/10790) 功能提议，已关闭 | 父事项已有 `--until-issue` 条件可等待其他事项。[#10814](https://github.com/multica-ai/multica/pull/10814) 合并的是帮助与文档修订。[结帖回复](https://github.com/multica-ai/multica/issues/10790#issuecomment-6944488536)未采纳默认唤醒创建者或新增阻塞决策人字段 | 成员请求补充时，待办指向能处理的人。其他成员不得因收到状态而再次运行 |
| [#4636](https://github.com/multica-ai/multica/issues/4636) 不计划处理 | [排查回复](https://github.com/multica-ai/multica/issues/4636#issuecomment-4815032307)未复现手动推进后只唤醒第一阶段。组长上轮仍在执行时去重可能抑制新唤醒，未确认是该例原因 | 下一阶段提前结束时，组长退出前核对未处理结果，避免遗漏或重复汇总 |

## Orca 如何跨主体合作

- **谁承担交付责任。** `question` 请求答案，责任仍在发起方。`handoff` 移交工作，Worker 无权发起。`status` 只通报信息，不能代替对方在等的答复。见 [官方说明](https://orca.dev/docs/bots) 和 [消息用途检查](https://github.com/stablyai/orca/blob/ad85c5376c1e9792504544b1e7aa8464587570b6/src/main/bots/bot-request-policy.ts#L70-L133)。
- **请求与答复分开对账。** 远端按目标会话与请求编号提问，区分明确失败与结果未知。接收时核对来源和答复类型。见 [发送](https://github.com/stablyai/orca/blob/ad85c5376c1e9792504544b1e7aa8464587570b6/src/main/bots/bot-group-remote.ts#L169-L237)、[回读与关联](https://github.com/stablyai/orca/blob/ad85c5376c1e9792504544b1e7aa8464587570b6/src/main/bots/bot-group-remote-answers.ts#L66-L174)。
- **先核对执行，再关闭工作。** 报告匹配执行批次，关闭前检查未完子任务和补充。人工答复需定位原问题。见 [执行报告](https://github.com/stablyai/orca/blob/ad85c5376c1e9792504544b1e7aa8464587570b6/src/main/runtime/orchestration/db/dispatch-context/worker-report-settlement.ts#L66-L153)、[未决事项检查](https://github.com/stablyai/orca/blob/ad85c5376c1e9792504544b1e7aa8464587570b6/src/main/runtime/rpc/methods/orchestration/messaging/bot-handoff-end.ts#L43-L88)、[人工回复](https://github.com/stablyai/orca/blob/ad85c5376c1e9792504544b1e7aa8464587570b6/src/main/bots/bot-items-owner.ts#L45-L110)。

**业问取舍**　外部智能体协作借鉴 `question` 的责任划分。主智能体组织可独立理解的任务，按需改写和补充背景。外部成员自主选工具，入口负责接收原始回复、判断证据、按预算继续委派和最终交付。业务办理绑定员工授权与回执，无需配置“仅知识”开关。无请求编号且无法唯一关联时保留未知状态。只停止等待时，不宣称对方已停止办理。

## T3 Code 如何呈现不同执行方

**同一界面可能有两种控制能力。** T3 管理的委派子线程可交互，底层服务自行创建的子智能体在 T3 界面主要用于查看。应用可以处理跨提供方的委派，角色写入任务说明，权限模式另行校验。可选隔离工作目录，等待结束时任务仍可能运行。见 [子智能体界面](https://github.com/pingdotgg/t3code/blob/b73163302f54f0b9182704918f68719e16addeb5/docs/user/subagents.md#L5-L21)、[委派约定](https://github.com/pingdotgg/t3code/blob/b73163302f54f0b9182704918f68719e16addeb5/packages/contracts/src/orchestratorMcp.ts#L162-L224)、[执行权限](https://github.com/pingdotgg/t3code/blob/b73163302f54f0b9182704918f68719e16addeb5/apps/server/src/mcp/delegatedTaskModes.ts#L34-L156)。

**父任务被唤醒与最终投递各有回执。** 多个结果可合并进父任务待处理通知，恢复时检查未读补充和未完成投递。业问可以据此合并高频进度，但文件仍逐件对账。见 [结果合并](https://github.com/pingdotgg/t3code/blob/b73163302f54f0b9182704918f68719e16addeb5/apps/server/src/orchestration-v2/Orchestrator.ts#L16905-L17068) 和 [恢复检查](https://github.com/pingdotgg/t3code/blob/b73163302f54f0b9182704918f68719e16addeb5/apps/server/src/orchestration-v2/Orchestrator.ts#L19574-L19684)。

**社区反馈与实现分开看。** [固定成员与共享验收 #21256](https://github.com/pingdotgg/t3code/discussions/21256)和[部分环境缺模型时允许分开应用 #53979](https://github.com/pingdotgg/t3code/discussions/53979)均为讨论。[Labs 工作流](https://github.com/pingdotgg/t3code/blob/b73163302f54f0b9182704918f68719e16addeb5/docs/user/workflows.md#L58-L91)另有审批和恢复能力。[开放议题 #52497](https://github.com/pingdotgg/t3code/issues/52497)报告同时渲染数千个子任务会卡顿。业问可据此检查按入口说明模型可用性、按需加载长列表时待办是否仍可定位。

## 三个项目对单个智能体的启发

| 机制 | 核实的实现 | 业问取舍 |
|---|---|---|
| Codex 的角色与环境 | 本地自定义角色可选模型和指令。审批和沙箱沿用父级的实际设置。源码中 V2 可选择是否带入历史，有派发、继续任务、等待和中断等独立动作。见[官方说明](https://developers.openai.com/codex/subagents/)、[角色配置](https://github.com/openai/codex/blob/8c0af20cc066e44b6848e69ea228fedc28db984c/codex-rs/core/src/agent/role.rs#L48-L127)、[历史处理](https://github.com/openai/codex/blob/8c0af20cc066e44b6848e69ea228fedc28db984c/codex-rs/core/src/tools/handlers/multi_agents_v2/spawn.rs#L215-L256)、[动作列表](https://github.com/openai/codex/blob/8c0af20cc066e44b6848e69ea228fedc28db984c/codex-rs/core/src/tools/handlers/multi_agents_v2.rs#L34-L53) | 委派前写清问题、输入与成功标准。任务指令不授权。内部按需取材料，跨产品只给能说明问题的事实 |
| Codex 的结果回传 | 创建过程保留临时子线程的清理责任。终态通知包含版本分支，不能假设所有版本都以同一方式发给父级。见 [创建保护](https://github.com/openai/codex/blob/8c0af20cc066e44b6848e69ea228fedc28db984c/codex-rs/core/src/agent/control/spawn_guard.rs#L31-L94)、[终态处理](https://github.com/openai/codex/blob/8c0af20cc066e44b6848e69ea228fedc28db984c/codex-rs/core/src/agent/control/completion.rs#L29-L143) | 创建中断可恢复，父任务按执行编号接收结果。任何成员结束都要回到目标核对 |
| OMP 的模型角色 | `task`、`smol`、`slow` 通过 `modelRoles` 映射到模型。通用任务、快速调研、审查可分别选用这三种角色。按可用性选模型和请求失败后重试分别配置。见 [角色示例](https://github.com/can1357/oh-my-pi/blob/0ba1ad185a1dc7a8950b5afb99832c53c71d184b/site/src/routes/docs/pages/subagents.mdx#L31-L43)、[角色解析](https://github.com/can1357/oh-my-pi/blob/0ba1ad185a1dc7a8950b5afb99832c53c71d184b/docs/models.md#L985-L1008) | 让多位成员复用选型，保留单独指定模型。按入口权限核对实际可用性，切换模型不改变业务授权 |
| OMP 的临时分工 | 可共享背景、分别给任务。拆分判定器按行或列表取项，再判断依赖。见 [子任务](https://github.com/can1357/oh-my-pi/blob/0ba1ad185a1dc7a8950b5afb99832c53c71d184b/site/src/routes/docs/pages/subagents.mdx#L8-L40)、[自动拆分](https://github.com/can1357/oh-my-pi/blob/0ba1ad185a1dc7a8950b5afb99832c53c71d184b/packages/coding-agent/src/auto-parallel/planner.ts#L60-L188) | 一句话里“分别调查甲乙并给建议”也有两项独立取证，建议由入口综合后写 |
| OMP 的持续协作 | Agent Hub 可向执行中的成员补充指令，空闲时发送会启动新一轮，消息和答复进入子会话历史。Vibe 按轮次等待。见 [协作模式](https://github.com/can1357/oh-my-pi/blob/0ba1ad185a1dc7a8950b5afb99832c53c71d184b/docs/vibe-mode.md#L22-L65)、[工作轮次](https://github.com/can1357/oh-my-pi/blob/0ba1ad185a1dc7a8950b5afb99832c53c71d184b/packages/coding-agent/src/vibe/runtime.ts#L910-L1074)、[任务观察](https://github.com/can1357/oh-my-pi/blob/0ba1ad185a1dc7a8950b5afb99832c53c71d184b/docs/agent-hub.md#L24-L82) | 补充前重查身份和任务版本，区分本轮纠偏与下轮追问。只读成员不显示干预操作 |
| OpenCode 的双重角色 | 同一配置可用于主智能体、子智能体或两者。工具 `subagent` 接收成员、简述、任务正文，可选模型和 `sessionID`。新建时用独立上下文，启动后先返回子会话号。带号续派会核对父会话，运行中可补充指令。见 [角色文档](https://opencode.ai/docs/agents/#modes)、[委派与接续](https://github.com/anomalyco/opencode/blob/dc4ba4223f5798f938e705fb236d14caf71a4e5f/packages/core/src/tool/plugin/subagent.ts#L34-L258)、[深度检查](https://github.com/anomalyco/opencode/blob/dc4ba4223f5798f938e705fb236d14caf71a4e5f/packages/core/src/session/subagent-depth.ts#L7-L22) | 复用同一委派入口，分别核验接待、组织团队和接受委派资格。会话号可跨轮复用，每轮执行另行编号、鉴权和去重 |
| OpenCode 的终态与界面 | 常规委派每轮转为空闲时，先记录报告再向父会话投递 `background-result`。父会话满足条件才唤醒。时间线可进入详情。见 [回报](https://github.com/anomalyco/opencode/blob/dc4ba4223f5798f938e705fb236d14caf71a4e5f/packages/core/src/session/execution/subagent-report.ts#L90-L229)、[桌面卡片](https://github.com/anomalyco/opencode/blob/dc4ba4223f5798f938e705fb236d14caf71a4e5f/packages/desktop/crates/session-view/src/subagent_card.rs#L1-L53)、[任务控制](https://github.com/anomalyco/opencode/blob/dc4ba4223f5798f938e705fb236d14caf71a4e5f/packages/tui/src/routes/session/composer/subagents-tab.tsx#L123-L201) | 分开记录成员回报、入口验收和实际收件。用户看业务进度，有权人员展开诊断 |

**权限回归样例**　OpenCode 的[旧版报告 #6527](https://github.com/anomalyco/opencode/issues/6527)涉及 `task` 子会话继承限制，[修复 #23290](https://github.com/anomalyco/opencode/pull/23290) 已合并。业问应独立验证父任务明确禁用的能力在子任务仍被拒绝。

## 配置和操作体验

2026-12-16 按上述固定提交复核前端。Multica、Orca 和 T3 Code 重点看表单、权限和恢复。Codex、OpenCode、OMP 的终端界面只借鉴信息优先级和动作归属。

| 参考项目与交互证据 | 在业问什么地方采用 |
|---|---|
| Multica 在创建后继续处理入队，重名定位名称，入队失败可单独提示。普通编辑和授权使用不同提交方式。见 [创建与局部失败](https://github.com/multica-ai/multica/blob/9fd6afeb7b6666e88dd52cfc752f053fc34eb424/packages/views/agents/create/use-create-agent-submit.ts#L26-L140)、[保存资料](https://github.com/multica-ai/multica/blob/9fd6afeb7b6666e88dd52cfc752f053fc34eb424/packages/views/agents/components/agent-detail-inspector.tsx#L128-L150)、[权限编辑](https://github.com/multica-ai/multica/blob/9fd6afeb7b6666e88dd52cfc752f053fc34eb424/packages/views/agents/components/inspector/access-picker.tsx#L352-L385) | 资料沿用原表单的保存按钮。明确哪些只保留在表单、哪些已独立保存。已建对象的后续操作失败时只补该步 |
| Multica 将未绑定、无权查看、运行环境离线、加载失败、不支持等状态分开。见 [技能状态](https://github.com/multica-ai/multica/blob/9fd6afeb7b6666e88dd52cfc752f053fc34eb424/packages/views/agents/components/tabs/skills-tab.tsx#L261-L343) | 技能中心和智能体编辑器都显示同一绑定及限制原因。未知不能覆写为空，不能让用户为看列表先进入沙箱 |
| Multica 切换负责人时移除重复成员，创建成功后再添加其他成员。简报面板逐人预览服务端返回的内容。见 [组队操作](https://github.com/multica-ai/multica/blob/9fd6afeb7b6666e88dd52cfc752f053fc34eb424/packages/views/modals/create-squad.tsx#L77-L141)、[成员简报](https://github.com/multica-ai/multica/blob/9fd6afeb7b6666e88dd52cfc752f053fc34eb424/packages/views/squads/components/squad-handoff-sections.tsx#L149-L198) | 原团队弹窗保留一个可选负责人。按成员预览分工和必要材料，产品成员显示拟发正文 |
| Orca 创建失败定位问题，选人时可检索并说明不可选原因，保存包含版本信息。见 [创建校验](https://github.com/stablyai/orca/blob/ad85c5376c1e9792504544b1e7aa8464587570b6/src/renderer/src/components/bots/NewBotDialog.tsx#L196-L266)、[成员搜索](https://github.com/stablyai/orca/blob/ad85c5376c1e9792504544b1e7aa8464587570b6/src/renderer/src/components/bots/BotGroupMembersDialog.tsx#L57-L174) | 来源、成员用业务名称选择。冲突时保留当前输入并核对版本。已失效的负责人需要重新选择，不能悄悄替换 |
| Orca 保留刷新失败前的待办并提示已过期，支持按范围停止并标注未确认项。见 [待办与断连](https://github.com/stablyai/orca/blob/ad85c5376c1e9792504544b1e7aa8464587570b6/src/renderer/src/components/bots/BotGroupItemsPanel.tsx#L322-L374)、[停止范围](https://github.com/stablyai/orca/blob/ad85c5376c1e9792504544b1e7aa8464587570b6/src/renderer/src/components/bots/BotGroupChat.tsx#L179-L216) | 在仍有查看权时保留只读旧状态。停止当前分支、停止整项、停止等待远端分别说明后果。权限失效立即收起受限内容 |
| T3 Code 检查选定环境能否用某个模型，另行设置子任务打开方式和展开偏好。见 [模型与环境](https://github.com/pingdotgg/t3code/blob/b73163302f54f0b9182704918f68719e16addeb5/apps/web/src/components/settings/useScopedModelAvailability.ts#L29-L78)、[打开位置](https://github.com/pingdotgg/t3code/blob/b73163302f54f0b9182704918f68719e16addeb5/apps/web/src/components/settings/SettingsPanels.tsx#L1468-L1517)、[自动展开偏好](https://github.com/pingdotgg/t3code/blob/b73163302f54f0b9182704918f68719e16addeb5/apps/web/src/components/settings/SettingsPanels.tsx#L1884-L1909) | 显示当前入口下模型不可用的原因。个人展开详情的偏好不写回共享协作策略。首期复用已有时间线，不增设布局开关 |
| T3 Code 区分审批、待输入和运行状态。审批关联具体请求，恢复和普通发送互斥。见 [子任务状态](https://github.com/pingdotgg/t3code/blob/b73163302f54f0b9182704918f68719e16addeb5/apps/web/src/components/chat/ThreadSubagentsPanel.tsx#L456-L516)、[审批归属](https://github.com/pingdotgg/t3code/blob/b73163302f54f0b9182704918f68719e16addeb5/apps/web/src/components/chat/ChildThreadApprovals.tsx#L21-L90)、[恢复与发送](https://github.com/pingdotgg/t3code/blob/b73163302f54f0b9182704918f68719e16addeb5/apps/web/src/components/chat/useComposerResume.ts#L89-L147) | 待处理动作优先展示，标明请求来自哪个成员。恢复中防重复提交，未知回执先核对，不能靠前端按钮禁用保证幂等 |
| Codex 在有限空间列出需要审批的来源，可进入对应线程。见 [待审批摘要](https://github.com/openai/codex/blob/8c0af20cc066e44b6848e69ea228fedc28db984c/codex-rs/tui/src/bottom_pane/pending_thread_approvals.rs#L40-L69)、[查看来源](https://github.com/openai/codex/blob/8c0af20cc066e44b6848e69ea228fedc28db984c/codex-rs/tui/src/bottom_pane/approval_overlay.rs#L571-L603) | 在原协作摘要显示待办总数和最先需要处理的一项。用户能回到对应成员和原问题，不必逐个展开寻找 |
| OpenCode 选择器展示描述与当前选项，活跃列表支持筛选、跳转和中断。见 [成员选择器](https://github.com/anomalyco/opencode/blob/dc4ba4223f5798f938e705fb236d14caf71a4e5f/packages/tui/src/component/dialog-agent.tsx#L6-L33)、[筛选与定位](https://github.com/anomalyco/opencode/blob/dc4ba4223f5798f938e705fb236d14caf71a4e5f/packages/tui/src/routes/session/composer/subagents-tab.tsx#L128-L199) | 选择智能体时同时看职责和来源。同名按维护方或产品区分。查看详情返回时保留原题、筛选和滚动位置 |
| OMP 分开处理任务摘要、当前活动、状态和父子层级。见 [任务与活动](https://github.com/can1357/oh-my-pi/blob/0ba1ad185a1dc7a8950b5afb99832c53c71d184b/packages/coding-agent/src/ui/overlays/pickers/agent-hub-model.ts#L20-L82)、[时长与树形结构](https://github.com/can1357/oh-my-pi/blob/0ba1ad185a1dc7a8950b5afb99832c53c71d184b/packages/coding-agent/src/ui/overlays/pickers/agent-hub-model.ts#L154-L260) | 先说明成员负责什么，再说目前做到哪一步。详情显示依赖关系，群内省略工具参数、成本和内部工作记录 |

[转到业问局部设计与交互验收](experience-and-consolidation.md#配置和交互细化)。

## A2A 与 MCP 的分工

[两种协议的定位](https://a2a-protocol.org/latest/topics/a2a-and-mcp/)取决于协作对象。[MCP 规范](https://modelcontextprotocol.io/specification/2025-11-25)定义应用如何接入工具、资源与提示模板。该版也提供[实验性的 Tasks](https://modelcontextprotocol.io/specification/2025-11-25/basic/utilities/tasks)，可跟踪请求、稍后取回结果。

独立智能体之间可用 [A2A 1.0 规范第 4.1、4.4 节](https://a2a-protocol.org/v1.0.0/specification/)描述能力和工作进展。`AgentCard` 声明能力、接口和安全要求。对方可直接回复消息，也可返回可跟踪的 `Task`。已提交或执行中的任务可因等待输入或认证而中断，完成、失败、取消、拒绝是终态。

**标准 A2A 协议仅作 P2 参考。** 将来评估跨系统接入时，可对照产品能力档案与远端任务状态。当前方案沿用已授权的 Octo IM 群或子区，无需产品团队实现 A2A 服务。能力声明不授予访问权，远端完成也不能证明员工已收到答复。

## 三种方案的取舍

| 选择 | 单人简单问答 | 混合协作 | 失败恢复 | 结论 |
|---|---|---|---|---|
| 保持单独转询路径 | 上手快 | 补问、文件和对比要另写汇总 | 转询与主任务可能各发一次 | 只保留旧配置读取和通信适配 |
| 引进完整项目与工单平台 | 员工要理解项目和任务 | 跨天工作有优势 | 需维护另一套状态、权限、同步 | 当前不引入 |
| 沿用业问任务运行时，增加统一分工与结果核对 | 直接答可跳过计划生成 | 同一入口按需调用个人和专家团 | 分别记录成员回报、业务验收和渠道收件 | **推荐**。先在单产品与单成员场景证明同一入口能闭环 |

下一轮开发依据见[实施顺序](PLAN.md#产品子智能体修订与恢复顺序)。复查外部项目时先选择与本次问题相关的源码路径，对照较新版本和落地证据。任何演示、开关名称或单元测试都不能替代业问自身的真实渠道验收。
