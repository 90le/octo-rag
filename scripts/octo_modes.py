#!/usr/bin/env python3
"""按 Git 树检查构建权限，可在新 tar 中恢复文件模式，不修改工作区或解包目录。"""
from __future__ import annotations

import argparse
import json
import os
from pathlib import Path
import stat
import subprocess
import sys

ROOT = Path(__file__).resolve().parents[1]
EXECUTABLES = {
    "deploy/octo/release-clean.sh", "scripts/docker-entrypoint.sh",
    "scripts/build_browserskill.sh", "docreader/scripts/generate_proto.sh",
}
RESOURCES = {
    "docreader/__main__.py", "docreader/container_entrypoint.py",
    "docreader/pyproject.toml", "docreader/uv.lock",
    "docker/docreader-imagemagick-policy.xml", "config/config.yaml",
}


def git(*args, output=subprocess.PIPE):
    return subprocess.run(["git", *args], cwd=ROOT, check=True, stdout=output).stdout


def tree_modes(ref):
    sha = git("rev-parse", "--verify", "--end-of-options", ref + "^{commit}").decode().strip()
    modes = {}
    for entry in git("ls-tree", "-r", "-z", sha).decode().split("\0"):
        if not entry:
            continue
        meta, name = entry.split("\t", 1)
        mode = meta.split()[0]
        if mode not in ("100644", "100755"):
            raise ValueError(f"需要复核链接或子模块 {name}")
        modes[name] = int(mode[-3:], 8)
    return sha, modes


def check_tree(modes):
    problems = []
    for name in sorted(EXECUTABLES | RESOURCES):
        if name not in modes:
            problems.append(f"{name} 缺失")
        elif name in EXECUTABLES and modes[name] != 0o755:
            problems.append(f"{name} Git 可执行位缺失")
    return problems


def check_unpacked(root, modes):
    """Check the image COPY inputs as an unrelated uid/gid, including traversal."""
    problems = []
    seen = set()
    blocked = set()
    for name, mode in modes.items():
        path = Path(name)
        # The checkout root itself is not copied by Docker.
        for item in [*reversed(path.parents[:-1]), path]:
            if item in blocked:
                break
            if item in seen:
                continue
            seen.add(item)
            directory = item != path
            expected = 0o755 if directory else mode
            try:
                info = (root / item).lstat()
            except OSError:
                problems.append(f"{item} 缺失或不可访问")
                blocked.add(item)
                break
            actual = stat.S_IMODE(info.st_mode)
            if not (stat.S_ISDIR if directory else stat.S_ISREG)(info.st_mode):
                problems.append(f"{item} 不是预期的普通文件或目录")
                blocked.add(item)
                break
            if actual & 0o555 != expected & 0o555:
                problems.append(f"{item} 读/执行位异常 {actual:04o}，预期 {expected:04o}")
    return problems


def export_tree(sha, target):
    # Use the pinned commit, not files from a dirty checkout. Git restores the
    # executable bits; the explicit archive mask avoids host/user Git settings.
    with target.open("xb") as output:
        try:
            git("-c", "tar.umask=0022", "archive", "--format=tar", sha, output=output)
        except BaseException:
            output.close()
            target.unlink()
            raise


def main(argv=None):
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--tree", default="HEAD", help="已提交的 Git 引用，默认 HEAD")
    options = parser.add_mutually_exclusive_group()
    options.add_argument("--root", type=Path, help="核对完整 POSIX 解包目录，不修改内容")
    options.add_argument("--export", type=Path, help="只从指定提交创建新 tar，不覆盖已有文件")
    parser.add_argument("--json", action="store_true")
    args = parser.parse_args(argv)
    try:
        sha, modes = tree_modes(args.tree)
        problems = check_tree(modes)
        if args.root:
            if os.name != "posix":
                raise ValueError("--root 需要 POSIX 文件系统，Windows 只能核对 Git 树或导出 tar")
            problems += check_unpacked(args.root, modes)
        if args.export and not problems:
            export_tree(sha, args.export)
    except (ValueError, OSError, subprocess.CalledProcessError) as exc:
        print(json.dumps({"error": str(exc)}, ensure_ascii=False) if args.json else str(exc))
        return 2
    data = {"commit": sha, "files": len(modes), "executables": sum(v == 0o755 for v in modes.values()),
            "unpacked_checked": bool(args.root), "problems": problems}
    if args.json:
        print(json.dumps(data, ensure_ascii=False))
    else:
        print(f"Git {sha}，文件 {len(modes)}，可执行 {data['executables']}，问题 {len(problems)}")
        for message in problems:
            print(message)
    return int(bool(problems))


if __name__ == "__main__":
    sys.stdout.reconfigure(encoding="utf-8")
    sys.exit(main())
