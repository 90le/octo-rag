---
name: octo-upstream-port
description: "把 Tencent/WeKnora 上游的修复或功能搬进业问 Octo 时使用：先评估碰撞分类，再逐提交 cherry-pick、重编迁移并跑身份与文档守卫。"
---

# 从上游移植改动

完整流程见 [从上游移植改动](../../../docs/workflow/upstream.md)。

## 1. 先评估碰撞与当前迁移号

```bash
git fetch upstream --tags
python3 scripts/upstream_gap.py --through upstream/main --local origin/main --audit --list
python3 scripts/upstream_touch.py --preview --local origin/main <提交或范围>
python3 scripts/ai_context.py --migrations
```

用 `--stdin --preview --json` 一次预演多笔候选。各候选独立对照同一目标，按实际依赖顺序移植后重新判断。区分文件树不变、可合并、冲突和无法判断四种状态。

记录两个完整提交号。批量移植再跑一次 `--strict-paths --json` 检查未触及的源文件，特别是已有同名文件的局部移植。PR 引用、标题和路径只用来定位，合入前核对真实入口与测试。

## 2. 按分类处理冲突

1. 从最新 `origin/main` 切分支 `fix/upstream-<主题>` 或 `feat/upstream-<主题>`，逐提交 `git cherry-pick -x <提交>`。
2. 冲突取舍规则：
   - `identity` / `fork-owned` / `octo-only`：保留 Octo 一侧（涉及 i18n 文案时保留 Octo 品牌并补全 6 个语言文件新增键）。
   - `workflow`：保留 `github.repository == 'Tencent/WeKnora'` 守卫，以及 `octo-*.yml`、`docs-check.yml`、`client.yml`。
   - `migration`：使用 `ai_context.py --migrations` 给出的下一对编号，PG 与 SQLite 成对添加并在文件头注释写明上游原编号，同步更新 `migration_sqlite_versioned_schema_test.go` 与 `docs/ops/runbook.md`。
   - `octo-modified`：对照两边意图逐段合并。

## 3. 严禁事项

- 严禁 `git merge upstream/main`；严禁整体覆盖 `frontend/src/i18n/locales/`、`frontend/index.html`、`.github/workflows/`、`migrations/`。
- 严禁为通过测试而删除或放宽 Octo 既有守卫测试。

## 4. 守卫验证与记录

解决冲突后用 `python3 scripts/octo_brand.py --base origin/main` 预览，再加 `--write` 统一产品展示。核对身份、六语文案、CLI 与技能示例，保留协议、上游署名、真实供应商与旧入口。检查 `git diff` 后再暂存。

```bash
python3 scripts/ai_verify.py
```

按[移植取舍](../../../docs/workflow/upstream.md#6-记录)从页面或命令核对到服务、存储与测试。对重复功能优先保留有兼容能力、授权完整且易维护的一套实现。保留来源完整 SHA，在 PR 逐项注明移植、等效、局部适配或不跟进的依据，明确剩余范围。用户可见变化在 `CHANGELOG.md` 的「未发布」按功能合并，不逐提交建标题。
