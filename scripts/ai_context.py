#!/usr/bin/env python3
"""Live, zero-hallucination repository context and impact analyzer for AI agents.

Usage (pure Python stdlib, read-only):
    python3 scripts/ai_context.py --summary
    python3 scripts/ai_context.py --migrations
    python3 scripts/ai_context.py --impact [path ...]
    python3 scripts/ai_context.py --summary --json
    python3 scripts/ai_context.py --handoff [--online] [--task T0001]
"""
from __future__ import annotations

import argparse
import fnmatch
import json
import os
import re
import subprocess
import sys
from pathlib import Path

if __package__:
    from . import octo_roadmap
else:
    import octo_roadmap

ROOT = Path(__file__).resolve().parents[1]

OCTO_DIRS = [
    "internal/im/octo",
    "internal/octobusiness",
    "internal/octointegration",
    "deploy/octo",
    "cmd/octo-mount-broker",
    "deploy/octo-mount-broker",
    "patches/octo",
    "tests/octo-agent-eval",
    ".agents/skills",
]

SUBSYSTEM_GUIDES = [
    ("root", "AGENTS.md"),
    ("cli", "cli/AGENTS.md"),
    ("frontend", "frontend/AGENTS.md"),
    ("docreader", "docreader/AGENTS.md"),
    ("octo-im", "internal/im/octo/AGENTS.md"),
]

UPSTREAM_ONLY_WORKFLOWS = {"docker-image.yml", "go-lint-cache.yml", "release-lite.yml"}


def _git(*args: str, required: bool = False) -> str:
    env = dict(os.environ, GIT_OPTIONAL_LOCKS="0")
    res = subprocess.run(["git", "-C", str(ROOT), *args], capture_output=True, text=True, encoding="utf-8", env=env)
    if required and res.returncode != 0:
        raise SystemExit(f"git {args[0]} failed: {res.stderr.strip()}")
    return res.stdout if res.returncode == 0 else ""


def _read_text(path: Path) -> str:
    return path.read_text(encoding="utf-8", errors="replace").replace("\r\n", "\n")


def collect_migrations(root: Path = ROOT) -> dict:
    pg_nums = [
        int(m.group(1))
        for p in (root / "migrations/versioned").glob("*.up.sql")
        if (m := re.match(r"^(\d+)_", p.name))
    ]
    sqlite_nums = [
        int(m.group(1))
        for p in (root / "migrations/sqlite").glob("*.up.sql")
        if (m := re.match(r"^(\d+)_", p.name))
    ]
    pg_latest = max(pg_nums) if pg_nums else 0
    sqlite_latest = max(sqlite_nums) if sqlite_nums else 0

    expected_sqlite = None
    test_file = root / "internal/database/migration_sqlite_versioned_schema_test.go"
    if test_file.is_file():
        m = re.search(r"expectedSQLiteMigrationVersion\s*=\s*(\d+)", _read_text(test_file))
        if m:
            expected_sqlite = int(m.group(1))

    return {
        "pg_latest": pg_latest,
        "sqlite_latest": sqlite_latest,
        "next_pg": f"{pg_latest + 1:06d}",
        "next_sqlite": f"{sqlite_latest + 1:06d}",
        "expected_sqlite_test": expected_sqlite,
        "sqlite_aligned": expected_sqlite == sqlite_latest if expected_sqlite is not None else False,
        "pg_template": f"migrations/versioned/{pg_latest + 1:06d}_<name>.{{up,down}}.sql",
        "sqlite_template": f"migrations/sqlite/{sqlite_latest + 1:06d}_<name>.{{up,down}}.sql",
        "sync_files": [
            "internal/database/migration_sqlite_versioned_schema_test.go",
            "docs/ops/runbook.md",
        ],
    }


def collect_skills(root: Path = ROOT) -> list[dict[str, str]]:
    skills = []
    for path in sorted((root / ".agents/skills").glob("*/SKILL.md")):
        text = _read_text(path)
        name = path.parent.name
        desc = ""
        fm = re.match(r"^---\n(.*?)\n---", text, re.S)
        if fm:
            for line in fm.group(1).splitlines():
                if line.startswith("name:"):
                    name = line.split(":", 1)[1].strip().strip("'\"")
                elif line.startswith("description:"):
                    desc = line.split(":", 1)[1].strip().strip("'\"")
        skills.append({"name": name, "path": path.relative_to(root).as_posix(), "description": desc})
    return skills


def collect_summary(root: Path = ROOT, *, tasks=None) -> dict:
    try:
        roadmap = octo_roadmap.summary(octo_roadmap.load(root) if tasks is None else tasks)
    except (OSError, ValueError) as error:
        # Keep diagnostics available even when a merge left the ledger invalid.
        roadmap = {"error": str(error)}
    version_file = root / "VERSION"
    version = _read_text(version_file).strip() if version_file.is_file() else "unknown"
    branch = _git("rev-parse", "--abbrev-ref", "HEAD").strip() or "unknown"
    head = _git("rev-parse", "--short=9", "HEAD").strip() or "unknown"
    porcelain = [line for line in _git("status", "--porcelain").splitlines() if line.strip()]
    guides = [
        {"scope": scope, "path": rel, "exists": (root / rel).is_file()}
        for scope, rel in SUBSYSTEM_GUIDES
    ]
    return {
        "version": version,
        "git_branch": branch,
        "git_head": head,
        "dirty_count": len(porcelain),
        "roadmap": roadmap,
        "migrations": collect_migrations(root),
        "skills": collect_skills(root),
        "subsystem_guides": guides,
        "octo_dirs": [d for d in OCTO_DIRS if (root / d).is_dir()],
    }


def _match_glob(path: str, pattern: str) -> bool:
    """Match a POSIX repo path against a GitHub Actions path filter glob."""
    pat = pattern.strip().lstrip("/")
    if not pat:
        return False
    # Exact directory / wildcard equivalence for '**' in GitHub Actions
    # e.g. 'frontend/**' matches 'frontend/a' and 'frontend/a/b'; '**/*.go' matches 'a.go' and 'x/y.go'
    parts = [re.escape(seg) for seg in pat.split("/")]
    regex_parts = []
    for i, seg in enumerate(pat.split("/")):
        if seg == "**":
            if i == 0:
                regex_parts.append("(?:.*/)?")
            else:
                regex_parts.append("/.*")
        else:
            sub = re.escape(seg).replace(r"\*\*", ".*").replace(r"\*", "[^/]*").replace(r"\?", "[^/]")
            regex_parts.append(("/" if regex_parts and not regex_parts[-1].endswith("/") else "") + sub)
    regex = "^" + "".join(regex_parts) + "$"
    # Collapse '//' if any
    regex = regex.replace("(?:.*/)?/", "(?:.*/)?")
    if re.match(regex, path):
        return True
    # Fallback fnmatch for simple patterns without '**'
    return "**" not in pat and fnmatch.fnmatchcase(path, pat)


def _matches_pr_paths(paths: list[str], patterns: list[str], ignore_patterns: list[str]) -> bool:
    """Evaluate GitHub Actions pull_request paths / paths-ignore lists."""
    if ignore_patterns:
        for p in paths:
            if not any(_match_glob(p, ign) for ign in ignore_patterns):
                return True
        return False
    if not patterns:
        return True
    for p in paths:
        included = False
        for pat in patterns:
            if pat.startswith("!"):
                if _match_glob(p, pat[1:]):
                    included = False
            else:
                if _match_glob(p, pat):
                    included = True
        if included:
            return True
    return False


def parse_workflow_pr_trigger(text: str) -> dict | None:
    """Extract workflow name and pull_request path filters using stdlib line parsing."""
    name_m = re.search(r"^name:\s*(.+?)\s*$", text, re.M)
    wf_name = name_m.group(1).strip("'\"") if name_m else ""
    lines = text.splitlines()
    in_on = False
    in_pr = False
    in_paths = False
    in_ignore = False
    pr_paths: list[str] = []
    pr_ignore: list[str] = []
    has_pr = False

    for line in lines:
        stripped = line.strip()
        if not stripped or stripped.startswith("#"):
            continue
        indent = len(line) - len(line.lstrip(" "))
        if indent == 0:
            if re.match(r"^on:\s*(#.*)?$", line):
                in_on = True
                in_pr = in_paths = in_ignore = False
            else:
                if in_on:
                    break
            continue
        if not in_on:
            continue
        if indent == 2:
            in_paths = in_ignore = False
            if re.match(r"^pull_request:\s*(#.*)?$", stripped):
                has_pr = True
                in_pr = True
            else:
                in_pr = False
            continue
        if not in_pr:
            continue
        if indent == 4:
            if re.match(r"^paths:\s*\[.*\]", stripped):
                inner = stripped.split("[", 1)[1].rsplit("]", 1)[0]
                pr_paths.extend(s.strip().strip("'\"") for s in inner.split(",") if s.strip())
                in_paths = in_ignore = False
            elif re.match(r"^paths:\s*(#.*)?$", stripped):
                in_paths, in_ignore = True, False
            elif re.match(r"^paths-ignore:\s*(#.*)?$", stripped):
                in_ignore, in_paths = True, False
            else:
                in_paths = in_ignore = False
            continue
        if indent >= 6 and stripped.startswith("-"):
            val = stripped[1:].strip().split(" #", 1)[0].strip().strip("'\"")
            if in_paths:
                pr_paths.append(val)
            elif in_ignore:
                pr_ignore.append(val)

    if not has_pr:
        return None
    return {"name": wf_name, "paths": pr_paths, "paths_ignore": pr_ignore}


def detect_changed_paths(base: str = "origin/main") -> list[str]:
    """Include committed, staged and unstaged changes even during a follow-up fix."""
    paths = set()
    for cmd in (
        ("diff", "--name-only", "--no-renames", "-z", f"{base}...HEAD", "--"),
        ("diff", "--name-only", "--no-renames", "-z", "--cached"),
        ("diff", "--name-only", "--no-renames", "-z"),
        ("ls-files", "-z", "--others", "--exclude-standard"),
    ):
        paths.update(filter(None, _git(*cmd, required=True).split("\0")))
    return sorted(paths)


def collect_impact(paths: list[str], root: Path = ROOT) -> dict:
    paths = list(dict.fromkeys(p.replace("\\", "/").removeprefix("./") for p in paths if p.strip()))
    workflows = []
    for wf_path in sorted((root / ".github/workflows").glob("*.yml")):
        if wf_path.name in UPSTREAM_ONLY_WORKFLOWS:
            continue
        info = parse_workflow_pr_trigger(_read_text(wf_path))
        if info is None:
            continue
        always = not info["paths"] and not info["paths_ignore"]
        if always or (paths and _matches_pr_paths(paths, info["paths"], info["paths_ignore"])):
            workflows.append(
                {
                    "file": wf_path.name,
                    "name": info["name"] or wf_path.stem,
                    "reason": "always-on PR check" if always else "matched path filter",
                }
            )

    skills: list[str] = ["octo-dev"]
    guides: list[str] = ["AGENTS.md"]
    docs_to_check: list[str] = []
    invariants: list[str] = []
    tests = ["python scripts/ai_verify.py"]

    def add_unique(lst: list[str], *items: str) -> None:
        for item in items:
            if item not in lst:
                lst.append(item)

    for p in paths:
        if p.startswith("scripts/") and p.endswith(".py"):
            candidate = p if p.startswith("scripts/test_") else "scripts/test_" + p[8:]
            if re.fullmatch(r"scripts/test_[\w-]+\.py", candidate) and (root / candidate).is_file():
                add_unique(tests, "python " + candidate)
        if p.startswith(("scripts/ai_context", "scripts/ai_verify", "scripts/octo.py", "scripts/octo_modes")):
            add_unique(tests, "python scripts/test_ai_tools.py", "python scripts/test_octo_engineering.py")
        if p.startswith("internal/") and p.endswith(".go") and re.fullmatch(r"internal/[\w/-]+\.go", p):
            add_unique(tests, "go test -tags sqlite_fts5 -count=1 ./" + p.rsplit("/", 1)[0])
        if p.startswith("docs/roadmap/octo-rag/") or p == "scripts/octo_roadmap.py":
            add_unique(tests, "python scripts/octo_roadmap.py audit")
            add_unique(guides, "docs/roadmap/octo-rag/PRD.md", "docs/roadmap/octo-rag/PLAN.md")
            add_unique(docs_to_check, "docs/roadmap/octo-rag/progress.json")
            add_unique(invariants, "前置依赖与验收证据须匹配，已合并不等于已验收")
        if p.startswith("migrations/"):
            add_unique(tests, "go test -tags sqlite_fts5 -count=1 ./internal/database")
            add_unique(skills, "octo-migration")
            add_unique(guides, "docs/product/architecture.md", "docs/ops/deploy.md")
            add_unique(
                docs_to_check,
                "internal/database/migration_sqlite_versioned_schema_test.go",
                "docs/ops/runbook.md",
            )
            add_unique(invariants, "PostgreSQL 与 SQLite 迁移须成对递增；down.sql 不作生产回滚")
        if p.startswith("frontend/"):
            add_unique(tests, "npm --prefix frontend test")
            add_unique(guides, "frontend/AGENTS.md")
            add_unique(docs_to_check, "docs/product/configuration.md", "docs/product/knowledge-ops.md")
            if p.startswith("frontend/src/i18n/locales/") or p in ("frontend/index.html", "frontend/embed.html"):
                add_unique(invariants, "产品身份守卫与 6 语言齐备（npm run check-i18n + check_octo_identity.py）")
        if p.startswith("docreader/") or p == "docker/Dockerfile.docreader":
            add_unique(tests, "uv run --project docreader --python 3.13 python -m unittest discover -s docreader/tests")
            add_unique(guides, "docreader/AGENTS.md", "docs/ops/deploy.md")
            add_unique(invariants, "非 root (uid 10001) + seccomp 隔离转换 + 按内容魔数识别旧版 Office")
        if p.startswith(("internal/im/", "internal/octobusiness/", "internal/octointegration/")):
            add_unique(guides, "internal/im/octo/AGENTS.md", "docs/product/architecture.md")
            add_unique(docs_to_check, "internal/im/octo/CAPABILITIES.md", "internal/im/octo/README.md")
            add_unique(invariants, "服务端鉴权唯一权威 + 收件幂等账本 + 未绑定不回退全库")
        if p.startswith("internal/sandbox/") or "im_sandbox" in p:
            add_unique(guides, "internal/im/octo/AGENTS.md", "docs/product/im-sandbox.md")
            add_unique(docs_to_check, "docs/product/im-sandbox.md")
            add_unique(invariants, "IM 沙箱三项开关独立默认 false + PrepareIMSandboxTurn/SealIMSandboxTurn 锁屏障")
        if p.startswith("internal/datasource/"):
            add_unique(guides, "docs/product/datasources.md")
            add_unique(docs_to_check, "docs/product/datasources.md")
            add_unique(invariants, "源码只读不向量化 + 路径穿越/符号链接防护")
        if p.startswith("internal/application/service/knowledgebase_search"):
            add_unique(invariants, "草稿绝对不可进入公共检索与父/邻段补全（TestDraftKnowledgeVisibility）")
        if p.startswith("cli/"):
            add_unique(tests, "go -C cli test -count=1 ./...")
            add_unique(guides, "cli/AGENTS.md")
            add_unique(invariants, "CLI exit-10 破坏性写确认门禁 + MCP 10 工具只读面")
        if p.startswith(("deploy/octo/", "docs/ops/")):
            add_unique(guides, "docs/ops/deploy.md", "docs/ops/release-procedure.md", "docs/ops/runbook.md")
        if p.startswith((".github/", ".agents/skills/", "scripts/")) or p == "AGENTS.md":
            add_unique(guides, "docs/workflow/development.md")
            add_unique(docs_to_check, "docs/workflow/development.md")
        if p == "CHANGELOG.md" or p.startswith((
            "internal/", "cmd/", "frontend/", "docreader/", "cli/", "client/", "mcp-server/", "packages/", "skills/"
        )):
            add_unique(guides, "docs/workflow/development.md")
            add_unique(docs_to_check, "CHANGELOG.md")
            add_unique(invariants, "用户可感知的变化归入未发布，同一分类按功能合并；批次和提交证据留在 PR")
        if p.startswith(("scripts/upstream_", ".agents/skills/octo-upstream-port/")):
            add_unique(skills, "octo-upstream-port")
            add_unique(guides, "docs/workflow/upstream.md")

    return {
        "changed_paths": paths,
        "triggered_workflows": workflows,
        "recommended_skills": skills,
        "required_guides": guides,
        "sync_targets": docs_to_check,
        "invariants": invariants,
        "recommended_tests": tests,
    }


def _print_summary(data: dict) -> None:
    m = data["migrations"]
    print(f"Repo: version={data['version']} branch={data['git_branch']} head={data['git_head']} dirty={data['dirty_count']}")
    aligned = "OK" if m["sqlite_aligned"] else f"MISMATCH (test={m['expected_sqlite_test']})"
    print(f"Migrations: PG={m['pg_latest']} (next {m['next_pg']}) | SQLite={m['sqlite_latest']} (next {m['next_sqlite']}) [{aligned}]")
    r = data["roadmap"]
    if "error" in r:
        print("Roadmap error:", r["error"])
    else:
        print(f"Octo RAG: {r['completed']}/{r['total']} 已验收，建议接手 {r['next'] or '无'}，"
              f"暂停 {len(r['paused'])} 项 (python scripts/octo_roadmap.py status)")
    print("Subsystem AGENTS.md:")
    for g in data["subsystem_guides"]:
        status = "present" if g["exists"] else "MISSING"
        print(f"  - {g['scope']:8s} {g['path']} ({status})")
    print("Engineering Skills (.agents/skills/):")
    for s in data["skills"]:
        print(f"  - {s['name']:18s} {s['description'][:72]}")
    print("Octo Directories:", ", ".join(data["octo_dirs"]))


def _print_migrations(m: dict) -> None:
    print(f"Current latest : PG={m['pg_latest']} | SQLite={m['sqlite_latest']} (test expects {m['expected_sqlite_test']})")
    print(f"Next pair      : {m['pg_template']}")
    print(f"                 {m['sqlite_template']}")
    print("Must sync      : " + ", ".join(m["sync_files"]))
    print("Rules          : down.sql 不作生产回滚；结构性迁移恢复切流前恢复点；CI 触发 Octo compose smoke 与 Octo scope isolation")


def _print_impact(data: dict) -> None:
    paths = data["changed_paths"]
    print(f"Changed paths ({len(paths)}):" + (" (none)" if not paths else ""))
    for p in paths[:25]:
        print(f"  - {p}")
    if len(paths) > 25:
        print(f"  ... +{len(paths) - 25} more")
    print("Triggered PR CI workflows:")
    for wf in data["triggered_workflows"]:
        print(f"  - {wf['name']} ({wf['file']}, {wf['reason']})")
    print("Recommended skills : " + ", ".join(data["recommended_skills"]))
    print("Required guides    : " + ", ".join(data["required_guides"]))
    print("Recommended tests  : " + " | ".join(data["recommended_tests"]))
    if data["sync_targets"]:
        print("Sync targets       : " + ", ".join(data["sync_targets"]))
    if data["invariants"]:
        print("Triggered invariants:")
        for inv in data["invariants"]:
            print(f"  ! {inv}")


def _remote_prs(branch: str, task: dict) -> list[dict]:
    """Read the fork only. Bare gh may otherwise target the upstream repository."""
    origin = _git("remote", "get-url", "origin").strip().removesuffix(".git")
    match = re.fullmatch(r"(?:https://github\.com/|git@github\.com:|ssh://git@github\.com/)([\w.-]+/[\w.-]+)", origin)
    if not match:
        raise ValueError("无法识别 GitHub origin")
    fields = "number,state,headRefName,headRefOid,baseRefName,isCrossRepository,mergeCommit,statusCheckRollup"

    def read(*args):
        out = subprocess.run(
            ["gh", "pr", *args, "-R", match[1], "--json", fields],
            cwd=ROOT, capture_output=True, encoding="utf-8", check=True, timeout=20,
            env=dict(os.environ, GH_PROMPT_DISABLED="1"),
        )
        return json.loads(out.stdout)

    prs = read("list", "--state", "open", "--limit", "50")
    if task.get("pr"):
        prs.append(read("view", str(task["pr"])))
    for name in set((branch, task.get("branch"))) - {None, "HEAD", "unknown", "main"}:
        if not any(p["headRefName"] == name and not p["isCrossRepository"] for p in prs):
            prs.extend(read("list", "--state", "all", "--head=" + name, "--limit", "1"))
    result = {}
    for pr in prs:
        checks = [c.get("conclusion") or c.get("state") or "PENDING" for c in pr.get("statusCheckRollup") or []]
        failed = any(c in {"ERROR", "FAILURE", "CANCELLED", "TIMED_OUT", "ACTION_REQUIRED", "STARTUP_FAILURE"}
                     for c in checks)
        passed = "SUCCESS" in checks and set(checks) <= {"SUCCESS", "SKIPPED", "NEUTRAL"}
        if pr["baseRefName"] == "main" and not pr["isCrossRepository"]:
            result[pr["number"]] = {
                "number": pr["number"], "state": pr["state"], "branch": pr["headRefName"],
                "head": pr["headRefOid"], "merge": (pr.get("mergeCommit") or {}).get("oid"),
                "ci": "failed" if failed else "passed" if passed else "pending" if checks else "unknown",
            }
    return list(result.values())


def resume_notes(summary: dict, task: dict, prs: list[dict] | None, stale: bool) -> list[str]:
    """Hints only. No mutation, automatic checkout, retry, or ledger advancement."""
    notes = []
    if summary["dirty_count"]:
        notes.append("保留未提交改动，先核对差异和并行写入范围")
    if summary["roadmap"].get("error") or stale:
        notes.append("账本无效或提交不在本地主线快照，先核对主线与验收证据")
    if task.get("waiting_on") or task.get("status") in octo_roadmap.PAUSED:
        notes.append("前置任务或授权尚未就绪，保留暂停状态")
    if task.get("status") == "completed":
        notes.append("任务已验收，核对证据后跳过重复执行")
    if prs is None:
        notes.append("PR 与 CI 未核实，使用 context --online 核对后再接手")
        return notes
    selected = []
    for pr in prs:
        if pr["number"] == task.get("pr") or pr["branch"] in {summary["git_branch"], task.get("branch")}:
            selected.append(pr)
            label = f"#{pr['number']}"
            if pr["state"] == "MERGED":
                if task.get("commit") and task.get("pr") == pr["number"] and pr["merge"] != task["commit"]:
                    notes.append(f"{label} 合并提交与账本不符，先复核记录")
                notes.append(f"{label} 已合并，核实主线与未验项，不重做或重复合并")
            elif pr["state"] == "CLOSED":
                notes.append(f"{label} 已关闭，核实原因与替代 PR")
            else:
                if pr["branch"] == summary["git_branch"] and not pr["head"].startswith(summary["git_head"]):
                    notes.append(f"{label} 与本地提交不一致，先比对差异")
                if pr["ci"] == "failed":
                    notes.append(f"{label} CI 失败，先检查失败日志，不自动重试")
                else:
                    notes.append(f"{label} 已有 PR，检查状态 {pr['ci']}，不要重复创建")
    if task.get("pr") and not any(p["number"] == task["pr"] for p in selected):
        notes.append("未找到与账本对应的主线 PR，需人工复核")
    return notes


def duplicate_guidance(root: Path, paths: list[str]) -> list[list[str]]:
    """Point to duplicated paragraphs without echoing the source content."""
    seen = {}
    for path in paths:
        source = root / path
        if not path.endswith(".md") or not source.is_file() or source.is_symlink():
            continue
        for paragraph in _read_text(source).split("\n\n"):
            normalized = " ".join(paragraph.split())
            if len(normalized) >= 80:
                seen.setdefault(normalized, set()).add(path)
    groups = {tuple(sorted(names)) for names in seen.values() if len(names) > 1}
    return [list(group) for group in sorted(groups)]


def collect_handoff(base: str, online: bool, key: str | None) -> dict:
    tasks = octo_roadmap.load()
    summary = collect_summary(tasks=tasks)
    ledger = summary["roadmap"]
    if key and key not in tasks:
        raise ValueError(f"无法定位任务 {key}，请核对账本")
    task = tasks.get(key or ledger.get("next"), {})
    base_sha = _git("rev-parse", "--verify", "--end-of-options", base + "^{commit}").strip()
    if not base_sha:
        raise ValueError("缺少主线快照，请先核实 --base")
    impact = collect_impact(detect_changed_paths(base_sha))
    # Resolve each guide only once, even when it is both a required guide and
    # a synchronization target, or is referenced by more than one subsystem.
    docs = [*impact["required_guides"], *impact["sync_targets"]]
    docs.extend(f".agents/skills/{s}/SKILL.md" for s in impact["recommended_skills"])
    docs.extend(["docs/ops/acceptance.md", "docs/roadmap/octo-rag/progress.json"])
    if (ROOT / "config/octo_modules.json").is_file():
        docs.append("config/octo_modules.json")
    unique = list(dict.fromkeys(docs))
    stale = bool(task.get("commit") and
                 _git("merge-base", task["commit"], base_sha).strip() != task["commit"])
    prs = None
    if online:
        try:
            prs = _remote_prs(summary["git_branch"], task)
        except (OSError, ValueError, subprocess.SubprocessError):
            pass  # Never forward credential helper errors or private URLs.
    notes = resume_notes(summary, task, prs, stale)
    conflicts = _git("diff", "--name-only", "--diff-filter=U", "-z", required=True)
    if conflicts:
        notes.insert(0, "存在未解决冲突，先检查合并状态")
    upstream = _git("rev-parse", "--verify", "upstream/main").strip()
    duplicates = duplicate_guidance(ROOT, unique)
    if duplicates:
        notes.append("存在相同指引段落，按来源核对一次即可")
    return {
        "version": summary["version"], "branch": summary["git_branch"], "head": summary["git_head"],
        "dirty": summary["dirty_count"], "base": base_sha, "upstream": upstream or None,
        "upstream_check": "python scripts/upstream_gap.py --through upstream/main --local " + base_sha + " --audit",
        "migrations": summary["migrations"], "task": task,
        "unverified": {k: t["status"] for k, t in tasks.items()
                       if t["status"] in (*octo_roadmap.ACTIVE, *octo_roadmap.PAUSED)},
        "prs": prs, "notes": notes, "conflicts": list(filter(None, conflicts.split("\0"))),
        "read_once": unique, "duplicate_paths_removed": len(docs) - len(unique), "duplicate_guidance": duplicates,
        "impact": impact,
    }


def main() -> int:
    parser = argparse.ArgumentParser(description="Live repository context and impact analyzer for AI agents.")
    group = parser.add_mutually_exclusive_group()
    group.add_argument("--summary", action="store_true", help="Print live repo version, migrations, guides, and skills (default)")
    group.add_argument("--migrations", action="store_true", help="Print exact next migration numbers and sync targets")
    group.add_argument("--impact", nargs="*", metavar="PATH", help="Analyze impact for given paths or current git changes")
    group.add_argument("--handoff", action="store_true", help="只读接手建议、模块规则、测试和未验项")
    parser.add_argument("--online", action="store_true", help="显式查询 origin 对应 GitHub 的 PR 和 CI")
    parser.add_argument("--task", help="核对指定任务，默认按账本选择")
    parser.add_argument("--base", default="origin/main", help="Base ref when falling back to branch diff (default: origin/main)")
    parser.add_argument("--json", action="store_true", help="Emit JSON output")
    args = parser.parse_args()

    if (args.online or args.task) and not args.handoff:
        parser.error("--online 和 --task 需配合 --handoff")
    if args.handoff:
        try:
            data = collect_handoff(args.base, args.online, args.task)
        except (OSError, ValueError) as exc:
            print(json.dumps({"error": str(exc)}, ensure_ascii=False) if args.json else str(exc))
            return 2
        if args.json:
            print(json.dumps(data, ensure_ascii=False, indent=2))
        else:
            print(f"{data['version']} {data['branch']}@{data['head']} 本地主线快照 {data['base'][:12]}")
            print("上游快照", data["upstream"] or "未知", data["upstream_check"])
            print("迁移 PG", data["migrations"]["pg_latest"], "SQLite", data["migrations"]["sqlite_latest"])
            task = data["task"]
            if task:
                print(task["id"], task["status"], task["title"], task.get("next_action", task["acceptance"]))
            print("在途与暂停", data["unverified"])
            if data["prs"] is not None:
                print("PR", " ".join(f"#{p['number']} {p['state']}/{p['ci']}" for p in data["prs"]) or "无")
            for note in data["notes"]:
                print("!", note)
            print("按需读取", ", ".join(data["read_once"]))
            print("建议测试", " | ".join(data["impact"]["recommended_tests"]))
            print("关联 CI", ", ".join(w["name"] for w in data["impact"]["triggered_workflows"]))
        if args.online and data["prs"] is None:
            return 2
    elif args.migrations:
        data = collect_migrations()
        if args.json:
            print(json.dumps(data, ensure_ascii=False, indent=2))
        else:
            _print_migrations(data)
    elif args.impact is not None:
        paths = args.impact if args.impact else detect_changed_paths(args.base)
        data = collect_impact(paths)
        if args.json:
            print(json.dumps(data, ensure_ascii=False, indent=2))
        else:
            _print_impact(data)
    else:
        data = collect_summary()
        if args.json:
            print(json.dumps(data, ensure_ascii=False, indent=2))
        else:
            _print_summary(data)
    return 0


if __name__ == "__main__":
    sys.stdout.reconfigure(encoding="utf-8")
    sys.exit(main())
