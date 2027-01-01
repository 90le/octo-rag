---
name: octo-review
description: "业问 Octo 代码审查、PR 审核与安全审计清单。在审查他人 PR、合并前终审或用户要求严格审批代码/配置时加载。"
---

# Octo 严格审查与安全审计清单

复核 v1.4.0 时按 [冻结与证据](../../../docs/workflow/development.md#v140-冻结与证据) 追踪 D → U → 专项反例 → 任务 → PR → 同提交证据。对照目标分支查样本、断言与摘要变更。回放正常入口、停止竞争和错误去向，缺证、擅改门槛或误发列为阻断。 跨模块影响面与调用链复核按 [Graphify 规范](../../../docs/workflow/development.md#graphify-代码导航) 用 `graphify path`/`explain` 定位上下游，核实源码与测试；只读审查不刷新共享图。

审查协作时，核对普通消息实际进入主智能体，模型选择的成员与实际收件人一致，重新鉴权不重新选人。核对模型拒绝、无权限和取消时零新增外发。手工选人或只测适配器不能关闭入口验收。

先按[任务边界与交接](../../../AGENTS.md#任务边界与交接)核对产品范围、证据和本次授权。

独立复核时以本次提交的完整 SHA 为准，只读核对差异和测试，不替实现者修代码或修改账本。重新运行 `python scripts/octo.py verify`，先报告阻断项，附路径、影响、复现步骤和未验范围。复核期间提交变化时重新检查受影响部分。

1. **权限与多租户隔离**：所有接口、IM 工具与数据源读取是否在服务端实时核验租户、工作区、群/子区绑定及用户角色？是否误信了请求体/模型参数/`GROUP.md`/显示名？未绑定知识库时是否拒绝而非回退全库？
2. **草稿与删除语义**：公共 RAG 与父/邻段补全是否过滤未发布或停用文档？单次删除失败后文档是否回到可重试的「失败」态而非滞留「删除中」？删库前是否拦截仍在使用的绑定？
3. **沙箱、解析与 SSRF 防线**：IM 沙箱三开关是否独立且默认关闭？是否严格遵守 `PrepareIMSandboxTurn` → 产物持久化 → `SealIMSandboxTurn` 锁屏障？外部链接与存储路径是否防 SSRF / `storage://` 双重包装 / 路径穿越 / 符号链接逃逸？DocReader 是否维持非 root、seccomp 隔离与压缩包限额？
4. **CLI 与确认门禁**：修改 `cli/cmd/` 时是否保持破坏性写操作 exit-10 确认门禁（`ConfirmDestructive` / `ConfirmWrite`）及 MCP 授权边界（员工检索仅列库与检索，普通对话可能创建会话）？
5. **公开仓库 zero-leak 边界**：是否出现凭据、内网 IP、特定生产主机名/WSL 发行版/端口/服务器目录、内部测试 Bot 昵称或 `deploy/octo/compose.env`？
6. **数据库迁移一致性**：PG 与 SQLite 是否成对递增？`expectedSQLiteMigrationVersion` 与 `docs/ops/runbook.md` 是否同步？`AUTO_MIGRATE=false` 与 `AUTO_RECOVER_DIRTY=false` 基线是否未被破坏？
7. **Lint 与测试真实性**：Go 改动是否跑过 `golangci-lint run --new-from-merge-base=<base> ./...` 且注意了 CI `3/50` 条截断？是否有“为变绿而删测试或放宽阈值”的作弊行为？
8. **文档、身份与四层汇报**：新增文案（`octo_brand.py`）、产品身份与 fork 守卫（`check_octo_identity.py`）、断链/版本/密钥防泄漏与文档事实（`check_docs.py`）、`CHANGELOG.md` 是否按用户影响并入「未发布」？有无重复分类、批次标题和遗漏的升级前提？是否独立核对上游入口和实际行为，保留兼容、替代与回退证据？是否把源码检查、单测、隔离验收与真实验收分开汇报？
9. **长任务稳定性、并发与性能防回归**：对照[工程避坑铁律与 Agent 性能架构原则](../../../docs/workflow/development.md#10-工程避坑铁律与-agent-性能架构原则)核查是否引入以下阻断项：把审计完备性/字节哈希误做成 `scope_revoked` 闸门；高频回写大 JSON 列或用 `context.WithoutCancel` 吞掉取消信号；纯文本路径误唤醒沙箱或在单次工具调用中重复执行冗余 `docker exec`；重序列化历史工具参数或中途变动 `tools` 列表破坏 Prefix Cache；用自然语言正则接管路由/进展判断；把无冲突只读/按路径加锁写工具误置为全局串行屏障；或缺少真实端到端前后对照数据即宣称提速生效。
