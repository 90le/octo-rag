#!/usr/bin/env python3
"""Preview or retire merged local Octo topic branches, never remote refs or worktrees."""
from __future__ import annotations

import argparse
import os
import re
import subprocess
import sys
from collections import defaultdict
from contextlib import contextmanager
from pathlib import Path

ROOT = Path(__file__).resolve().parents[1]
MAIN = "refs/heads/main"
ORIGIN = "refs/remotes/origin/main"
TOPICS = ("feat/", "fix/", "docs/", "style/", "perf/", "refactor/", "test/", "ci/", "chore/", "codex/")
GIT = ["git", "--no-replace-objects"]


def git(*args, empty_ok=False):
    proc = subprocess.run(
        [*GIT, *args], cwd=ROOT, capture_output=True, timeout=60,
        env={**os.environ, "GIT_TERMINAL_PROMPT": "0"},
    )
    if proc.returncode and not (empty_ok and proc.returncode == 1):
        # In particular, ls-remote errors may contain private URLs.
        raise RuntimeError(f"git {args[0]} 失败，请检查仓库状态与 origin 配置")
    return proc.stdout.decode("utf-8").rstrip("\n")


def operation_branches():
    """A rebase or bisect detaches HEAD but the original branch remains in use."""
    common = Path(git("rev-parse", "--path-format=absolute", "--git-common-dir"))
    linked = common / "worktrees"
    areas = [common]
    if linked.is_dir():
        areas += [entry for entry in linked.iterdir() if entry.is_dir()]
    claimed = set()
    for area in areas:
        for name in ("rebase-merge/head-name", "rebase-apply/head-name", "rebase-merge/update-refs", "BISECT_START"):
            try:
                lines = (area / name).read_text(encoding="utf-8").splitlines()
            except FileNotFoundError:
                continue
            for line in lines:
                if line.startswith("refs/heads/"):
                    claimed.add(line)
                elif name == "BISECT_START":
                    claimed.add("refs/heads/" + line)
    return claimed


def refs():
    # A boolean, rather than a path, keeps arbitrary worktree paths out of the output.
    fmt = "%(refname)%00%(objectname)%00%(symref)%00%(if)%(worktreepath)%(then)used%(end)"
    claimed = operation_branches()
    result = {}
    for row in git("for-each-ref", "--format=" + fmt, "refs/heads/", ORIGIN).split("\n"):
        if row:
            ref, oid, symref, used = row.split("\0")
            result[ref] = (oid, symref, bool(used) or ref in claimed)
    return result


def settings():
    """Read all branch settings once. Keep branches with any custom configuration."""
    config = defaultdict(list)
    raw = git("config", "--null", "--show-scope", "--get-regexp", r"^branch\.", empty_ok=True)
    fields = raw.split("\0")[:-1]
    for scope, item in zip(fields[::2], fields[1::2]):
        key, _, value = item.partition("\n")
        branch, _, option = key.removeprefix("branch.").rpartition(".")
        config[branch].append((scope, option, value))
    return config


def normal_tracking(branch, options):
    return any(
        sorted(options) == [("local", "merge", ref), ("local", "remote", "origin")]
        for ref in (MAIN, "refs/heads/" + branch)
    )


def check_main(snapshot, online=False):
    if ORIGIN not in snapshot or snapshot[ORIGIN][1]:
        raise RuntimeError("未找到直接引用 origin/main，请先 git fetch origin main")
    base = snapshot[ORIGIN][0]
    if online:
        if (
            git("symbolic-ref", "-q", "HEAD", empty_ok=True) != MAIN
            or snapshot.get(MAIN, ())[:2] != (base, "")
        ):
            raise RuntimeError("执行前请切换到 main 并将其快进至 origin/main")
        if git("ls-remote", "--exit-code", "--refs", "origin", MAIN) != f"{base}\t{MAIN}":
            raise RuntimeError("远端 main 已变化，请重新获取后快进本地 main")
    return base


def recent_heads(base):
    """Select only second parents introduced by this fast-forward of main."""
    old = git("rev-parse", "--verify", "ORIG_HEAD^{commit}")
    git("merge-base", "--is-ancestor", old, base)
    parents = git("log", "--first-parent", "--merges", "--format=%P", f"{old}..{base}")
    return {row[1] for line in parents.splitlines() if len(row := line.split()) == 2}


def inventory(branch=None, expected=None, apply=False, recent=False):
    snapshot = refs()
    base = check_main(snapshot, online=apply)
    if branch is not None and "refs/heads/" + branch not in snapshot:
        raise RuntimeError("未找到指定的本地分支")
    # Compare exact OIDs, not just branch names, across these two snapshots.
    merged = set(git("for-each-ref", "--merged=" + base, "--format=%(objectname)", "refs/heads/").split())
    aliases = {symref for _, symref, _ in snapshot.values() if symref}
    config = settings()
    fresh = recent_heads(base) if recent else set()
    candidates = {}
    print(f"origin/main {base}" + ("（已核实远端）" if apply else "（本地快照，仅预览）"))
    for ref, (oid, symref, held) in snapshot.items():
        if not ref.startswith("refs/heads/"):
            continue
        name = ref.removeprefix("refs/heads/")
        if branch is not None and name != branch:
            continue
        # A post-merge hook should never collect old branches or local-only
        # bookmarks. Only consider a pushed topic with a matching new PR tip.
        if recent and (oid not in fresh or ("local", "merge", ref) not in config[name]):
            continue
        reason = ""
        if not name.startswith(TOPICS):
            reason = "保护分支或非主题分支"
        elif expected and expected != oid:
            reason = "提交号与预期不符"
        elif held:
            reason = "工作树占用"
        elif symref or ref in aliases:
            reason = "符号引用或被符号引用指向"
        elif config[name] and not normal_tracking(name, config[name]):
            reason = "保留自定义分支配置"
        elif oid not in merged:
            reason = "未合入 origin/main"
        if reason:
            print(f"跳过 {name} {oid}  {reason}")
        else:
            candidates[name] = (oid, config[name])
            print(f"可清理 {name} {oid}")
    return base, candidates


@contextmanager
def prepared(commands):
    """Compare and lock every expected ref in one Git transaction. EOF aborts it."""
    payload = ("start\0" + "".join(commands) + "prepare\0").encode()
    with subprocess.Popen(
        [*GIT, "update-ref", "--no-deref", "--stdin", "-z"], cwd=ROOT,
        stdin=subprocess.PIPE, stdout=subprocess.PIPE, stderr=subprocess.DEVNULL,
    ) as proc:
        proc.stdin.write(payload)
        proc.stdin.flush()
        if proc.stdout.readline() != b"start: ok\n" or proc.stdout.readline() != b"prepare: ok\n":
            raise RuntimeError("无法锁定引用，分支可能已移动或被占用，请重新预览")
        yield
        proc.stdin.write(b"commit\0")
        proc.stdin.close()
        if proc.wait() != 0:
            raise RuntimeError("Git 引用事务失败，请重新核对本地分支")


def retire(base, candidates):
    # git branch -d cannot take an expected old OID. Check ancestry above and
    # insist on those same tips plus both main refs when acquiring Git's locks.
    commands = [f"verify {ref}\0{base}\0" for ref in (MAIN, ORIGIN)]
    commands.extend(f"delete refs/heads/{name}\0{oid}\0" for name, (oid, _) in candidates.items())
    with prepared(commands):
        snapshot = refs()
        aliases = {target for _, target, _ in snapshot.values()}
        config = settings()
        if (
            git("symbolic-ref", "-q", "HEAD", empty_ok=True) != MAIN
            or any(snapshot.get(ref, ())[:2] != (base, "") for ref in (MAIN, ORIGIN))
        ):
            raise RuntimeError("当前分支或主线引用已改变，请重新预览")
        for name, (oid, before) in candidates.items():
            ref = "refs/heads/" + name
            if snapshot.get(ref) != (oid, "", False) or ref in aliases or before != config[name]:
                raise RuntimeError(f"{name} 状态或工作树占用已变化，整批取消")
    for name, (oid, _) in candidates.items():
        print(f"已清理 {name} {oid}")

    tracked = {name: opts for name, (_, opts) in candidates.items() if opts}
    if not tracked:
        return
    # update-ref leaves branch.* behind. Do not touch a recreated branch, a
    # changed tracking destination or user preferences. Lock absence first.
    try:
        with prepared([f"verify refs/heads/{name}\0{'0' * len(base)}\0" for name in tracked]):
            current = settings()
            for name, before in tracked.items():
                if current[name] != before:
                    raise RuntimeError("分支设置已变化")
                for _, key, value in before:
                    git("config", "--local", "--fixed-value", "--unset-all", f"branch.{name}.{key}", value)
    except (OSError, RuntimeError, ValueError, subprocess.TimeoutExpired) as exc:
        raise RuntimeError("本地分支已清理，跟踪配置发生变化或写入失败，请核对 git config") from exc


def main(argv=None):
    parser = argparse.ArgumentParser(
        description="预览已合并的 Octo 本地主题分支，也可按完整提交号清理。不会删除工作树或远端分支。",
        allow_abbrev=False,
    )
    scope = parser.add_mutually_exclusive_group()
    scope.add_argument("--branch", help="本次已合并的本地主题分支")
    scope.add_argument("--all-merged", action="store_true", help="全部符合条件的已合并本地主题分支")
    scope.add_argument("--after-merge", action="store_true", help="仅此次 main 快进引入的同名跟踪分支")
    parser.add_argument("--expect", help="指定分支的完整 PR head 提交号")
    parser.add_argument("--apply", action="store_true", help="核对远端 main 后执行，默认仅预览")
    args = parser.parse_args(argv)
    if args.expect is not None and (
        not args.branch or not re.fullmatch(r"[0-9a-f]{40}([0-9a-f]{24})?", args.expect)
    ):
        parser.error("--expect 需要指定 --branch 和完整提交号")
    if args.apply and not (args.all_merged or args.after_merge or (args.branch and args.expect)):
        parser.error("执行时请指定 --branch <分支> --expect <完整提交号> 或 --all-merged / --after-merge")
    try:
        if Path(git("rev-parse", "--show-toplevel")).resolve() != ROOT:
            raise RuntimeError("未在脚本所属工作树中找到 Git 仓库")
        base, entries = inventory(args.branch, args.expect, args.apply, args.after_merge)
        if args.apply and entries:
            retire(base, entries)
        print(f"{'已清理' if args.apply else '预览可清理'} {len(entries)} 个本地主题分支")
        return 1 if args.branch and not entries else 0
    except (OSError, RuntimeError, ValueError, subprocess.TimeoutExpired) as exc:
        print(f"收尾未完成，{exc}", file=sys.stderr)
        return 1


if __name__ == "__main__":
    sys.stdout.reconfigure(encoding="utf-8")
    sys.stderr.reconfigure(encoding="utf-8")
    sys.exit(main())
