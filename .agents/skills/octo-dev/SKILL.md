---
name: octo-dev
description: "业问 Octo 日常开发、功能修改、重构与 PR 交付标准闭环。接手开发任务、修改代码或提 PR 前加载。"
---

# Octo 日常开发与交付闭环

## 1. 启动前（防幻觉上下文）

1. 先运行实时上下文工具，获取当前版本、迁移号、改动触发的 CI 与子模块指南：
   ```bash
   python3 scripts/ai_context.py --summary
   python3 scripts/ai_context.py --impact
   ```
2. 根据改动路径加载对应子模块指南：`cli/AGENTS.md`、`frontend/AGENTS.md`、`docreader/AGENTS.md` 或 `internal/im/octo/AGENTS.md`。
3. 检查工作树状态；**严禁覆盖并行改动**；从最新 `origin/main` 切出 `<type>/<主题>` 分支，一个 PR 只做一个主题。

## 2. 实现与红线

- 代码与测试同改；禁止为了变绿删改或放宽既有测试。
- 严守 [架构与核心不变量](../../../docs/product/architecture.md#1-核心产品与安全不变量)：服务端鉴权、草稿不可入公共检索、未绑定不回退全库、沙箱独立开关、CLI exit-10 确认门禁。
- 如涉及数据库迁移，切换并加载 `octo-migration` 技能。

## 3. 提交前自检

产品文案按[本地检查](../../../docs/workflow/development.md#3-本地检查提交前)先预览 `python3 scripts/octo_brand.py --base origin/main`，对确认属于产品的文字加 `--write` 自动处理，再审阅改动。避免改动协议字段、上游署名、真实供应商和旧版入口。

```bash
python3 scripts/ai_verify.py
```

- 从实际入口核对现有实现。相同能力优先复用，专有差异放在已存在的扩展点，验证未注册、权限变化、取消和兼容路径。
- 按 `AGENTS.md` 同步表更新文档。用户可见变化按[更新日志规范](../../../docs/workflow/development.md#维护更新日志)归入「未发布」，同类同主题只写一条。临时笔记只放 `.scratch/`。
- PR 一律走 **merge commit**，禁止 squash 或 rebase。记下 PR 分支和完整头提交号，合并后按[分支收尾](../../../docs/workflow/development.md#合并后清理本地分支)核对、清理本次已合并分支。

## 4. 交付汇报（四层结论严格分离）

汇报必须分开写明：
1. **源码检查**：静态检查、文档与身份守卫结果
2. **自动化测试**：本机实跑通过项 vs 交由 CI 的项（如无 CGO 的 Go server 测试或前端构建）
3. **隔离环境验收**：是否执行及结果
4. **真实环境验收**：是否执行（未经实测一律写“未做”）
