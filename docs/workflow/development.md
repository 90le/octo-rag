# 开发流程（维护期）

涉及智能体协作时，按[主智能体决策与验收](../roadmap/octo-rag/PRD.md)核对普通消息入口。记录首次决策者、授权名片、实际发出的子任务、证据回流和最终收件。标点变体和无产品名问题要走同一入口，不能通过前置匹配或补关键词满足测试。

> 适用范围：octo-rag fork 的日常开发与发布。向 Tencent/WeKnora 上游贡献不适用本文。

## 0. 一个任务从头到尾

[企业知识服务重构](../roadmap/octo-rag/PLAN.md)优先接手依赖已满足的最高优先级工作，同级先恢复在途任务，再按阶段、编号接手。合并任务要保留原编号去向和全部验收条件，检查前置、后继与账本，禁止用改号重置进度。变更检索、解析、模型或授权时复跑对应脱敏质量样本。T0560 只记录主线隔离结果，真实业务另记。T0709 暂缓期间保留功能与数据保护回归，不在临时设备安排压测或性能验收。

1. **弄清范围与不变量。** 明确目标、受影响模块、不做事项与验收口径；涉及架构或安全边界变化时同步更新 [架构](../product/architecture.md)。
2. **在分支上实现。** 代码和测试一起改。中间状态靠提交和 PR 描述承载。只有已登记的 [Octo RAG 路线图](../roadmap/octo-rag/PLAN.md)集中保存长期计划和验收进度，其他临时计划放在 `.scratch/`。
3. **同步文档。** 按根目录 `AGENTS.md`“文件与文档”里的表逐项核对，`python3 scripts/check_docs.py` 和 `python3 scripts/check_octo_identity.py` 通过。
4. **开 PR，等检查，合并。** 见第 4、5 节。
5. **按需上线。** 仅在确认本次上线范围和授权后，按 [上线流程](../ops/release-procedure.md) 做，在 [发布记录](../ops/releases.md) 记一条；没验收完的登记到 [验收台账](../ops/acceptance.md)。
6. **交接。** 在对话里报告做了什么、验证了什么、没验证什么。临时文件只留在 `.scratch/`。

### 重构专项交接

从 `python scripts/octo_roadmap.py status` 和 `next` 开始，用 `show T0001` 查看某一项的验收要求。检查 Git、PR 和 CI 后再恢复执行。PR 描述附任务号、验证证据、未验项和回退方式。批次交接只更新已核实的记录。提交前运行 `python scripts/octo_roadmap.py audit`，本地自检与 CI 的 Docs check 也会校验计划与账本。

### v1.4.0 冻结与证据

先核对 [PRD 决策](../roadmap/octo-rag/PRD.md#v140-冻结决策)、[实施门槛](../roadmap/octo-rag/PLAN.md#开发依赖与阶段放行)、[业务反例和连续回放](../roadmap/octo-rag/knowledge-originals.md#六业务场景与交付纪律)。开工前写明失败复现和禁止发生的行为。每个相关 PR 须回答五个问题。

1. 从员工哪句话和哪个入口开始，期望最终去向是什么？列出 D、U、专项编号及任务。
2. 基线如何失败？注明样本版本、原始摘要、预期与实际差异，包含同义、否定、歧义和撤权对照。
3. 复用了什么？列出旧入口和同一数据的唯一权威来源，检查有无另建权限、状态、存储或重复计算。
4. 哪一步可能误写、误发或丢失？在副作用前后分别注入失败，保留实际文件摘要、回执和恢复证据。纯基础任务注明待联验项。
5. 哪位独立复审者在同一候选上核对了哪些结果？列出未验项、回退条件及阻断项。作者自测不得填为独立复核。

**唯一状态来源**　progress.json 中 tasks 记录任务，v140.releases 只登记按顺序通过的里程碑。失败或复测中保留任务证据和下一步，不预填通过。汇报分开列 56 项任务、85 项专项断言、10 个业务场景、6 个里程碑和真实环境未验项。验收以实际输出判定，不得用任务合并数推算其他进度。

- T0443 完成前固定脱敏合成样本清单，将清单原始字节的 SHA-256 小写十六进制写入 v140.sample_sha256。每个 M1～M6 记录 candidate（40 位完整候选 SHA）、sample_sha256、review（独立复审定位）和 evidence（逐项证据定位）。M5、M6 分别在 T0715、T0712 合并后对其合并提交复验，验收通过后另行更新账本。记录与当前候选不符时不得用旧验收认定新候选通过。
- evidence 的键为本阶段 U 编号。M5、M6 各含全部十项和 sequence（连续回放），M6 另含 web 与 matrix（含 85 条逐项结论及旧三链）。定位使用无空格且唯一的归档标识加锚点，例如 `run-123#U02`。不同候选不得复用相同证据定位，同候选仅可复用同一用途的证据。复核者核实可访问、可重放、样本匹配、目标及实际结果。公开账本只存脱敏标识，不附内部链接或凭据。模拟 IM 只计 I。
- `python scripts/octo_roadmap.py audit` 经现有 Docs check 校验编号、任务依赖、阶段顺序、样本和定位字段。v140.contracts 为 D、U、M、W、A、B、C、E、K 表格、56 项任务行（tasks）及十个有序回放步骤（sequence，先检查编号顺序并保留序号）按组规范化空白、逐行排序、以换行连接后计算的 UTF-8 SHA-256。它能提示意外删改，不能验证审批、签名、附件内容或收件事实。复审必须对比目标分支，检查规范正文、样本、摘要和检查器本身，不能凭同一 PR 提交的新摘要自动通过。
- 确需变更时先列出原需求、差异、风险、迁移及旧反例并取得明确确认。保留旧记录和失败证据，由独立复审者复算摘要、审查前置和全部受影响的回放。样本切换须在同一受审修订中按新基线重验已放行阶段，不得仅替换旧证明的摘要。不得为绕开检查而改号、降低断言或删除失败样本。

### Graphify 代码导航

- 接手跨模块工作时，在项目根核对分支与 `graphify-out/graph.json` 的范围和时效。优先读可用的 wiki 索引，必要时看 GRAPH_REPORT.md。用 `graphify query` 查具体符号，`graphify path` 核对关联，`graphify explain` 看上下游。重名按源文件消歧，核实入口注册、权限裁决、失败恢复和测试。PR 留影响范围及源码定位，无需粘贴图谱。
- 只用本机已核验、遵循 Git 忽略规则的 code_only 配置。更新前排除文档、密钥、环境文件、私有资料、临时目录和图谱自身。禁止语义采集、上传或将图作为运行依赖。当前图不可用、文件未收录或工作树不同，直接以源码及测试补证，不从缺边推断无调用。
- 改动代码后与主线合入后，由主工作区负责人串行运行 `graphify update .`，记录结果并抽查关键符号。独立工作树不修改主图，交接时注明待刷新。只有文档变化免重建。低内存机器按需单进程运行，不强装 Git 钩子，不将本地图作为 CI 前置。缺少可靠隔离配置时暂停建图并报告，其他检查照常。

### 本地启动

首次开发时在仓库根目录复制 `.env.example` 为 `.env`，保留已有的本机配置。运行 `./scripts/check-env.sh` 做基础检查，再用 `./scripts/dev.sh start` 启动依赖。后端和前端分别在独立终端运行 `./scripts/dev.sh app` 和 `./scripts/dev.sh frontend`。开发依赖中的 DocReader 和沙箱沿用上游镜像名，测试本地改动前请确认镜像来自当前源码。

`./scripts/start_all.sh` 和根目录 Compose 使用上游镜像。Octo 的交付镜像和运行配置见[构建与部署](../ops/deploy.md)。

### 统一工程入口

`python scripts/octo.py` 无参数只显示帮助。以下子命令复用原脚本和退出码，避免重复配置。上下文、影响、模式和清理预览均不写业务配置。

| 子命令 | 用途 |
|---|---|
| `context --task T0001`、`impact`、`doctor` | 按任务查看规则与未验项，定位变更涉及的测试并核对本机工具。查询远端 PR 时加 `--online`，离线不得推断合并 |
| `roadmap audit`、`verify`、`acceptance` | 分开核对账本、静态检查和隔离回放。保留原始测试证据 |
| `brand check`、`brand fix` | 对照 `config/octo_brand.json` 中的产品目标与兼容例外。预览后只修展示文案，检查差异并重复预览。不得覆盖旧命令、模块路径、许可证或真实第三方名称 |
| `modes --tree HEAD` | 核对 Git 可执行位及构建资源。用 `--root` 指向完整 POSIX 解包目录检查实际权限，或 `--export` 输出新 tar，保留 Git 权限，不收录工作区未提交内容 |
| `cleanup preview` | 只列清理候选。实际清理仍须核实提交、占用和本地资料 |

上下文发现未提交改动先确定归属。有冲突先检查合并状态，CI 失败先读日志，账本与主线不一致时核对完整合并提交和验收证据再续做。不要将诊断命令作为重试外部操作的依据。

### 企业知识主线隔离验收

在仓库根目录运行 `python scripts/octo_acceptance.py`。先缓存 Go 依赖并配置本机 CGO 编译器，必要时用 `--go` 指定 Go 可执行文件或 PowerShell 包装脚本。回放覆盖群与子区的协作策略、审批和分段回复恢复，同时核对暂停、重试、接管的权限与重复执行。单会话回归另验 Web、Octo 和其他 IM 换题、文档证据开关、多库隔离与成员授权。暂存用例在重启后按原批次核对字节、部分失败与权限变化。缺少指定子场景或出现跳过均不能算通过。脚本使用临时 SQLite、回环模型服务和模拟 IM 传输，不需要业务凭据。默认串行构建，每包超时 600 秒，可用 `--timeout` 调整。

验收覆盖关闭扩展时的基础问答、员工授权差异、文档失效与恢复、图谱和 Wiki 来源、文件代理、运营闭环、转询及原件重发。缺少必测用例、跳过或失败均会返回非零。定位失败时在相同环境用 `go test -tags sqlite_fts5 -count=1 -run '^测试名$' ./包路径` 复跑，不要公开含临时凭据的原始日志。Windows 只核对进程回收，信号退出由 Linux 测试验证。真实客户端、真实群消息和生产性能单独验收。

## 1. 分支

- 从最新 `origin/main` 切出。
- 命名：`<type>/<主题>`，type 与提交类型取同一组词（见第 2 节），例如 `ci/compose-smoke`、`chore/dependabot-groups`。一次 PR 只做一个主题。
- 大范围集成（把一条生产线分支合回 main）走集成分支：`merge/<分支名>-into-main`。
- Dependabot 自己建的 `dependabot/*` 分支不改名，照常走 PR。

### 合并后清理本地分支

远端由 GitHub 清理。本地在主工作树快进 `main` 后运行 `python3 scripts/octo_finish.py` 离线预览。用 PR 的分支名与完整头提交号核对本次工作，单独收尾可执行

```bash
python3 scripts/octo_finish.py --branch "$branch" --expect "$head_sha" --apply
```

已自愿安装项目 Git 钩子的开发者可运行 `git config --local octo.cleanupMerged true` 开启自动收尾。仅在本地 `main` 快进后处理刚合入的 PR，要求本地分支跟踪同名远端分支且指向该合并的第二父提交。用 `git config --local --unset octo.cleanupMerged` 关闭。未安装钩子时可在快进后直接运行 `python3 scripts/octo_finish.py --after-merge --apply`。

执行前复核远端和本地 `main`，保护未合并、非主题、有自定义配置和被占用的分支。批量清理先运行 `python scripts/octo_finish.py --all-merged`，核对预览后追加 `--expect-plan <预览摘要> --apply`。提交或候选发生变化须重新预览。

默认不移除工作树。仅在已确认空闲的单个附加工作树上，使用 `--branch <主题分支> --expect <完整头提交> --worktree <真实绝对路径>` 预览，核实无编辑器、进程和代理使用后再追加 `--confirm-idle --apply`。锁定、有在途操作、未提交更改或本地资料（含忽略文件）时保留，不强制删除。

## 2. 提交

- Conventional Commits：`type(scope): subject`。type 取 `feat` / `fix` / `docs` / `style` / `perf` / `refactor` / `test` / `ci` / `chore`。
- 过程性记录不再单独提交 `docs(status)`：上线与验收记录写进 [docs/ops/releases.md](../ops/releases.md)。

## 3. 本地检查（提交前）

- 提交前运行 `python3 scripts/ai_verify.py`。它对改动的 Go 文件运行 `gofmt -l`。本机有独立的 `gofumpt` 时，它按每个文件最近的 `go.mod` 选取 Go 版本，只报告相对合并基线新增或修改的行，新建和未跟踪的 Go 文件检查全文。缺少工具时，报告会注明交给 CI 的 Go Lint。自检不会自动安装工具或改写源文件。
- 按报告中的文件和行号运行 `gofumpt -d -- 路径` 预览格式差异，保留范围外的历史代码。有条件时再运行 `go build ./...` 与 `go test ./...`。
- 前端：`npm run type-check`、`npm test`、`npm run build`。
- 行宽建议控制在 120 列以内（tab=4）。确实拆不开的行（JSON schema tag、原始 prompt 字面量、多行 SQL fixture）可用 `//nolint:lll // 原因`，仓库已有此惯例。
- 多副本运行时改动要覆盖 Redis 通知重连、重复任务与关闭顺序，并确认 Lite 的并发上限与延迟任务取消行为。PostgreSQL 连接模式见[部署契约](../ops/deploy.md)。
- Git 钩子可选：`./scripts/install-git-hooks.sh`（pre-commit 对完整暂存的 Go 文件运行 `gofmt -w` 并重新暂存，对部分暂存的 Go 文件只检查暂存内容，并做空白、文案、文档和身份检查，本机装有 `golangci-lint` 时还会运行 lint；pre-push 按变动范围运行 `app`、`client/`、`cli/` 与 `frontend/` 检查）。哪些机器不该装，见 [上手指南](onboarding.md#git-钩子装不装)。
- 产品文案沿用业问 Octo 和秒针。常规自检和 PR 均检查新增文案。核对受影响的文件和行号后，用 `python3 scripts/octo_brand.py --base origin/main --write` 自动处理新增行，再审阅差异，特别留意示例、翻译、第三方名称与旧版入口。只读全仓盘点用 `python3 scripts/octo_brand.py --all`。
- 已安装项目钩子时，可运行 `git config --local octo.normalizeBrand true` 打开提交时自动规范化。仅重新暂存本次完整暂存的命中文件。遇到需要替换的部分暂存文件会停止，先分开处理草稿。关闭用 `git config --local --unset octo.normalizeBrand`。未安装钩子时可以手动运行 `python3 scripts/octo_brand.py --staged` 预览，加 `--write` 后应用。
- 上游更新先固定两端提交号，按[差距复核](upstream.md#7-进度在哪里查)将引用证据和实际功能验收分开。涉及多个模块时运行 `scripts/upstream_gap.py --strict-paths --json` 检查未覆盖路径。
- `python3 scripts/ai_context.py --impact` 合并分析当前分支已提交、暂存、工作区和未跟踪文件。补交修复也能看到整份 PR 的验证范围。基线不可用时先更新远端引用，或通过 `--base` 指定已核实的提交。
- 文档和身份：`python3 scripts/check_docs.py`、`python3 scripts/check_octo_identity.py`。装了 Git 钩子后，提交时会自动运行这两个检查（读取工作区）。

应用 CI 和本地 Git 钩子在执行 Go 测试时显式设置空的 `WEKNORA_LOG_FORMAT`，避免开发机的日志模板覆盖测试断言。检索日志测试使用请求级记录器，保持原有日志隐私检查。

### Swagger 生成与校验

修改接口注解、请求或响应类型、`docs/swag.overrides` 后，运行 `make docs` 更新 JSON 和 YAML。生成器使用 `go.mod` 锁定的版本，`docs/docs.go` 直接嵌入 JSON。用 `make docs-check` 对照代码注解检查两份产物和运行时接口契约。仅修改规范或覆盖规则也会触发 App CI。

## 4. PR 与 CI

IM 技能暂存助手与 Go 调用方共用 Sandbox isolation 检查。变更后核对两种访问顺序下的大包分批写入、校验、生成、局部修改及篡改拒绝。


用 `python scripts/octo.py impact` 检查 PR 路径，另可指定 `--event main`、`--event schedule` 或 `--event release` 预览不同场景。预测用于选择本地回归，实际结论查看同一提交的 Actions 作业。

- 每个 PR 检查身份、模块、文档和 Git 钩子。仅变更三份开发清单时无需编译整个应用。运行时配置、嵌入资源、共享权限和迁移仍触发相关服务检查。
- App 在命中主线路径或每周一 UTC 04:17 运行综合回放，复用预热的构建依赖。隔离回放不使用真实渠道或生产凭据，不执行压力测试。
- 发布预览单列人工核对项。预览不创建标签，也不触发部署。实际发布仍要检查当前提交的工作流和授权范围。

提交前应确认需求来源或缺陷的复现步骤，逐项复核自动生成的代码，列出实际测试及其限制。相关变更按主题归并，避免为同一个问题重复开 PR。

上游贡献频率规则只在 `Tencent/WeKnora` 运行。普通贡献者在滚动 24 小时内最多提交 3 个 PR，同时最多保留 20 个打开的 PR。Octo 在脚本或工作流变更时仅使用只读权限运行模拟测试，不评论或关闭真实 PR。维护规则时运行 `node --test .github/scripts/pr-rate-limit.test.mjs`，测试使用内存中的模拟仓库。

- PR 标题遵循 Conventional Commits（模板见 `.github/pull_request_template.md`）。
- 检查项（`main` 受保护：改动只能经 PR 进入，`Docs check` 和 `Octo identity guard` 是必需检查；其余检查要通过才合并，因路径过滤而没有触发的检查除外）：
  - **Format, vet, test, and build**：许可证打包脚本、gofmt、model-catalog 校验、Git 钩子测试、`go vet` / `go test`（含 desktop tag 测试）、`go build ./cmd/server`
  - App 使用一次性 PostgreSQL、Redis 和 SQLite FTS5 验证集成路径。调度与同步测试库使用 `weknora_test_` 前缀。桌面构建与沙箱跨平台编译、并发包竞态检测和 Lite 本地进程冒烟测试均由 CI 运行。
  - CLI 与客户端的改动都会触发 CLI 工作流。在 `cli` 子目录运行 `make build`，测试 `octo`、`octo-rag` 和旧命令的版本、结构化示例与技能安装。预提交钩子检查各 Go 模块的格式，推送前钩子会校验客户端和 CLI，保留仓库身份与文档守卫。
  - **Test, type-check, and build**、**Docker multi-stage image**：前端 npm ci / test / type-check / build 与前端多阶段 Docker 镜像（两个独立作业）
  - **detect lint modules**、**golangci-lint (.)**、**golangci-lint (cli)**、**golangci-lint (client)** 按改动范围检查主模块、`cli/` 和 `client/` 模块。`.golangci.yml` 未设 `linters.default: none`，因此会同时运行 golangci-lint v2 默认标准 linter（`errcheck`、`ineffassign`、`staticcheck`、`unused`）以及 `lll`（CI 上限 400 列）、`govet`、`revive`，formatter 为 `gofmt` + `gofumpt`
  - **Octo draft visibility guard**、**Octo IM adapter**、**Octo scope isolation**：Octo 专用守卫作业（draft visibility、IM adapter、scope isolation，按对应路径触发）
  - **Docs check**：每个 PR 都运行 `scripts/test_check_docs.py`、`scripts/test_ai_tools.py`、`scripts/check_docs.py`（检查更新日志结构、断链、现行文档禁止引用历史文档、版本号一致性、敏感信息与拓扑标识、文档数值/环境变量/界面名称/CI 检查名及文件布局）、`scripts/test_octo_build_recipe.py`、shell 语法检查与产品参考链接检查
  - **Octo identity guard**：每个 PR 都运行 `python3 scripts/check_octo_identity.py`，检查产品名、标志、界面文案和 fork 专属的配置没有被改回上游的样子
  - **Octo compose config**、**Octo compose smoke**：改动 `deploy/octo/compose*`、`deploy/octo/*.py`、`deploy/octo/*.sh` 或 `migrations/versioned/**` 时运行（前者执行 `deploy/octo` 离线单元测试与 `test-release-clean.sh` 并校验模板解析；`Octo compose smoke` 仅在 PR 与手动触发时运行，拉起公共镜像服务并在空库从零应用迁移）
  - **Client SDK tests**：改动 `client/` 的 PR 上运行。`client/` 是独立的 Go 模块，仅主应用测试（`app.yml`）排除它，`go-lint.yml` 会对其运行 lint
  - 其余路径过滤检查：`helm/**`、`cli/**`（及打标签触发的 `cli-e2e.yml`）、`docreader/**`（构建并启动非 root 解析器镜像，以自带用户跑隔离 LibreOffice 转换并跑 Go 客户端测试）、`anydoc`、`mcp-server/**`、`tests/knowledge_contract/**`（同时校验 Go 接口和内置 MCP 契约）以及推送主干时预热缓存的 `go-lint-cache.yml`
- golangci-lint 只检查相对合并基线新增的行（`--new-from-merge-base=<base>`）。**注意 CI 输出按每类问题 3 条、每个 linter 50 条截断**：显示 3 条同类问题往往意味着更多。修完显示的条目后，先在本地复查再推送，命令与 CI 相同：
  ```bash
  golangci-lint run --new-from-merge-base=<base> ./...
  ```
- 类型相关的 lint 本地跑不了（见第 8 节），以 CI 结果为准；这时本地只能加 `--fast-only --enable-only=lll` 查行宽。

### 检查失败、冲突和撤销

- **必需检查失败**：打开失败作业的日志，在分支上修好再推，等检查重新跑完。确认是运行环境或网络抖动时，用 `gh run rerun <run-id> -R 90le/octo-rag` 重跑。不要为了变绿去削弱检查，也不要绕过 PR 直接推 `main`。
- 解析器镜像测试先在容器内等待 gRPC 健康检查通过，再从宿主机通过映射的 IPv4 回环地址运行 Go 客户端测试。启用 `DOCREADER_TEST_OFFICE_IMAGE=true`，用包含两张工作表的合成 .xls 文件验证 gRPC 隔离转换和转换后的内容。仅运行 Python 单元测试时不会调用真实的 LibreOffice。
- 解析器的 `test_large_pdf_buffers_are_released_after_rpc` 偶发失败，固定在 `concurrent ReadStream` 一步（并发两个大请求后占用略超 32 MiB）。这是上游测试自身的不稳定：上游自己的 CI 里也有同样的失败，出现在与 PDF 无关的分支上。整次运行只有这一个测试失败时，按上一条重跑；不要改阈值，也不要跳过解析器测试。
- **与 `main` 冲突**：在分支上 `git merge origin/main`，解决冲突后推送。用合并，不用 rebase：仓库只用 merge commit，rebase 会改写已经推送的历史。Dependabot 的 PR 不自己改，评论 `@dependabot rebase`。
- **撤销已合并的 PR**：从 `origin/main` 切 `fix/*` 分支，`git revert -m 1 <合并提交>`，照常开 PR。改动已经上线的，先按 [回滚流程](../ops/rollback.md) 处理生产，并在 [发布记录](../ops/releases.md) 记录。

### 依赖安全更新

- Dependabot 开的安全更新 PR 和普通 PR 一样处理：看清改了什么，等检查，用 merge commit 合并。安全更新按依赖清单分组，一个清单的修复合成一个 PR（见 `.github/dependabot.yml` 的 `groups`）；同一个锁文件还是有几个 PR 时一个一个合，其余的等它重新对齐主线（评论 `@dependabot rebase`）。
- CI 不覆盖的目录（`scripts/wemm-transformers/`）里，检查通过只说明没碰坏别的东西，不说明那个目录自己还能用。合并前自己判断要不要在本机验证。
- 修改[产品与 API 参考](../guides/README.md)时同步登记页面，运行 `python scripts/check_docs.py`、`go test ./internal/productdocs`，保留旧链接的工具读取兼容。
- `scripts/wemm-transformers/requirements.txt` 的版本与模型卡和验证过的服务环境对应。升级它要在目标环境用真实模型跑一遍 `smoke_test.py`，然后自己开 PR；它的 Dependabot PR 不要直接合。
- 大版本升级（例如把前端的 mermaid 从 11 升到 12）不由 Dependabot 的 PR 决定：先确认它带来的行为变化有人验证（图表渲染），再合。
- 文档解析器运行在 Python 3.13 上，基础镜像在 `docker/Dockerfile.docreader`，`docreader/pyproject.toml` 的 `requires-python` 和 `docreader/uv.lock` 与它保持一致。Pillow 这类库的修复版本只支持较新的 Python：`uv lock` 升不上去时先看这一项，而不是停在旧版本。

## 5. 合并

- 只用 merge commit（与仓库历史一致），不 squash、不 rebase。仓库设置里已关闭另外两种合并方式。
- 不能直接推送 `main`：分支保护要求 `Docs check` 和 `Octo identity guard` 通过，并对管理员同样生效；仓库规则集要求所有改动经 PR 进入，没有设置绕过者。强制推送和删除 `main` 也被拒绝。PR 合并后远端分支自动删除。
- 集成分支的冲突取舍（例如状态文档两边都新增了小节）在 PR 描述里写明。

## 6. 上线、记录与回滚

- 上线六步：**备份 → 迁移 → 切换 → 回查 → 记录 → 清理**。操作步骤和回查清单见 [docs/ops/release-procedure.md](../ops/release-procedure.md)，发布约束见 [docs/ops/deploy.md](../ops/deploy.md)。
- 每次上线在 [docs/ops/releases.md](../ops/releases.md) 追加一条：日期、PR/commit、镜像 tag、迁移状态、验收情况、遗留事项。
- 回滚按 [docs/ops/rollback.md](../ops/rollback.md)；回滚后同样要在 releases.md 记录。

## 7. 版本号

- Octo 使用独立的 SemVer 版本线，不再跟随上游 WeKnora。根 `VERSION` 是唯一事实来源；前端 `package.json`、Helm 的 `appVersion` 和 chart `version` 必须同步更新。`scripts/check_docs.py` 会核对这几处是否一致。
- 只在准备发布时改版本号；日常合并和上线记录不靠改 `VERSION` 表示。
- [更新日志](../../CHANGELOG.md)只记录 Octo 的变化。日常改动写入「未发布」，在「新增」「改进」「修复」下按功能合并同类项，说明对使用者的影响并保留相关 PR 或上游提交。发布时归入带日期的版本，升级前提放在该版开头。逐批移植过程留在 PR 和[移植记录](upstream.md)。
- 用户视角的一条变更写作 `- **功能名**　变化和必要操作。`。可附代表性 PR。纯整理、测试或已经等效的移植在 PR 交代即可。不要复制上游提交清单，不给每个 PR 新建分类。
- 发布顺序：更新 `VERSION` 与 `CHANGELOG.md` → CI 全绿 → 打 `v<版本号>` tag → 构建镜像 → 按 [发布记录](../ops/releases.md) 记录。版本号变更本身不等于已发布。
- 打 tag 由维护者执行，或由维护者明确同意的代理代为执行，打在合入版本号改动的那个提交上：`git tag -a v<版本号> -m "<版本号>" <合并提交>`，然后 `git push origin v<版本号>`。`CHANGELOG.md` 里这一版的代码基线写的就是这个提交。
- 在这个仓库里推 tag 不触发任何构建：上游的发布流水线只在上游仓库运行（见 [构建与部署](../ops/deploy.md) 的“不属于 Octo 交付路径的部分”）。镜像按构建与部署文档在部署网络里手动构建。

### 维护更新日志

```bash
python3 scripts/octo_changelog.py 改进 文档预览 "可从引用直接打开对应页面。"
python3 scripts/check_docs.py
```

第一条只预览差异。确认后加 `--write` 写入，可用 `--pr 123` 关联本仓 PR。相同内容重复执行没有副作用，同一分类下已有同名主题时手工合并原条目。发布时把本期条目移到 `## [x.y.z] - YYYY-MM-DD`，保留一个位于最前的 `## [未发布]`，同步版本导航。文档检查校验日期、最新版本与 `VERSION`、版本顺序、分类和重复主题，允许省略空分类。

#### 合并并行分支的日志

两个分支都在「未发布」新增条目而引发 Git 冲突时，在手工编辑前运行 `python3 scripts/octo_changelog.py resolve` 预览差异。脚本读取共同基线、本分支和待合入分支的日志，按新增、改进、修复排列分类，保留各分支条目的相对顺序。并列的新条目按主题排序，完全相同的条目只保留一次。

确认预览后再写入并复查。

```bash
python3 scripts/octo_changelog.py resolve --write
git diff --cc -- CHANGELOG.md
python3 scripts/check_docs.py
```

脚本只原子替换工作区的日志，核对结果后用 `git add CHANGELOG.md` 标记已解决。若要恢复 Git 最初的冲突标记，须确认没有后续手工修改、当前合并的 `AUTO_MERGE` 快照仍在，再运行 `git restore --source=AUTO_MERGE --worktree -- CHANGELOG.md`。

若任一方改写、删除或调换原条目，变更版本导航、说明或历史版本，同名主题出现不同内容或归类，或日志格式不规范，脚本会停止。缺少 Git 三方索引或 `AUTO_MERGE` 快照、冲突文件已被编辑时，也会保留现场。此时逐项手工核对，再运行文档检查。

## 8. 本地环境注意事项（没有 C 编译器的 Windows 开发机）

- 本机无 C 编译器：`go build ./...` 会在 `internal/utils`（pg_query，cgo）失败，`go build ./cmd/server` 同样依赖它；类型相关的 golangci-lint 规则本地不可用。这些交给 CI，或者在 Linux、WSL 上运行。
- 前端 `vue-tsc` / `vite build` 在可用内存约 2.5GB 时会 OOM：构建与类型检查依赖 CI。
- Windows 下 `core.autocrlf=true`：比较内容用 `git diff`，不要逐字节比较工作区文件。
- `本地运维资料/`（仓库根目录）是本机私有目录，由 `.gitignore` 排除；不要提交或推送。已跟踪文档需要其中的值时用占位符，并指向 [运维手册](../ops/runbook.md) 的私有资料对照表。什么该留在本机，见 [上手指南](onboarding.md#4-本机与仓库的边界)。

## 9. 与上游的关系

- 基线是上游 Tencent/WeKnora v0.8.3（2026-10-14）。此后没有再合入过上游的版本，模块路径保持 `github.com/Tencent/WeKnora` 不变。
- 不做例行的上游全量合入，也不 `git merge upstream/main`。需要上游的某个修复或功能时，按 [从上游移植改动](upstream.md) 逐个提交移植，再按本文的流程走 PR。先用 `python3 scripts/upstream_touch.py <提交>` 看它会碰到 Octo 的哪些文件；Octo 改动过的区域见 [架构](../product/architecture.md) 的“代码分布”。
- 上游在 v0.8.3 之后新增的迁移，编号会和 Octo 的撞（Octo 从 PostgreSQL `000119`、SQLite `000037` 开始），移植时要重新编号。
- 新增产品专用智能体工具时，先检查是否已有同用途的核心工具。知识范围内的单个读取工具通过 `AgentToolExtensions.knowledge` 注册，让核心完成过滤、审批和追踪。业务组单独核对每个工具的权限。投递能力取自当轮上下文。同步测试无扩展、空范围、撤权和重复注册。
- 新增工作区 API 时，按[扩展说明](../product/architecture.md#渠道和工作区扩展)将专有路由接入 `workspaceRoutes`。同时验证扩展可独立装配、注册顺序不影响权限、缺少必需依赖会报错。职责落在现有上游接口的行为继续复用原实现。
- 产品身份和 fork 专属的配置由 `scripts/check_octo_identity.py` 守着：移植时保留 Octo 一侧，有意改动时在同一个提交里更新清单。
- 仓库里保留的上游发布流水线和交付配置（Docker Hub 镜像、Helm chart、根目录 Compose）不属于 Octo 的交付路径，见 [构建与部署](../ops/deploy.md)。上游 Docker 工作流仅授予仓库内容读取权限。更新 Action 时核对发布标签和完整提交号，同步修改版本注释，保留仅上游仓库执行的条件。

### 六语言文件迁移

主应用保留六个语言入口，各入口只导入和展开业务模块。新增翻译写入六种语言对应的 `src/i18n/locales/<locale>/<domain>.ts`。新增顶层命名空间先在 `src/i18n/locales/domains.ts` 登记，Octo 专属命名空间归入 `octo`。在 `frontend/` 执行 `node --import tsx scripts/split-locales.ts` 核对模块归属、入口内容与六语键集，再运行 `npm run check-i18n` 和根目录的 `python3 scripts/check_octo_identity.py`。

迁移旧分支时可在其平铺文件上运行同一脚本，默认在临时目录逐值比对。加 `--write` 仅在六语校验通过后拆分并保留原注释。对已拆分文件重复执行只做校验。
