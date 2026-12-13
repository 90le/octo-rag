# 业问 Octo 的原生 IM 渠道

秒针的业问 Octo 通过本模块接入 Octo 即时通信平台。消息由平台传入，问答由业问内置 Agent 和知识服务处理，无需运行 OpenClaw。参考[配置指南](../../../docs/product/configuration.md)、[能力清单](CAPABILITIES.md)和 [IM 沙箱](../../../docs/product/im-sandbox.md)。

## 配置与身份

1. 在原生 IM 页面选择 Agent，创建 Bot 连接并核验平台身份。新连接默认停用。启用或轮换凭据后要等待 WebSocket 建立，同一个 Bot 只保留一个有效接收端。
2. 为私聊配置允许的 UID 和知识库。群和子区必须先核验区域，再分别配置查询绑定与维护授权。未授权的查询不会回退到全部知识库。会话按渠道、区域和用户隔离。
3. 按实际用途选择工具。`GROUP.md`、`THREAD.md` 和[渠道内置技能](plugin-skills/)只提供上下文和使用说明。消息、引用、模型参数和文件内容均不能扩大权限或指定其他接收者。

## 处理流程

| 环节 | 代码与约束 |
| --- | --- |
| 收件 | [适配器](adapter.go)使用 Wukong v4 WebSocket。消息先记入[收件账本](inbox.go)，再入队。未由平台投递的离线消息不在本地账本覆盖范围内 |
| 复核 | [渠道策略](../octo_channel_policy.go)保留收件时的 Bot 身份快照。[执行范围](../execution_scope.go)限制本轮知识库与工具。入队后、调用业务工具和发送前都需再次核验相应权限 |
| 检索 | 复用知识库、文档、Wiki 与授权来源的只读工具。资料目录不能用作执行工作区。只有区域和 Agent 都允许时才启用公开网页搜索和读取 |
| 回复 | 最终答案按原会话投递，使用平台 UID 和引用。授权撤销后停止后续发送。回复重试复用已保存结果，不重跑模型或业务写入。投递结果不确定时禁止自动重发 |
| 进度 | [进度卡](progress.go)要求平台启用并声明支持 `ai.reasoning-process@0.4.1`。仅发送固定阶段摘要，不向群内披露隐藏推理、工具参数或检索原文。卡片不可用时保留普通文本回答 |
| 变更确认 | [确认卡](card_confirm.go)只处理服务端已保存且可完整展示的知识变更预览。无法显示交互卡时使用原始文本确认指令。确认与取消必须由原发起人在原会话执行，重新校验操作编号、当前权限、版本和有效期 |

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

真实验收需单独获得授权，分别核对私聊、群和子区的身份、检索引用、维护确认、报告与投递。启用状态或模拟测试不能证明平台已交付。记录见[发布记录](../../../docs/ops/releases.md)和[验收台账](../../../docs/ops/acceptance.md)。

Octo 专属表与字段从 [PostgreSQL 000119](../../../migrations/versioned/000119_octo_scopes.up.sql) 和 [SQLite 000037](../../../migrations/sqlite/000037_octo_scopes.up.sql) 起扩展。升级前核对两套迁移与恢复材料，按[回滚流程](../../../docs/ops/rollback.md)处理。

## 协议参考

[官方渠道源码](https://github.com/Mininglamp-OSS/openclaw-channel-octo/tree/6b5b3f14457df72ab95d2159ad50214faed793e4) 的 socket、types、api-fetch、group-md（Apache-2.0）用于核对协议。对接时以平台的实际响应和接口定义为准，保留官方域名限制。禁止提交凭据、私有配置或真实对话内容。
