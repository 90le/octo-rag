# 业问 Octo 独立 MCP 服务维护说明

此目录保留旧客户端所需的 Python 服务。工作区内置 MCP 端点由 Octo 应用提供，二者的服务入口、工具清单与连接配置各自独立。接入时先看[使用场景](README.md)。

## 一处实现，多种入口

| 文件 | 职责 |
|---|---|
| `pyproject.toml`、`uv.lock` | 本地包元数据、命令入口、依赖和锁定版本。`setup.py` 只负责兼容旧构建命令 |
| `main.py` | 通用命令行解析、依赖检查、配置状态、传输选择 |
| `octo_mcp_config.py` | 展示名、独立适配器版本和完整连接参数组 |
| `octo_mcp_server.py` | 对外导出 `OctoClient`，支持 `python -m octo_mcp_server` |
| `weknora_mcp_server.py` | 保留上游实现文件名。REST 调用、工具注册、聊天 SSE 解析与 stdio、SSE、HTTP 传输共用一个实现 |
| `upload_paths.py` | 约束上传文件路径与允许目录 |
| `run.py`、`run_server.py` | 旧宿主启动脚本，其中 `run_server.py` 始终使用 stdio |

## 合并上游时

- 保留 [Octo 的打包入口](pyproject.toml)、[原有启动兼容性](INSTALL.md#从旧配置迁移)和本仓的上游发布保护。不可将本地启动示例改回安装上游 PyPI 包。
- 新增工具只注册一次，同步 [工具清单](README.md#工具清单) 和[调用示例](EXAMPLES.md)。新旧客户端应共用注册表、传输约束和后端权限校验。
- 连接配置如有变更，同时更新 `read_connection`、[宿主配置指南](MCP_CONFIG.md)及 `test_octo_entrypoints.py`，验证空值和新旧变量同时存在的情况。

## 本地验证

在 `mcp-server/` 中运行以下命令。测试使用合成数据和本地回环服务。

```bash
uv sync --locked --extra test
uv run --locked --extra test python -m unittest discover -s . -p "test_*.py" -v
uv run --locked --extra test python -m pytest tests
uv build
```

第一套检查涵盖独立服务、命令参数、旧入口、网络传输和 JSON-RPC 初始化。第二套检查包括知识库与智能体解析、Wiki 内容等 pytest 用例。分发包如何安装见[安装指南](INSTALL.md#构建分发包)。
