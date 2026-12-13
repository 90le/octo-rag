---
name: octo-release
description: "业问 Octo 上线时使用：把已合入 main 的版本部署到生产的完整六步顺序（备份 → 迁移 → 切换 → 回查 → 记录 → 清理）和不能跳过的关口。"
---

# Octo 生产上线

完整步骤与唯一回查清单见 [上线流程](../../../docs/ops/release-procedure.md)，部署契约见 [构建与部署](../../../docs/ops/deploy.md)。

若任务只要求合并代码，保持 `VERSION`、标签和运行环境不变。准备正式版本时按[开发流程](../../../docs/workflow/development.md#维护更新日志)归档「未发布」，核对实际升级前提和相同版本的构建来源。打标签、发布和生产切换分别核对授权。

## 开始前必须确认

- **开发机不是生产主机**：访问方式、Compose 配置路径与容器名只在未入库的 `本地运维资料/` 中（索引见 [运维手册](../../../docs/ops/runbook.md#私有资料)）。拿不到就停止并向维护者索取，**严禁猜测路径或容器名**。
- **只上线已合入 `main` 且 CI 全绿的提交**：合并不等于上线。
- **授权边界**：Skill 只是流程不是授权。**切换生产、执行数据库迁移、向真实群发消息**每一次都必须先获得维护者明确同意。

## 六步关键关口（禁止跳过）

1. **上线前六项检查**：确认迁移类型（纯新增 vs 结构性）、按同提交构建镜像（改动 `docreader/` 或 `docker/Dockerfile.docreader` 时同步重建解析器）、隔离验证通过、**四条排空 SQL 通过**（若使用较窄切换条件须维护者同意）且上一版镜像仍在部署机。
2. **先备份并校验**：导出 `compose.before-<提交>.json`（0600）与 `pg-before-<提交>.sql.gz` 并跑 `gzip -t` + `sha256sum`，记录旧镜像 ID（涉及 Milvus/Neo4j/文件时同步做同点快照）。
3. **显式迁移**：生产保持 `AUTO_MIGRATE=false` 与 `AUTO_RECOVER_DIRTY=false`，使用独立 `migrate` 工具执行迁移并回读 `<版本>|f` 确认 `dirty = false`。
4. **最小范围切换与入口重载**：仅重建受影响容器，**严禁执行 `docker compose down -v`**；重建后**重载独立 Nginx 入口容器与 frontend Nginx**（有前端改动时新入口容器须继承全部网络、环境变量与端口并在返回 200 后再停旧容器）。
5. **回查与记录**：完成 9 项必查与对应选查，校验点不过立即停手并加载 `octo-rollback`；完成后追加 [发布记录](../../../docs/ops/releases.md)，未真实验收项记入 [验收台账](../../../docs/ops/acceptance.md)。
6. **发布后清理**：在部署机运行 `deploy/octo/release-clean.sh --config <环境配置文件>`（先不带 `--apply` 核对清单再 `--apply`），将结果写入发布记录的“清理”一行。
