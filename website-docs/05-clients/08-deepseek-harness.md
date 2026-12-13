# 业问 Octo 的 DeepSeek Harness 插件

在 [DeepSeek Harness](https://github.com/deepseek-ai/deepseek-harness)（`dsh`）里直接查阅知识库、打开原文或让业问生成带引用的回答。插件通过 REST 和流式接口连接已有的业问部署，无需安装 Octo CLI。

## 安装与连接

准备 Node.js 24 和 pnpm 10。在 [Octo 源码仓库](https://github.com/90le/octo-weknora) 根目录安装本地插件。`@90le/dsh-octo` 是本地包名，未发布到 npm。

```sh
npm ci --prefix packages/dsh-weknora
dsh plugin --profile web add ./packages/dsh-weknora
```

在运行环境中注入 `OCTO_DSH_API_KEY`。如果使用平台级 Key，还要设置 `OCTO_DSH_TENANT_ID` 选择工作区。把示例地址和默认知识库 ID 换成实际值。

```sh
export OCTO_DSH_BASE_URL=https://octo.example.com
export OCTO_DSH_KNOWLEDGE_BASE_IDS=kb-product,kb-ops
dsh web
```

地址可省略 `/api/v1`。插件用 `X-API-Key` 发送 Key，用 `X-Tenant-ID` 选择工作区。列表、检索和阅读需要 `retrieve` 权限，问答还需 `chat`。首次使用时可让助手列出可见知识库，再搜索一段已知原文，核对标题与 `knowledge_id`。

## 选择工具

| 工具 | 适用情况 |
| --- | --- |
| `octo_list_knowledge_bases` | 确认可见知识库及 ID |
| `octo_search` | 检索原文片段和文档标题，返回知识 ID、分块序号和得分 |
| `octo_read_document` | 按 `knowledge_id` 读取有序正文，首页含标题和摘要，长文可翻页 |
| `octo_ask` | 在业问创建或续接会话，返回答案、引用和服务端使用的工具 |

`octo_ask` 会调用服务端模型并记录会话。传入此前返回的 `session_id` 可继续追问。配置 `OCTO_DSH_AGENT_ID` 后，问答使用指定智能体。插件没有知识入库、编辑或删除工具。

未指定范围时，检索和普通问答会复用当前插件实例获取的可见知识库列表。自定义智能体未指定范围时由服务端解析。默认知识库 ID 用于缩小搜索范围，实际授权由业问服务端校验。

## 配置与迁移

在 `$DSH_HOME/profiles/<name>/cordis.patch.yml` 中覆盖插件行。下例保留环境连接，关闭会创建会话的问答工具，只提供列表、检索和阅读。

```yaml
- id: weknora
  config:
    fromEnvironment: true
    toolPrefix: octo
    maxResults: 8
    maxChunkChars: 1200
    requestTimeoutMs: 30000
    chatTimeoutMs: 300000
    tools:
      ask: false
```

- `id: weknora` 用于匹配已有 profile。覆盖时会替换整个 `config`。如果手写 `baseUrl`、`apiKey` 或 `tenantId`，应移除 `fromEnvironment`，并在同一行保留所需配置。
- 只配置旧版 `WEKNORA_*` 变量或使用未指定工具前缀的手写行时，沿用 `weknora_*`。显式 `toolPrefix` 优先，单个实例只注册一套工具。启用任一支持的 `OCTO_DSH_*` 变量后，连接、授权和默认范围全部从新变量组获取。
- 如果已安装上游插件，请先保留原 profile，在单独的 profile 验证，或先移除旧包再安装本地包。安装与回退步骤见[插件说明](https://github.com/90le/octo-weknora/blob/main/packages/dsh-weknora/README_CN.md)。

## 引用图片与排查

`OCTO_DSH_RESOURCE_URLS` 默认为 `public`，请求服务端将资源句柄转换为可加载链接。若服务端明确拒绝 `resource_urls=public` 并返回 403，插件会自动重试并在后续调用中使用 `handle`。`resource://` 句柄不能直接在浏览器中加载，外链部署要求见[文件访问](../03-features/21-file-access.md)。

| 现象 | 检查 |
| --- | --- |
| 加载阶段配置错误 | 核对地址、参数范围、环境连接与手写配置是否混用 |
| 检索 401/403 | 核对 Key 的 `retrieve` 权限、工作区和知识库授权 |
| 问答被拒绝 | 核对 `chat` 权限和平台 Key 的工作区设置 |
| 没有图片直链 | 检查 Key 的知识库限制和部署的可访问外链 |
| 长问题超时 | 检查业问模型调用并调整 `chatTimeoutMs` |

仓库以 dsh `0.2.2-rc.5`、临时 profile 和模拟模型运行隔离集成测试。插件源码位于 `packages/dsh-weknora/src/`，接口测试由 `test/fixtures/api-contract.json` 和 `contract/contract_test.go` 共同约束。
