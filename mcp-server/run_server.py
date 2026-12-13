#!/usr/bin/env python3
"""Keep the original weknora-server command stdio-only."""

import asyncio
import sys

from main import check_environment_variables as check_environment
from octo_mcp_config import DISPLAY_NAME


def main():
    print(f"启动 {DISPLAY_NAME}...", file=sys.stderr)
    check_environment()

    try:
        from weknora_mcp_server import run

        asyncio.run(run())
    except ImportError as e:
        print(f"导入错误: {e}", file=sys.stderr)
        print("请确保已安装所有依赖: pip install -r requirements.txt", file=sys.stderr)
        sys.exit(1)
    except KeyboardInterrupt:
        print("\n服务器已停止", file=sys.stderr)
    except Exception as e:
        print(f"服务器运行错误: {e}", file=sys.stderr)
        sys.exit(1)


if __name__ == "__main__":
    main()
