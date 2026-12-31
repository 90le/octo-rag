# internal/im/octo/AGENTS.md

Octo 原生 IM 渠道、知识业务工具与 IM 沙箱核心边界指引。改动 `internal/im/octo/`、`internal/octobusiness/`、`internal/octointegration/` 或 `internal/sandbox/im_*.go` 前必读。

涉及平台协议、渠道插件或内置技能时，先读[官方仓库与更新流程](README.md#官方仓库与更新流程)，核对适用版本与当前授权。

## 1. 模块边界与关键文件

| 目录 / 文件 | 职责 |
|---|---|
| `internal/im/octo/` | Wukong v4 WebSocket 接入、收件账本 `inbox.go`、进度卡 `progress.go`、附件下载 `attachment_download.go`（单文件上限 20 MiB）、渠道内置技能 `plugin-skills/` |
| `internal/im/service.go`、`internal/im/octo_recovery.go` | IM 调度、附件总量 32 MiB / 视觉 8 MiB 校验、被踢自愈与运行事件记录 |
| `internal/octobusiness/` | 7 个专用知识业务工具（`focused_tools.go`：`octo_configuration`、`octo_contacts`、`octo_knowledge_documents`、`octo_issues`、`octo_knowledge_preview`、`octo_knowledge_confirm`、`octo_report`）与统一投递（`file_delivery.go`） |
| `internal/octointegration/` | 群/子区范围绑定、维护授权、Bot 白名单与好友实时校验、隔离测试 |
| `internal/sandbox/im_*.go`、`internal/application/service/im_sandbox_*.go` | IM 无网 Docker 沙箱（CPU 2 核 / 内存 3 GiB / PIDs 384 / 命令默认 120s、最长 600s / `/workspace` 512 MiB、`/tmp` 256 MiB tmpfs）与会话锁屏障 |

## 2. 不可削弱的安全不变量

- **服务端鉴权唯一权威**：Bot、用户 UID、群/子区及接收目标仅来自可信渠道上下文。`GROUP.md` / `THREAD.md`、消息正文、引用或模型参数均不可信，绝不能扩大授权或覆盖目标。
- **幂等收件与防重**：消息先持久化到 `octo_message_inbox` 再入队；发送重试禁止重跑模型或业务写操作。确认操作绑定发起人、会话、操作编号、资源版本与过期时间。
- **沙箱三开关独立且锁屏障完整**：`allow_sandbox_shell`、`allow_sandbox_skills`、`allow_file_delivery` 各自独立默认 `false`；每轮沙箱必须先 `PrepareIMSandboxTurn`、经 `ReadSessionFileBounded` + NOFOLLOW 读取 `/workspace/output/`、投递后再 `types.SealIMSandboxTurn` 释放锁。
- **渠道内置 Skills**：`plugin-skills/*/SKILL.md` 通过 `//go:embed` 打入二进制，只声明行为契约，不可暴露宿主路径或开放执行权限。
- **项目文件与投递**　遵循持久化策略，活动项目最多 384 MiB，单文件最多 100 MiB。`/workspace/tmp/` 与 `/tmp/` 不进快照，保留旧项目的 `tmp/` 成员。通用 PPT 请求在显式投递和项目自动收集时均可交付离线 `.html` 或 `.htm` 演示稿。超过 20 MiB 的文件确认保存后才能提示用户从网页版会话下载。

## 3. 聚焦验证命令（对应 CI `Octo IM adapter` / `Octo scope isolation`）

```bash
go test -race ./internal/im/octo/... -count=1
go test -race ./internal/im -run 'TestOctoExecution|TestScopedAgent' -count=1
go test ./internal/octointegration -count=1
go test ./internal/router -run 'TestOcto' -count=1
```

能力或限额变化时，必须同步更新 [internal/im/octo/README.md](README.md)、[CAPABILITIES.md](CAPABILITIES.md) 及 [docs/product/im-sandbox.md](../../../docs/product/im-sandbox.md)。
