#!/usr/bin/env python3
"""Live repository context and impact analyzer for AI agents."""
from __future__ import annotations

import argparse, json, os, re, subprocess, sys
from pathlib import Path

ROOT = Path(__file__).resolve().parents[1]
OCTO_DIRS = ["internal/im/octo", "internal/octobusiness", "internal/octointegration", "deploy/octo", "cmd/octo-mount-broker", "deploy/octo-mount-broker", "patches/octo", "tests/octo-agent-eval", ".agents/skills"]
SUBSYSTEM_GUIDES = [("root", "AGENTS.md"), ("cli", "cli/AGENTS.md"), ("frontend", "frontend/AGENTS.md"), ("docreader", "docreader/AGENTS.md"), ("octo-im", "internal/im/octo/AGENTS.md")]
UPSTREAM_ONLY_WORKFLOWS = {"docker-image.yml", "release-lite.yml"}
PAUSED_STATUSES, ACTIVE_STATUSES = {"blocked", "deferred", "waiting"}, {"pending", "in_progress", "ci_pending", "merged"}
IMPACT_ROUTES = (
    (("docs/roadmap/octo-rag/",), (), ("docs/roadmap/octo-rag/PRD.md", "docs/roadmap/octo-rag/PLAN.md"), ("docs/roadmap/octo-rag/progress.json",), (), "前置依赖与验收证据须匹配，已合并不等于已验收"),
    (("migrations/",), ("go test -tags sqlite_fts5 -count=1 ./internal/database",), ("docs/product/architecture/overview.md", "docs/ops/deploy.md"), ("internal/database/migration_sqlite_versioned_schema_test.go", "docs/ops/runbook.md"), ("octo-migration",), "PostgreSQL 与 SQLite 迁移须成对递增；down.sql 不作生产回滚"),
    (("frontend/",), ("npm --prefix frontend test",), ("frontend/AGENTS.md",), ("docs/product/configuration.md", "docs/product/knowledge-ops.md"), (), ""),
    (("docreader/", "docker/Dockerfile.docreader"), ("uv run --project docreader --python 3.13 python -m unittest discover -s docreader/tests",), ("docreader/AGENTS.md", "docs/ops/deploy.md"), (), (), "非 root (uid 10001) + seccomp 隔离转换 + 按内容魔数识别旧版 Office"),
    (("internal/im/", "internal/octobusiness/", "internal/octointegration/"), (), ("internal/im/octo/AGENTS.md", "docs/product/architecture/im-and-sandbox.md"), ("internal/im/octo/CAPABILITIES.md", "internal/im/octo/README.md"), (), "服务端鉴权唯一权威 + 收件幂等账本 + 未绑定不回退全库"),
    (("internal/sandbox/",), (), ("internal/im/octo/AGENTS.md", "docs/product/im-sandbox.md"), ("docs/product/im-sandbox.md",), (), "IM 沙箱三项开关独立默认 false + PrepareIMSandboxTurn/SealIMSandboxTurn 锁屏障"),
    (("internal/datasource/",), (), ("docs/product/datasources.md",), ("docs/product/datasources.md",), (), "源码只读不向量化 + 路径穿越/符号链接防护"),
    (("cli/",), ("go -C cli test -count=1 ./...",), ("cli/AGENTS.md",), (), (), "CLI exit-10 破坏性写确认门禁 + MCP 10 工具只读面"),
    (("deploy/octo/", "docs/ops/"), (), ("docs/ops/deploy.md", "docs/ops/release-procedure.md", "docs/ops/runbook.md"), (), (), ""),
    ((".github/", ".agents/skills/", "scripts/"), (), ("docs/workflow/development.md",), ("docs/workflow/development.md",), (), ""),
    (("internal/", "cmd/", "frontend/", "docreader/", "cli/", "client/", "mcp-server/", "packages/", "skills/"), (), ("docs/workflow/development.md",), ("CHANGELOG.md",), (), "用户可感知的变化归入未发布，同一分类按功能合并；批次和提交证据留在 PR"),
    ((".agents/skills/octo-upstream-port/",), (), ("docs/workflow/upstream.md",), (), ("octo-upstream-port",), ""),
)

def _git(*args: str, required: bool = False) -> str:
    res = subprocess.run(["git", "-C", str(ROOT), *args], capture_output=True, text=True, encoding="utf-8", env=dict(os.environ, GIT_OPTIONAL_LOCKS="0"))
    if required and res.returncode != 0: raise SystemExit(f"git {args[0]} failed: {res.stderr.strip()}")
    return res.stdout if res.returncode == 0 else ""

def _read_text(path: Path) -> str: return path.read_text(encoding="utf-8", errors="replace").replace("\r\n", "\n")
def _load_tasks(root: Path = ROOT) -> dict:
    p = root / "docs/roadmap/octo-rag/progress.json"
    return data.get("tasks", {}) if p.is_file() and isinstance(data := json.loads(_read_text(p)), dict) and isinstance(data.get("tasks"), dict) else {}

def collect_migrations(root: Path = ROOT) -> dict:
    pg = max((int(m[1]) for p in (root / "migrations/versioned").glob("*.up.sql") if (m := re.match(r"^(\d+)_", p.name))), default=0)
    sq = max((int(m[1]) for p in (root / "migrations/sqlite").glob("*.up.sql") if (m := re.match(r"^(\d+)_", p.name))), default=0)
    tf = root / "internal/database/migration_sqlite_versioned_schema_test.go"
    exp = int(m[1]) if tf.is_file() and (m := re.search(r"expectedSQLiteMigrationVersion\s*=\s*(\d+)", _read_text(tf))) else None
    return dict(pg_latest=pg, sqlite_latest=sq, next_pg=f"{pg + 1:06d}", next_sqlite=f"{sq + 1:06d}", expected_sqlite_test=exp, sqlite_aligned=(exp == sq if exp is not None else False), pg_template=f"migrations/versioned/{pg + 1:06d}_<name>.{{up,down}}.sql", sqlite_template=f"migrations/sqlite/{sq + 1:06d}_<name>.{{up,down}}.sql", sync_files=["internal/database/migration_sqlite_versioned_schema_test.go", "docs/ops/runbook.md"])
def collect_skills(root: Path = ROOT) -> list[dict[str, str]]:
    skills = []
    for p in sorted((root / ".agents/skills").glob("*/SKILL.md")):
        name, desc = p.parent.name, ""
        if fm := re.match(r"^---\n(.*?)\n---", _read_text(p), re.S):
            for l in fm[1].splitlines():
                if l.startswith("name:"): name = l.split(":", 1)[1].strip().strip("'\"")
                elif l.startswith("description:"): desc = l.split(":", 1)[1].strip().strip("'\"")
        skills.append({"name": name, "path": p.relative_to(root).as_posix(), "description": desc})
    return skills

def collect_summary(root: Path = ROOT, *, tasks=None) -> dict:
    try:
        ts = _load_tasks(root) if tasks is None else tasks
        roadmap = {"total": len(ts), "completed": sum(1 for t in ts.values() if t.get("status") == "completed"),
                   "paused": [k for k, t in ts.items() if t.get("status") in PAUSED_STATUSES], "next": next((k for k, t in ts.items() if t.get("status") in ACTIVE_STATUSES), None)}
    except (OSError, ValueError) as err: roadmap = {"error": str(err)}
    vf = root / "VERSION"
    return {"version": _read_text(vf).strip() if vf.is_file() else "unknown", "git_branch": _git("rev-parse", "--abbrev-ref", "HEAD").strip() or "unknown", "git_head": _git("rev-parse", "--short=9", "HEAD").strip() or "unknown", "dirty_count": sum(1 for l in _git("status", "--porcelain").splitlines() if l.strip()), "roadmap": roadmap, "migrations": collect_migrations(root), "skills": collect_skills(root), "subsystem_guides": [{"scope": s, "path": r, "exists": (root / r).is_file()} for s, r in SUBSYSTEM_GUIDES], "octo_dirs": [d for d in OCTO_DIRS if (root / d).is_dir()]}
def _match_glob(path: str, pattern: str) -> bool:
    if not (pat := pattern.strip().lstrip("/")): return False
    syntax = {"**/": "(?:.*/)?", "**": ".*", "*": "[^/]*", "?": "[^/]"}
    return re.fullmatch("".join(syntax.get(s, re.escape(s)) for s in re.split(r"(\*\*/|\*\*|\*|\?)", pat)), path) is not None
def _matches_pr_paths(paths: list[str], patterns: list[str], ignore_patterns: list[str]) -> bool:
    if ignore_patterns: return any(not any(_match_glob(p, ign) for ign in ignore_patterns) for p in paths)
    if not patterns: return True
    for p in paths:
        inc = False
        for pat in patterns: inc = (False if _match_glob(p, pat[1:]) else inc) if pat.startswith("!") else (True if _match_glob(p, pat) else inc)
        if inc: return True
    return False

def parse_workflow_trigger(text: str, event: str) -> dict | None:
    name, trigger = re.search(r"^name:\s*(.+?)\s*$", text, re.M), {"pr": "pull_request", "main": "push", "release": "push", "schedule": "schedule"}[event]
    in_on = selected = found = False; filters, key = {}, None
    for line in text.splitlines():
        if not (s := line.split(" #", 1)[0].strip()) or s.startswith("#"): continue
        indent = len(line) - len(line.lstrip(" "))
        if indent == 0:
            if in_on: break
            in_on = s == "on:"
        elif in_on and indent == 2: selected, found, key = (s == trigger + ":"), found | (s == trigger + ":"), None
        elif selected and indent == 4:
            k, _, val = s.partition(":"); key = k if k in ("paths", "paths-ignore", "branches", "tags") else None
            if key: filters[key] = [x.strip().strip("'\"") for x in val.strip().strip("[]").split(",") if x.strip()]
        elif selected and key and indent >= 6 and s.startswith("-"): filters[key].append(s[1:].strip().strip("'\""))
    if not found: return None
    if event in ("main", "release") and ("tags" in filters or "branches" in filters):
        ref, grp = ("main", "branches") if event == "main" else ("v1.0.0", "tags")
        if not filters.get(grp) or not _matches_pr_paths([ref], filters[grp], []): return None
    return {"name": name[1].strip("'\"") if name else "", "paths": [] if event in ("release", "schedule") else filters.get("paths", []), "paths_ignore": [] if event in ("release", "schedule") else filters.get("paths-ignore", [])}

def parse_workflow_pr_trigger(text: str) -> dict | None: return parse_workflow_trigger(text, "pr")
def detect_changed_paths(base: str = "origin/main") -> list[str]:
    paths = set()
    for cmd in (("diff", "--name-only", "--no-renames", "-z", f"{base}...HEAD", "--"), ("diff", "--name-only", "--no-renames", "-z", "--cached"), ("diff", "--name-only", "--no-renames", "-z"), ("ls-files", "-z", "--others", "--exclude-standard")):
        paths.update(filter(None, _git(*cmd, required=True).split("\0")))
    return sorted(paths)

def collect_impact(paths: list[str], root: Path = ROOT, *, event: str = "pr") -> dict:
    paths = list(dict.fromkeys(p.replace("\\", "/").removeprefix("./") for p in paths if p.strip()))
    workflows = [{"file": wf.name, "name": info["name"] or wf.stem, "reason": f"{event} trigger" if not info["paths"] and not info["paths_ignore"] else "matched path filter"}
                 for wf in sorted((root / ".github/workflows").glob("*.yml"))
                 if wf.name not in UPSTREAM_ONLY_WORKFLOWS and (info := parse_workflow_trigger(_read_text(wf), event)) is not None
                 and ((not info["paths"] and not info["paths_ignore"]) or (paths and _matches_pr_paths(paths, info["paths"], info["paths_ignore"])))]
    skills, guides, sync, inv, tests = ["octo-dev"], ["AGENTS.md"], [], [], ["python scripts/ai_verify.py"]
    add = lambda lst, *items: [lst.append(i) for i in items if i and i not in lst]
    if event == "release": add(guides, "docs/ops/release-procedure.md", "docs/ops/rollback.md"); add(tests, "python scripts/octo.py modes", "python scripts/octo_acceptance.py"); add(inv, "版本标签不授权发布。另行核实完整镜像、隔离演练、双库升级及回切证据")
    for p in paths:
        if p.startswith("scripts/") and p.endswith(".py") and re.fullmatch(r"scripts/test_[\w-]+\.py", c := (p if p.startswith("scripts/test_") else "scripts/test_" + p[8:])) and (root / c).is_file(): add(tests, "python " + c)
        if p.startswith(("scripts/ai_context", "scripts/ai_verify", "scripts/octo.py", "scripts/octo_modes")): add(tests, "python scripts/test_ai_tools.py", "python scripts/test_octo_engineering.py")
        if p.startswith("internal/") and p.endswith(".go") and re.fullmatch(r"internal/[\w/-]+\.go", p): add(tests, "go test -tags sqlite_fts5 -count=1 ./" + p.rsplit("/", 1)[0])
        for prefixes, t, g, s, sk, note in IMPACT_ROUTES:
            if p.startswith(prefixes): add(tests, *t); add(guides, *g); add(sync, *s); add(skills, *sk); add(inv, note)
        if "im_sandbox" in p: add(guides, "internal/im/octo/AGENTS.md", "docs/product/im-sandbox.md"); add(sync, "docs/product/im-sandbox.md")
        if p == "AGENTS.md": add(guides, "docs/workflow/development.md"); add(sync, "docs/workflow/development.md")
        if p == "CHANGELOG.md": add(guides, "docs/workflow/development.md"); add(sync, "CHANGELOG.md")
        if p.startswith("frontend/src/i18n/locales/") or p in ("frontend/index.html", "frontend/embed.html"): add(inv, "产品身份守卫与 6 语言键齐备（npm run check-i18n + check_octo_identity.py）")
        if p.startswith("internal/application/service/knowledgebase_search"): add(inv, "草稿绝对不可进入公共检索与父/邻段补全（TestDraftKnowledgeVisibility）")
    return {"event": event, "changed_paths": paths, "triggered_workflows": workflows, "recommended_skills": skills, "required_guides": guides, "sync_targets": sync, "invariants": inv, "recommended_tests": tests}

def _remote_prs(branch: str, task: dict) -> list[dict]:
    if not (m := re.fullmatch(r"(?:https://github\.com/|git@github\.com:|ssh://git@github\.com/)([\w.-]+/[\w.-]+)", _git("remote", "get-url", "origin").strip().removesuffix(".git"))): raise ValueError("无法识别 GitHub origin")
    fields = "number,state,headRefName,headRefOid,baseRefName,isCrossRepository,mergeCommit,statusCheckRollup"
    read = lambda *a: json.loads(subprocess.run(["gh", "pr", *a, "-R", m[1], "--json", fields], cwd=ROOT, capture_output=True, encoding="utf-8", check=True, timeout=20, env=dict(os.environ, GH_PROMPT_DISABLED="1")).stdout)
    prs = read("list", "--state", "open", "--limit", "50") + ([read("view", str(task["pr"]))] if task.get("pr") else [])
    for name in set((branch, task.get("branch"))) - {None, "HEAD", "unknown", "main"}:
        if not any(p["headRefName"] == name and not p["isCrossRepository"] for p in prs): prs.extend(read("list", "--state", "all", "--head=" + name, "--limit", "1"))
    result = {}
    for pr in prs:
        checks = [c.get("conclusion") or c.get("state") or "PENDING" for c in pr.get("statusCheckRollup") or []]
        failed, passed = any(c in {"ERROR", "FAILURE", "CANCELLED", "TIMED_OUT", "ACTION_REQUIRED", "STARTUP_FAILURE"} for c in checks), "SUCCESS" in checks and set(checks) <= {"SUCCESS", "SKIPPED", "NEUTRAL"}
        if pr["baseRefName"] == "main" and not pr["isCrossRepository"]:
            result[pr["number"]] = {"number": pr["number"], "state": pr["state"], "branch": pr["headRefName"], "head": pr["headRefOid"], "merge": (pr.get("mergeCommit") or {}).get("oid"), "ci": "failed" if failed else "passed" if passed else "pending" if checks else "unknown"}
    return list(result.values())

def resume_notes(summary: dict, task: dict, prs: list[dict] | None, stale: bool) -> list[str]:
    notes = (["保留未提交改动，先核对差异和并行写入范围"] if summary["dirty_count"] else []) + (["账本无效或提交不在本地主线快照，先核对主线与验收证据"] if summary["roadmap"].get("error") or stale else []) + (["前置任务或授权尚未就绪，保留暂停状态"] if task.get("waiting_on") or task.get("status") in PAUSED_STATUSES else []) + (["任务已验收，核对证据后跳过重复执行"] if task.get("status") == "completed" else [])
    if prs is None: return [*notes, "PR 与 CI 未核实，使用 context --online 核对后再接手"]
    selected = [pr for pr in prs if pr["number"] == task.get("pr") or pr["branch"] in {summary["git_branch"], task.get("branch")}]
    for pr in selected:
        lbl = f"#{pr['number']}"
        if pr["state"] == "MERGED":
            if task.get("commit") and task.get("pr") == pr["number"] and pr["merge"] != task["commit"]: notes.append(f"{lbl} 合并提交与账本不符，先复核记录")
            notes.append(f"{lbl} 已合并，核实主线与未验项，不重做或重复合并")
        elif pr["state"] == "CLOSED": notes.append(f"{lbl} 已关闭，核实原因与替代 PR")
        else:
            if pr["branch"] == summary["git_branch"] and not pr["head"].startswith(summary["git_head"]): notes.append(f"{lbl} 与本地提交不一致，先比对差异")
            notes.append(f"{lbl} CI 失败，先检查失败日志，不自动重试" if pr["ci"] == "failed" else f"{lbl} 已有 PR，检查状态 {pr['ci']}，不要重复创建")
    return notes + (["未找到与账本对应的主线 PR，需人工复核"] if task.get("pr") and not any(p["number"] == task["pr"] for p in selected) else [])
def collect_handoff(base: str, online: bool, key: str | None) -> dict:
    tasks = _load_tasks(); summary = collect_summary(tasks=tasks); tid = key or summary["roadmap"].get("next")
    task = ({"id": tid, **tasks[tid]} if tid in tasks else {"id": tid, "status": "archived"}) if tid else {}
    if not (base_sha := _git("rev-parse", "--verify", "--end-of-options", base + "^{commit}").strip()): raise ValueError("缺少主线快照，请先核实 --base")
    impact = collect_impact(detect_changed_paths(base_sha))
    docs = [*impact["required_guides"], *impact["sync_targets"], *(f".agents/skills/{s}/SKILL.md" for s in impact["recommended_skills"]), "docs/ops/acceptance.md", "docs/roadmap/octo-rag/progress.json"] + (["config/octo_modules.json"] if (ROOT / "config/octo_modules.json").is_file() else [])
    prs = None
    if online:
        try: prs = _remote_prs(summary["git_branch"], task)
        except (OSError, ValueError, subprocess.SubprocessError): pass
    notes = resume_notes(summary, task, prs, bool(task.get("commit") and _git("merge-base", task["commit"], base_sha).strip() != task["commit"]))
    if conflicts := _git("diff", "--name-only", "--diff-filter=U", "-z", required=True): notes.insert(0, "存在未解决冲突，先检查合并状态")
    return {"version": summary["version"], "branch": summary["git_branch"], "head": summary["git_head"], "dirty": summary["dirty_count"], "base": base_sha, "migrations": summary["migrations"], "task": task, "unverified": {k: t.get("status", "") for k, t in tasks.items() if t.get("status") in ACTIVE_STATUSES | PAUSED_STATUSES}, "prs": prs, "notes": notes, "conflicts": list(filter(None, conflicts.split("\0"))), "read_once": list(dict.fromkeys(docs)), "impact": impact}

def main() -> int:
    p = argparse.ArgumentParser(description="Live repository context and impact analyzer for AI agents.")
    g = p.add_mutually_exclusive_group(); g.add_argument("--summary", action="store_true"); g.add_argument("--migrations", action="store_true"); g.add_argument("--impact", nargs="*", metavar="PATH"); g.add_argument("--handoff", action="store_true")
    p.add_argument("--event", choices=("pr", "main", "release", "schedule")); p.add_argument("--online", action="store_true"); p.add_argument("--task"); p.add_argument("--base", default="origin/main"); p.add_argument("--json", action="store_true")
    args = p.parse_args()
    if args.event and args.impact is None: p.error("--event 需配合 --impact")
    if (args.online or args.task) and not args.handoff: p.error("--online 和 --task 需配合 --handoff")
    if args.handoff:
        try: data = collect_handoff(args.base, args.online, args.task)
        except (OSError, ValueError) as exc: print(json.dumps({"error": str(exc)}, ensure_ascii=False) if args.json else str(exc)); return 2
        print(json.dumps(data, ensure_ascii=False, indent=2) if args.json else "\n".join([f"{data['version']} {data['branch']}@{data['head']} 主线 {data['base'][:12]} | PG={data['migrations']['pg_latest']} SQLite={data['migrations']['sqlite_latest']}", *( [f"{data['task'].get('id','')} {data['task'].get('status','')} {data['task'].get('title','')}"] if data["task"] else [] ), *[f"! {n}" for n in data["notes"]], "按需读取: " + ", ".join(data["read_once"])]))
        return 2 if args.online and data["prs"] is None else 0
    if args.migrations: data = collect_migrations(); print(json.dumps(data, ensure_ascii=False, indent=2) if args.json else f"PG={data['pg_latest']} (next {data['next_pg']}) | SQLite={data['sqlite_latest']} (next {data['next_sqlite']}, test={data['expected_sqlite_test']})")
    elif args.impact is not None: data = collect_impact(args.impact or ([] if args.event in ("release", "schedule") else detect_changed_paths(args.base)), event=args.event or "pr"); print(json.dumps(data, ensure_ascii=False, indent=2) if args.json else f"Changed ({len(data['changed_paths'])}) | Workflows: {', '.join(w['file'] for w in data['triggered_workflows'])}\nGuides: {', '.join(data['required_guides'])} | Tests: {' | '.join(data['recommended_tests'])}")
    else: data = collect_summary(); m, r = data["migrations"], data["roadmap"]; print(json.dumps(data, ensure_ascii=False, indent=2) if args.json else f"Repo: version={data['version']} branch={data['git_branch']} head={data['git_head']} dirty={data['dirty_count']}\nMigrations: PG={m['pg_latest']} (next {m['next_pg']}) | SQLite={m['sqlite_latest']} (next {m['next_sqlite']}) [{'OK' if m['sqlite_aligned'] else 'MISMATCH'}]\nOcto RAG: {r.get('completed', 0)}/{r.get('total', 0)} completed, next={r.get('next') or 'none'}")
    return 0
if __name__ == "__main__": sys.stdout.reconfigure(encoding="utf-8"); sys.exit(main())
