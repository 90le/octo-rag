#!/usr/bin/env python3
"""Classify upstream paths and optionally preview independent three-way picks.

    python3 scripts/upstream_touch.py <commit> [<commit> ...]
    python3 scripts/upstream_touch.py v0.9.0..v0.9.1
    python3 scripts/upstream_touch.py --local origin/main --preview --json <commit> ...

All revisions must already be local. A..B means the net change from A to B.
Every preview starts at the same target. See docs/workflow/upstream.md.
"""
from __future__ import annotations

import argparse
from collections import Counter, defaultdict
import json
import os
from pathlib import Path
import re
import subprocess
import sys
import tempfile

ROOT = Path(__file__).resolve().parents[1]
if __name__ == "__main__":
    sys.dont_write_bytecode = True  # Keep even an untracked scripts/__pycache__ out of the checkout.
sys.path.insert(0, str(Path(__file__).resolve().parent))
from check_octo_identity import pinned_paths  # noqa: E402

DEFAULT_BASELINE = "v0.8.3"
LIMIT = 15  # paths listed per class unless --all

CLASSES = [
    ("identity", "产品身份，保留 Octo 一侧"),
    ("migration", "迁移，重新编号到 Octo 的下一个号"),
    ("workflow", "CI 配置，保留 fork 的守卫和工作流"),
    ("fork-owned", "fork 专属配置或根文件，保留 Octo 的版本"),
    ("octo-modified", "Octo 改过的上游文件，复核两边的改动"),
    ("octo-removed", "Octo 已删除的文件，核对删除原因"),
    ("octo-only", "Octo 新增的路径，核对是否有重复实现"),
    ("untouched", "目标与分类基线相同"),
]

# Root files upstream also owns but that describe this fork now.
FORK_OWNED_ROOT_FILES = {
    "AGENTS.md", "CHANGELOG.md", "LICENSE", "README.md", "SECURITY.md", "THIRD_PARTY_NOTICES.md", "VERSION",
    ".env.example", ".gitattributes", ".gitignore", ".golangci.yml", "Makefile",
    "docker-compose.dev.yml", "docker-compose.yml", "go.mod", "go.sum",
}

MIGRATION_NUMBER = re.compile(r"^migrations/(?:versioned|sqlite|mysql)/(\d{6})_")
OID = re.compile(r"(?:[0-9a-f]{40}|[0-9a-f]{64})")
LABELS = {"clean": "可直接合并", "conflict": "存在冲突", "unchanged": "合并后文件树不变", "unknown": "无法判定"}


def git(*args, stdin=None, repo=None, attrs=None, allow_conflicts=False):
    # A caller may be inside a hook. Never inherit a foreign index, work tree,
    # object directory, or command-line config. Partial clones must stay offline.
    env = {k: v for k, v in os.environ.items() if not k.startswith("GIT_")}
    env.update(GIT_NO_LAZY_FETCH="1", GIT_ALLOW_PROTOCOL="", GIT_OPTIONAL_LOCKS="0",
               GIT_NO_REPLACE_OBJECTS="1", GIT_TERMINAL_PROMPT="0")
    if repo is not None:
        env.update(GIT_CONFIG_NOSYSTEM="1", GIT_CONFIG_GLOBAL=os.devnull, GIT_ATTR_NOSYSTEM="1")
    if attrs:
        env["GIT_ATTR_SOURCE"] = attrs
    result = subprocess.run(
        ["git", *args], cwd=repo or ROOT, env=env, capture_output=True,
        input=stdin.encode("utf-8") if stdin is not None else None,
    )
    if result.returncode and not (allow_conflicts and result.returncode == 1):
        detail = result.stderr.decode("utf-8", "replace").strip().splitlines()
        raise ValueError(f"git {args[0]} 失败，{detail[0] if detail else result.returncode}")
    # Avoid universal newline conversion in NUL-delimited filenames.
    data = result.stdout.decode("utf-8", "surrogateescape")
    return (result.returncode, data) if allow_conflicts else data


def resolve_commits(refs):
    """Resolve every distinct name once, including abbreviated IDs and tags."""
    refs = list(dict.fromkeys(refs))
    if any(not ref or "\n" in ref or "\r" in ref for ref in refs):
        raise ValueError("请提供非空提交号或完整 A..B 范围")
    output = git("cat-file", "--buffer", "--batch-check=%(objectname) %(objecttype)",
                 stdin="".join(f"{ref}^{{commit}}\n" for ref in refs))
    lines = output.splitlines()
    if len(lines) != len(refs):
        raise ValueError("Git 返回的提交数量不完整")
    result = {}
    for ref, line in zip(refs, lines):
        sha, _, kind = line.partition(" ")
        if not OID.fullmatch(sha) or kind != "commit":
            raise ValueError(f"找不到本地提交 {ref}，请核对引用并事先获取所需对象")
        result[ref] = sha
    return result


def commit_info(shas):
    shas = list(dict.fromkeys(shas))
    output = git("log", "--no-walk=unsorted", "--stdin", "--no-notes", "--no-show-signature", "--no-color",
                 "--encoding=UTF-8", "-z", "--format=%H%x00%T%x00%P%x00%cs%x00%s", stdin="\n".join(shas) + "\n")
    fields = output.removesuffix("\0").split("\0")
    if len(fields) != len(shas) * 5:
        raise ValueError("Git 返回的提交信息不完整")
    result = {}
    for i in range(0, len(fields), 5):
        sha, tree, parents, date, subject = fields[i:i + 5]
        result[sha] = {"sha": sha, "tree": tree, "parents": parents.split(), "date": date, "subject": subject}
    if set(result) != set(shas):
        raise ValueError("Git 返回的提交与请求不符")
    return result


def path_deltas(pairs):
    """Collect status/path pairs, even for empty changes and repeated range tips."""
    # diff-tree --stdin can override a commit's parents for later input lines.
    # Request real roots first and give every other comparison an explicit base.
    pairs = sorted(dict.fromkeys(pairs), key=lambda pair: pair[0] is not None)
    lines = "".join(f"{tip} {base}\n" if base else f"{tip}\n" for base, tip in pairs)
    data = git("diff-tree", "--stdin", "--root", "--always", "-r", "--no-abbrev-commit", "--no-renames",
               "--no-ext-diff", "--no-textconv", "--ignore-submodules=none", "--name-status", "-z", stdin=lines)
    fields = data.removesuffix("\0").split("\0")
    changes = {}
    pos = 0
    for base, tip in pairs:
        if pos >= len(fields) or fields[pos] != tip:
            raise ValueError(f"无法核对 {tip} 的改动")
        pos += 1
        paths = {}
        while pos + 1 < len(fields) and len(fields[pos]) == 1:
            paths[fields[pos + 1]] = fields[pos]
            pos += 2
        changes[base, tip] = paths
    if pos != len(fields):
        raise ValueError("无法解析 git diff-tree 的路径")
    return changes


def classify(path, delta, pinned, owned=FORK_OWNED_ROOT_FILES):
    if path in pinned:
        return "identity"
    if MIGRATION_NUMBER.match(path):
        return "migration"
    if path.startswith(".github/workflows/"):
        return "workflow"
    if path in owned:
        return "fork-owned"
    status = delta.get(path)
    if status == "A":
        return "octo-only"
    if status in ("M", "T"):
        return "octo-modified"
    if status == "D":
        return "octo-removed"
    return "untouched"


def merge_results(output, pairs, local_tree):
    # With --stdin, the success bit is 1 for clean and 0 for conflicts.
    # --no-messages omits free-form diagnostics that would look like filenames.
    records = output.removesuffix("\0\0").split("\0\0")
    if not output.endswith("\0\0") or len(records) != len(pairs):
        raise ValueError("git merge-tree 返回的预演结果数量不完整")
    results = {}
    for pair, record in zip(pairs, records):
        fields = record.split("\0")
        if (len(fields) < 2 or fields[0] not in ("0", "1") or not OID.fullmatch(fields[1])
                or len(fields[1]) != len(local_tree)):
            raise ValueError("无法解析 git merge-tree 的预演结果")
        clean, tree, *conflicts = fields
        if clean == "1" and conflicts:
            raise ValueError("git merge-tree 的合并状态与冲突路径不符")
        status = "conflict"
        if clean == "1":
            status = "unchanged" if tree == local_tree else "clean"
        results[pair] = {"status": status, "conflicts": conflicts}
    return results


def preview(pairs, local, local_tree):
    """Write all merge results to a disposable bare repo with a read-only alternate."""
    pairs = list(dict.fromkeys(pairs))
    if not pairs:
        return {}
    try:
        objects = git("rev-parse", "--path-format=absolute", "--git-path", "objects").rstrip("\n")
        if "\n" in objects or not Path(objects).is_absolute():
            raise ValueError("无法确定本地 Git 对象目录")
        with tempfile.TemporaryDirectory(prefix="octo-preview-") as tmp:
            # No checked-out files, user index, custom merge drivers or hooks.
            fmt = "sha256" if len(local) == 64 else "sha1"
            git("init", "--quiet", "--bare", "--template=", f"--object-format={fmt}", repo=tmp)
            (Path(tmp) / "objects/info/alternates").write_bytes(os.fsencode(objects) + b"\n")
            args = ("merge-tree", "--write-tree", "--name-only", "--no-messages", "-z")
            if len(pairs) == 1:
                base, tip = pairs[0]
                rc, raw = git(*args, f"--merge-base={base}", local, tip, repo=tmp, attrs=local, allow_conflicts=True)
                output = f"{1 - rc}\0{raw}\0"
            else:
                # This is the per-line --merge-base form. Never infer a base
                # from the histories of the two diverged repositories.
                lines = "".join(f"{base} -- {local} {tip}\n" for base, tip in pairs)
                output = git(*args, "--stdin", repo=tmp, attrs=local, stdin=lines)
            return merge_results(output, pairs, local_tree)
    except (OSError, ValueError) as exc:
        reason = f"三方预演失败，请检查 Git 对显式合并基线的支持和本地对象。{exc}"
        return {pair: {"status": "unknown", "reason": reason} for pair in pairs}


def report(args):
    specs = [rev.split("..") for rev in args.revisions]
    if any(len(parts) > 2 or "..." in rev for parts, rev in zip(specs, args.revisions)):
        raise ValueError("范围请使用 A..B 表示从 A 到 B 的净变化")
    refs = resolve_commits([args.baseline, args.local, *(ref for parts in specs for ref in parts)])
    baseline, local = refs[args.baseline], refs[args.local]
    info = commit_info([local, *(refs[parts[-1]] for parts in specs)])
    entries = []
    pairs = [(baseline, local)]
    for rev, parts in zip(args.revisions, specs):
        tip = refs[parts[-1]]
        parents = info[tip]["parents"]
        bases = [refs[parts[0]]] if len(parts) == 2 else parents
        base = bases[0] if len(bases) == 1 else None
        pairs.extend((parent, tip) for parent in bases or [None])
        entries.append({"revision": rev, "base": base, **info[tip]})

    changes = path_deltas(pairs)
    delta = changes[baseline, local]
    pinned = pinned_paths(group="identity")
    owned = FORK_OWNED_ROOT_FILES | pinned_paths(group="fork")

    def grouped(paths):
        groups = defaultdict(list)
        for path in sorted(set(paths)):
            groups[classify(path, delta, pinned, owned)].append(path)
        return dict(groups)

    local_tree = info[local]["tree"]
    results = {}
    if args.preview:
        candidates = [(entry["base"], entry["sha"]) for entry in entries if entry["base"]]
        results = preview(candidates, local, local_tree)

    counts = Counter()
    for entry in entries:
        base, tip = entry["base"], entry["sha"]
        bases = [base] if base else entry["parents"] or [None]
        entry["groups"] = grouped(path for parent in bases for path in changes[parent, tip])
        if not args.preview:
            continue
        if base:
            result = results[base, tip]
        else:
            reason = "多父提交，请明确使用父提交..目标提交" if entry["parents"] else "缺少父提交，可能为根提交或浅克隆边界"
            result = {"status": "unknown", "reason": reason}
        if result.get("conflicts"):
            result["conflict_groups"] = grouped(result["conflicts"])
        counts[result["status"]] += 1
        entry["preview"] = result

    return {"baseline": baseline, "local_tip": local, "local_tree": local_tree,
            "octo_changed": sum(status != "D" for status in delta.values()),
            "counts": dict(counts), "revisions": entries}


def show(data, args):
    if args.preview:
        print(f"预演目标 {data['local_tip']}，每项独立对照")
    for entry in data["revisions"]:
        short = entry["sha"][:9]
        if ".." in entry["revision"]:
            short = entry["base"][:9] + ".." + short
        groups = entry["groups"]
        size = sum(map(len, groups.values()))
        print(f"== {short}  {entry['date']}  {entry['subject'][:90]}")
        print(f"   {size} 个路径；Octo 自 {args.baseline} 起新增或改过 {data['octo_changed']} 个路径")
        if args.preview:
            result = entry["preview"]
            status = result["status"]
            conflicts = result.get("conflicts", [])
            note = f"，{len(conflicts)} 个冲突路径" if status == "conflict" else ""
            print(f"   {status}  {LABELS[status]}{note} {result.get('reason', '')}".rstrip())
            if not args.quiet:
                for name, paths in result.get("conflict_groups", {}).items():
                    for path in paths:
                        print(f"       ! {name}  {path}")
        for name, hint in CLASSES:
            members = groups.get(name, [])
            if not members:
                continue
            print(f"   {name:14} {len(members):5}   {hint}")
            if (name == "untouched" and not args.all) or args.quiet:
                continue
            shown = members if args.all else members[:LIMIT]
            for path in shown:
                number = MIGRATION_NUMBER.match(path)
                suffix = f"   (上游编号 {number.group(1)})" if number else ""
                print(f"       {path}{suffix}")
            if len(members) > len(shown):
                print(f"       … 还有 {len(members) - len(shown)} 个，加 --all 查看")
        print("   下一步见 docs/workflow/upstream.md")


def main():
    parser = argparse.ArgumentParser(description="只读核对上游涉及的路径，使用本地已有的 Git 对象。")
    parser.add_argument("revisions", nargs="*", help="提交、分支、标签，或 A..B 范围")
    parser.add_argument("--stdin", action="store_true", help="从标准输入追加候选，每行一个提交或范围")
    parser.add_argument("--baseline", default=DEFAULT_BASELINE, help=f"上游基线标签（默认 {DEFAULT_BASELINE}）")
    parser.add_argument("--local", default="HEAD", help="用作分类和三方预演目标的本地提交（默认 HEAD）")
    parser.add_argument("--all", action="store_true", help="列出每一个路径，默认每类只列前 %d 个" % LIMIT)
    parser.add_argument("--quiet", action="store_true", help="每个修订只打印分类计数和预演结论")
    parser.add_argument("--preview", action="store_true", help="按源父提交或范围起点三方预演，冲突退出 1，无法判定退出 2")
    parser.add_argument("--json", action="store_true", help="输出固定提交号、完整路径分类和所选预演结果")
    args = parser.parse_args()
    try:
        if args.stdin:
            lines = sys.stdin.buffer.read().decode("utf-8-sig").splitlines()
            args.revisions.extend(line.strip() for line in lines if line.strip())
        if not args.revisions:
            raise ValueError("请提供至少一个提交或范围")
        data = report(args)
    except (ValueError, OSError) as exc:
        if args.json:
            print(json.dumps({"error": str(exc)}, ensure_ascii=False))
        else:
            print(exc, file=sys.stderr)
        return 2
    if args.json:
        print(json.dumps(data, ensure_ascii=False))
    else:
        show(data, args)
    if data["counts"].get("unknown"):
        return 2
    return 1 if data["counts"].get("conflict") else 0


if __name__ == "__main__":
    sys.stdout.reconfigure(encoding="utf-8", errors="backslashreplace")
    sys.stderr.reconfigure(encoding="utf-8", errors="backslashreplace")
    sys.exit(main())
