# Octo RAG v1.x 已完成任务历史归档

本文件为冻结历史归档，集中保存从 `docs/roadmap/octo-rag/progress.json` 迁出的 198 项已完成（`completed`）任务记录（`T0000`–`T0710`），用于追溯历史 PR、主线提交 SHA 与分层验收证据。

- 冻结基线：`origin/main`（Wave 1 治理精简前账本 `plan_version: 2.7.0`）
- 现行待办、在途与阻塞任务请查阅 `docs/roadmap/octo-rag/PLAN.md` 与 `docs/roadmap/octo-rag/progress.json`
- 本归档只作历史依据，不再追加或修改

## 阶段 0 全面调查与基线（15 项）

### T0000 · IM 文件未送达排查

- **优先级 / 目标 / 层级**：`P0` · `G12,G6` · `A`（前置：`-`）
- **PR / 主线提交**：PR #562 · `bbebe2c6d89aa3da191d92cbc9f5c8e2d73262df`
- **证据（S / source）**：skills-and-delivery.md T0000 核对输出选择、存储与收件边界，线上个案根因未证实
- **证据（A / automation）**：数字条件三组先失败再通过。App 49126726339 中 IM、Octo、应用服务和业务包通过，含本轮选择、存储失败与超限测试

### T0001 · 模块与依赖清点

- **优先级 / 目标 / 层级**：`P1` · `G2,G3` · `S`（前置：`-`）
- **PR / 主线提交**：PR #595 · `ab5fd9a6d4b31142687efbd2fb3ee82938133160`
- **证据（S / source）**：维护基线按 Web、IM、CLI 和构建入口定位注册与授权，区分共享、可选、退出和待复查路径。

### T0002 · 上游差异基线

- **优先级 / 目标 / 层级**：`P1` · `G4` · `S`（前置：`-`）
- **PR / 主线提交**：PR #595 · `ab5fd9a6d4b31142687efbd2fb3ee82938133160`
- **证据（S / source）**：维护基线固定 732eec2232 与 d167127197。两批共 62 个重复冲突路径，严格审计 46 笔代码待核，未当作功能缺口。

### T0003 · 工程与开发基线

- **优先级 / 目标 / 层级**：`P1` · `G5,G7,G8` · `A`（前置：`-`）
- **PR / 主线提交**：PR #595 · `ab5fd9a6d4b31142687efbd2fb3ee82938133160`
- **证据（S / source）**：维护基线固定依赖声明、文件大小、镜像构建与 CI 步骤和两份样本。未做性能计时。
- **证据（A / automation）**：5 组脚本测试通过，复演 #568、#540 分别得到 2 和 6 个冲突路径。

### T0004 · 已上线能力盘点

- **优先级 / 目标 / 层级**：`P0` · `G6,G8` · `S`（前置：`-`）
- **PR / 主线提交**：PR #561 · `2224f73bc7d6d6fbd0b7eb7b169a6d8eb3eb6d18`
- **证据（S / source）**：PR #561 对照标签 410264f72 与 PRD 基线，盘点 Web、IM、文档、文件和沙箱五类证据及未验项

### T0005 · 重复能力对照

- **优先级 / 目标 / 层级**：`P1` · `G2,G3,G14` · `S`（前置：`T0001,T0002`）
- **PR / 主线提交**：PR #595 · `ab5fd9a6d4b31142687efbd2fb3ee82938133160`
- **证据（S / source）**：维护基线对照两端 CLI、两类 MCP、DSH、工具、IM 和 Wiki 的权限、输出、恢复及替代条件。

### T0006 · 退出风险清单

- **优先级 / 目标 / 层级**：`P1` · `G2,G8` · `S`（前置：`T0001`）
- **PR / 主线提交**：PR #595 · `ab5fd9a6d4b31142687efbd2fb3ee82938133160`
- **证据（S / source）**：维护基线列明四类退出风险、替代、验证和回退。保留 Lite 服务、服务端沙箱与 71 篇嵌入资料。

### T0007 · 核心回归基准

- **优先级 / 目标 / 层级**：`P0` · `G6,G8` · `I`（前置：`T0004`）
- **PR / 主线提交**：PR #562 · `bbebe2c6d89aa3da191d92cbc9f5c8e2d73262df`
- **证据（S / source）**：对照 tests/lite_smoke、TestScopeIsolationAndInheritance、TestFileDeliveryCrashWindowsAndRecovery 的临时库和模拟平台路径
- **证据（A / automation）**：GitHub App 49126726339 非缓存通过 internal/octointegration、application/service、im、im/octo，权限范围专项 49126726335 通过
- **证据（I / isolated）**：App 49126726339 具名 TestLiteEditionEndToEndSmoke 通过，临时 SQLite、实际子进程和模拟模型验证文档上传索引、两次检索、流式问答和历史；临时库权限与模拟文件回执为包级通过，不含真实业务

### T0009 · 转询能力核查

- **优先级 / 目标 / 层级**：`P0` · `G9,G3` · `S`（前置：`-`）
- **PR / 主线提交**：PR #561 · `2224f73bc7d6d6fbd0b7eb7b169a6d8eb3eb6d18`
- **证据（S / source）**：PR #561 核对成员可见性、子区收答游标、原题引用与归档限制，分别列出两目标待验项和替代接口

### T0010 · 原件恢复与独立修复

- **优先级 / 目标 / 层级**：`P0` · `G12` · `I`（前置：`T0000`）
- **PR / 主线提交**：PR #568 · `2912f0519d27cfa89204cb011a74970eda676402`
- **证据（S / source）**：internal/im/octo_resend.go 与 octo/artifact_input.go，在调用模型和创建沙箱前核验原问题或已确认附件。
- **证据（A / automation）**：原件、歧义、权限、取消、失败和回执不明回归通过，#568 App、adapter 通过。
- **证据（I / isolated）**：本地 SQLite 映射与模拟传输回放，重发摘要相同，模型和沙箱调用为零。只覆盖已保存的单份成果；普通文本答复 ID、多文件选择和提交前恢复另验。

### T0011 · 更名前清点

- **优先级 / 目标 / 层级**：`P1` · `G1,G8` · `S`（前置：`-`）
- **PR / 主线提交**：PR #595 · `ab5fd9a6d4b31142687efbd2fb3ee82938133160`
- **证据（S / source）**：维护基线记录仓库权限、引用、远端、工作区及 CI 快照，列出切换、验证、回退和待核实的外部接入。

### T0012 · 独立仓库更名

- **优先级 / 目标 / 层级**：`P1` · `G1,G8` · `R`（前置：`T0011,T0001`）
- **PR / 主线提交**：PR #597 · `7295e4ecb78bffd38360d760787540780a833340`
- **证据（S / source）**：更名前单独核对授权、权限、回退、活动 PR 与工作流。仅变更 GitHub 仓库地址和引用，保留本地目录、上游、模块路径与存储配置。
- **证据（A / automation）**：地址适配 PR 检查通过。合入时并行引入的退役守卫误报两条同仓旧链接，按相同资源路径复演。
- **证据（I / isolated）**：新地址独立浅克隆读取 VERSION，切换前后仓库 ID、主线、保护规则、47 个标签和工作流快照相同。
- **证据（R / real）**：90le/octo-rag 已启用，旧 Git 地址仍指向同一提交，旧 PR 链接和 v1.0.2 可读。新地址推送、PR、CI 及合并已实测，第三方独立客户端未逐一联验，T0312 后续复核。

### T0013 · 全站交互基线

- **优先级 / 目标 / 层级**：`P0` · `G13,G14` · `S`（前置：`-`）
- **PR / 主线提交**：PR #564 · `5ab335f4d14984ed800b1223fa0bea22000e4cd1`
- **证据（S / source）**：experience-and-consolidation.md T0013 路由角色清单，隔离 Chrome 采集知识运营、渠道、Wiki 截图与 GET 记录，复现同库双轮询

### T0014 · 专家与接入基线

- **优先级 / 目标 / 层级**：`P1` · `G6,G15` · `S`（前置：`T0004,T0514`）
- **PR / 主线提交**：PR #595 · `ab5fd9a6d4b31142687efbd2fb3ee82938133160`
- **证据（S / source）**：维护基线核对模板存储、渠道委派和员工应用的授权差异，固定三组同题评分方法，未宣称真实专家效果。

### T0015 · 集团接入核实

- **优先级 / 目标 / 层级**：`P0` · `G15,G18` · `S`（前置：`-`）
- **PR / 主线提交**：PR #561 · `2224f73bc7d6d6fbd0b7eb7b169a6d8eb3eb6d18`
- **证据（S / source）**：PR #561 核对员工、组织、应用和 MCP 授权路径，记录未知协议及最小隔离样例，未联验

## 阶段 1 产品边界与工程基础（6 项）

### T0101 · 产品维护清单

- **优先级 / 目标 / 层级**：`P1` · `G2,G8` · `A`（前置：`T0005,T0006`）
- **PR / 主线提交**：PR #598 · `23126b22e1a228180846ec4ee4ccf2827da3927e`
- **证据（S / source）**：config/octo_modules.json 登记 31 个模块、依赖、替代与复查条件，未知路径保留待复核。
- **证据（A / automation）**：固定基线全部 7563 个跟踪文件已归类。目录与依赖校验、合成新增路径测试通过。

### T0102 · 退出守卫

- **优先级 / 目标 / 层级**：`P1` · `G2,G4` · `A`（前置：`T0101`）
- **PR / 主线提交**：PR #598 · `23126b22e1a228180846ec4ee4ccf2827da3927e`
- **证据（S / source）**：新增已退出路径、工作流或依赖触发检查，混合改动保留共享修复。
- **证据（A / automation）**：8 个模块测试与 CI 通过。仓库更名原路径回放补测覆盖误报、其他仓库和新增引用。

### T0103 · 品牌配置

- **优先级 / 目标 / 层级**：`P1` · `G1` · `A`（前置：`T0001`）
- **PR / 主线提交**：PR #599 · `4eb5ffb0667512d1bba5b736f2ead93f2dda4224`
- **证据（S / source）**：config/octo_brand.json 分开声明目标文案、协议例外与旧配置读取边界。
- **证据（A / automation）**：13 项品牌测试和身份守卫通过，保护旧配置、第三方名称与技术字段。

### T0104 · 统一工程入口

- **优先级 / 目标 / 层级**：`P1` · `G5,G7` · `A`（前置：`T0003`）
- **PR / 主线提交**：PR #599 · `4eb5ffb0667512d1bba5b736f2ead93f2dda4224`
- **证据（S / source）**：scripts/octo.py 统一接手、环境、差异、自检、权限及清理预览，保留原脚本。
- **证据（A / automation）**：12 项工程入口用例与 25 项原工具测试通过，含无参数、只读和退出码。

### T0106 · 依赖边界检查

- **优先级 / 目标 / 层级**：`P1` · `G3,G5` · `A`（前置：`T0101`）
- **PR / 主线提交**：PR #598 · `23126b22e1a228180846ec4ee4ccf2827da3927e`
- **证据（S / source）**：按模块检查 Go 和前端直接反向依赖。动态导入仍需人工核对。
- **证据（A / automation）**：9 个既有例外按文件和具体目标登记，新增越界、例外复用和移除重引入测试通过。

### T0107 · 构建文件模式

- **优先级 / 目标 / 层级**：`P1` · `G5,G8` · `A`（前置：`T0003`）
- **PR / 主线提交**：PR #599 · `4eb5ffb0667512d1bba5b736f2ead93f2dda4224`
- **证据（S / source）**：按提交检查文件模式和关键资源，可恢复可执行位并核对完整 POSIX 目录。
- **证据（A / automation）**：Git 模式、三种 umask 和忽略未提交文件用例通过，Linux CI 实查解包权限。非 root 容器验证归 T0607。

## 阶段 2 上游迁移自动化（10 项）

### T0201 · 迁移账本

- **优先级 / 目标 / 层级**：`P1` · `G4,G8` · `A`（前置：`T0002,T0101`）
- **PR / 主线提交**：PR #604 · `e049a53530bac52a06dac35294b388504f449395`
- **证据（S / source）**：config/octo_port.json 按上游完整 SHA 记录窗口、处理依据和剩余项。
- **证据（A / automation）**：7 项账本测试含重复导入、并发写冲突与断点续做。

### T0202 · 差距分类

- **优先级 / 目标 / 层级**：`P1` · `G4` · `A`（前置：`T0201`）
- **PR / 主线提交**：PR #604 · `e049a53530bac52a06dac35294b388504f449395`
- **证据（S / source）**：明确区分已迁、等效、部分、退出和待复核。
- **证据（A / automation）**：固定增量窗口识别 10 个提交和 6 个上游 PR，9 个需复核，1 个待计划，不能推断功能缺失数。

### T0203 · 冲突预演

- **优先级 / 目标 / 层级**：`P1` · `G4,G3` · `A`（前置：`T0201`）
- **PR / 主线提交**：PR #604 · `e049a53530bac52a06dac35294b388504f449395`
- **证据（S / source）**：脚本共用三方预演并显式标注无法判断的情况。
- **证据（A / automation）**：两个历史窗口识别 62 个重复冲突路径，单笔及范围预演已复跑。

### T0204 · 混合提交拆分

- **优先级 / 目标 / 层级**：`P1` · `G2,G4` · `A`（前置：`T0202,T0102`）
- **PR / 主线提交**：PR #604 · `e049a53530bac52a06dac35294b388504f449395`
- **证据（S / source）**：依据产品模块清单分类退出、核心修复、未知与混合路径。
- **证据（A / automation）**：混合路径不能整笔自动排除，临时分叉 Git 仓库测试通过。

### T0205 · 品牌适配

- **优先级 / 目标 / 层级**：`P1` · `G1,G4` · `A`（前置：`T0103`）
- **PR / 主线提交**：PR #599 · `4eb5ffb0667512d1bba5b736f2ead93f2dda4224`
- **证据（S / source）**：只转换产品展示用语，预览、显式写入与保护例外共用同一配置。
- **证据（A / automation）**：13 项测试覆盖重复执行字节一致、混合字段、暂存隔离和错误配置拒绝。

### T0206 · 迁移编号适配

- **优先级 / 目标 / 层级**：`P1` · `G4,G5` · `I`（前置：`T0203`）
- **PR / 主线提交**：PR #604 · `e049a53530bac52a06dac35294b388504f449395`
- **证据（S / source）**：源迁移只在新增且同名双库完整配对时预览映射，历史迁移不改写。
- **证据（A / automation）**：不完整、已修改和重复脚本均拒绝。
- **证据（I / isolated）**：隔离 PG17 与内存 SQLite 用 #4822 的最小租户表验证 134→167、51→83 编号碰撞及旧行保留。未接生产或升级整库。

### T0207 · 批次计划与交付报告

- **优先级 / 目标 / 层级**：`P1` · `G4,G7` · `A`（前置：`T0203,T0204,T0205`）
- **PR / 主线提交**：PR #604 · `e049a53530bac52a06dac35294b388504f449395`
- **证据（S / source）**：计划按模块和依赖分批，报告分别列提交、PR、功能、未归组与阻塞。
- **证据（A / automation）**：7 项测试覆盖依赖环、冲突、缺少证据、重入和原子写入。

### T0209 · 历史批次回放

- **优先级 / 目标 / 层级**：`P1` · `G4,G8` · `I`（前置：`T0206,T0207`）
- **PR / 主线提交**：PR #604 · `e049a53530bac52a06dac35294b388504f449395`
- **证据（S / source）**：octo_replay 固定窗口与 Wiki 分支净范围。
- **证据（A / automation）**：回放脚本 6 项、双库 2 项通过。
- **证据（I / isolated）**：10 笔窗口验证重复、遗漏、误跳及二次计划一致。Wiki 5 笔独立预演 7 条不同冲突路径，整组预演 3 条。

### T0210 · 迁移命令与指南

- **优先级 / 目标 / 层级**：`P1` · `G4,G7` · `A`（前置：`T0209,T0104`）
- **PR / 主线提交**：PR #604 · `e049a53530bac52a06dac35294b388504f449395`
- **证据（S / source）**：结合 #599，统一入口 scripts/octo.py upstream，使用说明见上游移植流程。
- **证据（A / automation）**：固定窗口实跑 status、plan、preview、verify 与 report，JSON 可解析。未决项使 verify 非零，账本字节未变。

### T0211 · 重复能力提示

- **优先级 / 目标 / 层级**：`P1` · `G4,G14` · `A`（前置：`T0005,T0202,T0013`）
- **PR / 主线提交**：PR #604 · `e049a53530bac52a06dac35294b388504f449395`
- **证据（S / source）**：路径与语义仅提供重复候选，不自动删除。
- **证据（A / automation）**：既有实现、互补能力、旧入口与误判样本通过。

## 阶段 3 项目瘦身与品牌统一（12 项）

### T0301 · 产品展示身份

- **优先级 / 目标 / 层级**：`P1` · `G1` · `A`（前置：`T0205`）
- **PR / 主线提交**：PR #638 · `6f0a9f836681cd9032ee0d5d0bebbba1ea6e2efa`
- **证据（S / source）**：对照登录、导航、六种语言、帮助与 README。按确认仅改两个默认浏览器标题，保留配置与会话标题、登录、导航、标志和第三方专名。
- **证据（A / automation）**：身份与协议断言、前端测试、类型检查、构建通过。隔离 Chrome 禁用脚本核对两个 HTML 初始标题，未验实际嵌入客户端。

### T0302 · CLI 安装与兼容

- **优先级 / 目标 / 层级**：`P1` · `G1,G8` · `I`（前置：`T0103,T0005`）
- **PR / 主线提交**：PR #610 · `48f3d58f53a4ab2c1b62ca451c16085601f575ac`
- **证据（S / source）**：默认只安装 octo-rag，兼容命令按需构建，保留旧配置与协议。
- **证据（A / automation）**：35 个 Go 包、vet、Windows 和 Ubuntu CLI 检查通过。
- **证据（I / isolated）**：三个入口回放旧配置、模拟 API、JSON、写确认 exit 10 和只读 MCP，已有 octo 未被覆盖。

### T0303 · 技能和命令示例

- **优先级 / 目标 / 层级**：`P1` · `G1,G7` · `A`（前置：`T0302`）
- **PR / 主线提交**：PR #621 · `ca000a32e62a6d42eb3ea8779cd1b2f521b41746`
- **证据（S / source）**：结合 #610 和 #612，同步内置帮助、技能、集成页、SDK 和 MCP 示例，保留旧协议、配置和只读工具。
- **证据（A / automation）**：隔离二进制检查 22 组示例帮助，技能、API 和 MCP 模拟回放通过，未执行真实写操作。

### T0304 · 小程序退出

- **优先级 / 目标 / 层级**：`P1` · `G2` · `A`（前置：`T0102`）
- **PR / 主线提交**：PR #614 · `2b334ea7752d77adac4be4d53041d82c02562a30`
- **证据（S / source）**：移除小程序客户端，保留微信和企业微信渠道，原指南指向 Web 与 IM。
- **证据（A / automation）**：清点 31 个文件，迁移入口、Web 4 项与 IM 50 项回归，PR CI 通过。

### T0305 · DSH 退出

- **优先级 / 目标 / 层级**：`P1` · `G2,G6` · `I`（前置：`T0102,T0302`）
- **PR / 主线提交**：PR #617 · `d32ef75fa28050839bbf40655bf0070cfea8c63e`
- **证据（S / source）**：退出 DSH 专属插件与构建，迁移知识接口契约。保留迁移说明和旧安装，不自动搬迁凭据。
- **证据（A / automation）**：专用目录退出守卫与 PR CI 通过。
- **证据（I / isolated）**：独立副本 API 6 项、CLI 和 MCP 497 项通过，未连接外部宿主。

### T0306 · 桌面与服务端解耦

- **优先级 / 目标 / 层级**：`P1` · `G2,G3` · `I`（前置：`T0102,T0007`）
- **PR / 主线提交**：PR #620 · `bfbef951549dfff9bac7fcd35e3da46afa630ae0`
- **证据（S / source）**：分离原生宿主与 Lite 服务端，保留 Docker 沙箱、终端、历史文件和既有客户端鉴权。
- **证据（A / automation）**：两种服务端构建、Go 聚焦 56 项、旧标签 3 项、前端 31 项和最终 CI 通过。
- **证据（I / isolated）**：Lite 隔离进程与原绑定、远端桌面和历史路径回归通过。真实 Docker 交错专项另列 T0405。

### T0307 · 桌面工程退出

- **优先级 / 目标 / 层级**：`P1` · `G2` · `I`（前置：`T0306`）
- **PR / 主线提交**：PR #620 · `bfbef951549dfff9bac7fcd35e3da46afa630ae0`
- **证据（S / source）**：退出 Wails、原生安装包和专用发布路径，保留旧指南地址。
- **证据（A / automation）**：退役守卫、文档检查与独立服务端、前端构建通过。
- **证据（I / isolated）**：隔离构建与 Lite 运行验证不依赖宿主桌面，未移动任何用户安装或数据。

### T0308 · 产品文档迁移

- **优先级 / 目标 / 层级**：`P1` · `G2,G6` · `A`（前置：`T0102`）
- **PR / 主线提交**：PR #605 · `1cf2556cd24fef2a4c9518df0a1c23ff8f2e3f88`
- **证据（S / source）**：71 篇指南迁入 docs/guides，包含 15 篇 API 文档，保留内嵌检索和原链接。
- **证据（A / automation）**：文档检查、产品帮助构建、内嵌索引与助手工具检索测试通过。

### T0309 · 独立站退出

- **优先级 / 目标 / 层级**：`P1` · `G2,G5` · `A`（前置：`T0308`）
- **PR / 主线提交**：PR #605 · `1cf2556cd24fef2a4c9518df0a1c23ff8f2e3f88`
- **证据（S / source）**：移除独立官网和文档站构建，保留服务端帮助、版本检查和存量入口。
- **证据（A / automation）**：Linux 文档、站点退出守卫与主程序 CI 通过。

### T0311 · 其他候选复核

- **优先级 / 目标 / 层级**：`P2` · `G2,G8` · `S`（前置：`T0101`）
- **PR / 主线提交**：PR #653 · `ef4b22c720705b59bfa7387725342281c748d29a`
- **证据（S / source）**：逐项核对分发、部署、SQLite、语言、SDK、嵌入、示例、存储和其他渠道。维护策略见 docs/workflow/upstream.md，未确认的调用保留。

### T0312 · 更名后兼容复核

- **优先级 / 目标 / 层级**：`P1` · `G1,G8` · `R`（前置：`T0012,T0301,T0302,T0309`）
- **PR / 主线提交**：PR #638 · `6f0a9f836681cd9032ee0d5d0bebbba1ea6e2efa`
- **证据（S / source）**：复核 #597 更名后的主仓、CLI、帮助、发布和部署引用，旧链接保留在历史记录。本机目录和 Go 模块未改。
- **证据（A / automation）**：两个入口身份检查与构建通过；对比 v1.0.2，VERSION、Compose 和配置模板未变化。
- **证据（I / isolated）**：本地工作区与 origin 核对通过，未改已有工作树或数据卷。
- **证据（R / real）**：GitHub 新旧路径对应同一仓库 ID，Git 两端 main 与 v1.0.2 引用一致，新路径 PR 与已有 Release 可读。未重新发布、未访问生产或验证第三方客户端。

### T0313 · 工程收敛

- **优先级 / 目标 / 层级**：`P2` · `G2,G5` · `A`（前置：`T0307,T0309,T0311`）
- **PR / 主线提交**：PR #653 · `ef4b22c720705b59bfa7387725342281c748d29a`
- **证据（S / source）**：退出营销工程，保留同源许可，净减 39 个文件、467898 字节。
- **证据（A / automation）**：模块 10 项、品牌 13 项、迁移 9 项及 App CI 通过。

## 阶段 4 架构与扩展（46 项）

### T0401 · 扩展边界

- **优先级 / 目标 / 层级**：`P1` · `G3,G4` · `A`（前置：`T0106,T0203`）
- **PR / 主线提交**：PR #608 · `7195c5f652cad50d8190b552c8dadca7134c8c9d`
- **证据（S / source）**：结合 #598、#604 模块清单及冲突热点，复用注册表和依赖注入。缺少渠道工厂或有效实例时不接管。
- **证据（A / automation）**：31 项渠道测试覆盖未注册、空适配器、失败释放和恢复。

### T0402 · 渠道能力接口

- **优先级 / 目标 / 层级**：`P1` · `G3,G6` · `A`（前置：`T0401`）
- **PR / 主线提交**：PR #608 · `7195c5f652cad50d8190b552c8dadca7134c8c9d`
- **证据（S / source）**：沿用渠道消息、编辑、审批、文件及恢复接口，缺少能力按渠道降级。
- **证据（A / automation）**：隔离回放 Octo、无卡片通道及企业微信适配路径，覆盖角色限制、投递恢复。未向真实群外发。

### T0403 · 技能与工具注册

- **优先级 / 目标 / 层级**：`P1` · `G3,G6,G10` · `A`（前置：`T0401`）
- **PR / 主线提交**：PR #613 · `8dd553079d23fdaa4dbbadbf98a6eb367037e49b`
- **证据（S / source）**：沿用统一工具注册与授权门禁，取消后不启动工具。
- **证据（A / automation）**：四包 55 项与 51 个子场景覆盖能力缺失、审批、取消、旧技能命令和只读范围。

### T0404 · 协作运行时

- **优先级 / 目标 / 层级**：`P1` · `G3,G6` · `I`（前置：`T0402,T0403`）
- **PR / 主线提交**：PR #613 · `8dd553079d23fdaa4dbbadbf98a6eb367037e49b`
- **证据（S / source）**：Web 与 IM 共用调度与任务状态，传入可信身份并收紧子任务可用范围。
- **证据（A / automation）**：协作、渠道和工具回归及 PR CI 通过。
- **证据（I / isolated）**：模拟群、子区、私聊与 Web，复核工具、知识库和投递范围，测试子任务完成后由主任务汇总。

### T0405 · 沙箱生命周期

- **优先级 / 目标 / 层级**：`P1` · `G3,G6,G8,G11` · `I`（前置：`T0401,T0306`）
- **PR / 主线提交**：PR #632 · `4eabb8d78449d0f28ce7d412211a7374ea96bce4`
- **证据（S / source）**：按可信来源隔离 Web 与 IM，会话原有文件不迁移。Docker 专项工作流要求实际运行，跳过不计通过。
- **证据（A / automation）**：GitHub 托管 Linux 通过服务端判源、终端鉴权及历史会话检查。
- **证据（I / isolated）**：隔离构建真实 Docker 容器，Web 先开、IM 先开、并发同名文件摘要、跨租户和错误绑定拒绝、资源限制、终端和恢复通过。未接生产。

### T0406 · 前端模块注册

- **优先级 / 目标 / 层级**：`P1` · `G3,G6` · `A`（前置：`T0401`）
- **PR / 主线提交**：PR #622 · `507e570a015861609e2e31f94c43bfeda8b3d34a`
- **证据（S / source）**：工作区菜单与路由复用注册表，禁用能力或撤销权限后退出失效页面，保留删除影响检查。
- **证据（A / automation）**：聚焦 126 项及补充的路由与空间切换 24 项回归通过。Chrome 合成账号验证和最终前端 CI 通过。

### T0407 · 数据与模型适配

- **优先级 / 目标 / 层级**：`P1` · `G3,G8` · `A`（前置：`T0401`）
- **PR / 主线提交**：PR #619 · `4dcac13c15a905b0f2ac0568f710fb8364c64bf0`
- **证据（S / source）**：以注册表返回连接器，检索驱动按顺序去重，按需启用配置的文件服务与模型提供方。
- **证据（A / automation）**：五包原生回归及 CI 通过，覆盖未注册项、缺配置、缺表启动和驱动注入。未连接真实供应商。

### T0408 · 解析器扩展

- **优先级 / 目标 / 层级**：`P1` · `G3,G8` · `A`（前置：`T0401`）
- **PR / 主线提交**：PR #619 · `4dcac13c15a905b0f2ac0568f710fb8364c64bf0`
- **证据（S / source）**：解析能力按首个有效注册与当前可用连接返回，断开后丢弃远端缓存，保护文件类型切片。
- **证据（A / automation）**：固定引擎发现、回退与兼容测试通过，含隔离路由子用例及原生 docparser 包聚焦回归。

### T0409 · 通用任务设施

- **优先级 / 目标 / 层级**：`P1` · `G3,G5` · `I`（前置：`T0401`）
- **PR / 主线提交**：PR #623 · `62f5807ed12c2a058b9fcdbf8da5901d16e96e48`
- **证据（S / source）**：停止与清理分阶段处理，按所有者确认删除结果，复用原任务归属、监听器和消息队列。
- **证据（A / automation）**：15 项原生回归及 PR CI 通过。
- **证据（I / isolated）**：隔离仓储失败、批次中断、短计数、监听异常及重试，未确认会话保留通知。

### T0410 · 扩展样例回放

- **优先级 / 目标 / 层级**：`P1` · `G3,G4` · `I`（前置：`T0404,T0405,T0406,T0407,T0408,T0409`）
- **PR / 主线提交**：PR #632 · `4eabb8d78449d0f28ce7d412211a7374ea96bce4`
- **证据（S / source）**：结合 #608、#619、#622、#631 比较共享文件与扩展注册。样例和重复实现取舍见维护基线。
- **证据（A / automation）**：模块守卫、连接器、前端注册及 Docker 隔离检查通过。
- **证据（I / isolated）**：模拟注册缺失、启停、接管失败、版本替换、固定归档重装和卸载，实际容器另验恢复。未测试真实第三方服务。

### T0411 · 可信委派与应用授权

- **优先级 / 目标 / 层级**：`P1` · `G3,G6,G15,G18` · `I`（前置：`T0014,T0404,T0412`）
- **PR / 主线提交**：PR #630 · `48a76e3e1c99e4def9e02dbb820e86fcb2d4e16b`
- **证据（S / source）**：应用和签名员工只读检索不赋予委派权。建立、恢复与执行时复查 Web、IM、应用和父任务主体。
- **证据（A / automation）**：原生五包 59 项通过，覆盖显式身份、空授权、混合及错误调用者、审批、重试、恢复和撤权。
- **证据（I / isolated）**：隔离上下文及模拟渠道回放合法调用与跨租户拒绝，未使用真实集团客户端。

### T0412 · 员工与应用授权

- **优先级 / 目标 / 层级**：`P0` · `G18,G15` · `I`（前置：`T0015,T0004`）
- **PR / 主线提交**：PR #565 · `568cfce9376d9c6c05d5c90259891abbfb63cc5f`
- **证据（S / source）**：employee_access 映射和服务端员工身份检查，仅对受限应用开放知识库发现、检索。
- **证据（A / automation）**：中间件、处理器与审计测试通过，#565 Linux App 含 Lite 服务回放通过。
- **证据（I / isolated）**：本地 Lite 员工检索子用例覆盖空交集、文档停用后旧索引、恢复和成员及应用撤权。本机完整进程退出受 Windows 信号限制。真实集团目录及长请求中途撤权未验。

### T0413 · LLM 关流与 IM 池止血

- **优先级 / 目标 / 层级**：`P0` · `G20,G6,G3` · `I`（前置：`-`）
- **PR / 主线提交**：PR #766 · `2736ddcd31a860e84be29d82df3ab3c6e1fab24f`
- **证据（S / source）**：核对快速问答、智能体、IM、Web 与 MCP 的错误终态、回退与持锁清理。独立复核的隔离标记、部分答复和历史状态问题已复验。
- **证据（A / automation）**：PR #766 检查通过，运行记录 50718531589、50718531495、50718531498。流式、引擎、回退、消息持久化和队列故障回归通过。
- **证据（I / isolated）**：以静默关流模型替身串联实际流式插件与三类消费端。Web 记录回退并关流，IM 流式和非流式交替十轮均退出，MCP 返回错误。单工作线程与模拟 Redis 验证异常清理期间其他请求可处理，停机写标记失败仍持锁。未制造真实容器故障。

### T0414 · 跨渠道与平台安全加固

- **优先级 / 目标 / 层级**：`P0` · `G20,G18,G15` · `I`（前置：`-`）
- **PR / 主线提交**：PR #767 · `7a3e98f4582f626ef937a07152bd14cd25fe8dd9`
- **证据（S / source）**：核对嵌入与 MCP 权限、审批、认证、回调和错误边界，复核修正了断连释放和回退记录。
- **证据（A / automation）**：PR #767 检查通过，运行记录 50717802920、50717802973。审批、登录限流、上传路径、MCP 与嵌入回归通过，打包发布作业按条件跳过。
- **证据（I / isolated）**：两个本地 HTTP 服务共享模拟 Redis，断连后同会话跨入口并发被拒，其他会话与配置读取成功，释放后可重新进入。MCP 静默断流回放验证错误、未完成、回退和失败状态。未连接真实身份提供方。

### T0415 · 单智能体热循环提效

- **优先级 / 目标 / 层级**：`P1` · `G20,G3` · `A`（前置：`T0413`）
- **PR / 主线提交**：PR #774 · `7a6b632e3986faf084859b9ba3a0d193070212c1`
- **证据（S / source）**：检查预算复核、MCP 选取与执行授权、模型和沙箱复用范围、终态锁与取消。
- **证据（A / automation）**：PR #774 检查通过，运行记录 50727842728、50727842390。引擎、服务、MCP 和 Web 定点回归，含阻塞检查点时实际停止与租约丢失。Windows 既有文件 URI 断言另由 Linux CI 核验。
- **证据（I / isolated）**：固定 48 个工具、每组 50 次共三组。未变工具估值由每次约 3.34 毫秒降至 15.5 至 18 微秒，合入后同机复跑三组为 16.3 至 56.4 微秒，分配量由约 2.14 MB 降至 24 KiB，仅反映这一步的开销。

### T0416 · 真相源收敛与死抽象清理

- **优先级 / 目标 / 层级**：`P1` · `G20,G3,G6` · `I`（前置：`T0413,T0414`）
- **PR / 主线提交**：PR #778 · `a1858f0128f97c0a7df868ae825293cde746f130`
- **证据（S / source）**：移除无调用的配置快照、流事件分类包装和启动中间层，核实角色、MCP、能力预览、并行开关与渠道授权。
- **证据（A / automation）**：PR #778 检查通过，运行记录 50733432510、50733432509、50733432461。类型与实际入口覆盖空配置、停用脚本、纯指令授权、委派归属与并行开关。前端协议、六语与构建按 Linux CI 复核。
- **证据（I / isolated）**：本机模拟收件、KnowledgeQA 和 AgentQA 通过真实事件及工具路径调用回环搜索服务。仅引用或上传文件时零请求，授权时只发送本轮正文，撤权后停止。调度的两个子任务均未继承公网授权。使用测试替身和临时纯 Go SQLite。

### T0417 · 工作区边界与现状基线

- **优先级 / 目标 / 层级**：`P0` · `G21,G11,G12` · `S`（前置：`T0710`）
- **PR / 主线提交**：PR #798 · `3c88d87e0e7da1938ba07992c3f23fca336aaeef`
- **证据（S / source）**：persistent-workspace.md T0417 核对 IM 锁内准备、提交与封闭及 Web 快照和检查点，区分资源归属和项目写权。已固定 W13 对照口径，W01～W17 实施后另验。

### T0418 · 持久化策略与生效计算

- **优先级 / 目标 / 层级**：`P0` · `G21,G11` · `A`（前置：`T0417`）
- **PR / 主线提交**：PR #800 · `982bcd2325b729edfaa07170aebc38427b648794`
- **证据（S / source）**：持久化默认关闭。核对租户及命名环境策略、真实会话归属与借用方成员权限、双方禁脚本、过期维护锁、降额保护与 CAS。预览不授权项目读写。
- **证据（A / automation）**：候选 d75723e38c20f435d68b00f43d7bd5f88b0dec64 复审通过，App 51006181035 覆盖 TestWorkspacePolicyResolution、BorrowedConfig、ConcurrentSave、HonorsCordonLease。
- **证据（I / isolated）**：App 51006181035 的 TestWorkspacePolicyMigrationFromV130 验证 PostgreSQL 181→182、SQLite 97→98 临时副本升级、重复执行及旧恢复点。Octo compose smoke 与恢复演练 51006180961 通过。实际文件保存、恢复及用户端接入待后续。

### T0419 · 项目清单与不可变版本

- **优先级 / 目标 / 层级**：`P0` · `G21,G12` · `I`（前置：`T0417,T0437,T0445`）
- **PR / 主线提交**：PR #818 · `38d75e6b6e14e4de5e83ba012851c640d895e4a2`
- **证据（S / source）**：W06/W10/W12/W16/W17 基础清单与不可变对象引用。核对物理归属、旧引用、消息版本和只读重查。独立复核 9c1d1a873e5e59c559cf5ea17c08e2b9c2189b7c。
- **证据（A / automation）**：本地 verify 11/11，Linux App 51037789527 通过；保留删除回归并加占用和检查失败拒删。
- **证据（I / isolated）**：App 51037789527 与 Compose 51037789751，临时双库 PG185/SQLite101、清单与资源竞争、错版和缺失对象回归。未启用跨轮项目加载和实际交付。

### T0420 · 执行策略与存量盘点

- **优先级 / 目标 / 层级**：`P0` · `G22` · `I`（前置：`T0710`）
- **PR / 主线提交**：PR #798 · `3c88d87e0e7da1938ba07992c3f23fca336aaeef`
- **证据（S / source）**：continuous-collaboration.md T0420 对照 IM、Web、后台装配与旧组缺省值归一，保留来源不明的历史时限。
- **证据（A / automation）**：App 50997736668，策略默认值与收紧回归通过。
- **证据（I / isolated）**：Sandbox isolation 50997736789/job/157443173189，临时 SQLite WAL 的 TestPolicyBaselineStoredDefaultsAndTightening 两端缺省和显式四例、TestChannelCollaborationOriginAndPolicy 通过。未解除限制。

### T0421 · 解除隐式调用上限

- **优先级 / 目标 / 层级**：`P0` · `G22` · `I`（前置：`T0420,T0422,T0429,T0431`）
- **PR / 主线提交**：PR #849 · `25916057b255003580ab10cb082f59c5770308ef`
- **证据（S / source）**：解除隐式调用上限：移除内部引擎 16 次、Web 共享 64 次、默认终稿预留 2 次及 272 次上限等隐式截断，新协作任务默认不限制累计模型请求、Token、工具调用、推理迭代和费用；保留模型上下文、单次请求、并发与席位、权限、提供方限流、异常与无进展/死循环保护、用户停止和显式正数设置。显式有限模型调用、Token、费用额度继续由根任务原子预留、全队共享结算，成员不能加码；旧任务的正数额度不被零值默认放宽，T0431 的独立成员时钟与根任务无总截止保持不变。
- **证据（A / automation）**：PR #851 最新 head 1f5867661e81fa0118d3b81988b96aa3d3426896（合入 482580b7430a2b3dd9d5ad1538a14f4b9a5f5762）7 项 CI 全绿：App 的 Format, vet, test, and build（51444055955 / job 158968761405）、Go Lint 的 detect lint modules（51444055754 / job 158968568485）与 golangci-lint (.)（51444055754 / job 158968792593）、Octo IM adapter 的 adapter（51444055732 / job 158968728178）、Octo scope isolation 的 scopes（51444056005 / job 158968568006）、Docs check（51444055828 / job 158968567432）、Octo identity guard（51444055794 / job 158968567913）。新增/强化 7 个测试函数（9 个场景）：A04 根入口 durable 回放、500 次预留载荷/延迟探测、无进展/403/取消保护，A05 调用/Token/费用并发末槽、未知用量与幂等结算，旧 64 次正数额度升级不放宽。
- **证据（I / isolated）**：使用模拟模型、真实临时 SQLite WAL 与完整 AgentEngine/collaboration.Runtime 隔离回放。A04 的 503 次模型请求（103 次业务含 1 次 429 原始失败、随后重试成功进入 101 次工具执行及 1 次最终答复；另有 400 次经生产 summaryModel() 预算包装路径，未冒称真实压缩器触发）累计 5,020,502 Token，是根入口单智能体长回放；ModelAccount 503 条与 OwnerUsage 业务/摘要/重试/未知分类经重开 Store 核对。第 500 次请求时已持久化 500 条预留且末条 pending，观测载荷为 hot 747B + runtime 72,666B + cold 46B = 73,459B，500 条记录的精确 durable 预留延迟观测约 1.0～15.5ms（race 约 10.5ms，载荷 69,415B）。A05 调用上限由 Runtime.Spawn/Tick 多成员并发争抢末槽验证；Token/费用上限另在并发预算用例验证分别实际触发、无超发、未知用量保留与重复结算幂等，并非同一次多成员 503 请求运行。500 次载荷与延迟仅作观测，不是生产阈值；本地 CGO 下相关包常规与 -race 通过，Linux CI 临时库与竞态测试通过。未验真实供应商、真实计费与生产 IM，不使用真实业务数据。

### T0422 · 主子策略继承

- **优先级 / 目标 / 层级**：`P0` · `G22` · `I`（前置：`T0420`）
- **PR / 主线提交**：PR #803 · `bacdbf8fda51b36cd80bbebda52d914cef5ef7b0`
- **证据（S / source）**：A02、A05 核对根限额与用量继承、模型与币种计价、成员与父代次、失租写入围栏。候选 3802fc0914d64d26d235ee385f6fad82e8269640 独立复验通过。
- **证据（A / automation）**：verify 11/11，Swagger 同步和 App 51010250509 通过。
- **证据（I / isolated）**：App 51010250509 临时库及竞态测试、Octo IM adapter 51010250581 通过。覆盖三成员争抢最后非保留槽、未知用量、费用预留、接管后拒绝迟到写入与原票据结算。本地另用临时纯 Go SQLite 辅助复验。旧缺省截断待 T0421。

### T0423 · 运行与渠道分离

- **优先级 / 目标 / 层级**：`P0` · `G22` · `I`（前置：`T0431,T0424`）
- **PR / 主线提交**：PR #854 · `c4bea9e276e59a92da09179b23988cba487a7936`
- **证据（S / source）**：运行与渠道分离及 G22 独立计时：新协作任务的协作秒数不再隐含为根任务总截止，根任务缺省无总时限；观察者或渠道断开、卡片等待不取消已受理任务。内部成员从首次获准实际执行独立计时，重试、同项补问、恢复、换模与接管不刷新起点或延长旧截止；单个成员到期只结束自身，保留兄弟、成果与负责人继续综合。第三方转询在可信发送确认后逐请求起算，确认时间与等待秒数持久化；未确认或明确失败不起钟，未知回执只对账不重投，重复回执不刷新截止，到期只结束该等待并保留缺口与已确认结果。明确 stop/answer 在原生命令发送最后边界复核；可证明未发送时写 cancelled 与审计并释放额度，不进入 unknown；主任务只接受自身显式截止、用户停止、授权与异常保护。PG 000189 / SQLite 000105 以 DEFAULT 0 增量新增 confirmed_at、wait_seconds 与索引，旧行零值继续按原绝对截止处理，不重写旧数据且允许旧镜像滚动读取；未执行生产迁移。
- **证据（A / automation）**：PR #854 最新 head c5c4659b245ca754a38f4cd53f9903df80a81f26（合并提交 c4bea9e276e59a92da09179b23988cba487a7936）11 项 CI 全绿：App / Format, vet, test, and build（run 51546901865 / job 159309180636）、Octo IM adapter / adapter（51546901926 / 159309180646）、Octo scope isolation / scopes（51546901912 / 159309180893）、Go Lint / detect lint modules（51546901884 / 159309180959）与 golangci-lint (.)（51546901884 / 159309366911）、Docs check（51546902041 / 159309181230）、Octo identity guard（51546902034 / 159309180954）、Octo draft visibility guard / draft-visibility（51546902036 / 159309181565）、Octo compose config（51546902021 / 159309182112）、Octo compose smoke（51546902021 / 159309181817）、Octo release recovery drill（51546902021 / 159309182166）。自动化覆盖 PG 与 SQLite 迁移保留旧行、零值旧截止和升回放，成员与第三方独立时钟、错峰到期、超窗排队、换模/恢复不重置、未知/重复回执、撤权、部分成果与负责人继续，以及 pre-send stop 审计和额度释放。A06 受控时钟 AgentEngine 路径 TestA06AttachChannelAgentEngineToolPathCrosses300Seconds 使用受控时钟模型、真实 AgentEngine/工具注册表和本地写脚本，27 轮 38 次调用后于 300.225 秒后执行第 28 轮脚本并重开 XLSX 核验；TestA06ExcelRegressionCrosses300SecondsWithoutCancellingRoot 另验合成 IM 桥的受控重放。提交前本地通过 TestRelayLeadBatchPreflightControlBarrier race ×100、完整 internal/im/octo race 与 internal/octointegration race。
- **证据（I / isolated）**：A06 真实 301 秒挂钟合成 IM 回放：TestIsolatedA06RealOver300SecondsSyntheticIM 在 c5c4659b 通过，证据目录 E:\Temp\t0423-a06-evidence-c5c4659b2（evidence.json 与 a06-synthetic-im.xlsx）。实测 waited_ms=301000、elapsed_ms=301215，轮次 27、工具 38、委派 0、delivery_count=1，XLSX SHA-256=e06c499d7a4be0fee7c847ba024e95de2ccd7265d4e1636d7ab45e7daa644ade；观察者在受理后断开，主任务跨 300 秒继续生成，重开校验工作表、列、参数值与来源，同一原消息重放不复制任务或投递。该 301 秒使用合成 IM 传输与桩 Agent，属于隔离回放；未验证真实附件上传、真实平台回执、真实模型或生产计费、真实群或私聊收件及生产环境。A07 以可控时钟和临时 SQLite WAL 验证成员起止、第三方错峰确认与独立到期、超窗排队、换模/恢复不重置、未知或重复回执、撤权、保留部分成果及 stop 后其余项收敛 cancelled；受控时钟 AgentEngine 路径与真实 301 秒挂钟合成 IM 回放分开记录，均不冒称生产或真实收件。

### T0424 · 错误归因与部分结果

- **优先级 / 目标 / 层级**：`P0` · `G22` · `I`（前置：`T0420`）
- **PR / 主线提交**：PR #802 · `27d00340081c7fc900ecf7c2a22a064bd8c4b43d`
- **证据（S / source）**：A08/A09 区分首因与后续停止、系统中断与用户操作。复审后补管理员停止、过期父恢复、同消息保护与历史满额关闭。
- **证据（A / automation）**：候选 3f3baf78cb5ef4682464a7eb8a5f92edf90db099 本地 11/11、Swagger 公共字段精确契约，Frontend 51020744532 与 IM adapter 51020744219 通过。
- **证据（I / isolated）**：App 51020744248 的 Linux SQLite 和竞态检查通过，含冷热状态、有效成果保留、局部重试、失租与零余量停止。本地临时 SQLite 另复现并修复历史上限无法关闭。未验真实收件。

### T0425 · 主子独立自动压缩

- **优先级 / 目标 / 层级**：`P0` · `G22` · `I`（前置：`T0420,T0427`）
- **PR / 主线提交**：PR #823 · `d7d5e1fc00e4189f7aea57eef860fba76668e617`
- **证据（S / source）**：主子按各自模型窗口、工具和输出预留做压缩，换模重算，保留约束及来源并校验摘要和授权，失败不推进游标。
- **证据（A / automation）**：PR #823 候选 33b5d39ea8e3abbfdca5efdcbcb6b8a7a1662768 的 App 51042978655、Octo IM adapter 51042978716、scope isolation 51042978993 等 7 项通过。覆盖换模、摘要错误、授权变化和迟到写入。
- **证据（I / isolated）**：临时模型与引擎隔离回放 TestLeasedParentAndChildUseTheirOwnWindow、TestTenAutomaticCompactionsKeepTaskAndSource、TestTenFoldsRetainVerbatimEvidenceAndRevisions，复核窗口交换、十次压缩及来源约束。未验真实模型和 IM 收件，长任务交付另验。

### T0426 · 大工具结果按需读取

- **优先级 / 目标 / 层级**：`P1` · `G22` · `I`（前置：`T0425`）
- **PR / 主线提交**：PR #830 · `8e0bf5f89325063acf9f794b70bb9089289f2b94`
- **证据（S / source）**：按轮次绑定大检索和文档片段，复用已有 read_file。只保存有界授权视图，首段和续页重验来源及 IM 投影，过期释放临时数据并提示重查，不扩权。
- **证据（A / automation）**：PR #830 候选 0ef31bbb2704f067886ceed8b09aef1297570506，App 51054097898、Sandbox isolation 51054097831 等 9 项通过，覆盖超额、撤权、改版、失效后续做与不保留临时字段。
- **证据（I / isolated）**：TestIMProjectedDocumentContinuesThroughReadFile 使用实际引擎、工具、合成资料和模型复验 IM 清洗及正文分片。TestExpiredPageRefreshesOnlyAfterCurrentProof 验证失效后重验和工具配对。未验生产模型或真实 IM。

### T0427 · 压缩独立计量

- **优先级 / 目标 / 层级**：`P0` · `G22` · `I`（前置：`T0422`）
- **PR / 主线提交**：PR #813 · `a8f2547c106d7981ee8669faa75765c171317563`
- **证据（S / source）**：B06 摘要与业务独立分类，重试只作子集，单主终态内部留存，协作详情按本人权限投影。独立复验 825812c98da92f58278f5f25ff82a6de4e32cfce。
- **证据（A / automation）**：本地 verify、Swagger 和组合用例通过。App 51029870706 覆盖摘要及正常/截断/溢出重试。
- **证据（I / isolated）**：临时 SQLite 在同一数据库连接重建 Store 后回读对账与 Linux App 51029870706 正式 CGO、竞态测试通过。IM adapter 51029870667 验证渠道权限边界。尚未验在线供应商计量与实际账单。

### T0428 · 授权证据复用

- **优先级 / 目标 / 层级**：`P1` · `G22` · `I`（前置：`T0426,T0593`）
- **PR / 主线提交**：PR #838 · `1323a9fb1c6cc95e377a228211b6fbc8b7b4b8b1`
- **证据（S / source）**：B07/B08：授权证据按租户、实时可见范围、来源版本与显式父输入传播，复用同权限检索与引用，隔离父、子与兄弟目标。Chunk 绑定当前内容与 ContentRevision，PDF 绑定文档版本、原件摘要与页码，Wiki 绑定库、slug、版本与摘要，IM 引用同时校验原始内容或确定性 text-only 投影。持久化、ACK 恢复和首次平台写入前重新鉴权并复核来源，撤权、停用、改版、删除或跨范围引用会阻断旧摘要及派生正文、引用、附件与对象。只有可核验来源或可信 Agent 边界才建立完成证明，普通裸展示引用保留 Quick QA plain fallback，证据型缺少或不匹配证明则 fail-closed。
- **证据（A / automation）**：PR #838 精确候选 48edd0a4243d7dcd604830c0865a91d2619d62fe 的 10 项 CI 全绿：App 的 Format, vet, test, and build（run 51584481174 / job 159434380391）；Docs check（run 51584481226 / job 159434379863）；Go Lint 的 detect lint modules（run 51584481289 / job 159434380782）与 golangci-lint (.)（run 51584481289 / job 159434566734）；Octo IM adapter 的 adapter（run 51584481203 / job 159434380128）；Octo draft visibility guard 的 draft-visibility（run 51584481258 / job 159434380516）；Octo identity guard（run 51584481305 / job 159434380348）；Octo scope isolation 的 scopes（run 51584481333 / job 159434380454）；Sandbox isolation 的 corpus（run 51584481243 / job 159434382240）与 isolation（run 51584481243 / job 159434382637）。覆盖来源版本与可见范围、PDF/Wiki/text-only 投影、撤权/ACK/排队回执/artifact 清理、父子隔离、普通裸引用 fallback 与证据 fail-closed。
- **证据（I / isolated）**：Linux CI 的 App 与 Octo IM adapter 以临时 SQLite、合成适配器、桩模型和合成知识原件回放：TestSharedEvidenceWorkersKeepTheirOwnTargetsAndActiveSourcesFailClosed、TestSharedEvidenceDirectDocumentStaysOutOfIndependentSibling、TestSharedEvidencePhysicalPDFDocumentVersionAndRevocation、TestSharedEvidenceWikiOnlyAgentTurnBindsCompletionProof、TestOctoDeliveredTeamReplyPDFOnlyProofAndAckRecovery、TestOctoDeliveredTeamReplyAcceptsOnlyDeterministicIMTextProjection、TestOctoAcknowledgedReplyCleanupFailureStillTerminalizesInbox、TestOctoFailRevokedInboxSurfacesTransientUpdateFailure、TestDeletionPendingReceiptIsBlockedAfterNativeMembershipRevocation、TestIMQuickQABareDisplayReferencesKeepPlainFallback、TestIMQuickQAVerifiableEvidenceFinalizeDoesNotFallback。验证来源版本与可见范围、PDF/Wiki/text-only 投影、撤权、ACK 对账、排队回执、artifact 清理、父/子/兄弟隔离、非 Octo 适配器写前复验、普通裸引用 fallback 与证据 fail-closed。未验真实 IM 收发、真实模型在线行为和生产环境。P2 边界：ACK 恢复遇裸引用且无可核验证明时保守 withhold，不放行，不阻断本任务。

### T0429 · 异常与循环保护

- **优先级 / 目标 / 层级**：`P0` · `G22` · `I`（前置：`T0424,T0425`）
- **PR / 主线提交**：PR #829 · `ac527a36036760a93c26c7af715a325769b6ee5e`
- **证据（S / source）**：接入无进展纠偏与阻断、有效翻页和真实等待核验、审批恢复、负责人新证据收尾、共享调度槽及供应商退避。IM 保留停滞首因。
- **证据（A / automation）**：PR #829 候选 da8fcf061442ea0f52981a8b70299aea61e4cc0b，App 51062998848、IM 51062998865、Frontend 51062999096 等 9 项通过。覆盖 403、冷却、空事件、混合终态、零成员和目标补充。
- **证据（I / isolated）**：临时 SQLite 与合成模型回放实际引擎和协作调度，包括 TestChannelWorkerContextYieldsSingleSlot、TestProgressGuardSnapshotKeepsOnlyRuntimeVerifiedWaits、用户补充后重启及新旧证据对照。未验证生产模型、真实 IM；解除默认调用上限、后台接管及长任务联验另计。

### T0430 · 执行检查点

- **优先级 / 目标 / 层级**：`P0` · `G22` · `I`（前置：`T0422,T0424`）
- **PR / 主线提交**：PR #815 · `4ba980acca33edeffdd8c40dc6c1de8959b2e156`
- **证据（S / source）**：C01 复验预占在审批通过后、相同调用号不同参数拒绝、未知动作仅对账。候选 aeb1c15c36a33521baccb02b1a902cba980f4d1f 保留计量与原有组和成员时钟，未拆除根截止。
- **证据（A / automation）**：verify 11/11，时间来源与执行元数据投影、Swagger 和审批拒绝回归。
- **证据（I / isolated）**：App 51034646918、IM adapter 51034646907。Linux 临时 SQLite WAL 子进程退出，覆盖派发前后、摘要、未知结果、已成与取消。计时重验仍待 T0431/T0423；未执行 XLSX 联合回放。

### T0431 · 后台运行与接管

- **优先级 / 目标 / 层级**：`P0` · `G22` · `I`（前置：`T0430,T0429`）
- **PR / 主线提交**：PR #846 · `2196a1c475a16748084a33c37a9861dd251f89cb`
- **证据（S / source）**：C02：新协作任务不再把成员执行秒数转成根任务总截止。根任务缺省无期限，每个成员从首次获准实际执行独立计时；重试、同项补问、恢复和策略收紧不刷新起点、不延长旧截止。单个成员到期只结束自身，保留兄弟与负责人。旧 Run 时钟惰性保留；迟到执行只补记可证明且单调的用量、模型和消费序号；单次远端请求使用独立有界期限，缺值 fail-closed，不污染成员时钟。
- **证据（A / automation）**：PR #846 候选 2d289b45b6d1ae6d13ae5ed989d72f640907b816；App 51396789346、Go Lint 51396789393、Octo IM adapter 51396789353、scope isolation 51396789349、Sandbox isolation 51396789387 及 Docs/identity 等 9 项通过。验证零截止、错峰起点、策略仅收紧、到期禁重试、截止前安全重试不刷新、迟到计量与远端期限边界。
- **证据（I / isolated）**：Linux CI 的 SQLite、竞态和适配器测试覆盖持久化成员时钟、旧聚合解码、迟到 worker 只补记计量、远端有界窗口，以及正常 dispatch 不被提前标记 draining；未计真实模型或真实 IM。T0423 的观察者/渠道生命周期分离、第三方确认发送成功后逐请求计时和 A06/A07 XLSX 跨 300 秒联验继续单独验收，不用本记录替代。

### T0432 · 暂停、修订与人工接管

- **优先级 / 目标 / 层级**：`P1` · `G22` · `I`（前置：`T0431`）
- **PR / 主线提交**：PR #850 · `910b378603f7a3e5d20b13095f026725600956b4`
- **证据（S / source）**：C03：复用 T0431 的租约、执行代次、逻辑时钟与 Group CAS 实现服务端控制状态机。暂停、继续、安全重试和人工接管校验任务归属、运行、实时作用域与预期控制版本。带请求号的 ApplyControl 以有界哈希回执去重，同号同参重试返回已执行结果且不再改动状态，同号改任务、运行、动作、内容或版本被拒绝，旧 ControlAtVersion 保持严格。暂停与继续不改变截止、逻辑时钟、输入额度或用量。Web 整组停止对同一已观察版本幂等，停止落库后拒绝新的暂停、继续、目标修订、接管与迟到业务交付。目标修订仅保留依赖闭合且无环的执行并清理移除项的待回执，活跃接管递增控制版本并清理 PendingRemote，旧执行不能通过工具鉴权或提交业务结果，迟到结果只补计量。外部等待分支保留暂停与继续且不允许接管，未知外部回执保持待核且不重放。
- **证据（A / automation）**：PR #850 最新 head 7afac376c1bb1e85434fb2ea6cfac7834a526204 的 7 项 CI 全绿：Docs check（51436739155 / job 158943427690）、Octo identity guard（51436739139 / job 158943425137）、Go Lint 的 detect lint modules（51436739219 / job 158943425485）与 golangci-lint (.)（51436739219 / job 158943661061）、App 的 Format, vet, test, and build（51436739485 / job 158943426299）、Octo IM adapter 的 adapter（51436739156 / job 158943424633）、Octo scope isolation 的 scopes（51436739471 / job 158943426450）。覆盖请求号幂等与重启回放、同号改参和旧版本冲突、安全重试幂等、目标修订拒绝依赖缺失与自环/环、保留无关暂停运行成果、活跃接管版本推进与旧 worker/迟到提交隔离、暂停/继续/接管/修订与用户停止并发、工具鉴权中停止与迟到结果、同观察版本重复整组停止、Web 与 Channel 撤权后旧请求重放拒绝、外部等待不可接管和未知回执不重放。
- **证据（I / isolated）**：Linux CI 的 App 用临时 SQLite WAL 运行协作运行时与并发控制回归，验证暂停/继续/重试/接管与目标修订、停止竞争、失租和迟到写入、跨重启回执持久化及旧聚合兼容。同一 App 的 service 包用临时 SQLite、合成 Web Principal/Session 与合成 ChannelCollaboration capability 验证 Web 服务与渠道控制回调的请求号重放、实时撤权返回 ErrScope、旧接口严格版本校验，并确认撤权后的轮次保持关闭。Octo IM adapter job 通过既有原生适配器竞态套件，不等同于真实 IM 入口。未做真实 Web 页面或 Octo IM UI 入口，未使用真实模型，未触达真实群或私聊，未验证真实渠道收件。P2 未验/边界（不阻断 T0432）：请求号与同卡控制尚未接 Web/Octo IM UI，分别留 T0614 与 T0616；taken_over 结果跨目标修订保留并参与后续组合的语义与流程尚待后续需求确认和覆盖。

### T0435 · 协作计划与去重

- **优先级 / 目标 / 层级**：`P0` · `G22` · `I`（前置：`T0421,T0423,T0428,T0432`）
- **PR / 主线提交**：PR #862 · `fd746aac1d72be2d834bb29316b98c9c6a9e34d5`
- **证据（S / source）**：B09/B10：在现有 Group 聚合 CAS 内向后兼容增加逻辑步骤与当前运行，无数据库迁移。步骤记录稳定 step_id、调用键、职责/范围/请求指纹、必要依赖、复核输入、计划修订与成员运行映射；SpawnBatch/Send 与 delegate_agent/spawn_agent 跨调用、跨轮按逻辑键去重，同键同参返回既有成员、步骤和运行且不重复预留任务或输入，同键异职责、输入、范围或依赖冲突。依赖与复核节点等待全部必要输入成功并绑定精确 run_id 与终态证据指纹，失败、取消、超时、替换或跨修订输入不启动。模型只见当前计划修订的 untrusted_evidence，总上限 32 KiB、每个依赖上限 8 KiB，携带精确运行标识、指纹与截断标记，不算指令或授权，重试重新组合且不重复追加。GoalRevision.Affected 只淘汰指定步骤及传递下游，未受影响运行保留原运行标识；失效步骤重新派发时沿用逻辑成员、新建运行并轮换会话，清空旧信箱和成员共享证据，旧会话只供审计，旧结果和迟到提交受计划修订围栏。旧版无显式步骤的 followup 在更新 Keep 摘要前补齐 InputRuns，SendPlan 保留 SourceProof 封装与计划修订校验。公开 StatusSnapshot/TaskStatus/MemberView 只增加 plan_revision、step_id、depends_on、waiting_for、review 等有界定位字段，不公开任务原文、依赖正文、工具参数、租约、凭据或原始结果。简单请求保持直达，auto/required/off 与固定团队既有准入保留。
- **证据（A / automation）**：PR #862 最终候选 12b3cd8ba1cc8118add5d352780df9608eb1d8c4 的 9 项 CI 全绿：App 的 Format, vet, test, and build（run 51646553955 / job 159641812831）；Frontend 的 Test, type-check, and build（run 51646553971 / job 159641814951）与 Docker multi-stage image（run 51646553971 / job 159641814587）；Go Lint 的 detect lint modules（run 51646553951 / job 159641812791）与 golangci-lint (.)（run 51646553951 / job 159642100485）；Octo IM adapter 的 adapter（run 51646553894 / job 159641812486）；Docs check（run 51646553997 / job 159641812862）；Octo identity guard（run 51646553900 / job 159641812656）；Octo scope isolation 的 scopes（run 51646553916 / job 159641812881）。独立复审 P0=0/P1=0。覆盖 B09/B10 去重、复核等齐、依赖指纹、untrusted_evidence 边界、Affected 重算、会话轮换、迟到围栏、legacy followup、SourceProof、公开状态与模式不退化。
- **证据（I / isolated）**：Linux CI 的 App 与 Octo IM adapter 以临时 SQLite WAL、桩 Runner/模型和模拟适配器回放：TestPlanGraphRejectsMissingCrossRevisionSelfAndCycles、TestPlanFingerprintCoversDutyInputDependenciesAndScope、TestB09LogicalStepsDeduplicateAndReviewWaitsForAllInputs、TestPlanReviewNeverStartsAfterBadInputsOrReplacement、TestB10AffectedRevisionRetainsUnrelatedAndRecomputesOnlyDownstream、TestPlanRevisionFencesLateWorkerResult、TestPlanDependencyContextIsBounded、TestPlanDependencyContextIsNotRepeatedOnRetry、TestLegacyFollowupUpdatesInputRunsBeforeKeepDigest、TestSpawnAgentDeduplicatesAcrossCallsAndRejectsSameStepChangedInput、TestMemberDelegateCarriesLogicalDependenciesAndDeduplicates、TestChildMessageIdempotencyIsPerToolCall、TestT0435SimpleRequestStaysDirectWhileRequiredAndOffRemainBound、TestT0435SimpleRequestStaysDirectWhileRequiredAndOffArePreserved。验证 B09 三岗位同时重复派发仅保留三项逻辑任务、复核等齐、坏输入不启动，B10 改目标只重算受影响下游、旧结果迟到隔离、失效步骤换会话与共享证据清理、32 KiB/8 KiB 证据上限、旧 followup Keep 时序和公开任务字段有界。未做真实 Web/Octo IM 员工界面接线，未验真实模型、真实群/私聊或生产环境，不表示 T0596 或 T0613 已完成。P2 非阻断边界：显式 step_id 与既有别名的完整碰撞校验留后续补齐；固定团队与 Affected 组合留 T0451。

### T0436 · 能力盘点与对照样本

- **优先级 / 目标 / 层级**：`P0` · `G23` · `I`（前置：`T0710`）
- **PR / 主线提交**：PR #798 · `3c88d87e0e7da1938ba07992c3f23fca336aaeef`
- **证据（S / source）**：unified-skills.md T0436，确认纯指令与脚本安装、生效、暂存及交付各自边界。
- **证据（A / automation）**：App 50997736668，技能授权与引擎回归通过。
- **证据（I / isolated）**：Sandbox isolation 50997736789/job/157443173189，TestPromptSkillBaselineWithoutSandbox 两端均通过，临时 SQLite、模拟渠道上下文和模型。无命名环境解析与安装命令，撤权拒读。单页制稿另验。

### T0437 · 技能依赖与兼容判定

- **优先级 / 目标 / 层级**：`P0` · `G23` · `I`（前置：`T0436`）
- **PR / 主线提交**：PR #801 · `c55c8fc671f449da259875a96582742f9c77088a`
- **证据（S / source）**：E02/E03 归档声明、摘要、Web/IM 网络与生效安装分别判定，旧包或缺少可信观察保持待测。候选 6371fc00215d6e5750f4b76231f991e96187aed0 独立复验通过。
- **证据（A / automation）**：本地 skillruntime、verify 11/11，App 51010163281。
- **证据（I / isolated）**：Sandbox isolation 51010163341 指定 TestRuntimeDeclaration、TestRuntimeCompatibility、TestSkillVersionRuntimeDeclaration 逐项通过，临时 SQLite 服务与标识失效验证。真实办公镜像探测待 T0438。

### T0438 · 标准办公环境

- **优先级 / 目标 / 层级**：`P0` · `G23` · `I`（前置：`T0437`）
- **PR / 主线提交**：PR #810 · `fb69502d1d6f44380324f21a6c0e7fa4ab1de499`
- **证据（S / source）**：E04/E05 可选办公环境、固定无网探针、候选依赖复验和清理。独立复核 18f4f517b1561100811ecdc59634b9884e108313，配置/运行目标变化后旧证据失效。
- **证据（A / automation）**：本地 verify 11/11、合成文件探针四例与报告检查，App 51023387942。
- **证据（I / isolated）**：Sandbox isolation 51023387946/job/157528796785 实际构建隔离 Docker，验证中文页面、图表、演示、表格、文档、指定 PDF 页与清理。旧技能依赖冲突回退用模拟探针验证，未验真实租户安装及业务制稿。

### T0439 · 技能套件与批量启用

- **优先级 / 目标 / 层级**：`P0` · `G23` · `I`（前置：`T0437`）
- **PR / 主线提交**：PR #809 · `16b76fb438ba749a2bb13e65c7432f21304f929c`
- **证据（S / source）**：E06/E07 审查多套件交集、手动与旧安装来源、撤权和编辑草稿同步。候选 d5c1f6ea4515b8e887aeac98bb117de88e09d3f8。
- **证据（A / automation）**：本地 verify 11/11、前端 77 项及 Swagger，Frontend 51026596494 通过。
- **证据（I / isolated）**：App 51026595574 与 Compose 51026595635 验双库 184/100、旧授权保留及 all 模式移除最后来源。模拟请求和身份的 Chromium 两入口 10 类交互，未验真实企业配置。

### T0440 · 环境推荐与安全选择

- **优先级 / 目标 / 层级**：`P0` · `G23` · `I`（前置：`T0438,T0439`）
- **PR / 主线提交**：PR #821 · `ad0e8e9626a838553a9cdf2d39e7069bde6217b6`
- **证据（S / source）**：E08/E09，候选交集、实际授权、探测身份和已有绑定保护。独立复验 9b25c617f063d20ae9486df9af6dc520b6f7b5de。
- **证据（A / automation）**：verify、Swagger、模块检查以及 App 51036696232 通过。
- **证据（I / isolated）**：App 51036696232 与 IM adapter 51036696207 通过，含 SQLite 绑定竞争、非首选环境的正常收件到问答测试与撤权。正常入口使用模拟选择器和模型，未验真实 IM 平台。

### T0441 · 历史项目执行兼容

- **优先级 / 目标 / 层级**：`P0` · `G23` · `I`（前置：`T0440,T0419,T0593`）
- **PR / 主线提交**：PR #834 · `ec5046eed2a738800d76a0f71e68a01c311491c6`
- **证据（S / source）**：核验历史技能、素材、模板、环境指纹和当前绑定。已授权非默认 IM 候选可重验，换版需明确确认和隔离副本核对，重复请求不再回放。
- **证据（A / automation）**：PR #834 候选 13b63b645ab033d76201d3af52b86b48154dca0d，9 项通过，包括 App 51061989251 和作用域 51061989266，覆盖移除候选、运行环境漂移、角色撤权及幂等。
- **证据（I / isolated）**：TestWorkspaceRuntimeHistory 在临时 SQLite 与文件对象上实测 im、im-managed、web 三条服务路径。身份和环境观测为测试注入，Web 真实观测接入另验，未启用真实渠道或项目自动编辑。

### T0443 · 原件基线与业务样本

- **优先级 / 目标 / 层级**：`P0` · `G24` · `I`（前置：`T0710`）
- **PR / 主线提交**：PR #798 · `3c88d87e0e7da1938ba07992c3f23fca336aaeef`
- **证据（S / source）**：knowledge-originals.md T0443，核对原件定位、权限、暂存及会话成品投递差距，量化 K01，未认定业务通过。
- **证据（A / automation）**：scripts/test_v140_fixtures.py 五项通过，Windows 与 Linux 清单一致，T0443-1 见 v140.sample_sha256。
- **证据（I / isolated）**：Sandbox isolation 50997736789，157443172776 生成并重新解析合成 Office 和 PDF，157443173189 核验 TestKBResourceSmallFileBaseline 五个大小分支、TestIMArtifactReadBoundaryBaseline、授权与会话原件回归。非真实 IM 外发。

### T0444 · 内部开放与配置继承

- **优先级 / 目标 / 层级**：`P0` · `G24` · `I`（前置：`T0443`）
- **PR / 主线提交**：PR #805 · `dd047c3a26fa29c5c954c2034b27d8bb2721d71b`
- **证据（S / source）**：K02～K04 复核开放范围、名册完整性、失效预览、旧配置与逐件原件摘要，覆盖 quick、/search、子区和旧派生防护。独立复验 e564ffa4e8a8c4e32cd282dda9dc4bc3752ccfc3。
- **证据（A / automation）**：App 51014548000、Octo scope isolation 51014547873 和 IM adapter 51014547824 通过。前端六语与样式、接口分层已核对。
- **证据（I / isolated）**：Linux CI 双库 181→182→183、97→98→99 隔离升级，旧连接与恢复点、授权交集、私聊预览和撤权回归通过。模拟身份和请求层的 Chromium 管理页 11 项通过，非真实 IM 收件。原件定位、投递待 T0445、T0446，M1 未放行。

### T0445 · 原件定位与版本引用

- **优先级 / 目标 / 层级**：`P0` · `G24` · `I`（前置：`T0444`）
- **PR / 主线提交**：PR #811 · `da985424558012e6907992988a7ed4b6b0dcfc58`
- **证据（S / source）**：K05/K06 核对目录、名称和来源，旧路径与归档、原图、手工导出、限定范围、版本歧义与本轮引用重验。独立复验 ce27a4065bc53005d9cb85ee159737076902ca58。
- **证据（A / automation）**：本地 verify 11/11，聚焦工具与临时 SQLite 辅助复现，单条无版本或不可比版本不签发最新版。
- **证据（I / isolated）**：App 51024190669、范围隔离 51024190740、IM 适配 51024190670，通过测试数据的旧路径、截断、同名、撤权、群候选及隔离引用回归。未执行真实发送，直接交付待 T0446。

### T0446 · IM 原件直接投递

- **优先级 / 目标 / 层级**：`P0` · `G24` · `I`（前置：`T0445`）
- **PR / 主线提交**：PR #820 · `ef8a21984a088e06d675a1c32c2b66b679920590`
- **证据（S / source）**：K07、K08 原件直接交付，入口只接受授权引用。复验同名消歧、内部目标重验、受限私发出站、原件与会话成品分权。候选 fc6ad7e3619286b3f15e6cb2d8fc17b29eed1a1c。
- **证据（A / automation）**：本机自检与权限测试，App 51037780833 全量及竞态通过。
- **证据（I / isolated）**：IM adapter 51037781049 强制核对模拟原生群消息、脚本模型、工具与上传字节、回执和否定请求，含无工具私发及适配器撤权对照。无真实外发。限小文件，不替代 U02 的大文件与端到端验收。

### T0447 · 大文件读取与交付

- **优先级 / 目标 / 层级**：`P0` · `G24` · `I`（前置：`T0446,T0438`）
- **PR / 主线提交**：PR #826 · `09d96ef1d7fa1a06aed7dc36de1f65d3f091c9a0`
- **证据（S / source）**：指定 PDF 物理页从当前获准分发原件离线读取，缺页和加密标缺。大文件登录取件绑定当前接收人、版本和摘要，续传及写盘确认分离。保留强制附件限制。
- **证据（A / automation）**：PR #826 候选 991296341bb0da472fe96ffe89df1329f5088c85，15 项检查通过，含 App 51048822817、Frontend 51048822782、作用域 51048823416、双库及恢复相关工作流。覆盖撤权、乱序前缀回执、断流续传与权限。
- **证据（I / isolated）**：Sandbox isolation 51048823407，正常模拟 IM 入口 TestOpenManualNativeQuestion、TestOpenPDFNativeQuestion 和 TestOriginalPickupNativeFlow 通过。Docker 实读 111047223 字节报告第 15～30 页，Python 峰值 RSS 81176 KiB，加密反例通过。TestOriginalPickupDownload 实读 120 MiB，最大写入 65536 字节。本地 Chromium 模拟认证和接口验证断流、关闭和确认。真实 IM 未验，不放行 M1。

### T0448 · 批量整理和交付

- **优先级 / 目标 / 层级**：`P0` · `G24` · `I`（前置：`T0447`）
- **PR / 主线提交**：PR #832 · `51dcb0b5612fd312aa9e1174d270d05d1f2a64fc`
- **证据（S / source）**：冻结已核验的来源与目标清单，按内容去重，完整交付只使用单一核验归档，明确允许部分时逐件确认和恢复。撤权后重算仍获准文件名，读取异常不冻结残缺清单。
- **证据（A / automation）**：PR #832 候选 0501ea70424fcae999ff514d543e108efb6d5f3b，13 项检查通过，包括 App 51058416265、作用域 51058416158、Sandbox isolation 51058416303。新增同摘要撤权、竞争续发、瞬态错误及双库迁移回归。
- **证据（I / isolated）**：TestOpenBatchNativeQuestion 以模拟 IM 和冻结 20 项清单回放，归档 1 个，去重后 19 份，中断与未知回执对账后均累计 19 份，只查和撤权为零。临时 PG17、SQLite 合成库执行 186→187、102→103 和恢复点验证。真实环境未验，M1 单独复验。

### T0449 · 原始素材与办公技能联用

- **优先级 / 目标 / 层级**：`P0` · `G24` · `I`（前置：`T0447,T0440`）
- **PR / 主线提交**：PR #837 · `1d70717ae0743db5e28a79432a109bcd6c2c31a3`
- **证据（S / source）**：企业开放范围内的当前发布原件可由获准办公技能按需装入绑定会话的只读隔离输入，只接受当前来源原件，拒绝旧母版、抽取图、缩略图和转码预览。读取、暂存、技能执行和投递前重新校验租户、会话、授权、版本及摘要，撤权后立即停止并回收临时输入。
- **证据（A / automation）**：PR #837 候选 1d70717ae0743db5e28a79432a109bcd6c2c31a3，10 项检查通过，包括 App 51300051901、Go Lint 51300051903、Octo scope isolation 51300051949、Sandbox isolation 51300052014。修复短来源 ID 压缩破坏真实暂存路径的问题，保留原图、来源摘验、撤权、审批、禁止通用 Shell 与无上传反例。
- **证据（I / isolated）**：Sandbox isolation 51300052014 的真实 Docker 无网容器验证 120 MiB PPTX、原图暂存、摘要与只读属性、获准脚本、撤权和容器停止；TestOpenImageNativeQuestion 从原生模拟 IM 经注册工具和获准技能生成 HTML，独立脚本解码像素并核对错图与缺字体拒绝。残余证据项：120 MiB 原生 IM 单链路与旧母版原生端到端反例在 T0715 前补强；真实 IM 未验。

## 阶段 5 核心产品体验（91 项）

### T0501 · IM 消息可靠性

- **优先级 / 目标 / 层级**：`P0` · `G6` · `I`（前置：`T0007,T0412`）
- **PR / 主线提交**：PR #568 · `2912f0519d27cfa89204cb011a74970eda676402`
- **证据（S / source）**：internal/im/octo 收件、文件投递、群同步和传输恢复，与 internal/im 原件选择联合验证。
- **证据（A / automation）**：合入员工授权和原件重发后，本地原生两包聚焦回归 57 项通过，PostgreSQL 专项跳过 1 项。
- **证据（I / isolated）**：临时数据库、模拟渠道覆盖群与子区点名、私聊、原附件引用、重启回放和重复收件。投递重试不重跑处理器，撤权或归属不明拒发。未向真实群发消息。

### T0502 · 自动协作

- **优先级 / 目标 / 层级**：`P1` · `G6` · `I`（前置：`T0404,T0501`）
- **PR / 主线提交**：PR #613 · `8dd553079d23fdaa4dbbadbf98a6eb367037e49b`
- **证据（S / source）**：复用协作意图与管理员策略，显式关闭优先，简单问题不触发委派。
- **证据（A / automation）**：四包协作测试和 PR CI 通过。
- **证据（I / isolated）**：隔离回放简单问答、单文档、四路自动委派、强制模式下用户关闭及配置收紧，未发真实消息。

### T0503 · 同卡进度与汇总

- **优先级 / 目标 / 层级**：`P1` · `G6` · `I`（前置：`T0502`）
- **PR / 主线提交**：PR #624 · `e5c6a80bac2263c3c91b8e8ebc4fb338cc00e2d4`
- **证据（S / source）**：复用协作进度卡和收件账本。默认单答，显式分段仅供可信调用方提交两份成稿，普通用户未开放异步先答。
- **证据（A / automation）**：46 项原生隔离回放及 PR CI 通过，另见 #625 的断线事件排序复测。
- **证据（I / isolated）**：临时 PostgreSQL 元数据并发更新、同卡汇总、乱序、引用、丢回执、分段重试与禁发测试通过，未实投。

### T0504 · 群内交互

- **优先级 / 目标 / 层级**：`P1` · `G6` · `I`（前置：`T0503`）
- **PR / 主线提交**：PR #624 · `e5c6a80bac2263c3c91b8e8ebc4fb338cc00e2d4`
- **证据（S / source）**：沿用 #613 的原收件授权、确认卡和取消传播。群卡隐藏敏感内容，分段复查授权。
- **证据（A / automation）**：协作端到端、原卡停止、审批过期、资产变化与撤权回归通过。
- **证据（I / isolated）**：隔离模拟详情、停止、审批、补充、追问、跨群及跨私聊拒绝和取消，真实渠道独立验收。

### T0505 · 管理与聊天配置

- **优先级 / 目标 / 层级**：`P1` · `G6` · `I`（前置：`T0406,T0502,T0516`）
- **PR / 主线提交**：PR #634 · `28e3ffc9621f6226739082beaf169820d600bdd8`
- **证据（S / source）**：沿用管理页、聊天输入和子任务面板。三种协作策略、默认并发 4 与 600 秒超时由服务端校验，尊重已保存关闭。
- **证据（A / automation）**：前端 271 项和后端五包 87 项回归，新增 28 个验收断言逐项匹配。
- **证据（I / isolated）**：合成账号和通道回放保存、失败保留草稿、超时与权限收紧、工具活动、审批、汇总与终态，不含真实渠道。

### T0506 · 协作关系图

- **优先级 / 目标 / 层级**：`P2` · `G6` · `I`（前置：`T0505`）
- **PR / 主线提交**：PR #652 · `970943743e4f55ec0f22a1741417c70bca52a618`
- **证据（S / source）**：协作关系与详情使用相同任务状态，撤权后清空详情。
- **证据（A / automation）**：16 项单测及前端 CI 通过。
- **证据（I / isolated）**：浏览器模拟展开、窄屏、临时失败和 403 撤权，无旧详情残留。

### T0507 · 团队配置

- **优先级 / 目标 / 层级**：`P2` · `G6,G13` · `I`（前置：`T0505,T0551`）
- **PR / 主线提交**：PR #668 · `fbf85789d6c38483486354a4cda5c48e0f2f9318`
- **证据（S / source）**：核对服务端团队模板版本回滚/撤权与 frontend TeamMemberFields.vue 非管理员隐藏及 togglePricing 守卫、TeamTemplatePicker.vue 本人选择导入与作用域配置。
- **证据（A / automation）**：TeamTemplatePicker.test.ts（4/4，覆盖导入、跨设备加载、版本回滚、撤权与非管理员隐藏 Token/费用）及 go test ./internal/octointegration/... 通过；CI #668 9/9 全绿（含 main Frontend run 49361678724）。
- **证据（I / isolated）**：TestTeamTemplateWebCollaborationExecution 在 SQLite + collaboration.Runtime 下验证服务端共享模板导入后 Lead 与成员复用独立模型、技能和知识库在 Web 协作中的执行与权限边界；真实环境验收归 T0556。

### T0508 · 协作任务控制

- **优先级 / 目标 / 层级**：`P1` · `G6` · `I`（前置：`T0504,T0505`）
- **PR / 主线提交**：PR #634 · `28e3ffc9621f6226739082beaf169820d600bdd8`
- **证据（S / source）**：复用版本化操作和运行租约，接管与重试检查原授权和待审批事项。
- **证据（A / automation）**：协作调度、控制接口、前端连续点击与过期响应测试通过。
- **证据（I / isolated）**：多调度器队列暂停、运行暂停、接管旧执行器、同时重试只消费一次、审批待定禁重放和撤权拒绝。

### T0509 · 真实渠道验收

- **优先级 / 目标 / 层级**：`P1` · `G6` · `R`（前置：`T0504,T0505`）
- **PR / 主线提交**：PR #670 · `2825f0879a30f3f2aeb8b4191681f8d359dabdee`
- **证据（S / source）**：在 #670 主线重新编译渠道验收程序，核对 team_e2e_test.go、卡片事件过滤、原生提及与协作控制。
- **证据（A / automation）**：复核 #668、#669 的 adapter 和 scopes 检查，另用本轮程序断言任务状态、取消数、审批审计与回执数。
- **证据（I / isolated）**：本地临时 SQLite、确定性模型与虚构资料。审批仅改变隔离库中的一项关系，不操作生产。
- **证据（R / real）**：2026-12-15 两人隔离群与 Chrome 实测。四路任务原卡两次更新，汇总后一次引用答复，按任务号追问一次引用答复。测试接收 WebSocket 断开重连后查看详情，文字停止取消两个运行任务，排队项未启动，原卡已停止。原生审批点击一次，事件处理与审计变更各一次。详情、停止、追问使用原生提及加文字，未验证按钮或服务重启。

### T0511 · 真实沙箱验收

- **优先级 / 目标 / 层级**：`P1` · `G6` · `R`（前置：`T0405`）
- **PR / 主线提交**：PR #678 · `cb40c0626214552fab0842711b2528433f92d5ef`
- **证据（S / source）**：核对 Docker 绑定、停止恢复与 ReadSessionFileBounded，测试进程关闭闲置清理。
- **证据（A / automation）**：沙箱隔离工作流 49461494758 通过。复测历史会话查看、终端票据、留存附件、跨渠道授权和取消保护。
- **证据（I / isolated）**：按 IM 策略创建独立容器和 Redis 绑定。以该会话摘要和持久原件在独立服务预置历史，核对 Web 查看、下载、终端票据拒绝和记录不变。跨租户、其他会话、撤权访问均拒绝，已清理。临时目录不承诺持久化。
- **证据（R / real）**：2026-12-15 按授权从同一实名私聊分两轮验收。首次保存原件并停止断网容器，第二次从原会话追问，另一进程恢复相同绑定。私聊引用原题投递一次，机器人回读、Chrome 下载均与停止前持久原件逐字节一致。详见发布记录中的独立副本与真实客户端联验。未操作生产历史，未验证常驻通道自动恢复。

### T0512 · 技能与工具收敛

- **优先级 / 目标 / 层级**：`P1` · `G6,G10` · `I`（前置：`T0403`）
- **PR / 主线提交**：PR #613 · `8dd553079d23fdaa4dbbadbf98a6eb367037e49b`
- **证据（S / source）**：旧技能命令与授权工具入口复用执行门禁，未授权时不再引导调用通用命令行。
- **证据（A / automation）**：对照工具注册、上下文裁剪、确认门禁、旧入口和失败行为，55 项及 51 个子场景通过。
- **证据（I / isolated）**：隔离模拟取消和旧命令拒绝，不执行真实外部工具。

### T0513 · 解析内容质量

- **优先级 / 目标 / 层级**：`P0` · `G6,G8,G17` · `I`（前置：`T0007`）
- **PR / 主线提交**：PR #567 · `a6dd66c5a6a0205085a40244a23ce3804fec6a13`
- **证据（S / source）**：docreader/tests/test_knowledge_quality.py 固定六种格式合成样本，空图片拒绝
- **证据（A / automation）**：#567 Python、Go 客户端、镜像启动与 App 均通过，已有旧 PPT 转换在本地无 LibreOffice 时跳过
- **证据（I / isolated）**：本地实际回环 gRPC 7 项通过，核对 PDF 页码、Office 表格与次序、PNG 引用、HTML 链接与修正内容后重试；未验真实外站与后台自动重试

### T0514 · 检索评测集

- **优先级 / 目标 / 层级**：`P0` · `G6,G17` · `A`（前置：`T0007`）
- **PR / 主线提交**：PR #566 · `e4ac5ab022cd13a948de416410269ca3dadd6e16`
- **证据（S / source）**：tests/octo-agent-eval/retrieval-cases.jsonl 与 retrieval.py，固定角色、版本、引用和负例
- **证据（A / automation）**：19 项离线测试全过。10 个示例正确识别预设的 3 项负例，未把演示分数当实际问答质量。

### T0515 · 检索与问答

- **优先级 / 目标 / 层级**：`P0` · `G6,G17,G18` · `I`（前置：`T0514,T0412`）
- **PR / 主线提交**：PR #578 · `f78e7c103f1a172e9ec5a8ccbba52c75d5e3aca0`
- **证据（S / source）**：octo_knowledge_replay_test.go 复用 T0514 题集，#571 区分未命中、权限受限和检索故障。
- **证据（A / automation）**：11 个同题场景及草稿、下架、版本与去重对照通过，App 通过。
- **证据（I / isolated）**：内存 SQLite FTS5、sqlite-vec 和实际问答事件分别验证原文、改写、重排开关、混合与单路检索、越区和拒答。使用固定分值和模拟知识范围，不是线上质量评分。

### T0516 · 信息架构评审

- **优先级 / 目标 / 层级**：`P1` · `G6,G13` · `S`（前置：`T0013,T0004`）
- **PR / 主线提交**：PR #607 · `2575aa4e3f766c5a6f9e519e84c78dbd280d3022`
- **证据（S / source）**：知识运营原样保留。#603 复用原有 Wiki 进度，#607 仅确认混合授权说明和子任务计数。拒绝整页重画。其余模块继续逐处评审，本记录不授权其他界面变更。

### T0517 · 知识运营闭环

- **优先级 / 目标 / 层级**：`P0` · `G6,G19` · `I`（前置：`T0501,T0558`）
- **PR / 主线提交**：PR #592 · `94f6fe052a646c26a90d104d0972d037e886b87a`
- **证据（S / source）**：保留现有知识运营界面。将问答转为问题时复核原会话与知识库授权，权限、故障与知识缺口分别处理。
- **证据（A / automation）**：运营包 112 项通过，含 TestKnowledgeOperationsLoop 与 TestQualityConversionPreservesInboxAuthority。
- **证据（I / isolated）**：HTTP 和 SQLite 回放分派、维护、审核、重新索引、授权反馈，旧词零命中、新词一次。拒绝跨群、私聊伪造和越权知识库。未做界面改版。

### T0518 · 同步与 Wiki

- **优先级 / 目标 / 层级**：`P1` · `G6,G19` · `I`（前置：`T0407,T0409,T0558`）
- **PR / 主线提交**：PR #656 · `ffdec1dd7d3a34ec22989b9b7304ad6ca147362c`
- **证据（S / source）**：同步与 Wiki 全页来源核对、旧索引过滤、历史引用重检及通知归属。
- **证据（A / automation）**：隔离 109 项后补无流模式引用保存，复测含两条完整来源链的 6 项及 App CI 通过。
- **证据（I / isolated）**：临时 SQLite 真实入库和同步删除，核对缓存、旧索引、Wiki、上轮答案及失权通知。外部模型与存储为替身。

### T0519 · 前端质量

- **优先级 / 目标 / 层级**：`P1` · `G3,G6,G13` · `A`（前置：`T0516,T0406`）
- **PR / 主线提交**：PR #634 · `28e3ffc9621f6226739082beaf169820d600bdd8`
- **证据（S / source）**：沿用 #622 的注册与权限判断，复用现有设置、请求和刷新逻辑，不重排知识运营界面。
- **证据（A / automation）**：前端 271 项通过，无跳过。覆盖分页、加载、权限切换、旧请求迟到、刷新和保存失败。

### T0520 · 服务端质量

- **优先级 / 目标 / 层级**：`P1` · `G3,G6` · `I`（前置：`T0409,T0003`）
- **PR / 主线提交**：PR #637 · `f2602527eea0fcaa2420406f2531b0c6c3f16d65`
- **证据（S / source）**：会话释放、查询与缓存归属、通知和日志边界结合 #623、#630 核对。修复 Windows 同步回归的临时库句柄泄漏。
- **证据（A / automation）**：四包 193 项回归通过，无跳过。
- **证据（I / isolated）**：隔离 SQLite 与合成连接器覆盖跨租户查询拒绝、缓存、取消和超时、资源持有与释放、监听器异常重试。性能留 T0709。

### T0522 · 转询适配与配置模型

- **优先级 / 目标 / 层级**：`P0` · `G9,G3` · `A`（前置：`T0009`）
- **PR / 主线提交**：PR #563 · `b8a21d6665400ea9cbd87079b0be28e1586d24b4`
- **证据（S / source）**：internal/octointegration/relay.go 与 PG 168、SQLite 84 成对新增目标、来源映射和轮次状态，适配默认关闭
- **证据（A / automation）**：TestRelay 系列覆盖授权、连接变化、重启、去重和跨范围拒绝。#563 App、权限隔离、Compose smoke 均通过；未启用实际代发。

### T0523 · 后台产品助手管理

- **优先级 / 目标 / 层级**：`P0` · `G9,G6` · `A`（前置：`T0522`）
- **PR / 主线提交**：PR #573 · `513e5024d2d4fb39386b250b6f522124c8fb2cf2`
- **证据（S / source）**：internal/octointegration/relay_admin.go 与工作区管理员路由，规则保存按版本检查且关闭目标，预览不外发。
- **证据（A / automation）**：7 项转询和 5 项路由测试通过，SQLite 新建与升级至 85 通过，App、权限隔离和 Compose 检查通过。未执行生产迁移。现有界面不变。

### T0524 · 智能路由

- **优先级 / 目标 / 层级**：`P0` · `G9` · `A`（前置：`T0523`）
- **PR / 主线提交**：PR #579 · `94393c12013c9d3767e6cd947dda2b62cdfe852f`
- **证据（S / source）**：relay_route.go 仅在授权目标中选择，管理员预览复用名称边界。
- **证据（A / automation）**：TestRelayRoute 覆盖五种策略、明确产品、追问、歧义、禁外发和撤权。本地向量为合成数据，阈值待业务校准。

### T0525 · 专用群与子区

- **优先级 / 目标 / 层级**：`P0` · `G9,G3` · `I`（前置：`T0522,T0412`）
- **PR / 主线提交**：PR #579 · `94393c12013c9d3767e6cd947dda2b62cdfe852f`
- **证据（S / source）**：relay_thread.go 复用 BeginTurn，在可信适配器范围内开立专用子区轮次。
- **证据（A / automation）**：原生 CGO 和 SQLite 17 组转询测试通过，含四组建区与复用测试。
- **证据（I / isolated）**：模拟租户、产品、渠道、群、子区、私聊、用户、话题交错以及重启。单在途、归档和迟到隔离通过。未接真实平台，建区必须支持稳定去重。

### T0526 · 异步收答与归属

- **优先级 / 目标 / 层级**：`P0` · `G9` · `I`（前置：`T0525`）
- **PR / 主线提交**：PR #580 · `1e053098fa89b9b7157c0736a69b901b6b14ede2`
- **证据（S / source）**：relay_replies.go 以原提问、目标来源、子区、可信关联及结束信号判断回复归属。
- **证据（A / automation）**：TestRelayReplies 覆盖游标、重启恢复、旧轮迟到、撤权和超时。
- **证据（I / isolated）**：本地 SQLite 与模拟读取器核对等待语、无引用、分段、卡片、附件候选、反问及历史不完整时拒绝。真实平台的历史完备性和调度未验。

### T0527 · 单产品转询

- **优先级 / 目标 / 层级**：`P0` · `G9,G6` · `I`（前置：`T0524,T0526`）
- **PR / 主线提交**：PR #586 · `91bb4590e4d3207bbde6c148ff4014eec1a623ae`
- **证据（S / source）**：relay_single.go 以可信适配器串联获准问题、单目标、专用子区、授权复查和原题交付。
- **证据（A / automation）**：原生 CGO、SQLite 28 组转询与 56 项渠道集成测试通过。
- **证据（I / isolated）**：合成来源回放脱敏、连续追问、重新打开 SQLite、取消、撤权、撤回及不明回执不重试。仅纯文本和模拟适配器，无真实发送、附件转交或后台调度。

### T0528 · 进度卡与分场景回复

- **优先级 / 目标 / 层级**：`P0` · `G9,G6` · `I`（前置：`T0009,T0004`）
- **PR / 主线提交**：PR #570 · `1f6b66dfbf747e462eaaba85b69eb6d284c7eead`
- **证据（S / source）**：internal/im/octo 进度卡关联原题，按收件账本确认最终状态。
- **证据（A / automation）**：App 和 adapter 通过。合入后知识运营与 IM 联合回归 84 项通过，PostgreSQL 专项本地跳过 1 项。
- **证据（I / isolated）**：模拟快慢问题、两人交错、私聊分步、无卡降级和断线恢复。普通群与子区短问答省略卡片，耗时任务更新原卡，待确认不提前报完成。真实客户端未验。

### T0529 · 多产品与本地联合查询

- **优先级 / 目标 / 层级**：`P1` · `G9,G6` · `I`（前置：`T0527,T0528`）
- **PR / 主线提交**：PR #627 · `9181606ffecb2e93a2224acf3372833960515915`
- **证据（S / source）**：联合查询使用协作父任务及原卡回调，限定明确选定的 1 至 3 个产品。
- **证据（A / automation）**：36 项转询回归和 PR CI 通过。
- **证据（I / isolated）**：模拟原收件、本地检索和多个产品，核对来源冲突、缺失、取消、撤权和回执不明不补发。真实代发未启用。

### T0530 · 运行管理

- **优先级 / 目标 / 层级**：`P1` · `G9,G8` · `I`（前置：`T0527`）
- **PR / 主线提交**：PR #601 · `3f335e6deda797a941bdb390f76ad1659e588f39`
- **证据（S / source）**：管理员查询运行证据、限流状态和授权告警，按修订停用。恢复仅通过可信适配器复核。
- **证据（A / automation）**：转询 31 组与路由 6 组通过。
- **证据（I / isolated）**：SQLite 与模拟适配器验证停用、授权恢复、旧任务不复活、队列、回答率和审计脱敏。未接真实群。

### T0531 · 运营候选

- **优先级 / 目标 / 层级**：`P1` · `G9,G6` · `A`（前置：`T0529`）
- **PR / 主线提交**：PR #627 · `9181606ffecb2e93a2224acf3372833960515915`
- **证据（S / source）**：外部结果须独立复核来源、目标知识库、授权和有效期，只产生短期引用，不写入知识缺口。
- **证据（A / automation）**：候选审批、失败结果、越权和过期拒绝用例通过。

### T0532 · 转询隔离回放

- **优先级 / 目标 / 层级**：`P1` · `G9,G8` · `I`（前置：`T0529,T0530,T0531,T0503`）
- **PR / 主线提交**：PR #627 · `9181606ffecb2e93a2224acf3372833960515915`
- **证据（S / source）**：结合 #624 的收件恢复与同卡进度，按转询设计七类样例分层核对。
- **证据（A / automation）**：36 项转询回放和 46 项 IM 回放通过，含 PostgreSQL 元数据 CAS。
- **证据（I / isolated）**：两人快慢交错 1 卡 2 答，两个产品各问一次、父任务交付一次。覆盖跨群拒绝、迟到、无引用合并、两份已就绪结果分段、部分失败、撤权与恢复。传输和进度分层模拟，未做真实客户端或异步先答。

### T0533 · 产品助手真实验收

- **优先级 / 目标 / 层级**：`P0` · `G9` · `R`（前置：`T0532,T0562`）
- **PR / 主线提交**：PR #649 · `4faaf932966dd33b5774b6361d29564e4dc1eb6f`
- **证据（S / source）**：原生 WebSocket、同步补收、收件账本、来源与智能体交集、RunProductRelay、进度卡及原题回执。
- **证据（A / automation）**：TestRelayHistoryRepeatProduct、TestRelayHistoryInterveningChildMessage、TestRelayHistoryDeletedThread 和 Markdown 测试。
- **证据（I / isolated）**：临时 SQLite 覆盖三轮中间短问后删除重建、同产品复用、插入迟到消息拒绝复用。
- **证据（R / real）**：2026-12-14 本机隔离配置接真实双群。已核实删除一处本轮测试子区后自动重建，初版仅传上一句导致主题丢失。修复后同区普通问答序号 1/3/5，另组两次文末提及无结束标记，去提及后 11、17 行正文与回传逐字一致。每轮一张进度卡、一条引用答复。灰度前发现同名产品可能答偏，使用业务全称复测切题。未部署。 追加真实双群单目标联验，WebSocket 两问同区，自动背景命中，省略产品名追问。两张原卡和两条引用答复，各 11 行正文逐字一致。独立探针验证非目标迟到标记不算答案、归档不可写且不判为删除。产品侧无引用旧答复、自动纠偏和多目标仍以模拟为据，未验证部署调度。

### T0534 · 技能中心

- **优先级 / 目标 / 层级**：`P1` · `G10` · `A`（前置：`T0001`）
- **PR / 主线提交**：PR #655 · `cb4b0890369ecacd7c1c4f74ed0c278a7a39b655`
- **证据（S / source）**：技能目录按租户和版本摘要管理内置与上传技能，支持历史版本回退、撤销隔离、按智能体批量授权，以及 PG 173 / SQLite 89 迁移。
- **证据（A / automation）**：PR #655 全部 13 项 CI 通过（App、Frontend、Go Lint、Octo IM adapter、Octo scope isolation、Compose smoke、Swagger 同步），覆盖 TestSkillCenterRollbackPreservesApprovals、TestSkillCenterPromptReadOnlyLiveRevocation、skillGrants.test.ts 等。

### T0535 · 双入口授权

- **优先级 / 目标 / 层级**：`P1` · `G10` · `I`（前置：`T0534,T0403`）
- **PR / 主线提交**：PR #663 · `511ff8ec6820def999bf5d21a1ed8687385efa46`
- **证据（S / source）**：在 PR #655 双入口授权、PR #659 原子复制（SkillGrantCopyDialog / CopyFromAgentID）基础上，PR #663 新增技能集合模型与 PG 178 / SQLite 94 迁移（octo_skill_collections / SkillCollectionDialog），支持从集合按当前版本快照展开授权而保留既有权限与选用设置，并允许无沙箱智能体直接选用已授权纯提示词技能。
- **证据（A / automation）**：PR #663 全部 13 项 CI 通过（App、Frontend、Go Lint、Octo IM adapter、Octo scope isolation、Draft visibility、Compose smoke、Swagger 同步），覆盖 skill_center_test.go、custom_agent_patch_test.go、SkillSettings.test.mjs、AgentEditorModal.test.mjs 与 skillGrants.test.ts。
- **证据（I / isolated）**：在隔离 SQLite 数据库、Gin 路由/处理器（TestSkillCenterHandlers / TestPatchAgentAllowsPromptGrantsWithoutSandbox）、headless Vue SFC 渲染器（SkillSettings / AgentEditorModal）及 Docker compose smoke 环境下验证双入口安装/集合展开/原子复制授权、单个撤权隔离及无沙箱纯提示词直连执行，不触发真实集群或容器创建。

### T0536 · 托管执行

- **优先级 / 目标 / 层级**：`P1` · `G11` · `I`（前置：`T0004`）
- **PR / 主线提交**：PR #616 · `6fc68f101e9d22664edcae2470c8f70f3283166c`
- **证据（S / source）**：结合 #600，在本人普通 Web 会话内按显式授权和候选用途选择环境，已有绑定不迁移，不改变 IM 策略。
- **证据（A / automation）**：策略预热 81 项，托管选择 38 项与 52 个子场景、Swagger 同步和最终 CI 通过。
- **证据（I / isolated）**：HTTP 发送至 SQLite 租约和执行回放、临时 PostgreSQL 引用查询通过。两端同时删除托管字段后仍按旧绑定处理，停用应先关脚本。未实连沙箱。

### T0537 · 安装到执行

- **优先级 / 目标 / 层级**：`P1` · `G10,G11` · `I`（前置：`T0535,T0536,T0405`）
- **PR / 主线提交**：PR #663 · `511ff8ec6820def999bf5d21a1ed8687385efa46`
- **证据（S / source）**：延续 PR #655/#659 运行期摘要核验与防越权过滤，PR #663 补充技能集合快照不静默扩权、旧版未迁移技能配置保护、历史/跨工作区隔离及 Web 轮次中脚本撤权即止（skillTurnGuard）机制。
- **证据（A / automation）**：PR #663 全部 13 项 CI 通过，覆盖 TestSkillCenterCollectionsSnapshotNeverExpands、TestSkillCenterLegacyPreMigrationProtected、TestSkillCenterHistoryAndScopeIsolation、TestSkillCenterWebMidTurnScriptRevocation 与 TestSkillCenterInstallToExecuteJourney。
- **证据（I / isolated）**：在隔离 SQLite 与 stub 运行时下通过 TestSkillCenterInstallToExecuteJourney 等测试端到端验证安装到执行链路：缺沙箱脚本阻断、纯提示词免容器直行、旧版未迁移配置保护、跨租户/历史工作区隔离及轮次中脚本撤权即止。

### T0538 · 成果提交与恢复

- **优先级 / 目标 / 层级**：`P0` · `G12,G11` · `I`（前置：`T0010`）
- **PR / 主线提交**：PR #585 · `3d0ac3d33ced1a5d8090bac49a670e9b880e061f`
- **证据（S / source）**：原生 Octo 文件投递路径复用对象存储与附件表。#577 与 #585 在投递前核验对象并原子登记附件和原题，追加时校验已保存的版本。
- **证据（A / automation）**：internal/im 整包 332 项通过，含混合追加、同名、删除、回执不明、写入回滚和撤权，另有 PostgreSQL 专项本地跳过。
- **证据（I / isolated）**：临时 SQLite 关闭重开后从附件行恢复，模拟中断时仅原题确认后重发，内容摘要一致，模型和沙箱调用为零。存储损坏、写入失败不投递。仅模拟存储与渠道，未验证生产对象孤儿清理或实际掉电。

### T0539 · 文件与成果中心

- **优先级 / 目标 / 层级**：`P1` · `G12` · `I`（前置：`T0538`）
- **PR / 主线提交**：PR #664 · `1297fd928e95c002706705134515679b8bc678db`
- **证据（S / source）**：在 PR #660 成果中心查询、按版本收藏与保留期基础上，PR #664 新增 ArtifactRetentionRunner / PurgeExpiredArtifacts（每日清扫超期未收藏且非投递中成果，失败投递保留完整 30 天窗口，不追溯清除上线前历史）、ExpiringSoon 到期前提示、Web 投递中选中/删除拦截及预览直达原 IM 会话跳转。
- **证据（A / automation）**：PR #664 全部 9 项 CI 通过（App 含 PostgreSQL/SQLite/race、Frontend、Go Lint、Octo IM adapter、Octo scope isolation、Swagger 同步），覆盖 message_artifact_retention_test.go、artifact_retention_test.go、TestDeleteChannelArtifactStagedRefusal、TestArtifactCenterHTTPAndDBIntegration 与 ArtifactLibrary.lifecycle.test.ts。
- **证据（I / isolated）**：在隔离 SQLite 数据库（含 PG 174 / SQLite 90 迁移脚本）、Gin /artifacts?center=true 与 /artifacts/favorite 接口及 ArtifactLibrary headless 渲染环境下，验证权限检索、版本收藏、到期前告警、在途投递删除阻断与后台保留期清理（含上线前历史与失败投递保护）。

### T0540 · IM 进度与重发

- **优先级 / 目标 / 层级**：`P0` · `G12,G6` · `I`（前置：`T0538,T0528,T0412`）
- **PR / 主线提交**：PR #590 · `34584385eee4ce554c275e28d36114ba8b24b7bf`
- **证据（S / source）**：#587 普通与协作卡分开显示保存和投递。引用本人原提问可查看、按编号重发、修改文本并另存新版，不覆盖原件。
- **证据（A / automation）**：原件选择、版本、持久化、重复请求与发送状态测试通过，App 与 lint 通过。
- **证据（I / isolated）**：模拟传输和存储验证同名版本、撤权、结果不明、无卡命令及文本追加和唯一替换。未连接真实群。

### T0541 · 协作成果交接

- **优先级 / 目标 / 层级**：`P1` · `G12,G6` · `I`（前置：`T0538,T0404`）
- **PR / 主线提交**：PR #664 · `1297fd928e95c002706705134515679b8bc678db`
- **证据（S / source）**：保持 IM 子任务默认只读与严格父子成果引用交接（ReadChannelTaskOutputs / CopyChannelArtifact），PR #664 补全 executeChannelWorker 产物捕获边界、多子任务同名二进制文件交接隔离、部分失败单件原件重发及回执不明/回执落库失败即停后续发送防护。
- **证据（A / automation）**：PR #664 全部 9 项 CI 通过，覆盖 TestExecuteChannelWorkerArtifactCapture、TestOctoTeamOutputsSameNamedChildFilesPartialResend 与 TestOctoTeamOutputsUncertainAndReceiptFailureStopsRemaining。
- **证据（I / isolated）**：在隔离 SQLite 协作账本、内存对象存储与模拟 IM 适配器下，验证只读子任务约束、三路同名 report.xlsx 二进制产物按内容摘要与归属校验独立交接、部分失败后重启仅补发失败第 2 件原件，以及回执不明/回执保存失败立即阻断后续发送。

### T0542 · 成果端到端回放

- **优先级 / 目标 / 层级**：`P1` · `G10,G11,G12` · `I`（前置：`T0537,T0539,T0540,T0541`）
- **PR / 主线提交**：PR #664 · `1297fd928e95c002706705134515679b8bc678db`
- **证据（S / source）**：PR #664 基于真实 SQLite 文件与重启后全新 Service 实例完成从沙箱持久化合成 Excel、释放容器与 TurnBarrier 封存到重建服务重发原件的隔离端到端回放，并验证存储中断、超 20MB 拦截、回执不明拒盲发与入站重放幂等。真实 IM 客户端验收另由 T0543 授权执行。
- **证据（A / automation）**：PR #664 全部 9 项 CI 通过，覆盖 TestOctoArtifactE2EReplayExcelReleaseRestartZeroCounts（含独立第二群、跨子区、跨人、跨租户、撤权拒绝及零模型/工具/沙箱计数断言）与 TestOctoArtifactE2EFaultInjection。
- **证据（I / isolated）**：在独立临时 SQLite 文件、对象存储与模拟传输器组成的隔离环境（零真实 IM/大模型）中，完成合成 Excel 保存、TurnBarrier 封存释放与重启重建 Service 后的原件重发（模型生成/工具执行/沙箱创建计数均为 0，独立第二群/跨子区/跨用户/跨租户/撤权均被拒绝），并注入存储中断、超 20MB 拦截、回执不明拒盲发与入站按钮重放幂等故障。

### T0543 · 客户端收件验收

- **优先级 / 目标 / 层级**：`P1` · `G12` · `R`（前置：`T0542`）
- **PR / 主线提交**：PR #670 · `2825f0879a30f3f2aeb8b4191681f8d359dabdee`
- **证据（S / source）**：按 #670 主线重编译收件程序，核对 SendGeneratedFileWithResult、投递账本和原题引用。
- **证据（A / automation）**：复核 #664 成果链测试。客户端三份下载分别经 verify_client.py 校验文件名、回执、SHA-256 与逐字节内容。
- **证据（I / isolated）**：三份不同编号的 44 字节合成文本，独立本地 SQLite 记账。建区与投递分别防重。
- **证据（R / real）**：2026-12-15 真实群、新建子区和私聊各一份。每处同步仅一条匹配附件，原题与发送者匹配。Chrome 三份均可预览，下载摘要与各自原件一致。初测本机合成 DNS 导致机器人回读失败。指定已核验的公网地址后三份原件回读通过，未重发。又按群、子区和私聊各一题三件实测九种格式，原生引用、唯一回执、机器人和浏览器下载摘要及格式读取全部通过。未改变生产实例。

### T0544 · 统一任务展示

- **优先级 / 目标 / 层级**：`P1` · `G13,G14` · `A`（前置：`T0516`）
- **PR / 主线提交**：PR #656 · `ffdec1dd7d3a34ec22989b9b7304ad6ca147362c`
- **证据（S / source）**：任务列表与队列共用状态映射，切换知识库清理旧订阅。
- **证据（A / automation）**：Wiki 与队列 94 项、语言 18 项及前端 CI 通过。

### T0545 · Wiki 构建与恢复

- **优先级 / 目标 / 层级**：`P1` · `G13,G14` · `I`（前置：`T0544`）
- **PR / 主线提交**：PR #656 · `ffdec1dd7d3a34ec22989b9b7304ad6ca147362c`
- **证据（S / source）**：文档结果和生成任务共用抽屉，图谱单独更新。
- **证据（A / automation）**：Wiki 与队列 94 项、语言 18 项及前端 CI 通过。
- **证据（I / isolated）**：隔离浏览器验证旧链接、单次进度请求、失败重试、中断续跑、只读刷新及 390 像素窄屏。

### T0546 · 机器人与渠道导航

- **优先级 / 目标 / 层级**：`P1` · `G13` · `I`（前置：`T0516`）
- **PR / 主线提交**：PR #657 · `e564ee76a523033d747003911e7c778e2a0050ec`
- **证据（S / source）**：合并机器人详情与私聊配置抽屉，区分启用与实时在线状态，记录仅在转询唯一证明原会话且当前有权时链接原会话，保留书签与区域参数。
- **证据（A / automation）**：PR #657 全部 9 项 CI 通过（App、Frontend、Go Lint、Octo IM adapter、Octo scope isolation、Octo identity guard、Docs check），含 octo_delivery_events_test.go、octoWorkspace.test.ts。
- **证据（I / isolated）**：隔离浏览器 octoWorkspace.browser.test.mjs 验证工作区导航、渠道详情与运行记录跳转。

### T0547 · 群与子区编辑

- **优先级 / 目标 / 层级**：`P1` · `G13,G14` · `I`（前置：`T0546`）
- **PR / 主线提交**：PR #666 · `4b05e45d31cb353d8932f21bdff84b2f7af8a44b`
- **证据（S / source）**：在 PR #657 组织树、窄屏导航与多 Bot 对照基础上，PR #666 让知识库 OctoKBUses 抽屉内嵌复用共用 OctoScopeEditor（含未保存确认与继承回落提示），并新增 OctoScopeBatchDialog / octoScopeBatch 在知识库与群配置双入口支持批量授权/撤销/复制差异预览及逐项失败与 409 冲突报告。
- **证据（A / automation）**：PR #666 全部 4 项 CI 通过（Frontend 测试/类型检查/构建、Docker multi-stage、Docs check、Octo identity guard），覆盖 octoScopeBatch.test.ts、octoConsolidation.test.ts、octoScopeDisplay.test.ts 与 octoKBUsesDisplay.test.ts。
- **证据（I / isolated）**：在隔离 headless Vue 渲染器与全量模拟 Playwright 工作区测试（octoWorkspace.browser.test.mjs）下验证双入口打开共用编辑器、子区撤销直绑继承回落、批量差异预览跳过已一致/无权目标及 409 局部冲突逐项汇报。

### T0548 · 实际权限诊断

- **优先级 / 目标 / 层级**：`P1` · `G13,G10,G11,G12` · `I`（前置：`T0516`）
- **PR / 主线提交**：PR #657 · `e564ee76a523033d747003911e7c778e2a0050ec`
- **证据（S / source）**：PreviewOctoPermissions 复用实际私聊、在线态、作用域、协作、文件投递与外部专家校验逻辑，解释多原因限制与未知状态，设置 no-store 且不泄露其他区域或触发执行。
- **证据（A / automation）**：PR #657 全部 9 项 CI 通过，覆盖 im_octo_permissions_test.go、octo_permission_preview_test.go、workspace_extensions_test.go 与 octoPermissionCheck.test.ts。
- **证据（I / isolated）**：隔离浏览器 octoWorkspace.browser.test.mjs 验证管理员只读权限诊断与多限制解释；非管理员提示与限制项直跳链接按后续交互评审单列。

### T0549 · 去重与体验回归

- **优先级 / 目标 / 层级**：`P1` · `G13,G14` · `I`（前置：`T0545,T0547,T0548,T0519`）
- **PR / 主线提交**：PR #666 · `4b05e45d31cb353d8932f21bdff84b2f7af8a44b`
- **证据（S / source）**：按 experience-and-consolidation.md 清理前端重复链路：listAllIMChannels() 通过 taskReader 按 (token, tenant) 作用域合并进行中并发请求且不缓存陈旧结果；OctoIssuesPage 在总览视图复用 OctoWorkbenchView 的 workbench/summary 避免父子重复读取；OctoIssueRetests 隐藏页签跳过 5s 轮询，OctoQualitySplitView 卸载清理 scanRefreshTimer。
- **证据（A / automation）**：PR #666 全部 4 项 CI 通过及 25/25 相关单测、18/18 多语言校验通过，覆盖 octoConsolidation.test.ts、octoWorkspace.test.ts 与 taskPresentation.test.ts。
- **证据（I / isolated）**：在隔离合成工作区与模拟网络计数对照下验证并发 listAllIMChannels() 请求数 2 → 1、总览页 workbench/summary 重复请求 2 → 1、跨租户切换即时隔离与零旧缓存残留。

### T0551 · 部门专家目录

- **优先级 / 目标 / 层级**：`P2` · `G6,G10,G13,G14` · `I`（前置：`T0411,T0516,T0535`）
- **PR / 主线提交**：PR #668 · `fbf85789d6c38483486354a4cda5c48e0f2f9318`
- **证据（S / source）**：核对 internal/octointegration/internal_expert.go 按部门动态共享（user_id == "" 仅允许 discover/invoke，禁止空用户 edit/publish）、权限分离与依赖检查，以及 frontend KnowledgeBaseList.vue 只读成员目录入口、InternalExpertDialog.vue 查看者守卫和 6 语言 agent.ts。
- **证据（A / automation）**：CI #668 9/9 全绿：Format/vet/test/build（run 49359335362，含 CGO 与 -race）、Frontend Test/type-check/build（run 49359335348，check-i18n 18/18 与 vue-tsc 通过）、golangci-lint（run 49359335441）及 Octo scope isolation（run 49359335294）。
- **证据（I / isolated）**：TestInternalExpertDynamicDepartmentShareAndRealHTTPFlow 在真实 httptest.Server + SQLite 验证按部门动态共享、新成员继承、离岗/停用撤权与暂停生效；CI Playwright internalExpert.browser.test.mjs 实连后端验证只读目录与草稿/发布/共享流程；真实环境验收归 T0556。

### T0552 · IM 专家选择

- **优先级 / 目标 / 层级**：`P2` · `G6,G11,G13` · `I`（前置：`T0507,T0547,T0548,T0537`）
- **PR / 主线提交**：PR #668 · `fbf85789d6c38483486354a4cda5c48e0f2f9318`
- **证据（S / source）**：核对 internal/im/octo_expert_selection.go（群/子区/私聊按授权选人、单路/技能/非绑定临时分工/预设团队、策略关闭、超时与递归拒绝）及 TeamTemplatePicker.vue / teamTemplates.ts IM 绑定配置入口（6 语言 agentTeam.ts）。
- **证据（A / automation）**：TestOctoExpertUnboundTemporaryCollaboration、internal/im/... 单测及前端 check-i18n / TeamTemplatePicker.test.ts 通过；CI #668 9/9 全绿（含 Octo IM adapter run 49359335289）。
- **证据（I / isolated）**：TestOctoExpertSelectionRealDBIntegration 在真实 SQLite + beginOctoTeam 下验证群绑定团队、子区非绑定多主题临时分工、私聊单专家、运行中停用与取消共享即时生效；真实群联验归 T0556。

### T0553 · 内外专家联合交付

- **优先级 / 目标 / 层级**：`P2` · `G6,G9,G12` · `I`（前置：`T0552,T0532,T0542,T0508`）
- **PR / 主线提交**：PR #669 · `e4b84337dfdfd88e09b3d568a883fe210f635228`
- **证据（S / source）**：核对 internal/im/octo/relay_joint_policy_test.go 与 internal/im/product_relay_test.go 对真实本地 InternalExpert 与外部助手联合交付、最少外发、来源冲突汇总、防重放、取消与迟到屏障的覆盖。
- **证据（A / automation）**：go test ./internal/im/... 全通过；CI #669 7/7 全绿（Format/vet/test/build run 49449908709、Octo IM adapter run 49449908730、golangci-lint run 49449908800）。
- **证据（I / isolated）**：TestRelayJointLocalExpertCancelAndLateArrival 与 TestOctoJointRelayRealLocalExpertSameCardAndOriginalResend 在 SQLite 真实 InternalExpert + 模拟外部助手下验证最少外发、冲突标注、中途停用撤权、取消后屏蔽迟到回包、同卡汇总与原件零重生成重发（含跨用户拒绝）；真实群验收归 T0556。

### T0554 · 外部专家与团队接入

- **优先级 / 目标 / 层级**：`P2` · `G15,G10` · `I`（前置：`T0411,T0303,T0507,T0557`）
- **PR / 主线提交**：PR #669 · `e4b84337dfdfd88e09b3d568a883fe210f635228`
- **证据（S / source）**：核对 internal/octointegration/employee_expert.go 结构化脱敏 types.AuditLog 持久化（octo.employee.*，零明文提示词/答案/凭据）、employee_expert_run.go 仅提示词型已审核技能引导（禁脚本/沙箱，停用失败关闭）及 internal/handler/employee_access_test.go 专家授权校验。
- **证据（A / automation）**：TestEmployeeBindingsExpertGrantsValidation、TestEmployeeExpertAuditSkillsTimeoutAndEarlyDownload 及 internal/octointegration/...、internal/handler/...、cli/... 单测通过；CI #669 7/7 全绿。
- **证据（I / isolated）**：在真实 httptest.Server + SQLite 上验证 /employee/experts/ask、/employee/teams/delegate、/employee/tasks/{id}/artifacts 全链路、技能引导与停用拒绝、未完成 409 下载拒绝、超限超时转 failed 与结构化审计落库；真实集团助手联验归 T0559 / T0556。

### T0555 · 专家效果对照

- **优先级 / 目标 / 层级**：`P2` · `G6,G8,G15,G17` · `I`（前置：`T0553,T0554`）
- **PR / 主线提交**：PR #669 · `e4b84337dfdfd88e09b3d568a883fe210f635228`
- **证据（S / source）**：核对 internal/octointegration/expert_benchmark_test.go 同集冻结样本矩阵（simple_qa/single_product/cross_product/report_task）对比 baseline、skills、expert_team（含已定价与未定价未知费用保留）及权限/投递安全矩阵。
- **证据（A / automation）**：TestExpertTeamBenchmarkAndSecurityMatrix 在 CGO + -race 下通过；CI #669 7/7 全绿（含 App run 49449908709 与 Octo scope isolation run 49449908750）。
- **证据（I / isolated）**：隔离 SQLite + collaboration.Runtime 完整回放四类冻结任务，输出选人、质量、引用、Token、费用及失败样本，确认越权 0、错投 0、重复投递 0；计时与容量性能留 T0709，真实业务验收归 T0556。

### T0556 · 专家业务验收

- **优先级 / 目标 / 层级**：`P2` · `G6,G15` · `R`（前置：`T0555,T0509`）
- **PR / 主线提交**：PR #681 · `607e162f4109266bc3255aaf49dcfeded78d720a`
- **证据（S / source）**：对照员工应用、专家目录、团队委派、结果下载和逐片段校验，核对 #669 与 #681。
- **证据（A / automation）**：复测专家修订、共享、工具授权与下载拒绝。#681 对应整包 104 项通过。同名不同资料保留，第二片段变化后查询和下载均返回 403。
- **证据（I / isolated）**：独立工作区临时创建员工映射、两位专家及团队。真实全文索引、只读模型客户端与本地测试向量。重复请求返回同一结果，修改原问复用同一幂等键被拒绝。授权与结果下载由实际服务执行，群转交分步完成。
- **证据（R / real）**：2026-12-15 原隔离群确认三名成员后实名提问，原题和身份经专用机器人核验，按次交给受限员工应用。仅检索权限不能委派，获授权后两位专家和负责人按公开配置指南生成报告。首次检查发现引文重复，未投递初稿。修复后核对单篇多片段只列名一次，引用原题交付一次，机器人回读与 Chrome 下载均与专家原件逐字节一致。撤销下载、查询、共享和映射后对应请求被拒绝。详见独立副本与真实客户端联验。未验证常驻自动路由。

### T0557 · 外部助手基础接入

- **优先级 / 目标 / 层级**：`P0` · `G15,G18` · `I`（前置：`T0515`）
- **PR / 主线提交**：PR #582 · `fd173d38381f28e06c13000a8ed62fdf11ac4d1e`
- **证据（S / source）**：受限员工身份只接入列库和检索。CLI、stdio MCP 与检索技能使用相同权限，原有对话身份保持独立。
- **证据（A / automation）**：CLI 全模块通过。三个命令名各 17 项回环检查，含越权拒绝、旧工具、技能安装和独立授权的带引用问答。
- **证据（I / isolated）**：真实本地 Lite 子进程与 CLI 合成凭据 9 项互通通过，停用、恢复及撤权生效。顶层退出因 Windows 不支持 SIGTERM 失败，已核对无残留。问答使用独立模拟授权，不扩展员工权限。集团联验另列。

### T0558 · 知识生效与失效

- **优先级 / 目标 / 层级**：`P0` · `G19,G17` · `I`（前置：`T0514,T0412`）
- **PR / 主线提交**：PR #591 · `4eed3d021f9256aca912c88efca436e91d9624b3`
- **证据（S / source）**：#583 普通追问和渠道历史复核。受治理文档绑定来源、负责人、版本、有效期与独立审核，引用、工具、下载、恢复和流式重连复核当前依据。
- **证据（A / automation）**：历史与重连 32 项、Wiki、图谱、审核、下载与路由聚焦通过。Windows 数据库全包另有证书及路径用例失败，Linux App、权限隔离和 Compose 冒烟通过。
- **证据（I / isolated）**：隔离 SQLite 回放双人审核、冲突、替代、撤回、改版和过期。临时 PostgreSQL 17 最小表实测迁移 170 与跨租户修订隔离。未操作生产。

### T0559 · 集团助手联验

- **优先级 / 目标 / 层级**：`P1` · `G15,G18` · `R`（前置：`T0557`）
- **PR / 主线提交**：PR #675 · `625a2479b84c0fd10e6f3e2d64b25db8b877cd3e`
- **证据（S / source）**：复用工作区 MCP 端点的工具与知识库授权、员工签名检索及 CLI stdio。应用与员工连接不互作后备。#676 更新内置检索技能，独立目录安装核对通过。
- **证据（A / automation）**：PR #675 新增 application_mcp_retrieval。两个库均索引同一检索词，验证只列授权库、工具范围、文档与片段、明确越界错误和禁用后原客户端拒绝。
- **证据（I / isolated）**：真实 DSH MCP 客户端分别经工作区 HTTP 端点和员工 stdio 连接主线服务。公开配置指南正文和来源标识命中，越库拒绝。停用端点后原请求返回 403，移除员工映射返回 403，撤销密钥返回 401。核对同一脱敏主体的成功与拒绝审计。使用合成身份、真实 SQLite 全文索引和本地模拟嵌入，应用关键词检索未调用嵌入模型。
- **证据（R / real）**：2026-12-15 交叉核对获准员工在真实私聊及测试群的两次身份，独立工作区仅映射该员工。用受限应用和真实 DSH 客户端验证 HTTP 服务端点及员工 stdio，知识库交集、来源引用、越界与无签名拒绝通过。停用端点和移除员工映射后拒绝，撤销密钥后原调用未认证，审计匹配同一脱敏主体。详见独立副本与真实客户端联验。仅本地受信签发，未接共享助手或正式组织目录。

### T0560 · 企业知识主线验收

- **优先级 / 目标 / 层级**：`P0` · `G6,G9,G12,G15,G17,G18,G19` · `I`（前置：`T0513,T0517,T0527,T0540,T0557`）
- **PR / 主线提交**：PR #593 · `85af4f74e14eeb38c6f4bf85511b9823e2cfe833`
- **证据（S / source）**：企业知识主线隔离验收入口见开发流程。关闭团队、技能与沙箱的基础问答仍可用，真实员工客户端联验归 T0559。
- **证据（A / automation）**：脚本单测 7 项通过，缺项、跳过、失败均拦截。Linux App 通过。Windows 附加全包检查有 125 个同名失败可在改动前的 452b5f6196 复现，本轮新增失败已修复并复测通过。
- **证据（I / isolated）**：主线运行 python scripts/octo_acceptance.py，11 包 82 个必测项通过。临时 SQLite、回环模型与模拟渠道验证同题授权差异、转询、过期拒答、运营闭环、原件重发及故障恢复。未向真实群发送消息，未做压测。

### T0561 · 产品 Bot 转询适配与预检

- **优先级 / 目标 / 层级**：`P0` · `G9,G8` · `I`（前置：`T0522,T0525,T0526`）
- **PR / 主线提交**：PR #643 · `667384ec7341f288c044c6afbb5da6b64194e9fa`
- **证据（S / source）**：原生 Bot 自身身份、受众摘要、持久建区和发送占用、原生引用及明确终态。配置底座已合入 #642。隔离协议基线为 octo-server 0c1f0b81052fd5ae232bdb5f0fe183e66dc4c033，仅使用发问 Bot 自身，实际部署版本未核实，见 T0533。
- **证据（A / automation）**：TestRelayNative、TestRelayReceipt、TestRelaySource 验证重启、未知回执、来源隔离与撤权。
- **证据（I / isolated）**：临时 SQLite 与本地 HTTP 服务覆盖建区、定向提及、按序回放和丢失回执不重发。

### T0562 · 单产品真实入口接线

- **优先级 / 目标 / 层级**：`P0` · `G9,G6` · `I`（前置：`T0561,T0524,T0527,T0528`）
- **PR / 主线提交**：PR #643 · `667384ec7341f288c044c6afbb5da6b64194e9fa`
- **证据（S / source）**：普通群与子区接入 ProductRelay，已授权用户文本按规则转询，复用原卡和停止。
- **证据（A / automation）**：TestOctoProductRelay 与 TestRelayChannel 覆盖本地限定、角色隔离、撤权、原会话回执与防环。
- **证据（I / isolated）**：合成来源、原生 HTTP 消息和收件账本串联，追问引用原回执复用同区，停用后重入不重发。

### T0563 · 产品助手配置与启用

- **优先级 / 目标 / 层级**：`P0` · `G9,G13` · `I`（前置：`T0561,T0523,T0530`）
- **PR / 主线提交**：PR #643 · `667384ec7341f288c044c6afbb5da6b64194e9fa`
- **证据（S / source）**：区域规则弹窗增加双确认和暂停，启用时校验修订、来源渠道、凭据和受众。
- **证据（A / automation）**：管理接口覆盖过期、重放、伪造、换操作者、跨租户、事务回滚与暂停。
- **证据（I / isolated）**：真实 Vue 组件配合合成 API 在 Chromium 验证预检、双确认、过期拦截、切换来源与暂停。

### T0565 · 产品专家发现与连续追问

- **优先级 / 目标 / 层级**：`P0` · `G9,G6` · `I`（前置：`T0562,T0563,T0564`）
- **PR / 主线提交**：PR #646 · `30c31ecc63690ae4347f3c33433d99deb0ab137a`
- **证据（S / source）**：按授权目录的职责短语与示例发现产品。只读预览能力文件，同会话延续与删除后换代，补问绑定原目标和总预算。
- **证据（A / automation）**：PR #646 七项检查通过。SQLite FTS5 聚焦测试 93 项通过，含 TestRelayDiscovery、TestRelayNativeReplyForms、TestRelayProfilePreview、TestOctoRelayOperationsRBAC 和 TestOctoProductRelayStop。
- **证据（I / isolated）**：TestRelayHistoryDeletedThread 和 TestRelayHistoryNoGuessedDeletion 用模拟平台复核删除重建、归档与故障隔离。TestRelayEvidenceJointReplay 和 TestRelayEvidenceSecondCheck 核对各三次定向提问、原群一次交付。真实部署版本、删除信号和客户端体验仍由 T0533 验证。

### T0566 · 外部专家注册与多选管理

- **优先级 / 目标 / 层级**：`P0` · `G9,G6` · `I`（前置：`T0565`）
- **PR / 主线提交**：PR #649 · `4faaf932966dd33b5774b6361d29564e4dc1eb6f`
- **证据（S / source）**：渠道页专家目录与原群入口共用注册、草稿、能力预览、预检、授权和暂停。显示显式选择数，不代替实际权限检查。
- **证据（A / automation）**：PR #649 全部 12 项 CI 通过，含前端类型检查、测试和构建。导航与渠道单元 22 项、国际化 18 项通过。
- **证据（I / isolated）**：本机 Chrome 隔离测试覆盖两位专家、三处来源、只读模拟和运行记录、切换租户与原入口。未启用真实关系。

### T0567 · 智能体与来源独立授权

- **优先级 / 目标 / 层级**：`P0` · `G9,G6` · `I`（前置：`T0565`）
- **PR / 主线提交**：PR #649 · `4faaf932966dd33b5774b6361d29564e4dc1eb6f`
- **证据（S / source）**：PG 172 / SQLite 88 只新增限制表。智能体、精确来源与原授权取交集。平台预检后及交付前再次复核策略。
- **证据（A / automation）**：TestRelayExpertPolicy、TestRelayExpertScopeIntersection、TestRelayExpertRevokeDuringPreflight 与管理路由权限测试通过。
- **证据（I / isolated）**：本机 Chrome 跨 101 位专家多选、禁用、冲突与租户切换。临时 PostgreSQL 17 合成回执从 171 升到 172，未启用向量扩展。SQLite 升级保留原授权与历史。

### T0568 · 专家路由与答偏复核

- **优先级 / 目标 / 层级**：`P0` · `G9,G6` · `I`（前置：`T0565`）
- **PR / 主线提交**：PR #649 · `4faaf932966dd33b5774b6361d29564e4dc1eb6f`
- **证据（S / source）**：ExternalExpert 接入 Octo IM，按获准范围提问、复核答偏、限制补问，按字段对照独立产品来源。其他协议按需接入。
- **证据（A / automation）**：TestRelayExpertCorrection、TestRelayExpertSplitPunctuation、TestRelayExpertMetricComparison、TestRelayExpertPausedPeerStaysLocal 和 TestRelayComparisonDelivery 通过。
- **证据（I / isolated）**：CGO SQLite 与模拟平台按原消息回放，验证业务背景、每次新建、超长拒绝、暂停及别名、分段、撤权、跨产品隔离和单次回复。新增路径真实验证仍归 T0533。

### T0564 · 联合转询接线与恢复

- **优先级 / 目标 / 层级**：`P0` · `G9,G6` · `I`（前置：`T0562,T0563,T0529,T0532`）
- **PR / 主线提交**：PR #643 · `667384ec7341f288c044c6afbb5da6b64194e9fa`
- **证据（S / source）**：联合任务按来源拆分，局部调度器仅处理当前父任务，逐目标鉴权后原题单发。
- **证据（A / automation）**：TestRelayBatchRuntime 和 TestTickLocal 覆盖局部失败、取消、重启及跨租户隔离。长答按来源限长，截断前、后均检查。无法核实授权时停止投递。
- **证据（I / isolated）**：TestRelayChannelMultipleProducts 串联两路独立子区与本地合成检索，原会话仅交付一次。

### T0569 · 固定反例和资产清单

- **优先级 / 目标 / 层级**：`P0` · `G6,G9,G8` · `A`（前置：`T0568,T0555,T0579,T0580,T0581,T0582`）
- **PR / 主线提交**：PR #706 · `35576473be064625a82ad0b1cfd0f83d8a034cea`
- **证据（S / source）**：knowledge-relay.md 记录入口、授权、团队引用、A11 与 B1～B10 正反例及旧版结果。
- **证据（A / automation）**：TestRelayRouteLegacyBaseline 与既有路由、团队、专家、质量样本测试通过。固定短名仅在职责括号中时的漏选、无名、歧义、仅本地、换题、错区、撤权、无效和过期保存。

### T0570 · 单会话回归与能力授权

- **优先级 / 目标 / 层级**：`P0` · `G6,G9,G12,G15,G19` · `I`（前置：`T0569`）
- **PR / 主线提交**：PR #725 · `6efaba51633e38ec7f7f009797a9af3daa6bd377`
- **结论**：保留 #707 原记录。#718 合并提交 89367d6a00e2e0626be7ffadcbd2f19f2a11215f。基础回归与角色收窄分别留证，真实收件另列 T0583。#721 c674de9be4c07db9880e3c9a0a5a4a4ceb68d791。#722 fee06d2e51f94ee59d5f1c94f671536f0d49de00。#723 40a0c20b775c4d686137b1e5e783e908026aef3c。#724 8fcc5adb3ea53a88ea07446b03a8b363994190f1 在本地检索不完整时阻止自动外询，单独回放两处策略。#725 在 #723 基础上验证四行，T0574 保留远端等待与重启接管，T0576 另验混编和跨沙箱交接。
- **证据（S / source）**：内部与产品助手共用不含授权的匹配描述，保留各自执行和实时授权。#713～#715 提供历史与取件、逐来源证据。#717 收窄默认源码工具，#718 加入三项资格、空库排版与成员版本授权。#721 按来源核对权限与文档版本，#722 补单人 IM 当前问题，#723 的 list_session_artifacts 和 deliver_artifact 复用当前用户、原渠道和批次的原件授权。
- **证据（A / automation）**：同题内外匹配对照、错区拒绝及既有 IM、团队、组织授权和转询测试通过。#717 和 #718 合入后七包 124 个顶层用例通过。角色与成员技能另验显式名单、版本变化、撤权与跨区拒绝。#721、#722、#723 的 CI 通过。指定文档、授权撤销、同文异版、图库、口语取件和失败补发通过。对 32 组文档与 24 组显式证明组合核对工具、重试和终答事件。
- **证据（I / isolated）**：合成 IM 适配器、SQLite 与本地 HTTP 登记两个不同群和同一入口。第二群仅见一位获准成员，暂停第一群使用的另一成员后原任务拒绝授权，第二群任务仍可继续。未验独立技能执行。上述为 #707 的范围。#718 的 12 包 110 项隔离回放通过，覆盖已有企业知识和协作主线。新增成员技能另有合成用例，未验真实部署。 在 #725 候选运行 scripts/octo_acceptance.py，322 个必测项覆盖 Web、Octo、另一 IM 的四种入口、同模型多库、旧共享与角色和技能收窄。29 个原件场景使用临时 SQLite 和本地文件，关闭重开后核对单件或整批原件。模型、沙箱清单和渠道为隔离替身，真实收件仍交 T0583。

### T0571 · 三份局部交互评审

- **优先级 / 目标 / 层级**：`P0` · `G6,G9,G13` · `S`（前置：`T0569`）
- **PR / 主线提交**：PR #719 · `eb6d7455cd7a15c323fed3d52b4c867520759873`
- **结论**：沿用 #719 已确认入口。experience-and-consolidation.md 的 T0571 结论复核角色、技能、模型、产品三步接入、平铺名单与异常恢复。只验设计，后续实现和真实收件分开统计。
- **证据（S / source）**：智能体编辑、产品助手接入、固定团队局部稿与 U1～U8 逐项对照，已交付与待验分列于交互设计。
- **证据（A / automation）**：六种状态摘要和未核实策略、角色读回、旧入口及弹窗焦点测试。六语检查与 CI 通过。
- **证据（I / isolated）**：合成工作区与浏览器验证窄屏、重读、表单定位、无重复登记、跨工作区响应作废和只读模拟。未做真实管理员计时。

### T0572 · 产品接入与配置生效

- **优先级 / 目标 / 层级**：`P0` · `G6,G9,G13` · `I`（前置：`T0570,T0571`）
- **PR / 主线提交**：PR #734 · `ae1e9c069062ee9cd5ba8bc3ea28f142921263f1`
- **证据（S / source）**：现有编辑器接入团队、产品接入三步、授权范围、模拟结果和启用流程。
- **证据（A / automation）**：六语校验、组件交互、类型检查、桌面与窄屏浏览器回放。
- **证据（I / isolated）**：隔离浏览器从能力资料到预览和启用，覆盖保存失败与重试、窄屏可操作性，无真实发送。

### T0573 · 由主智能体选择能力

- **优先级 / 目标 / 层级**：`P0` · `G6,G9` · `I`（前置：`T0574`）
- **PR / 主线提交**：PR #741 · `bb805049246c094edfb2838cbbf569fecedbdd0e`
- **结论**：按主入口复核后完成 I 级验收。真实渠道单列 T0578 和 T0583。
- **证据（S / source）**：#731 按当前身份筛选名片，入口模型只返回动作和引用。比较问题逐项核对目标及修订，未知或撤权不得外询。 #740 在主引擎按身份注入工具，凭本轮成员引用、职责与原题选人。 #741 对照 T0566 的产品登记和展示、T0567 授权交集、T0568 模拟和答偏复核。普通入口调用 consult_product 时，由主智能体选择本轮成员与子题，服务端验证凭据、权限及修订，工具执行不二次选人。
- **证据（A / automation）**：TestRelayPlannerExcludedProducts 覆盖两名成员并列排除、重复提及与转折。TestRelayPlannerClarificationAndComparison 核对逐项修订，TestRelayPlannerRenamedMemberInAnotherDomain 对照更名和撤权。 #741 TestProductLeadEngineToolLoop、TestRelayLeadNativeAgentLoop、TestRelayPlannerPreviewUsesBoundAgentWithoutSending、TestRelayExpertLegacyOffAndIndependentConsultation、TestLeadRelayRecheckDoesNotReplan 及接入层完整包通过。
- **证据（I / isolated）**：临时 SQLite、模拟 IM 和可控模型。TestRelayPlannerAdmissionAndDispatch 逐项核对已授权、旧版关闭、拒绝、模型缺失、引用异常、强制协作和撤权。模拟名片不含无权成员，不发真实消息。真实语义效果另验。 #741 真实模型经结构化接口读取当前工具和材料，按职责处理无名、简称和多问句，同名先问清，双产品分别取证，用户拒绝和无授权零外询。模拟和实际权限检查分段验证，无向量或历史评分依赖。 真实模型通过结构化桥在部署设备隔离验证无名双问句、简称、双产品分题、同名澄清、无授权、拒绝外询和独立新题。

### T0574 · 统一持久化协作运行时

- **优先级 / 目标 / 层级**：`P0` · `G6,G9,G12,G15` · `I`（前置：`T0570`）
- **PR / 主线提交**：PR #729 · `4b8bb587b84c00db4b9d015420d9754ff0e9d44c`
- **证据（S / source）**：#726 与 #729 统一内部与产品成员调度，Web 不获得群身份。目标修订后撤销项、旧审批及迟到事件不得交付。
- **证据（A / automation）**：TestRemoteMemberEarlyReplyAndDuplicateCallback、TestRemoteMemberUncertainNeverReplays、TestRemoteMemberPauseDuringLookup、TestGoalRevisionFencesLateChildAndOldApproval 与逐件回执回归通过。#729 七项 CI 通过。
- **证据（I / isolated）**：临时 SQLite 与合成模型。TestSameLocalMemberAcrossWebAndIM 核对同一成员的 Web 和 IM 委派、知识范围与会话隔离。TestMemberDirectWhileDelegated 在 IM 委派等待时用同一智能体直接回答 Web 同题，核对各自输入、附件范围与结果归属。原题与同卡改目标、接管、部分失败补发另见 #726、#729。真实外发与收件仍待 T0578、T0583。

### T0575 · 单产品委派与综合交付

- **优先级 / 目标 / 层级**：`P0` · `G6,G9` · `I`（前置：`T0573`）
- **PR / 主线提交**：PR #741 · `bb805049246c094edfb2838cbbf569fecedbdd0e`
- **结论**：按主入口复核后完成 I 级验收。真实渠道单列 T0578 和 T0583。
- **证据（S / source）**：#733 的产品成员执行器复用入口模型核对原题、来源及缺口。旧版不得绕过核对或扩大用途。 #741 新收件在入口形成委派。程序只还原本轮获准片段，产品结果回交入口。
- **证据（A / automation）**：TestOctoProductBotExecutorEntryChecksEvidence、TestRelayReviewDisplayNameIsOnlyAttribution、TestRelayNaturalNativeQuestion 与 TestRelayWindow 系列验证引文不符、改名、无额外指令、等待和停止。 #741 TestRelayLeadDiscoveryAndPinnedDelivery、TestRelayLeadContinuationUsesOnlyPriorAuthorizedMember、TestRelayLeadRebuildOnlyPreviouslyAskedClause、TestRelayWindowStopsWithoutRemoteCancelClaim、TestRelayReviewActionDoesNotClaimReceipt 及 IM 和适配器完整包通过。
- **证据（I / isolated）**：临时 SQLite、模拟模型和渠道联合回放。产品侧仅收到对应问题，受理与确认完成分开。原始请求回执恢复后只交付一次，未知发送结果不重发。真实业务与收件另验。 #741 真实模型与原生适配器采用合成名片、隔离回执和模拟平台，方法题只讲流程，办理题只报排队。无产品名和简称各收到一次产品答复，带来源地址的答复进入汇总，原题各交付一次。原文复验不扩大子题。 在部署设备由测试名片和模拟产品驱动原生适配器，无名称和简称分别单次收发，来源地址不影响正文回流。

### T0576 · 固定混编团队与运行体验

- **优先级 / 目标 / 层级**：`P1` · `G6,G9,G10,G11,G12,G13` · `I`（前置：`T0577,T0572`）
- **PR / 主线提交**：PR #743 · `fce0fd94e74dd95d68a8480b5e92f4d6bfa150b2`
- **结论**：保留 #738 的四包证据，按 #740、#741 的新入口补验。固定团队与自动选人分开回放，模型桥和渠道模拟仅计 I 级。
- **证据（S / source）**：固定名单与版本由入口批准，内部负责人调度，产品和内部成员分别取证，只有入口可交付。 自动模式展示职责，固定团队先发现席位，再由负责人指明成员和子题；产品不能绕过主任务自行交付。
- **证据（A / automation）**：TestFixedTeamIndependentCoordinatorHandoff、TestFixedTeamLocalAndTwoProducts、TestModelBudgetRecoveredParentCannotResetOrRefund、TestSkillActivation 系列。 TestRelayLeadMixedAgentLoop、TestFixedTeamProductRosterPrecedesCoordinatorAssignment、TestFixedTeamLocalAndTwoProducts、TestChannelCollaborationRevocationAndStop 与 TestCollaborationRecoveryDoesNotReinstateRemovedGrants 通过。
- **证据（I / isolated）**：临时 SQLite、合成渠道和模拟模型分段核对分工、复核、依赖、撤权、重开存储、成果交接与单次交付。真实群和外部业务判断另验。 真实模型经测试桥选择内部校对员和产品，各自取证、统一答复。固定编组另用脚本驱动一内两外，真实调度、两份临时文件与摘要、磁盘库重开及同卡对账连续三轮通过。产品端、收件和成败回执模拟。 部署设备真实模型混编通过，固定团队的模拟回执、数据库重开、重复领取拒绝和同卡更新由无测试覆盖层的独立程序复验。

### T0577 · 单产品切换与回退演练

- **优先级 / 目标 / 层级**：`P0` · `G6,G9,G8` · `I`（前置：`T0575`）
- **PR / 主线提交**：PR #741 · `bb805049246c094edfb2838cbbf569fecedbdd0e`
- **结论**：按主入口复核后完成 I 级验收。真实渠道单列 T0578 和 T0583。
- **证据（S / source）**：生效产品配置与待审版本分离，旧客户端不能放宽历史授权。 #741 主入口计划绑定原收件，拒绝在回退时用旧路径重新选择并发送。
- **证据（A / automation）**：TestRelayCutoverDrainRestartAndReverse、TestRelayCutoverUnknownSendRetainsOwnership、TestCustomAgentConsultationDefaultsAndRollback。 #741 TestRelayCutoverDrainRestartAndReverse、TestRelayCutoverUnknownSendRetainsOwnership 均覆盖 legacy 和 lead。TestRelayRevisionRollbackAndReconcile、TestCustomAgentConsultationDefaultsAndRollback、TestCollaborationRecoveryDoesNotReinstateRemovedGrants 通过。
- **证据（I / isolated）**：临时数据库执行升级、双路径归属、停写排空、重启与回退。未知回执不重发。未操作生产库。 #741 磁盘 SQLite 独立副本复核旧授权和新入口，排空后切换策略，重新打开库回退，原回执与两份文件摘要保留，未决投递不重发。只验隔离回退。

### T0579 · 修复 IM 历史串题

- **优先级 / 目标 / 层级**：`P0` · `G6,G9` · `I`（前置：`T0509`）
- **PR / 主线提交**：PR #698 · `1102d94db6d02ee3528202bd1aea9283b7a934c4`
- **证据（S / source）**：#691 封闭失败回合，#698 限定 IM 跨轮摘要和本轮指令，保留追问。
- **证据（A / automation）**：捕获模型输入和检查点回放通过，覆盖已答、兜底、切题、明确追问和 Web 对照。
- **证据（I / isolated）**：通过本地适配器把引擎组装的消息交给独立模型客户端，四组回放通过。长摘要下新建中性文件只选创建工具，明确追问承接上文，新题独立回答，指代不明先澄清。工具为替身，未使用生产模型或真实渠道。

### T0580 · IM 命令与会话控制

- **优先级 / 目标 / 层级**：`P0` · `G6,G12` · `I`（前置：`T0509`）
- **PR / 主线提交**：PR #704 · `6ca881cc9ea03afd1093eefbd1d9b3358777f0b0`
- **证据（S / source）**：#700、#702 提及与命令解析、个人映射、协作控制。#704 多在途问答按原题精确定位，歧义拒绝误停。
- **证据（A / automation）**：合成适配器和 SQLite 回放原生提及限流、失败写入、空闲停止和多目标拒绝。 六个 Go 包全量及应用服务聚焦测试通过，含旧指令、引用冲突、跨人、跨区、撤权及不安全重试拒绝。 新增并发普通问答及旧指针回归。
- **证据（I / isolated）**：磁盘 SQLite、模拟 Redis、独立进程回放正常、并行与双进程控制。按原题停止第一项不影响第二项。尚未登记的跨实例排队项不能远程控制。客户端另验。

### T0581 · 修复暂不发送时未保存

- **优先级 / 目标 / 层级**：`P0` · `G11,G12` · `I`（前置：`T0542`）
- **PR / 主线提交**：PR #705 · `8a526b2cd618ffd1d30bd126596f67d3abe9f8de`
- **证据（S / source）**：#699 分离暂存和投递，#705 区分已暂存、处理中、临期和到期。
- **证据（A / automation）**：SQLite 与合成采集器覆盖三件摘要、零发送、无绑定、撤权、存储失败、超限及期限。 仓储验证原件摘要、状态投影和保护期。
- **证据（I / isolated）**：独立 Docker 沙箱生成三份合成文件，保存后停机读取及恢复校验一致，跨租户、会话和 Web 绑定拒绝。另用模拟采集与 SQLite 核对零投递、超限拒绝、保留与临期提醒，未验真实客户端。

### T0582 · 修复跨轮取件与批量补发

- **优先级 / 目标 / 层级**：`P0` · `G6,G12` · `I`（前置：`T0580,T0581`）
- **PR / 主线提交**：PR #708 · `f0c6cb90b13bc43c5be691bf3b24c19998e664e1`
- **证据（S / source）**：#701 原题整批取回，#702 的 /files 与 /send 共用原题索引。#705 分件持久化补发结果，保留原始回执，未决期间拒绝并发提交。#708 唯一明确的未发批次可直接用自然语言取回。
- **证据（A / automation）**：SQLite 合成渠道测试覆盖同名不同内容、整批明确请求、损坏、撤权、歧义及回执不明。 覆盖未知回执二次尝试、部分失败及预占冲突。
- **证据（I / isolated）**：多进程使用磁盘 SQLite 与三份合成文件，重启后分别验证原题引用和“文件发我？”取回同批三件，逐字节一致，无生成工具。部分失败只补失败件，未知、篡改、异人、错区、撤权、过期或多批歧义未静默发送。模拟传输不代替 T0583。

### T0583 · 原渠道复测与客户端收件

- **优先级 / 目标 / 层级**：`P0` · `G6,G12` · `R`（前置：`T0570,T0579,T0582`）
- **PR / 主线提交**：PR #746 · `567e01a333c3a7f552e3bbb62f473c6990d9ade9`
- **结论**：按真实渠道分场景验收。三件原件取回和同会话换题分开核实。控制测试通过模型前等待点制造重叠。后续卡片与暂存语义修复另验新样本。
- **证据（S / source）**：消息同步经原生适配器、会话和主引擎处理。暂存和投递分开计数，按原始消息控制并发停止。
- **证据（A / automation）**：TestOutputStagedIsNotPendingDelivery、TestFileDeliverySaveOnly、原件重发、进度卡与回执异常用例通过。
- **证据（I / isolated）**：独立候选使用真实模型、独立 SQLite、禁网且无宿主挂载的 Docker 沙箱。临时接入桥仅接受本轮测试输入。
- **证据（R / real）**：专用私聊分轮核对。三件暂存原件无外发，沙箱停止后列出并取回，Chrome 下载三件与原件长度和摘要一致。另一次同会话先讨论折纸再换题，三个新文件均未发送。并行两题时按号查询，无引用停止未执行，引用后仅甲取消，乙完成。暂存措辞与卡片修复后另测一件，清单与卡片一致。

### T0584 · 报告投递与准入止血

- **优先级 / 目标 / 层级**：`P0` · `G20,G12,G19` · `I`（前置：`-`）
- **PR / 主线提交**：PR #769 · `dac2f71504b2fbea87be9314800dcb87c4602430`
- **证据（S / source）**：核对投递抢占、失活对账、标题转义、轮询与解析边界。复核后增加失活目标恢复和合并单元格展开预算。
- **证据（A / automation）**：PR #769 检查通过，运行记录 50720514045、50720513978、50720513914、50720513957。报告投递、准入、DocReader 与前端回归通过。
- **证据（I / isolated）**：回环 gRPC 用合成文件测试读取与流式返回，HTTP 准入测试模拟 Docker，验证过期回收与非法长度。未做真实渠道投递。

### T0585 · PG 向量与数据同步修复

- **优先级 / 目标 / 层级**：`P0` · `G20,G6,G17,G19` · `I`（前置：`-`）
- **PR / 主线提交**：PR #770 · `34854de092ff3eb8c8a66ea736f3401628bd21e8`
- **证据（S / source）**：复核来源和知识库范围、FAQ 图片与索引、同步游标、撤回登记和双库迁移。
- **证据（A / automation）**：PR #770 检查通过，运行记录 50722879654、50722879692、50722879914。检索、连接器、FAQ、同步重试、双库迁移及范围隔离回归通过。
- **证据（I / isolated）**：新建仅回环 PostgreSQL 17 与内存 SQLite，使用已有同步表结构验证部分唯一索引。历史冲突拒绝建索引，正常升级后两个独立 PostgreSQL 事务并发启动同一来源，仅一个获准，任务结束可再启动，撤销索引保留行。未使用生产数据。

### T0586 · 聊天与编辑器状态止血

- **优先级 / 目标 / 层级**：`P0` · `G20,G13` · `A`（前置：`-`）
- **PR / 主线提交**：PR #768 · `2d901336f10344242615d0f1d6855a993a4a7d06`
- **证据（S / source）**：核对会话默认值、代际保护、失败重载与回退、资源错误恢复和六语提示。
- **证据（A / automation）**：PR #768 检查通过，运行记录 50722531155、50722531143、50722531156。会话状态、流式回调、缓存和回退回归通过。Windows 全套有既有 PPTX 路径断言差异，保留原测试，按 Linux 前端作业核验。
- **证据（I / isolated）**：在隔离 Chromium 页面用真实 Pinia 设置仓库回放历史会话、切换共享智能体、知识库和技能，恢复并重新加载后原默认知识库与来源租户保持不变。

### T0587 · 前端流式与轮询性能

- **优先级 / 目标 / 层级**：`P1` · `G20,G6,G13` · `A`（前置：`T0586`）
- **PR / 主线提交**：PR #772 · `5ee967a8a8a46ee155783ca8b78d909e2a137f8a`
- **证据（S / source）**：核对增量渲染、普通段落分段、复杂语法完整解析、事件索引、IM 预览及本机停止通知。
- **证据（A / automation）**：PR #772 检查通过，运行记录 50727821904、50727821870、50727821885。内存停止通知、重复预览与失败重试、时间线和六语回归。Windows PPTX 路径断言差异按 Linux CI 核验。
- **证据（I / isolated）**：同机 Chromium 模拟 40 个历史事件和增长的 Markdown，预热 10 帧、采样 100 帧，末段显示完整。更新耗时 P95 从 5.5 降到 1.0 毫秒，末段等待从约 11.62 降到 0.46 秒。帧间隔 P95 约 19 毫秒，不承诺稳定 60fps。

### T0588 · 协作状态拆冷热与缓存

- **优先级 / 目标 / 层级**：`P1` · `G20,G6,G9` · `I`（前置：`T0413`）
- **PR / 主线提交**：PR #775 · `f269ff0510f26d3967741fdc3b0b1c2588ec463b`
- **证据（S / source）**：核对旧记录拆分、CAS、持有者、审批范围、热写与冷载荷边界及同根检索缓存隔离。
- **证据（A / automation）**：PR #775 检查通过，运行记录 50728338602、50728338704、50728338548。覆盖重试、取消、撤权、过期、507 条旧记录分页清理、调度不受阻塞和状态推送不重读冷载荷。
- **证据（I / isolated）**：临时 PostgreSQL 17 及内存 SQLite 运行 181 与 97，验证历史键回填、拆分写入后拒绝撤销、级联删除，两个 PG 事务竞争一次 CAS 成功。临时纯 Go SQLite 驱动的触发器限制热写不得改写冷载荷。

### T0589 · IM 沙箱重校验去重

- **优先级 / 目标 / 层级**：`P1` · `G20,G11` · `I`（前置：`T0413`）
- **PR / 主线提交**：PR #773 · `9bb77e84567bb71100b73a178bb51cc8665ac678`
- **证据（S / source）**：核对单次读取复用、好友校验、明确拒绝立即终止和临时错误重试上限。
- **证据（A / automation）**：PR #773 检查通过，运行记录 50727486828、50727486832。覆盖成员、配置、好友检查，阻塞正文的拒绝响应、取消、超时与恢复。
- **证据（I / isolated）**：本机回环模拟八组故障与恢复。SQLite 500 个合成子区，撤销父级绑定后符合条件的记录由 251 条变为 2 条，不包含跨租户或删除记录。未操作真实群和容器。

### T0590 · 检索运营与模型提效

- **优先级 / 目标 / 层级**：`P1` · `G20,G19,G17` · `I`（前置：`T0585`）
- **PR / 主线提交**：PR #776 · `f0fe91f7aad8f92c810a0a9e5f92ce16db688183`
- **证据（S / source）**：核对检索草稿隔离、队列快照、质量任务轮转、运营与转询分页和 Ollama 取消。
- **证据（A / automation）**：PR #776 检查通过，运行记录 50728572609、50728572545、50728572610。Ollama 并发可用性、取消与图片故障，Wiki 和 Redis 查询、运营分页与失活对账回归。前端 Windows PPTX 路径差异按 Linux CI 核验。
- **证据（I / isolated）**：回环 HTTP 验证 Ollama 取消、探活时序和模型拉取。临时 SQLite 以 201 个租户、1005 条问题和 102 条报告核对轮转与分页，覆盖未确认投递警告和草稿不可读。

### T0591 · 多智能体收敛与控制

- **优先级 / 目标 / 层级**：`P1` · `G20,G6,G9` · `I`（前置：`T0588,T0416`）
- **PR / 主线提交**：PR #781 · `aa9ea9b3fada8d411fa5620eb4729e3092b8cadc`
- **证据（S / source）**：核对根预算和租约、按版本取消、目标保留与禁文件、固定团队权限交集、动态选人及接管。
- **证据（A / automation）**：PR #781 检查通过，运行记录 50741997549、50741997468、50741997455。覆盖摘要与主模型共享扣额、过期不可复活、失去执行者的等待组、终态脱敏与续播、负责人记录和多节点环。六语与构建通过，Windows 已有 PPTX 路径差异由 Linux CI 复核。
- **证据（I / isolated）**：在临时纯 Go SQLite 驱动和非目标依赖替身下验证第 17 位专家实际派发、撤权、重接和版本冲突。Chromium 390 像素宽模拟控制请求，确认整组取消、目标修订、仅文字后清除已有附件并保留正文。

### T0592 · 编辑器与运营前端收敛

- **优先级 / 目标 / 层级**：`P1` · `G20,G13,G14` · `A`（前置：`T0586,T0416`）
- **PR / 主线提交**：PR #780 · `1d535d81360194811b2a066afb77fe0aed9f0ffb`
- **证据（S / source）**：检查编辑访问代际、只读、保存副本、模板与资源交集、运营请求和分享权限。
- **证据（A / automation）**：PR #780 检查通过，运行记录 50738957291、50738957290、50738957308。覆盖第三方授权弹窗阻断、并发编辑重载、延迟技能详情、切换租户后不再自动启动扫描、取证后切库保留证据。六语、构建和类型检查，Windows 已有 PPTX 路径差异由 Linux CI 复核。
- **证据（I / isolated）**：Chromium 隔离挂载成员配置组件和真实设置仓库，模拟上级、专家及成员限制。只显示交集，选择收窄后提示不可用，撤销专家后清除旧标签。

### T0593 · 归属隔离与撤权

- **优先级 / 目标 / 层级**：`P0` · `G21,G11` · `I`（前置：`T0418,T0419`）
- **PR / 主线提交**：PR #827 · `abeab70c87c8a6febe8cfb261ef15411d4050cc4`
- **证据（S / source）**：按当前会话、配置和身份裁决项目访问，借用机器不转移项目归属。拒绝历史与派生版本绕过来源撤权、技能替换和通用资源链接直读。
- **证据（A / automation）**：PR #827 候选 2e75a91b6133e40cd5da6cf2649b5be6ad79eb8d，8 项通过，含 App 51050957709 及 scope isolation 51050957502，覆盖真实长度 IM 代际、低角色、跨配置、撤权及保留路径。
- **证据（I / isolated）**：临时 SQLite 与模拟会话 TestWorkspaceAccessLiveIdentity、TestWorkspaceAccessOriginalRevocation、TestReservedWorkspacePaths、TestWorkspaceIdentityAdmission 全部通过。限访问基础层，未启用自动装载与保存。T0596 入场阻断：须解决并复验无关开放库变更导致会话映射重建时的项目连续性，不复用失效历史。真实环境未验。

### T0594 · 跨轮装载与原子提交

- **优先级 / 目标 / 层级**：`P0` · `G21,G11,G12` · `I`（前置：`T0593`）
- **PR / 主线提交**：PR #836 · `26dd8faf66212b8716420d80f5ea46e62751eb6a`
- **证据（S / source）**：在现有项目清单、文件与资源服务上实现按需恢复、稳定工作副本、配额预留、持有者与基版/期望修订校验、多文件原子提交和失败对账。对象先按恢复键登记再独占写入，提交与清理受租约、执行代次和实时停止屏障约束，失败、过期与失租不产生迟到覆盖。
- **证据（A / automation）**：PR #836 候选 26dd8faf66212b8716420d80f5ea46e62751eb6a，13 项检查通过，包括 App 51066055092、Go Lint 51066055543、Octo scope isolation 51066054982、Sandbox isolation 51066055828。PostgreSQL 188/SQLite 104 成对迁移通过重复升级、非法约束、既有数据保留和隔离事务回滚；混合版本写入与恢复前提已写入 runbook。
- **证据（I / isolated）**：Sandbox isolation 51066055828 真实执行 TestWorkspaceTurnIncrementalCost、RestoreAndReconcile、FencesAndCleanup、QuotaAndStaleWriter、SharedStorage、DetachedMaintenance 六项且无 skip，使用真实本地文件驱动与 SQLite 验证恢复、重放、配额竞态、共享存储、卷标替换、脱离会话清理和冻结样本成本报告。限服务层；真实 Web/IM 装载、真实生产挂载、断电级持久性和外部对象存储未验，归 T0595/T0596 或另行授权。

### T0598 · 系统沙箱配置与权限预览

- **优先级 / 目标 / 层级**：`P0` · `G21,G13,G14` · `I`（前置：`T0418`）
- **PR / 主线提交**：PR #807 · `66232083f87fc74761d150a7256a8c5c9ddd9613`
- **证据（S / source）**：W01、W11、W14 仅管理端。管理员预览绑定租户、操作者、配置、修订与脚本状态，保留旧客户端。独立复核 68bdab6994f5f2973a5824cabe2e8de3866f89b3。
- **证据（A / automation）**：本地 verify 11/11、术语与配置 30 项、Frontend 51027768013 和 App 51027768109 通过。
- **证据（I / isolated）**：Chromium 模拟身份和请求的真实管理组件 12 项，包括跨标签、只读、401/403/409 和回执丢失。报告 SHA-256 41c49bd5f4cc3ae3a9e745b0a70122bef0f7882262ac0c2ff11da555d298f70d。未启用实际项目存取或真实渠道。

## 阶段 6 AI、文档与发布工程（12 项）

### T0601 · 上下文与规则

- **优先级 / 目标 / 层级**：`P1` · `G5,G7,G8` · `A`（前置：`T0104,T0003`）
- **PR / 主线提交**：PR #599 · `4eb5ffb0667512d1bba5b736f2ead93f2dda4224`
- **证据（S / source）**：接手诊断指向模块规范、影响、未验项，远端状态显式联网查询。
- **证据（A / automation）**：工程入口及 AI 工具测试通过，覆盖失败 CI、过期、重复上下文、未提交改动及已合并 PR。

### T0602 · 七个技能和迁移提示词

- **优先级 / 目标 / 层级**：`P1` · `G4,G7` · `A`（前置：`T0601,T0210`）
- **PR / 主线提交**：PR #611 · `6dba4728ffbabb923103d09ef6b50635da6a9478`
- **证据（S / source）**：七个专属技能及移植提示词同步模块边界、独立复核和权限规则。
- **证据（A / automation）**：两项静态检查与八项离线移植测试通过，覆盖并行冲突处理。

### T0603 · 日志和 PR 模板

- **优先级 / 目标 / 层级**：`P1` · `G5,G8` · `A`（前置：`T0104`）
- **PR / 主线提交**：PR #602 · `2d0f92e54c74a04bc784885ef08966a3011a1e2e`
- **证据（S / source）**：PR 模板要求同功能归并，提交前基线检查已发布内容。
- **证据（A / automation）**：33 项文档测试通过，含重复主题、历史误写、正常发布和浅检出。

### T0604 · 文档单源与一致性

- **优先级 / 目标 / 层级**：`P1` · `G2,G5,G8` · `A`（前置：`T0309`）
- **PR / 主线提交**：PR #605 · `1cf2556cd24fef2a4c9518df0a1c23ff8f2e3f88`
- **证据（S / source）**：维护指南与内置帮助共用 docs/guides，保留截图、示例及旧链接映射。
- **证据（A / automation）**：文档与模块退出检查、内嵌文档索引回归通过。

### T0605 · 分层 CI

- **优先级 / 目标 / 层级**：`P1` · `G5` · `A`（前置：`T0107,T0003`）
- **PR / 主线提交**：PR #615 · `9defc1484d3d05b3cc6f423e4acaee4cae678e5c`
- **证据（S / source）**：按运行时路径划分普通 PR 与主线检查，保留共享代码及迁移检查、周期隔离回放。
- **证据（A / automation）**：8 项路径测试通过，核对 21 个工作流及发布条件。未触发发布。

### T0606 · 分支与工作区清理

- **优先级 / 目标 / 层级**：`P1` · `G5,G7` · `A`（前置：`T0104`）
- **PR / 主线提交**：PR #602 · `2d0f92e54c74a04bc784885ef08966a3011a1e2e`
- **证据（S / source）**：按预览摘要或完整提交复核。默认不删工作树，单独处理须明确指定空闲状态。
- **证据（A / automation）**：17 项临时 Git 测试通过，覆盖未合、锁定、分支漂移、隐藏状态和本地资料。

### T0607 · 镜像与配置

- **优先级 / 目标 / 层级**：`P1` · `G5,G8` · `I`（前置：`T0605`）
- **PR / 主线提交**：PR #654 · `89529e43bc8e1d5a0abf6a7ee17a331a0beac144`
- **证据（S / source）**：核对三镜像构建输入、Git 模式、缓存与运行身份。
- **证据（A / automation）**：构建配方 10 项，三个镜像 CI 通过。
- **证据（I / isolated）**：隔离 CI 分别构建应用、前端与解析器并检查运行身份、静态资源与样本。

### T0608 · 发布与回切演练

- **优先级 / 目标 / 层级**：`P1` · `G5,G8` · `I`（前置：`T0607,T0206`）
- **PR / 主线提交**：PR #654 · `89529e43bc8e1d5a0abf6a7ee17a331a0beac144`
- **证据（S / source）**：核对预检、排空、迁移、故障回切与清理流程。
- **证据（A / automation）**：部署脚本 17 项及恢复演练 CI 通过。
- **证据（I / isolated）**：独立 PostgreSQL 17 备份恢复与迁移重试、脏状态拒绝、重复执行和读写切换演练。仅清理模拟清单，无真实生产切换。

### T0609 · 部署标准化

- **优先级 / 目标 / 层级**：`P1` · `G5,G8` · `I`（前置：`T0608`）
- **PR / 主线提交**：PR #654 · `89529e43bc8e1d5a0abf6a7ee17a331a0beac144`
- **证据（S / source）**：核对 Compose 分环境配置、旧配置和挂载识别。
- **证据（A / automation）**：六份配置快照和 Compose 检查通过。
- **证据（I / isolated）**：隔离 CI Compose 冒烟和恢复演练通过，未改真实卷。

### T0610 · 部署脚本 CLI 与 CI 加固

- **优先级 / 目标 / 层级**：`P2` · `G20,G5,G8` · `A`（前置：`-`）
- **PR / 主线提交**：PR #784 · `af62c0e45bdd758a076b9d3e8355b3d8f715f150`
- **证据（S / source）**：核对凭据存储与登录中断保护、IM 映射归属、访客游标、部署脚本、Action 固定版本。独立复核后补跨后端拒用、模式切换、空线程反向隔离。
- **证据（A / automation）**：PR #784 检查通过，运行记录 50749859768、50749859705、50749859793、50749859914。验证 CLI、SDK、IM、Embed、部署和工作流，保留三个命令入口与写操作确认。真实服务 rag full loop 需专用标签，未触发。Windows PPTX 路径差异已单列，前端按 Linux CI 核实。
- **证据（I / isolated）**：假凭据回放令牌对提交、旧槽清理和配置保存失败，阻止错配与导出并可重新登录或退出。CLI 三入口对模拟服务核对拒写与确认重试，回环 HTTP 复测访客游标、令牌轮换、跨租户与边界插删。模拟 Redis 验证旧持有者不能释放新锁。假 Docker 验证空清单和排序，旧 Bash 仅用兼容模式。

### T0611 · 治理文档与契约同步

- **优先级 / 目标 / 层级**：`P2` · `G20,G13,G14` · `A`（前置：`T0591,T0592`）
- **PR / 主线提交**：PR #783 · `fc35239b1dd10a52def2139648caa3a5c41611dc`
- **证据（S / source）**：核对四份产品文档、未发布说明、实际授权与接口契约。
- **证据（A / automation）**：PR #783 检查通过，运行记录 50747973871、50747974003、50747973909。Swagger 生成、运行时注册与 JSON/YAML 一致，包含协作冲突与认证限流嵌套错误、直接返回的嵌入错误。六语、身份检查和样式检查通过。
- **证据（I / isolated）**：合成替换测试确认身份漂移被拒绝。未调用真实接口。

### T0613 · 智能体设置

- **优先级 / 目标 / 层级**：`P0` · `G22` · `I`（前置：`T0421,T0423`）
- **PR / 主线提交**：PR #861 · `390f9fb180c6c28679ff1ef92e41f3aa72087476`
- **证据（S / source）**：A01/A02：智能体、Octo IM 渠道与运行时共用 types.ResolveCollaborationPolicy，按系统默认、部署/组织上限、渠道、智能体和本轮层逐字段取更严格正值，显式 0 表示不限，返回生效值、来源、覆盖项、requires_review、differences 与主子继承/权限求交标记。v1.4 新策略默认不限累计模型调用、Token、费用和内部成员执行时长；未配置渠道使用新默认，旧配置缺失版本或时限继续按旧版 600 秒解释，旧 Web 并发 3/600 在物化与确认时保留，不静默放宽。旧客户端省略额度字段保留原值，只有 v1.4 显式提交字段才可清零；task_budget 只归因自身，不误映射为 timeout_seconds 或 legacy_auto。智能体与渠道读取/预览复用同一解析，预览不写库、不调用模型，保存与预览共用字段合并并在锁内按 expected_revision 原子 CAS，冲突返回 409 并保留草稿；保存后回读有效策略核对一致才提示成功，updated_at 以 UTC 微秒精度往返作为 revision。组织限制覆盖并显示来源，子任务继承主策略、共享额度且权限继续求交；无数据库迁移。
- **证据（A / automation）**：PR #861 最终候选 4bb64c0b3e5a6a7128a27d734abf79ead6abc046 的 11 项 CI 全绿：App 的 Format, vet, test, and build（run 51653619338 / job 159665598346）；Frontend 的 Test, type-check, and build（run 51653619359 / job 159665459358）与 Docker multi-stage image（run 51653619359 / job 159665458963）；Go Lint 的 detect lint modules（run 51653619432 / job 159665459459）与 golangci-lint (.)（run 51653619432 / job 159665610279）；Octo IM adapter 的 adapter（run 51653619403 / job 159665585271）；Docs check（run 51653619555 / job 159665459678）；Octo identity guard（run 51653619415 / job 159665458634）；Octo scope isolation 的 scopes（run 51653619358 / job 159665460160）；Sandbox isolation 的 corpus（run 51653619321 / job 159665590505）与 isolation（run 51653619321 / job 159665590092）。独立复审 P0/P1/P2=0。覆盖 A01/A02 旧 Web 3/600 与未配置渠道默认语义、统一解析/来源/差异、主子继承、保存保留额度、智能体/渠道锁内原子 CAS 409、预览=保存合并、组织限制覆盖、task_budget 归因、回读核对成功提示、PostgreSQL 微秒 revision 精度及六语界面测试。
- **证据（I / isolated）**：Linux CI 的 App、Frontend、Octo IM adapter 与相关守卫以临时 SQLite、合成 PostgreSQL 测试库、HTTP 测试桩与前端组件测试回放：TestEffectiveCollaborationPolicyDefaultsAndLegacy、TestEffectiveCollaborationPolicyTakeStrictestAndPreserveSources、TestEffectiveCollaborationWebDeploymentCapAndCurrencyConflict、TestEffectiveCollaborationDeadlineIsDisplayOnly、TestPolicyIssueSourceIsBoundedToResolverOrigins、TestAgentCollaborationPolicySQLiteSaveReadback、TestAgentUpdateExpectedRevisionSQLiteCAS、TestAgentUpdateConcurrentSameRevisionOnlyOneWins、TestCustomAgentRepositoryUpdateAgentCAS、TestCustomAgentRepositoryUpdateAgentConcurrentCAS、TestCustomAgentCASPostgresUTCMicrosecondRoundTrip、TestCollaborationEffectivePolicyHTTP、TestCollaborationAgentSettingsHTTP、TestCollaborationAgentUpdateMapsRepositoryConflict、TestCollaborationAgentPreviewMatchesSaveMergeFieldByField、TestCollaborationChannelPreviewMatchesSaveReadback、TestLegacyWebAgentConcurrencyConfirmPreservesThree、TestOctoTeamChannelEditorRoundTrip、TestNonOctoChannelUpdateCAS、TestNonOctoIMChannelUpdateUsesRevisionCAS。前端 EffectivePolicySummary.test.ts、collaborationPolicy.test.ts、octoChannelTeam.test.ts、AgentTeamSettings.test.ts 与六语键检查覆盖来源/覆盖/差异、0=不限、预览与回读、409 与成功提示顺序。未做真实浏览器、真实 Octo IM 渠道或生产环境验证，不表示 T0596 已完成；真实浏览器与真实渠道为未验边界。

## 阶段 7 综合验证与收尾（6 项）

### T0701 · 产品边界审查

- **优先级 / 目标 / 层级**：`P2` · `G1,G2` · `A`（前置：`T0303,T0304,T0305,T0307,T0313,T0604`）
- **PR / 主线提交**：PR #653 · `ef4b22c720705b59bfa7387725342281c748d29a`
- **证据（S / source）**：按模块清单复查退出目录、工作流、例外、兼容命令及内置帮助。
- **证据（A / automation）**：退出目录命中为零，身份守卫、CLI 身份及产品文档测试通过。

### T0702 · 上游综合回放

- **优先级 / 目标 / 层级**：`P2` · `G3,G4,G14` · `I`（前置：`T0410,T0210,T0211,T0701`）
- **PR / 主线提交**：PR #653 · `ef4b22c720705b59bfa7387725342281c748d29a`
- **证据（S / source）**：混合迁移保留核心功能与修复，单独过滤品牌与退出模块。
- **证据（A / automation）**：历史混合回放与迁移脚本通过。
- **证据（I / isolated）**：合成四项三适配一排除，重复规划无新增。历史 ee0b7e62 至 c69c9900 双跑一致，五项需复核一项部分采用，未改正式迁移账本。

### T0703 · 端到端回归

- **优先级 / 目标 / 层级**：`P2` · `G6,G9,G10,G11,G12,G17,G18,G19` · `I`（前置：`T0506,T0512,T0518,T0520,T0549,T0555,T0560`）
- **PR / 主线提交**：PR #669 · `e4b84337dfdfd88e09b3d568a883fe210f635228`
- **证据（S / source）**：核对主线（T0560）、扩展（技能 T0535/T0537、产物 T0539/T0541/T0542、渠道 T0547/T0549、专家与团队 T0551-T0555）、知识同步/撤权及跨模块故障回放覆盖范围与未覆盖的真实环境边界（全部单列于 T0509/T0511/T0521/T0543/T0556/T0559/T0707）。
- **证据（A / automation）**：origin/main（e4b84337dfdfd88e09b3d568a883fe210f635228）主线推流 CI 全通过：App（run 49451647598，含 Go CGO + -race + PG + SQLite + CLI/MCP + Server separation + Lite smoke + Enterprise replay）、Go Lint Cache（run 49451647723）、Docs check（run 49451647619）、Octo identity guard（run 49451647691），以及无前端改动的 fbf85789d6c38483486354a4cda5c48e0f2f9318 Frontend（run 49361678724，含 Playwright 浏览器回归）。
- **证据（I / isolated）**：复用并复核隔离环境全链路证据：PG 178 / SQLite 94 迁移一致、PR #668/#669 的 Octo IM adapter / Octo scope isolation / Docker multi-stage image（run 49359335348）、PR #654 三镜像恢复演练（runs 49297988619/49297988913）及跨模块取消、撤权、原件重发与零越权回放均通过；真实环境验证统一留 T0707。

### T0704 · 新环境接手

- **优先级 / 目标 / 层级**：`P1` · `G5,G7` · `I`（前置：`T0602,T0603,T0606,T0609`）
- **PR / 主线提交**：PR #654 · `89529e43bc8e1d5a0abf6a7ee17a331a0beac144`
- **证据（S / source）**：独立导出合并提交，核对演练路径、镜像与恢复点及卷归属，隔离索引内模拟新增回归并交接。
- **证据（A / automation）**：独立副本部署测试 18 项、自检 10 项通过。逐项核对 #654 的 11 项检查。
- **证据（I / isolated）**：CI 49297988619 演练 171 到 172 和回切后保留新写入，49297988913 验证三镜像。CI 测试树与合入树七个演练文件一致，未对合入树重新构建。复用本机工具链。

### T0705 · 量化对照与独立复审

- **优先级 / 目标 / 层级**：`P2` · `G3,G5,G8` · `A`（前置：`T0702,T0703,T0704`）
- **PR / 主线提交**：PR #669 · `e4b84337dfdfd88e09b3d568a883fe210f635228`
- **证据（S / source）**：单代理独立复查 PR #653-#669（均经 merge commit 合入 origin/main，单列为执行者独立自审而非第三方人工签核）：核对迁移链 PG 170->178 / SQLite 84->94 与 docs/ops/runbook.md 及 schema 单测同步（均为增量表，不改写历史知识库/对话/文件/IM 绑定/沙箱）、CLI weknora/octo 兼容入口与 exit-10 确认门禁、撤权/停用失败关闭及 T0704 恢复点回退路径。
- **证据（A / automation）**：按 PRD 第十四节汇总自动化量化结果：check_docs.py 119 篇文档 0 问题且 CHANGELOG 重复章节为 0；check_octo_identity.py 通过且已退出模块识别 100%（T0702 混合上游区间双跑一致）；octoConsolidation.test.ts 验证重复页面请求从 2 次降至 1 次；TestExpertTeamBenchmarkAndSecurityMatrix 同集对照基线/技能/专家团队输出引用、Token、费用与失败样本且越权/错投/重投均为 0；历史数据损失与权限回归均为 0；PRD 第十四节全部计时、资源与容量对比按既定方案明确留待 T0709。

### T0710 · 全栈治理综合回归

- **优先级 / 目标 / 层级**：`P2` · `G20,G6,G8,G9,G13` · `I`（前置：`T0415,T0416,T0584,T0585,T0586,T0587,T0588,T0589,T0590,T0591,T0592,T0610,T0611`）
- **PR / 主线提交**：PR #786 · `427c2f85a59a38c09a7f2bd1bee400408be3c7fc`
- **证据（S / source）**：独立复审核对前 15 项合并、原五项未完记录、授权与失败恢复、双库脚本和综合测试日志。新增真实流式插件到 IM 消费端的关流测试与浏览器完整性测试。
- **证据（A / automation）**：PR #786 检查通过，运行记录 50753944047、50753943947、50753943928。CLI 35 包、SDK、Swagger、三类连接器和六语构建通过。DocReader 本机 64 通过，12 项受系统、转换器和样本限制跳过。Windows 前端 3636 通过、6 跳过、1 个既有 PPTX 路径断言失败，按 Linux CI 复核。
- **证据（I / isolated）**：临时 PostgreSQL 17 与 SQLite 复测同步争用和协作 CAS。临时纯 Go SQLite、非目标依赖替身下 6 包 60 项通过，覆盖 Web、IM、Embed、MCP、API、协作预算与接管、FAQ 和同步。浏览器套件 11 项通过（6 项 Chromium、5 项源码或 VM），另 4 组模拟页面回放。同脚本更新 P95 5.5 降至 0.5 毫秒，末段 11.62 降至 0.46 秒，帧间隔 P95 为 18.6 毫秒，正式容量待 T0709。

## v1.x / v1.4.0 专题设计归档索引（11 份已退役专题）

Wave 1 单一事实源（SSOT）治理期间，将原 `docs/roadmap/octo-rag/` 下 11 份阶段性专题设计稿归档摘要于此并移除原文件，现行产品架构与路线目标分别以 `docs/product/architecture/`、`docs/roadmap/octo-rag/PRD.md` 与 `docs/roadmap/octo-rag/PLAN.md` 为准：

| 原文件（已移除） | 专题范围与核心设计要点 | 对应目标 / 用例 / 去向 |
|---|---|---|
| `agent-research.md` | 六个开源/参考项目的智能体协作调研（Multica、Orca、T3 Code 等），明确“员工单入口 Lead 调度、A2A 与 MCP 分工、不照搬多端独立路由”的设计取舍 | 协作定位并入 `PRD.md` 与 `docs/product/architecture/collaboration-and-relay.md` |
| `audit-remediation.md` | 2026-12-19 基于主线 `2b9a1aea6`（v1.2.1）的六域只读静态审计基线、并行批次边界与 16 项全栈治理任务（`T0413`–`T0416`、`T0584`–`T0592`、`T0610`–`T0611`、`T0710`） | `G20` 任务已全部合入并归档于上文 `T0710` |
| `continuous-collaboration.md` | `G22` 多智能体持续执行、独立逐任务计时、主子自动压缩、断线接管、进度卡控制与可靠交付基线 | 决策 `D01`–`D05`、`D11`–`D12`、`C01`–`C15`；现行规则见 `docs/product/architecture/collaboration-and-relay.md` 与 `PRD.md` |
| `experience-and-consolidation.md` | `G13`、`G14` 全站交互与重复功能治理，包括 Wiki 单进度视图、渠道按业务分组、实际生效权限解释、任务中心与 `T0013` 基线 | 已落地基线并入 `docs/product/knowledge-ops.md`、`docs/product/configuration.md` |
| `experts-and-access.md` | `G9`、`G15` 企业专家、固定团队、集团个人助手 MCP/员工检索接入、三项授权判断与 `A01`–`A12` / `B01`–`B10` 协作执行规则 | 权限与委派契约并入 `docs/product/architecture/collaboration-and-relay.md`、`docs/product/architecture/agent-and-tools.md` |
| `knowledge-originals.md` | `G24` 企业内部开放库原件直接访问、引用素材、生成编辑副本与定向内发规则，及 `U01`–`U10` 业务场景与 `K01`–`K16` 专项验收 | 决策 `D06`–`D07`、`U01`–`U10` 摘要保留于 `PRD.md` / `PLAN.md` |
| `knowledge-relay.md` | 产品知识转询（Knowledge Relay）协议核对、候选发现、自然委派、子区建区/收答游标、原文保留、来源署名与 `T0009` 基线 | 转询协议与当前实现并入 `docs/product/architecture/collaboration-and-relay.md` 与 `internal/im/octo/README.md` |
| `maintenance-baseline.md` | fork 维护基线清点（模块边界 `T0001`、上游差异基线 `T0002`、工程基线 `T0003`、重复能力 `T0005`、退出风险 `T0006`、仓库更名 `T0011` 与 `T0014`） | 模块清单移至 `config/octo_modules.json` 与 `docs/workflow/upstream.md` |
| `persistent-workspace.md` | `G21` 持久化会话工作区设计，规范跨轮编辑项目版本、Web Git 检查点与 IM 受控输出/项目区隔离及 `W01`–`W17` 验收矩阵 | 决策 `D09`–`D10`；IM 沙箱原语见 `docs/product/architecture/im-and-sandbox.md` 与 `docs/product/im-sandbox.md` |
| `skills-and-delivery.md` | `G10`–`G12` 技能中心逐智能体授权、托管沙箱执行与“先保存后发送 / 原件重发”成果交接契约 | 原件与投递实现见 `internal/im/octo/CAPABILITIES.md` 与 `docs/product/im-sandbox.md` |
| `unified-skills.md` | `G23` 统一技能与执行环境设计，包括 `T0436` 能力盘点、纯指令与脚本分离、共享环境兼容与 `E01`–`E16` 隔离验收 | 决策 `D08`；当前边界见 `docs/product/architecture/im-and-sandbox.md` 与 `docs/product/configuration.md` |
