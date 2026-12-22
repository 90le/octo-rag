# AGENTS.md

业问（Octo）：基于 Tencent/WeKnora v0.8.3 的公开 fork `90le/octo-rag`，Go 模块路径保持 `github.com/Tencent/WeKnora`，处于维护期。

统一入口为 `python scripts/octo.py`。先运行 `context` 和 `impact`，需要远端状态时对指定任务加 `context --task T0001 --online`。以实际任务号替换示例。遇到未提交改动、冲突、旧账本或失败 CI 时先核实对应分支与 PR，已合并内容不要再次提交。离线结果不代表 CI 已通过。原命令继续有效。

## 1. 标准 AI 闭环（先查状态，再动手，最后一键验）

1. **接手先跑实时上下文**（禁止凭记忆猜版本号、迁移号或 CI 影响）：
   ```bash
   python3 scripts/ai_context.py --summary
   python3 scripts/ai_context.py --impact
   ```
2. **加载对应子模块规范与技能**（见第 3、4 节路由表），按最小影响面修改代码、测试与文档。
3. **提交前跑差异感知自检**（Windows 无 `python3` 用 `python`）：
   ```bash
   python3 scripts/ai_verify.py
   ```

4. **交付按证据收尾。** PR 写明用户可见变化、兼容入口、实际运行的测试和未验项。合并后核对主线提交与工作树，按[分支收尾](docs/workflow/development.md#合并后清理本地分支)用 `scripts/octo_finish.py` 收尾。版本、标签、发布与部署各自独立，未要求发布时保持当前版本。

### Octo RAG 重构专项

涉及专项或要求“继续重构”时，先核对[已确认目标](docs/roadmap/octo-rag/PRD.md)、[实施计划](docs/roadmap/octo-rag/PLAN.md)和[进度账本](docs/roadmap/octo-rag/progress.json)。用 `python scripts/octo_roadmap.py next` 选择可接手任务，核实 Git、PR、CI 及实际验收后再恢复。不得擅自删减已确认目标或把合并当成验收。并行时划清写入边界，由主代理统一更新账本，交接前运行 `python scripts/octo_roadmap.py audit`。计划中的外部操作仍按当次授权执行。

v1.4.0 开发前核对 [D01～D12](docs/roadmap/octo-rag/PRD.md#v140-冻结决策)、[M1～M6](docs/roadmap/octo-rag/PLAN.md#开发依赖与阶段放行) 和 [U01～U10](docs/roadmap/octo-rag/knowledge-originals.md#六业务场景与交付纪律)。按[冻结与证据规范](docs/workflow/development.md#v140-冻结与证据)登记正反例、连续回放和实际去向。涉及行为降级、验收范围、基准样本或冻结摘要的变更须先确认，不得自行更新摘要消除失败。独立复审有阻断项不得宣布完成。

### 任务边界与交接

七个工程技能共用第 1～4 节。只读取命中模块的规范与任务所需资料。先用 `python scripts/octo.py product check --paths <路径> --json` 核对 `config/octo_modules.json`。迁移时按[上游迁移提示词](docs/workflow/upstream.md#上游迁移提示词)核对 `config/octo_port.json` 的固定窗口，按功能取舍。混合提交提取共享修复，未知项保留待核。

小任务单人处理。获准并行时先约定接口、验收条件和互不重叠的写入范围，按文件或隔离工作区分工。冲突交回主代理协调，禁止覆盖他人改动。主代理统一维护账本，对同一提交独立复核权限、失败恢复与测试证据。有独立审查者时由其复核，单人执行时单列复查结果，不将自检记为他人审核。交接记录任务号、完整 SHA、PR、四层验证、未验项与下一步。中断后先核对实际状态，避免重复提交、迁移或外发。

## 2. 硬红线（MUST / NEVER）

- **分支与合并**：所有改动从最新 `origin/main` 切出 `<type>/<主题>` 分支（Conventional Commits：`type(scope): subject`），一个 PR 只做一个主题。一律经 PR 以 merge commit 合入 `main`，禁止 squash、rebase 或直推 `main`。
- **公开仓库红线**：严禁向已跟踪文件写入凭据、内网 IP、特定生产主机名、WSL 发行版名、真实入口端口、服务器归档目录、内部测试机器人昵称或 `deploy/octo/compose.env`。本机私有内容只留 `.scratch/`、`graphify-out/` 或 `本地运维资料/`。
- **授权与四层验证**：Skill 只是流程不是授权；**切换生产、执行数据库迁移、向真实群外发消息**每次须获维护者明确同意。源码检查、自动化测试、隔离环境验收与真实环境验收必须分开汇报，严禁将 `HTTP 200` 或单测通过等价为真实业务验收。
- **不变量守卫**：12 条核心产品与安全不变量见 [架构](docs/product/architecture.md#1-核心产品与安全不变量)；禁止削弱 CLI 写操作确认门禁（`cli/AGENTS.md`、`cli/cmd/agent/edit.go`、`cli/cmd/kb/edit.go`、`cli/cmd/kb/config_set.go`、`cli/cmd/doc/`）、草稿可见性过滤或沙箱隔离。

## 3. 任务 → 技能与文档路由表

| 任务类型 | 必载技能 | 必读文档 |
|---|---|---|
| 日常开发 / 修缺陷 / 重构 | `octo-dev` | [架构](docs/product/architecture.md)、[开发流程](docs/workflow/development.md) |
| 排障与缺陷根因定位 | `octo-debug` | 对应模块文档 + [架构](docs/product/architecture.md) |
| 新增或修改数据库迁移 | `octo-migration` | `ai_context.py --migrations`、[构建与部署](docs/ops/deploy.md) |
| PR 审查与安全审计 | `octo-review` | [架构](docs/product/architecture.md)、[开发流程](docs/workflow/development.md) |
| Octo IM 接入 / 插件 / 渠道技能更新 | `octo-dev` | [官方仓库与更新流程](internal/im/octo/README.md#官方仓库与更新流程)、[能力清单](internal/im/octo/CAPABILITIES.md)、[渠道规范](internal/im/octo/AGENTS.md) |
| 产品边界 / 界面 / 渠道 / 沙箱 | `octo-dev` | [配置指南](docs/product/configuration.md)、[知识运营工作台](docs/product/knowledge-ops.md)、[数据源](docs/product/datasources.md)、[IM 沙箱](docs/product/im-sandbox.md) |
| 上游差距复核与冲突预演（`scripts/upstream_gap.py --audit`、`scripts/upstream_touch.py --preview`） | `octo-upstream-port` | [从上游移植改动](docs/workflow/upstream.md) |
| 生产上线 / 回滚 | `octo-release` / `octo-rollback` | [上线流程](docs/ops/release-procedure.md)、[回滚流程](docs/ops/rollback.md)、[运维手册](docs/ops/runbook.md) |
| 首次接手 / 换环境部署 | — | [上手指南](docs/workflow/onboarding.md)、[构建与部署](docs/ops/deploy.md) |

## 4. 子模块指导（改对应目录前必读）

- [cli/AGENTS.md](cli/AGENTS.md)：`octo-rag` CLI（按需构建 `octo`、`weknora` 兼容入口，不覆盖已有命令）JSON/NDJSON 协议、exit-10 破坏性写确认门禁与 MCP 只读工具面。
- [frontend/AGENTS.md](frontend/AGENTS.md)：Vue 3 / TDesign 路由出口约束、工作台结构、6 语言身份与界面标签字面守卫。
- [docreader/AGENTS.md](docreader/AGENTS.md)：Python 3.13 / `uv` 锁定、非 root (`uid 10001`) 与 seccomp 转换隔离、压缩包限额、镜像重建与 gRPC 就绪检查。
- [internal/im/octo/AGENTS.md](internal/im/octo/AGENTS.md)：Wukong WebSocket、收件幂等账本、7 个专用业务工具、IM 沙箱锁屏障与聚焦测试。改动 IM 技能暂存助手或调用方时，核对 Sandbox isolation 的真实容器用例。

完整文档索引见 [docs/README.md](docs/README.md)。Octo 专属目录与代码分布见 [架构](docs/product/architecture.md)。

## 5. AI 高频踩坑禁令

1. **不要跑裸 `make lint`**：会扫全仓历史积压；Go lint 一律 `golangci-lint run --new-from-merge-base=<base> ./...`，并注意 CI 默认截断（同类 3 条 / 单 linter 50 条）。本机已有 `gofumpt` 时，`ai_verify.py` 会检查新增和修改行。缺少工具时由 CI 复核。
2. **不要用 `./scripts/start_all.sh` 或根目录 `docker compose up` 启动 Octo**：它们拉取的是上游 `wechatopenai/weknora-*` 镜像。
3. **不要直接跑裸 `./scripts/dev.sh`**：只打印帮助；本地依赖先 `cp .env.example .env && ./scripts/dev.sh start`。
4. **不要在无 CGO / 低内存 Windows 机强装 Git 钩子**：`golangci-lint` 和 `pre-push` 需要 CGO/大内存；以 `python scripts/ai_verify.py` + CI 为准。App 的数据库集成、竞态检测、跨平台编译与 Lite 进程测试交由 CI 运行。
5. **不要向仓库顶层或 `docs/history/` 新增任何文件**：临时计划、笔记、交接、实验脚本一律放 `.scratch/`。
6. **不要在现行文档里把 `docs/history/` 当作现状或操作出处**：`scripts/check_docs.py` 会直接拦截。
7. **不要 `git merge upstream/main`、不要把 `down.sql` 当生产回滚、不要执行 `docker compose down -v`**。
8. **不要跳过上线/回滚后清理**：在部署机跑 `deploy/octo/release-clean.sh --config <环境配置文件>`，必须先不带 `--apply` 核对清单再 `--apply`（见 [上线流程](docs/ops/release-procedure.md#清理)）。
9. **统一产品入口。** 移植或新增文案先运行 `python3 scripts/octo_brand.py --base origin/main`，核对范围后加 `--write` 按 `config/octo_brand.json` 规范为业问 · Octo RAG 与秒针，再检查差异。保护协议、旧命令兼容、模块路径、第三方专名与署名。产品名、标志、文案或 fork 专属配置有意改动时，在同一提交同步更新 `scripts/check_octo_identity.py`。

## 扩展与取舍

- **先查现有实现。** 从实际页面、命令、接口或任务入口追到注册点和运行路径。与上游能力重叠时比较用户操作、输出、授权、失败恢复与维护成本。优先复用一套实现，保留旧命令、链接及配置的适配层。
- **隔离 Octo 差异。** 优先使用现有依赖注入、[工作区路由组](docs/product/architecture.md#渠道和工作区扩展)、工具注册表或前端组合式函数。通用逻辑留在共享实现，业务取舍放到独立模块。覆盖正常接入、未接入、权限变化与取消。不要为单个改动引入空抽象。
- **可以不跟进。** 纯上游发布配置、已等效实现或产品明确排除的功能，在 PR 留下来源、取舍依据和复查条件。删除已交付功能前核对真实调用者、存量数据、替代入口、迁移与回退，证据不足时保留兼容。详见[移植流程](docs/workflow/upstream.md#6-记录)。

## 文件与文档

**仓库里不新增零散说明文件。** 临时产物放 `.scratch/`；正式文档只改已有文档或经登记的新章节（索引在 [docs/README.md](docs/README.md)），只写现在是什么与该怎么做。

| 这次做了什么 | 更新哪里 |
|---|---|
| 架构、不变量或用户可见行为变化 | [架构](docs/product/architecture.md) 与对应的 `docs/product/` 文档；`CHANGELOG.md` |
| 缺陷修复 | 代码与测试，用户可见的修复归入 `CHANGELOG.md` 的「未发布 → 修复」 |
| 部署方式、运维操作或清理策略变化 | `docs/ops/` 对应文档（`deploy.md`、`release-procedure.md`、`runbook.md`） |
| 开发流程、CI 或规则变化 | 本文件、`docs/workflow/` |
| 上线或回滚 | [发布记录](docs/ops/releases.md)；未完成真实验收的记入 [验收台账](docs/ops/acceptance.md) |
| 新增或移动正式文档 | [docs/README.md](docs/README.md) |

### 更新日志

按[开发流程](docs/workflow/development.md#7-版本号)写「未发布」，每版依次使用新增、改进、修复，每类最多一次。同一功能合并为一条。过程、提交清单和测试细节留在 PR。仅重构或调整流程且不影响用户时，说明原因即可。运行 `python3 scripts/check_docs.py` 检查格式。并行新增条目冲突时先运行 `python3 scripts/octo_changelog.py resolve` 预览，仅在核对确属纯新增后使用 `--write`，复查再暂存。

## 6. graphify（本机代码导航）

涉及跨模块、调用链或结构影响时，先按[Graphify 代码导航](docs/workflow/development.md#graphify-代码导航)检查本机图与当前分支。优先用 Graphify 技能和 `graphify query`、`path`、`explain` 定位，再回读源码、注册点与测试。缺图、过期、结果歧义时说明限制并用源码补证。主工作区改代码后和合入代码后运行 `graphify update .`，只做本地 AST。并行任务由主代理统一更新，不抢写共享图。纯文档变更免更新。禁止采集文档、凭据和私有资料，禁止上传图谱或写入运行存储。
