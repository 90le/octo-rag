<!-- 标题遵循 Conventional Commits：`feat: ...`、`fix: ...`、`docs: ...`。一个 PR 只做一个主题。 -->

## 说明
<!-- 这个 PR 改了什么，为什么改。 -->

## 改动类型
- [ ] 缺陷修复
- [ ] 新功能
- [ ] 破坏性变更
- [ ] 文档
- [ ] 重构
- [ ] 性能
- [ ] 测试
- [ ] 配置 / 构建 / CI

## 用户影响与兼容

<!-- 从实际入口说明变化、仍可用的旧命令或链接、无权限和失败时的行为。纯内部改动可写“无用户可见影响”。 -->
<!-- 上游移植写完整来源 SHA、实际覆盖范围、等效或跳过项及理由。删除旧功能须列明替代、存量数据、迁移和回退。 -->

## 测试
<!-- 写明实际运行了什么。源码检查、自动化测试、隔离环境验收和真实环境验收是不同的结论，分开写；没做的写“未做”。 -->
- 源码与静态检查：
- 自动化测试：
- 隔离环境验收：
- 真实环境验收：

## 检查清单
- [ ] 已阅读[开发流程](https://github.com/90le/octo-weknora/blob/main/docs/workflow/development.md)，确认问题可复现或需求有依据，并复核了自动生成的改动
- [ ] 分支从最新的 `origin/main` 切出，命名为 `<type>/<主题>`（type 的取值见 `docs/workflow/development.md` 第 1 节；Dependabot 自己建的分支除外）
- [ ] 已运行 `python3 scripts/ai_verify.py`，全部本地门禁通过，并已列明交由 CI 验证的项
- [ ] `git diff --check origin/main...HEAD` 通过
- [ ] 改动的源文件已格式化（Go：gofmt、gofumpt）
- [ ] 改动涉及的包或组件的测试通过；本机跑不了的写明原因，以 CI 为准
- [ ] Go 改动的 lint 与 CI 一致：`golangci-lint run --new-from-merge-base=<base> ./...`，只看新增的行
- [ ] 新增或更新了覆盖本次改动的测试
- [ ] 用户可见改动已归入 `CHANGELOG.md`「未发布」，同分类同主题已合并，没有新增移植批次标题；如无需记录，已说明理由
- [ ] 文档已按 `AGENTS.md`“文件与文档”里的表同步；没有新增说明文件，临时内容只在 `.scratch/`
- [ ] 改动了文档、`VERSION` 或文档里引用的代码常量：`python3 scripts/check_docs.py` 通过
- [ ] 包含数据库迁移：PostgreSQL 与 SQLite 成对添加，编号接续当前最大号，说明里写出回滚方式
- [ ] 没有把凭据、内网地址、访问方式或新的生产拓扑标识写进已跟踪文档
- [ ] 移除或替换了已有工具、Skill 或开关：已给出替代覆盖、兼容、迁移和回滚的证据
- [ ] 破坏性变更已在说明里写清
- [ ] 合并方式为 merge commit，保留 PR 分支和完整头提交号供合并后核对本地分支

## 截图 / 录屏
<!-- 用户可见的界面改动必填 -->

## 上线
<!-- 合并不等于上线。上线按 `docs/ops/release-procedure.md` 执行，并在 `docs/ops/releases.md` 追加记录；尚未完成的验收登记到 `docs/ops/acceptance.md`。 -->
