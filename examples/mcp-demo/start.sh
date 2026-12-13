#!/usr/bin/env bash
set -euo pipefail

cd "$(dirname "$0")"

export MCP_HOST="${MCP_HOST:-127.0.0.1}"
export MCP_PORT="${MCP_PORT:-8010}"
export MCP_TRANSPORT="${MCP_TRANSPORT:-http}"

case "$MCP_TRANSPORT" in
  http) path="mcp" ;;
  sse) path="sse" ;;
  *) echo "MCP_TRANSPORT must be http or sse" >&2; exit 2 ;;
esac
if [[ ! "${MCP_SERVER_AUTH_TOKEN:-}" =~ [^[:space:]] ]]; then
  echo "Set a dedicated MCP_SERVER_AUTH_TOKEN before starting the demo (see README.md)." >&2
  exit 2
fi

VENV_DIR=".venv"
if [[ ! -d "$VENV_DIR" ]]; then
  echo "Creating virtualenv in $VENV_DIR ..."
  python3 -m venv "$VENV_DIR"
fi
# shellcheck disable=SC1091
source "$VENV_DIR/bin/activate"

if ! python -c "from mcp.server import MCPServer; import httpx, uvicorn" 2>/dev/null; then
  echo "Installing dependencies..."
  python -m pip install -r requirements.txt
fi

echo "业问 Octo → 工具箱 → MCP 服务 → 新建"
echo "  transport : ${MCP_TRANSPORT}"
echo "  endpoint  : http://${MCP_HOST}:${MCP_PORT}/${path}"
echo "  auth      : API Key / Token (Authorization, Bearer <token>)"

exec python server.py --transport "$MCP_TRANSPORT" --host "$MCP_HOST" --port "$MCP_PORT"
