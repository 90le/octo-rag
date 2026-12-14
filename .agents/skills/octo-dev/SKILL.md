---
name: octo-dev
description: "业问 Octo 日常开发、功能修改、重构与 PR 交付标准闭环。接手开发任务、修改代码或提 PR 前加载。"
---

# Octo 日常开发与交付闭环

先按[任务边界与交接](../../../AGENTS.md#任务边界与交接)核对产品范围、证据和本次授权。

Octo IM 协议、插件和渠道技能维护先查[官方仓库与更新流程](../../../internal/im/octo/README.md#官方仓库与更新流程)，沿用固定提交、能力边界和分层验证。

按改动路径加载子模块规范。从最新 `origin/main` 切出 `<type>/<主题>`，一个 PR 只做一个主题。从界面或命令追到服务和存储，复用已有扩展点，覆盖未注册、撤权、取消和旧入口。

- 按[核心不变量](../../../docs/product/architecture.md#1-核心产品与安全不变量)同步代码和测试。服务端鉴权，草稿不可入公共检索，未绑定不回退全库，沙箱独立开关，CLI 保留 exit-10 确认。涉及数据库时加载 `octo-migration`。
- 新增产品文案先用 `python scripts/octo.py brand check --base origin/main` 预览，确认后再用 `brand fix`，复查协议、真实供应商、署名与旧入口。文档按根规范同步，用户影响按功能归入「未发布」，禁止为通过检查而放宽测试。
- 运行 `python scripts/octo.py verify`。经 PR 以 merge commit 合入，核对完整头提交和主线，再按[分支收尾](../../../docs/workflow/development.md#合并后清理本地分支)处理。未要求发布时不改版本、不打标签、不部署。
