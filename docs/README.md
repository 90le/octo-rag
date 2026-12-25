# 文档索引

这里汇总业问 · Octo RAG 的产品、开发和运维文档。使用指南和 API 说明见[快速开始](product/getting-started.md)与[HTTP API 参考](product/api-reference.md)。新增或移动文档时更新本页。

## 每类信息只有一个去处

写文档之前先确认它属于哪一类：

| 类别 | 回答的问题 | 放在哪 |
|---|---|---|
| 现状 | 现在是什么样，怎么用 | `product/`、`ops/runbook.md` |
| 规则 | 应该怎么做 | 根目录 `AGENTS.md`、`workflow/development.md` |
| 路线图 | 目标、实施顺序与验收进度 | `roadmap/octo-rag/` |
| 记录 | 发生过什么 | `ops/releases.md`、根目录 `CHANGELOG.md` |
| 历史 | 当时是什么情况 | `history/`，已冻结 |

现状文档不写“已部署”“待验收”这类会过期的状态；状态写进发布记录或验收台账。文档不维护“更新：日期”，需要时间就看 git 历史。

## Octo RAG 重构

设计评审先看[六个项目的协作调研](roadmap/octo-rag/agent-research.md)、[智能体和专家团方案](roadmap/octo-rag/experts-and-access.md#方案总览)及[草稿差距与恢复条件](roadmap/octo-rag/PLAN.md#草稿差距与恢复条件)。以下文档记录目标和验收范围，线上使用以产品文档为准。

v1.4.0 规划包括[企业知识库原件与十个业务场景](roadmap/octo-rag/knowledge-originals.md)、[统一技能与执行环境](roadmap/octo-rag/unified-skills.md)、[多智能体持续执行、上下文治理与可靠交付](roadmap/octo-rag/continuous-collaboration.md)与[持久化会话工作区](roadmap/octo-rag/persistent-workspace.md)，覆盖 Web 与 Octo IM 的跨轮编辑、系统沙箱配置和数据隔离。先核对[会话控制与话题切换](roadmap/octo-rag/PRD.md#会话控制与话题切换)、[先保存后发送](roadmap/octo-rag/skills-and-delivery.md#先保存后发送)和[全栈审计与修复解决方案](roadmap/octo-rag/audit-remediation.md)。先读[PRD v2.7.0 与已确认决策](roadmap/octo-rag/PRD.md)，再按[实施计划](roadmap/octo-rag/PLAN.md)核实[进度账本](roadmap/octo-rag/progress.json)。实施统一智能体前核对[协作执行规则](roadmap/octo-rag/experts-and-access.md#协作执行规则)与[验收矩阵](roadmap/octo-rag/PLAN.md#统一协作验收矩阵)。

- [维护基线](roadmap/octo-rag/maintenance-baseline.md)记录入口和依赖、上游差异、重复能力、退出及更名风险。
- [企业专家与知识开放平台](roadmap/octo-rag/experts-and-access.md)说明专家、团队、外部助手接入和维护边界。
- [产品知识协作设计](roadmap/octo-rag/knowledge-relay.md)说明转询与群聊回复策略。
- [技能与任务成果](roadmap/octo-rag/skills-and-delivery.md)说明逐智能体授权、托管执行和原文件重发。
- [交互与重复功能治理](roadmap/octo-rag/experience-and-consolidation.md)涵盖 Wiki、渠道与全站体验。
- [全栈审计与修复解决方案](roadmap/octo-rag/audit-remediation.md)汇总 2026-12-19 六域静态审计的全部已核实问题、保护清单、并行批次与四层修复验证方案。

可接手任务与当前状态见[实施计划](roadmap/octo-rag/PLAN.md)与[进度账本](roadmap/octo-rag/progress.json)。T0560 是主线隔离验收，正式条件明确后才恢复 T0709 容量与性能测试。规划中的能力和命令不代表当前版本已经提供。

## 产品

| 文档 | 内容 |
|---|---|
| [架构](product/architecture.md) | 核心产品与安全不变量、业务链路、代码分布、改动导航与演进边界 |
| [快速开始与部署](product/getting-started.md) | 本地运行、首次配置、环境变量、ParadeDB 升级与常见排障 |
| [产品能力与功能参考](product/features-reference.md) | 租户与权限、解析与检索、模型、Agent/MCP、Wiki、嵌入与沙箱概览 |
| [HTTP API 参考](product/api-reference.md) | 认证与 RBAC、响应与错误码、SSE 流、检索接口对比与端点分组 |
| [客户端、CLI 与 SDK](product/clients-and-sdk.md) | Web 前端、`octo-rag` CLI、Go SDK、独立 MCP Server 与本机浏览器 |
| [配置指南](product/configuration.md) | 管理员在页面上配置知识助理、群与子区、权限和日常操作 |
| [数据源与来源读取](product/datasources.md) | GitHub 与服务器文件夹来源、同步语义、限额、只读接口 |
| [知识运营工作台](product/knowledge-ops.md) | 问题处理、质量分析、运营报告的设计与界面入口 |
| [Octo IM 对接与技能维护](../internal/im/octo/README.md#官方仓库与更新流程) | 官方仓库、协议版本、渠道技能更新、回归与[现有能力](../internal/im/octo/CAPABILITIES.md) |
| [IM 沙箱](product/im-sandbox.md) | IM 渠道的沙箱执行、文件读取、资源上限与部署方式 |

## 运维

| 文档 | 内容 |
|---|---|
| [上线流程](ops/release-procedure.md) | 备份 → 迁移 → 切换 → 回查 → 记录 → 清理，含唯一的一份回查清单 |
| [运维手册](ops/runbook.md) | 生产运行形态模板、环境变量与迁移基线、磁盘清理规范及私有资料对照表 |
| [回滚流程](ops/rollback.md) | 按迁移类型选择镜像回滚或恢复点回滚 |
| [日常维护](ops/maintenance.md) | 备份、向量库、渠道健康、沙箱、内置帮助的定期检查 |
| [验收台账](ops/acceptance.md) | 已部署但真实环境验收尚未完成的事项 |
| [发布记录](ops/releases.md) | 每次上线和回滚的记录 |
| [构建与部署](ops/deploy.md) | 部署契约：发布身份、存储边界、切换前检查、构建方法 |

## 开发流程

| 文档 | 内容 |
|---|---|
| [上手指南](workflow/onboarding.md) | 新机器准备、第一次改动、本机与仓库的边界、换一套环境部署的现状、交接模板 |
| [开发流程](workflow/development.md) | 一个任务从头到尾（需求 → 分支 → 文档 → PR → 上线 → 交接）、分支、提交、本地检查、PR 与 CI、合并、版本号、与上游的关系 |
| [从上游移植改动](workflow/upstream.md) | 评估一个上游提交、逐个 cherry-pick、按分类解决冲突、跑身份守卫 |

## 历史

[history/](history/README.md) 存放已冻结的文件：逐次发布与验收的日志、旧实施计划、上游变更记录。现行文档禁止把它们当成现状、路线图或操作步骤的出处（由 `scripts/check_docs.py` 强制检查）。

## 业问产品与 API 文档

产品指南通过 `docs/octo_guides.go` 随应用编译并供内置助手检索。已有工作区的成员可从[快速开始](product/getting-started.md)开始。升级和部署请以[构建与部署](ops/deploy.md)及[上线流程](ops/release-procedure.md)为准。

- [产品能力与功能参考](product/features-reference.md)
- [HTTP API 参考](product/api-reference.md)
- [客户端、CLI 与 SDK](product/clients-and-sdk.md)与[仓库开发流程](workflow/development.md)

## 本目录里的工程资源

- `docs.go` 通过 `//go:embed swagger.json` 读取规范。`make docs` 生成 `swagger.json` 和 `swagger.yaml`，`make docs-check` 检查接口契约和生成物同步。
- `LITE.md`：Lite 发布包复制为离线 README。
- `images/logo.png`：仍被 Helm 图标、官网首页和介绍视频脚本引用。

## 写文档的规则

规则在根目录 `AGENTS.md` 的“文件与文档”一节：仓库里不新增说明文件，临时内容放 `.scratch/`，文档只写现在是什么、该怎么做。落到本目录：

- 新的产品说明放 `product/`，运维与流程说明放 `ops/`、`workflow/`，并在本页登记。不在本目录根部新增说明文件，`history/` 不再追加。
- 仓库是公开的。所有已跟踪文档一律不写凭据、内网地址、特定生产主机名、WSL 发行版名、真实入口端口、服务器归档目录路径或内部测试机器人昵称。环境取值一律用占位符，并指向运维手册里的私有资料对照表。
- 提交前运行文档检查。它会找出断链、现行文档对历史文档的误引用、版本号不同步、敏感信息与拓扑标识（全部已跟踪文档）、和代码对不上的数值、环境变量名、界面名称（`configuration.md` 与 `knowledge-ops.md`）和 CI 检查名，以及未登记的文件：

  ```bash
  python3 scripts/check_docs.py
  ```

  CI 在每个 PR 和每次推送到 `main` 时运行同一检查，并把它设为合并的必需条件。装了仓库的 Git 钩子时，提交前也会运行它。
