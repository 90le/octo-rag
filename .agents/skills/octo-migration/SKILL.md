---
name: octo-migration
description: "业问 Octo 新增、修改或审查数据库迁移时必载。涉及 migrations/versioned/、migrations/sqlite/ 或 schema 变更时使用。"
---

# Octo 数据库迁移 SOP

先按[任务边界与交接](../../../AGENTS.md#任务边界与交接)核对产品范围、证据和本次授权。

## 1. 获取真实编号（禁止猜编号）

```bash
python3 scripts/ai_context.py --migrations
```

Octo 从 PostgreSQL `000119`、SQLite `000037` 起编，必须**严格成对递增**（同一变更同时创建 PG 与 SQLite 的 `.up.sql` 和 `.down.sql`）。

## 2. 必须同步的文件清单

1. `migrations/versioned/<next_pg>_<name>.up.sql` 与 `.down.sql`
2. `migrations/sqlite/<next_sqlite>_<name>.up.sql` 与 `.down.sql`
3. `internal/database/migration_sqlite_versioned_schema_test.go`：更新 `expectedSQLiteMigrationVersion`
4. `docs/ops/runbook.md`：更新 PostgreSQL 最新迁移版本号（`**<pg>**`）与 SQLite 版本常量描述（`当前是 <sqlite>`）

## 3. 迁移安全红线

- **判定迁移性质**：明确标注「纯新增（加表/加列/加索引）」还是「结构性（改列/改约束/改写数据）」，并说明与旧版应用镜像的兼容性。
- **严禁把 `down.sql` 当生产回滚**：Octo 迁移在碰撞/重编号场景下，down 脚本可能误删升级前已存在的对象；结构性迁移只能恢复切流前的一致性恢复点。
- **生产开关基线**：生产与 Compose 模板固定保持 `AUTO_MIGRATE=false` 与 `AUTO_RECOVER_DIRTY=false`，由独立 `migrate` 工具显式执行并回读 `schema_migrations`。
- **上游移植碰撞**：移植 Tencent/WeKnora v0.8.3 之后的迁移时，重新编号到当前最大号加一，并在 SQL 文件头注释中写明上游原编号。

在 PR 标出旧版读写兼容、数据影响和恢复条件。影响升级的变化写在「未发布」对应功能下，准备版本时把升级前提移到该版开头。编写迁移不代表获准执行生产迁移。

## 4. 验证

```bash
python scripts/octo.py verify
```

在隔离环境分别从空库和上一版脱敏副本升级，核对数据、版本、dirty 状态与恢复点。不得用生产库演练。确认 PR 触发并全绿通过 CI 作业 **`Octo compose smoke`**（空库从零迁至最新并校验 `dirty = false`）与 **`Octo scope isolation`**。
