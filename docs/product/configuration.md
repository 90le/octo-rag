# 配置指南

本文说明管理员和维护者如何在业问 · Octo RAG 界面配置知识助理、群与子区、协作策略、权限和日常维护。数据源同步语义与限额见[数据源与来源读取](datasources.md)，知识运营工作台见[知识运营工作台](knowledge-ops.md)，CLI 入口见[业问 Octo CLI](../../cli/README.md)（默认 `octo-rag`，`cli/` 下 `make compat` 生成本地兼容入口 `octo`/`weknora`，环境变量前缀 `OCTO_RAG_`）。

## 知识图谱存储

管理员仍需按知识库启用图谱并配置抽取。默认的 `GRAPH_ENGINE=postgres` 使用业务数据库（Lite 使用 SQLite），disabled 关闭图谱。旧版关闭开关只在未指定引擎时生效。升级前核对[图谱切换准备](../ops/deploy.md#图谱切换准备)。

同时启用 SQL 图谱和 Wiki 后，写入实体或更新页面时，系统在同一租户和知识库内按规范化的标题或 slug 匹配已发布页面，跳过 `index`。同名时优先选择实体页、概念页、摘要页，同类取 ID 最小的页面。智能体查图谱时可看到关联页面，读 Wiki 时可看到有证据的一跳关系，两侧均受文档和标签范围限制。升级不会自动回填历史关联。

SQL 图谱在同一知识库内按去除首尾空白、转小写后的名称合并实体，搜索和展示使用当前可见分块中的原始名称。智能体图谱工具先限定获授权的文档和标签，再沿共享实体查找两跳内的关系。停用、删除、未发布、解析未完成的资料和禁用分块不参与查询。分块编辑后，旧修订的图谱证据立即失效，重新索引不会恢复旧事实。旧图谱中无法定位到单个分块的属性和关系，只有相关分块全部可见且未经编辑时才会显示。

## 最短配置顺序

1. **资料空间与目录**：平台管理员在「知识库 → 资料空间」执行「发现已有挂载」「登记此空间」，并通过「授权已有目录」将相对目录授予目标工作区。
2. **模型与知识库**：在「设置 → 模型」按用途配置对话、向量、重排、视觉（Runcrate 填带厂商前缀完整模型名，见[模型配置](features-reference.md#runcrate)）与语音模型；新建文档/问答库并上传资料或接入 GitHub / 服务器文件夹数据源（「源码与文本只读」不向量化）。
3. **智能体与渠道**：创建智能推理 Agent；在「渠道接入 → 机器人 → 添加渠道」连接 Octo Bot（先验证真实 Bot 名称与 UID 再保存，同一 Bot 其他接收端停止后再启用）。管理员可在 Octo 渠道抽屉的「连接设置」查看只读「实时连接诊断」（最近收帧/心跳/ACK、失败计数、入站与执行队列深度、重连次数，不含正文与凭据）及系统运行态接口 `GET /api/v1/system/admin/runtime/status` 的 IM 队列指标（含 `parked_workers`、`total_enqueued`、`total_processed`）。
4. **私聊与群/子区**：私聊默认关闭，按需选「仅创建者」「创建者和 Bot 好友」或「仅白名单」（黑名单优先）；在「渠道接入 → 群与子区」绑定知识库（普通绑定允许查询已发布内容和获取原件，群内维护须单独授予维护权；可选「允许本区管理者建库」），并按需设置联系人与周报订阅。已授权的 Octo 会话按需开放只读 `octo_message_search` 工具（仅限当前会话，默认不自动注入历史上下文，禁止跨群参数覆盖）。

### 只查资料，不查代码仓

未设置内置工具列表时，网页和 IM 默认不启用「浏览只读来源」与「GitHub 发布查询」（[源码问答模板](../../config/agent_type_presets.yaml)会预选浏览工具，仍受数据源与快照授权限制）。仅需资料问答时，在智能体工具配置保留知识检索并取消勾选上述两项。上一轮失败、取消或无答复时，直接发送 `请重试上一个问题` 即可重试。

新建 IM 渠道默认选择 Octo，另可选择企业微信、飞书或 Lark。旧版钉钉、Mattermost、QQBot、Slack、Telegram、微信和云之家渠道仍可查看与删除，不能修改或启用。微信扫码登录接口已移除。

## 群、子区、知识库与配额

- **继承与解绑**：子区勾选「继承此 Bot 的主群查询」可继承查询和原件访问权限；解绑前先核对受影响的纯继承子区，解绑不删库、不撤销保留的维护授权。知识库仍存在任何直接、继承或仅维护使用时网页删库返回 `409`。
- **群成员与公网搜索**：普通 Bot 须写入「群聊提问 Bot UID 白名单」；群内维护须核验原生身份、`bot_admin`（平台未返回时可在「平台信息与角色核对」检查或使用测试白名单）与维护授权。主群「汇总子区问题」不授予子区写权。公网搜索须同时在「区域规则」（默认关闭、主群不继承到子区、私聊不随群开放）、Agent 与工作区搜索提供方开启。

### 知识库 IM 可见范围

所属工作区的管理员或所有者在「知识库 → 设置 → 共享管理 → IM 可见范围」选择范围并保存。仅将可供整个租户阅读的资料库设为公开。

- **仅指定群/机器人可查（含原件）**（`restricted`）为默认选项。只有绑定本库的群、子区或私聊机器人可查询已发布内容并获取原件。子区可继承主群绑定。
- **全员可查（含原件）**（`tenant_public`）允许本空间已授权的 IM 群、子区和私聊成员查询已发布内容并获取原件，无需逐群绑定。

两种选项都不含草稿，也不授予维护权限。私聊仍须通过创建者、好友或白名单策略，黑名单优先。群和子区须已核验并允许成员提问，子区还须验证子区成员身份。

私聊预览将显式绑定与全员可查的库合并去重。只使用全员可查的库也能启用私聊。公开库列表变化后需重新预览，保存时仅记录显式绑定。群和子区按直接绑定、继承和公开库去重统计。解除绑定后，公开库仍可查询并获取原件。

临时知识库不得设为租户公开。删除公开库前，租户管理员须先将 IM 可见范围改为「仅指定群/机器人可查（含原件）」。网页删除和群内删除确认都会重新核对公开状态及原有使用关系。使用范围页单独显示租户公开状态，表格保留区域绑定与维护授权。区域配置预览后如公开库列表变化，必须重新读取并预览。

切回默认选项后，下一轮或下一次权限复核立即移除公开范围的查询和原件访问权限，独立绑定仍然有效。没有可读库时不会搜索整个租户。调用知识库创建、PUT 或 PATCH 接口时可提交顶层字段 `im_visibility`，更新省略该字段保留原值。仅调整范围时可向 `/api/v1/knowledge-bases/{id}` 发送 PATCH 请求 `{"im_visibility":"restricted"}`。

### 单独调整知识库配置

知识库局部更新仅修改显式提交的字段，改换模型时保留已有分块、解析、图谱与问题生成配置。单文档 `token_limit` 省略或为 `null` 时沿用知识库预算，设为 `0` 时使用字符分块。更换向量模型或修复索引后，可调用 `POST /api/v1/knowledge-bases/{id}/rebuild-index`（`mode: "reembed"` 仅重建向量，省略或 `reparse` 重新解析）。

### 检索和文件存储

部署时设置 `RETRIEVE_DRIVER=postgres`，Lite 使用 sqlite。设置页展示内置引擎，不再提供外部向量库新增入口。历史记录保留名称和引擎类型，敏感字段脱敏，已退役的引擎标为不可用，不能连接或新绑定。仍有绑定时，删除存储、复制或删除知识库都会被拦截。迁移或解除绑定后可删除旧记录。

文件存储支持 `local` 和 `s3`。使用兼容 S3 的服务时，在存储设置中选择 S3，填写服务端点、区域、桶和访问凭据，按服务要求启用路径式寻址。部署方可用 `STORAGE_ALLOW_LIST` 限定可选项。旧厂商配置不会自动转换为 S3，切换前需另行核对桶、对象路径和读取权限。

### 新空间的存储配额

平台管理员在系统设置配置新空间默认配额（优先正整数 MB，未启用时用 GB，默认 10 GB；`1 GB = 1024 MB`），按数据库 → 环境变量 → 内置默认值解析。仅影响后续新建空间（含注册个人空间）；批量覆盖现有空间须另行确认。

### 文档审核和有效期

按文档启用审核后，须至少两名具备该库写权限的工作区管理员通过本人登录会话操作（员工代理与 API Key 不可代审）：

1. `GET /api/v1/octo/knowledge-bases/:id/documents/:knowledge_id/lifecycle` 读取 `fingerprint` 与 `review.revision`，所有 `PUT` 须携带最新值（冲突先重读）。
2. `submit` 提交 `product`、`owner`、`source_ref`、`version`、`valid_from` 与 `valid_until`（提交后立即暂停引用），另一名管理员执行 `approve` 后在有效期内可引用；内容变化或 `withdraw` 后须重审，冲突或版本替代使用 `conflict` / `replace` 并传入 `related_id` 与 `related_revision`。

## 产品助手转询规则

管理员在智能体「协作与专家」及「渠道接入 → 外部智能体」管理外部 Bot（一个目标绑定一个发问连接、专用群与目标 Bot，来源与专用群不可相同；架构原理见[协作与转询](architecture/collaboration-and-relay.md)）：

1. **配置与导入**：选定提问群/子区、发起角色与目标；可在「从能力说明导入」预览并补全名称、简称（≤24 字）、职责、别名、正反例与不负责范围（预览不保存、不发消息）。
2. **预检与限用**：保存草稿或「保存后预检」（仅只读验证连接与目标 Bot 均在专用群内，不建区、不发消息）；旧版本已取消且超时的未确认轮次在匹配原消息后不阻断重新启用。可在智能体或具体群/子区单独缩小可见目标或停用（渠道/智能体停用开关始终有效；日常推荐使用自动判断）。
3. **员工使用与追问**：员工在授权群/子区 `@` 入口机器人直接描述目标（最多同时委派 3 个产品；加「只查本地」不外询；30 分钟内短追问自动关联上一轮，写「新话题」开启独立子区；`/stop` 停止）。默认约 30 秒提示、约 60 秒提供 `继续`、`先答` 或 `停止`；取回附件直接要求发送或引用原题说 `查看文件` / `重发文件 <序号>`。

### 管理接口

工作区管理员登录会话可调用以下接口（不接受 API Key）：

- `POST /api/v1/octo/relay/profile/preview`：传入 ≤64 KiB `document` 纯文本（支持 `CAPABILITIES.md` / `SKILL.md` 格式），仅返回解析候选，不保存或外发。
- `GET/POST /api/v1/octo/relay/targets`、`GET/PUT .../{target_id}/rule`、`POST .../{target_id}/preview`：管理目标与修订（保存规则后自动暂停并递增修订；预览仅核对本地规则，词界匹配短英文别名）。
- `GET /api/v1/octo/relay/bots` 与 `.../{target_id}/preflight` / `enable` / `operations` / `pause`：提交当前 `revision` 与预检 `confirmation_token` 启用或暂停（默认每目标最多 5 个在途问题，`operations` 展示 `submitted`、`responses`、`answers`、`answer_rate`、`delivered` 与状态摘要）。

## 多智能体协作

在智能体「协作与专家」设置内部协作（关闭 / 自动 / 强制）、可承担角色开关（`allow_as_entry`、`allow_as_team_lead`、`allow_as_subagent`，仅收窄权限）与分类标签 `department_tag`（单行 ≤64 字），并独立保存外部咨询策略授权；无检索目标的子任务不继承父任务知识库。

- **模式、额度与时限**：智能体与 Octo IM 渠道「协作」页共用服务端 `ResolveCollaborationPolicy`（`GET/POST .../collaboration-policy(/preview)`，保存校验 `expected_revision` 防并发覆盖）。v1.4 新策略默认不限累计模型调用、Token、费用与内部成员执行时长（`0` 表示不限；存量缺省旧配置保留兼容 `600` 秒及并发 `3` 并标记待核对；Web 有限上限由 `WEKNORA_AGENT_WEB_COLLABORATION_MODEL_LIMIT` 与 `WEKNORA_AGENT_COLLABORATION_ENTRY_RESERVE` 控制）。
- **固定团队与备选模型**：固定团队可指定内部成员、外部助手与独立负责人；租户管理员可在主模型 `extra_config.team_fallback_ids` 配置 1–2 个同租户同协议备选模型（须配置一致的非空 `team_tool_contract`），仅在首流未打开且遇到限流/超时/暂不可用时依次回退。
- **群内控制与面板**：群内 `@` 机器人发送 `查看详情 [任务号]`、`停止任务 [任务号]`、`补充指令 [任务号] ...` 或 `继续追问 [任务号] ...`（仅限本人任务或获准管理员按编号停止；近期记录保留最多 8 项 / 24 小时）。Web 协作面板支持「取消整组」与「修订目标」（仅保留有效非循环依赖，选仅文字答复后本轮不再恢复文件投递）。

## 网页工作台、直复、审批与站点账号

- **对话原路回复与报告**：具备权限的 Octo 会话支持人工直复（正文 ≤ 20,000 UTF-8 字节，每次 ≤ 5 个附件、单文件 ≤ 20 MiB）与轮末自动回传；切换会话或撤权立即取消未发操作。「知识运营 → 运营报告」管理报告订阅与「当前范围成稿与分发」，状态可在「消息处理记录」排查。
- **工作区默认配置与消息索引**：在「设置 → 空间 → 默认配置」设定默认模型；在「消息管理」暂停或清空 `__chat_history__` 索引（更换 Embedding 模型前须先确认空间名清空旧索引）。
- **工作区助手与审批**：`builtin-weknora-assistant` 与「自动化」按创建者角色及权限上限执行（只读 / 默认逐次确认 / 自动恢复性修改）；网页会话人工审批挂起默认等 120 秒、7 天内可恢复（API Key 不支持挂起），IM 渠道遇需确认写操作直接拒绝。
- **站点账号登记册**：默认关闭，需配置 32 字节 `SYSTEM_AES_KEY` 与 `OCTO_CREDENTIAL_VAULT=enabled` 后由本人管理站点别名（禁止填密码/密钥，智能体/IM/嵌入/API Key 无权读取）。

## 沙箱、托管环境与技能管理

- **会话工作区**：Web/API 按会话绑定沙箱，执行命令或主动打开终端时才按需启动。旧配置中的用户分配模式和空置保留天数不再生效，保存时清除。升级不搬迁旧共享容器内的文件，仍需使用的文件请在升级前导出。
  - 曾启用 `WEKNORA_SANDBOX_USER_ALLOCATION=enabled` 的部署，请在编辑或删除旧配置前从旧版管理页释放共享 Docker 容器，或核对归属后手动移除（原版标签 `weknora_allocation=user`，也请核查 `weknora.allocation=user`）。
- **按智能体托管环境**：仅限创建者普通 Web 会话；在环境设 `managed_profile`（`office`/`data`/`browser`/`custom`）并在智能体设 `managed_sandbox`（最多 8 个候选 ID），要求会话独占且无额外挂载。

### 工作区持久化策略预设

管理员在「工作区持久化策略」或环境「运行配置」管理租户默认与环境收紧项（对应 API：`GET/POST/PATCH /api/v1/sandbox-configs/workspace-policy/persistence` 与 `.../:id/persistence-policy`）。保存须携带读取时的 `revision`、`expected_scope`、`preview_token` 与 `reason`；容量字段为 `file_bytes`、`session_bytes`、`user_bytes`、`tenant_bytes`，调低 `idle_days` 或 `versions` 须传 `confirm_shorter_retention: true`。

容量可用 GiB、MiB 或 B 输入整数，留空继承，`0` 停用对应额度。不能整除的旧值按 B 编辑，保存时精确到字节。可快捷选择修改理由，预览 Web 与 Octo IM 各自的生效权限、额度及来源。悬停可查看精确字节数，变更前后显示值相同时直接列出字节差异。

沙箱编辑抽屉的「运行配置」说明了两种运行环境。Web 使用配置的 Docker 镜像、网络模式、环境变量和资源上限。Octo IM 使用服务端审核的不可变镜像，禁用网络、根文件系统只读，不注入工作空间环境变量，硬上限为 2 核 CPU、3 GiB 内存、384 个进程和单次最长 600 秒执行时间（默认 120 秒）。`/workspace` tmpfs 默认 512 MiB，可在沙箱配置中通过 `workspace_tmpfs_mb` 调整（允许 256–2048 MiB 且不超过容器内存上限的一半，防止 OOM）；`/tmp` 固定为 256 MiB，`/tmp/` 与 `/workspace/tmp/` 不计入项目快照。

Octo IM 遵循已保存的「工作区持久化策略」，活动项目上限由策略会话额度与 `/workspace` tmpfs 安全余量（配置值的 75%，默认 512 MiB 时为 384 MiB）共同约束，单文件上限由策略 `file_bytes` 与活动项目上限共同约束（默认 100 MiB）。IM 渠道单附件直发上限默认 20 MiB，可在 Octo 渠道设置中通过 `max_attachment_mb` 配置（允许 1–100 MiB，单轮批处理上限自动按 `max(40 MiB, 2 × 单附件上限)` 计算），超过上限的文件保存后可登录网页版会话工作区下载。配置有效的 HTTPS `FRONTEND_BASE_URL` 可在提示中提供会话链接。通用 PPT 请求可交付离线 `.html` 或 `.htm` 演示稿，指定 PPTX 或 PDF 时按指定格式交付。

网页会话使用本地存储、独立远程环境和已绑定的智能体时，在持久化策略中同时开启 `enabled` 和 `web`。共享智能体还须满足提供方及环境的限制。每次访问都复核当前成员和共享授权，撤销后无法再通过原会话读取或保存。Lite、宿主机、技能安装及对象存储沿用原流程。

网页终端默认只连接正在运行的会话环境。只有点击启动或恢复（`provision=1`）才会按需准备环境。关闭或空闲断开后，服务会核验授权并尝试保存更改。由终端新建的环境在最后一个终端断开且没有聊天或后台任务占用时回收。多副本部署通过共享活动登记核对占用情况，查询失败时推迟回收。若权限仍有效但保存冲突或超限，服务会保留环境供重连处理。详见[网页会话工作文件](im-sandbox.md#网页会话工作文件)。

### Octo IM 办公环境推荐

通过配置接口启用：准备同计算配置的离线 `office` Docker 环境（`network=none`、无桌面/额外挂载），经 `POST /api/v1/skills/catalog/office-check/:config_id` 验证通过（探测证据进程内保留 1 小时），再在智能体 `im_managed_sandbox` 与渠道 `im_sandbox_candidate_ids` 各列最多 8 个候选 ID，按智能体清单顺序取交集分配（仅在首次绑定生效，失败不迁移或回退宿主）。

## 登记工作区技能

管理员可在「技能中心」按需登记两款内置技能。

- `builtin:minglue-ppt` v4.0.0 生成离线自适应 HTML5。点击 `imageSlot` 配图位或拖入本地图片（≤12 MiB）即可预览、还原或打印。图片不上传，刷新后恢复原稿。
- `builtin:executive-pptx` v3.0.0 生成原生可编辑 PPTX。配图位导出为虚线框和独立文本框，可按建议比例对齐照片并移除提示文字。

两者共用 5 套叙事剧本、34 种版式和 21 种图表。每页可用 `density` 选择冲击页（`impact`）、均衡页（`balanced`）或高密度页（`dense`），用 12×6 Bento 网格组合指标、图表、矩阵与配图。图表支持重点标色、基准线和增长括号。`logic-lint` 将标题、节奏、配图和论据建议写入 `qa_report.json` 的 `logic_audit`，提示不阻断生成，溢出和重叠仍须修正。

两款技能均支持明略 2026 官方版式与业问署名。也可通过 `POST /api/v1/skills/catalog` 登记，将 `source` 设为对应的内置技能标识，例如 `{"source":"builtin:executive-pptx"}`。

技能中心和上述接口也支持上传 ZIP 或 `SKILL.md`。归档根目录可附 ≤32 KiB `octo-runtime.json` 声明 `platforms`、`offline`、`requires`、`inputs`、`outputs`、`check_id`（与内置用例 `office-v1`/`spreadsheet-v1`/`render-v1` 校验）及 `templates` SHA-256。

### 按套件批量启用

在「技能集合」保存审核后的技能版本组后，经 `POST /api/v1/skills/catalog/suites/preview` 与 `apply`（附前次预览 `expected`，最多 50 集合 × 50 智能体，乘积 ≤ 250）按事务保存点批量启用/取消选用/禁用；集合变更不静默撤权，已有不同版本或显式撤权记录不被覆盖。

### 跨渠道技能包

上传压缩包上限默认 256 MiB（`MAX_SKILL_BUNDLE_SIZE_MB` 最高 512 MiB），解压总量 ≤ 512 MiB、单文件 ≤ 32 MiB、≤ 20,000 文件；脚本通过 `OCTO_SKILL_DIR`（兼容 `YEWEN_SKILL_DIR` / `WEKNORA_SKILL_DIR`）读取包内目录（详情见 [IM 沙箱](im-sandbox.md#边界与限制)）。纯指令技能不授予执行工具。

## MCP、嵌入渠道与客户端迁移

- **MCP 入口与回调**：工作区内置端点（`/mcp/:endpoint_id`）按端点绑定知识库与工具；CLI（`octo-rag mcp serve`）仅暴露检索与问答；独立服务（[独立 MCP 服务](../../mcp-server/README.md)，命令 `octo-mcp-server`，优先读取 `OCTO_MCP_BASE_URL` / `OCTO_MCP_API_KEY`，上传限定 `MCP_ALLOWED_UPLOAD_DIRS`）保留写工具。更改 MCP 服务地址或传输方式会清除旧凭据与自定义头。MCP OAuth 与 OIDC 回调分别依赖 `APP_EXTERNAL_URL`（`/api/v1/mcp-oauth/callback`）与 `FRONTEND_BASE_URL`（`/api/v1/auth/oidc/callback`）。可用 `GET /api/v1/agents/:id/effective-capabilities?channel=...&im_platform=...` 预览生效权限。
- **嵌入渠道与旧桌面迁移**：嵌入挂件使用 `/octo-widget.js`（全局 `Octo`，兼容旧对象 `Yewen` / `WeKnora`）；宿主后端校验登录后换取短效令牌并绑定唯一 `visitor_id`，切换账号调用 `Octo.refreshToken()`，历史通过 `GET /api/v1/embed/{channel_id}/sessions` 游标分页（默认 30、上限 50）。旧桌面客户端与 DeepSeek Harness 插件迁移见[客户端迁移指南](clients-and-sdk.md#desktop-migration)。

## Octo IM 企业内部开放知识库

渠道页已移除「内部开放知识库」入口，请在[知识库 IM 可见范围](#知识库-im-可见范围)配置访问。原生 IM 每轮按当前成员身份和有效知识库范围授权，无需另配员工名单或在更新文档后重新签发原件。仅依赖旧名单和分发配置的库须另行绑定或设为全员可查。旧版 `GET/PUT /api/v1/octo/open-knowledge`、`POST /api/v1/octo/open-knowledge/preview` 和历史快照保留兼容。

服务端实时核对有效文档库、发布状态、来源绑定和 SHA-256。可用来源包括有效的持久源文件、已发布手工文档的 Markdown 导出，以及归属和摘要可验证的旧上传。外部链接、未绑定资源、草稿、停用和已删除文档不可取件。发送前复核源和目标范围。渠道或私聊工具显式关闭 `allow_file_delivery` 时阻止原件发送。`allow_sandbox_shell`、`allow_sandbox_skills` 与 `allow_voice_transcription`（默认关闭，仅 User Bot 且转写文本不执行指令）均单独设置；同会话连续消息处理 `send_mode` 默认 `queue`（FIFO 顺序排队），可按需切换为 `steer`（仅在纯模型生成阶段融合同一发送者的纯文本补充，最多 4 次，进入工具/沙箱/子任务/投递后自动回退排队）；对话闲置自动过期 `session_idle_ttl_minutes` 默认 `0`（永不过期），开启后支持 `5–43200` 分钟（5 分钟至 30 天，前端支持分钟/小时/天换算），仅在普通提问触发惰性轮换并保留旧会话历史与工作区文件，在途任务、活跃会话锁及控制/取件指令不触发轮换。

### 定位开放资料原件

在已授权渠道通过启用文档列表工具的智能体按知识库、标题或文件名定位唯一已发布原件（同名多份仅在已核验私聊分页澄清，群内不展示候选明细；“最新”仅在完整知识库同来源可比较版本间判定）。定位不建工作副本、不发送附件，同轮 2 分钟内复用须重验成员与摘要；Office 原图按归档介质顺序读取，指定 PDF 页支持 `read_document.pdf_pages`（1～16 页，受控离线渲染，输入 ≤ 240 MiB）。

### 发送开放资料原件

明确说出唯一文件名与目标（本群、本子区、仅私发给我或原生 `@` 同事 / 指定原生群 ID）后由入口调用 `deliver_artifact` 发送（单件优先走 20 MiB 附件通道；超限或平台拒收且全员映射有效时走 `/api/v1/octo/original-pickups/:id` 取件入口，1 小时有效、单件 ≤ 4 GiB，须配置 `FRONTEND_BASE_URL` 与 `OCTO_ORIGINAL_PICKUP_IDENTITIES` JSON 映射）。

- **按类别批量交付**：指定可查库内完整相对目录（多库重名加 `[知识库ID]`），支持整批打包 ZIP（`manifest.json`，≤ 20 MiB）或逐件发送（允许部分交付）；中断后在原会话引用最初请求继续，重验原清单来源且不自动加入新文件，回执不明先对账不重发。

## 员工代理检索（可选） <a id="员工代理检索可选"></a>

工作区所有者可在 `/api/v1/tenants/:id/api-principal-config` 为 `signed_token` 模式应用配置 `employee_access`（映射 `subject`、`user_id` 与非空 `knowledge_base_ids`，要求应用具备 `retrieve` 且非全权密钥，每次请求取交集）。

- **CLI / MCP 员工模式**：可信启动器注入 `OCTO_RAG_HOST`、`OCTO_RAG_API_KEY` 与 `OCTO_RAG_EXTERNAL_USER_TOKEN` 后，仅开放 `octo-rag kb list`、`octo-rag search chunks` 及对应 MCP 只读工具（单库每次 ≤ 200 条），不授予会话、下载、维护或外发权限。
- **专家团队受限调用**：按需单独授予专家问答、团队委派、任务查询与 Markdown 下载后，按 UTC 日、工作区、应用、员工与目标统计额度，服务端最多等待 90 秒（中断超 100 秒后再查确认失败，不自动重跑）。
