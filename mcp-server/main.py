#!/usr/bin/env python3
"""Launch the standalone Octo MCP server. Reserve stdout for JSON-RPC."""

import argparse
import asyncio
import os
import sys
from pathlib import Path

from octo_mcp_config import DISPLAY_NAME, VERSION, read_connection


def setup_environment():
    """设置环境和路径"""
    # 确保当前目录在 Python 路径中
    current_dir = Path(__file__).parent.absolute()
    if str(current_dir) not in sys.path:
        sys.path.insert(0, str(current_dir))


def check_dependencies():
    """检查依赖是否已安装"""
    try:
        from mcp.server import MCPServer
        import requests

        return True
    except ImportError as e:
        print(f"缺少依赖: {e}", file=sys.stderr)
        print("请运行: pip install -r requirements.txt", file=sys.stderr)
        return False


def check_environment_variables():
    """Report presence, not deployment addresses or credentials."""
    config = read_connection()
    print(f"=== {DISPLAY_NAME} 环境检查 ===", file=sys.stderr)
    print(f"配置组 {config.prefix}*", file=sys.stderr)
    if config.prefix + "BASE_URL" not in os.environ:
        address_status = "使用默认地址"
    elif not config.base_url.strip():
        address_status = "空值，请在宿主中配置"
    else:
        address_status = "已设置"
    print(f"{config.prefix}BASE_URL {address_status}", file=sys.stderr)
    print(
        f"{config.prefix}API_KEY {'已设置' if config.api_key else '未设置，请在宿主中配置'}",
        file=sys.stderr,
    )
    return True


def parse_arguments():
    """Parse the launch options shared by all supported transports."""
    parser = argparse.ArgumentParser(
        description=DISPLAY_NAME,
        formatter_class=argparse.RawDescriptionHelpFormatter,
        epilog="""
示例
  octo-mcp-server                  通过 stdio 启动
  octo-mcp-server --check-only     查看本地依赖和配置状态，不请求后端
  octo-mcp-server --verbose        启用详细日志

环境变量
  OCTO_MCP_BASE_URL       Octo API 地址（默认 http://localhost:8080/api/v1）
  OCTO_MCP_API_KEY        Octo API 密钥
  MCP_SERVER_AUTH_TOKEN   SSE/HTTP 传输必填
  未使用 OCTO_MCP_* 配置时，仍可使用原有 WEKNORA_* 配置。
        """,
    )

    parser.add_argument(
        "--check-only", action="store_true", help="仅检查环境配置，不启动服务器"
    )

    parser.add_argument("--verbose", "-v", action="store_true", help="启用详细日志输出")

    parser.add_argument(
        "--version", action="version", version=f"{DISPLAY_NAME} {VERSION}"
    )

    parser.add_argument(
        "--transport",
        choices=["stdio", "sse", "http"],
        default=os.getenv("MCP_TRANSPORT", "stdio"),
        help="Transport type: stdio (default), sse, or http",
    )
    parser.add_argument(
        "--host",
        default=os.getenv("MCP_HOST", "127.0.0.1"),
        help="Bind host for network transports (default: 127.0.0.1)",
    )
    parser.add_argument(
        "--port",
        type=int,
        default=os.getenv("MCP_PORT", "8000"),
        help="Bind port for network transports (default: 8000)",
    )

    return parser.parse_args()


async def main(server=None):
    """主函数"""
    args = parse_arguments()

    # 设置环境
    setup_environment()

    # 检查依赖
    if not check_dependencies():
        sys.exit(1)

    # 检查环境变量
    check_environment_variables()

    # 如果只是检查环境，则退出
    if args.check_only:
        print("环境检查完成。", file=sys.stderr)
        return

    # 设置日志级别
    if args.verbose:
        import logging

        logging.basicConfig(level=logging.DEBUG)
        print("已启用详细日志模式", file=sys.stderr)

    try:
        print(f"正在启动 {DISPLAY_NAME} (transport={args.transport})...", file=sys.stderr)

        if server is None:
            import weknora_mcp_server as server

        # Select transport mode based on CLI argument or MCP_TRANSPORT env var
        # - stdio: Default, used by VS Code Copilot for local integration
        # - sse: Server-Sent Events over HTTP, suitable for cloud/remote deployments
        # - http: Streamable HTTP sessions (MCP 2025-03-26 spec), compatible with REST clients
        if args.transport == "stdio":
            # Stdio mode: communication via stdin/stdout pipes (typical for CLI integrations)
            await server.run_stdio()
        elif args.transport == "sse":
            # SSE mode: HTTP server with Server-Sent Events for bidirectional streaming
            await server.run_sse(args.host, args.port)
        elif args.transport == "http":
            # HTTP mode: HTTP REST server with request/response model
            await server.run_http(args.host, args.port)

    except ImportError as e:
        print(f"导入错误: {e}", file=sys.stderr)
        print("请确保所有文件都在正确的位置", file=sys.stderr)
        sys.exit(1)
    except KeyboardInterrupt:
        print("\n服务器已停止", file=sys.stderr)
    except Exception as e:
        print(f"服务器运行错误: {e}", file=sys.stderr)
        if args.verbose:
            import traceback

            traceback.print_exc()
        sys.exit(1)


def sync_main(server=None):
    """同步版本的主函数，用于 entry_points"""
    asyncio.run(main(server))


if __name__ == "__main__":
    sync_main()
