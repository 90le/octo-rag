#!/usr/bin/env python3
"""Classify product paths and guard newly introduced module dependencies."""
from __future__ import annotations

import argparse, json, os, posixpath, re, subprocess, sys
from collections.abc import Iterable
from pathlib import Path, PurePosixPath

ROOT = Path(__file__).resolve().parents[1]
CATALOG = ROOT / "config/octo_modules.json"
UNKNOWN = {"module": "unknown", "status": "review", "owner": "产品维护"}
GO_IMPORTS = re.compile(r"^[ \t]*import\s*(?:\((.*?)\)|([^\n]+))", re.M | re.S)
GO_PACKAGE = re.compile(r'^[ \t]*(?:[\w.]+\s+)?["\x60]github\.com/Tencent/WeKnora/(internal/[\w./-]+)["\x60]', re.M)
WEB_IMPORT = re.compile(r'''(?:\bfrom\s*|\bimport\s*(?:\(\s*)?|\brequire\s*\(\s*)['"]((?:@/|\.\.?/)[^'"]+)['"]''')


def load_catalog(path=CATALOG):
    data = json.loads(path.read_text(encoding="utf-8"))
    modules = data["modules"]
    if data["version"] != 1 or not modules or not data["boundaries"]:
        raise ValueError("invalid module catalog or missing boundaries")
    seen = set()
    for name, entry in modules.items():
        if entry["status"] not in ("core", "optional", "retired", "review"): raise ValueError(f"{name}: invalid status")
        if any(not entry[k].strip() for k in ("owner", "alternative", "review", "test")): raise ValueError(f"{name}: missing metadata")
        if not isinstance(entry["depends_on"], list) or set(entry["depends_on"]) - modules.keys() or not isinstance(entry["paths"], list) or not entry["paths"]:
            raise ValueError(f"{name}: invalid depends_on or paths")
        for pat in entry["paths"]:
            if pat in seen or not pat or pat.startswith("/") or ".." in pat.split("/"): raise ValueError(f"{name}: duplicate or invalid path {pat}")
            seen.add(pat)
    for r in data["boundaries"]:
        if not r["from"] or not r["forbid"] or set(r.get("exclude", ())) - modules.keys(): raise ValueError("invalid boundary rule")
    for p, t in data["exceptions"].items():
        if not p or not isinstance(t, list) or not t: raise ValueError(f"invalid exception: {p}")
    for name, markers in data["retired_references"].items():
        if modules[name]["status"] != "retired" or not markers: raise ValueError(f"{name}: invalid retirement rule")
    return data


def matches(pattern, path):
    if pattern.endswith("/"): return path == pattern[:-1] or path.startswith(pattern)
    return re.fullmatch(re.escape(pattern).replace(r"\*", "[^/]*"), path) is not None if "*" in pattern else pattern == path


def classify(paths: Iterable[str], catalog=None) -> dict[str, dict[str, str]]:
    data = load_catalog() if catalog is None else catalog
    rules = sorted(((pat, name) for name, m in data["modules"].items() for pat in m["paths"]), key=lambda x: len(x[0]), reverse=True)
    result = {}
    for src in paths:
        path = src.replace("\\", "/").removeprefix("./")
        result[src] = UNKNOWN.copy()
        if ".." in path.split("/"): continue
        for pat, name in rules:
            if matches(pat, path):
                e = data["modules"][name]; result[src] = {"module": name, "status": e["status"], "owner": e["owner"]}; break
    return result


def imports(path, text):
    if path.endswith(".go"):
        return {t for grp, sgl in GO_IMPORTS.findall(text) for t in GO_PACKAGE.findall(grp or sgl)}
    if not path.endswith((".ts", ".js", ".tsx", ".jsx", ".vue")): return set()
    return {posixpath.normpath("frontend/src/" + raw[2:] if raw.startswith("@/") else posixpath.join(posixpath.dirname(path), raw))
            for raw in WEB_IMPORT.findall(text)}


def reverse_edges(path, text, module, catalog):
    if path.endswith(("_test.go", ".spec.ts", ".test.ts")): return set()
    blocked = {f for r in catalog["boundaries"] if module not in r.get("exclude", ()) and any(matches(p, path) for p in r["from"]) for f in r["forbid"]}
    return {t for t in imports(path, text) if any(t == b or t.startswith(b + "/") for b in blocked)} if blocked else set()


def is_source(path):
    p = PurePosixPath(path)
    return p.name in {"go.mod", "go.sum", "package.json", "package-lock.json", "Makefile", "pnpm-lock.yaml", "yarn.lock", "go.work", "pyproject.toml"} or p.name.startswith("Dockerfile") or p.suffix in {".yml", ".yaml", ".sh", ".ps1", ".md", ".mdx", ".go", ".ts", ".js", ".vue", ".tsx", ".jsx", ".mjs", ".cjs"}


def references(path, text, catalog):
    refs = set()
    for line in text.splitlines():
        if path.startswith("docs/guides/") and path.endswith(".md"):
            line = re.sub(r"\]\((?:\.\.?/)*(?:05-clients/)?08-deepseek-harness\.md(?:#[^)]*)?\)", "]", line)
        if path.endswith((".md", ".mdx")) and "](" not in line and not re.search(r"\b(?:npm|pnpm|npx|yarn|wails|dsh|go|cd|make)\s+", line): continue
        val = line.strip().lower()
        if path.endswith((".md", ".mdx")):
            val = re.sub(r"https://github\.com/90le/octo-weknora(?=[/)#?]|$)", "https://github.com/90le/octo-rag", val)
        for mod, markers in catalog["retired_references"].items():
            if any(m in val for m in markers): refs.add((mod, val))
    return refs


def check_file(path, before, after, entry, catalog):
    if after is None: return []
    if before is None and path.startswith("website-docs/"): return ["retired documentation root; port guides to docs/guides/"]
    if entry["status"] == "retired": return ["new retired path"] if before is None else []
    errors = ["new retired reference: " + m for m in sorted({m for m, _ in references(path, after, catalog) - references(path, before or "", catalog)})]
    allowed = reverse_edges(path, before or "", entry["module"], catalog).intersection(catalog["exceptions"].get(path, []))
    return errors + ["reverse dependency: " + t for t in sorted(reverse_edges(path, after, entry["module"], catalog) - allowed)]


def git(root, *args): return subprocess.run(["git", *args], cwd=root, stdout=subprocess.PIPE, check=True).stdout


def inspect(root, base, catalog):
    commit = git(root, "merge-base", "HEAD", base).decode().strip()
    fields = git(root, "diff", "--no-renames", "--name-status", "--diff-filter=AMT", "-z", commit, "--").decode().split("\0")[:-1]
    changes = dict(zip(fields[1::2], fields[::2]))
    changes.update((n, "A") for n in git(root, "ls-files", "--others", "--exclude-standard", "-z").decode().split("\0")[:-1])
    deleted = set(git(root, "diff", "--no-renames", "--name-only", "--diff-filter=D", "-z", commit, "--", "website-docs/").decode().split("\0"))
    entries, violations = classify(sorted(changes), catalog), []
    for path, entry in entries.items():
        file, before, after = root / path, None if changes[path] == "A" else "", ""
        if entry["status"] != "retired" and is_source(path):
            after = os.readlink(file) if file.is_symlink() else (file.read_text(encoding="utf-8", errors="replace") if file.is_file() else "")
            if before is not None: before = git(root, "show", f"{commit}:{path}").decode(errors="replace")
            elif path.startswith("docs/guides/") and path.endswith(".md") and ("website-docs/" + path.removeprefix("docs/guides/")) in deleted:
                before = git(root, "show", f"{commit}:website-docs/{path.removeprefix('docs/guides/')}").decode(errors="replace")
        for reason in check_file(path, before, after, entry, catalog): violations.append({"path": path, **entry, "reason": reason})
    return {"base": commit, "paths": entries, "violations": violations}


def main(argv=None):
    p = argparse.ArgumentParser(description=__doc__)
    m = p.add_mutually_exclusive_group(); m.add_argument("--base", default="HEAD"); m.add_argument("--paths", nargs="+")
    p.add_argument("--json", action="store_true"); args = p.parse_args(argv)
    if sys.platform == "win32" and hasattr(sys.stdout, "reconfigure"): sys.stdout.reconfigure(encoding="utf-8")
    try:
        cat = load_catalog()
        rep = {"paths": classify(args.paths, cat), "violations": []} if args.paths else inspect(ROOT, args.base, cat)
    except (OSError, ValueError, TypeError, KeyError, subprocess.CalledProcessError) as exc: print(f"module check unavailable: {exc}", file=sys.stderr); return 2
    if args.json: print(json.dumps(rep, ensure_ascii=False))
    else:
        for path, e in rep["paths"].items():
            if args.paths or e["status"] == "review": print(f"{e['status']}\t{e['module']}\t{e['owner']}\t{path}")
        for f in rep["violations"]: print("{path} [{module}, {owner}] {reason}".format(**f))
        print(f"{len(rep['paths'])} paths, {len(rep['violations'])} violations")
    return int(bool(rep["violations"]))

if __name__ == "__main__": sys.exit(main())
