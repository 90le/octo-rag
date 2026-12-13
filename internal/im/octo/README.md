# 业问 Octo 的原生 IM 渠道

秒针的业问 Octo 通过本模块接入 Octo 即时通信平台。消息由平台传入，问答由业问内置 Agent 和知识服务处理，无需运行 OpenClaw。参考[配置指南](../../../docs/product/configuration.md)、[能力清单](CAPABILITIES.md)和 [IM 沙箱](../../../docs/product/im-sandbox.md)。

## 配置与身份

1. 在原生 IM 页面选择 Agent，创建 Bot 连接并核验平台身份。新连接默认停用。启用或轮换凭据后要等待 WebSocket 建立，同一个 Bot 只保留一个有效接收端。
2. 为私聊配置允许的 UID 和知识库。群和子区必须先核验区域，再分别配置查询绑定与维护授权。未授权的查询不会回退到全部知识库。会话按渠道、区域和用户隔离。
3. 按实际用途选择工具。`GROUP.md`、`THREAD.md` 和[渠道内置技能](plugin-skills/)只提供上下文和使用说明。消息、引用、模型参数和文件内容均不能扩大权限或指定其他接收者。

## 处理流程

普通群或子区问题在 3 秒内结束时不建进度卡。超过该时间后按渠道能力决定是否创建，关联原提问并更新同一张卡。团队任务保留即时进度和停止操作。回执待确认时不显示完成，恢复后核对原卡。

| 环节 | 代码与约束 |
| --- | --- |
| 收件 | [适配器](adapter.go)使用 Wukong v4 WebSocket。消息先记入[收件账本](inbox.go)，再入队。未由平台投递的离线消息不在本地账本覆盖范围内 |
| 复核 | [渠道策略](../octo_channel_policy.go)保留收件时的 Bot 身份快照。[执行范围](../execution_scope.go)限制本轮知识库与工具。入队后、调用业务工具和发送前都需再次核验相应权限 |
| 检索 | 复用知识库、文档、Wiki 与授权来源的只读工具。资料目录不能用作执行工作区。只有区域和 Agent 都允许时才启用公开网页搜索和读取 |
| 回复 | 最终答案按原会话投递，使用平台 UID 和引用。授权撤销后停止后续发送。回复重试复用已保存结果，不重跑模型或业务写入。投递结果不确定时禁止自动重发 |
| 进度 | [进度卡](progress.go)要求平台启用并声明支持 `ai.reasoning-process@0.4.1`。[协作进度](team_progress.go)在原卡上更新成员状态。公共卡只展示固定标签和计数，卡片不可用时保留普通文本回答 |
| 变更确认 | [确认卡](card_confirm.go)只处理服务端已保存且可完整展示的知识变更预览。无法显示交互卡时使用原始文本确认指令。确认与取消必须由原发起人在原会话执行，重新校验操作编号、当前权限、版本和有效期 |

## 在群里使用协作

在已授权的群或子区中，使用客户端的原生 @ 选择机器人，再发送「请分别从客户反馈、产品数据、竞品研究和产品策略四方面调研，汇总优化建议」。单独引用旧回复不会触发群任务。私聊无需 @。管理员可调整协作模式、并发上限、超时和展示范围，详见[配置指南](../../../docs/product/configuration.md)。

同一任务使用一张进度卡。卡片列出排队、检索、分析、等待处理和已结束的成员，进度条反映子任务结束比例。主智能体汇总时卡片仍保持进行中。最终回复送达后，卡片显示实际参与数、用时和已知的引用、附件数量。具体发现、建议与获准的附件由原会话可靠投递。

下面的 `012345abcdef` 代表进度卡上的任务号。群内每次发指令都要重新 @ 机器人。

| 操作 | 在原会话发送 |
| --- | --- |
| 查看成员状态与工具摘要 | `查看详情 012345abcdef` |
| 补充任务要求 | `补充指令 012345abcdef 请区分本季度和上季度` |
| 停止当前任务 | `停止任务 012345abcdef` |
| 对已送达的结果追问 | `继续追问 012345abcdef 哪些结论有多份报告支持？` |

只有本人在本会话恰好有一项活跃任务时，查看详情或停止可以省略任务号。允许管理员停止时，管理员须指定任务号。原生停止按钮还要求平台声明支持、开启交互并成功绑定活跃卡片。审批使用独立确认卡或预览中的确认指令，协作任务号不能替代操作编号。

## 工具与沙箱

[七个专用工具](../../octobusiness/focused_tools.go)共用服务端鉴权、幂等与确认逻辑。`octo_knowledge_operations` 保留为设置分组及兼容入口。

| 用途 | 工具 |
| --- | --- |
| 当前配置、联系人和问题 | `octo_configuration`、`octo_contacts`、`octo_issues` |
| 资料列表、详情、变更预览和本人确认 | `octo_knowledge_documents`、`octo_knowledge_preview`、`octo_knowledge_confirm` |
| 知识业务报告 | `octo_report` |

报告有独立业务授权，支持文本、HTML、Markdown 和 CSV。上传使用平台签发的预签名地址，校验内容类型、处置头和长度。Bot 凭据只发给平台。联系人展示不会主动通知负责人。

终端、授权 Skill 和通用文件投递分别由 `allow_sandbox_shell`、`allow_sandbox_skills` 和 `allow_file_delivery` 控制，默认关闭。任一开关启用时，本轮处理需持有会话锁。原生渠道不向模型开放宿主机命令、本机浏览器、任意 MCP 或跨会话记忆。文件收集和发送的不同限额见[能力清单](CAPABILITIES.md)。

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

## 协议参考

模板字段和可声明的操作参考[官方进度卡契约](https://github.com/Mininglamp-OSS/openclaw-channel-octo/blob/3cdb7e794ba40ae617fb0215177d1493dd26460a/src/reasoning-process.ts)和[操作事件格式](https://github.com/Mininglamp-OSS/openclaw-channel-octo/blob/3cdb7e794ba40ae617fb0215177d1493dd26460a/src/card-action-handler.ts)。实际可用模板由当前 Bot 的 `/v1/bot/card/profile` 决定，业问自行绑定任务并复核点击者权限。

[官方渠道源码](https://github.com/Mininglamp-OSS/openclaw-channel-octo/tree/6b5b3f14457df72ab95d2159ad50214faed793e4) 的 socket、types、api-fetch、group-md（Apache-2.0）用于核对协议。对接时以平台的实际响应和接口定义为准，保留官方域名限制。禁止提交凭据、私有配置或真实对话内容。
