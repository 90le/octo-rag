# 业问 · Octo RAG

业问 · Octo RAG 是秒针面向业务团队的企业知识问答平台，支持通过 Octo IM 和网页使用团队知识库。成员可以在群里提问、查阅依据，运营人员可以从网页接手同一条对话，把未解决的问题整理成可复用的知识。

## 从哪里开始

| 你想做什么 | 从这里进入 |
| --- | --- |
| 建立知识库，接入文档或代码，配置问答模型 | [配置指南](docs/product/configuration.md) · [数据源](docs/product/datasources.md) |
| 让机器人在授权会话中回答，查清工具和文件的访问范围 | [IM 沙箱](docs/product/im-sandbox.md) · [渠道能力](internal/im/octo/CAPABILITIES.md) |
| 复核回答、处理反馈、安排报告 | [知识运营工作台](docs/product/knowledge-ops.md) |
| 让脚本或个人智能助手按权限检索知识 | [`octo-rag` 命令行](cli/README.md) · [MCP](docs/product/features-reference.md#agent-and-mcp) · [HTTP API](docs/product/api-reference.md) |
| 本地开发、了解扩展边界、同步上游 | [上手指南](docs/workflow/onboarding.md) · [架构总览](docs/product/architecture/overview.md) · [上游移植](docs/workflow/upstream.md) |
| 构建、升级或排障 | [构建与部署](docs/ops/deploy.md) · [上线流程](docs/ops/release-procedure.md) · [运维手册](docs/ops/runbook.md) |

[文档索引](docs/README.md) · [开发流程](docs/workflow/development.md) · [产品能力与功能参考](docs/product/features-reference.md)

## 版本与验收

[版本号](VERSION)对应正式版本。查看[更新日志](CHANGELOG.md)时，请区分已发布版本和[主线未发布改动](CHANGELOG.md#未发布)。部署情况见[发布记录](docs/ops/releases.md)，仍需业务验证的场景见[验收台账](docs/ops/acceptance.md)。

## 本地开发

从仓库根目录运行以下命令。Go 版本与 CI 保持一致，后端编译和部分测试需要 CGO 与 C 编译器。完整的环境准备和服务启动步骤见[上手指南](docs/workflow/onboarding.md)。

```bash
# 仅在首次配置时建立本地环境文件，保留已有设置
if [ ! -f .env ]; then cp .env.example .env; fi
./scripts/dev.sh start

# 构建和测试后端
go build ./cmd/server
go test ./internal/...

# 在子目录测试和构建前端
(cd frontend && npm ci && npm test && npm run build)
```

`./scripts/dev.sh start` 只启动本地基础设施。`./scripts/start_all.sh` 和根目录的 `docker compose up` 默认拉取上游镜像，不包含本项目的渠道适配和其他扩展。

## 许可与上游

[90le/octo-rag](https://github.com/90le/octo-rag) 是 [Tencent/WeKnora](https://github.com/Tencent/WeKnora) 的公开 fork，继承上游 MIT 许可。第三方组件及相应条款见 [LICENSE](LICENSE) 和 [THIRD_PARTY_NOTICES.md](THIRD_PARTY_NOTICES.md)。报告安全问题请参考 [SECURITY.md](SECURITY.md)。
