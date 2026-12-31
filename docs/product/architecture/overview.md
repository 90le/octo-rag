# Octo 原生知识助理架构概览

本文是业问 · Octo RAG 架构、核心安全不变量与代码导航的总入口。分域细则见[智能体与工具](agent-and-tools.md)、[多智能体协作与外部转询](collaboration-and-relay.md)、[渠道接入与沙箱隔离](im-and-sandbox.md)；页面配置见[配置指南](../configuration.md)，运营工作台见[知识运营工作台](../knowledge-ops.md)，发布与待验收边界见[发布记录](../../ops/releases.md)与[验收台账](../../ops/acceptance.md)。

## 1. 核心产品与安全不变量

任何功能改动、重构或上游移植均不得削弱以下 12 条硬约束：

1. **服务端鉴权唯一权威**：身份、租户、群/子区归属与知识库权限仅由服务端实时核验，严禁依赖模型提示词、显示名称、正文、`GROUP.md`/`THREAD.md` 或用户自报 ID。
2. **未绑定不回退全库**：群、子区与私聊通过服务端准入后，查询与原件访问范围均为当前入口有效绑定和本租户非临时、未删除的 `tenant_public` 库的并集。无查询授权时拒绝或提示无授权资料，禁止回退全库检索或跨租户、跨群借权。每次复核重读可见范围，查询库 ID 参与会话权限指纹。
3. **草稿绝对不可进入公共问答**：未发布或停用文档在主检索、父/邻段补全、图谱查询与实体关系视图中均须过滤，草稿查询仅限具备维护授权的管理员。嵌入渠道文件代理每次读取时校验同空间资源绑定、知识库范围和文档可用状态，响应禁用公共缓存。
4. **查询权与维护权严格分离**：公开、直接绑定与子区继承均允许查询已发布内容和获取原件，不授予维护权。维护授权单独查验 `octo_scope_knowledge_grants`，不扩大查询或原件范围。解绑仅取消该绑定提供的访问，不删库、不撤销维护授权。租户公开库须先撤销公开才可从群内或网页删除。知识库仍存在任何直接、继承或仅维护使用时网页删库返回 `409`。
5. **多来源证据与边界诚实**：原始检索、质量复核和问题转换共享知识缺口的判断边界。检索故障、超时、无权、未同步或检索截断（`complete=false`）不得伪装成「知识不存在」或登记为知识缺口；支持回答已核实部分并声明边界。
6. **来源用途与源码只读边界**：源码默认不向量化、不自动执行；旧版 Office 按文件魔数内容识别并在无网隔离下转换（隔离不可用即失败，不降级无保护转换）。
7. **删除失败保持可见可重试**：单次删除中途失败须回到「失败」状态并写明原因，不得永久滞留「删除中」；删除数据源或知识库绝不删除原始宿主机目录或远端仓库。
8. **会话产物与投递统一通道**：Octo 明确创建且暂不发送时，仅在原授权下登记本轮沙箱成品，禁止发送。明确仅留沙箱时不登记。文本与二进制产物走同一登记与投递链，严禁按文件格式新增独立工具或开关；会话成品投递目标固定为原会话。已准入成员获取已发布原件时，须实时核验来源、版本、摘要和内部收件范围。显式关闭文件投递会阻止发送，沙箱 Shell 和技能开关互相独立。项目文件和会话附件不可借用原件权限。结果不确定时禁止自动重发导致重复投递。
9. **沙箱与能力独立授权**：`allow_sandbox_shell`、`allow_sandbox_skills`、`allow_file_delivery`、联网与 MCP各自独立布尔授权；Skill 只提供流程不是权限；旧 `allow_generated_files` 迁移不得自动扩权。沙箱私网端点需要部署与租户双方授权，保存配置和查询模板时只允许在原目标及请求范围内复用脱敏值。
10. **工具收敛与变更确认底线**：移除既有工具前须提供替代覆盖、兼容、迁移与回滚证据；群内维护变更须经原发起人预览确认且绑定操作编号、版本与过期时间。
11. **回复与运营幂等审计**：IM 消息先入 `octo_message_inbox` 再执行，发送重试不重跑模型；人工回复与运营报告外发须重验当前权限并留审计回执。
12. **四层验收严格分离**：源码检查、自动化测试、隔离环境验收与真实环境验收必须分开汇报，严禁以 `HTTP 200` 或单测通过替代真实端到端验收。

IM 在途任务按[三域分离与三道边界](im-and-sandbox.md#三域分离与三道边界)区分撤权、合法变更和运行故障，分别核验检索、已发布原件与生成结果交付。

## 2. 系统主链路与多副本运行

- **问答链路**：Web / 嵌入 / API / Octo IM 入站 → 服务端鉴权（身份、租户、群/子区范围与有效授权） → 主智能体与工具调度（`search_knowledge`、`delegate_agent`、受限业务工具） → 模型推理与引用/原件校验 → 持久化消息并经原会话输出。
- **知识入库链路**：上传或数据源同步 → 服务端鉴权与异步任务 → `docreader` / 隔离 Office 转换 → 文档、分块及对象存储 → 嵌入与向量/关键词索引（PostgreSQL 优先 `paradedb.score`） → 发布态过滤后进入检索与图谱/Wiki。
- **数据源接入**：`internal/container/datasource_extensions.go` 注册 GitHub 与服务器只读目录连接器；`datasource_local_files.go` 附加逐文件状态接口，目录授权对文档与源码快照同时生效（详见[数据源与来源读取](../datasources.md)）。
- **配置与存储约束**：应用内迁移通过 `migrations/embed.go` 嵌入，PostgreSQL（Octo `000119+`）与 SQLite（`000037+`）成对新增（见[开发流程](../../workflow/development.md)）；生产固定 `AUTO_MIGRATE=false`，持久化时间与查询边界统一使用 UTC。
- **多副本协作**：配置 Redis 时共享流停止事件、分布式限流、任务并发槽与同步计划通知；停机时先停止领取任务再逆序释放扩展与连接。Lite 模式采用单进程 SQLite（单写连接 + 独立读池）与内存队列，不链接本地沙箱。

## 3. 代码分布与改动导航

Octo 基于 Tencent/WeKnora v0.8.3（Go 模块路径保持 `github.com/Tencent/WeKnora`）演进，核心扩展与改动分布如下：

| 目录 / 模块 | 职责与边界 | 来源属性 |
|---|---|---|
| `internal/im/octo/`、`internal/im/` | Octo 适配器（Wukong WebSocket、收件幂等、转询、原件与渠道范围裁决） | Octo 新增/扩展 |
| `internal/octobusiness/` | 知识运营：问题登记与复测、联系人、运营报告与订阅、AI 质量复核 | Octo 新增 |
| `internal/octointegration/` | 群/子区范围、Bot 连接、目录授权、好友校验与外部转询持久层 | Octo 新增 |
| `internal/application/service/`、`repository/` | 业务服务、工作区策略、项目存储与智能体按 `dig.In` 分域装配 | 上游核心 + Octo 扩展 |
| `internal/agent/`、`internal/answerevidence/` | 智能体引擎、策略（`policy/`）、HITL（`hitl/`）、协作（`collaboration/`）与证据契约 | 上游核心 + Octo 扩展 |
| `internal/sandbox/` | 按会话隔离的 Docker 工作区与按需终端、`im_policy.go`、`im_binding.go`、`skill_paths.go` | 上游核心 + Octo 隔离 |
| `internal/datasource/`、`internal/sourceloc/` | GitHub 私有缓存与源码快照、服务器资料空间、Nextcloud/Feishu/Confluence | 上游核心 + Octo 扩展 |
| `internal/brand/`、`internal/productdocs/` | 品牌常量与内置产品文档索引（`docs/octo_guides.go`） | Octo 新增 |
| `frontend/src/views/integrations/`、`agent/editor/` | 渠道接入、知识运营工作台、智能体分域编辑器与聊天交互卡片 | Octo 新增/重构 |
| `cmd/octo-mount-broker/`、`deploy/octo/`、`patches/octo/` | 宿主机只读挂载代理、沙箱镜像/部署与草稿可见性守卫 | Octo 新增 |
| `cli/`、`client/`、`mcp-server/`、`docreader/` | `octo-rag` CLI、Go SDK、独立 MCP Server 与 Python 3.13 解析服务 | 上游/独立演进 |

## 4. 核心数据与权威存储

检索和知识图谱共用业务数据库。PostgreSQL 使用 pgvector、ParadeDB 和原生图谱表，Lite 使用 SQLite。停用图谱后跳过抽取，图谱读写接口返回空结果或直接完成，不清理已有图数据。退役向量引擎的存量绑定保留标识，不自动回退到默认引擎。

| 对象 | 权威存储与职责 |
|---|---|
| Bot 与渠道凭据 | `octo_connections`、`im_channels.credentials`：配 `SYSTEM_AES_KEY` 时按值 AES-GCM 加密；接口仅返回配置状态，永不回传明文 |
| 渠道、智能体与角色 | `im_channels`、`custom_agents`（含 `allow_as_entry`、`allow_as_team_lead`、`allow_as_subagent`、`department_tag`） |
| 群/子区与授权绑定 | `octo_scopes`（群/子区与继承/汇总策略）、`octo_scope_bindings`（查询多对多）、`octo_scope_knowledge_grants`（独立维护授权） |
| 外部专家与策略 | `octo_expert_policies`（租户/对象修订级外部咨询限制）、`octo_relay_claims`（补问与终态序号锚点） |
| 沙箱与工作区策略 | `workspace_policies`（租户级持久策略与环境收紧项）；沙箱配置绑定存 `sessions`，会话项目引用存 `im_channel_sessions.metadata` |
| 任务引用与控制 | `octo_task_refs`（多维隔离的任务索引）、`octo_task_controls`（原消息幂等控制与 CAS 屏障） |
| 资料、空间与原件 | 原生 KB/文档/数据源、`local_source_spaces` / `local_source_roots`（禁用 `DATASOURCE_LOCAL_ROOTS` 运行期双读）、`octo_original_batches` / `octo_file_deliveries` |
| 运营与消息账本 | `octo_knowledge_issues` / 事件 / 联系人、`octo_message_inbox`（先入库再执行）、`octo_report_schedules` / runs |

## 5. 当前已落地与尚未交付边界

- **已落地基线**：CLI/内置 MCP/REST 统一检索问答（`dsh-weknora`、`miniprogram/`、`cmd/desktop` 已退出主仓）、按租户/服务隔离的 MCP 目录与每用户 OAuth 2.0、`internal/agent/policy/` + `hitl/` 统一风险与审批门禁、Octo IM 无网 Docker 沙箱与受控项目原语、GitHub 私有 Git 缓存与断点续接同步。
- **尚未交付能力**（禁止当作现状引用）：单仓库双用途合并界面、GitHub App 组织级长期授权、Webhook 实时通知、外部写工具（Issue/Loop 创建）、GitLab 源码快照、历史快照按时间/配额自动回收、通用模型驱动交互卡与逐字流式回复（详见[能力清单](../../../internal/im/octo/CAPABILITIES.md)）。
- **外部写操作底线**：未来若接入外部写操作，必须具备独立连接、目的地映射、原生身份授权、预览确认、幂等键与审计；Skills 仅提供流程，永远不能赋权。
