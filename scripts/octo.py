#!/usr/bin/env python3
"""Octo 工程入口，默认只显示帮助。"""
from __future__ import annotations

import argparse
import json
import subprocess
import sys
from pathlib import Path

ROOT = Path(__file__).resolve().parents[1]

# Keep argument validation and exit codes with each original command.
TOOLS = {
    "context": ("ai_context.py", "--handoff"),
    "impact": ("ai_context.py", "--impact"),
    "verify": ("ai_verify.py",),
    "roadmap": ("octo_roadmap.py",),
    "modes": ("octo_modes.py",),
    "acceptance": ("octo_acceptance.py",),
}


def main(argv=None):
    parser = argparse.ArgumentParser(
        description=__doc__,
        epilog="context --online 显式查询 GitHub，brand fix 才写入产品文案。子命令可加 --help。",
        allow_abbrev=False,
    )
    parser.add_argument("command", choices=[*TOOLS, "doctor", "brand", "cleanup", "product", "upstream"])
    parser.add_argument("args", nargs=argparse.REMAINDER)
    argv = sys.argv[1:] if argv is None else argv
    if not argv:
        parser.print_help()
        return 0
    parsed = parser.parse_args(argv)
    cmd, args = parsed.command, parsed.args
    if cmd == "doctor":
        if __package__:
            from .ai_verify import detect_environment
        else:
            from ai_verify import detect_environment
        flags = argparse.ArgumentParser(prog="octo.py doctor", description="只检查工具是否存在，不安装或改配置。")
        flags.add_argument("--json", action="store_true")
        env = detect_environment()
        if flags.parse_args(args).json:
            print(json.dumps(env, ensure_ascii=False))
        else:
            for name, value in env.items():
                print(f"{name}: {value}")
        return 0
    if cmd == "cleanup":
        if args != ["preview"]:
            parser.error("仅支持 cleanup preview，执行清理请单独核实清单")
        tool = ("octo_finish.py", "--all-merged")
        args = []
    elif cmd == "brand":
        flags = argparse.ArgumentParser(prog="octo.py brand", allow_abbrev=False)
        flags.add_argument("action", choices=["check", "fix"])
        scope = flags.add_mutually_exclusive_group()
        scope.add_argument("--base")
        scope.add_argument("--all", action="store_true")
        scope.add_argument("--staged", action="store_true")
        opts = flags.parse_args(args)
        tool = ("octo_brand.py",)
        args = ["--all"] if opts.all else ["--staged"] if opts.staged else ["--base", opts.base or "origin/main"]
        if opts.action == "fix":
            args.append("--write")
    elif cmd == "product":
        if args[:1] != ["check"]:
            parser.error("使用 product check [--base origin/main | --paths ...] [--json]")
        tool = ("octo_modules.py",)
        args = args[1:]
    elif cmd == "upstream":
        if args[:1] == ["preview"]:
            tool = ("upstream_touch.py", "--preview")
            args = args[1:]
        else:
            tool = ("octo_port.py",)
    else:
        tool = TOOLS[cmd]
    script = ROOT / "scripts" / tool[0]
    if not script.is_file():
        parser.error(f"当前检出缺少 {script.name}")
    return subprocess.run([sys.executable, str(script), *tool[1:], *args], cwd=ROOT).returncode


if __name__ == "__main__":
    sys.stdout.reconfigure(encoding="utf-8")
    sys.exit(main())
