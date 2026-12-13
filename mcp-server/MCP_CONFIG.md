# 业问 Octo 独立 MCP 服务配置

本页对应本仓 Python 程序。使用工作区内置 MCP 服务时，直接配置管理员提供的端点地址和端点令牌，见[入口概览](README.md)。

## stdio 宿主

把示例中的项目目录换成本机实际的绝对路径。通过宿主的环境管理功能给子进程注入 `OCTO_MCP_API_KEY`，示例中只展示公开占位地址。请勿把密钥写入版本库。

```json
{
  "mcpServers": {
    "octo": {
      "command": "uv",
      "args": [
        "run",
        "--project",
        "/path/to/octo-weknora/mcp-server",
        "--locked",
        "octo-mcp-server"
      ],
      "env": {
        "OCTO_MCP_BASE_URL": "https://octo.example/api/v1"
      }
    }
  }
}
```

如果宿主使用 `servers` 作为顶层字段，按其格式调整顶层键并指定 `type` 为 `stdio`。已有的服务名可保持不变。标准输出仅供 MCP 协议使用，启动提示和环境检查结果输出到标准错误流。

## 连接配置

REST 连接参数按组读取。设置下表任何一个 `OCTO_MCP_*` 变量，包括空值，就只读取新组，其余参数使用程序默认值。新组所有变量均不存在时，兼容对应的 `WEKNORA_*` 组。不要只改地址而继续依赖另一组密钥。

| 新变量 | 兼容变量 | 含义 |
|---|---|---|
| `OCTO_MCP_BASE_URL` | `WEKNORA_BASE_URL` | REST 地址，含部署子路径和 `/api/v1`，本地默认 `http://localhost:8080/api/v1` |
| `OCTO_MCP_API_KEY` | `WEKNORA_API_KEY` | REST API 密钥，默认未设置 |
| `OCTO_MCP_API_TIMEOUT` | `WEKNORA_API_TIMEOUT` | 非聊天请求超时，默认 300 秒 |
| `OCTO_MCP_CHAT_TIMEOUT` | `WEKNORA_CHAT_TIMEOUT` | 聊天流读取超时，默认 300 秒 |
| `OCTO_MCP_VERIFY_SSL` | `WEKNORA_VERIFY_SSL` | 默认校验后端 TLS 证书 |

在容器中使用新配置时，显式设置容器可访问的 REST 地址和同组密钥。原有容器的 `WEKNORA_BASE_URL` 仍由旧组读取。

## HTTP 与 SSE

命令行参数优先于 `MCP_TRANSPORT`、`MCP_HOST` 和 `MCP_PORT`。默认传输是 stdio。独立服务使用 HTTP 或 SSE 时还要通过环境注入 `MCP_SERVER_AUTH_TOKEN`，客户端在请求头中传入对应的 Bearer 令牌。此令牌用于宿主连接独立服务，REST API 密钥用于服务请求业问后端。

```bash
uv run --project mcp-server --locked octo-mcp-server --transport http
uv run --project mcp-server --locked octo-mcp-server --transport sse
```

任选其一。默认监听本机回环地址。HTTP 路径为 `/mcp`，SSE 订阅路径为 `/sse`，消息路径为 `/sse/messages/`。

## 本地文件

`create_knowledge_from_file` 读取的是独立服务所在主机的文件。所有传输默认只允许工作目录，建议通过 `MCP_ALLOWED_UPLOAD_DIRS` 明确列出允许上传的绝对目录，多个目录用逗号分隔。工作目录是文件系统根目录时必须另行指定。路径及符号链接解析后越界会被拒绝。
