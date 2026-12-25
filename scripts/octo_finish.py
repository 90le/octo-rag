#!/usr/bin/env python3
"""Preview or safely clean merged local topic branches without touching remotes or worktrees."""
from __future__ import annotations

import argparse, hashlib, json, os, re, subprocess, sys
from collections import defaultdict
from pathlib import Path

ROOT = Path(__file__).resolve().parents[1]
MAIN, ORIGIN = "refs/heads/main", "refs/remotes/origin/main"
TOPICS = ("feat/", "fix/", "docs/", "style/", "perf/", "refactor/", "test/", "ci/", "chore/", "codex/")


def git(*args, empty_ok=False):
    proc = subprocess.run(["git", "--no-replace-objects", *args], cwd=ROOT, capture_output=True, timeout=60, env={**os.environ, "GIT_TERMINAL_PROMPT": "0"})
    if proc.returncode and not (empty_ok and proc.returncode == 1):
        raise RuntimeError(f"git {args[0]} 失败，请检查仓库状态与 origin 配置")
    return proc.stdout.decode("utf-8").rstrip("\n")


def inventory(branch=None, expected=None, apply=False, recent=False):
    fmt = "%(refname)%00%(objectname)%00%(symref)%00%(if)%(worktreepath)%(then)used%(end)"
    snapshot = {r: (o, s, bool(u)) for row in git("for-each-ref", "--format=" + fmt, "refs/heads/", ORIGIN).split("\n") if row for r, o, s, u in [row.split("\0")]}
    if ORIGIN not in snapshot or snapshot[ORIGIN][1]:
        raise RuntimeError("未找到直接引用 origin/main，请先 git fetch origin main")
    base = snapshot[ORIGIN][0]
    if apply:
        if git("symbolic-ref", "-q", "HEAD", empty_ok=True) != MAIN or snapshot.get(MAIN, ())[:2] != (base, ""):
            raise RuntimeError("执行前请切换到 main 并将其快进至 origin/main")
        if git("ls-remote", "--exit-code", "--refs", "origin", MAIN) != f"{base}\t{MAIN}":
            raise RuntimeError("远端 main 已变化，请重新获取后快进本地 main")
    if branch is not None and "refs/heads/" + branch not in snapshot:
        raise RuntimeError("未找到指定的本地分支")
    config = defaultdict(list)
    for scope, item in zip((f := git("config", "--null", "--show-scope", "--get-regexp", r"^branch\.", empty_ok=True).split("\0")[:-1])[::2], f[1::2]):
        k, _, v = item.partition("\n"); b, _, opt = k.removeprefix("branch.").rpartition("."); config[b].append((scope, opt, v))
    merged = set(git("for-each-ref", "--merged=" + base, "--format=%(objectname)", "refs/heads/").split())
    aliases, candidates, fresh = {s for _, s, _ in snapshot.values() if s}, {}, set()
    if recent:
        old = git("rev-parse", "--verify", "ORIG_HEAD^{commit}"); git("merge-base", "--is-ancestor", old, base)
        fresh = {r[1] for l in git("log", "--first-parent", "--merges", "--format=%P", f"{old}..{base}").splitlines() if len(r := l.split()) == 2}
    print(f"origin/main {base}" + ("（已核实远端）" if apply else "（本地快照，仅预览）"))
    for ref, (oid, sym, held) in snapshot.items():
        if not ref.startswith("refs/heads/"): continue
        name = ref.removeprefix("refs/heads/")
        if (branch is not None and name != branch) or (recent and (oid not in fresh or ("local", "merge", ref) not in config[name])): continue
        normal = any(sorted(config[name]) == [("local", "merge", r), ("local", "remote", "origin")] for r in (MAIN, ref))
        reason = ("保护分支或非主题分支" if not name.startswith(TOPICS) else "提交号与预期不符" if expected and expected != oid
                  else "工作树占用" if held else "符号引用或被符号引用指向" if sym or ref in aliases
                  else "保留自定义分支配置" if config[name] and not normal else "未合入 origin/main" if oid not in merged else "")
        print(f"跳过 {name} {oid}  {reason}" if reason else f"可清理 {name} {oid}")
        if not reason: candidates[name] = (oid, config[name])
    return base, candidates


def main(argv=None):
    p = argparse.ArgumentParser(description=__doc__, allow_abbrev=False)
    s = p.add_mutually_exclusive_group()
    s.add_argument("--branch"); s.add_argument("--all-merged", action="store_true"); s.add_argument("--after-merge", action="store_true")
    p.add_argument("--expect"); p.add_argument("--expect-plan"); p.add_argument("--apply", action="store_true")
    args = p.parse_args(argv)
    if args.expect is not None and (not args.branch or not re.fullmatch(r"[0-9a-f]{40}([0-9a-f]{24})?", args.expect)): p.error("--expect 需要指定 --branch 和完整提交号")
    if args.apply and not (args.all_merged or args.after_merge or (args.branch and args.expect)): p.error("执行时请指定 --branch <分支> --expect <完整提交号> 或 --all-merged / --after-merge")
    if args.expect_plan is not None and (not args.all_merged or not re.fullmatch("[0-9a-f]{64}", args.expect_plan)): p.error("--expect-plan 仅接受 --all-merged 预览的完整摘要")
    if args.apply and args.all_merged and not args.expect_plan: p.error("批量清理前请用 --all-merged 预览，再提供 --expect-plan <摘要>")
    try:
        if Path(git("rev-parse", "--show-toplevel")).resolve() != ROOT: raise RuntimeError("未在脚本所属工作树中找到 Git 仓库")
        base, entries = inventory(args.branch, args.expect, args.apply, args.after_merge)
        if args.all_merged:
            token = hashlib.sha256(json.dumps([base, entries], sort_keys=True, separators=(",", ":")).encode()).hexdigest()
            if args.expect_plan and token != args.expect_plan: raise RuntimeError("主线或清单已变化，请重新预览")
            if not args.apply: print(f"批量清单 --expect-plan {token}")
        if args.apply:
            for name, (oid, before) in entries.items():
                git("update-ref", "-d", f"refs/heads/{name}", oid); print(f"已清理 {name} {oid}")
                for _, key, value in before: git("config", "--local", "--fixed-value", "--unset-all", f"branch.{name}.{key}", value)
        print(f"{'已清理' if args.apply else '预览可清理'} {len(entries)} 个本地主题分支")
        return 1 if args.branch and not entries else 0
    except (OSError, RuntimeError, ValueError, subprocess.TimeoutExpired) as exc:
        print(f"收尾未完成，{exc}", file=sys.stderr); return 1


if __name__ == "__main__":
    sys.stdout.reconfigure(encoding="utf-8"); sys.stderr.reconfigure(encoding="utf-8"); sys.exit(main())
