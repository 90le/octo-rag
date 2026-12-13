# 安装业问 Octo 独立 MCP 服务

新工作区优先使用[内置 MCP 端点](README.md)。以下方式适用于需要保留本地 stdio、旧 SSE 或独立 HTTP 服务的部署。需要 Python 3.10 或更高版本，命令从本仓根目录运行。

## 运行锁定版本

```bash
uv sync --project mcp-server --locked
uv run --project mcp-server --locked octo-mcp-server --version
uv run --project mcp-server --locked octo-mcp-server --check-only
```

配置 [MCP 宿主](MCP_CONFIG.md)后，由宿主启动服务。`--check-only` 不会调用后端，配置缺失时会在标准错误流提示。

## 从本地源码安装

如果宿主只接受可执行文件，可在单独的虚拟环境中运行以下命令。请勿将上游同名兼容命令与本仓包装入同一环境。

```bash
python -m pip install ./mcp-server
octo-mcp-server --version
python -m octo_mcp_server --check-only
```

本仓发行元数据使用 `octo-mcp-server`。请从本地目录或本仓构建的 wheel 安装。上游的 `tencent-weknora-mcp` 由上游项目分发，无法提供这里新增的入口。

## 从旧配置迁移

| 现有用法 | Octo 推荐用法 | 兼容行为 |
|---|---|---|
| `weknora-mcp-server` | `octo-mcp-server` | 共用同一套启动参数 |
| `weknora-server` 或 `python mcp-server/run_server.py` | `octo-mcp-server --transport stdio` | 旧入口继续只使用 stdio |
| `python mcp-server/main.py`、`python mcp-server/run.py` | `octo-mcp-server` | 继续支持按文件启动 |
| `python -m weknora_mcp_server` | `python -m octo_mcp_server` | 使用同一份工具实现 |
| `from weknora_mcp_server import WeKnoraClient` | `from octo_mcp_server import OctoClient` | 引用同一客户端类 |
| `WEKNORA_*` | `OCTO_MCP_*` | 使用同一前缀的完整配置，见[优先级](MCP_CONFIG.md#连接配置) |

先保留宿主配置中的服务名，改用本地构建的程序，确认工具清单后一次性切换连接变量。新旧程序入口的 MCP 握手都返回 `serverInfo.name = octo-mcp-server`。若宿主按握手名称匹配服务，请同步调整。

需要恢复旧部署时，恢复原宿主的程序路径和原有整组变量，重新启动进程。此操作不需要迁移数据库。

## 构建分发包

```bash
cd mcp-server
uv build
```

`dist/` 中包含 sdist 和 wheel。安装后从项目目录外调用 `octo-mcp-server --version`，可验证程序不依赖当前目录。构建过程不会自动发布。
