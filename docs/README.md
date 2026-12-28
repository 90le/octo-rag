# 文档索引

这里汇总业问 · Octo RAG 的产品、开发、运维与路线图文档。使用指南和 API 说明见[快速开始](product/getting-started.md)与[HTTP API 参考](product/api-reference.md)。新增或移动文档时同步更新本页。

## 信息分层

| 类别 | 回答的问题 | 放在哪 |
|---|---|---|
| 现状 | 现在是什么样，怎么用 | `product/`、`ops/runbook.md` |
| 规则 | 应该怎么做 | 根目录 `AGENTS.md`、`workflow/development.md` |
| 路线图 | 目标、演进里程碑与进度 | `roadmap/octo-rag/` |
| 记录 | 发生过什么 | `ops/releases.md`、根目录 `CHANGELOG.md` |
| 历史 | 当时是什么情况 | `history/`（已冻结） |

## 产品文档

| 文档 | 内容 |
|---|---|
| [架构总览](product/architecture/overview.md) | 系统管线、12 条核心产品与安全不变量、代码分布与存储权威 |
| [智能体与工具](product/architecture/agent-and-tools.md) | 单智能体运行时、检索/委派/内置帮助工具、证据契约与工作区边界 |
| [协作与转询](product/architecture/collaboration-and-relay.md) | 多智能体协作、外询门控与授权解析、任务控制账本与结果核验 |
| [IM 与沙箱架构](product/architecture/im-and-sandbox.md) | `im.Adapter`、Octo IM 收件/投递、`workspaceRoutes` 与沙箱隔离边界 |
| [快速开始与部署](product/getting-started.md) | 本地运行、首次配置、环境变量、ParadeDB 升级与常见排障 |
| [产品能力与功能参考](product/features-reference.md) | 租户权限、解析检索、模型、Agent/MCP、Wiki、嵌入与沙箱概览 |
| [HTTP API 参考](product/api-reference.md) | 认证与 RBAC、响应与错误码、SSE 流、检索对比与端点分组 |
| [客户端、CLI 与 SDK](product/clients-and-sdk.md) | Web 前端、`octo-rag` CLI、Go SDK、独立 MCP Server 与网页剪藏扩展 |
| [配置指南](product/configuration.md) | 管理员配置知识助理、群与子区、外询授权、技能与日常操作 |
| [数据源与来源读取](product/datasources.md) | GitHub 与服务器文件夹来源、同步语义、限额与只读接口 |
| [知识运营工作台](product/knowledge-ops.md) | 问题处理、质量分析、运营报告的设计与界面入口 |
| [IM 沙箱](product/im-sandbox.md) | IM 渠道沙箱执行、文件读取、资源上限与部署方式 |
| [Octo IM 对接与能力](../internal/im/octo/README.md#官方仓库与更新流程) | 官方仓库、协议版本、渠道技能更新、回归与[现有能力](../internal/im/octo/CAPABILITIES.md) |

## 运维、流程与路线图

| 分类 | 文档 |
|---|---|
| 运维 | [上线流程](ops/release-procedure.md) · [运维手册](ops/runbook.md) · [回滚流程](ops/rollback.md) · [日常维护](ops/maintenance.md) · [构建与部署](ops/deploy.md) · [发布记录](ops/releases.md) · [验收台账](ops/acceptance.md) |
| 开发流程 | [上手指南](workflow/onboarding.md) · [开发流程](workflow/development.md) · [从上游移植改动](workflow/upstream.md) |
| 路线图 | [PRD](roadmap/octo-rag/PRD.md)（D01–D12 与 Waves 1–4）· [实施计划](roadmap/octo-rag/PLAN.md) · [进度账本](roadmap/octo-rag/progress.json) |
| 历史归档 | [history/](history/README.md)（冻结历史记录，现行文档禁止将其作为现状或操作出处） |

## 工程资源与文档规则

- 产品指南通过 `docs/octo_guides.go` 编译进应用；接口契约由 `docs.go`（`swagger.json` / `swagger.yaml`）提供；`LITE.md` 用于 Lite 离线包。
- 公开仓库严禁写入凭据、内网 IP、特定生产主机/WSL/端口/服务器归档路径或内部测试机器人昵称；环境取值一律用占位符并指向运维手册。
- 提交前必须通过 `python3 scripts/check_docs.py`（检查断链、冻结历史引用、版本同步、敏感信息、环境变量与布局）。
