# Octo (业问) for DeepSeek Harness

English · [简体中文](./README_CN.md)

This [DeepSeek Harness](https://github.com/deepseek-ai/deepseek-harness) plugin connects to [Octo](https://github.com/90le/octo-weknora), the enterprise knowledge assistant maintained by Miaozhen (秒针). Search sources, read documents or ask Octo for a cited answer. The plugin calls the REST and streaming APIs directly and requires no Octo CLI.

## Install and check your first search

Use Node.js 24 and pnpm 10. From the repository root, build and install the local package. `@90le/dsh-octo` is a local package name and has no npm release.

```sh
npm ci --prefix packages/dsh-weknora
dsh plugin --profile web add ./packages/dsh-weknora
```

Installing a local directory links the profile to that checkout. For a standalone install, create `.scratch/` at the repository root, run `npm pack --pack-destination ../../.scratch` in `packages/dsh-weknora`, and pass the resulting `.tgz` path to the install command in place of the source directory.

Use a fresh profile when switching from a linked directory to a tarball. With dsh 0.2.2-rc.5 and pnpm 10.18 on Windows, removing the directory and adding a tarball to the same profile can clear `node_modules` in the linked checkout. If needed, restore the development dependencies with `npm ci --prefix packages/dsh-weknora` from the repository root.

Supply `OCTO_DSH_API_KEY` through your runtime environment. A platform key also needs `OCTO_DSH_TENANT_ID`. Replace the example address and optional knowledge base IDs with your own.

```sh
export OCTO_DSH_BASE_URL=https://octo.example.com
export OCTO_DSH_KNOWLEDGE_BASE_IDS=kb-product,kb-ops
dsh web
```

Ask the assistant to list available knowledge bases with `octo_list_knowledge_bases`. Then search for a known passage with `octo_search` and verify the returned document title and `knowledge_id`.

## Tools

| Tool | Endpoint | Result |
|---|---|---|
| `octo_list_knowledge_bases` | `GET /knowledge-bases` | Visible knowledge bases with IDs, names and descriptions |
| `octo_search` | `POST /knowledge-search` and `GET /knowledge/search` | Ranked passages, scores, chunk indexes, `knowledge_id` and title matches |
| `octo_read_document` | `GET /chunks/:knowledge_id` and `GET /knowledge/:id` | Ordered passages with pagination, title and summary on page one |
| `octo_ask` | `POST /sessions`, then `POST /knowledge-chat/:id` or `POST /agent-chat/:id` | Answer, citations, server-side tool names and a resumable `session_id` |

Start with `octo_search` for source text. Follow a promising hit with `octo_read_document` using its `knowledge_id`. In Code Mode, call `await tools.octo_search({ query })`. For synthesis across documents, `octo_ask` calls a model on the Octo server. It creates a session unless you pass an existing `session_id`. The server records the conversation.

Listing, search and reading need `retrieve`. Asking also needs `chat`. The plugin provides no knowledge ingestion, editing or deletion tools. It sends the key in `X-API-Key`. Platform keys select a workspace with `X-Tenant-ID`.

## Configuration and compatibility

| Environment variable | Field | Behavior |
|---|---|---|
| `OCTO_DSH_BASE_URL` | `baseUrl` | Defaults to `http://localhost:8080/api/v1`. The API suffix is optional. |
| `OCTO_DSH_API_KEY` | `apiKey` | Omit to send no key |
| `OCTO_DSH_TENANT_ID` | `tenantId` | Workspace for a platform key |
| `OCTO_DSH_KNOWLEDGE_BASE_IDS` | `knowledgeBaseIds` | Comma-separated default knowledge base IDs |
| `OCTO_DSH_AGENT_ID` | `agentId` | Optional custom agent for `octo_ask`. Defaults to RAG. |
| `OCTO_DSH_RESOURCE_URLS` | `resourceUrls` | `public` requests loadable image URLs. `handle` keeps `resource://` handles. |

- The server enforces access. Default knowledge base IDs narrow a query. Without a scope, search and RAG answers reuse the visible knowledge base list fetched by this plugin instance. Reload after access changes to refresh the list. A custom agent with no explicit scope uses the server's selection.
- When the server explicitly rejects `resource_urls=public` with HTTP 403, the client retries using `handle` and keeps this mode for the instance. Other authorization errors propagate.
- The bundled row defaults to `octo_*` tools. With legacy `WEKNORA_*` variables alone, the same suffixes configure `weknora_*` tools. Setting any listed `OCTO_DSH_*` variable, even to an empty value, selects that namespace as a unit. Set the host, key, workspace and scope together. The plugin never fills missing fields from another deployment or the CLI.
- To move from the upstream package, keep a copy of the current profile and configuration. Test in another profile or remove the old package with `dsh plugin --profile web remove @wxg-prc-cpg/dsh-weknora` before adding the local package. Loading both in one profile would conflict. To roll back, remove `@90le/dsh-octo` and restore the old package and configuration.
- JavaScript callers can import `OctoClient` and `OctoApiError`. The existing exports `WeknoraClient` and `WeknoraApiError` alias the same classes.

## Profile overrides

In `$DSH_HOME/profiles/<name>/cordis.patch.yml`, use the existing row ID `weknora` to keep profile patches compatible. This example uses the environment connection and disables server-side answers.

```yaml
- id: weknora
  config:
    fromEnvironment: true
    toolPrefix: octo
    tools:
      ask: false
```

Each override replaces the whole `config`. For explicit connections, omit `fromEnvironment` and define the host and key source in each row. Assign a distinct prefix per instance. Legacy hand-written rows and programmatic calls with no prefix still default to `weknora_*`.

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

| Field | Default | Behavior |
|---|---|---|
| `fromEnvironment` | On in the bundle, off in custom rows | Cannot combine with an explicit `baseUrl`, `apiKey` or `tenantId` |
| `toolPrefix` | See above | Registers one set of tools. Must match `^[a-z][a-z0-9_]*$`. |
| `tools.*` | All enabled | Toggle `listKnowledgeBases`, `search`, `readDocument` and `ask` individually. Keep at least one enabled. |
| `maxResults` | 8 | Maximum hits and citations |
| `maxChunkChars` | 1200 | Character limit per passage. Truncation sets `truncated`. |
| `requestTimeoutMs` | 30000 | Listing, retrieval and reading |
| `chatTimeoutMs` | 300000 | Streamed answers |

## Development

The plugin itself requires Node.js ≥ 20.11 and has zero runtime dependencies. DSH session persistence needs zstd support in Node.js and pnpm on PATH. Run these commands in the plugin directory.

```sh
npm ci
npm test
npm run typecheck
DSH_BIN=/path/to/dsh npm run e2e
```

`DSH_BIN` accepts an executable or the JavaScript entry point. Omitting it installs DSH in a temporary directory. The headless integration test uses a temporary profile, a simulated backend and a fake model. The repository tests against dsh `0.2.2-rc.5`. The JavaScript tests replay both tool prefixes against `test/fixtures/api-contract.json`, which Go tests also check against the server types.

## License

Based on Tencent/WeKnora's MIT-licensed plugin. The local package includes the original copyright and third-party notices in `LICENSE`.
