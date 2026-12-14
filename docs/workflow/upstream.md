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
| SDK、独立 MCP、CLI 与内置帮助 | 客户端与 MCP 各有独立 CI，替换前对照鉴权及调用契约。CLI 默认 `octo-rag`，保留旧名称和配置兼容。上游帮助正文迁到 `docs/guides/`，由 `embed.go` 和 `internal/productdocs` 提供检索，旧指南链接保留。不能恢复独立站点、桌面客户端或 DSH 构建 |

核对变更时运行 `python scripts/check_octo_identity.py`、`python scripts/test_octo_brand.py`、`python scripts/test_octo_modules.py`、`go test ./internal/productdocs`，并在 `cli/` 中运行 `go test ./internal/identity`。保留第三方署名、模块路径、协议名、上游工作流条件与历史配置。

### 迁移账本和批次

统一入口为 `python scripts/octo.py upstream`，后接 `status`、`plan`、`preview`、`verify`、`report` 或 `duplicates`。例如 `python scripts/octo.py upstream preview --local origin/main --json <提交或范围>`。预演发现冲突、验证仍有未决项时均返回 1，必须读取结果核对冲突或未决原因。明确写入须使用 `plan --write`。

`config/octo_port.json` 固定比较窗口和人工决策，按完整上游 SHA 去重。首次获取所需 Git 对象后在仓库根目录执行。日常只读，换批次时显式传入新边界。三个命令使用相同的审计、模块归类和三方预演。默认查看账本保存的窗口，历史窗口不代表上游现况。

```bash
python scripts/octo_port.py status
python scripts/octo_port.py plan --since <起点> --through upstream/main --local origin/main --json
python scripts/octo_port.py report --json
python scripts/octo_port.py duplicates frontend/src/views/knowledge/wiki/WikiBrowser.vue
```

查看 `commits` 的 `keep`、`retired`、`unknown`、`module_dependencies`、`candidate_prs` 和 `preview`。仅有退出路径可自动排除。混合提交不能整笔排除，逐项挑选共享修复并核对跨模块依赖。未知路径进入复核。只有相同提交或来源 SHA、可定位合入 PR、无审计缺口且预演文件树不变时才自动统计提交覆盖。路径候选与重复提示不授权删除，仍需对照实际调用、权限、失败恢复和兼容性。按模块及此前依赖、显式依赖和冲突安排批次。`batches` 每层可并行复核，`blocked` 需处理冲突、证据、依赖或人工取舍。范围外依赖不会被视为已完成，必要时扩大起点。

人工结论用 JSON 数组，每项包含 `sha`、`status`、`reason`，其余字段参照账本示例。`depends_on` 填先决提交完整 SHA。`feature` 仅在确认同一功能后复用。先运行 `plan --decisions <文件> --json`，检查无误后同一命令追加 `--write` 原子更新。重新导入相同决策不会重复统计。修改已有记录须显式提供整条记录和 `--replace`。关闭项需要证据与复查条件，完整移植与适配还须提供目标版本已合入的 Octo PR；部分适配须填写剩余范围。缺证据的等效结论进入复核。

`verify --json` 返回 0 表示窗口已闭合，1 表示仍有待决，2 表示输入或 Git 处理失败。`remaining` 统计未闭合提交，不能当作缺失功能数。功能数只含已人工归组的条目，未归组数、上游 PR 和关联 Octo PR 分开列出。工具不会自动生成补丁、创建 PR 或验证真实业务。

### 历史回放和双库迁移

T0702 用两组互补样本。运行 `python scripts/test_octo_port.py MixedReplay` 在独立临时仓库创建四笔变更，覆盖新功能、混合修复、品牌和纯退出项。只提取保留路径，检查品牌修正、模块守卫与合入记录，重复规划应无待办。设置下述历史开关后，运行 `python scripts/test_octo_replay.py HistoricalReplay.test_mixed_product_boundary`，核对冻结的六笔上游变更。加密修复须保留共用代码并排除桌面入口，MCP 指南须规范产品名并保留协议字段。真实历史仅生成两次只读计划，冲突和部分适配保持待核，不回写现行账本。

`python scripts/octo_replay.py hotspots` 对照两个已冻结批次的冲突热点，`python scripts/octo_replay.py replay` 复演增量窗口并检查重复、误跳和遗漏，`python scripts/octo_replay.py migration dacb9c2643 --local v1.0.1` 预览双库编号映射。命令输出 JSON，不直接改工作区或执行数据库操作。混合提交和缺失配对须人工拆分，禁止改写已发布迁移。

历史用例需本地包含对应 Git 对象。设置 `OCTO_REPLAY_HISTORY=1` 后运行 `python scripts/test_octo_replay.py` 和 `python scripts/test_octo_replay_db.py`。后者默认用内存 SQLite，可另指定 `OCTO_REPLAY_PG_BIN` 为 PostgreSQL 工具目录来启动独立临时实例。仅验证固定哈希样本和最小租户表的升级，不替代实际数据备份和整库演练。

## 1. 拿到上游的对象

上游的提交在本地的 `upstream` 远端里。没有这个远端时添加一次：

```bash
git remote add upstream https://github.com/Tencent/WeKnora.git
git fetch upstream --tags
```

## 2. 评估这一个提交

先看源提交触及的文件。需要判断冲突时，加上 `--preview` 做只读三方预演。多个候选分别对照同一个本地提交，不会依次叠加。

```bash
python3 scripts/upstream_touch.py <提交>
python3 scripts/upstream_touch.py --preview --local origin/main <提交1> <提交2>
python3 scripts/upstream_touch.py --preview --json <起点>..<终点>
git rev-list --no-merges <起点>..<终点> | python3 scripts/upstream_touch.py --stdin --preview --json
```

- 单个提交以它的唯一父提交为三方基线。`A..B` 只预演从 A 到 B 的净变化。逐项复核长清单时，用 `--stdin` 每行读入一个提交或范围。移植了前置改动后，再对新目标重新预演。
- `--local` 默认取 `HEAD`。`--baseline` 默认取 `v0.8.3`，只用于对照 Octo 路径变化。工具只读本地已有对象，在临时裸仓库中写入预演结果，不改工作区、暂存区、分支或原仓库对象库。
- `--json` 保留完整的 `baseline`、`local_tip`、每项的 `sha`、`base`、路径分组 `groups` 和所选预演结果 `preview`。复查时用这些完整提交号替换分支名。文本模式用 `--quiet` 看计数和结论，用 `--all` 展开路径。

| 预演状态 | 如何处理 |
|---|---|
| `clean` | 可直接合并，仍需核对依赖、守卫和行为测试 |
| `unchanged` | 合并后的文件树与目标相同，结合第 6 节复核功能等效性 |
| `conflict` | 按 `preview.conflicts` 检查实际冲突路径，结合下表处理 |
| `unknown` | 查阅 `preview.reason`。多父提交须明确指定 `父提交..合并提交`，缺父提交或 Git 不支持显式合并基线时先补齐条件 |

预演全部可合并或文件树不变时退出码为 `0`，有冲突为 `1`，存在无法判定项或输入错误为 `2`。无效引用会直接报错。预演采用 Git 内置合并行为，不运行本机自定义合并驱动。实际移植还需考虑工作区状态和项目配置。

路径分类使用当前脚本配套的身份清单。即使预演没有冲突，也要保护产品身份、迁移编号和 CI 设置。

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

先同步两个远端，再固定两个提交号比较。默认不提供 `--through` 时会自动拉取上游，并用当前 `HEAD` 作为本地版本。要复现历史结果，使用两端的完整提交号替代下面的分支名。

```bash
git fetch origin main
git fetch upstream main
python3 scripts/upstream_gap.py --through upstream/main --local origin/main --audit --list
python3 scripts/upstream_gap.py --through upstream/main --local origin/main --strict-paths --json
```

- 每次迁移用 `--since <上次的上游截止提交>` 缩小范围。只查看新提交不能发现旧移植中尚未接入的功能。定期对全部历史做一次复查。
- 默认模式核对同一提交、可解析的来源提交号和两边唯一的标题。仅 PR 号相同、标题重名或缺少对应记录的提交都进入复核清单。
- `--audit` 追加检查新增实现文件缺失、所引提交只碰到测试或没有重叠实现路径等情况。批量或跨模块移植用 `--strict-paths` 进一步检查未覆盖的现有源文件。文件移动、等效重写和保留的 Octo 实现也可能被列出。
- `--list` 列出待复核的代码提交和本地证据。`--json` 还包含固定的起止点、空提交、文档与语言变动、涉及路径和各条复核理由。`uncovered_sources` 中的文件未被对应本地提交覆盖，且两端的最终内容或模式有差异。
- 通过 `git show` 和 `scripts/upstream_touch.py` 检查候选，依第 6 节给出采用范围、实际入口与测试。提交号或路径重叠无法证明字段、条件分支和界面已完整接入。复核数与缺失功能数分开报告。

例如，1.0.1 以 `ff44a4e2e` 为上游截止点，旧口径在 #384 时有 228 笔未匹配代码提交、#386 后有 226 笔。后续 108 个 PR 是当时的迁移记录。旧工具会把正文里顺带提及的 PR 号当作已移植，因此这些历史数字只用于定位批次。

### 判断该不该跟

数字只说明有多少，不说明值不值得。三件事决定优先级：

1. **它修的是不是我们会遇到的事。** 上游同时在修它自己新加的功能（例如只针对上游的发布或投稿流程），那类提交对没有那块功能的仓没有意义。
2. **它要不要引一整套架构。** 一个提交如果依赖上游后来新增的子系统，就不适合单独搬；要么整块搬，要么不搬。
3. **它碰的文件我们改过没有。** 用 `scripts/upstream_touch.py <提交>` 先看冲突面，见第 2 节。

## 身份清单在哪

`scripts/check_octo_identity.py` 是产品身份的唯一清单：浏览器标题、品牌图片、六个语言入口和对应业务模块、问答助手的自我介绍、系统提示词，以及 fork 专属的配置，逐条列出。有意改产品名或标志时，在同一个提交里改代码和这份清单。

## 上游迁移提示词

复制下段，填入已在本地核对过的完整提交号。只有调查授权时止于预演。

> 从 Tencent/WeKnora 向 90le/octo-rag 选择性移植。遵守 [任务边界与交接](../../AGENTS.md#任务边界与交接) 与 `octo-upstream-port`。只读执行 `python scripts/octo.py upstream plan --since <上次截止> --through <上游截止> --local <本仓主线> --json`，保留返回的 `window` 和完整来源 SHA。
>
> 对照产品清单和现有入口，核查业务行为、权限、依赖与恢复路径。纯退出项按清单排除，混合提交只提取共享修复，缺证据或有冲突的条目保留待核。按 `batches` 分工，各自声明写入范围；`blocked` 交主代理协调，不以标题相同或预演成功代替功能验收。
>
> 获准实施后按主题开独立 PR，注明取舍、证据、剩余范围和复查条件。由独立审查者核对目标提交与测试，主代理复核后更新账本。在相同窗口用 `python scripts/octo.py upstream verify --json` 与 `python scripts/octo.py upstream report --json` 复查，窗口未保存时显式重传边界。分开报告提交、PR、功能和未验项。用户可见变化按功能合并到「未发布」，逐提交证据留在 Git、PR 与账本。任务不授予发布、部署、生产迁移或真实群外发权限。
