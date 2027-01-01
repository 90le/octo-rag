# AGENTS.md

业问（Octo）：基于 Tencent/WeKnora v0.8.3 的公开 fork `90le/octo-rag`，Go 模块路径保持 `github.com/Tencent/WeKnora`，处于维护期。

统一入口为 `python scripts/octo.py`。先运行 `context` 和 `impact`（或 `python3 scripts/ai_context.py --summary` / `--impact`），需要远端状态时加 `context --task <编号> --online`。遇到未提交改动、冲突、旧账本或失败 CI 时先核实对应分支与 PR，已合并内容不要再次提交。提交前运行 `python3 scripts/ai_verify.py`（或 `python scripts/octo.py verify`），交付须写明用户可见变化、兼容入口、实测结果与未验项；合并后按[分支收尾](docs/workflow/development.md#合并后清理本地分支)用 `scripts/octo_finish.py` 清理。版本、标签、发布与部署各自独立，未要求发布时保持当前版本。

### Octo RAG 重构专项

涉及专项或要求“继续重构”时，先核对[已确认目标](docs/roadmap/octo-rag/PRD.md)、[实施计划](docs/roadmap/octo-rag/PLAN.md)和[进度账本](docs/roadmap/octo-rag/progress.json)，核实 Git、PR、CI 及实际验收后再恢复。不得擅自删减已确认目标或把合并当成验收。v1.4.0 开发前核对 [D01～D12](docs/roadmap/octo-rag/PRD.md#v140-冻结决策)、[M1～M6](docs/roadmap/octo-rag/PLAN.md#开发依赖与阶段放行) 及[冻结与证据规范](docs/workflow/development.md#v140-冻结与证据)，独立复审有阻断项不得宣布完成。

### 任务边界与交接

遵守[PR 收敛与复审护栏](docs/workflow/development.md#pr-收敛与复审护栏)，单 PR 独立复审与返工最多 2 轮，禁止中途掐断 CI 或用窄过滤替代全包验证。

七个工程技能共用本规范。只读取命中模块的规范与任务所需资料，先用 `python scripts/octo.py product check --paths <路径> --json` 核对 `config/octo_modules.json`。迁移时按[上游迁移提示词](docs/workflow/upstream.md#上游迁移提示词)核对 `config/octo_port.json`，混合提交提取共享修复，未知项保留待核。

小任务单人处理。获准并行时先约定接口、验收条件和互不重叠的写入范围，按文件或隔离工作区分工；冲突交回主代理协调，禁止覆盖他人改动。主代理统一维护账本，对同一提交独立复核权限、失败恢复与测试证据；单人执行时单列复查结果，不将自检记为他人审核。交接记录任务号、完整 SHA、PR、四层验证、未验项与下一步，中断后先核对实际状态避免重复操作。

## 2. 硬红线（MUST / NEVER）

- **分支与合并**：从最新 `origin/main` 切出 `<type>/<主题>` 分支（Conventional Commits：`type(scope): subject`），一个 PR 只做一个主题，一律经 PR 以 merge commit 合入 `main`，禁止 squash、rebase 或直推 `main`。
- **公开仓库红线**：严禁向已跟踪文件写入凭据、内网 IP、特定生产主机名、WSL 发行版名、真实入口端口、服务器归档目录、内部测试机器人昵称或 `deploy/octo/compose.env`。本机私有内容只留 `.scratch/`、`graphify-out/` 或 `本地运维资料/`。
- **授权与四层验证**：Skill 只是流程不是授权；**切换生产、执行数据库迁移、向真实群外发消息**每次须获维护者明确同意。源码检查、自动化测试、隔离环境验收与真实环境验收必须分开汇报，严禁将 `HTTP 200` 或单测通过等价为真实业务验收。
- **不变量守卫**：12 条核心产品与安全不变量见 [架构总览](docs/product/architecture/overview.md#1-核心产品与安全不变量)；禁止削弱 CLI 写操作确认门禁（`cli/AGENTS.md`、`cli/cmd/`）、草稿可见性过滤或沙箱隔离。

## 3. 任务 → 技能与文档路由表

| 任务类型 | 必载技能 | 必读文档 |
|---|---|---|
| 日常开发 / 修缺陷 / 重构 | `octo-dev` | [架构总览](docs/product/architecture/overview.md)、[开发流程](docs/workflow/development.md) |
| 排障与缺陷根因定位 | `octo-debug` | 对应模块文档 + [架构总览](docs/product/architecture/overview.md) |
| 新增或修改数据库迁移 | `octo-migration` | `ai_context.py --migrations`、[构建与部署](docs/ops/deploy.md) |
| PR 审查与安全审计 | `octo-review` | [架构总览](docs/product/architecture/overview.md)、[开发流程](docs/workflow/development.md) |
| Octo IM 接入 / 插件 / 渠道技能 | `octo-dev` | [官方仓库与更新流程](internal/im/octo/README.md#官方仓库与更新流程)、[能力清单](internal/im/octo/CAPABILITIES.md)、[渠道规范](internal/im/octo/AGENTS.md) |
| 产品边界 / 界面 / 渠道 / 沙箱 | `octo-dev` | [配置指南](docs/product/configuration.md)、[知识运营工作台](docs/product/knowledge-ops.md)、[数据源](docs/product/datasources.md)、[IM 沙箱](docs/product/im-sandbox.md) |
| 上游选择性迁移（`git show` / `git diff`） | `octo-upstream-port` | [从上游移植改动](docs/workflow/upstream.md) |
| 生产上线 / 回滚 | `octo-release` / `octo-rollback` | [上线流程](docs/ops/release-procedure.md)、[回滚流程](docs/ops/rollback.md)、[运维手册](docs/ops/runbook.md) |
| 首次接手 / 换环境部署 | — | [上手指南](docs/workflow/onboarding.md)、[构建与部署](docs/ops/deploy.md) |

## 4. 子模块指导与文件规范

- [cli/AGENTS.md](cli/AGENTS.md)：`octo-rag` CLI 入口（保留 `octo`/`weknora` 兼容）、exit-10 破坏性写确认门禁、MCP 只读工具面及 `cli/PROTOCOL.md` 线协议。
- [frontend/AGENTS.md](frontend/AGENTS.md)：Vue 3 / TDesign 路由出口约束、工作台结构、3 语言（`zh-CN`/`zh-TW`/`en-US`）键一致性（`npm run check-i18n`）与品牌身份守卫。
- [docreader/AGENTS.md](docreader/AGENTS.md)：Python 3.13 / `uv` 锁定、非 root（`uid 10001`）与 seccomp 隔离、压缩包限额及 gRPC 就绪检查。
- [internal/im/octo/AGENTS.md](internal/im/octo/AGENTS.md)：Wukong WebSocket、收件幂等账本、7 个专用业务工具与 IM 沙箱锁屏障。
- 完整文档索引见 [docs/README.md](docs/README.md)，代码分布见 [架构总览](docs/product/architecture/overview.md)，扩展接入见 [渠道与工作区扩展](docs/product/architecture/im-and-sandbox.md#渠道和工作区扩展)。

## 5. AI 高频踩坑禁令

1. **不要跑裸 `make lint`**：Go lint 一律 `golangci-lint run --new-from-merge-base=<base> ./...`（留意 CI `3/50` 条截断）；Windows 无 CGO 机不强装 Git 钩子，以 `python scripts/ai_verify.py` + CI 为准。
2. **不要用 `./scripts/start_all.sh` 或根目录 `docker compose up` 启动 Octo**（拉取上游镜像）；也不要直接跑裸 `./scripts/dev.sh`（先 `cp .env.example .env && ./scripts/dev.sh start`）。
3. **不要向仓库顶层或 `docs/history/` 新增任何文件**（临时计划/脚本一律放 `.scratch/`），也不要在现行文档里把 `docs/history/` 当作现状出处（`scripts/check_docs.py` 直接拦截）。
4. **不要 `git merge upstream/main`、不要把 `down.sql` 当生产回滚、不要执行 `docker compose down -v`**；上线/回滚后在部署机运行 `deploy/octo/release-clean.sh --config <配置>`（先 dry-run 再 `--apply`）。
5. **统一产品入口与扩展边界**：新增文案运行 `python3 scripts/octo_brand.py --base origin/main`（核对后 `--write`），有意改动身份配置须同步 `scripts/check_octo_identity.py`。优先复用现有实现并隔离 Octo 差异（[移植取舍](docs/workflow/upstream.md#6-记录)）。
6. **守住长任务稳定性与 Agent 性能底线**：涉及 Agent 引擎、协作、沙箱、缓存或 IM 控制面改动前先读[工程避坑铁律与 Agent 性能架构原则](docs/workflow/development.md#10-工程避坑铁律与-agent-性能架构原则)——禁止新增逐分块完整性误杀闸门、高频写大 JSON 列、断掉 `ctx` 取消、破坏 Prefix Cache、用自然语言正则做路由，以及无真实端到端 Trace 对照就宣称提速。

## 6. 文档、日志与 Graphify 导航

- **文档与更新日志**：不新增零散说明文件，正式变更同步对应 `docs/`（登记于 [docs/README.md](docs/README.md)），用户可见变化按[版本号规范](docs/workflow/development.md#7-版本号)归入 `CHANGELOG.md`「未发布」（新增/改进/修复），提交前运行 `python3 scripts/check_docs.py`。
- **Graphify 代码导航**：精确符号、报错与单模块排查直接用 `rg` 与 `octo.py impact`；跨模块调用链与陌生模块摸底按[Graphify 规范](docs/workflow/development.md#graphify-代码导航)用 `graphify path`/`explain`（或 `--context call` 窄查询）定位并回读源码与测试。采用**查前按需刷新**（核对 `Built from commit` 过期后再由主工作区串行 `graphify update .`），不再每次小改动收尾必刷；仅用遵循 `.gitignore` 的本地 `code_only` AST 配置，不采集文档、凭据与测试/迁移噪声。
