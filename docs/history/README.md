# 历史归档

本目录只存放冻结的历史文件：保留原内容作为依据，不再更新，现行文档也不把它们当作现状的出处。需要查“当时为什么这样做、验收过什么”时再来这里。

现行文档在上一层：[文档索引](../README.md)。

## 文件

| 文件 | 内容 | 冻结时间 | 原位置 |
|---|---|---|---|
| [OCTO-STATUS.md](OCTO-STATUS.md) | 2026-09-15 至 2026-12-05 的逐次发布与验收记录，按日期倒序 | 2026-12-05 | 仓库根目录 |
| [OCTO-PLAN.md](OCTO-PLAN.md) | 截至 2026-09-28 的实施计划与执行顺序 | 2026-12-05 | 仓库根目录 |
| [roadmap-v1.x-archive.md](roadmap-v1.x-archive.md) | 从 `docs/roadmap/octo-rag/progress.json` 迁出的 198 项已完成（`completed`）历史任务记录（`T0000`–`T0710`） | 2026-12-25 | `docs/roadmap/octo-rag/progress.json` |
| [CHANGELOG-upstream.md](CHANGELOG-upstream.md) | 上游 Tencent/WeKnora 截至 v0.8.3 的变更记录 | 2026-12-05 | 根目录 `CHANGELOG.md` |
| [release-v0.8.3-audit.md](release-v0.8.3-audit.md) | 上游 v0.8.3 发布时的文档整理记录 | 2026-12-05 | `docs/` |
| `prototypes/knowledge-ops-v2.html` | 知识运营工作台早期原型稿 | 2026-12-05 | `docs/prototypes/` |

## 旧文件名对照

正文里出现的顶层 `OCTO-*.md` 是 2026-12-05 文档重组前的文件名。它们的内容已并入下列现行文档：

| 旧文件 | 现在的位置 |
|---|---|
| `OCTO-REQUIREMENTS.md` | [架构与核心不变量](../product/architecture/overview.md#1-核心产品与安全不变量) |
| `OCTO-SOURCES.md` | [数据源与来源读取](../product/datasources.md) |
| `OCTO-SETUP.md` | [配置指南](../product/configuration.md) |
| `OCTO-OPERATIONS.md`、`OCTO-UX.md` | [知识运营工作台](../product/knowledge-ops.md) |
| `OCTO-DEPLOYMENT.md`、`OCTO-BUILD.md` | [构建与部署](../ops/deploy.md) |
| `OCTO-STATUS.md`、`OCTO-PLAN.md` | 本目录（已冻结） |

## 使用约定

- 归档文件里的链接已重新指向现行位置；指向后来被删除的代码文件的链接保持原样。
- 文中的“当前”“下一步”“待实现”等都指写作当时，不能当作现状。
- 生产环境的现状在 [运维手册](../ops/runbook.md)，最近的上线在 [发布记录](../ops/releases.md)，尚未完成的验收在 [验收台账](../ops/acceptance.md)。
- 不要向本目录追加新内容，也不要新建顶层 `OCTO-*.md`。
