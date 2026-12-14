# Octo RAG 维护基线

本页固定调查时的代码与取舍依据，后续进度统一查[账本](progress.json)。本地以 `732eec22320ed3e7cd4f3fed99af4a1dd57c89a3` 为准。下文的退出项仍存在于该提交，退出完成须另验替代入口、构建、存量访问与回退。

## T0001 模块与依赖

| 入口与归类 | 从入口到实际处理 | 边界与回归重点 |
|---|---|---|
| Web 管理，核心 | `frontend/src/components/menu.vue` 引入 `config/octoWorkspace.ts`。路由 `router/index.ts` 装入 `octoWorkspaceRoutes.ts`，渠道与运营分别加载 `OctoWorkspace.vue` 和 `OctoIssuesPage.vue`。后台由 `internal/router/workspace_extensions.go` 汇集工作区路由，`routes_octo.go` 再验角色及资源权限 | 老书签、群与子区权限、知识运营原界面都须保留。菜单隐藏不能代替后端授权 |
| Octo IM，核心 | `cmd/server/main.go` → `internal/container/container.go` 的 `BuildContainer` → `product_extensions.go` 的 `registerProductExtensions`。先安装会话桥和 Octo 适配工厂，再加载渠道和启动报告。消息交给 `internal/im/service.go` 的 `HandleMessage` | 共享会话和问答运行时。渠道适配、收件去重、审批和回执由 IM 负责，保留原路投递。其他渠道按现有绑定保留为可选项 |
| 检索与生成，核心 | `internal/application/service/chat_pipeline`、`internal/application/repository`、`internal/types` 串起召回、资料可见性和回答证据。解析依赖 `docreader`，版本变更依赖双库 `migrations` | 服务端保留 Wiki、图谱、来源审核、模型和存储适配接口。具体检索引擎、供应商、数据源按配置可选 |
| 智能体扩展，按需启用 | `internal/application/service/octo_agent_tools.go` 经容器注册工具扩展，业务分别进入 `internal/octobusiness`、`internal/octointegration`。技能、沙箱、MCP、委派与文件交付各有授权 | 核心问答不依赖启用扩展。服务端沙箱、浏览器终端与 `internal/localsandbox` 的共享代码先验调用者再拆 |
| CLI 和标准接入，核心 | `cli/main.go` 调用 `cmd.Execute`，`cli/cmd/root.go` 注册子命令并限制员工入口。`cli/cmd/search/chunks.go` 经 `cmdutil.SearchChunks` 查询。MCP 有 CLI 与独立服务两套协议入口 | 保留只读员工授权与写入确认。SDK 是客户端依赖，不能随专属插件一并删除 |
| 构建与交付，核心 | `Makefile` 的服务入口为 `./cmd/server`。`docker/Dockerfile.app` 调用 `build-prod`，运行层还复制配置、迁移、脚本和样本。部署配置以 `deploy/octo/compose.yaml` 为准 | 分开检查应用、前端、解析镜像。独立站不参与服务部署，但 `website-docs/embed.go` 仍为内置帮助提供内容 |
| 确认退出 | 小程序、Wails 桌面专属工程、DSH、独立官网与文档站 | 按 T0006 拆分。Lite 服务、操作文档、许可与第三方署名保留 |
| 待核对 | `Formula`、`helm`、演示数据、外部脚本、其他 IM 客户、集群和存储实现 | 仓库内缺少调用点不能证明外部无人使用。新增模块或来源不明的依赖保留复查，记录调用者、替代和恢复路径后再决定 |

复核时先用 `git ls-tree -rz --name-only <提交>` 读取完整路径，再用 `git grep -n` 检查上述注册函数、配置和调用者。路径计数按 NUL 分隔，避免漏掉被 Git 引号包裹的中文文件。新增入口需同时核对开发、标准服务、Lite 与 CI 的条件编译和启动配置。

## T0002 上游差异基线（2026-12-14）

固定 Octo 主线 #594 `732eec22320ed3e7cd4f3fed99af4a1dd57c89a3`，上游 Tencent/WeKnora main `d167127197930233527b55cdfe77db3544a826d8`，共同起点 v0.8.3 `3e22822c1d2397be730c458c7539d0eb8c113a24`。版本后续推进时按新 SHA 另取快照。

- 全量 1,048 笔非合并提交，包括代码 1,026、文档及语言 16、空提交 6。常规审计待复核代码 27 笔，严格路径检查扩大到 46 笔，其中来源已标注但路径待核对 23、仅 PR 号 4、标题歧义 4、缺匹配 15。严格集合包含常规集合。逐笔独立预演得到 41 笔冲突、2 笔可合、3 笔树不变。以上均不代表缺失功能数量。
- 上次截止 `ff44a4e2e8ac912443ee30cb196edb16863e30a3` 后新增 10 笔非合并代码提交，已包含在 46 笔内。上游 6 个 PR 中 #6973 的 5 笔同属 Wiki 阅读器改造，整组预演仍有 3 个冲突路径。#6971 文件编辑保护可单独预演合并。#6968 解析发布与 #6966 后处理拆分需联合审查，#6935 MCP 会话凭据及 #6930 浏览器集成需核对权限和兼容性。尚未验证功能等效性。

| 本地历史窗口（左开右闭） | 有代码来源 SHA 的本地 PR | 不同上游代码提交 | 独立预演冲突提交 | 冲突路径数 |
|---|---:|---:|---:|---:|
| #386 `0aa6c399e3` 至 v1.0.1 #497 | 98 | 221 | 213 | 679 |
| v1.0.1 #497 至 v1.0.2 #553 | 16 | 31 | 27 | 102 |

两批按本地主线合并 PR 的新引入提交与来源 SHA 关联，限本次审计中的代码项。跨批重复 6 笔，合计去重 246 笔。旧口径的 228、226 是当时未匹配提交，108 是 #386 后到发版 PR 前的工作 PR 数，含工具和重构。以 `dacb9c2643` 为例，#485 的 `cb1e1822be` 仅改自动化测试，#532 的 `9d228163e6` 才涉及工作区默认配置入口。账本需分别记录采用范围、余项和验证依据。

每批以窗口起点为目标独立三方预演，统计潜在冲突，无法反推当年手工解决次数。两批共 62 个重复冲突路径，36 个在当前严格候选中再次出现。下列数字依次为第一批、第二批、当前严格候选中的冲突提交次数。

| 反复冲突路径 | 次数 | 处理建议 |
|---|---|---|
| `frontend/src/i18n/locales/zh-CN.ts` | 23 / 8 / 6 | 按领域核对新增键和六语品牌 |
| `internal/database/migration_sqlite_versioned_schema_test.go` | 17 / 2 / 4 | 成对重编号，核对版本断言 |
| `docs/swagger.yaml` | 20 / 1 / 3 | 先核对接口，再生成文档 |
| `internal/application/service/knowledge_process.go` | 2 / 3 / 3 | 联查发布、失败恢复及本地生命周期规则 |

复核时在固定本地提交运行 `python scripts/upstream_gap.py --local 732eec2232 --through d167127197 --audit --list`，再以 `--strict-paths --json` 替换最后两项。选取 `scope=code` 且 `review_reasons` 非空的 SHA，每行一笔传给 `python scripts/upstream_touch.py --local 732eec2232 --stdin --preview --json`。历史窗口按 `match=source_sha` 且 `local_shas` 与窗口内提交相交筛选，预演目标改为窗口起点。上游合并 PR 整组以双亲的共同祖先至第二父提交为范围，避免把第一父分支的其他改动算入该 PR。

## T0003 · 工程与开发基线

固定 `732eec22320ed3e7cd4f3fed99af4a1dd57c89a3`，Git 跟踪 7,563 个文件，共 140,247,806 字节（按路径累计未压缩对象，不含 Git 历史和本地缓存）。
根模块、CLI、客户端的 Go 直接/间接依赖声明分别为 102/247、11/36、0/0。前端运行/开发依赖 28/12，解析服务直接依赖 28。不跨模块去重，不计系统包。

后端、前端、解析器 Dockerfile 分别声明 3/18、2/3、2/14 个构建阶段/RUN 指令。仓库有 21 份工作流。用快照中的 PR 路径规则估算检查范围，仅计 jobs 下 steps 的声明，不展开矩阵、缓存或执行条件。

| 样本 | PR 路径数 | 规范人工环节 | 参考文档原始字节 | 预计工作流/步骤 | 三方预演冲突路径数 |
|---|---:|---|---:|---:|---:|
| #568 | 9 | 确认范围、分支开发、同步文档、PR 与 CI、交接 | 100,019 | 5/37 | 2 |
| #540 | 27 | 核对对象、评估差异、移植、冲突取舍、验证、记录 | 102,190 | 6/49 | 6 |

开发样本 #568 复演 IM 原件重发分支同步。移植样本 #540 复演图片库源补丁进入移植前分支。人工环节按开发与移植指南列举，未计实际点击或解决冲突次数。参考文档各取固定七份，不折算为模型用量。

使用 Python 3.11+ 运行 `python scripts/octo_baseline.py --json` 查看完整提交、文档、检查及冲突路径。需要完整项目历史及本地上游源对象。缺失时停止，不联网补取。未构建镜像或执行性能测试。

## T0005 重复能力对照

本地 `732eec22320ed3e7cd4f3fed99af4a1dd57c89a3`，上游 `d167127197930233527b55cdfe77db3544a826d8`。以下为两端源码对照（S），成本按替代所需的调用者迁移、权限差异和恢复验证估计。未运行客户端或真实渠道，不能据此直接删除。

| 入口与两端差异 | 输出、权限和失败恢复 | 取舍与替代成本 |
|---|---|---|
| CLI。两端 `cli/cmd/root.go` 命令族相同，本地 `cli/internal/identity`适配三种命令名 | 保留 JSON、NDJSON、退出码 10 和按原参数确认重试。员工身份只允许列库、分块检索、启动 MCP，禁止借配置档回退至更宽身份 | 低。复用同一命令树，T0302 仅调整默认名和兼容入口，复测旧脚本、写确认及会话续问 |
| CLI 内置 MCP。两端 `cli/internal/mcp/tools.go` 默认各注册 10 项，本地员工模式只注册 `kb_list`、`search_chunks` | 分块检索、分页读取与会话工具权限不同。对话会创建记录，断流先核对会话；员工检索不能借普通模式调用对话或下载 | 中。共用 CLI 客户端，保留协议适配和旧工具名。T0557 的问答授权不能由检索授权推导 |
| 独立 Python MCP。两端 `mcp-server/weknora_mcp_server.py` 各有 32 个工具声明，本地 `octo_mcp_server.py` 引用同一注册表 | 含 Wiki、建库、上传和删除等 CLI 内置 MCP 缺失的能力。网络传输鉴权与后端凭据分别生效，写操作超时须先对账 | 高。保留入口。替代前须验证网络客户端、上传边界、分页和写入恢复，不向员工开放管理工具 |
| DSH。两端 `packages/dsh-weknora/src/tools.ts` 同为列库、检索、读文档和问答四类，本地适配前缀与旧配置 | API Key 对应工作区和服务端权限，检索、聊天分权。保留标题命中范围过滤、分块顺序、引用和会话 ID。仅公开资源地址被明确拒绝时降级到句柄 | 中。T0305 使用 CLI 或内置 MCP 对照列库、检索、文档详情加分块、问答续聊。员工检索两工具不足以完整替代，须另核调用者、结果格式和回退版本 |
| 智能体工具。两端共享 `internal/agent/tools/registry.go` 注册与执行机制。本地另有 `read_file_kb.go` 和 IM 技能授权 | 搜索片段、文档内容、文件字节及图片不是同一种输出。保留 `scope_authorization.go` 的文档有效性、资源范围和执行时复核；无权或失效不得改走另一读取入口 | 中。T0512 共享校验与取数，保留不同输出适配，覆盖撤权、取消及旧工具调用 |
| IM。两端 `internal/im/cmd_search.go`、`internal/im/wecom` 文件树相同。本地经 `adapter.go` 扩展处理进度与图片，并有独立 Octo 适配器 | 普通检索、群内答复、同卡更新和附件回执语义不同。Octo 验证执行范围和原会话，收件去重，回执不明先对账，重发走 `octo_resend.go` 原件 | 高。T0402 复用公共分发，隔离平台能力，保留在用渠道和无卡片降级。文件树相同不保证共享服务行为相同 |
| Wiki。两端 `KnowledgeBase.vue`、`wiki/WikiBrowser.vue` 均有五秒状态轮询与文档恢复。本地另挂 `WikiGenerationDrawer`，T0013 样本已见同库重复请求 | 运行队列与失败文档使用不同统计，保留只读限制、恢复与重试。相同请求与不同过滤条件分开判定 | 中。T0545 先共用状态订阅，再整合详情入口；切库、退订、结果和失败恢复验证后才移除旧展示 |

任何上游更新触及上述调用方、授权、协议或故障语义时重新检查。先用相同输入核对结果和副作用，再决定复用、保留适配或按退出清单迁移。

## T0006 退出依赖与恢复清单

源码基线 `732eec2232`。按 Git 零分隔路径统计，`website-docs/` 共 274 个文件，含 5 个中文名样本。仅 7 组共 71 篇 Markdown 被嵌入。下表记录退出条件，未执行删除或验证替代产品。先按 T0101、T0102 登记排除范围与例外，混合提交中的共享修复单独评审。

| 任务与风险 | 要拆开的依赖及替代入口 | 退出前验证、保护与回退 |
|---|---|---|
| T0304 小程序 | `miniprogram/utils/request.js` 复用列库、网址导入、创建会话和问答接口。保留通用 API 与 SSE，网址导入转 Web，提问转 Web 或授权 IM。专属工程、`tests/miniprogram/` 和安装文档一起处理。 | 先跑原客户端测试，再用合成账号验证列库、导入权限、问答与历史会话。不得读取或清除设备配置、令牌及未跟踪私有文件。异常时恢复原客户端、测试与说明。 |
| T0305 DSH | `packages/dsh-weknora/` 的 `packages/dsh-weknora/src/tools.ts`、`packages/dsh-weknora/src/client.ts` 与 `.github/workflows/dsh-plugin.yml` 退出。先把 Go 与 JS 共享的请求契约覆盖迁入保留的接口测试。替代路径见 `cli/cmd/mcp/mcp.go`，列库、检索、阅读和问答分别对应 `kb_list`、`search_chunks`、`doc_view` 加 `chunk_list`、`chat` 或 `session_ask`。 | 按同一授权对照分页、原文顺序、引用、指定智能体、连续追问及越权拒绝。问答会写会话，不能按只读检索授予。保留旧安装、配置和协议，不代迁凭据。未等效时保留或恢复原包、锁文件、契约和工作流。 |
| T0306、T0307 桌面与 Lite | `cmd/desktop/`、Wails、原生目录选择、`frontend/src/wailsjs/`、`scripts/package-mac-app.sh` 与桌面安装包独立退出。核对 `internal/container/` 中 desktop 与 !desktop 构建分支、后台本机任务及宿主目录引用，保留服务端禁用本机执行的默认实现。`.github/workflows/release-lite.yml` 的 release 同时依赖 build-binary 和 build-desktop-app，须拆开依赖、产物与说明。 | 保留 `cmd/server`、SQLite、`tests/lite_smoke/`、`.github/workflows/app.yml` 的服务端和跨平台验证。Web 与 IM 接替问答，不接管用户本机目录。核验标准服务构建、Lite 冒烟、终端与沙箱来源隔离、旧会话及文件摘要。保留用户库、目录、偏好与密钥，失败时恢复同版外壳、前端绑定与构建配置。 |
| T0308、T0309、T0604 官网与帮助 | 先迁 `website-docs/embed.go` 的有效内容和分类，沿 `internal/productdocs/library.go` → `internal/application/service/agent_service.go` → `internal/agent/tools/product_docs.go` 核对注册、检索、阅读。用单一文档清单替换 `TestCategoriesMatchTheSiteAndTheEmbed` 对 VitePress 配置的依赖。再退出 Next.js 首页、VitePress、站点构建和部署脚本。 | 保留有效 API、操作指南、资源引用、旧路径和锚点映射。先验证后端编译、`TestEmbeddedDocsParseAndLinksResolve` 及助手搜索和阅读测试，再切换 README、版本检查和 CI 链接校验。异常时恢复嵌入源、分类、链接与构建依赖，不能只恢复静态站。 |

**不可按名称批删**　`frontend/src/composables/useSandboxDesktop.ts` 通过 `internal/router/routes_chat.go` 访问远程桌面，保留 `internal/sandbox/desktopscripts/`、`docker/scripts/start-desktop.sh`、网页终端、Docker 与 IM 沙箱。保留在用 IM 渠道、通用 CLI、MCP、SDK、API、产品助手和共享许可。Homebrew、Helm、其他后端及示例按 T0311 先查调用者，T0313 仅清理已核准的失效项。

**每批交付**　先记录删除前提交、替代入口与受影响调用者。同步 `scripts/check_octo_identity.py`、`scripts/check_docs.py`、品牌和影响分析测试、`.github/workflows/app.yml` 及 `.github/workflows/docs-check.yml` 中指向旧目录的规则。将仍有价值的检查转到新入口，禁止为通过 CI 整体关闭守卫。复查引用并运行 `python scripts/ai_verify.py`，按 T0701 核对残留和兼容。若有遗漏，按原提交经独立 PR 恢复受影响模块；不删除用户数据，不执行生产回切。

## T0011 仓库更名前清点

以 `main@732eec223` 为基线，目标为同一所有者下的 `90le/octo-weknora` → `90le/octo-rag`。已完成只读清点。已获单独切换授权，T0012 在清点、CI 和回退检查后实施，T0312 复核。下表为更名前快照。

| 范围 | 实查结果与处理 |
|---|---|
| 权限与名称 | GitHub 返回公开 fork、未归档，执行方具备管理权限。目标地址返回 404，不能证明可注册。窗口前重新核权限、名称占用并私下记录仓库 ID、主线 SHA、标签和规则。 |
| 工作区与远端 | 工作区共享远端，窗口前复查锁定及占用，勿强制解锁。清点时 `origin` 拉取和推送均指向旧仓。`upstream` 均指向 Tencent/WeKnora，保持不动。 |
| 受控引用 | `git grep -ilF octo-weknora 732eec223` 命中 70 个文件，含所有者的 63 个。按用途更新 README、安全说明、PR 模板、开发及 SDK 克隆示例、产品帮助、Helm、MCP 和仍保留的客户端。同步 `internal/brand/identity.go`、`cmd/server/main.go`、Swagger、桌面更新地址、`scripts/octo_changelog.py`、`scripts/check_octo_identity.py` 与关联测试。历史和兼容样例逐项留因。 |
| 自动化 | main 受保护，分支规则要求 PR。Actions 开启，23 项活动工作流含 21 个仓内文件和 2 个动态项。仓内工作流未硬编码旧仓名。保留 docker-image、dsh-plugin、mcp-server、release-lite 的上游专用条件。清点时有运行中任务，不能据此认定可切换。 |
| 外部接入 | 已核对 Pages、仓库级 webhook、部署密钥、运行器和环境。未核外部 GitHub App、OIDC 信任、镜像源、部署脚本、其他克隆及跨仓调用。由各接入方确认依赖和回退联系人，不公开配置值。[GitHub 更名说明](https://docs.github.com/en/repositories/creating-and-managing-repositories/renaming-a-repository)指出托管 Action 调用不重定向，旧名复用会破坏跳转。 |

**T0012 执行与验收**

1. 重新核对工作区、在途 PR 和 CI，暂停相关写入，留存前述快照及接入方验证清单。未确认的关键依赖先解决。仅更名，不调整 Go 模块、镜像名、Compose 项目名、目录、卷、数据库、沙箱文件、版本或标签。
2. 先比对新仓 ID、默认分支、HEAD、标签和保护规则。新地址隔离克隆并读取文件，旧地址用 `git ls-remote` 对比 HEAD，抽查旧首页、PR、Release 和原始文件链接。各独立克隆保留协议，仅替换 origin 仓名，核对独立 push URL 和工作区覆盖，再验证 fetch、部分克隆按需取文件和 upstream 未变。
3. 通过单独适配 PR 验证推送与 CI，复跑身份、文档和链接检查。重新检索旧名并逐项解释残留。由接入方核验授权和自动化，比较数据路径配置。不得用发版或部署代替验证。

**回退**　身份或提交不符立即停止写入并核对仓库。关键链路中断且窗口内无法修复时，按已授权回退方案确认旧名可用，将同一仓库改回原名，按快照恢复远端和外部引用，通过 PR 撤回已合入的地址适配。复验克隆、保护规则、CI 和集成。旧名不可用时保持暂停并联系维护者与平台支持，不创建同名替代仓库或重写历史。

## T0014 专家与接入基线

按主线 `732eec223` 核对。现有团队可以按任务分工，尚不能把浏览器模板视为已发布的部门专家，也不能从应用检索权推导出专家调用权。

| 入口 | 当前行为与源码依据 |
|---|---|
| Web 模板 | `frontend/src/utils/agentTeam.ts` 和 `teamTemplates.ts` 按有效租户和用户隔离浏览器本地存储，无身份不读写。同名保存会替换，跨设备不共享。编辑器可把协作配置保存到智能体。以后导入团队须由本人选择，重新核验资源和版本。 |
| Octo IM | `internal/im/octo_team_policy_plan.go` 先检查渠道绑定、智能体模式和可用知识库，关闭优先，并发与超时取更严限制。`internal/application/service/agent_collaboration_channel_grant.go` 再验成员、模型及资料范围。成员不能借其他智能体身份或独立技能绑定，保留文档和标签限制，不继承父级 MCP、沙箱或直接投递权限。T0411 通过前保留这些限制。 |
| 普通 API、CLI、MCP | `internal/router/routes_chat.go` 区分检索与对话能力，资源权限仍需校验。`cli/cmd/session/ask.go` 的 `session ask --agent` 可指定智能体，未指定会话会新建。CLI 内置 MCP 在 `cli/internal/mcp/tools.go` 注册 10 个工具，含下载和会话工具，注册不授予访问权。指定智能体对话不代表支持团队委派。 |
| 员工授权应用 | `internal/middleware/employee_access.go` 校验签名员工、应用和当前绑定，仅允许 `GET /api/v1/knowledge-bases` 与 `POST /api/v1/knowledge-search`。`cli/cmd/root.go` 限制远程命令为 `kb list`、`search chunks` 和 `mcp serve`。此时 MCP 只注册列库和片段检索，CLI 单次检索限一库。下载、对话、写入和外发均不可用，禁止切换到高权限凭据补跑。 |

### 三组同题对照

复用 `tests/octo-agent-eval/retrieval-cases.jsonl` 全部 10 题，A 单智能体、B 同一智能体加固定技能、C 主智能体按需选专家。固定 `demo-q1-r1` 快照、题目原入口与角色、模型、调用预算和可见范围，分组独立会话，分别保存观察文件。未开放的能力标记待验，单路降级不能计入团队实测。

| 题号 | 预期与选人判据 |
|---|---|
| `current`、`number`、`typo`、`followup` | 单产品口径、比例换算、错别字和追问，单路足够，按题目核对版本与出处。 |
| `compare` | 跨产品各取一份依据，核对两种不同单位。C 组核对分工、成员范围和统一交付。 |
| `authorized`、`blocked` | 同题不同授权。前者可答，后者拒答，不能借专家身份扩大权限。 |
| `revoked`、`absent`、`outdated` | 撤权、缺失、过期均拒答，禁止复用旧答案或编造依据。 |

每组运行 `python tests/octo-agent-eval/retrieval.py --cases tests/octo-agent-eval/retrieval-cases.jsonl --observations <观察文件> --k 3`。按 T0514 报告覆盖数、失败题号、Recall@3、MRR、正确率、引用有效率和无依据率。召回和排名只计有相关来源的题，引用按条计，无依据按含事实主张的已评回答计。另按任务记录实际选人及理由、调用次数、Token 和费用，缺报价记未知。任一越权、错投或重复交付都阻止验收。

**验证边界**　已核对源码并复跑评分器。人工样例 `retrieval-demo.jsonl` 得到预期的 7 通过、3 失败，含 1 次越权召回。三组实际效果、报告类任务与成本对照留给 T0555，外部专家调用和真实渠道另见 T0554、T0556、T0559。

## T0410 扩展样例回放

按合并提交相对第一父提交的差异清点，仅统计运行时代码，排除文档、工作流和测试。统计的是接入或修正现有边界的成本，不能据此估算所有新扩展的成本。

| 样例 | 运行时触及范围 | 复用与隔离结果 |
|---|---|---|
| 渠道生命周期 #608 | 1 个共享 Go 文件 | 沿用渠道服务，未注册、工厂失败、启动期间停止和接管丢失均有回放，没有另建 IM 调度器 |
| 连接器和解析器 #619 | 7 个 Go 文件，含 1 个装配入口 | 配置列表与运行时共用注册表，驱动字符串共用一套解析，离线时不保留缓存的远端能力 |
| 工作区 #622 | 6 个前端运行时文件 | 已注册菜单决定路由，撤权后旧入口不继续展示。未复制工作区或重做知识运营页面 |
| 技能来源 #631 | 3 个现有服务文件和 1 个内置资源入口 | 登记、启停、替换、重装与移除使用原目录和安装服务。未引入第二套版本表或脚本执行入口 |

**复查范围**　渠道与连接器通过模拟适配器回放，工作区使用合成账号，技能安装使用隔离文件与快照。#632 另行验证真实 Docker 的终端、恢复和双向文件隔离。Windows 上宿主脚本、权限及地址解析仍有环境差异。以上结果不代表真实 IM 客户端、任意历史技能版本回退或生产切换通过。
