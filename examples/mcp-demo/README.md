# 业问 Octo 本地 MCP 演示

本例运行一个独立的工具服务，供业问 Octo **作为 MCP 客户端**接入。要让外部客户端调用 Octo 知识库，请参阅[内置 MCP Server 与外部工具的区别](../../docs/product/features-reference.md#agent-and-mcp)。

提供 6 个演示工具：

| 工具 | 作用 |
| --- | --- |
| `echo` | 连通性自检 |
| `add` | 两数相加 |
| `server_time` | 返回服务器 UTC 时间 |
| `lookup_policy` | 查询演示政策（保修、报销、POC 等，与 `examples/mcp-demo/sample-data/` 一致） |
| `list_team_contacts` | 列出演示项目团队成员 |
| `send_demo_alert` | 模拟外发通知（适合测工具人工审批） |

## 本地启动与自检

使用 Python 3.10 或更高版本。在密码管理器里生成一个仅用于本次演示的随机令牌，使用可打印的 ASCII 字符。不要复用 Octo API Key 或正式服务令牌。两个终端均从仓库根目录开始。在提示处粘贴同一个令牌，输入不会回显。

### Bash

两个终端分别运行下列命令。

```bash
cd examples/mcp-demo
read -rs -p "Demo token: " MCP_SERVER_AUTH_TOKEN
echo
export MCP_SERVER_AUTH_TOKEN
```

在第一个终端运行 `./start.sh`。首次启动会创建 `.venv` 并安装 [Python 依赖](requirements.txt)。默认启用 Streamable HTTP，仅监听 `http://127.0.0.1:8010/mcp`。

在第二个终端运行 `.venv/bin/python test_tools.py`。自检会核对六个工具的名称，不调用任何业务工具。若缺少令牌或工具不一致，自检以非零状态退出。

| 连接方式 | 第一个终端 | 第二个终端 |
| --- | --- | --- |
| Streamable HTTP | `./start.sh` | `.venv/bin/python test_tools.py` |
| SSE | `MCP_TRANSPORT=sse MCP_PORT=8011 ./start.sh` | `MCP_TRANSPORT=sse MCP_PORT=8011 .venv/bin/python test_tools.py` |

使用自定义端口时同步设置两端的 `MCP_PORT`。演示结束后按 Ctrl+C 停止服务，在两个终端中执行 `unset MCP_SERVER_AUTH_TOKEN`。

### PowerShell 7.1+ 与 uv

在两个终端分别设置演示令牌。

```powershell
Set-Location examples/mcp-demo
$env:MCP_SERVER_AUTH_TOKEN = Read-Host 'Demo token' -MaskInput
```

在第一个终端运行 `uv run --with-requirements requirements.txt python server.py`，第二个终端运行 `uv run --with-requirements requirements.txt python test_tools.py`。自检默认连接本机 Streamable HTTP。结束后按 Ctrl+C 停止服务并关闭两个演示终端。

## 接入业问 Octo

由空间管理员在隔离的测试空间打开 **工具箱 → MCP 服务 → 新建**。连接由 Octo 后端发起。示例地址仅适用于后端与演示服务共享网络命名空间且访问策略允许的环境。如果后端在容器内，`127.0.0.1` 指向容器自身。请先确认网络和访问策略，不要关闭地址校验或将演示端口暴露到公网。

| 字段 | 值 |
| --- | --- |
| 名称 | `本地 MCP 演示` |
| 传输与 URL | Streamable HTTP 选 `http://127.0.0.1:8010/mcp`，SSE 选 `http://127.0.0.1:8011/sse` |
| 认证方式 | `API Key / Token` |
| 请求头名称 | `Authorization` |
| 密钥值 | `Bearer <token>`，将 `<token>` 替换成刚才设置的演示令牌，保留前缀和空格 |

保存后测试连接并同步工具，检查工具清单。只为测试智能体选择所需工具。可以为 `send_demo_alert` 开启「调用需审批」以验证审批流程。此工具只返回模拟结果。测试完成后移除演示服务。

## 对话示例

在 Agent 对话里问：

- 「调用 MCP 工具查一下智能家居中控保修多久」→ 应触发 `lookup_policy`
- 「研发部 POC 负责人是谁」→ `lookup_policy` 或 `list_team_contacts`
- 「现在 MCP Demo 服务器几点」→ `server_time`

若同时导入了 `examples/mcp-demo/sample-data/` 里的文档，可以对比 **知识库检索答案** 与 **MCP 工具返回** 是否一致。
