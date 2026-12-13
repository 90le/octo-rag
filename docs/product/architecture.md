# Octo 原生知识助理架构

本文是 Octo 架构、产品安全不变量与代码导航的唯一权威入口。页面操作见 [配置指南](configuration.md)，运营工作台见 [知识运营工作台](knowledge-ops.md)，已上线版本与待验收事项见 [发布记录](../ops/releases.md) 与 [验收台账](../ops/acceptance.md)。

配置更新按字段区分缺省值与显式的零、空集合或关闭。详见[知识库配置](configuration.md#单独调整知识库配置)。

## 1. 核心产品与安全不变量

任何功能改动、重构或上游移植均不得削弱以下 12 条硬约束：

1. **服务端鉴权唯一权威**：身份、租户、群/子区归属与知识库权限仅由服务端实时核验，严禁依赖模型提示词、显示名称、正文、`GROUP.md`/`THREAD.md` 或用户自报 ID。
2. **未绑定不回退全库**：群、子区与私聊未绑定知识库时必须拒绝或提示无授权资料，禁止回退全库检索；跨租户与跨群一律拒绝。
3. **草稿绝对不可进入公共问答**：未发布或停用文档在主检索、父/邻段补全、图谱查询与实体关系视图中均须过滤，草稿查询仅限具备维护授权的管理员。嵌入渠道文件代理每次读取时校验同空间资源绑定、知识库范围和文档可用状态，响应禁用公共缓存。
4. **查询权与维护权严格分离**：子区继承仅继承查询权；解绑只取消查询不删知识库、不撤销维护授权；知识库仍存在任何直接、继承或仅维护使用时网页删库返回 `409`。
5. **多来源证据与边界诚实**：检索故障、超时、无权、未同步或检索截断（`complete=false`）不得伪装成「知识不存在」或登记为知识缺口；支持回答已核实部分并声明边界。
6. **来源用途与源码只读边界**：源码默认不向量化、不自动执行；旧版 Office 按文件魔数内容识别并在无网隔离下转换（隔离不可用即失败，不降级无保护转换）。
7. **删除失败保持可见可重试**：单次删除中途失败须回到「失败」状态并写明原因，不得永久滞留「删除中」；删除数据源或知识库绝不删除原始宿主机目录或远端仓库。
8. **会话产物与投递统一通道**：文本与二进制产物走同一登记与投递链，严禁按文件格式新增独立工具或开关；投递目标固定为原会话，结果不确定时禁止自动重发导致重复投递。
9. **沙箱与能力独立授权**：`allow_sandbox_shell`、`allow_sandbox_skills`、`allow_file_delivery`、联网、MCP 与本机浏览器各自独立布尔授权；Skill 只提供流程不是权限；旧 `allow_generated_files` 迁移不得自动扩权。沙箱私网端点需要部署与租户双方授权，保存配置和查询模板时只允许在原目标及请求范围内复用脱敏值。
10. **工具收敛与变更确认底线**：移除既有工具前须提供替代覆盖、兼容、迁移与回滚证据；群内维护变更须经原发起人预览确认且绑定操作编号、版本与过期时间。
11. **回复与运营幂等审计**：IM 消息先入 `octo_message_inbox` 再执行，发送重试不重跑模型；人工回复与运营报告外发须重验当前权限并留审计回执。
12. **四层验收严格分离**：源码检查、自动化测试、隔离环境验收与真实环境验收必须分开汇报，严禁以 `HTTP 200` 或单测通过替代真实端到端验收。

嵌入渠道发起 MCP 授权和查询授权状态时，按工作区和当前助手服务选择范围校验。动态注册和复用 OAuth 客户端时检查回调地址。

嵌入渠道将宿主认证访客和匿名浏览器访客分开处理。宿主身份只从服务端交换的短期授权中取得，会话归属同时包含工作区、渠道和访客。账号切换清除上个访客的宿主上下文和会话状态。

聊天页同时核对会话 ID 与本次访问的序号。离开、清空或重新进入同一会话后，旧请求不得恢复历史、附加排队任务或继续上传到另一会话。断线续播沿用原请求的审批定位信息，历史审批状态和到期时间以持久化记录为准。

嵌入窗口按身份和握手轮次处理宿主消息。父页面在窗口就绪前暂存提问，子页面等历史加载完成后逐条发送。切换访客时清空旧队列，避免把旧问题带入新会话。

## 一条业务链路

Octo 原生消息 → IM 适配器 → 身份与区域授权 → 业问智能体 → 知识服务与受限业务工具 → 原会话回复。

业问通过内置适配器直接接入 Octo 消息渠道，官方渠道协议源码用于对照。每轮由主智能体负责答复。获准协作时，可并行委派只读子任务，由主智能体汇总并经原渠道发送。解析和向量化等后台任务使用各自配置的模型。

产品首页和文档站共用 `website-docs/shared/header.ts` 的名称、发布方与仓库入口。站点标志和应用标志保持一致，构建时检查本地链接与资源。上游案例、历史评测和第三方服务保留真实来源。站点开发和验证见[文档站说明](../../website-docs/README.md)。

前端产品名、命令和嵌入脚本入口由 `frontend/src/config/octoBrand.ts` 管理。开发服务器与构建产物共用同一份嵌入脚本。界面、帮助和示例使用当前名称，已有宿主全局对象、存储键和协议字段保留兼容。

服务端产品名称、发布方、仓库地址与客户端标识集中在 `internal/brand`。身份回答、MCP 和浏览器接入复用这组常量。Go 模块路径、旧版协议字段、历史存储键、供应商名称与许可证署名保持兼容。

文档重解析、移动、知识库复制、批量删除、手动处理和手动同步将发起请求时的语言写入任务。消费端只在语言字段非空时恢复它，兼容已有队列中的旧任务。任务的身份、授权与语言分别处理。

## 代码分布

Octo 在上游 WeKnora v0.8.3 的代码上开发，模块路径仍是 `github.com/Tencent/WeKnora`。判断一段代码属于谁，看它在基线 v0.8.3 的树里是否存在。Octo 的改动集中在下面这些位置：

| 位置 | 内容 | 与上游的关系 |
|---|---|---|
| `internal/im/execution_scope.go` | 对照原智能体的内置工具选择与渠道允许范围。仅未设置列表时继承渠道默认值，显式空列表和无交集均保持关闭，旧检索名先规范化 | Octo 的渠道适配 |
| `internal/application/service/shell_job_service.go`、`internal/container/background_shell_*.go` | 网页端使用现有授权沙箱和 Redis 索引，桌面端使用本地沙箱。按会话权限查看，取消要求本人。删除先停止后台任务，停止失败保留会话。IM 不注册异步执行工具 | 上游任务实现，Octo 限制 IM |
| `internal/sandbox/activity_registry_*.go`、`internal/sandbox/keepalive.go` | 活动登记复用沙箱绑定存储。回退期间禁止新增活动，活动有效时阻止回退。保活仅查询已有绑定，IM 上下文跳过保活 | 上游沙箱租约，Octo 限制 IM |
| `internal/background/`、`internal/types/interfaces/background.go`、`internal/stream/notice_inbox_redis.go` | 后台任务登记、按租户和会话隔离的通知及生命周期回调。任务提供方实现 `WorkHandler`，按需注册停止、删除回调。通知由持久化消息确认，停止失败时保留任务供重试。接口本身不启动命令或授予沙箱权限 | 上游基础接口，Octo 补充租户隔离 |
| `internal/application/service/agent_service_background.go`、`internal/handler/session/background.go` | 按每次运行绑定后台任务。需要活动注册表、处理器与实际可绑定的提交工具，同时排除 IM 范围。会话暂停与恢复保留通知位置，消息持久化后按会话所属租户确认 | Octo 在上游会话路径增加 IM 限制 |
| `internal/im/octo/` | Octo 渠道适配器：消息准入、机器人策略、渠道内置 skills。说明见 [模块 README](../../internal/im/octo/README.md) 和 [能力清单](../../internal/im/octo/CAPABILITIES.md) | Octo 新增 |
| `internal/octobusiness/` | 知识业务：问题登记与处理、联系人、报告与订阅、AI 质量复核、运营统计 | Octo 新增 |
| `internal/octointegration/` | 群／子区范围、连接、目录授权和好友校验的集成代码与隔离测试 | Octo 新增 |
| `internal/application/service/`、`internal/application/repository/` | 上游的业务层。Octo 的渠道运行时、沙箱会话和知识业务接入大多落在这里，是改动文件最多的目录 | 上游已有，Octo 大量修改 |
| `internal/automation/`、`frontend/src/utils/automationSchedule.ts` | 定时与单次触发规则。后端以指定时区计算，输出 UTC，前端保留原始时刻。时间计算和指令模板替换不执行任务，不改变报告订阅与沙箱权限 | 上游规则与本仓时区校验 |
| `internal/application/service/credential/` | 账号别名按工作区和 Web 用户隔离，保存前加密，禁止代理调用，不接收密码字段。API 不接受外部传入的所有者 | 上游移植，默认关闭 |
| `internal/localsandbox/` | Lite 本机沙箱按会话保存临时授权，限制工作区、应用私有目录和受保护的项目元数据。删除会话只释放授权，不删除本机工作区。内置只读目录按当前平台的绝对路径规则筛选，外部指定路径仍须完整校验。IM 不使用 Lite 后备。仅在本人登录并参与的交互会话中注册本机审批卡片和审核模型。API 密钥、代理身份和嵌入页无权切换本机审批模式 | 上游已有 |
| `internal/sandbox/` | 沙箱执行。`im_policy.go`、`im_docker_budget.go` 约束资源。`im_binding.go` 与 `im_session.go` 将容器绑定和授权会话分开，见 [IM 沙箱](im-sandbox.md) | 上游已有，Octo 增加 |
| `internal/datasource/connector/feishu/` | 飞书与 Lark 知识库、云盘的目录解析与同步。旧来源的升级标记由独立服务和仓库方法处理 | 沿用原生流式连接器接口 |
| `internal/datasource/` | 数据源连接器、服务器文件夹资料空间、源码快照与 Git 缓存，见 [数据源与来源读取](datasources.md) | 上游已有，Octo 增加 |
| `internal/datasource/connector/nextcloud/` | Nextcloud WebDAV 文件发现、过滤与增量同步 | 从上游移植，沿用原生连接器注册与入库流程 |
| `frontend/src/composables/useOctoSessionReply.ts` | 人工直复编辑器和回传组件共用会话内状态。按发起轮次选择最终回答，隔离过期回执和待审批的中间消息。切换会话或失去权限时清空待发送操作，服务端复核授权 | Octo 新增 |
| `frontend/src/views/integrations/` | 渠道接入、联系人和知识运营工作台页面。`config/octoWorkspace.ts` 统一菜单与权限要求，`config/knowledgeOperationsRoute.ts` 处理书签和快捷跳转。工作区切换后丢弃原请求与草稿 | Octo 新增 |
| `migrations/versioned/`、`migrations/sqlite/` | Octo 的迁移从 PostgreSQL `000119`、SQLite `000037` 开始。上游 v0.8.3 的 PostgreSQL 迁移止于 `000118` | 上游已有，Octo 追加 |
| `deploy/octo/` | Embedding 适配器、沙箱镜像定义、清理脚本与准入插件 | Octo 新增 |
| `cmd/octo-mount-broker/`、`deploy/octo-mount-broker/` | 宿主机资料目录挂载代理服务与 systemd 定义 | Octo 新增 |
| `internal/skills/skillarchive/` | 管理端预览与智能体资源共用只读 ZIP 索引实现，按租户和版本区分，服务与每轮执行独立缓存 | Octo 新增 |
| `skills/executive-pptx/` | PPT 生成技能 | Octo 新增 |
| `tests/octo-agent-eval/` | Agent 问答评测的用例与评分脚本 | Octo 新增 |
| `cli/internal/identity/` | `octo`、`octo-rag` 和旧命令共用命令树、配置与确认流程。环境连接按命名空间选择，避免跨部署混用 | Octo 扩展 |
| `patches/octo/` | 草稿可见性的补丁与测试 | Octo 新增 |

数据源在调度器和同步清理任务启动前接入产品扩展。`internal/container/datasource_extensions.go` 先为通用注册表追加 GitHub 和本地目录连接器，同时注册目录授权管理与 GitHub 计划恢复。目录连接器和管理入口共用必需的授权注册表，初始化失败会阻止依赖解析。`datasource_local_files.go` 只给服务器目录文档流附加逐文件状态接口。目录授权对文档和快照都生效。GitHub 的文档计划和源码快照共用同一缓存范围检查。

数据源各自处理平台认证，Confluence 的令牌与密码选择封装在连接器内部。该连接器也负责可选的附件分页与版本对账。附件通过通用的 `RetryOnFailure` 标记要求共享同步服务在失败时停止推进游标。共享同步流程只接收文档和进度，权限边界见 [数据源与来源读取](datasources.md)。

应用内迁移使用 `migrations/embed.go` 嵌入的脚本。SQLite 文件库使用单写连接和独立读池，事务统一走写连接。持久化时间与查询边界统一使用 UTC，避免跨时区的时间文本比较误差。

新增迁移接着当前最大号往下编，PostgreSQL 与 SQLite 成对添加。与上游新版本的关系见 [开发流程](../workflow/development.md)。

模型厂商通过 `internal/models/providers/` 注册。Runcrate 的对话、向量与视觉模型复用 OpenAI 兼容协议，推理强度和向量维度的兼容配置由该提供方声明。

## 工作区助手

内置工作区助手使用兼容 ID `builtin-weknora-assistant`。服务端对真实内置身份授予操作目录与文档工具。操作目录由 Swagger 中显式标注的操作、参数和结果字段编译而成，操作经原有路由重新校验登录用户、工作区与权限。IM、嵌入页、API 密钥和共享只读会话不能借此调用工作区管理操作。助手会话与普通会话分开查询和清理。页面上下文按用户、工作区和仍在前台的编辑器隔离，关闭弹窗后恢复底层页面，过期的异步动作不能把原选择带到新工作区。审批与恢复仍走统一会话审批服务。

Octo 原件重发在排队权限复核之后、沙箱准备和模型调用之前处理。`internal/im/octo_resend.go` 在助手消息保存成功后将本轮成果摘要与消息关联写到活动映射中。引用通过 `internal/im/octo/artifact_input.go` 对照原收件或平台文件回执。重新读取时检查当前执行绑定与消息，发送沿用原渠道投递账本。映射不保存文件内容或下载地址。未保存、删除、过期、撤权及归属不明均停止。

Web 和 IM 共用 `internal/agent/collaboration` 的任务状态、并发、超时和控制逻辑。Octo 渠道由 `internal/im/octo_collaboration.go` 与 `octo_collaboration_control.go` 负责触发、身份复核和任务指令，平台适配器负责卡片格式、投递和回执。其他渠道需明确接入协作能力。主任务持有原会话的答复权，子任务只向内部信箱提交结果。IM 子任务绑定当前执行实例，不能另建网页操作身份、借用父级沙箱或自行投递。主任务在发送汇总前登记追问指针，指针不保存回答正文。即使原任务还在收尾，追问仍须重新鉴权，且只能引用渠道已确认送达的原回复。

助手委派的任务按当前用户、租户、父会话和执行实例绑定，在 `agent_collaborations` 中保存任务状态。同实例只在任务更新持久化后唤醒等待者。通知按租户、用户、会话、协作组与执行者隔离，唤醒后仍需核对数据库里的版本、租约和归属。其他实例通过轮询或心跳发现变化，版本未变时跳过历史正文。子任务通过已完成的消息交付文件。读取 `resource://` 时先核对当前协作可见的产物，仅在查询成功且无匹配时转入知识库的独立授权流程。渠道产物和只读会话继续使用原渠道抽屉。

业问使用独立文档来源，显式嵌入配置、知识运营、数据源和 IM 沙箱四篇公开产品指南。新增手册需在 `docs/octo_guides.go` 登记并更新来源测试。产品参考站的通用说明单独检索，实际可用能力以当前工作区配置为准。

## 渠道和工作区扩展

在 `internal/container/product_extensions.go` 集中注册业问的工作区路由和 IM 生命周期。工作区路由通过 `workspaceRoutes` 注册四类扩展，分别管理群与业务、渠道、会话回传与产物、数据源与资料空间。路由使用原有的鉴权分组和 RBAC 守卫，在 API Key 策略校验前挂载。组装时缺少依赖会报错。IM 扩展在加载渠道前注册适配器与会话桥，加载后启动报告任务，关闭时先逆序停止扩展，再关闭 IM 服务。报告发送处理器在同一个装配入口声明一次，通过 `productTasks` 同时接入标准队列与 Lite 执行器。

智能体使用 `AgentToolExtensions` 装配产品工具。`internal/application/service/octo_agent_tools.go` 负责七项业务工具、来源浏览、发布查询、检索追踪与文件投递。来源工具每轮接收已授权的检索目标，跨轮只复用发布目录缓存，容器通过 `WithAgentToolExtensions` 在首次使用前接入。核心仍负责工具筛选、确认和注册顺序。每轮按当前会话的投递能力创建文件工具，旧名称只用于兼容。没有产品扩展时，核心工具可以独立运行。

扩展通过编译期依赖注入接入。组内顺序不固定，扩展之间不能依赖注册顺序。新增模块应在扩展文件中声明构造函数和依赖，保留原有服务端权限检查。授权、草稿过滤和沙箱隔离始终由核心服务执行。

## 几条重要链路

`internal/agent/retrieval` 统一登记检索工具名称、历史别名与正文证据判定。回答核实和本轮业务追踪使用同一套规则。只有服务端确认完成的检索或返回正文的读取才计入问题登记前的检查。代码库浏览还须核对完整检索记录。

MCP 工具目录和协作审批共用 `internal/mcp` 的 JSON 比较。两条路径都保留数值精度。只有目录允许字节完全一致的定义跳过解析，审批必须验证完整输入。

设置助手根据可见页面生成开场问题。设置窗口隔离底层页面，独立编辑器优先。关闭页面访问时停止传递页面上下文。调整重排模型仍由服务端验证模型用途、资源归属和确认状态。

MCP 服务更新由服务层根据原配置检查端点是否变化，仓储层在事务内复核服务归属和历史授权。管理界面显示变更提示，服务端独立执行约束。

接口说明由处理器注解生成，路由契约测试核对路径、请求方式和助手可调用的操作。系统信息中的文档解析版本由 DocReader 反馈。新增接口说明不会自动授予助手调用权限。

下面是定位问题的线索，不是完整调用图。改行为之前以源码和测试为准。

1. **知识文档**：用户上传或数据源选择 → 服务端鉴权与任务 → docreader／解析引擎 → 文档、分块及文件存储 → 嵌入与向量／关键词索引 → 检索、结果过滤与引用。任何一层出错都可能表现为“搜不到”，不要只凭一个状态就重建索引。
   图片解析通过 `imagePipelineRegistry` 注册方案，`imageActionRegistry` 绑定描述、观察和 OCR 操作。任务入队时保存方案和参数，旧任务按原属性开关选择方案。Octo 页面摆正在模型读取图片前按需执行，原图、摘要值与图片向量输入保持不变。
   PostgreSQL 检索在首次关键词查询时识别可用的评分函数，优先 `paradedb.score`，兼容 `pgsearch.score`。仅显式设置 `AUTO_MIGRATE=true` 时，写入或查询向量才会调度按维度创建 HNSW 索引的后台任务。生产环境保持 `AUTO_MIGRATE=false`，索引由维护者管理。
   自动问题生成与手动重新生成共用同一模型选择逻辑，依次采用文档覆盖、知识库问题生成模型、摘要模型。显式绑定的对话模型不可用时任务失败，避免自动改用其他模型。
2. **GitHub 或本地来源**：先明确知识库授权、来源用途、范围和同步状态。文档入库与源码只读快照是不同用途；来源的建立、授权、同步、删除生成内容各有不同副作用，见 [数据源与来源读取](datasources.md)。
3. **Octo 问答**：消息接入 → 调用者身份及群／子区范围 → 授权知识库与工具 → 检索或源码证据 → 模型生成 → 引用与消息输出。模型输出不能替代服务端权限校验。
   对话框语音输入复用当前智能体的音频上传开关和语音识别模型，共享智能体先校验共享关系再使用所属工作区的模型。录音仅用于生成草稿，不自动发送。
   快速问答的检索命中和模型兜底共用 `chatpipeline.AnswerStream`。首次收到回答结束标记后，保留原文和截断状态，最多等待 2 秒接收模型补发的用量。流关闭或取消时提前结束等待，不限制正常生成时长。`internal/handler/session` 将回答完成、失败和用户停止互斥处理。消息保存成功后才发布 `complete`，会话标题可以随后送达。
   模型上下文使用本轮的 `kb://N`、`doc://N`、`chunk://N` 和 `url://N` 标识来源，写入长期文本时转换为稳定的实体地址或原始网址。再次读取时按本轮注册表重新编号。历史导航链接不会自动成为当前回答的证据，工具执行仍需独立核验权限和发布状态。
4. **设置页**：`/platform/settings` 的路由出口本身为空，唯一的 `Settings` 组件由 platform 外壳挂载。不要在设置路由里再挂一份，改动后要做真实的导航、刷新和菜单交互验收。
   消息管理按工作区挂载。`POST /api/v1/messages/chat-history-index/clear` 和索引配置写入要求工作区管理员权限。服务端从当前工作区配置读取索引，校验归属、临时库标记和专用库名 `__chat_history__`。清理请求必须同时确认空间和索引 ID，缺失时拒绝操作，任一项已变化时要求重新确认。
   `internal/application/service/message_history_clear.go` 按工作区串行处理配置变更、消息入索引和清理。标准部署使用 Redis 续租锁，Lite 使用进程内锁。清理先持久化暂停状态，再按每批 200 个 ID 调用现有知识删除流程。确认剩余条目为零后解除旧库绑定，重新启用时创建新库。原始消息仍由会话服务管理。

5. **知识库批量操作**：文档重建仅轮询当前页面范围内的任务，按批次和文档版本丢弃过期响应。FAQ 的批量选择限于已加载条目，切换知识库或失去权限会清除选择。

WPS 文字、表格和演示沿用 Office 解析链路。知识库与聊天按实际扩展名选引擎。DocReader 在普通和流式入口共用文件签名检查与压缩包限额。OOXML 包必须包含对应类型的主文档，旧版二进制文件需要转换时走隔离进程，转换产物再次校验。可选的 AnyDoc 引擎在请求取消、文件加密或超出资源限制时直接返回错误，避免换引擎重试。

文档内查询按渲染后的正文和命中片段计算输出量，优先保留命中行，再决定是否附带相邻内容。首个结果过长时仍推进游标，避免重复读取。命令输出和历史摘要共用 UTF-8 边界处理，截断提示按实际省略的字节数计算。

内置 CSV 解析先按目标列宽计算转义、表头和补齐空格所需的总字节数，再按行输出 Markdown。两遍处理共用一次编码转换，均响应取消。转换结果与解析归档中的单文件使用相同的 64 MiB 限额。临时文档遇到确定超限的 CSV 会直接记录失败，其他可恢复错误沿用队列重试策略。

文档卡片和列表共用 `DocumentFolderSections.vue`。当前目录里的文件夹数、子目录的递归文档数和分页结果总数分别计算。智能体与知识库列表按空间选择丢弃过期响应，组件卸载后不再更新页面。

文档预览由 `frontend/src/components/document-preview.vue` 组合 Markdown 渲染、图片解析与来源定位。相对路径图片经知识库文件接口读取，仓库链接在图片替换前后均通过 `repositoryLinks.ts` 解析到原提交。Markdown 图表复用隔离的 Mermaid 文件渲染器，保留原始文本供引用定位。PDF 资源由 Vite 构建插件从已安装的 PDF.js 复制，预览按前端基础路径加载。

文件读取、向量写入和后处理共用任务队列的剩余重试次数。只在确有重试机会时保留进行中的处理记录，最终失败时一并结束。回收任务核对租户、知识库、文件和当前处理轮次，避免旧任务回写已替换的文档，并保留删除保护模式。

知识库克隆按源文件和图片各自绑定的存储读取，再写入目标知识库的存储。移动仍要求存储一致。删除知识库时，异步任务携带删除前的存储绑定，优先按每个资源自己的绑定清理，遇到存储错误时保留元数据以供重试。清理计划在 `internal/application/service/knowledgebase_cleanup.go` 中排除共享资源及其物理路径，最终由仓储事务统一清理元数据和配额。

图片库在分页前按文档、PDF 页码和原文图序排序，优先使用解析器写入的逐图位置。旧图只从同一租户、知识库、文档与图片的 OCR 或描述片段回查定位，跨页的正文片段不用于推断页码。

共享知识库图片依据实际输出中的资源引用、当前知识库授权和有效资源绑定校验访问范围。Wiki 的输出预算同时约束可作为证据的图片。浏览器按知识库、消息或嵌入会话请求受保护图片，登出或切换工作区时清理缓存，并丢弃前一身份的延迟响应。

Wiki 页面读写与后台自动生成分别判定。旧知识库未设置 `wiki_config.auto_generate` 时保持原来的自动生成行为，显式关闭后禁止自动生成和从任务台启动生成。

系统管理员的资料进度查询与 Wiki 启动共用现有运行队列依赖。单份资料以知识库和文档为范围领取待办，普通批次仍使用知识库级并发上限。持久化生成计划按文档和来源代次保存，逐页登记写入与收尾结果，文档完成即可结算。Lite 模式在延迟和重试期间按队列保留任务 ID。

## 改动去哪里找

| 修改目标 | 先查位置 |
|---|---|
| 会话侧栏扩展 | `frontend/src/components/sessionSidebarExtensions.ts` 按当前渠道提供操作区、筛选摘要和列表过滤方法。Octo 的群、子区和成员筛选状态由每个菜单实例独立维护。 |
| Octo 工作区路由扩展 | `frontend/src/router/octoWorkspaceRoutes.ts` 集中声明渠道、知识运营、联系人和资料空间的子路由。公共路由守卫负责校验权限和部署能力。 |
| 前端入口、路由和权限守卫 | `frontend/src/main.ts`、`frontend/src/router/index.ts`、`frontend/src/stores/` |
| 六语言按需加载 | 主应用由 `frontend/src/i18n/index.ts` 按语言加载。每种语言按业务拆为十个模块，其中 `octo.ts` 存放存储空间、资料根等专属命名空间。嵌入页由 `frontend/src/i18n/embed.ts` 只加载当前访客语言并同步到共享组件，独立保存语言偏好。 |
| 平台外壳、菜单和设置 | `frontend/src/views/platform/index.vue`、`frontend/src/components/menu.vue`、`frontend/src/views/settings/Settings.vue`、`frontend/src/components/SettingsModalShell.vue` |
| 知识库／文档界面 | `frontend/src/views/knowledge/`，以及 `frontend/src/api/`、`frontend/src/stores/` |
| Octo 业务、工作区和接入页面 | `frontend/src/views/integrations/`、`frontend/src/config/` |
| 服务入口和路由 | `cmd/server/`、`internal/router/`、`internal/handler/`、`internal/middleware/` |
| 业务服务与数据访问 | `internal/application/service/`、`internal/application/repository/`、`internal/types/` |
| 入库、检索与来源 | `internal/datasource/`、`internal/datasource/connector/github/`、`internal/datasource/snapshot/`、`internal/sourceloc/` |
| 模型和向量／重排 | `internal/models/`、`internal/reranking/`、`deploy/octo/embedding-adapter.py` |
| Agent 与回答证据 | `internal/agent/`、`internal/answerevidence/`、`tests/octo-agent-eval/` |
| Octo 与其他 IM | `internal/im/`、`internal/im/octo/`、`internal/octointegration/`、`internal/octobusiness/` |
| 配置、持久化与迁移 | `config/`、`internal/config/`、`internal/database/`、`migrations/` |
| 解析服务 | `docreader/`、`third_party/anydoc-go/`、`internal/infrastructure/docparser/`；不能仅凭 HTTP 健康断言所有格式都能解析 |
| 旧版 Excel 转换扩展 | 数据分析通过可选接口 `LegacyExcelConverter` 使用当前知识服务绑定的 gRPC 解析器。转换复用既有认证、输入限额、无网 Office 沙箱和压缩包校验。应用只在转换成功后向 DuckDB 提供临时 .xlsx 文件，用完删除。旧解析器和未声明此接口的传输方式保持拒绝，不在应用进程中直接读取旧版二进制工作簿。 |
| 解析器构建信息 | 设置页通过 `/system/info` 读取后端在一秒内从当前 gRPC 解析器取得的构建版本和提交号。服务不可用或不支持 `GetInfo` 时其余状态仍可查看 |
| 对外能力 | `mcp-server/`、`internal/mcp/`、`internal/mcpserver/`、`cli/`、`client/` |
| 测试与 CI | 邻近的 `*_test.go`、`*.test.ts`、`*.test.mjs`，以及 `tests/`、`scripts/`、`.github/workflows/` |

OpenSearch 按 `source_id` 区分正文、生成问题和 FAQ 相似问。仅重建向量时，后台任务沿用知识库写入授权，每批重新检查文档发布状态、租户与分块归属，保留图片自身的向量。

聊天界面对原始事件流做展示层折叠，保留未完成步骤和待确认操作。渠道历史翻页同时比较时间与消息 ID，避免同一时间戳的消息被跳过。

## 已落地机制与演进边界

### 已落地核心机制

- **DeepSeek Harness** 从 `packages/dsh-weknora/` 打包本地插件 `@90le/dsh-octo`，复用知识库、检索、文档与问答接口。默认连接与旧连接整组选择，手写配置保留原工具前缀。

- **MCP 演示客户端与服务** 仅用于本机接入验证。`examples/mcp-demo` 使用独立的演示令牌，示例不会代替工作区的权限配置。Go 客户端保留原模块路径，部署与镜像来源按[构建指南](../ops/deploy.md)区分。

- **MCP 端点配置**：前端为 VS Code 与其他客户端分别生成连接配置，展示地址可通过 `MCP_BASE_URL` 设置。端点归属、工具范围与服务端鉴权保持独立。

- **智能体授权**：`internal/agent/policy/` 统一判断风险与权限上限。工具注册、工作区角色、知识库可写范围和 Octo 沙箱开关仍须各自校验。普通智能体的上限由配置决定，助手另受工作区上限约束，委派任务不得提高父任务权限。授权按工作区、主体、根会话或自动化绑定及操作范围隔离。MCP 工具标识还包含输入结构摘要，已批准的风险不能覆盖更高风险。

- **自动化任务**：调度器按所有者身份和当前工作区权限运行任务，使用独立的自动化会话。审批、恢复和通知都限于对应用户与自动化任务。后台运行状态不明确时保留待检查记录，避免重复处理。

- **会话内人工确认**：网页会话通过 `internal/agent/hitl/` 持久化工具审批、授权与问题。恢复时重新核对会话与助手权限，保留已完成步骤的证据，已执行的调用不再重放。独立的 Octo 群内维护确认仍校验原发起人、操作编号、资源版本和有效期。
- **Lite 桌面客户端** 通过 `cmd/desktop/identity.go` 管理展示名称与仓库信息。更新检查按目标版本、平台、架构与桌面包格式选取唯一产物，无法确认时引导用户到发布页手动选择。已有安装与数据路径保持兼容。
- **远端桌面**：桌面能力取决于沙箱配置和后端能力。共享机器只接受按会话隔离的屏幕，旧镜像的共用屏幕仅允许在独占机器上使用。IM 不注入桌面环境、不开放远端桌面。
- **技能目录** `internal/sandbox/skill_paths.go` 统一绑定当前已授权的技能目录。校验、安装、运行和 IM 脚本共用约定。目录变量名由运行时保留，旧名指向同一位置。
- **沙箱来源**　`application/service/sandbox_origin.go` 按会话所有权、创建来源和历史渠道映射限制普通沙箱入口。Web 阅读 Octo 历史沿用原有消息与产物授权。续聊、工作区分叉、签票、桌面、主机与后台文件操作不能借用 IM 工作区。IM 无法确认旧绑定归属时不操作该容器。
- **沙箱分配**：默认每个会话独占一台沙箱。提供 Redis 协调且显式开启用户模式的部署，可为已核验的 Web 用户和 API 外部用户按用户与配置复用远端机器。会话目录和检查点以会话标识的摘要区分。服务端在首次使用时记录分配，后续访问复核租户、所有者与配置。Octo IM 始终使用经检查的专属绑定，跳过共享分配缓存。

- **联网搜索扩展**：工作区配置通过 `internal/infrastructure/web_search.Registry` 中的工厂解析为本轮客户端。提供方可单独注册搜索、过滤和网页读取能力。Octo 在工具层保留原问题、允许访问的地址和实时授权检查。

- **多来源组合证据与受控回答**：每轮严格区分原始用户问题、原生引用、`GROUP.md`／`THREAD.md`、附件与历史摘要，后者不得扩大后端硬性证据类别或授权。基于 `internal/answerevidence/` 组合已发布文档 RAG、经审核 Wiki、固定提交源码快照与正式 GitHub Release 元数据，支持回答已核实部分并显式声明边界。
- **独立 MCP 服务** 由 `mcp-server/octo_mcp_config.py` 统一选择连接参数。新旧启动命令共用同一实现和工具清单。独立服务通过 REST 调用业务接口，和工作区内置端点、CLI 只读工具分别管理权限。
- **MCP 工具目录**：按租户和服务隔离保存的工具目录，OAuth 服务另按授权主体隔离。相同目录的并发刷新合并执行，旧请求不能覆盖较新的目录。
- **GitHub 对象缓存与断点续接同步**：服务端使用私有 Git 缓存读取固定提交（支持同租户、同规范仓库、同凭据指纹的可选开关 `DATASOURCE_GITHUB_SHARED_GIT_CACHE`），提供同步前范围预览、可断点续接文档计划、错峰 6 小时定时与卡片健康摘要，详见 [数据源与来源读取](datasources.md)。
- **通用会话产物与隔离沙箱**：会话产物登记、独立无网 Docker 沙箱（资源限额与锁屏障见 [IM 沙箱](im-sandbox.md)，镜像构建见 [沙箱镜像构建说明](../../deploy/octo/SANDBOX-ARTIFACTS.md)）、原会话投递与旧 `allow_generated_files` 兼容路径已在代码落地；能力边界见 [能力清单](../../internal/im/octo/CAPABILITIES.md)。

- **多副本运行**：配置 Redis 且未指定流管理器时，共享 Redis 连接保存会话流。定时同步通过通知与周期核对更新各副本的本地任务，执行前仍检查来源状态、恢复租约与 GitHub 冷却期。停机时先停止领取任务，再关闭共享资源。

### 演进约束（尚未落地，不等于现状）

- **单仓库双用途合并界面**：当前同一 GitHub 仓库的文档入库与源码只读仍配置为两条独立数据源记录；后续若合并为“一仓库、两种用途”，须保留各自索引、权限与删除语义兼容。
- **尚未交付的能力**：GitHub App 组织级长期授权、Webhook 实时通知、外部写工具（GitHub Issue / Loop Task 创建）、GitLab 源码快照、快照自动过期回收、通用模型驱动交互卡与逐字流式回复（见 [能力清单](../../internal/im/octo/CAPABILITIES.md)）。
- **外部写操作底线**：未来若接入外部写操作，必须具备独立连接、目的地映射、原生身份授权、预览确认、幂等键与审计；Skills 仅教流程，永远不能赋权。

## 数据与边界

| 对象 | 权威存储／职责 |
|---|---|
| Bot 凭据 | `octo_connections` 原生 AES-GCM 加密；浏览器只得到配置状态和已验证身份 |
| 渠道凭据 | `im_channels.credentials`：设置了 `SYSTEM_AES_KEY` 时每个字符串值 AES-GCM 加密，服务端与桌面端启动时拒绝无法解码为 32 字节的非空配置；读取接口只返回是否已配置，不回显凭据 |
| 渠道／Agent | 原生 `im_channels`、`custom_agents`，负责启停、私聊许可、模型与工具 |
| 群／子区 | `octo_scopes`：工作区、账号、原生群 ID、子区 ID、真实名称、继承／汇总策略 |
| 查询绑定 | `octo_scope_bindings` 引用原生 KB；同工作区多对多，解绑不删库 |
| 维护授权 | `octo_scope_knowledge_grants` 独立授权；解绑查询不撤销维护，页面可显式撤销 |
| 资料与来源 | 原生 KB／文档／数据源、只读源码快照；不再使用外部 JSON 目录索引 |
| 服务器目录 | `local_source_spaces` 是部署批准的物理空间；`local_source_roots` 是平台管理员分给工作区的可读子目录 |
| 问题／联系人／预览 | `octo_knowledge_issues`、事件、联系人、限时操作预览；保存原生来源与真实处理结果 |
| 消息／报告 | `octo_message_inbox` 持久收发状态；`octo_report_schedules`／runs 配合原生任务队列 |

- **会话与角色隔离**：群、子区、私聊身份与会话范围独立；子区继承仅继承查询权；主群“汇总子区问题”使用独立问题读取范围，不扩大知识检索或子区写权限。「本区成员可提问」按 Bot 和区域独立配置；普通 Bot 须在提问白名单中；群主/管理员维护还须具备当前区域知识维护授权，缺少可验证 `bot_admin` 时不猜测管理员身份。
- **7 项知识业务工具**：`octo_configuration`、`octo_contacts`、`octo_knowledge_documents`、`octo_issues`、`octo_knowledge_preview`、`octo_knowledge_confirm`、`octo_report` 共用 `internal/octobusiness/` 业务服务与 `internal/octointegration/` 鉴权，参数不得自报身份或发送目标。
- **渠道会话** 来源按工作区批量查询。普通详情由 `GetSession` 独立核验，渠道绑定只授权受限历史投影。额外的继续会话判断复用只查询授权关系的接口。生成投影时不改写服务返回对象，实际回传时重新核验权限和 Bot 状态。
- **消息与附件可靠性**：入站先落 `octo_message_inbox` 再入队；报告走独立查询与内存文件投递，上传通过 Octo 官方预签名 GET → 存储 PUT → 原生消息流程（不带 Bot Token/Cookie、不跟重定向），上传前后复核权限。
- **工作区默认配置** `tenants.default_settings` 只保存各用途的模型 ID。模型列表按当前工作区计算 `default_for`，不会改写模型记录。后台任务按租户 ID 补读。默认模型与消息索引各有独立更新入口，常规租户更新排除这两列。搜索引擎继续使用提供方已有的默认标记。
- **新空间配额** `tenantService.CreateTenant` 统一填充默认配额，手动创建与注册入口共用同一规则。平台管理员批量更新现有空间时复用相同的配额解析逻辑。
- **配置与目录**：业务配置在原生 Vue/TDesign 页面完成；旧 `DATASOURCE_LOCAL_ROOTS` 只一次性导入数据库，运行不双读；禁用目录仅阻止后续同步与读取，不删除源目录或已入库 RAG 副本。
