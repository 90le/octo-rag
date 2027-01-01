# 业问 Octo 的原生 IM 渠道

**协作目标。** Octo 负责在授权来源与外部成员之间传递任务、结果和回执。第三方自行管理工具，业问不要求第三方只读。结果未知不重发，不以进度卡代替最终答复。

**主线与目标的差异。** 新委派按[协作与转询](../../../docs/product/architecture/collaboration-and-relay.md)开放自然任务和原文收答。旧版只读用途、连续片段与答偏规则不能接管新请求。历史兼容代码只解释旧状态，不作为接入规范。

秒针的业问 Octo 通过本模块接入 Octo 即时通信平台。消息由平台传入，问答由业问内置 Agent 和知识服务处理，无需运行 OpenClaw。参考[配置指南](../../../docs/product/configuration.md)、[能力清单](CAPABILITIES.md)和 [IM 沙箱](../../../docs/product/im-sandbox.md)。

开发、排障或更新插件时，从[官方仓库与更新流程](#官方仓库与更新流程)开始。

## 配置与身份

1. 在原生 IM 页面选择 Agent，创建 Bot 连接并核验平台身份。新连接默认停用。启用或轮换凭据后要等待 WebSocket 建立，同一个 Bot 只保留一个有效接收端。
2. 为私聊配置允许的 UID 和知识库。群和子区必须先核验区域，再分别配置查询绑定与维护授权。未授权的查询不会回退到全部知识库。会话按渠道、区域和用户隔离。
3. 按实际用途选择工具。`GROUP.md`、`THREAD.md` 和[渠道内置技能](plugin-skills/)只提供上下文和使用说明。消息、引用、模型参数和文件内容均不能扩大权限或指定其他接收者。

## 附件下载诊断

先对照原题、平台回执和客户端收到的文件。用户已经收件而机器人读取失败时，优先复查原件，禁止自动重发。

默认使用系统解析。若固定附件域名 `cdn.deepminer.com.cn` 在应用环境中解析为保留地址，出站校验会拒绝连接。管理员可在独立测试进程配置 `OCTO_RAG_IM_CDN_IP`，只填写一个当前有效的公网 IPv4 或 IPv6 地址。应由两个受信解析源交叉核对，并验证原域名的 HTTPS 证书。不要填入 URL、端口、私网或合成地址。不要将临时地址提交仓库。

该选项仅用于原生渠道附件的 HTTPS 下载，不改变上传、Bot API、其他渠道或系统解析。仍检查域名准入，拒绝跳转，单件上限 20 MiB。配置异常时停止下载，不改走其他地址。CDN 地址会轮换，变更后重新核验，系统解析恢复正常时清空该选项。使用 Compose 时在下一次获准重建应用时生效。

## 处理流程

普通群或子区问题在默认 1.2 秒（可配置）内结束时不建进度卡。超过该时间后按渠道能力决定是否创建，关联原提问并更新同一张卡；若遇到非官方/HTML WAF 403 拦截或 `compact` 卡片 400 校验拒绝，则按 `compact -> display -> typing` 弹性降级，官方 JSON `err.shared.*` / `err.server.*` 403 始终 fail-closed。团队任务保留即时进度和停止操作。回执待确认时不显示完成，恢复后核对原卡。

| 环节 | 代码与约束 |
| --- | --- |
| 收件 | [适配器](adapter.go)使用 Wukong v4 WebSocket（[协议层](wire/)）。消息先记入[收件账本](inbox.go)，再入队。未由平台投递的离线消息不在本地账本覆盖范围内。User Bot 启动时异步尽力调用 [指令菜单发布](commands_menu.go)（`/v1/bot/setCommands`，App Bot 跳过）；斜杠解析自动放行 `/usr/local/bin/foo`、`/etc/hosts` 等 POSIX 路径。显式开启 `allow_voice_transcription`（默认关闭）后由 [语音封装](voice.go)转写直发或引用语音，转写结果永不触发管理或斜杠指令；显式配置 `send_mode=steer`（默认 `queue`）时仅在纯生成阶段安全融合同发送者纯文本补充（最多 4 次），其余情况回退 FIFO 排队 |
| 复核 | [渠道策略](../octo_channel_policy.go)保留收件时的 Bot 身份快照。[执行范围](../execution_scope.go)限制本轮知识库与工具。入队后、调用业务工具和发送前都需再次核验相应权限 |
| 检索 | 复用知识库、文档、Wiki 与授权来源的只读工具。资料目录不能用作执行工作区。只有区域和 Agent 都允许时才启用公开网页搜索和读取 |
| 回复 | 全部 6 个文本出站入口收敛至[统一出站引擎](outbound_engine.go)（协同纯函数子包 [format/](format/) 与传输/缓存子包 [client/](client/)），按原会话投递并使用平台 UID 和引用。长文本统一按单段目标 1,800 字符且整包 JSON 不超 9 KiB 自动分段（保留 Markdown 代码块围栏、表格表头与联系人实体），每段均引用原提问且群聊仅首段 `@` 提问人；超过 5 段且当前作用域开启 `allow_file_delivery` 且未禁发文件时，先上传发送完整 `.md` 附件（不支持时自动打 `.zip`）再发导读文本（网页桥接在启用数据库时同样走持久化 `octo_file_deliveries` 防重账本并使用确定性 UUIDv5 `client_msg_no`），上传前失败或未开权限则无缝退回全量分段文本。授权撤销后停止后续发送，重试按持久化分段进度续发，不重跑模型或业务写入。投递结果不确定时禁止自动重发 |
| 进度 | [进度卡](progress.go)经零 I/O [渲染器](format/progress_card.go)输出原生 Compact AdaptiveCard 1.5（要求平台启用 `octo/v1` AdaptiveCard 1.5，支持 `Action.ToggleVisibility` 折叠/展开与 16 KiB 自动降级裁剪），配合[WAF 弹性降级](waf.go)处理非官方/HTML 403 与 `compact` 400，并对长时帧做 SHA-256 语义指纹去重。[协作进度](team_progress.go)在统一「智能体分工」分区更新成员状态，停止任务统一使用 `/stop` 或任务指令。公共卡只展示固定标签和安全统计计数，卡片不可用或失败时保留普通文本回答 |
| 富媒与检索 | [富媒体编排](rich_media.go)提供 `type: 14`（9 KiB JSON 预算）组合与原生 `type: 2` 内联图片（超限或不支持自动回退 `type: 8`），并支持多图引用与 4 协程有界并发下载。[消息检索](search.go)封装服务端范围绑定的只读消息/文件/媒体检索与目标解析，严格复核当前会话权限 |
| 变更确认 | [确认卡](card_confirm.go)只处理服务端已保存且可完整展示的知识变更预览。无法显示交互卡时使用原始文本确认指令。确认与取消必须由原发起人在原会话执行，重新校验操作编号、当前权限、版本和有效期 |
| 子包分层 | 纯函数子包 [format/](format/) 零 `net/http` / DB / `internal/im` 依赖；传输与缓存子包 [client/](client/) 零 DB / `internal/im` 依赖；协议子包 [wire/](wire/) 零 DB / `internal/im` 依赖，由 [分层与无环守卫测试](layer_guard_test.go)自动拦截违规依赖与循环导入 |

## 在群里使用协作

主智能体调用 `delegate_agent` 查询时，`members` 仅显示内部任务。咨询外部成员时，从本轮 `external_members` 按名称、别名和职责选择，原样使用 `ref`，不填 `agent_id`。缺少目标时先核对入口和提问区域，禁止猜测引用或改投其他成员。

需要核对原始资料时，可以在提问中说明“请附上本轮助手的完整原文”。主智能体通过 `read_original` 按来源逐页读取，使用 `include_original` 选择随终稿附上的正文。服务端在读取和交付时复核原来的会话与权限。两种动作均不向对方再次提问，也不授予文件读取或办理权限。

服务重启后，原会话和权限仍有效、已保存等待位置的纯文字协作可接续。接管不会新开会话、重建沙箱或补发原问题。带附件、带引用、正在审批或执行结果不明的任务要另行核实。产品助手已收到问题时，入口只核对已保存的请求和回复，不能由进度卡推断远端任务已撤销。

外部转询链路内置单轮次鉴权缓存（零跨轮次缓存，外部写操作前强制实时复核）、纯读接口（`GET` 与 `/v1/bot/messages/sync`）抖动退避重试、写入不确定时的只读对账（`GET /threads` 与 `octo_relay_claims`）以及基于 WebSocket 的轻量唤醒（只触发核验后的 `SyncReplies`，不信任推送载荷）。无硬截止的 `unknown` 槽位按 `max(WaitSeconds, 600s)` 自动回收；健康度按单轮次去重并在异常退出时即时释放半开租约。

入口须允许接待。关闭带队后仍可直接回答，不能由提问切换回协作。已发布团队的成员还须具备原账号、发起人和群或子区的委派授权。当团队明确指定成员的纯指令技能时，系统复核该成员的版本授权。指令只能在对应子任务中读取，脚本、父级容器和外发能力不随之开放。

在已授权的群或子区中，使用客户端的原生 @ 选择机器人，再发送「请分别从客户反馈、产品数据、竞品研究和产品策略四方面调研，汇总优化建议」。单独引用旧回复不会触发群任务。私聊无需 @。管理员可调整协作模式、并发上限、超时和展示范围，详见[配置指南](../../../docs/product/configuration.md)。

同一任务使用一张进度卡。收起时显示当前状态与已核实数量，展开可看分工和任务指令。子任务成功、超时、接管和停止分别统计，子任务全部结束后仍须等待主智能体处理。主任务开始输出答复后才提示汇总。等待审批时查看独立确认卡。具体发现、建议与获准的附件由原会话可靠投递。

下面的 `012345abcdef` 代表进度卡上的任务号。群内每次发指令都要重新 @ 机器人。

| 操作 | 在原会话发送 |
| --- | --- |
| 列出本人在原会话的本机排队任务和已登记的在途问答、协作 | `/tasks` |
| 查看成员状态与工具摘要 | `查看详情 012345abcdef` 或 `/status 012345abcdef` |
| 暂停、恢复或安全重试一个子任务 | 从最新详情复制整条 `/pause`、`/resume` 或 `/retry` 指令，包括任务号与操作码 |
| 查看原件、取回一件或整批 | `/files`、`/send 2`、`/send all`。发送时须引用本人原提问 |
| 口语取回与补发 | 「请把刚才那三份中的第二份发来」「只重发失败件」「把未收的都发」。最后一句包含尚未尝试的原件。多个批次无法区分时请引用原提问，参见[原件重发](../../../docs/product/im-sandbox.md#原件重发) |
| 补充任务要求 | `补充指令 012345abcdef 请区分本季度和上季度` |
| 修改尚在执行的协作目标 | 引用自己原来的提问或活动进度卡，回复「只要第一项，不发文件」「去掉第二项」或「先别发附件」。群内仍须原生 @ 机器人 |
| 停止当前任务 | `停止任务 012345abcdef` |
| 对已送达的结果追问 | `继续追问 012345abcdef 哪些结论有多份报告支持？` |

仅发起人可以修改目标。系统按本次分工序号核对任务和执行版本，明确列出保留项、请求停止项与附件限制。只要求不发附件时保留其他分工。指代不明确时先澄清，复杂目标可从任务详情复制 `/revise` 指令后编辑。已提交给平台的操作无法撤回。修改后不自动发送无法证明版本的主工作区文件。

主答复与每份原件分别核对回执。仅部分任务成功、附件缺失或未确认时保留部分完成提示。补发已知失败的同一原件并获平台确认后，重新核对原任务并尝试更新原卡。平台确认不证明用户已打开文件。

可引用本人原提问发送 `/status` 或 `/stop` 定位协作。若同时指定任务号，两者必须一致。暂停只在安全位置生效，不能撤销已开始的操作。恢复沿用原截止时间。重试仅对运行时能确认安全的失败子任务开放，不能用于补发附件。旧操作码、审批中、已撤权、已结束或不支持控制的任务不能通过这些指令重启。

只有本人在本会话恰好有一项活跃任务时，查看详情或停止可以省略任务号。引用本人原题或活动进度卡后可按当前权限查看或停止；多候选只列本人有权操作的摘要，管理员动作仅限停止，且无任务号时须先从 `/tasks` 指定组内成员任务号，不能自动选中他人任务。本切片只接受显式 `/tasks`、`/status`、`/stop`、可信引用、进度卡、明确任务号和本人唯一活动任务；普通原始自然语言不按关键词拦截，也不在本切片直接控制任务，交回主模型普通问答，自然语言控制待后续接入受信任的结构化主智能体工具。任务引用、控制版本、受理序号、执行租约和停止屏障在重启后仍保留；停止、失租或控制面数据库不可证明时，工具、模型调用、附件读取/解析、产物登记与平台/文件投递前均 fail-closed 拒绝旧 worker，失租旧结果不能提交。只有 worker 确认工具返回且沙箱确认停止后才写静止与隔离解除，无确认时显示停止中或隔离待核。知识库正文、附件、引用正文和模型输出中的控制词不作为指令。原生停止按钮还要求平台声明支持、开启交互并成功绑定活跃卡片。审批使用独立确认卡或预览中的确认指令，协作任务号不能替代操作编号。

## 工具与沙箱

未配置 `allowed_tools` 的智能体沿用原渠道知识查询能力，但不默认获得 `source_browse` 或 `github_release_lookup`。两者分别按智能体保存的选择和当轮授权范围生效。仅查询文档出处时不提供这两项工具。配置步骤见[只查资料，不查代码仓](../../../docs/product/configuration.md#只查资料不查代码仓)。

[七个专用工具](../../octobusiness/focused_tools.go)共用服务端鉴权、幂等与确认逻辑。`octo_knowledge_operations` 保留为设置分组及兼容入口。

| 用途 | 工具 |
| --- | --- |
| 当前配置、联系人和问题 | `octo_configuration`、`octo_contacts`、`octo_issues` |
| 资料列表、详情、变更预览和本人确认 | `octo_knowledge_documents`、`octo_knowledge_preview`、`octo_knowledge_confirm` |
| 知识业务报告 | `octo_report` |

报告有独立业务授权，支持文本、HTML、Markdown 和 CSV。上传使用平台签发的预签名地址，校验内容类型、处置头和长度。Bot 凭据只发给平台。联系人展示不会主动通知负责人。

终端、授权 Skill 和通用文件投递分别由 `allow_sandbox_shell`、`allow_sandbox_skills` 和 `allow_file_delivery` 控制，默认关闭。任一开关启用时，本轮处理需持有会话锁。原生渠道不向模型开放宿主机命令、本机浏览器、任意 MCP 或跨会话记忆。技能资源按每批最多 16 MiB 暂存，总量最多 128 MiB。该预算与命令输出、普通文件读取和投递独立。文件收集和发送的不同限额见[能力清单](CAPABILITIES.md)。

原生 v2 IM 会话获得项目授权后，首次进入项目轮次自动绑定项目，工作文件直接保存在 `/workspace/` 下，可跨轮使用。默认本地存储和本租户已启用的命名 `local` 后端均须有可访问的存储根目录。即使共用目录，项目恢复、提交、旧版重发和暂存清理也按后端隔离。对象存储、已停用或跨租户的后端，以及根目录尚未初始化或不可访问的本地存储，均不授予自动项目能力，普通问答照常进行。已有项目无法核实存储时拒绝打开。只有带原生创建标记的新映射才会自动建项目。历史映射保留已核验的项目绑定。明确要求只在沙箱操作、不保存或不要持久化时，本轮不恢复、不提交项目。

文件按需恢复。仅用 `read_file`、`list_sandbox_files`、`write_sandbox_file` 和 `edit_sandbox_file` 操作项目文件不启动 Docker。首次需要容器执行 Shell 或 Skill 时，才把基版与本轮暂存文件恢复到容器。普通项目直接使用 `/workspace/notes.md` 等路径。后端在一个发布周期内静默兼容历史会话和技能使用的 `/workspace/project/` 前缀。已有保留前缀文件的旧项目仍使用独立的 `/workspace/project/`，Shell 和 Skill 也须把工作文件放在那里。只有内容发生变化才提交新修订。`/workspace` 和 `/tmp` 的 tmpfs 分别为 512 MiB 和 256 MiB。`/workspace/tmp/` 与 `/tmp/` 只存临时文件，不计入项目快照。

用户明确要求发送时，主智能体可调用 `deliver_artifact(workspace_path="/workspace/notes.md")`。发送历史文件须先用 `list_sandbox_files(path="/workspace/notes.md", include_versions=true)` 查询并指定准确的 `workspace_revision`。仅保存、查看或在会话中总结不会授权外发。旧技能仍可把成品写到 `/workspace/output/`，已选成品按文件名归档。通用 PPT 请求支持离线 `.html` 或 `.htm` 演示稿，显式投递与项目自动收集均尊重指定的 PPTX 或 PDF 格式。工作区遵循持久化策略，单文件最多 100 MiB、活动项目合计最多 384 MiB，模型直读最多 8 MiB。IM 附件单个最多 20 MiB、每轮共用 40 MiB。超过 20 MiB 的可归档文件不占用附件额度，确认保存后可登录网页版会话工作区下载。提交或基版核验通过后，系统才登记附件并按原会话投递，逐件记录回执。

Shell 权限和 Skill 暂存标记均不授予项目能力。禁止发附件、私密原件回复、保存不发时均不自动外发报告或成品。协作目标禁止文件时不登记或发送，计划修订后不投递共享沙箱文件。首轮仅保存成品且无项目基版时，可回复「重发文件」或用口语取回。列出及发送前均复核身份、原轮次记录和来源权限。

固定助手逐组件拒绝符号链接、硬链接和跨区路径。恢复只新建，编辑和追加核对原摘要后替换。收尾先封闭写入并等待在途操作结束，核对冻结的原容器、文件摘要和来源权限，提交后再停止容器。恢复或提交失败保留上次成功的修订。

Web Docker 会话可以在同一绑定容器内跨轮继续编辑。共用机器时使用该会话自己的项目目录。容器过期、删除或重建后，Web 不会从 IM 项目账本恢复工作副本，重要成品请及时下载。

## 验证与兼容

从仓库根目录运行以下聚焦测试。竞态检测需要具备 CGO 和兼容编译器的环境。

```bash
go test -race ./internal/im/octo/... -count=1
go test -race ./internal/im -run 'TestOctoExecution|TestScopedAgent|TestIMMoreThanFiveFiles' -count=1
go test ./internal/octointegration ./internal/octobusiness -count=1
go test ./internal/router -run 'TestOcto' -count=1
```

真实验收需单独获得授权，分别核对私聊、群和子区的身份、检索引用、维护确认、报告与投递。协作还需在真实客户端检查原卡更新、无卡回退、停止及断线后的终态。启用状态或模拟测试不能证明平台已交付。记录见[发布记录](../../../docs/ops/releases.md)和[验收台账](../../../docs/ops/acceptance.md)。

Octo 专属表与字段从 [PostgreSQL 000119](../../../migrations/versioned/000119_octo_scopes.up.sql) 和 [SQLite 000037](../../../migrations/sqlite/000037_octo_scopes.up.sql) 起扩展。升级前核对两套迁移与恢复材料，按[回滚流程](../../../docs/ops/rollback.md)处理。

## 官方仓库与更新流程

[Mininglamp-OSS 仓库目录](https://github.com/orgs/Mininglamp-OSS/repositories)用于发现变化。先查[本项目能力清单](CAPABILITIES.md)，再按问题选择证据。公开源码说明特定版本的行为，部署版本、Bot 类型和授权范围仍须分别核实。

| 需要确认什么 | 官方入口 | 业问核对位置 |
|---|---|---|
| 消息、成员、授权代发、子区与事件分发 | [octo-server](https://github.com/Mininglamp-OSS/octo-server) 的 `modules/bot_api` 和 `modules/robot` | [消息适配](adapter.go)、[收件账本](inbox.go)、[增量同步](group_question_sync.go)、[连接与转询](../../octointegration/) |
| 请求字段、身份限制与离线诊断 | [octo-cli](https://github.com/Mininglamp-OSS/octo-cli) 的 [Bot API 规格](https://github.com/Mininglamp-OSS/octo-cli/tree/fa07e9150ec75d542546006921611144b7268f3b/internal/registry/specs) | 对照 Go 请求和响应。平台工具 `octo-cli` 与知识库命令 `octo-rag` 分开维护，不向模型开放任意 CLI 命令 |
| 渠道插件、卡片模板、事件回调与技能说明 | [octo-adapters](https://github.com/Mininglamp-OSS/octo-adapters/tree/a187f0f425926e1d7b92176b1f259a958115a798) 和 [openclaw-channel-octo](https://github.com/Mininglamp-OSS/openclaw-channel-octo) | [进度卡](progress.go)、[卡片发送](card_send.go)、[渠道内置技能](plugin-skills/)，见[卡片与渠道协议](#协议参考)中的固定版本 |
| 展示、协议类型和管理配置 | [octo-web](https://github.com/Mininglamp-OSS/octo-web)、[octo-lib](https://github.com/Mininglamp-OSS/octo-lib)、[octo-admin](https://github.com/Mininglamp-OSS/octo-admin) | 作为排查线索，分别对照客户端行为、[本地协议解析](wire/)与服务端实际鉴权。页面显示不代表已获授权 |

### 一次更新怎么做

1. **界定变化。** 在 PR 记录官方仓库、旧版和候选提交、涉及文件、目标部署版本与未知项。先比对对应目录的差异，分别核对字段、身份、限额、回执和失败行为。正式环境无法确认时保留兼容路径，新增能力默认关闭。
2. **选择落点。** 平台协议适配放在本模块，产品授权和转询放在既有服务。先复用现有通道、会话和回执机制。官方插件示例只作参考，保留来源和许可，不整包覆盖或引入额外运行时。Tencent/WeKnora 的代码移植另走[上游流程](../../../docs/workflow/upstream.md)。
3. **回放再合并。** 用合成消息覆盖私聊、群、子区、未授权、撤权、重复与乱序、断线、未知回执和旧客户端降级。执行[聚焦验证](#验证与兼容)。真实外发另需明确授权，只提交脱敏结论。
4. **更新证据。** PR 写明本地适配、兼容与回退、通过和未验项。协议行为改变时更新本页对应固定链接、核对日期及[能力清单](CAPABILITIES.md)。用户可见变化写入未发布日志，产品转询计划和测试目标分别见[实施计划](../../../docs/roadmap/octo-rag/PLAN.md)和本机私有资料。不要把凭据、群号、Bot 标识或对话原文放进公开仓库。

### 渠道技能更新

- [octo-bot-api](plugin-skills/octo-bot-api/SKILL.md) 说明会话、引用、群资料与可用工具。[octo-card-message](plugin-skills/octo-card-message/SKILL.md) 说明消息呈现、卡片与交互。先核对实际工具及授权，再修改说明。技能文本不能赋予新能力。
- [skills.go](skills.go) 通过 `go:embed` 打包，检查发现列表与加载白名单；[context.go](context.go) 按渠道上下文提供。增删技能时同步[解析与隔离测试](skills_test.go)，验证未知技能、路径越界和执行目录均被拒绝。变更需重建应用才进入二进制。
- 渠道说明、[工作区可安装技能](../../../docs/product/configuration.md#登记工作区技能)和[开发助手技能](../../../.agents/skills/)分开更新。不要把平台插件的脚本、凭据或宿主路径放进渠道说明，也不要自动授权给其他智能体。

### 外部专家的授权与维护

管理员在渠道管理中一次登记多个目标，原区域入口复用相同规则。变更共享规则会停用该目标，单独限制某个群时请使用区域策略。详见[协作与转询](../../../docs/product/architecture/collaboration-and-relay.md)。

- **先鉴权再发现。** [转询入口](relay_dispatch.go)从已核验的真人收件取得来源、智能体和角色。[策略表](../../octointegration/expert_policy.go)分别按租户、智能体和具体区域限制原有名单。缺少独立记录时保留原授权，查询失败或记录损坏时拒绝。候选选择、发问和回传都要复核。不可通过主群的知识库继承、直接传入目标或旧会话绕过限制。
- **目标交互。** 入口按职责组织可独立理解的任务，只给每个成员所需背景。[渠道适配器](relay_channel.go)复核身份、来源、受众和回执。收件保留业务正文。主智能体可决定继续核实，禁止程序根据答偏词自动重问。
- **升级与回放。** 新增策略表后先用隔离库核对原有来源与角色。用同一智能体、两个来源和两位专家验证交集、单群禁用、全局暂停和在途撤权。再回放明确点名、同名答偏、两产品指标对照、删除后重建和未知回执。原群应至多收到一份完整结果。恢复旧代码前暂停转询并排空，避免旧程序忽略新限制。真实环境另验。

### 转询协议核对

[候选和预检](relay_preflight.go)复用已验证连接，只读核对父群和成员。[原生传输](relay_transport.go)封装建区、检查子区、定向提及与按序同步。建区本身可能通知父群，不能用作只读探测。写入需要上层先授权并持久化占用，由[转询入口](relay_dispatch.go)调用。只接受确定的单产品匹配或可拆开的独立问题。子区提问使用原生定向提及，优先核对原生引用。首问序号为 1，或同一子区上轮已交付且新提问序号恰好紧邻终态时，可核实无引用正文。续问前检查子区尾部，禁止在已发现其他发言的历史上直接续写。原生引用和提及有冲突时不采信。普通正文需稳定复读，显式结束标记可选。收到有效消息编号但无可用序号时，仅在本子区按编号、发送者、原生提及和原文严格核对，无法确认则挂起。中断恢复只处理原收件，重新鉴权后使用已确认的子区和问题序号。回执不明禁止补发。详见[管理员配置](../../../docs/product/configuration.md#产品助手转询规则)。

[历史子区](relay_history.go)只复用同一来源和用户的有效话题。若收到身份和频道均匹配的已删状态，或[详情接口](https://github.com/Mininglamp-OSS/octo-server/blob/0c1f0b81052fd5ae232bdb5f0fe183e66dc4c033/modules/bot_api/threads.go#L141-L190)两次返回特定查询失败且中间完整分页的活跃列表无此子区，则按不可用重建。后者为兼容推断，服务端没有独立删除证明。归档、网络失败、一般 HTTP 错误、列表缺页、重复项或总数变化均不作为删除依据。新代次占用只允许一次创建。已发出的在途问题不自动改投。

收答校验原生提及和引用的指向，拒绝广播或多收件人。静态卡仅接受 octo/v1 或 octo/v2 的 AdaptiveCard 1.5 纯 TextBlock 和明确末行结束标记。普通正文无需标记。文件只作候选，不读链接或自动转发。[补问](relay_evidence.go)仅允许固定问题模板，外部回答不得指定目标、工具或补问内容。

2026-12-14 只读核对 Mininglamp-OSS 公开源码。下表对应固定提交，部署版本、权限开关及接收方策略须在目标环境另验。

| 依据 | 接入约束 |
|---|---|
| [CLI 身份矩阵](https://github.com/Mininglamp-OSS/octo-cli/blob/fa07e9150ec75d542546006921611144b7268f3b/README.md#L356-L372)、[建区规格](https://github.com/Mininglamp-OSS/octo-cli/blob/fa07e9150ec75d542546006921611144b7268f3b/internal/registry/specs/thread.json) | 首选获准的 User Bot。App Bot 不支持子区。CLI 供维护者核对协议和隔离诊断，服务端沿用现有 Go 客户端，不让模型执行任意命令或指定收件人。 |
| [创建子区](https://github.com/Mininglamp-OSS/octo-server/blob/0c1f0b81052fd5ae232bdb5f0fe183e66dc4c033/modules/bot_api/threads.go#L74-L140)、[消息发送](https://github.com/Mininglamp-OSS/octo-server/blob/0c1f0b81052fd5ae232bdb5f0fe183e66dc4c033/modules/bot_api/send.go#L36-L48) | 建区和发问分别检查授权。明确区分 Bot 自身发问与经授权代表用户发问（OBO），不自动换身份或降级。建区使用父群，发送时只在指定子区定向提及目标 UID。 |
| [定向提及路由](https://github.com/Mininglamp-OSS/octo-server/blob/0c1f0b81052fd5ae232bdb5f0fe183e66dc4c033/modules/robot/event.go#L253-L318)、[子区同步](https://github.com/Mininglamp-OSS/octo-server/blob/0c1f0b81052fd5ae232bdb5f0fe183e66dc4c033/modules/bot_api/sync.go#L113-L155) | 目标收到提及与发问方收到回复是两个方向。历史样例中的授权用户提问成功不能证明 Bot 直问成功。事件仅作唤醒，按消息序号增量同步兜底。同步使用 Bot 自己的成员身份，不能继承代发用户的读权限。 |
| [发送实现](https://github.com/Mininglamp-OSS/octo-server/blob/0c1f0b81052fd5ae232bdb5f0fe183e66dc4c033/modules/bot_api/send.go#L425-L448)、[消息规格](https://github.com/Mininglamp-OSS/octo-cli/blob/fa07e9150ec75d542546006921611144b7268f3b/internal/registry/specs/message.json) | 该版本请求结构未声明 `client_msg_no`，不能仅凭客户端编号假定远端去重。发问前持久登记轮次和发送意图；回执不明先核对原子区记录，不能唯一确认时挂起待查。创建子区和回原群也不得盲重试。 |

## 协议参考

模板字段和可声明的操作参考[官方进度卡契约](https://github.com/Mininglamp-OSS/openclaw-channel-octo/blob/3cdb7e794ba40ae617fb0215177d1493dd26460a/src/reasoning-process.ts)和[操作事件格式](https://github.com/Mininglamp-OSS/openclaw-channel-octo/blob/3cdb7e794ba40ae617fb0215177d1493dd26460a/src/card-action-handler.ts)。实际可用模板由当前 Bot 的 `/v1/bot/card/profile` 决定，业问自行绑定任务并复核点击者权限。

[官方渠道源码](https://github.com/Mininglamp-OSS/openclaw-channel-octo/tree/6b5b3f14457df72ab95d2159ad50214faed793e4) 的 socket、types、api-fetch、group-md（Apache-2.0）用于核对协议。对接时以平台的实际响应和接口定义为准，保留官方域名限制。禁止提交凭据、私有配置或真实对话内容。
