# 从上游移植改动

本文是把 Tencent/WeKnora 的修复或功能搬进业问 Octo 的流程。Octo 的基线是上游 v0.8.3，之后没有合入过上游版本，也不做例行的全量合入，见 [开发流程](development.md#9-与上游的关系)。

搬之前先接受一个事实：Octo 在基线之上新增或改过上千个文件，而产品身份（产品名、标志、界面文案）是写死在代码里的。整包合并 `upstream/main` 必然大面积冲突，解决冲突时很容易把“业问”改回“WeKnora”。所以只按本文逐个提交搬。

## 1. 拿到上游的对象

上游的提交在本地的 `upstream` 远端里。没有这个远端时添加一次：

```bash
git remote add upstream https://github.com/Tencent/WeKnora.git
git fetch upstream --tags
```

## 2. 评估这一个提交

```bash
python3 scripts/upstream_touch.py <提交>            # 单个提交
python3 scripts/upstream_touch.py v0.9.0..v0.9.1     # 一个范围
```

报告把提交碰到的路径按风险分类：

| 分类 | 含义 | 处理 |
|---|---|---|
| `identity` | 产品身份文件 | 冲突时保留 Octo 一侧，不整体采用上游文件 |
| `migration` | 数据库迁移 | 重新编号，见第 4 节 |
| `workflow` | CI 配置 | 保留 fork 的守卫条件和工作流 |
| `fork-owned` | `VERSION`、`CHANGELOG.md` 等描述本仓库的根文件 | 保留 Octo 的版本 |
| `octo-modified` | Octo 也改过的上游文件 | 冲突时对照两边的意图，逐段合 |
| `octo-removed` | Octo 已删除的文件 | 保持删除，除非有明确理由恢复 |
| `octo-only` | 只在本仓库存在的路径 | 保留 Octo 的 |
| `untouched` | Octo 没改过 | 可以直接采用上游的 |

再看三件事：它依赖不依赖别的前置提交；它带的测试是否一起搬；它解决的问题在 Octo 里是否真的存在。上游的提交解决的是上游的问题，搬过来以后要在 Octo 的行为上重新确认。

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

**重写实现的移植也必须写下上游提交号。** 本仓移植时经常按自己的写法重写（换辅助函数、换测试），这时标题是移植者自己的，与上游对不上。写上 `cherry picked from commit <上游提交>` 或至少在正文里出现完整提交号，是[下一节](#7-进度在哪里查)能把它算作"已有"的唯一依据；不写，它就会永远留在"还缺"的清单里，下次又被当成待办重做一遍。

## 7. 进度在哪里查

Octo 1.0.1 核对到上游 `ff44a4e2e`。以该提交为截止点，#384 时有 228 笔代码改动未匹配，#386 后剩 226 笔。随后通过 108 个 PR 核对这 226 笔，209 笔合入对应改动，10 笔已有实现，3 笔保留 Octo 发布与投稿策略，4 笔只适配会话隔离、站点账号别名及其校验。功能取舍见[更新说明](../../CHANGELOG.md)。

以 `9b9a58a7d9` 为本地对比点，脚本仍显示 9 笔代码未匹配。它们已逐项复核，分别为解析器及 CI 注释和环境、已移除的调试预览、已升级的 zip 依赖和已有 Go 格式修复。未匹配数不能代替功能验收。复查本批次或查找新的上游改动可运行下列命令。

```bash
python3 scripts/upstream_gap.py                     # 还差多少
python3 scripts/upstream_gap.py --list              # 具体是哪些
python3 scripts/upstream_gap.py --since v0.9.1      # 只看某个标签之后
python3 scripts/upstream_gap.py --through ff44a4e2e --local 9b9a58a7d9 --list
```

默认拉取上游并比较当前 HEAD。使用 `--through` 时，工具直接读取本地已有的上游提交。用同一个截止提交复查本批次，可避免把期间上游新增的改动算入剩余范围。比较前先同步需要查看的本地远端跟踪分支。

它把分叉点（`v0.8.3`，`3e22822c1`）之后上游的每个非合并提交，与本地历届移植提交比对，以下三种记录用于定位已有移植，分段移植仍要核对代码和测试：

1. `git cherry-pick` 保留的标题在比较范围内唯一，或两边包含同一个提交。遇到重名提交时，需保留来源哈希或 PR 号。
2. 提交说明用独立的提交号或 `Tencent/WeKnora@<提交号>` 标明来源。工具会通过 Git 核实引用指向的对象，再与上游提交比对。
3. **提交说明引用了上游 PR 号**（`#6804` 这种）：上游标题末尾带 PR 号，重写时也常直接引用它。

不用 `git cherry` 是因为它只比补丁。本仓移植通常重写（换辅助函数、换测试），补丁比对会把重写过的移植永远算作缺失。

输出的数字各有含义，不要只看最后一个：

| 数字 | 含义 |
|---|---|
| `same subject as a local commit` | 原样摘入的移植 |
| `cited by a local commit message` | 重写实现的移植，靠提交号或 PR 号认出来 |
| `documentation only` | 只动了文档、`website-docs`、`swagger` 或语言文件，不影响行为 |
| `touching real code` | 未匹配到移植记录的代码变更 |

**这个数字不会归零，也不该拿它当目标。** 上游仍在按天提交，差距是一个会随两边节奏变化的量。它回答的问题是"现在有哪些上游提交在本仓没有对应实现"，用来决定下一批做什么，而不是衡量完成度。

一次移植前后各跑一次，差值就是这一批的进展。这个差值写进该批 PR 的说明即可，不需要另外维护一张手工清单——手工清单一定会与代码脱节，而脚本不会。

### 判断该不该跟

数字只说明有多少，不说明值不值得。三件事决定优先级：

1. **它修的是不是我们会遇到的事。** 上游同时在修它自己新加的功能（例如只针对上游的发布或投稿流程），那类提交对没有那块功能的仓没有意义。
2. **它要不要引一整套架构。** 一个提交如果依赖上游后来新增的子系统，就不适合单独搬；要么整块搬，要么不搬。
3. **它碰的文件我们改过没有。** 用 `scripts/upstream_touch.py <提交>` 先看冲突面，见第 2 节。

## 身份清单在哪

`scripts/check_octo_identity.py` 是产品身份的唯一清单：浏览器标题、品牌图片、六个语言入口和对应业务模块、问答助手的自我介绍、系统提示词，以及 fork 专属的配置，逐条列出。有意改产品名或标志时，在同一个提交里改代码和这份清单。
