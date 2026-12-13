# 业问 Octo · DeepSeek Harness 插件

[English](./README.md) · 简体中文

[业问 Octo](https://github.com/90le/octo-weknora) 由秒针维护。插件通过 REST 和流式接口，让 [DeepSeek Harness](https://github.com/deepseek-ai/deepseek-harness)（`dsh`）检索已授权的知识库、翻阅原文，或委托业问生成带引用的回答。无需安装 Octo CLI。

## 安装与第一次检索

使用 Node.js 24 和 pnpm 10。在仓库根目录构建并安装本地包。`@90le/dsh-octo` 是本地包名，未发布到 npm。

```sh
npm ci --prefix packages/dsh-weknora
dsh plugin --profile web add ./packages/dsh-weknora
```

直接安装源码目录时，profile 会链接到检出目录。若后续需要移走源码，先在仓库根目录创建 `.scratch/`，再进入 `packages/dsh-weknora` 运行 `npm pack --pack-destination ../../.scratch`，把安装命令的目录参数换成生成的 `.tgz` 文件路径。

从目录切换到压缩包时建议使用新的 profile。在 Windows 上实测，dsh 0.2.2-rc.5 与 pnpm 10.18 在同一 profile 移除目录再添加压缩包后，可能清掉原目录的 `node_modules`。遇到这种情况，在仓库根目录重新执行 `npm ci --prefix packages/dsh-weknora` 即可恢复开发依赖。

将 `OCTO_DSH_API_KEY` 通过运行环境注入。平台级 Key 还需设置 `OCTO_DSH_TENANT_ID`。以下示例把默认查询范围设为两个知识库，请替换为部署对应的地址和 ID。

```sh
export OCTO_DSH_BASE_URL=https://octo.example.com
export OCTO_DSH_KNOWLEDGE_BASE_IDS=kb-product,kb-ops
dsh web
```

在会话里请助手用 `octo_list_knowledge_bases` 列出可见知识库，再用 `octo_search` 查询一段已知原文。确认结果中的文档标题和 `knowledge_id` 对应预期资料。

## 四个工具

| 工具 | 接口 | 结果 |
|---|---|---|
| `octo_list_knowledge_bases` | `GET /knowledge-bases` | 当前凭据可见的知识库名称、ID 和介绍 |
| `octo_search` | `POST /knowledge-search`、`GET /knowledge/search` | 原文片段、得分、分块序号、`knowledge_id`，以及按标题命中的文档 |
| `octo_read_document` | `GET /chunks/:knowledge_id`、`GET /knowledge/:id` | 按页读取有序分块，第一页包含标题和摘要 |
| `octo_ask` | `POST /sessions`、`POST /knowledge-chat/:id` 或 `POST /agent-chat/:id` | 回答、引用、服务端工具和可继续追问的 `session_id` |

检索证据时优先用 `octo_search`，上下文不够再按 `knowledge_id` 读取全文。Code Mode 可直接调用 `await tools.octo_search({ query })`。需要跨文档综合时再用 `octo_ask`，它会在业问服务端调用模型。未指定 `session_id` 时创建新会话，指定后续聊。会话和回答会保存在服务端。

列表、检索与读取需要 `retrieve`，问答还需要 `chat`。插件不提供知识入库、编辑或删除工具。Key 经 `X-API-Key` 发送，平台级 Key 通过 `X-Tenant-ID` 选择工作区。

## 连接、范围和兼容性

| 环境变量 | 配置字段 | 默认值与用途 |
|---|---|---|
| `OCTO_DSH_BASE_URL` | `baseUrl` | `http://localhost:8080/api/v1`，可省略 `/api/v1` |
| `OCTO_DSH_API_KEY` | `apiKey` | 未设置时不发送 Key |
| `OCTO_DSH_TENANT_ID` | `tenantId` | 平台级 Key 对应的工作区 |
| `OCTO_DSH_KNOWLEDGE_BASE_IDS` | `knowledgeBaseIds` | 逗号分隔的默认知识库 ID |
| `OCTO_DSH_AGENT_ID` | `agentId` | 留空使用 RAG，设置后由指定智能体回答 |
| `OCTO_DSH_RESOURCE_URLS` | `resourceUrls` | `public` 请求可直接加载的图片链接，`handle` 保留 `resource://` 句柄 |

- 默认知识库范围用于缩小检索，不能代替服务端授权。未指定范围时，普通检索和 RAG 问答会复用当前插件实例查到的可见知识库列表。权限或知识库变动后可重新加载实例。自定义智能体未指定知识库时由服务端解析范围。
- 仅当服务端明确拒绝 `resource_urls=public` 并返回 403 时，客户端才会重试并在该实例后续调用中改用 `handle`。其他权限错误直接返回。
- 内置配置以 `octo_*` 为默认工具名。仅配置旧版 `WEKNORA_*` 同名后缀变量时，保留 `weknora_*`。上述任一 `OCTO_DSH_*` 变量出现即整组选用新配置，包括显式空值，不从旧部署或 CLI 补齐字段。迁移时请一起设置地址、Key、范围和工作区。
- 从上游包切换时，先保留旧 profile 和配置副本，避免在同一 profile 同时加载两个包。使用独立 profile 验证，或先执行 `dsh plugin --profile web remove @wxg-prc-cpg/dsh-weknora`，再按上面的步骤添加本地包。回退时移除 `@90le/dsh-octo` 并恢复原包和配置。
- 程序调用可从新包导入 `OctoClient` 与 `OctoApiError`。原有的 `WeknoraClient` 和 `WeknoraApiError` 仍是同一组类的别名。

## 覆盖 profile

在 `$DSH_HOME/profiles/<name>/cordis.patch.yml` 覆盖配置。`weknora` 是为现有 profile 保留的行 ID。示例沿用环境连接，只提供列表、检索和阅读。

```yaml
- id: weknora
  config:
    fromEnvironment: true
    toolPrefix: octo
    tools:
      ask: false
```

手写行会整块替换 `config`。需要自定义地址时省略 `fromEnvironment`，在同一行声明连接及授权来源。每个实例使用独立的工具前缀。未指定前缀的旧手写行及程序调用默认保留 `weknora_*`。

```yaml
- id: weknora
  config:
    baseUrl: https://octo.example.com
    apiKey: !!js process.env.OCTO_DSH_API_KEY
    knowledgeBaseIds: [kb-product]
    toolPrefix: octo
- insert:
    - id: octo-ops
      name: "@90le/dsh-octo"
      config:
        baseUrl: https://ops.example.com
        apiKey: !!js process.env.OPS_KB_KEY
        toolPrefix: ops
```

| 字段 | 默认值 | 作用 |
|---|---|---|
| `fromEnvironment` | 内置配置开启，手写行关闭 | 开启后不能同时设置 `baseUrl`、`apiKey` 或 `tenantId` |
| `toolPrefix` | 见上文 | 只注册这一套工具，前缀须匹配 `^[a-z][a-z0-9_]*$` |
| `tools.*` | 全部开启 | `listKnowledgeBases`、`search`、`readDocument`、`ask` 可独立配置，至少保留一个 |
| `maxResults` | 8 | 单次检索结果与引用条数上限 |
| `maxChunkChars` | 1200 | 每个片段字符预算，截断时标记 `truncated` |
| `requestTimeoutMs` | 30000 | 列表、检索和阅读超时 |
| `chatTimeoutMs` | 300000 | 流式回答超时 |

## 开发与验证

插件自身要求 Node.js ≥ 20.11，无运行时依赖。DSH 的会话持久化需要支持 zstd 的 Node.js 和 PATH 上的 pnpm。以下命令在插件目录运行。

```sh
npm ci
npm test
npm run typecheck
DSH_BIN=/path/to/dsh npm run e2e
```

`DSH_BIN` 可指向可执行文件或 dsh 的 JavaScript 入口。省略时测试会在临时目录安装 DSH。集成测试使用临时 profile、模拟服务和模拟模型。仓库基准为 dsh `0.2.2-rc.5`。`test/fixtures/api-contract.json` 由 JS 双前缀请求测试和 Go 服务类型测试共享。

## 许可

基于 Tencent/WeKnora 的 MIT 许可插件开发，保留原有版权及第三方声明。参见随包提供的 `LICENSE`。
