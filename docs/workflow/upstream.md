# 从上游移植改动

本文是把 Tencent/WeKnora 的修复或功能搬进业问 Octo 的流程。Octo 的基线是上游 v0.8.3，之后没有合入过上游版本，也不做例行的全量合入，见 [开发流程](development.md#9-与上游的关系)。

先用固定提交号列出候选，并按功能和依赖分组。共用上游实现，产品专属差异优先接入现有扩展点。完成移植后自动检查新增文案，再核对受影响的功能入口与兼容协议。

Octo IM 服务端、CLI、渠道插件和内置技能的对接依据见[官方仓库与更新流程](../../internal/im/octo/README.md#官方仓库与更新流程)。这些仓库单独核对，不计入本流程的上游提交差距。

## 产品边界和退出检查

先用 `python scripts/octo_modules.py --paths 路径1 路径2 --json` 查询归属，再用 `python scripts/octo_modules.py --base origin/main` 检查当前改动。规则由 `config/octo_modules.json` 维护。核心模块保留业务与权限，可选模块按调用方判断，待复查项不能直接丢弃。退出项禁止新增专属文件与依赖，允许移除。存量文件仍在拆分期间，修改它们需要说明共享修复和替代路径。混合提交逐路径审查，单独提取共用修复。

CI 对比合并预览第一父提交。Go 和前端直接导入违反分层时报告文件、归属和目标。已登记例外只允许原文件保留基础版本已有的目标，消除后不能重新引入。动态注册、别名、脚本生成依赖仍需人工核对。新增产品模块须同时给出维护责任、依赖、替代与复查条件，并用 `python scripts/test_octo_modules.py` 验证。

### 选择性保留与复查

下表记录 T0311、T0313 和 T0701 的取舍。清单中的“待复查”表示仍需检查调用方，不能自动跳过。

| 范围 | 取舍、依据与复查条件 |
|---|---|
| 宣传视频、官网素材 | 退出 `misc/intro-video/` 与 `misc/pr-assets/adopter-card-layout.png`。视频工程自带渲染脚本和包配置，示意图仅供已退官网使用。清理范围为 40 个 Git 文件共 468,962 字节，其中 1,064 字节的 LobeHub 许可原样保留在 `licenses/LOBE-ICONS-LICENSE`。按检出内容净减少 39 个文件、467,898 字节，不计规则与文档改动，不代表历史对象库或镜像缩小。恢复独立官网时再评估 |
| 测试配置、示例与数据 | 两套 Compose 均挂载 `misc/dex-config.yaml`，应用镜像复制 `dataset/samples/` 供评估服务读取，均纳入构建清单。保留 `internal/agent/skills/integration_test.go` 使用的示例及 `examples/mcp-demo/` 本机验证流程。其他演示和脚本逐项复核，不能按父目录删除 |
| Homebrew、Helm、Lite | 保留待复查。Lite 发布流程仍引用 Formula 更新脚本，更新作业受上游仓库条件限制。Helm 工作流执行 Chart 检查。先核实安装方、现有部署和升级替代方案，再退出分发 |
| SQLite、关系库、向量与检索后端 | SQLite 迁移、Lite 和数据库测试继续维护。保留 PostgreSQL 及 `internal/container/container.go` 注册的可选检索驱动。下线前核对存量数据、索引重建、权限与回退 |
| 六种语言、嵌入页、其他 IM | 保留 `frontend/src/i18n/index.ts` 的语言加载与 `frontend/vite.config.ts` 的嵌入构建入口。第三方渠道仍由服务端注册，核实宿主链接、渠道绑定、历史会话后再评估。小程序退出不影响微信和企业微信渠道 |
| SDK、独立 MCP、CLI 与内置帮助 | 客户端与 MCP 各有独立 CI，替换前对照鉴权及调用契约。CLI 默认 `octo-rag`，保留旧名称和配置兼容。有效产品文档统一沉淀到 `docs/product/`，由 `docs/octo_guides.go` 和 `internal/productdocs` 提供检索，旧指南链接保留映射兼容。不能恢复独立站点、桌面客户端或 DSH 构建 |

核对变更时运行 `python scripts/check_octo_identity.py`、`python scripts/test_octo_brand.py`、`python scripts/test_octo_modules.py`、`go test ./internal/productdocs`，并在 `cli/` 中运行 `go test ./internal/identity`。保留第三方署名、模块路径、协议名、上游工作流条件与历史配置。

### 迁移账本和批次

`config/octo_port.json` 固定历史比较窗口与人工决策，按完整上游 SHA 去重；日常只读核对时，用 `git show`、`git diff` 与 `python scripts/octo.py product check --base origin/main --json` 对照上游改动与本仓现状，完成后运行 `python scripts/octo.py verify`。

仅有退出路径可自动排除。混合提交不能整笔排除，逐项挑选共享修复并核对跨模块依赖。未知路径进入复核。按模块依赖、显式依赖与冲突面安排顺序；核查实际调用、权限、失败恢复和兼容性，并在 PR 与 `config/octo_port.json` 中记录完整来源 SHA、处理结论、依据与剩余范围。

### 历史回放和双库迁移

历史移植账本与批次回放脚本已随 Wave 1 治理精简退役；当前按需使用 `git show`、`git diff` 对照上游提交，并在移植涉及数据库迁移时按第 4 节成对递增 PostgreSQL 与 SQLite 迁移编号、在隔离双库环境验证升级。

## 1. 拿到上游的对象

上游的提交在本地的 `upstream` 远端里。没有这个远端时添加一次：

```bash
git remote add upstream https://github.com/Tencent/WeKnora.git
git fetch upstream --tags
```

## 2. 评估这一个提交

先看源提交触及的文件与改动内容，并与当前 `origin/main` 对比确认冲突面：

```bash
git show --stat <提交>
git show <提交>
git diff --stat origin/main...<候选>
```

只读核查本地已有对象，不改工作区、暂存区或分支。确认需要移植后，按第 1 节产品边界清单与下表分类逐项保护产品身份、迁移编号和 CI 设置。

| 分类 | 含义 | 处理 |
|---|---|---|
| `identity` | 产品身份文件 | 冲突时保留 Octo 一侧，不整体采用上游文件 |
| `migration` | 数据库迁移 | 重新编号，见第 4 节 |
| `workflow` | CI 配置 | 保留 fork 的守卫条件和工作流 |
| `fork-owned` | `VERSION`、`CHANGELOG.md` 等根文件和 fork 专属配置 | 保留 Octo 的版本 |
| `octo-modified` | Octo 也改过的上游文件 | 冲突时对照两边的意图，逐段合 |
| `octo-removed` | Octo 已删除的文件 | 保持删除，除非有明确理由恢复 |
| `octo-only` | Octo 相对基线新增的路径 | 检查上游是否新增了同名或等效实现 |
| `untouched` | 目标与分类基线相比没有路径变化 | 检查前置提交和实际冲突 |

确认 Octo 确实存在对应需求，再一并检查前置提交和上游测试。

## 3. 搬运

从最新的 `origin/main` 切出 `fix/upstream-<主题>` 或 `feat/upstream-<主题>`，然后：

```bash
git cherry-pick -x <提交>
```

`-x` 会在提交说明里记下来源提交。范围大时用 `git cherry-pick -x <起点>..<终点>`，但范围越大越接近整包合并，要逐个提交停下来评估。

不要做的事：

- `git merge upstream/main`。
- 用上游文件整体覆盖 `frontend/src/i18n/locales/`、`frontend/index.html`、`.github/workflows/` 或 `migrations/`。
- 为了让测试通过而删掉 Octo 的测试。

## 4. 冲突

- **`identity`**：保留 Octo 一侧，再把上游新增的文案键补进来。键要补齐，值用 Octo 的说法；六个语言文件都要过一遍。
- **`migration`**：上游在 v0.8.3 之后新增的迁移，编号会和 Octo 的撞。把文件改名为当前最大号加一，PostgreSQL 和 SQLite 成对添加，并在迁移文件开头的注释里写上游的原编号。`internal/database/migration_sqlite_versioned_schema_test.go` 里的期望版本和 [运维手册](../ops/runbook.md) 里的版本号要同步，`scripts/check_docs.py` 会核对这两处。
- **`workflow`**：保留 `github.repository == 'Tencent/WeKnora'` 守卫，以及 `octo-*.yml`、`docs-check.yml` 和 `client.yml`。
- **Octo 专属的包**（`internal/im/octo/`、`internal/octobusiness/`、`internal/octointegration/`、`deploy/octo/`）：以 Octo 为准。

## 5. 验证

跨多个主题检查合并结果时，`python3 scripts/ai_verify.py --all --base <起始提交>` 会按命令行长度分批运行 `gofmt -l`。每批单独报告，任意一批出现未格式化文件都会导致校验失败。

解决冲突后运行 `python3 scripts/octo_brand.py --base origin/main` 查看文件和行号。加 `--write` 可规范新增的界面文字、命令示例和产品说明。中文产品名使用业问 · Octo RAG，厂商使用秒针，英文入口使用 Octo RAG 和 Miaozhen。检查 `git diff` 后再暂存，提交时也可启用[自动处理](development.md#3-本地检查提交前)。

脚本按常见展示位置、命令和上下文匹配，不能判断每个专名的归属。必须保留 `github.com/Tencent/WeKnora` 模块路径、上游版权与来源、服务商产品名、协议字段、既有数据标识和兼容命令。新增例外要用具体片段补充正反向测试。

先跑两个守卫，任何一步不过都不开 PR：

```bash
python3 scripts/check_octo_identity.py   # 产品身份和 fork 专属配置没有被改回
python3 scripts/check_docs.py            # 断链、版本号、文档引用的数值
```

然后：

- CI 全绿。`Octo identity guard` 在每个 PR 上运行；`Octo scope isolation`、`Octo IM adapter`、`Octo draft visibility guard` 和 `App` 里的迁移加载测试按改动的路径运行。
- 行为按功能验证，参照[上线流程](../ops/release-procedure.md#按本次改动选查)。

自动化测试通过不等于行为没有变。

## 6. 记录

- 提交说明保留 `cherry picked from commit …`，标题按 Conventional Commits。
- PR 写明上游完整提交号、入口、采用范围和实际测试。用户能感知的变化按功能归入[更新日志](../../CHANGELOG.md#未发布)。逐提交记录保留在 Git 和 PR，不在日志中按移植批次另开标题。
- 合并后核对目标提交和工作树。仅计划上线时才按[上线流程](../ops/release-procedure.md)执行。

| 结论 | 需要留下的证据 | 维护方式 |
|---|---|---|
| 完整移植 | 来源提交、实际入口、正反向测试 | 复用上游实现，隔离 Octo 差异 |
| 已经等效 | 本仓实现位置、输入输出对照、权限和异常行为 | 不引入第二套实现 |
| 局部适配 | 已采用和仍缺的部分、原因、复查条件 | 只接所需入口，不让单个引用代表全部完工 |
| 暂不采用 | 不适用的产品前提或被替代的功能、重审条件 | 上游专有发布、品牌素材等无需长期复制维护 |
| 退役旧入口 | 调用方与存量配置、等效替代、迁移说明、回滚方式 | 先迁移使用方，再清理确认无人使用的代码，保留兼容入口和回归测试 |

核对时从界面或命令一直检查到路由注册、实际业务处理、存储和返回结果。上游只做了局部适配时，不能因一个测试文件、相同标题或提交说明中的 PR 号就宣称功能完整。

重写时在提交正文单独列出 `Tencent/WeKnora@<完整提交号>`。引用只用于定位。请勿把讨论中涉及的其他提交一起列为来源。

## 7. 进度在哪里查

先同步两个远端，再固定两个提交号比较，结合 `config/octo_port.json` 中的历史结论按需复核候选提交：

```bash
git fetch origin main
git fetch upstream main
git log --oneline --no-merges <上次截止提交>..upstream/main
git show --stat <候选提交>
```

- 每次核对用 `<上次截止提交>..upstream/main` 缩小范围，只关注对 Octo 有实际价值的修复或功能。
- 通过 `git show`、`git diff` 和实际测试核实候选提交的入口、权限、边界与等效实现，依第 6 节给出采用范围、实际入口与测试。提交号或路径重叠无法证明字段、条件分支和界面已完整接入。

例如，1.0.1 以 `ff44a4e2e` 为上游截止点，旧口径在 #384 时有 228 笔未匹配代码提交、#386 后有 226 笔，后续 108 个 PR 为当时的迁移记录；历史数字只用于定位批次。

### 判断该不该跟

数字只说明有多少，不说明值不值得。三件事决定优先级：

1. **它修的是不是我们会遇到的事。** 上游同时在修它自己新加的功能（例如只针对上游的发布或投稿流程），那类提交对没有那块功能的仓没有意义。
2. **它要不要引一整套架构。** 一个提交如果依赖上游后来新增的子系统，就不适合单独搬；要么整块搬，要么不搬。
3. **它碰的文件我们改过没有。** 用 `git show --stat <提交>` 与 `git diff` 先看冲突面，见第 2 节。

## 身份清单在哪

`scripts/check_octo_identity.py` 是产品身份的唯一清单：浏览器标题、品牌图片、六个语言入口和对应业务模块、问答助手的自我介绍、系统提示词，以及 fork 专属的配置，逐条列出。有意改产品名或标志时，在同一个提交里改代码和这份清单。

## 上游迁移提示词

复制下段，填入已在本地核对过的完整提交号。只有调查授权时止于预演。

> 从 Tencent/WeKnora 向 90le/octo-rag 选择性移植。遵守 [任务边界与交接](../../AGENTS.md#任务边界与交接) 与 `octo-upstream-port`。只读执行 `git show <提交>`、`git diff origin/main...<候选>` 并对照 `config/octo_port.json` 与 `config/octo_modules.json`，保留完整来源 SHA。
>
> 对照产品清单和现有入口，核查业务行为、权限、依赖与恢复路径。纯退出项按清单排除，混合提交只提取共享修复，缺证据或有冲突的条目保留待核。并行时各自声明写入范围；冲突交主代理协调，不以标题相同或局部补丁代替功能验收。
>
> 获准实施后按主题开独立 PR，注明取舍、证据、剩余范围和复查条件，并运行 `python scripts/octo.py verify`。由独立审查者核对目标提交与测试，主代理复核。分开报告提交、PR、功能和未验项。用户可见变化按功能合并到「未发布」，逐提交证据留在 Git 与 PR 中。任务不授予发布、部署、生产迁移或真实群外发权限。
