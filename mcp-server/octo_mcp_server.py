"""Public Python entry for the standalone Octo MCP compatibility server."""

if __name__ == "__main__":
    from main import sync_main

    sync_main()
else:
    # Both import paths must share a single tool registry and API client.
    from octo_mcp_config import VERSION as __version__
    from weknora_mcp_server import OctoClient, mcp, run, run_http, run_sse, run_stdio

    __all__ = ["OctoClient", "mcp", "run", "run_http", "run_sse", "run_stdio"]
