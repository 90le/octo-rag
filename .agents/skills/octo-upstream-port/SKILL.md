---
name: octo-upstream-port
description: "把 Tencent/WeKnora 上游的修复或功能搬进业问 Octo 时使用：选择性迁移、冲突治理与独立复核。"
---

# 从上游移植改动

先按[任务边界与交接](../../../AGENTS.md#任务边界与交接)核对产品范围、证据和本次授权。

使用[上游迁移提示词](../../../docs/workflow/upstream.md#上游迁移提示词)固定范围。默认只读，先用 `git show` / `git diff` 对照上游改动与本仓现状。

1. 核对 `config/octo_modules.json` 与 `config/octo_port.json`。按功能检查现有入口、权限、依赖、等效实现及失败恢复。只有纯退出项可排除，混合提交逐路径提取共用修复。
2. 用 `git show <上游提交>` 与 `git diff origin/main...<候选>` 人工预演冲突与影响面，按[上游迁移流程](../../../docs/workflow/upstream.md)评估。冲突按两侧意图逐段合并，保留产品身份、六语新增键、渠道隔离及工作流守卫。迁移冲突交 `octo-migration` 按最新双库编号处理。
3. 实施时从最新 `origin/main` 切主题分支，适用的独立提交用 `git cherry-pick -x <提交>`。重写时保留 `Tencent/WeKnora@<完整提交号>`。禁止 `git merge upstream/main`、整体覆盖本地化或工作流及放宽测试。
4. 按 `octo-dev` 核对品牌、模块和测试。用 `octo-review` 独立复核目标提交，并在 PR 中记录来源、取舍与剩余范围；验证失败或部分适配不得以合并当作验收。
