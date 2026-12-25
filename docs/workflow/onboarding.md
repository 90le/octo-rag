# 上手指南

给第一次接手业问 Octo 的人或 AI：从一台新机器到提交第一个 PR，以及接手运维时要知道的边界。规则的入口是根目录的 `AGENTS.md`，文档的索引是 [docs/README.md](../README.md)，本文不重复它们。

## 1. 这是什么

业问 Octo 是在 Tencent/WeKnora v0.8.3 上二次开发的企业知识问答产品，模块路径仍是 `github.com/Tencent/WeKnora`，处于维护期。按顺序读三样：

1. 根目录的 `AGENTS.md`：硬规则，以及按任务该读哪份文档。
2. [架构](../product/architecture.md)：业务链路、代码分布、改动去哪里找。
3. [开发流程](development.md)：分支、提交、PR、CI、合并。

## 2. 新机器准备

| 需要 | 说明 |
|---|---|
| Git | — |
| GitHub CLI（`gh`） | 仓库设置、PR 和 CI 都用它 |
| Python 3 | 仓库里的检查脚本只用标准库。Windows 上没有 `python3` 命令时用 `python`，Git 钩子会自己找可用的那个 |
| Go | 版本以 `go.mod` 为准 |
| Node 与 npm | 版本以 `.github/workflows/frontend.yml` 为准 |
| golangci-lint（可选） | 版本以 `.github/workflows/go-lint.yml` 为准 |

```bash
git clone https://github.com/90le/octo-rag.git
cd octo-rag
gh auth login
python3 scripts/check_docs.py && python3 scripts/check_octo_identity.py
```

两条检查在刚克隆的仓库上必须通过。不通过就先弄清原因，不要开始改动。

要移植上游改动时再添加上游远端，见 [从上游移植改动](upstream.md)。

要在本机把 Octo 跑起来做开发，按根目录 README 的“本地开发”来：先执行 `cp .env.example .env && ./scripts/dev.sh start` 只起数据库等基础设施（裸 `./scripts/dev.sh` 只打印帮助），app 和前端在本机运行。`./scripts/start_all.sh` 和根目录的 `docker compose up` 默认拉上游发布的镜像，起来的是上游 WeKnora，不是 Octo。

### Git 钩子装不装

`./scripts/install-git-hooks.sh` 把 `scripts/git-hooks/` 设为钩子目录。提交前它跑空白检查、对暂存 Go 文件自动 `gofmt -w` 并重新暂存、文档检查和身份检查（读取工作区），本机装有 `golangci-lint` 时也会执行增量 lint；推送前按 PR 改动跑 `app`（vet、test、编译检查，不遗留二进制产物）、`client/`、`cli/` 和 `frontend/` 检查。

- 能在本机完整编译和测试的环境（Linux、WSL，或装了 C 编译器的机器）建议装。
- **Windows 上没有 C 编译器，或内存不够跑前端构建的机器不要装。** 不仅推送前的 Go/前端构建会失败，若装了 `golangci-lint`，提交前也会因缺少 CGO 被卡住。这类机器以 CI 为准，提交前手动运行上面两条检查。
- 已经装了，某一次要跳过：`SKIP_HOOKS=1 git commit` 或 `SKIP_HOOKS=1 git push` 跳过整条钩子。`HOOK_SKIP_TEST=1 git push` 只跳过测试，构建和前端检查照跑，所以救不了上一条说的那种机器。

## 3. 第一次改动

从最新的 `origin/main` 切分支，改完提交、开 PR、等检查全绿、用 merge commit 合并。一个任务从接需求到上线、交接的完整顺序在 [开发流程](development.md) 第 0 节。

`main` 受保护：改动只能经 PR 进入，直接推送会被拒绝；`Docs check` 和 `Octo identity guard` 两项通过才能合并，管理员也不例外。仓库设置里只允许 merge commit。

## 4. 本机与仓库的边界

仓库是公开的，也是接手者唯一能确定拿到的东西。判断一样东西放哪，问三个问题：

1. **换一套环境，它还成立吗？** 成立就进仓库，不成立就留在本机。
2. **它泄露了，会不会让人接触到某一套系统？** 会（地址、账号、口令、访问方式、拓扑）就留在本机。
3. **没有它，别人能在自己的环境里构建、测试、部署、理解 Octo 吗？** 需要就进仓库，把取值换成变量或占位符。

| 类别 | 放哪 | 例子 |
|---|---|---|
| 产品代码、测试、CI | 仓库 | `internal/`、`frontend/`、`.github/workflows/` |
| 与环境无关的规则、流程、架构 | 仓库 | `AGENTS.md`、`docs/`、`.agents/skills/` |
| 检查工具和钩子 | 仓库 | `scripts/check_docs.py`、`scripts/check_octo_identity.py`、`scripts/octo_brand.py`、`scripts/octo_modules.py`、`scripts/git-hooks/` |
| 变量的名字和含义 | 仓库 | `.env.example`、[上线流程](../ops/release-procedure.md)、[运维手册](../ops/runbook.md) 的私有资料对照表 |
| 某一套环境的取值 | 本机 | 主机名、地址、访问方式、容器名、Compose 配置路径、镜像 tag |
| 凭据 | 本机的凭据管理位置 | 密码、Token、密钥 |
| 针对某一套环境的脚本 | 本机 | 生产的切换、回滚和网关切换脚本 |
| 运行证据 | 生产相关的留本机；不含敏感值的结论进 [发布记录](../ops/releases.md) 和 [验收台账](../ops/acceptance.md) | 备份校验值、配置回执、切换日志 |
| 本机生成的索引和临时产物 | 本机，被忽略，不能提交 | `graphify-out/`、`.scratch/` |

两条配套规则：

- 本机独有的目录要在 `.gitignore` 里登记，不能只靠 `.git/info/exclude`，它不随克隆传播。
- 某一套环境的取值通过命名明确的变量接入仓库里的流程，仓库文档用占位符指过去。需要哪些值，见 [运维手册](../ops/runbook.md) 的私有资料对照表。

### 本机私有资料

维护者的开发机上有一份不入库的运维资料：这套生产环境的手册、交接记录、证据和少量脚本，以及访问网络所需的工具说明。它们不在任何克隆里，也不随工作树传播。

- 没有它，能做除了操作这套生产环境之外的一切：开发、测试、提交、合并、构建镜像、写文档。
- 需要操作这套生产环境时，向维护者索取；操作前先读仓库里的 [上线流程](../ops/release-procedure.md) 和 [回滚流程](../ops/rollback.md)。
- 不要把它复制进仓库，也不要在仓库的文档里写下其中的取值。

## 5. 换一套环境部署 Octo

| 环节 | 只靠仓库能做到什么 |
|---|---|
| 构建镜像 | 能。方法在 [构建与部署](../ops/deploy.md)：Linux、Docker Buildx，从一个干净的提交构建 app、ui 和解析器镜像 |
| 数据库迁移 | 能。PostgreSQL 迁移文件在 `migrations/versioned/`，由独立的 `migrate` 工具执行；CI 在模板拉起的空库上从零应用到了最新版本（Octo compose smoke） |
| 上线、回查、回滚 | 有完整的步骤和校验点，见 [上线流程](../ops/release-procedure.md) 和 [回滚流程](../ops/rollback.md)。命令里的路径和容器名换成目标环境的 |
| 服务编排 | 能，按模板起一套。`deploy/octo/compose.yaml` 编排 Octo 实际使用的服务集（app、frontend、docreader、PostgreSQL、Redis、Milvus、Neo4j、Embedding 适配器），变量样例在同目录 `compose.env.example`，用法见 [构建与部署](../ops/deploy.md)。入口容器、沙箱虚拟机、对象存储和真实取值不在模板里；CI 验证过公共服务健康和空库迁移，三个自建镜像的启动还没有验证过 |

所以在新环境里，只靠仓库能走通“构建 → 迁移 → 用模板编排起一套服务”。用户入口、沙箱虚拟机和真实取值仍要按私有资料单独处理；CI 验证过模板的公共服务健康和空库迁移；第一次使用时仍按 [上线流程](../ops/release-procedure.md) 验收并记录。

## 6. 交接

交接给人或 AI 都用下面的任务模板。完成时逐条回答后面的问题；答不上来的写“未验证”并给出核验方法，不用猜测填满。

### 新环境接手演练

由未参与原改动的接手者在干净检出中独立执行。先运行 `python scripts/octo.py context`、`python scripts/octo.py impact` 和 `python scripts/octo.py doctor`，对照固定提交、任务账本和已合并内容。按分配的范围完成一个小改动、聚焦测试和自检，记录同一提交的实际 CI 结果，按[隔离演练](../ops/release-procedure.md#隔离演练与失败续跑)验证交接。记录每处需人工补充的工具、配置、权限和恢复步骤。无法获取 CI 或缺少隔离环境时保留待验，不能从生产复制凭据或借用生产卷。

### 结束一个任务之前

- 分支已提交，PR 已开或已合并；仓库里没有留下临时文件（临时内容只在 `.scratch/`）。
- 按根目录 `AGENTS.md`“文件与文档”里的表核对了该更新的文档，`python3 scripts/check_docs.py` 和 `python3 scripts/check_octo_identity.py` 通过。
- 做了什么、验证了什么、没验证什么，已经在对话里说清楚。

### 任务模板

```text
请接手业问 Octo 项目。先读仓库的 AGENTS.md 和 docs/workflow/onboarding.md，
再核对工作树、远端主线和目标环境的实际状态。

本次目标：[功能或问题、用户动作和预期结果]
允许范围：[只分析 / 开发与测试 / 候选部署 / 正式切换等]
禁止影响：[知识库内容、索引、用户数据、消息外发、网络等]
验收条件：[具体角色、操作、结果和副作用]

保留已有的未提交改动和并行工作。
区分代码、测试、候选、线上和用户验收；不要把 HTTP 200 说成完整的业务成功。
更新受影响的文档，报告完成内容、证据和未验证项。
```

### 每次交接必须回答的问题

1. 当前目标和用户授权是什么？哪些资产、外部消息和网络变更不在范围内？
2. 开发工作树、远端主线、线上 app／UI 和数据库迁移号分别是什么？有没有并行变更？
3. 改了哪些行为和文件？有没有新的迁移、依赖、配置、定时任务或外部副作用？
4. 跑了哪些命令和 CI？哪些是代码测试，哪些是隔离环境，哪些是真实生产和用户验收？
5. 恢复点覆盖哪些存储，何时生成，哈希是否核验，是否真的在隔离环境恢复过？切换后的写入如何保留？
6. 还有哪些失败、未验证的业务和下一步？文档、提交、PR、镜像和运行对象分别在哪里？

## 仓库更名后的已有克隆

新仓库为 [90le/octo-rag](https://github.com/90le/octo-rag)。在原目录运行 `git remote -v`，确认 origin 所有者和协议后，仅将仓库名改为 `octo-rag`。HTTPS 可执行 `git remote set-url origin https://github.com/90le/octo-rag.git`，SSH 使用 `git@github.com:90le/octo-rag.git`。另设 push URL 时一并核对。再用 `git fetch origin main` 验证，关联工作区共用远端。保留 upstream、原工作目录、模块名及部署数据路径，切勿因目录名改变而启动新卷。
