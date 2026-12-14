#!/usr/bin/env python3
"""Classify product paths and guard newly introduced module dependencies."""
from __future__ import annotations

import argparse
from collections.abc import Iterable
import json
import os
from pathlib import Path, PurePosixPath
import posixpath
import re
import subprocess
import sys

ROOT = Path(__file__).resolve().parents[1]
CATALOG = ROOT / "config/octo_modules.json"
UNKNOWN = {"module": "unknown", "status": "review", "owner": "产品维护"}
GO_IMPORTS = re.compile(r"^[ \t]*import\s*(?:\((.*?)\)|([^\n]+))", re.M | re.S)
GO_PACKAGE = re.compile(r'^[ \t]*(?:[\w.]+\s+)?["\x60]github\.com/Tencent/WeKnora/(internal/[\w./-]+)["\x60]', re.M)
WEB_IMPORT = re.compile(r'''(?:\bfrom\s*|\bimport\s*(?:\(\s*)?|\brequire\s*\(\s*)['"]((?:@/|\.\.?/)[^'"]+)['"]''')


def load_catalog(path=CATALOG):
    data = json.loads(path.read_text(encoding="utf-8"))
    modules = data["modules"]
    if data["version"] != 1 or not modules:
        raise ValueError("unsupported or empty module catalog")
    seen = set()
    for name, entry in modules.items():
        if entry["status"] not in ("core", "optional", "retired", "review"):
            raise ValueError(f"{name}: invalid status")
        for key in ("owner", "alternative", "review", "test"):
            if not entry[key].strip():
                raise ValueError(f"{name}: missing {key}")
        if not isinstance(entry["depends_on"], list) or set(entry["depends_on"]) - modules.keys():
            raise ValueError(f"{name}: unknown module dependency")
        if not isinstance(entry["paths"], list) or not entry["paths"]:
            raise ValueError(f"{name}: missing paths")
        for pattern in entry["paths"]:
            if pattern in seen or not pattern or pattern.startswith("/") or ".." in pattern.split("/"):
                raise ValueError(f"{name}: duplicate or invalid path {pattern}")
            seen.add(pattern)
    for rule in data["boundaries"]:
        if not rule["from"] or not rule["forbid"] or set(rule.get("exclude", ())) - modules.keys():
            raise ValueError("invalid boundary rule")
    for path, targets in data["exceptions"].items():
        if not path or not isinstance(targets, list) or not targets:
            raise ValueError(f"invalid exception: {path}")
    if not data["boundaries"]:
        raise ValueError("missing boundary rules")
    for name, markers in data["retired_references"].items():
        if modules[name]["status"] != "retired" or not markers:
            raise ValueError(f"{name}: invalid retirement rule")
    return data


def matches(pattern, path):
    if pattern.endswith("/"):
        return path == pattern[:-1] or path.startswith(pattern)
    if "*" in pattern:
        return re.fullmatch(re.escape(pattern).replace(r"\*", "[^/]*"), path) is not None
    return pattern == path


def classify(paths: Iterable[str], catalog=None) -> dict[str, dict[str, str]]:
    """Preserve every input path. Most specific match wins, unknowns require review."""
    data = load_catalog() if catalog is None else catalog
    rules = sorted(
        ((pattern, name) for name, m in data["modules"].items() for pattern in m["paths"]),
        key=lambda pair: len(pair[0]), reverse=True,
    )
    result = {}
    for source in paths:
        path = source.replace("\\", "/").removeprefix("./")
        result[source] = UNKNOWN.copy()
        if ".." in path.split("/"):
            continue
        for pattern, name in rules:
            if matches(pattern, path):
                entry = data["modules"][name]
                result[source] = {"module": name, "status": entry["status"], "owner": entry["owner"]}
                break
    return result


def imports(path, text):
    if path.endswith(".go"):
        return {target for group, single in GO_IMPORTS.findall(text)
                for target in GO_PACKAGE.findall(group or single)}
    if not path.endswith((".ts", ".js", ".tsx", ".jsx", ".vue")):
        return set()
    targets = set()
    for raw in WEB_IMPORT.findall(text):
        if raw.startswith("@/"):
            target = "frontend/src/" + raw[2:]
        else:
            target = posixpath.join(posixpath.dirname(path), raw)
        targets.add(posixpath.normpath(target))
    return targets


def reverse_edges(path, text, module, catalog):
    if path.endswith(("_test.go", ".spec.ts", ".test.ts")):
        return set()
    blocked = set()
    for rule in catalog["boundaries"]:
        if module not in rule.get("exclude", ()) and any(matches(p, path) for p in rule["from"]):
            blocked.update(rule["forbid"])
    if not blocked:
        return set()
    return {
        target for target in imports(path, text)
        if any(target == b or target.startswith(b + "/") for b in blocked)
    }


def is_source(path):
    p = PurePosixPath(path)
    return (p.name in {"go.mod", "go.sum", "package.json", "package-lock.json", "Makefile",
                       "pnpm-lock.yaml", "yarn.lock", "go.work", "pyproject.toml"}
            or p.name.startswith("Dockerfile")
            or p.suffix in {".yml", ".yaml", ".sh", ".ps1", ".md", ".mdx",
                            ".go", ".ts", ".js", ".vue", ".tsx", ".jsx", ".mjs", ".cjs"})


def references(path, text, catalog):
    # Allow historical discussion and exit decisions. Check links and commands.
    refs = set()
    for line in text.splitlines():
        # A relative link to an existing help page is not a build dependency.
        if path.startswith("docs/guides/") and path.endswith(".md"):
            line = re.sub(r"\]\((?:\.\.?/)*(?:05-clients/)?08-deepseek-harness\.md(?:#[^)]*)?\)", "]", line)
        if path.endswith((".md", ".mdx")) and "](" not in line and not re.search(
                r"\b(?:npm|pnpm|npx|yarn|wails|dsh|go|cd|make)\s+", line):
            continue
        value = line.strip().lower()
        # Same GitHub repository, owner and resource path after the rename.
        # Keep path changes and references from other repositories visible.
        if path.endswith((".md", ".mdx")):
            value = re.sub(r"https://github\.com/90le/octo-weknora(?=[/)#?]|$)",
                           "https://github.com/90le/octo-rag", value)
        for module, markers in catalog["retired_references"].items():
            if any(marker in value for marker in markers):
                refs.add((module, value))
    return refs


def check_file(path, before, after, entry, catalog):
    """Return actionable reasons only. Never print source lines or file contents."""
    if after is None:
        return []
    if before is None and path.startswith("website-docs/"):
        return ["retired documentation root; port guides to docs/guides/"]
    if entry["status"] == "retired":
        return ["new retired path"] if before is None else []
    errors = []
    modules = {module for module, _ in references(path, after, catalog) - references(path, before or "", catalog)}
    errors.extend("new retired reference: " + m for m in sorted(modules))
    old = reverse_edges(path, before or "", entry["module"], catalog)
    allowed = old.intersection(catalog["exceptions"].get(path, []))
    for target in sorted(reverse_edges(path, after, entry["module"], catalog) - allowed):
        errors.append("reverse dependency: " + target)
    return errors


def git(root, *args):
    return subprocess.run(["git", *args], cwd=root, stdout=subprocess.PIPE, check=True).stdout


def inspect(root, base, catalog):
    commit = git(root, "merge-base", "HEAD", base).decode().strip()
    diff = git(root, "diff", "--no-renames", "--name-status", "--diff-filter=AMT", "-z", commit, "--")
    fields = diff.decode().split("\0")[:-1]
    changes = dict(zip(fields[1::2], fields[::2]))
    untracked = git(root, "ls-files", "--others", "--exclude-standard", "-z")
    for name in untracked.decode().split("\0")[:-1]:
        changes[name] = "A"
    # Keep source guides in the upstream classification. Compare a one-off
    # relocation against the deleted original, never against arbitrary copies.
    deleted = set(git(root, "diff", "--no-renames", "--name-only", "--diff-filter=D", "-z",
                      commit, "--", "website-docs/").decode().split("\0"))
    entries = classify(sorted(changes), catalog)
    violations = []
    for path, entry in entries.items():
        file = root / path
        before = None if changes[path] == "A" else ""
        after = ""
        # Path checks apply to binaries, symlinks and submodules. Never follow a link.
        if entry["status"] != "retired" and is_source(path):
            if file.is_symlink():
                after = os.readlink(file)
            elif file.is_file():
                after = file.read_text(encoding="utf-8", errors="replace")
            if before is not None:
                before = git(root, "show", f"{commit}:{path}").decode(errors="replace")
            elif path.startswith("docs/guides/") and path.endswith(".md"):
                old = "website-docs/" + path.removeprefix("docs/guides/")
                if old in deleted:
                    before = git(root, "show", f"{commit}:{old}").decode(errors="replace")
        for reason in check_file(path, before, after, entry, catalog):
            violations.append({"path": path, **entry, "reason": reason})
    return {"base": commit, "paths": entries, "violations": violations}


def main(argv=None):
    parser = argparse.ArgumentParser(description=__doc__)
    mode = parser.add_mutually_exclusive_group()
    mode.add_argument("--base", default="HEAD", help="compare worktree with merge base (default HEAD)")
    mode.add_argument("--paths", nargs="+", help="classify arbitrary paths without running the guard")
    parser.add_argument("--json", action="store_true", help="print machine-readable output")
    args = parser.parse_args(argv)
    if sys.platform == "win32" and hasattr(sys.stdout, "reconfigure"):
        sys.stdout.reconfigure(encoding="utf-8")
    try:
        catalog = load_catalog()
        report = ({"paths": classify(args.paths, catalog), "violations": []} if args.paths
                  else inspect(ROOT, args.base, catalog))
    except (OSError, ValueError, TypeError, KeyError, subprocess.CalledProcessError) as exc:
        print(f"module check unavailable: {exc}", file=sys.stderr)
        return 2
    if args.json:
        print(json.dumps(report, ensure_ascii=False))
    else:
        for path, entry in report["paths"].items():
            if args.paths or entry["status"] == "review":
                print(f"{entry['status']}\t{entry['module']}\t{entry['owner']}\t{path}")
        for finding in report["violations"]:
            print("{path} [{module}, {owner}] {reason}".format(**finding))
        print(f"{len(report['paths'])} paths, {len(report['violations'])} violations")
    return int(bool(report["violations"]))


if __name__ == "__main__":
    sys.exit(main())
