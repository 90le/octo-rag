---
name: octo-debug
description: "业问 Octo 系统化排障与缺陷根因定位 SOP。用户报告 Bug、同步卡住、检索搜不到、解析失败、IM 断连或沙箱异常时加载。"
---

# Octo 缺陷排查与根因定位 SOP

先按[任务边界与交接](../../../AGENTS.md#任务边界与交接)核对产品范围、证据和本次授权。

先用脱敏输入最小复现，再验证根因。HTTP 200 或单测通过不能证明真实业务已恢复。

## 1. 先定位故障域与权威入口

| 故障症状 | 先查位置 |
|---|---|
| 搜不到 / 误召回草稿 / 跨区越权 | `internal/application/service/knowledgebase_search*`、`internal/answerevidence/`、`internal/octointegration/` |
| Octo IM 不回复 / 重复回复 / 进度卡异常 | `internal/im/octo/`（`inbox.go`、`progress.go`、`adapter.go`）、`internal/im/octo_recovery.go` |
| 数据源同步卡住 / 僵死计划 / 未跳过未变文件 | `internal/datasource/connector/`、`internal/application/service/datasource_*.go`、`internal/application/service/stale_sync_runner.go` |
| 文档解析失败 / 旧版 Office / 网页导入异常 | `docreader/`（`office_process.py`、`archive_limits.py`）、`internal/infrastructure/docparser/` |
| IM 沙箱或文件投递失败 | `internal/sandbox/im_*.go`、`internal/application/service/im_sandbox_*.go`、`internal/octobusiness/file_delivery.go` |
| Agent 响应极慢 / 轮次膨胀 / 缓存命中低 / 假串行 | `internal/agent/`（`act.go`、`observe.go`、`compaction/`）、`internal/agent/tools/execution_policy.go`、`internal/sandbox/session_manager.go`；先按 Langfuse 与 `cache_hit_rate` 拆解 Thinking、输出、工具串行与沙箱 exec 占比（见[避坑铁律](../../../docs/workflow/development.md#10-工程避坑铁律与-agent-性能架构原则)） |
| 前端路由空屏 / 重复设置弹窗 / 状态不同步 | `frontend/src/router/index.ts`、`frontend/src/config/knowledgeOperationsRoute.ts`、`frontend/src/views/integrations/ops/` |
| Milvus / 向量检索异常 | 先检查 Milvus 与 etcd 容器健康（见 [日常维护](../../../docs/ops/maintenance.md#向量库milvus--etcd)），勿先重建索引 |

已知入口与精确报错直接用 `rg` 定位；涉及**跨模块调用链或陌生上下游**时，按 [Graphify 规范](../../../docs/workflow/development.md#graphify-代码导航) 核对图谱 commit 时效（过期再刷新）后用 `graphify path`/`explain` 追链路，并回读源码与测试。

## 2. 四步排障法

1. **收集完整事实**：保留精确报错、状态字段、迁移版本及最近相关变更（勿仅凭“搜不到”重建索引）。
2. **写最小复现**：优先在对应包内构造失败单测或离线复现用例（例如同步状态竞态、草稿过滤、权限边界）。
3. **验证根因与副作用**：改完后不仅跑修复用例，还要检查调用方与并行路径（如快路径是否写回时间戳、恢复清理是否误杀活任务）。
4. **收尾校验与记录**：
   ```bash
   python scripts/octo.py verify
   ```
   获准开展性能验证时用同一批输入对比修复前后耗时、输出与资源占用，重现失败时标出未验证范围。用户可见的修复并入 `CHANGELOG.md`「未发布 → 修复」的对应主题。需真实环境复核的事项记入 [验收台账](../../../docs/ops/acceptance.md)。
