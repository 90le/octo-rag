---
name: octo-dev
description: "业问 Octo 日常开发、功能修改、重构与 PR 交付标准闭环。接手开发任务、修改代码或提 PR 前加载。"
---

# Octo 日常开发与交付闭环

实施 v1.4.0 时按 [冻结与证据](../../../docs/workflow/development.md#v140-冻结与证据) 追踪 D → U → 专项反例 → 任务 → PR → 同提交证据。先固定失败样本，分别报告技术完成、业务放行及尚未验证的目标。 单模块精确检索直接用 `rg` 与 `octo.py impact`；跨模块调用链与影响面评估按 [Graphify 规范](../../../docs/workflow/development.md#graphify-代码导航) 用 `graphify path`/`explain` 定位上下游并核实源码与测试。图谱采用查前按需刷新（仅在查图发现过期或合入大型跨模块重构后由主工作区串行更新），不再每次小改动收尾必刷。

开发协作能力时，先从真实入口追到主智能体选择工具、成员返回证据与唯一交付。保留权限、预算和回执校验。禁止以标点、固定动词或前置分类器接管普通问题。以同一目标的不同问法和不同目标的相似问法做对照。

先按[任务边界与交接](../../../AGENTS.md#任务边界与交接)核对产品范围、证据和本次授权。

Octo IM 协议、插件和渠道技能维护先查[官方仓库与更新流程](../../../internal/im/octo/README.md#官方仓库与更新流程)，沿用固定提交、能力边界和分层验证。

按改动路径加载子模块规范。从最新 `origin/main` 切出 `<type>/<主题>`，一个 PR 只做一个主题。从界面或命令追到服务和存储，复用已有扩展点，覆盖未注册、撤权、取消和旧入口。

- 按[核心不变量](../../../docs/product/architecture/overview.md#1-核心产品与安全不变量)同步代码和测试。服务端鉴权，草稿不可入公共检索，未绑定不回退全库，沙箱独立开关，CLI 保留 exit-10 确认。涉及数据库时加载 `octo-migration`。
- 涉及 Agent 引擎、工具并发、上下文/缓存、沙箱或 IM 控制面时，先核对[工程避坑铁律与 Agent 性能架构原则](../../../docs/workflow/development.md#10-工程避坑铁律与-agent-性能架构原则)：守住文档级单调权限、热列/异步解耦与 `ctx` 取消穿透、Zero-Docker 与 `/workspace/tmp/` 隔离、Prefix Cache 保真、Spec-First/批处理优先及结构化信号路由；性能与快路径改动须附改前/改后真实端到端 Trace 对照（耗时、轮次、`cache_hit_rate`、并发率）。
- 新增产品文案先用 `python scripts/octo.py brand check --base origin/main` 预览，确认后再用 `brand fix`，复查协议、真实供应商、署名与旧入口。文档按根规范同步，用户影响按功能归入「未发布」，禁止为通过检查而放宽测试。
- 遵守[PR 收敛与复审护栏](../../../docs/workflow/development.md#pr-收敛与复审护栏)，单 PR 复审返工最多 2 轮。推送前对改动包跑完整无过滤单测，并发或锁加 `-race`，接口、结构体或 Swagger 注解变更须重新生成 Swagger 并通过 `go test ./docs/...`。推送后等 CI 全部结束，禁止中途取消。
- 运行 `python scripts/octo.py verify`。经 PR 以 merge commit 合入，核对完整头提交和主线，再按[分支收尾](../../../docs/workflow/development.md#合并后清理本地分支)处理。未要求发布时不改版本、不打标签、不部署。
