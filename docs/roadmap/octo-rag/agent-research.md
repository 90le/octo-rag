# 六个项目怎样组织智能体协作

[配置与界面研究](#配置和操作体验) · [产品要求](PRD.md#72-多智能体协作) · [业问方案](experts-and-access.md#方案总览) · [产品子智能体](knowledge-relay.md#产品子智能体如何接任务) · [实施与验收](PLAN.md#产品子智能体修订与恢复顺序)

**第一轮研究，2026-12-15。** 研究问题是员工只找业问时，谁理解需求、谁处理子问题、谁判断做完、谁对员工交付。下文按公开文档和固定提交阅读源码，链接中的提交号用于复查，未安装这六套产品或做横向性能、准确率测试。OMP 在本次指 oh-my-pi，Orca 指 Stably 的开发工具。开源实现只证明该快照存在相应路径，不能证明商业版开通、具体部署可用或 Octo IM 已验收。

## 先看结论

团队管理参考 **Multica**，跨团队求助参考 **Orca**，任务状态和界面参考 **T3 Code**。单个智能体的分工、上下文与恢复分别参考 Codex、OMP、OpenCode。业问自己补上企业资料权限、知识时效、原题关联、跨群可见性和原件收件。

| 项目 | 长期保存什么 | 一次工作如何组织 | 最适合借鉴 | 直接照搬会发生什么 |
|---|---|---|---|---|
| Multica | 智能体、运行环境、编组、事项 | 先启动组长，按事情委派，结果唤醒负责人 | 负责人、成员职责、子目标和验收分离 | 要求员工先建项目、建事项，简单问答变重 |
| Orca | 具名 Bot、会话、工作区 | 询问、转交责任和状态通知有不同含义 | 跨主体提问、回复关联、人工接管 | 共享拥有者权限不符合企业群的逐人授权 |
| T3 Code | 父子线程、执行和事件 | 应用委派与底层模型服务原生委派并存 | 操作按能力显示、结果合并、重启对账 | 只观察到活动也展示可停止或已完成 |
| Codex | 可复用角色配置、线程 | 父级给分工，子线程并行，父级收集 | 角色配置、隔离和审批归属 | 原样复制完整会话会向产品群带入无关资料 |
| OMP | 专家定义、子会话和工作记录 | 批量子任务或持续协作，分开处理共同背景与独立任务 | 单项输入、后续纠偏和结果消费 | 依赖换行拆分，漏掉一句话里的多个业务目标 |
| OpenCode | 一份智能体配置、会话关系 | 新建子会话或接续旧会话，结果回到父会话 | 同一成员担任不同角色、可靠回报 | 仅凭会话号关联会忽略 IM 的用户和受众边界 |

## Multica 深读

### 为什么它最值得参考

**先分清四种责任。** 工作区隔离成员和资源，项目组织目标与资料，项目负责人表示归属。用于实际协作的编组叫 Squad，有自己的负责人和成员。指定项目负责人和派发工作是两个动作。业问只需要员工已有的工作区、主智能体和可选专家团，无需为每个群复制一套项目管理系统。见 [项目与负责人](https://github.com/multica-ai/multica/blob/9fd6afeb7b6666e88dd52cfc752f053fc34eb424/apps/docs/content/docs/projects.mdx#L45-L107)、[Squad 的组成与派发](https://github.com/multica-ai/multica/blob/9fd6afeb7b6666e88dd52cfc752f053fc34eb424/apps/docs/content/docs/squads.mdx#L9-L45)。

**把身份、运行环境、执行记录分开。** 模型调整、运行环境离线不应让成员丢失历史身份。Multica 将展示描述与执行指令分开，支持在工作区维护技能并按智能体挂接。编辑技能影响后续运行。业问还需单独区分用于选人的职责和能发到产品群的文字，不能把介绍中的指令直接交给模型执行。见 [智能体配置和生命周期](https://github.com/multica-ai/multica/blob/9fd6afeb7b6666e88dd52cfc752f053fc34eb424/apps/docs/content/docs/agents.mdx#L13-L100)、[技能挂接和生效时间](https://github.com/multica-ai/multica/blob/9fd6afeb7b6666e88dd52cfc752f053fc34eb424/apps/docs/content/docs/skills.mdx#L84-L111)。

### 指派之后发生什么

1. **只唤醒一位负责人。** 把可执行事项指派给 Squad，组长先获得本轮任务、成员名单、职责和协作说明。成员收到与角色相关的信息。评论点名和整项改派含义不同。见 [不同角色收到的材料](https://github.com/multica-ai/multica/blob/9fd6afeb7b6666e88dd52cfc752f053fc34eb424/apps/docs/content/docs/squads.mdx#L30-L60)。
2. **选择分工方式。** 默认成员回复后由组长继续决策。也可选择直接交接模式，失败、反复往返或找不到下一人时回到组长。业问首期由负责人协调求助，外部自由文本中的提及不能充当派发指令。见 [协作模式与回到负责人的条件](https://github.com/multica-ai/multica/blob/9fd6afeb7b6666e88dd52cfc752f053fc34eb424/apps/docs/content/docs/squads.mdx#L61-L113)。
3. **把等待交给系统。** 子事项完成事件通过规则和收据唤醒负责人。结束的子事项可能已取消，仍需判断原目标。业问可以在等待时释放执行槽，保留待核目标，不能让排队中的子成员等着被占用的唯一槽位。见 [父事项唤醒机制](https://github.com/multica-ai/multica/blob/9fd6afeb7b6666e88dd52cfc752f053fc34eb424/server/internal/service/issue_wakeup_system.go#L23-L249)。
4. **改派与重试要区分。** 排队中改派会再查状态并合并补充，已经领取的任务不沿用简单换人的逻辑。完成时用状态条件决定谁能推进后续动作。业问还要核对本轮任务版本和远端是否已经处理。见 [排队改派](https://github.com/multica-ai/multica/blob/9fd6afeb7b6666e88dd52cfc752f053fc34eb424/server/internal/service/task_reassign.go#L65-L313)、[执行终态处理](https://github.com/multica-ai/multica/blob/9fd6afeb7b6666e88dd52cfc752f053fc34eb424/server/internal/service/task.go#L5220-L5261)。
5. **把结果交给有权使用者。** 管理智能体与触发调用分别判断，转派会考虑最初发起人。描述中的输入附件与结果附件分开显示。业问必须再核验知识库、原件版本与最终群受众。见 [调用检查](https://github.com/multica-ai/multica/blob/9fd6afeb7b6666e88dd52cfc752f053fc34eb424/server/internal/handler/agent_access.go#L16-L152)、[附件与子事项](https://github.com/multica-ai/multica/blob/9fd6afeb7b6666e88dd52cfc752f053fc34eb424/apps/docs/content/docs/issues.mdx#L132-L154)。

**明确差异。** Multica 的常规 IM 对话和创建事项有各自入口。业问的目标是员工自然提问即可完成委派，聊天里只看到一个原题、一张更新的卡和一份答复。无需模仿工单界面或依赖用户输入创建任务的命令。见 [渠道交互](https://github.com/multica-ai/multica/blob/9fd6afeb7b6666e88dd52cfc752f053fc34eb424/apps/docs/content/docs/channels.mdx#L28-L85)。

## Orca 如何跨主体合作

- **区分求助、转交和通知。** 常驻 Bot 和具体干活的 Worker 有不同职责。询问对方并保留当前负责人、移交责任、发送状态通知各有语义。业问默认只委托子目标。产品 Bot 可以自己查资料或调用业务工具，员工原题始终归入口。进度消息无需再回复。见 [官方说明](https://orca.dev/docs/bots) 和 [消息用途检查](https://github.com/stablyai/orca/blob/ad85c5376c1e9792504544b1e7aa8464587570b6/src/main/bots/bot-request-policy.ts#L70-L133)。
- **请求与答复分开对账。** 远端按目标会话与请求编号提问，明确失败与结果未知各自处理。接收时核对来源及答复类型，不能拿提示当答案。Octo 上不能假定所有产品 Bot 都返回请求编号。没有唯一关联时需保留未知状态。见 [发送](https://github.com/stablyai/orca/blob/ad85c5376c1e9792504544b1e7aa8464587570b6/src/main/bots/bot-group-remote.ts#L169-L237)、[回读与关联](https://github.com/stablyai/orca/blob/ad85c5376c1e9792504544b1e7aa8464587570b6/src/main/bots/bot-group-remote-answers.ts#L66-L174)。
- **先结算执行，再判断事情是否结束。** 报告匹配执行批次，关闭前再查未完子任务和补充。人工答复要能定位所答的问题。业问的“停止等候”和“对方已停止办理”需要不同证据。见 [执行报告](https://github.com/stablyai/orca/blob/ad85c5376c1e9792504544b1e7aa8464587570b6/src/main/runtime/orchestration/db/dispatch-context/worker-report-settlement.ts#L66-L153)、[未决事项检查](https://github.com/stablyai/orca/blob/ad85c5376c1e9792504544b1e7aa8464587570b6/src/main/runtime/rpc/methods/orchestration/messaging/bot-handoff-end.ts#L43-L88)、[人工回复](https://github.com/stablyai/orca/blob/ad85c5376c1e9792504544b1e7aa8464587570b6/src/main/bots/bot-items-owner.ts#L45-L110)。

## T3 Code 如何呈现不同执行方

**同一界面可能有两种控制能力。** T3 管理的委派子线程可交互，底层服务自行创建的子智能体在 T3 界面主要用于查看。应用可以处理跨提供方的委派，角色写入任务说明，权限模式另行校验。可选隔离工作目录，等待结束时任务仍可能运行。见 [子智能体界面](https://github.com/pingdotgg/t3code/blob/b73163302f54f0b9182704918f68719e16addeb5/docs/user/subagents.md#L5-L21)、[委派约定](https://github.com/pingdotgg/t3code/blob/b73163302f54f0b9182704918f68719e16addeb5/packages/contracts/src/orchestratorMcp.ts#L162-L224)、[执行权限](https://github.com/pingdotgg/t3code/blob/b73163302f54f0b9182704918f68719e16addeb5/apps/server/src/mcp/delegatedTaskModes.ts#L34-L156)。

**父任务被唤醒与最终投递各有回执。** 多个结果可合并进父任务待处理通知，恢复时检查未读补充和未完成投递。业问可以据此合并高频进度，但文件仍逐件对账。见 [结果合并](https://github.com/pingdotgg/t3code/blob/b73163302f54f0b9182704918f68719e16addeb5/apps/server/src/orchestration-v2/Orchestrator.ts#L16905-L17068) 和 [恢复检查](https://github.com/pingdotgg/t3code/blob/b73163302f54f0b9182704918f68719e16addeb5/apps/server/src/orchestration-v2/Orchestrator.ts#L19574-L19684)。

**不要把提案记成已交付功能。** 固定成员与共享验收见[社区讨论 #21256](https://github.com/pingdotgg/t3code/discussions/21256)。本次核对到的 [Labs 工作流](https://github.com/pingdotgg/t3code/blob/b73163302f54f0b9182704918f68719e16addeb5/docs/user/workflows.md#L58-L91)另有审批和恢复能力。它们不能作为 T3 已提供同样常驻专家团的证据。

## 三个项目对单个智能体的启发

| 机制 | 核实的实现 | 业问取舍 |
|---|---|---|
| Codex 的角色与环境 | 本地自定义角色可选模型和指令。审批和沙箱沿用父级的实际设置。源码中 V2 可选择是否带入历史，有派发、继续任务、等待和中断等独立动作。见[官方说明](https://developers.openai.com/codex/subagents/)、[角色配置](https://github.com/openai/codex/blob/8c0af20cc066e44b6848e69ea228fedc28db984c/codex-rs/core/src/agent/role.rs#L48-L127)、[历史处理](https://github.com/openai/codex/blob/8c0af20cc066e44b6848e69ea228fedc28db984c/codex-rs/core/src/tools/handlers/multi_agents_v2/spawn.rs#L215-L256)、[动作列表](https://github.com/openai/codex/blob/8c0af20cc066e44b6848e69ea228fedc28db984c/codex-rs/core/src/tools/handlers/multi_agents_v2.rs#L34-L53) | 委派前写清问题、输入与成功标准。任务指令不授权。内部按需取材料，跨产品只给能说明问题的事实 |
| Codex 的结果回传 | 创建过程保留临时子线程的清理责任。终态通知包含版本分支，不能假设所有版本都以同一方式发给父级。见 [创建保护](https://github.com/openai/codex/blob/8c0af20cc066e44b6848e69ea228fedc28db984c/codex-rs/core/src/agent/control/spawn_guard.rs#L31-L94)、[终态处理](https://github.com/openai/codex/blob/8c0af20cc066e44b6848e69ea228fedc28db984c/codex-rs/core/src/agent/control/completion.rs#L29-L143) | 创建中断可恢复，父任务按执行编号接收结果。任何成员结束都要回到目标核对 |
| OMP 的临时分工 | 普通任务可批量共享背景、分别给任务。独立拆分判定器按行或列表取项，判断共享信息、工作和收尾，合并有依赖的事项。见 [子任务](https://github.com/can1357/oh-my-pi/blob/0ba1ad185a1dc7a8950b5afb99832c53c71d184b/site/src/routes/docs/pages/subagents.mdx#L8-L40)、[自动拆分](https://github.com/can1357/oh-my-pi/blob/0ba1ad185a1dc7a8950b5afb99832c53c71d184b/packages/coding-agent/src/auto-parallel/planner.ts#L60-L188) | 中文一句话也要识别多个对象。“分别调查甲乙并给建议”有两项独立取证，建议由入口结合结果再写 |
| OMP 的持续协作 | Vibe 模式支持继续使用工作者，运行中纠偏和空闲后继续采用不同路径，按本轮作业等待。见 [协作模式](https://github.com/can1357/oh-my-pi/blob/0ba1ad185a1dc7a8950b5afb99832c53c71d184b/docs/vibe-mode.md#L22-L65)、[工作轮次](https://github.com/can1357/oh-my-pi/blob/0ba1ad185a1dc7a8950b5afb99832c53c71d184b/packages/coding-agent/src/vibe/runtime.ts#L910-L1074)、[任务观察](https://github.com/can1357/oh-my-pi/blob/0ba1ad185a1dc7a8950b5afb99832c53c71d184b/docs/agent-hub.md#L24-L82) | 可续问同一成员，不复用旧任务身份。强制模式要检查实际工作，不能只提示模型尽量并行 |
| OpenCode 的双重角色 | 同一智能体可用作主智能体、成员或两者。新建子会话传入具体任务，续派校验父会话。见[角色文档](https://opencode.ai/docs/agents/#modes)、[委派与接续](https://github.com/anomalyco/opencode/blob/dc4ba4223f5798f938e705fb236d14caf71a4e5f/packages/core/src/tool/plugin/subagent.ts#L34-L258)、[深度检查](https://github.com/anomalyco/opencode/blob/dc4ba4223f5798f938e705fb236d14caf71a4e5f/packages/core/src/session/subagent-depth.ts#L7-L22) | 一份档案按任务选择角色。业问还要校验入口、组织团队和接受委派三项资格，分别处理 |
| OpenCode 的终态与界面 | 子执行先保存报告再通知父会话，桌面时间线保留入口，详情呈现执行过程。见 [回报](https://github.com/anomalyco/opencode/blob/dc4ba4223f5798f938e705fb236d14caf71a4e5f/packages/core/src/session/execution/subagent-report.ts#L90-L229)、[桌面卡片](https://github.com/anomalyco/opencode/blob/dc4ba4223f5798f938e705fb236d14caf71a4e5f/packages/desktop/crates/session-view/src/subagent_card.rs#L1-L53)、[任务控制](https://github.com/anomalyco/opencode/blob/dc4ba4223f5798f938e705fb236d14caf71a4e5f/packages/tui/src/routes/session/composer/subagents-tab.tsx#L123-L201) | 用户看业务进度，有权人员展开诊断。面板隐藏成员不构成服务端权限控制 |

## 配置和操作体验

2026-12-16 按第一轮的六个提交复核前端组件。Multica、Orca 和 T3 Code 重点看表单、权限和恢复。Codex、OpenCode、OMP 取自终端界面，只借鉴信息优先级和动作归属。下表左列为可复查的源码行为，右列是业问的设计选择。未安装运行第三方应用，未将这些页面作为业问的视觉稿。

| 参考项目与交互证据 | 在业问什么地方采用 |
|---|---|
| Multica 在创建后继续处理入队，重名定位名称，入队失败可单独提示。普通编辑和授权使用不同提交方式。见 [创建与局部失败](https://github.com/multica-ai/multica/blob/9fd6afeb7b6666e88dd52cfc752f053fc34eb424/packages/views/agents/create/use-create-agent-submit.ts#L26-L140)、[保存资料](https://github.com/multica-ai/multica/blob/9fd6afeb7b6666e88dd52cfc752f053fc34eb424/packages/views/agents/components/agent-detail-inspector.tsx#L128-L150)、[权限编辑](https://github.com/multica-ai/multica/blob/9fd6afeb7b6666e88dd52cfc752f053fc34eb424/packages/views/agents/components/inspector/access-picker.tsx#L352-L385) | 资料沿用原表单的保存按钮。明确哪些只保留在表单、哪些已独立保存。已建对象的后续操作失败时只补该步 |
| Multica 将未绑定、无权查看、运行环境离线、加载失败、不支持等状态分开。见 [技能状态](https://github.com/multica-ai/multica/blob/9fd6afeb7b6666e88dd52cfc752f053fc34eb424/packages/views/agents/components/tabs/skills-tab.tsx#L261-L343) | 技能中心和智能体编辑器都显示同一绑定及限制原因。未知不能覆写为空，不能让用户为看列表先进入沙箱 |
| Multica 切换负责人时消除重复选择。管理员可切换查看各成员简报。见 [组队操作](https://github.com/multica-ai/multica/blob/9fd6afeb7b6666e88dd52cfc752f053fc34eb424/packages/views/modals/create-squad.tsx#L77-L141)、[成员简报](https://github.com/multica-ai/multica/blob/9fd6afeb7b6666e88dd52cfc752f053fc34eb424/packages/views/squads/components/squad-handoff-sections.tsx#L149-L198) | 原团队弹窗只留一个负责人选择。按成员预览本轮分工和必要材料，外部成员显示拟发正文。业问允许负责人留空 |
| Orca 创建失败定位问题，选人时可检索并说明不可选原因，保存包含版本信息。见 [创建校验](https://github.com/stablyai/orca/blob/ad85c5376c1e9792504544b1e7aa8464587570b6/src/renderer/src/components/bots/NewBotDialog.tsx#L196-L266)、[成员搜索](https://github.com/stablyai/orca/blob/ad85c5376c1e9792504544b1e7aa8464587570b6/src/renderer/src/components/bots/BotGroupMembersDialog.tsx#L57-L174) | 来源、成员用业务名称选择。冲突时保留当前输入并核对版本。已失效的负责人需要重新选择，不能悄悄替换 |
| Orca 保留刷新失败前的待办并提示已过期，支持按范围停止并标注未确认项。见 [待办与断连](https://github.com/stablyai/orca/blob/ad85c5376c1e9792504544b1e7aa8464587570b6/src/renderer/src/components/bots/BotGroupItemsPanel.tsx#L322-L374)、[停止范围](https://github.com/stablyai/orca/blob/ad85c5376c1e9792504544b1e7aa8464587570b6/src/renderer/src/components/bots/BotGroupChat.tsx#L179-L216) | 在仍有查看权时保留只读旧状态。停止当前分支、停止整项、停止等待远端分别说明后果。权限失效立即收起受限内容 |
| T3 Code 检查选定环境能否用某个模型，另行设置子任务打开方式和展开偏好。见 [模型与环境](https://github.com/pingdotgg/t3code/blob/b73163302f54f0b9182704918f68719e16addeb5/apps/web/src/components/settings/useScopedModelAvailability.ts#L29-L78)、[打开位置](https://github.com/pingdotgg/t3code/blob/b73163302f54f0b9182704918f68719e16addeb5/apps/web/src/components/settings/SettingsPanels.tsx#L1468-L1517)、[自动展开偏好](https://github.com/pingdotgg/t3code/blob/b73163302f54f0b9182704918f68719e16addeb5/apps/web/src/components/settings/SettingsPanels.tsx#L1884-L1909) | 显示当前入口下模型不可用的原因。个人展开详情的偏好不写回共享协作策略。首期复用已有时间线，不增设布局开关 |
| T3 Code 区分审批、待输入和运行状态。审批关联具体请求，恢复和普通发送互斥。见 [子任务状态](https://github.com/pingdotgg/t3code/blob/b73163302f54f0b9182704918f68719e16addeb5/apps/web/src/components/chat/ThreadSubagentsPanel.tsx#L456-L516)、[审批归属](https://github.com/pingdotgg/t3code/blob/b73163302f54f0b9182704918f68719e16addeb5/apps/web/src/components/chat/ChildThreadApprovals.tsx#L21-L90)、[恢复与发送](https://github.com/pingdotgg/t3code/blob/b73163302f54f0b9182704918f68719e16addeb5/apps/web/src/components/chat/useComposerResume.ts#L89-L147) | 待处理动作优先展示，标明请求来自哪个成员。恢复中防重复提交，未知回执先核对，不能靠前端按钮禁用保证幂等 |
| Codex 在有限空间列出需要审批的来源，可进入对应线程。见 [待审批摘要](https://github.com/openai/codex/blob/8c0af20cc066e44b6848e69ea228fedc28db984c/codex-rs/tui/src/bottom_pane/pending_thread_approvals.rs#L40-L69)、[查看来源](https://github.com/openai/codex/blob/8c0af20cc066e44b6848e69ea228fedc28db984c/codex-rs/tui/src/bottom_pane/approval_overlay.rs#L571-L603) | 在原协作摘要显示待办总数和最先需要处理的一项。用户能回到对应成员和原问题，不必逐个展开寻找 |
| OpenCode 选择器展示描述与当前选项，活跃列表支持筛选、跳转和中断。见 [成员选择器](https://github.com/anomalyco/opencode/blob/dc4ba4223f5798f938e705fb236d14caf71a4e5f/packages/tui/src/component/dialog-agent.tsx#L6-L33)、[筛选与定位](https://github.com/anomalyco/opencode/blob/dc4ba4223f5798f938e705fb236d14caf71a4e5f/packages/tui/src/routes/session/composer/subagents-tab.tsx#L128-L199) | 选择智能体时同时看职责和来源。同名按维护方或产品区分。查看详情返回时保留原题、筛选和滚动位置 |
| OMP 分开处理任务摘要、当前活动、状态和父子层级。见 [任务与活动](https://github.com/can1357/oh-my-pi/blob/0ba1ad185a1dc7a8950b5afb99832c53c71d184b/packages/coding-agent/src/ui/overlays/pickers/agent-hub-model.ts#L20-L82)、[时长与树形结构](https://github.com/can1357/oh-my-pi/blob/0ba1ad185a1dc7a8950b5afb99832c53c71d184b/packages/coding-agent/src/ui/overlays/pickers/agent-hub-model.ts#L154-L260) | 先说明成员负责什么，再说目前做到哪一步。详情显示依赖关系，群内省略工具参数、成本和内部工作记录 |

[转到业问局部设计与交互验收](experience-and-consolidation.md#配置和交互细化)。

## 三种方案的取舍

| 选择 | 单人简单问答 | 混合协作 | 失败恢复 | 结论 |
|---|---|---|---|---|
| 保持单独转询路径 | 上手快 | 补问、文件和对比要另写汇总 | 转询与主任务可能各发一次 | 只保留旧配置读取和通信适配 |
| 引进完整项目与工单平台 | 员工要理解项目和任务 | 跨天工作有优势 | 需维护另一套状态、权限、同步 | 当前不引入 |
| 沿用业问任务运行时，增加统一分工与结果核对 | 直接答可跳过计划生成 | 同一入口按需调用个人和专家团 | 分别记录成员回报、业务验收和渠道收件 | **推荐**。先在单产品与单成员场景证明同一入口能闭环 |

下一轮开发依据见[实施顺序](PLAN.md#产品子智能体修订与恢复顺序)。复查外部项目时先选择与本次问题相关的源码路径，对照较新版本和落地证据。任何演示、开关名称或单元测试都不能替代业问自身的真实渠道验收。
