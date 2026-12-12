# 业问 Octo（octo-weknora）

业问（Octo）是基于 [Tencent/WeKnora](https://github.com/Tencent/WeKnora) 二次开发的企业知识问答产品，代码仓库是公开的 fork [90le/octo-weknora](https://github.com/90le/octo-weknora)。在上游 RAG 知识问答的基础上，本 fork 主要增加了：

- **Octo IM 渠道与 Web 互通**：企微 / Octo 渠道接入，Web 端回复桥、人工回复、定时报告与多目标投递
- **知识运营工作台（v3–v5）**：问题反馈闭环、回答质量复核、报告中心、AI 分诊、归档 / 回收站生命周期
- **Wiki 知识库**：词条生成与摄取队列、去重与实体索引
- **通道运行时事件与自愈**：通道被踢下线的事件记录与自动恢复（PostgreSQL 迁移 `000141`、SQLite `000059`）
- **Agent 沙箱增强**：授权知识库 `resource://` 读取、图片 / OCR 资产检索、executive-pptx 技能与 pro-pptx 沙箱镜像

上游 WeKnora 的功能说明见 [website-docs/](website-docs/README.md) 与 [上游仓库](https://github.com/Tencent/WeKnora)。

当前版本见 [VERSION](VERSION)。[1.0.1 更新说明](CHANGELOG.md#101---2026-12-12) 包含业问助手、协作审批、自动化任务和 Wiki 续跑。升级涉及数据库结构与存量数据变更，请先读[上线流程](docs/ops/release-procedure.md)。运行版本和验收进度见[发布记录](docs/ops/releases.md)与[验收台账](docs/ops/acceptance.md)。

## 文档

全部文档的索引在 [docs/README.md](docs/README.md)。常用入口：

- 上手：[上手指南](docs/workflow/onboarding.md)
- 架构与不变量：[架构](docs/product/architecture.md)
- 运维：[上线流程](docs/ops/release-procedure.md)、[运维手册](docs/ops/runbook.md)
- 开发流程：[开发流程](docs/workflow/development.md)
- 变更记录：[CHANGELOG.md](CHANGELOG.md)

## 本地开发

```bash
# 后端（Go 1.26，与 CI 一致）
# 编译和部分测试依赖 CGO，需要 C 编译器；没有的话在 Linux、WSL 或 CI 上跑。
go build ./cmd/server
go test ./internal/...

# 前端
cd frontend && npm ci && npm test && npm run build

# 本地环境：只启动数据库等基础设施，app 和前端用上面的命令在本机运行
cp .env.example .env && ./scripts/dev.sh start   # 裸 ./scripts/dev.sh 只打印帮助；quick-dev.sh 会询问是否在本机启动前后端
```

`./scripts/start_all.sh` 和根目录的 `docker compose up` 默认拉取上游发布的镜像（`wechatopenai/weknora-*`），启动的是上游 WeKnora，不包含 Octo 的代码、品牌和 Embedding 适配器，不能当作 Octo 的本地环境。

提交与合并规范见 [开发流程](docs/workflow/development.md)。Git 钩子可选安装：`./scripts/install-git-hooks.sh`，哪些机器不该装见 [上手指南](docs/workflow/onboarding.md#git-钩子装不装)。

## 许可与上游

本项目继承上游的 MIT 许可，保留 [LICENSE](LICENSE)、[THIRD_PARTY_NOTICES.md](THIRD_PARTY_NOTICES.md)、[SECURITY.md](SECURITY.md)。`LICENSE` 同时列出随发行包分发的第三方组件及其各自的开源许可。上游原始 README（英文、中文、日文、韩文）可在 Git 历史和上游仓库查看。
