# Changelog

业问 Octo 的版本记录，版本号遵循[语义化版本规范](https://semver.org/lang/zh-CN/)。运行中的版本见[发布记录](docs/ops/releases.md)，待核实的业务场景见[验收台账](docs/ops/acceptance.md)。

[未发布](#未发布) · [1.0.1](#101---2026-12-12) · [1.0.0](#100---2026-12-05)

## [未发布]

以下改动已合入主线，尚未随版本发布。

### 新增

- **默认配置**　工作区可为对话、轻量生成、向量化、重排、视觉和语音识别分别选模型。升级需执行 PostgreSQL 167 或 SQLite 83。
- **消息索引**　工作区管理员可以清空所有成员的历史消息索引，再更换向量模型。原始会话和消息保留，仍可按关键词搜索。
- **DeepSeek Harness**　可从仓库安装本地插件 `@90le/dsh-octo`，默认提供四个 `octo_` 知识工具。旧环境和手写配置仍可使用原前缀。

### 改进

- **网页与嵌入**　登录、六种语言的帮助和命令示例统一为业问 Octo。新宿主使用 `octo-widget.js`，原有地址仍可用。帮助链接支持子路径部署。
- **独立 MCP 服务**　新旧命令共用同一套工具，服务名统一为 `octo-mcp-server`。按名称匹配的宿主需同步调整。
- **智能体协作**　同一实例收到结果或停止请求后立即唤醒等待中的任务，跨实例继续轮询。修复旧回执误关新审批、待核实任务误恢复的问题。
- **CSV 解析**　按行计算并转换表格，大幅减少列数不齐时的重复写入。转换结果仍受 64 MiB 限制，取消任务后可及时停止。
- **技能文件**　预览技能和准备沙箱时复用只读 ZIP 索引，避免逐文件重复扫描压缩包。权限和技能版本仍逐次核对。
- **命令行**　主命令改为 `octo`，同名冲突时可用 `octo-rag`。保留旧 `weknora` 命令和配置，避免不同部署混用连接参数或项目绑定。

### 修复

- **快速问答**　命中文档后也会保存模型返回的用量。重复结束或迟到的错误不会改写回答，检索结果按文档去重统计文件数。
- **扫描 PDF**　渲染进程不再反复加载 gRPC 服务和其他解析器。保留并行渲染、每 16 页释放资源、图片质量和来源定位。升级时需重建解析器镜像并使用默认启动命令。[#499](https://github.com/90le/octo-weknora/pull/499)
- **Go 依赖**　将 `swag/yamlutils` 更新到 `v0.27.1`，将 `klauspost/compress` 更新到 `v1.20.2`，修复两项高危依赖告警。[#475](https://github.com/90le/octo-weknora/pull/475) · [#477](https://github.com/90le/octo-weknora/pull/477)
- **文档进度**　修正解析重试、索引写入和后处理失败后的进度显示，回收已删除文档遗留的处理中记录。旧任务不会覆盖后来替换的文件。
- **会话切换**　切换或清空对话后，旧消息和排队追问不再重新出现。断线续播时保留审批状态和原到期时间。
- **群聊工具**　智能体明确取消全部内置工具后，群聊和子区不再恢复默认工具。旧配置未设置工具列表时保持原行为。
- **Lite 审核设置**　切换会话审核模式时拒绝超长请求和多个连续的设置对象，保留原审核状态。

## [1.0.1] - 2026-12-12

[正式发布](https://github.com/90le/octo-weknora/releases/tag/v1.0.1) · [与 1.0.0 对比](https://github.com/90le/octo-weknora/compare/v1.0.0...v1.0.1) · [代码基线 `66fc065c3`](https://github.com/90le/octo-weknora/commit/66fc065c3a085387c51d2cf58feea76750ea2d76)

**升级前必读**　PostgreSQL 从 142 升至 166，SQLite 从 60 升至 82，涉及表结构和数据改写。先建立一致性恢复点，在副本上演练，再按[上线流程](docs/ops/release-procedure.md)操作。应用、前端和解析器需从同一提交重建。若设置了 `SYSTEM_AES_KEY`，请先确认它是有效的 32 字节密钥或对应的十六进制、Base64 编码。无效的非空配置会阻止服务端和桌面端启动。

### 新增

- **助手与审批**　可在侧栏询问当前页面、查阅指南、管理获授权的知识库。工具审批和补充提问可以暂停、恢复。智能体权限可设上限。
- **自动化与语音**　按用户安排定时任务、查看执行记录和站内通知。启用音频上传并配置语音识别后，可按住说话，松开后编辑转写内容。
- **Wiki**　按文档查看生成进度、筛选失败页并重试，中断后从未完成页继续。可关闭自动生成，保留手工编辑。
- **数据源**　新增 Nextcloud。飞书与 Lark 支持目录镜像和嵌入对象，钉钉可保留目录结构，Confluence 可选同步附件。旧飞书与 Lark 来源升级后会执行一次全量同步。
- **文档与图片**　混合 PDF 逐图标记扫描页和原生插图的来源。文档照片可在 OCR 前自动摆正，默认关闭。图片描述与 OCR 可分别设置模型思考开关。
- **模型与工具**　可单独配置分块问题生成模型，新增 Runcrate 模型服务、DeepSeek 搜索和 SearchApi。MCP 工具目录支持刷新，CLI 可按目录列出文档、查看草稿状态和取消解析。

### 改进

- **Octo 扩展**　工作区路由、渠道适配器、会话桥、运营报告、数据源和人工回复可独立接入。权限判断、草稿过滤与 IM 单轮授权仍由服务端执行。
- **沙箱与账号**　支持长任务取消、完成通知和独立会话桌面。会话间不复用登录状态。站点账号登记默认关闭，只保存别名，不保存密码或自动登录。
- **阅读与引用**　Markdown 和 Wiki 支持 Mermaid。PDF 预览本地加载字体和解码器，可从对话回到有权访问的原文。系统信息显示实际连接的解析器版本。

### 修复

- **权限与会话**　共享库审批恢复时重新核对所属工作区和编辑权限。切换嵌入访客、工作区或会话时，旧图片、语音转写和待发送回复会随原会话清理。
- **检索与 Wiki**　修正中文片段匹配、引用 ID 空格、每篇文档的页面上限与整页改写截断。共享库问答按授权范围使用库所属工作区的模型。
- **同步与入库**　修正同步中断恢复、暂停状态被覆盖和目录遗漏。替换文档时保留旧版本直到新内容可用，重解析时隔离上一轮图片任务。
- **文件处理**　改进中文文本和 CSV 解码、旧版 Office 转换、混合 PDF 图片归属与失败提示。拒绝空图片并清理可确认的空图派生记录。
- **渠道与客户端**　修正飞书群误回复、话题投递和引用附件处理。下载中断时保留原文件，CLI 与 MCP 传递长整数时保留精度。

<details>
<summary>上游范围、原始提交与逐项变更</summary>

本版合入早期 72 笔移植、[后端 #333](https://github.com/90le/octo-weknora/pull/333)、[前端 #334](https://github.com/90le/octo-weknora/pull/334) 和后续适配。以 [Tencent/WeKnora #6936](https://github.com/Tencent/WeKnora/pull/6936) 的 `ff44a4e2e` 为截止点，原有 228 笔代码差距已逐项核对。已有等效实现和保留 Octo 策略的项目见[移植记录](docs/workflow/upstream.md#7-进度在哪里查)。

下表链接到发布时保留的[完整明细](https://github.com/90le/octo-weknora/blob/91840aab2d581d1fd688a14063ae6668c94077b3/CHANGELOG.md#101---2026-12-12)。各批次的迁移号和进度描述仅供追溯。

| 主题 | 原始记录 |
|---|---|
| 助手、授权、渠道与界面 | [功能与修复](https://github.com/90le/octo-weknora/blob/91840aab2d581d1fd688a14063ae6668c94077b3/CHANGELOG.md?plain=1#L17-L124) · [IM 与向量索引](https://github.com/90le/octo-weknora/blob/91840aab2d581d1fd688a14063ae6668c94077b3/CHANGELOG.md?plain=1#L353-L385) |
| 同步、文档与图片 | [数据源与解析器](https://github.com/90le/octo-weknora/blob/91840aab2d581d1fd688a14063ae6668c94077b3/CHANGELOG.md?plain=1#L125-L167) · [照片摆正](https://github.com/90le/octo-weknora/blob/91840aab2d581d1fd688a14063ae6668c94077b3/CHANGELOG.md?plain=1#L168-L179) · [替换与同步](https://github.com/90le/octo-weknora/blob/91840aab2d581d1fd688a14063ae6668c94077b3/CHANGELOG.md?plain=1#L181-L210) |
| 知识库、检索与工具 | [Wiki、搜索与 MCP](https://github.com/90le/octo-weknora/blob/91840aab2d581d1fd688a14063ae6668c94077b3/CHANGELOG.md?plain=1#L211-L297) · [请求限制、索引与 FAQ](https://github.com/90le/octo-weknora/blob/91840aab2d581d1fd688a14063ae6668c94077b3/CHANGELOG.md?plain=1#L298-L352) |
| 早期移植 | [数据源、模型、CLI 与 MCP](https://github.com/90le/octo-weknora/blob/91840aab2d581d1fd688a14063ae6668c94077b3/CHANGELOG.md?plain=1#L394-L430) |

</details>

## [1.0.0] - 2026-12-05

[正式发布](https://github.com/90le/octo-weknora/releases/tag/v1.0.0) · [代码基线 `90480dbea`](https://github.com/90le/octo-weknora/commit/90480dbea1ce6b6ac10e685f39759de36e3942aa) · [完整明细](https://github.com/90le/octo-weknora/blob/91840aab2d581d1fd688a14063ae6668c94077b3/CHANGELOG.md#100---2026-12-05)

业问首次使用独立版本号，基于 [Tencent/WeKnora v0.8.3](https://github.com/90le/octo-weknora/compare/3e22822c1d2397be730c458c7539d0eb8c113a24...v1.0.0)。Octo 自有迁移从 PostgreSQL 119、SQLite 37 开始，本版分别到 142 和 60。升级或回滚请使用 Octo 的[构建与部署说明](docs/ops/deploy.md)和[回滚流程](docs/ops/rollback.md)。

### 新增

- **IM 与群管理**　接入业问和企业微信。支持同群多个机器人、目录授权继承、人工回复、定时报告和多目标投递。群聊按原生提及响应，引用附件只供当轮读取。可设置断线重连并查看运行事件。
- **知识运营**　工作台提供问答复核、AI 分诊、问题和工单队列、报告与归档。GitHub 和本地目录可作为知识来源，回答可回查证据。
- **智能体与交付**　支持读取授权知识库资源、识别图片、使用独立沙箱和回传会话产物。解析器可启用令牌认证，构建产物随附许可证和第三方声明。

### 修复

- **同步与检索**　修正目录复制期间误入库、中断后同步不恢复、暂停状态丢失和知识问答未使用重排模型的问题。
- **解析与生成**　扫描 PDF 改为流式传输，完善 Office、EPUB、网页和图片处理。修复 Wiki 整页生成截断、重复输出和知识图谱写入异常。
- **渠道与会话**　修复 IM 最终回复丢失、人工回复署名错误、连接残留和切换账号时旧登录态回写。
