#!/usr/bin/env python3
"""Octo 工程入口，默认只显示帮助。"""
from __future__ import annotations

import argparse
import json
from pathlib import Path
import subprocess
import sys

ROOT = Path(__file__).resolve().parents[1]
TOOLS = {"context": ("ai_context.py", "--handoff"), "impact": ("ai_context.py", "--impact"),
         "verify": ("ai_verify.py",), "modes": ("octo_modes.py",), "acceptance": ("octo_acceptance.py",)}


def main(argv=None):
    p = argparse.ArgumentParser(description=__doc__, allow_abbrev=False)
    p.add_argument("command", choices=[*TOOLS, "doctor", "brand", "cleanup", "product"])
    p.add_argument("args", nargs=argparse.REMAINDER)
    argv = sys.argv[1:] if argv is None else argv
    if not argv:
        p.print_help()
        return 0
    parsed = p.parse_args(argv)
    cmd, args = parsed.command, parsed.args
    if cmd == "doctor":
        from ai_verify import detect_environment
        f = argparse.ArgumentParser(prog="octo.py doctor")
        f.add_argument("--json", action="store_true")
        env = detect_environment()
        print(json.dumps(env, ensure_ascii=False) if f.parse_args(args).json else "\n".join(f"{k}: {v}" for k, v in env.items()))
        return 0
    if cmd == "cleanup":
        if args != ["preview"]:
            p.error("仅支持 cleanup preview，执行清理请单独核实清单")
        tool, args = ("octo_finish.py", "--all-merged"), []
    elif cmd == "brand":
        f = argparse.ArgumentParser(prog="octo.py brand", allow_abbrev=False)
        f.add_argument("action", choices=["check", "fix"])
        g = f.add_mutually_exclusive_group()
        g.add_argument("--base"); g.add_argument("--all", action="store_true"); g.add_argument("--staged", action="store_true")
        o = f.parse_args(args)
        tool = ("octo_brand.py",)
        args = (["--all"] if o.all else ["--staged"] if o.staged else ["--base", o.base or "origin/main"]) + (["--write"] if o.action == "fix" else [])
    elif cmd == "product":
        if args[:1] != ["check"]:
            p.error("使用 product check [--base origin/main | --paths ...] [--json]")
        tool, args = ("octo_modules.py",), args[1:]
    else:
        tool = TOOLS[cmd]
    return subprocess.run([sys.executable, str(ROOT / "scripts" / tool[0]), *tool[1:], *args], cwd=ROOT).returncode


if __name__ == "__main__":
    sys.stdout.reconfigure(encoding="utf-8"); sys.exit(main())
