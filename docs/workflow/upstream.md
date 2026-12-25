# 从上游移植改动

本文是将 Tencent/WeKnora（基线 v0.8.3）的修复或功能选择性搬进业问 Octo 的流程；Octo 处于独立演进与维护期，不做例行全量合入，也不执行 `git merge upstream/main`（见[开发流程](development.md#9-与上游的关系)）。Octo IM 协议与插件另按[官方仓库与更新流程](../../internal/im/octo/README.md#官方仓库与更新流程)核对。

## 1. 产品边界与上游对象核查

1. **检查模块归属**：先用 `python scripts/octo.py product check --paths <路径> --json`（或 `--base origin/main`）核对 `config/octo_modules.json`。纯退出路径可排除，混合提交须逐路径剥离并提取共享修复，待复查项不得直接丢弃。
2. **只读评估上游提交**：配置 `git remote add upstream https://github.com/Tencent/WeKnora.git && git fetch upstream --tags` 后，只读执行 `git show --stat <提交>`、`git show <提交>` 与 `git diff origin/main...<候选>` 评估冲突面，并结合 `config/octo_port.json` 记录的历史决策确认前置提交与等效实现。

| 分类 | 处理原则 |
|---|---|
| `identity` / `fork-owned` | 保留 Octo 产品身份、`VERSION`、`CHANGELOG.md` 与 fork 配置，冲突时补齐六语新增键并保持 Octo 文案 |
| `migration` | 按当前最大号成对重编 PostgreSQL（`000119+`）与 SQLite（`000037+`），同步 `expectedSQLiteMigrationVersion` 与[运维手册](../ops/runbook.md) |
| `workflow` | 保留 `github.repository == 'Tencent/WeKnora'` 守卫及 Octo 专属工作流 |
| `octo-modified` / `octo-only` | 对照两边意图逐段合并；优先复用共用实现、隔离 Octo 差异，不引入第二套实现 |
| `octo-removed` | 保持删除（如独立官网/小程序/桌面端/`docs/guides/`），除非有明确批准的恢复依据 |

## 2. 搬运、品牌与验证

从最新 `origin/main` 切出 `fix/upstream-<主题>` 或 `feat/upstream-<主题>`，对适用独立提交执行 `git cherry-pick -x <提交>`（禁止整体覆盖 `frontend/src/i18n/locales/`、`.github/workflows/` 或 `migrations/`，禁止为变绿放宽测试）。

解决冲突后执行品牌与双守卫检查，全部通过才可开 PR：

```bash
python3 scripts/octo_brand.py --base origin/main          # 预览；确认后加 --write 并核对 git diff
python3 scripts/check_octo_identity.py                    # 守卫产品身份、CLI/MCP 与 fork 配置
python3 scripts/check_docs.py                             # 守卫断链、版本、密钥防泄漏与文档事实
python3 scripts/ai_verify.py --all --base <起始提交>       # 综合静态自检
```

- 品牌替换须保留 `github.com/Tencent/WeKnora` 模块路径、上游版权署名、第三方专名、协议字段与兼容命令；`scripts/check_octo_identity.py` 为产品身份唯一清单，有意改动须同提交更新。

## 6. 记录

- 提交说明保留 `cherry picked from commit …`（重写时在正文单列 `Tencent/WeKnora@<完整提交号>`），PR 写明上游完整提交号、实际入口、采用/舍弃依据、未验项与回退方式；用户可见变化归入[更新日志](../../CHANGELOG.md#未发布)。
- 对照四类结论留证：**完整移植**（复用上游并隔离差异）、**已经等效**（不建第二套实现）、**局部适配**（仅接所需入口并注明剩余范围）、**暂不采用**（纯上游发布/品牌或已退出功能）、**退役旧入口**（核清调用方、存量数据与回退后再清理）。

## 7. 进度在哪里查

先同步远端并对比固定截止提交区间，结合 `config/octo_port.json` 复核候选价值（仅跟进修我们问题、不引入整套新架构、且值得处理冲突面的提交）：

```bash
git fetch origin main && git fetch upstream main
git log --oneline --no-merges <上次截止提交>..upstream/main
git show --stat <候选提交>
```

*注：历史移植账本与批次回放脚本已随 Wave 1 治理精简退役，日常按需以 `git show`/`git diff` 手动对照上游，并按[上线流程](../ops/release-procedure.md#按本次改动选查)验证真实行为。*

## 上游迁移提示词

> 从 Tencent/WeKnora 向 90le/octo-rag 选择性移植。遵守 [任务边界与交接](../../AGENTS.md#任务边界与交接) 与 `octo-upstream-port`。只读执行 `git show <提交>`、`git diff origin/main...<候选>` 并对照 `config/octo_port.json` 与 `config/octo_modules.json`，保留完整来源 SHA。
>
> 对照产品清单和现有入口，核查业务行为、权限、依赖与恢复路径。纯退出项按清单排除，混合提交只提取共享修复，缺证据或有冲突的条目保留待核。并行时各自声明写入范围；冲突交主代理协调，不以标题相同或局部补丁代替功能验收。
>
> 获准实施后按主题开独立 PR，注明取舍、证据、剩余范围和复查条件，并运行 `python scripts/octo.py verify`。由独立审查者核对目标提交与测试，主代理复核。分开报告提交、PR、功能和未验项。用户可见变化按功能合并到「未发布」，逐提交证据留在 Git 与 PR 中。任务不授予发布、部署、生产迁移或真实群外发权限。
