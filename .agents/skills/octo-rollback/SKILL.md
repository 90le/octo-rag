---
name: octo-rollback
description: "业问 Octo 生产回滚时使用：按本次迁移类型决定只回退镜像还是恢复到恢复点，以及各自步骤与禁止事项。"
---

# Octo 生产回滚

完整步骤见 [回滚流程](../../../docs/ops/rollback.md)。恢复生产数据或替换生产容器前，必须先获得维护者明确同意。

## 1. 先判定迁移类型

- **无迁移或仅纯新增**（加表/加列/加索引）：执行镜像回滚（停 app → 改回上一版镜像引用 → 重建容器 → 重载独立入口 Nginx 与 frontend Nginx → 跑回查清单）。
- **结构性迁移或改写了数据**（判断不了按结构性处理）：停 app 与同步/渠道 → 记录切流后新增写入 → 用切流前校验过的一致性恢复点恢复 PostgreSQL 及受影响的 Milvus/Neo4j/文件 → 恢复 Compose 与旧镜像 → 跑回查清单。

## 2. 禁止事项

- **禁止用 `down.sql` 当生产回滚**：改过编号的 Octo 迁移对应 down 脚本可能误删升级前对象和数据。
- **禁止执行 `docker compose down -v`**。
- **不依赖未演练的一次性脚本**：部署机上特定日期的回滚脚本必须先核对源码、备份版本与当前写入。
- **不指望迁移守卫兜底**：`AUTO_MIGRATE=false` 与独立 `migrate` 均绕过应用迁移守卫，回滚后必须人工核对 `schema_migrations` 与镜像匹配。

## 3. 收尾

- 区分运行环境回滚和代码撤销。保留已发布版本及其原始记录。若需撤销代码，从最新主线另开 revert PR，更新「未发布」中受影响的功能和操作说明，避免把已回退功能继续列为可用。

- 重载入口 Nginx 并执行 [上线流程](../../../docs/ops/release-procedure.md#回查) 全部回查项。
- 在 [发布记录](../../../docs/ops/releases.md) 追加回滚记录（时间、原因、回到的镜像与迁移版本），并按 [上线流程](../../../docs/ops/release-procedure.md#清理) 运行 `deploy/octo/release-clean.sh --config <环境配置文件>`（先 dry-run 再 `--apply`）清理回滚残留，再另行排查根因。
