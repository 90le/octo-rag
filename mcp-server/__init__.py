"""Compatibility exports for the standalone Octo MCP server."""

from octo_mcp_config import DISPLAY_NAME as __description__
from octo_mcp_config import VERSION as __version__
from octo_mcp_server import OctoClient, run

__author__ = "WeKnora Team"
WeKnoraClient = OctoClient
__all__ = ["OctoClient", "WeKnoraClient", "run"]
