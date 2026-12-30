# 上手指南

给第一次接手业问 Octo 的人或 AI：从一台新机器到提交第一个 PR，以及接手运维时的边界。规则入口为根目录 `AGENTS.md`，文档索引见 [docs/README.md](../README.md)。

## 1. 先读三份文档

1. 根目录 `AGENTS.md`：硬规则与按任务路由表。
2. [架构总览](../product/architecture/overview.md)：12 条核心不变量、业务链路与代码分布。
3. [开发流程](development.md)：分支、提交、PR、CI 与合并规范。

## 2. 新机器准备

需准备 Git、`gh` CLI、Python 3（Windows 用 `python`）、Go（见 `go.mod`）与 Node/npm（见 `.github/workflows/frontend.yml`）。克隆后先验证基线：

```bash
git clone https://github.com/90le/octo-rag.git && cd octo-rag
gh auth login
python3 scripts/check_docs.py && python3 scripts/check_octo_identity.py
```

首次本地开发执行 `cp .env.example .env && ./scripts/dev.sh start`（已有 `.env` 请保留，启动命令也可用 `make dev-start` 或 `make start-all`）。另开终端分别执行 `./scripts/dev.sh app` 和 `./scripts/dev.sh frontend`。`./scripts/start_all.sh` 默认拒绝启动、构建或拉取根目录 Compose 的上游镜像，确需对照时显式传入 `--upstream-compose` 或设置 `OCTO_ALLOW_UPSTREAM_COMPOSE=1`。需要移植上游改动时再按[从上游移植改动](upstream.md)添加 `upstream` 远端。

### Git 钩子装不装

`./scripts/install-git-hooks.sh` 启用 `scripts/git-hooks/`（pre-commit 跑空白、`gofmt`、文档与身份检查；pre-push 按范围跑模块构建与测试）：

- 具备完整 CGO 与前端构建能力的 Linux/WSL 环境建议安装；单次可用 `SKIP_HOOKS=1` 跳过。
- **无 C 编译器的 Windows 或低内存机器不要安装**，以免提交/推送卡在 CGO 或前端构建，改由 `python scripts/ai_verify.py` + CI 验证。

## 3. 第一次改动

从最新 `origin/main` 切主题分支，按[开发流程](development.md)第 0 节完成修改、测试、自检并提交 PR。`main` 受保护，必须经 PR 以 merge commit 合入且通过 `Docs check` 与 `Octo identity guard`。

## 4. 本机与仓库的边界

判断一项资料归属的三原则：换环境是否仍成立、泄露是否暴露特定系统、无它是否无法构建/理解 Octo。

| 类别 | 放哪 | 例子 |
|---|---|---|
| 代码、测试、CI、规则与架构 | 仓库 | `internal/`、`frontend/`、`AGENTS.md`、`docs/`、`.agents/skills/`、`scripts/` |
| 环境参数名与占位符 | 仓库 | `.env.example`、[上线流程](../ops/release-procedure.md)、[运维手册](../ops/runbook.md) 私有资料对照表 |
| 具体环境取值、凭据与运维脚本 | 本机 | 主机名、端口、地址、容器名、密码/Token、生产切换与回滚脚本（见 `本地运维资料/`） |
| 本机索引与临时草稿 | 本机（忽略） | `graphify-out/`、`.scratch/`（须在 `.gitignore` 登记，禁止提交） |

维护者开发机上的 `本地运维资料/` 不入库也不随工作树传播；开发、测试与构建镜像不依赖它，仅实际操作生产环境时须向维护者索取并严格遵守授权边界。

## 5. 换一套环境部署 Octo

只靠公开仓库即可完成：**镜像构建**（[构建与部署](../ops/deploy.md)，Linux Docker Buildx 从干净提交构建 app/ui/docreader）、**数据库迁移**（`migrations/versioned/` 独立 `migrate` 工具执行）、**模板编排**（`deploy/octo/compose.yaml` 与 `compose.env.example`）以及**上线/回滚流程**（[上线流程](../ops/release-procedure.md)、[回滚流程](../ops/rollback.md)）。入口容器、沙箱虚拟机、对象存储与真实取值按目标环境配置并记录验收结果。

## 6. 交接与演练

独立接手演练先运行 `python scripts/octo.py context`、`impact` 与 `doctor`，完成分配改动与测试后按[隔离演练](../ops/release-procedure.md#隔离演练与失败续跑)验证。收尾前确认分支已提交、临时文件仅留 `.scratch/`、`check_docs.py` 与 `check_octo_identity.py` 通过，并逐条回答交接六问：

1. 当前目标与授权边界是什么？哪些资产、外发与网络变更不在范围内？
2. 工作树、远端主线、线上 app/UI 与迁移号分别是什么？是否有并行变更？
3. 改了哪些行为/文件？是否引入新迁移、依赖、配置、定时任务或副作用？
4. 跑了哪些命令与 CI？严格区分源码、单测、隔离验收与真实生产验收。
5. 恢复点覆盖哪些存储、是否校验哈希并在隔离环境演练恢复？如何保留切换后写入？
6. 仍有何失败、未验项与下一步？文档、提交、PR、镜像与运行对象位于何处？

*已有旧克隆在仓库更名后只需把 `origin` 地址更新为 `90le/octo-rag`（HTTPS 或 SSH），保留原有工作目录、模块名与部署数据卷。*
