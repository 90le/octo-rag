#!/usr/bin/env python3
"""检查业问 Octo 演示服务的工具清单（需先启动 server.py）。"""

from __future__ import annotations

import asyncio
import os
import sys
from contextlib import AsyncExitStack

import httpx
from mcp import ClientSession
from mcp.client.sse import sse_client
from mcp.client.streamable_http import streamable_http_client


EXPECTED_TOOLS = {"echo", "add", "server_time", "lookup_policy", "list_team_contacts", "send_demo_alert"}


async def main() -> int:
    transport = os.getenv("MCP_TRANSPORT", "http")
    if transport not in {"http", "sse"}:
        raise ValueError("MCP_TRANSPORT must be http or sse")
    token = os.getenv("MCP_SERVER_AUTH_TOKEN", "").strip()
    if not token:
        raise ValueError("Set the same MCP_SERVER_AUTH_TOKEN as the demo server")
    host = os.getenv("MCP_HOST", "127.0.0.1")
    port = os.getenv("MCP_PORT", "8010")
    path = "mcp" if transport == "http" else "sse"
    base = os.getenv("MCP_DEMO_URL", f"http://{host}:{port}/{path}")
    headers = {"Authorization": f"Bearer {token}"}

    async with AsyncExitStack() as stack:
        if transport == "http":
            client = await stack.enter_async_context(httpx.AsyncClient(headers=headers, timeout=30.0))
            streams = streamable_http_client(base, http_client=client)
        else:
            streams = sse_client(base, headers=headers)
        read, write = await stack.enter_async_context(streams)
        async with ClientSession(read, write) as session:
            await session.initialize()
            tools = (await session.list_tools()).tools
            print(f"connected via {transport}")
            print(f"tools ({len(tools)}):")
            for tool in tools:
                print(f"  - {tool.name}: {tool.description}")
            if {tool.name for tool in tools} != EXPECTED_TOOLS or len(tools) != len(EXPECTED_TOOLS):
                print("unexpected tool list (see README.md)", file=sys.stderr)
                return 1
    return 0


if __name__ == "__main__":
    try:
        raise SystemExit(asyncio.run(main()))
    except Exception as exc:  # noqa: BLE001
        print(f"failed: {exc}", file=sys.stderr)
        print("start the server first: ./start.sh", file=sys.stderr)
        raise SystemExit(1) from exc
