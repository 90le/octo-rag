# 开发流程（维护期）

> 适用范围：octo-rag fork 的日常开发与发布。向 Tencent/WeKnora 上游贡献不适用本文。

## 0. 任务闭环与重构交付

接手任务前先查状态：运行 `python scripts/octo.py context` 与 `impact`（或 `python3 scripts/ai_context.py --summary`），涉协作入口须保证标点变体与无产品名问题走同一主智能体入口，不得用前置词面正则拦截普通问题。

1. **弄清范围与不变量**：明确目标、受影响模块、不做事项与验收口径；涉及架构或安全边界变化时同步更新 [架构总览](../product/architecture/overview.md)。
2. **分支与实现**：从最新 `origin/main` 切出 `<type>/<主题>`（`feat`/`fix`/`docs`/`style`/`perf`/`refactor`/`test`/`ci`/`chore`），一个 PR 只做一个主题；临时计划只放 `.scratch/`。
3. **同步文档与自检**：按根目录 `AGENTS.md` 更新文档并运行 `python scripts/octo.py verify`（含 `check_docs.py` 与 `check_octo_identity.py`）。
4. **PR、合并与收尾**：PR 附任务号、实测证据、未验项与回退方式；上线后记入[发布记录](../ops/releases.md)，未真实验收项记入[验收台账](../ops/acceptance.md)。

### v1.4.0 冻结与证据

先核对 [PRD 决策](../roadmap/octo-rag/PRD.md#v140-冻结决策) 与 [实施门槛](../roadmap/octo-rag/PLAN.md#开发依赖与阶段放行)。开工前固定失败复现与禁止发生的行为，每个相关 PR 写明：D/U/任务来源、基线正反对比（同义/否定/歧义/撤权）、唯一权威来源复用、副作用前后故障注入与实际摘要/回执，以及独立复审者结论与未验项（作者自测不得填为独立复核）。

- `progress.json` 中 `tasks` 记录任务，`v140.releases` 仅登记按序通过的隔离里程碑；`v140.sample_sha256` 由 `scripts/test_v140_fixtures.py` 校验，不得为绕过检查改号、降低断言或擅改摘要。

### Graphify 代码导航

- **工具分流**：查找精确报错、具体符号、配置项或单模块排查直接用 `rg` + `read_file` + `python scripts/octo.py impact`；**跨模块调用链追踪、陌生子系统摸底、大范围重构影响评估**优先用 `graphify path "<A>" "<B>"`、`graphify explain "<符号>"` 或带 `--context call` / `--dfs` 的窄 `graphify query`，定位上下游后仍须回读源码与测试（高频交互式查图可启用 `graphify --mcp` 常驻内存）。
- **查前按需刷新（惰性更新）**：不再每次小改动或任务收尾强制运行 `graphify update .`。需要查图时先对照 `graphify-out/GRAPH_REPORT.md` 中的 `Built from commit` 与当前 `HEAD`，确认过期后再由主工作区串行执行 `graphify update .`（或仅在大跨模块改动合入主线后刷新基线）；独立工作树与只读审查不改共享图，纯文档变更免更新。
- **本机精简与安全边界**：仅使用遵循 `.gitignore` 的本地 `code_only` AST 配置，禁止采集文档、凭据或上传图谱；建议在 `graphify-out/.graphify_build.json` 排除 `**/*_test.go`、`**/test_*.py`、`**/*.spec.ts`、`**/*.test.ts`、`**/tests/**`、`**/testdata/**` 与 `migrations/**`（缩减节点后首次重建加 `--force`），并定期清理 `graphify-out/` 下的历史日期快照目录。

## 1. 本地启动与统一工程入口

首次开发在根目录复制 `.env.example` 为 `.env`，运行 `./scripts/check-env.sh` 与 `./scripts/dev.sh start` 启动基础设施（裸 `./scripts/dev.sh` 只打印帮助；`./scripts/start_all.sh` 与根目录 Compose 拉取上游镜像）。后端与前端分别执行 `./scripts/dev.sh app` 与 `./scripts/dev.sh frontend`。

- `python scripts/octo.py` 提供只读工程子命令：`context` / `impact` / `doctor`、`verify`、`acceptance`（隔离企业知识主线回放）、`brand check`/`fix`、`modes --tree HEAD` 与 `cleanup preview`。

### 合并后清理本地分支

远端由 GitHub 清理。本地快进 `main` 后运行 `python3 scripts/octo_finish.py` 预览，核对分支与完整头提交后执行：

```bash
python3 scripts/octo_finish.py --branch "$branch" --expect "$head_sha" --apply
```

可选开启钩子自动收尾：`git config --local octo.cleanupMerged true`（或快进后执行 `python3 scripts/octo_finish.py --after-merge --apply`）。批量清理先跑 `--all-merged` 再带 `--expect-plan` 执行；删除空闲附加工作树须先确认无进程占用再加 `--confirm-idle --apply`。

## 3. 本地检查（提交前）

- **静态自检与格式**：运行 `python3 scripts/ai_verify.py`（检查改动 Go 文件的 `gofmt` 与新增/修改行 `gofumpt`、文档与身份守卫及脚本单测）；行宽建议 120 列以内，必要时使用 `//nolint:lll // 原因`。
- **模块测试**：Go 使用 `WEKNORA_LOG_FORMAT="" go test ./...`；前端运行 `npm run type-check`、`npm test`、`npm run build`。
- **文案规范与钩子**：先跑 `python3 scripts/octo_brand.py --base origin/main` 预览，确认后加 `--write`（已装钩子可设 `octo.normalizeBrand true`）。可选安装 `./scripts/install-git-hooks.sh`（不适用环境见[上手指南](onboarding.md#git-钩子装不装)）。
- **上游对照与文档**：按[进度核对](upstream.md#7-进度在哪里查)结合 `config/octo_port.json` 与 `git show`/`git diff` 核查；修改接口注解后执行 `make docs` 与 `make docs-check`；提交前确保 `check_docs.py` 与 `check_octo_identity.py` 通过。

## 4. PR 与 CI

`main` 受保护，仅允许经 PR 以 merge commit 合入（禁用 squash、rebase 与直推），`Docs check` 与 `Octo identity guard` 为必需检查。按改动路径自动触发 `App`（含 PG/Redis/SQLite 集成、`-race`、Server separation、Lite smoke、`octo_acceptance.py`）、`Go Lint`（`golangci-lint run --new-from-merge-base=<base> ./...`，留意 CI 同类 `3` 条 / 单 linter `50` 条截断）、`Frontend`、`CLI`、`Client SDK tests`、`DocReader`、`Octo compose config`/`smoke`、`Octo IM adapter`、`Octo scope isolation`、`Octo draft visibility guard`、`Sandbox isolation` 等作业。

- **冲突、重跑与撤销**：与 `main` 冲突时在分支 `git merge origin/main`（禁用 rebase）；确认为运行环境抖动（如上游解析器 `test_large_pdf_buffers_are_released_after_rpc` 偶发波动）可用 `gh run rerun <run-id> -R 90le/octo-rag`；撤销已合入 PR 从 `origin/main` 切 `fix/*` 并 `git revert -m 1 <提交>`。

### PR 收敛与复审护栏

- **复审返工最多 2 轮**。Lead 先分级，只修复真实功能缺陷、安全不变量破坏与 CI 阻断项。达到上限仍未收敛时停止返工，向维护者汇报，由维护者决定收口或拆分。
- **完整验证**。推送前跑改动包的完整无过滤单测，禁止用窄过滤代替。涉及并发或锁须跑 `-race`，涉及接口、结构体或 Swagger 注解须运行 `go run ./scripts/swagger-gen` 并通过 `go test ./docs/...`。推送后等待全部 CI 结束，逐项查清失败日志，禁止为赶下一轮复审中途取消 CI。
- **控制复杂度**。保持单一主题小 PR。单文件新增逻辑明显膨胀或连续返工仍在增加状态时，Lead 须停下简化设计，避免为极低概率或脑裂场景反复叠加状态机。

### 依赖安全更新

- Dependabot 安全 PR 按依赖清单分组检查，合并前须核对行为变化与锁文件兼容性（前端大版本升级须人工实测，不盲合）。
- 修改 `docs/product/*.md` 内置指南时同步维护 `docs/octo_guides.go`，运行 `python scripts/check_docs.py` 与 `go test ./internal/productdocs/...` 保持旧链接兼容。
- `docreader` 运行于 Python 3.13（`docker/Dockerfile.docreader` 与 `docreader/uv.lock` 保持同步）。

## 6. 上线、记录与回滚

上线严格执行六步：**备份 → 迁移 → 切换 → 回查 → 记录 → 清理**，操作见[上线流程](../ops/release-procedure.md)与[构建与部署](../ops/deploy.md)，每次上线与回滚均记入[发布记录](../ops/releases.md)；回滚按迁移类型执行[回滚流程](../ops/rollback.md)。

## 7. 版本号

- 根 `VERSION` 是唯一版本源，须与 `frontend/package.json` 和 `frontend/package-lock.json` 保持一致；日常合并与上线不修改 `VERSION`，仅正式发版时由维护者或授权代理打 `v<版本号>` annotated tag（推 tag 不自动构建，镜像按部署文档在目标网络手动构建）。

### 维护更新日志

[更新日志](../../CHANGELOG.md)只记录 Octo 面向用户的变化：写入最前的 `## [未发布]`，按「新增」「改进」「修复」分类合并同类条目（`- **功能名**　变化与必要操作。`），禁止按 PR 新建重复分类或复制上游清单。可使用 `python3 scripts/octo_changelog.py <分类> <主题> "<说明>"` 预览并加 `--write` 写入；并行冲突时人工合并纯新增条目后运行 `python3 scripts/check_docs.py`。

## 8. 本地环境注意事项（无 CGO Windows 机）

- 本机无 C 编译器时 `internal/utils`（pg_query/cgo）与 `./cmd/server` 编译及类型敏感 lint 交由 Linux/WSL 或 CI 运行；前端构建易受内存限制亦由 CI 验证。
- Windows 下比较内容用 `git diff`；`本地运维资料/` 由 `.gitignore` 排除，严禁入库（见[本机与仓库边界](onboarding.md#4-本机与仓库的边界)）。

## 9. 与上游的关系

- 基线为 Tencent/WeKnora v0.8.3（Go 模块路径保持 `github.com/Tencent/WeKnora`），不做 `git merge upstream/main`，仅按[从上游移植改动](upstream.md)逐个提交移植并对照[架构总览](../product/architecture/overview.md)代码分布。
- 上游新增迁移按当前 PG（`000119+`）与 SQLite（`000037+`）成对重编并在 SQL 头注释注明原号。
- Octo 专属能力优先接入现有扩展点：工具通过 `AgentToolExtensions` 注册，工作区 API 通过 [渠道与工作区扩展](../product/architecture/im-and-sandbox.md#渠道和工作区扩展) 接入 `workspaceRoutes`，身份与 fork 配置由 `scripts/check_octo_identity.py` 守卫。
- **三语言维护**：官方界面语言收敛为 `zh-CN`、`zh-TW`、`en-US`；翻译按域写入 `frontend/src/i18n/locales/<locale>/<domain>.ts`（Octo 域归入 `octo`），执行 `node --import tsx scripts/split-locales.ts`、`npm run check-i18n` 与 `python3 scripts/check_octo_identity.py`。
