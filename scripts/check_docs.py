#!/usr/bin/env python3
"""Check the Octo documentation set (links, versions, changelog, secrets, env names, layout)."""
from __future__ import annotations

import argparse, json, os, re, subprocess, sys, urllib.parse
from pathlib import Path

if __package__: from . import octo_changelog
else: import octo_changelog

ROOT = Path(__file__).resolve().parents[1]
LOCAL_ONLY_DIRS = (".scratch", "graphify-out", "本地运维资料")
TRACKED_DESPITE_IGNORE = {"docreader/.pylintrc", "helm/.helmignore", "packages/.gitkeep"}
HISTORY_FILES = {
    "docs/history/CHANGELOG-upstream.md", "docs/history/OCTO-PLAN.md", "docs/history/OCTO-STATUS.md",
    "docs/history/README.md", "docs/history/prototypes/knowledge-ops-v2.html",
    "docs/history/release-v0.8.3-audit.md", "docs/history/roadmap-v1.x-archive.md",
}
FROZEN_HISTORY_TARGETS = {"docs/history/OCTO-PLAN.md", "docs/history/OCTO-STATUS.md", "docs/history/roadmap-v1.x-archive.md"}
HISTORY_REF_EXEMPT = {"docs/README.md", "docs/history/README.md", "docs/ops/releases.md"}
OCTO_DOC_FILES = {"AGENTS.md", "README.md", "CHANGELOG.md", "SECURITY.md", "cli/AGENTS.md", "cli/PROTOCOL.md", "cli/README.md", "frontend/AGENTS.md", "docreader/AGENTS.md"}
OCTO_DOC_PREFIXES = ("docs/", "deploy/octo/", "internal/im/octo/", "patches/octo/", "tests/octo-agent-eval/", ".agents/")
VERSION_SOURCES = {
    "VERSION": lambda p: p.read_text(encoding="utf-8").strip(),
    "frontend/package.json": lambda p: json.loads(p.read_text(encoding="utf-8"))["version"],
    "frontend/package-lock.json": lambda p: json.loads(p.read_text(encoding="utf-8"))["version"],
    "helm/Chart.yaml": lambda p: {"appVersion": re.search(r"^appVersion:\s*[\"']?([^\"'\s]+)", t := p.read_text(encoding="utf-8"), re.M).group(1),
                                  "version": re.search(r"^version:\s*[\"']?([^\"'\s]+)", t, re.M).group(1)},
}
CREDENTIAL_PATTERNS = [
    ("私钥内容", re.compile(r"-----BEGIN (?:RSA |EC |OPENSSH |DSA )?PRIVATE KEY-----")),
    ("已知令牌前缀", re.compile(r"\b(?:sk-[A-Za-z0-9]{20,}|ghp_[A-Za-z0-9]{30,}|github_pat_[A-Za-z0-9_]{20,}|gho_[A-Za-z0-9]{20,}|xox[baprs]-[A-Za-z0-9-]{10,}|AKID[A-Za-z0-9]{20,}|AKIA[0-9A-Z]{16})\b")),
    ("凭据赋值", re.compile(r"(?i)\b(?:password|passwd|secret|token|api[_-]?key|bearer)\s*[:=]\s*['\"]?[A-Za-z0-9_./+=-]{12,}")),
    ("数据库连接凭据", re.compile(r"postgres(?:ql)?://(?!.*(?:<[^>]+>|change-me|\$\{?[A-Z_]+))[^:\s/@]+:[^@\s]+@")),
]
TOPOLOGY_PATTERNS = [("特定主机拓扑标识", re.compile(r"(?:desktop-l9fnllu|Deploy-Engine|/srv/octo-|octo-isolated-\d{8}|\.ts\.net\b)", re.IGNORECASE))]
SECRET_PATTERNS = CREDENTIAL_PATTERNS + TOPOLOGY_PATTERNS + [
    ("内网 IP", re.compile(r"(?<![\d.])(?:10\.\d{1,3}\.\d{1,3}\.\d{1,3}|172\.(?:1[6-9]|2\d|3[01])\.\d{1,3}\.\d{1,3}|192\.168\.\d{1,3}\.\d{1,3}|100\.(?:6[4-9]|[7-9]\d|1[01]\d|12[0-7])\.\d{1,3}\.\d{1,3})(?![\d.])")),
]
MIGRATION_FILE = re.compile(r"\b\d{6}_[A-Za-z0-9_]+\.(?:up|down)\.sql\b")
ENV_NAME = re.compile(r"`([A-Z][A-Z0-9]*(?:_[A-Z0-9]+)+)`")
LINK = re.compile(r"!?\[(?:[^\]\\]|\\.)*\]\(\s*<?([^\s)>]+)>?(?:\s+[^)]*?)?\s*\)")
HTML_LINK = re.compile(r"\b(?:src|href)\s*=\s*[\"']([^\"']+)[\"']")
REFERENCE = re.compile(r"^ {0,3}\[[^\]]+\]:\s*<?(\S+?)>?(?:\s|$)")
EXTERNAL = re.compile(r"^(?:[a-z][a-z0-9+.-]*:|//)", re.IGNORECASE)
PLACEHOLDER = re.compile(r"[<>{}|\s]")


class Findings:
    def __init__(self): self.items = []
    def add(self, check, path, line, message):
        try: loc = path.relative_to(ROOT).as_posix() if path else "-"
        except ValueError: loc = str(path)
        self.items.append((check, loc, line, message))
    def extend_check(self, check): return [i for i in self.items if i[0] == check]


def read_text(path: Path):
    try:
        with open(path, "r", encoding="utf-8", newline="") as handle: return handle.read()
    except UnicodeDecodeError as error: raise ValueError(f"{path.relative_to(ROOT).as_posix()} 不是 UTF-8 编码（{error}）") from error


def prose_lines(text):
    fence = None
    for number, line in enumerate(text.split("\n"), 1):
        if marker := re.match(r"^\s{0,3}(`{3,}|~{3,})", line):
            char = marker.group(1)[0]
            fence = char if fence is None else (None if fence == char else fence)
        elif fence is None: yield number, line


def tracked_paths(*options):
    env = dict(os.environ, GIT_OPTIONAL_LOCKS="0")
    res = subprocess.run(["git", "-C", str(ROOT), "ls-files", "-z", *options], capture_output=True, env=env)
    if res.returncode != 0: raise RuntimeError(res.stderr.decode("utf-8", "replace").strip() or "git ls-files 失败")
    return [p.decode("utf-8") for p in res.stdout.split(b"\0") if p]


def is_fixture(path): return path.startswith("testdata/") or "/testdata/" in path or "/fixtures/" in path
def is_octo_doc(path):
    return not path.startswith("docs/history/") and (path in OCTO_DOC_FILES or path.startswith(OCTO_DOC_PREFIXES))


def doc_files(tracked=None):
    paths = tracked_paths() if tracked is None else tracked
    return [ROOT / p for p in paths if p.lower().endswith(".md") and not is_fixture(p) and is_octo_doc(p)]


def other_markdown(tracked, octo_docs):
    octo = {p.relative_to(ROOT).as_posix() for p in octo_docs}
    return [ROOT / n for n in tracked if n.lower().endswith(".md") and n not in octo and not is_fixture(n)
            and (not n.startswith("docs/history/") or n == "docs/history/README.md")]


_anchor_cache = {}
def anchors(path: Path):
    if path in _anchor_cache: return _anchor_cache[path]
    found, seen = set(), {}
    if path.is_file() and path.suffix.lower() == ".md":
        for _, line in prose_lines(read_text(path)):
            if m := re.match(r"^ {0,3}#{1,6}\s+(.*?)\s*#*\s*$", line):
                h = re.sub(r"<[^>]+>", "", re.sub(r"\[([^\]]*)\]\([^)]*\)", r"\1", re.sub(r"`([^`]*)`", r"\1", m.group(1)))).strip().lower()
                base = re.sub(r"[^\w\- ]", "", h).replace(" ", "-")
                count = seen.get(base, 0); seen[base] = count + 1
                found.add(base if count == 0 else f"{base}-{count}")
            found.update(re.findall(r"<a\s+(?:id|name)=[\"']([^\"']+)[\"']", line))
    _anchor_cache[path] = found
    return found


def check_links(files, findings):
    loose = lambda a: re.sub(r"[^0-9a-z\w]", "", a.lower())
    for path in files:
        try: rel_path = path.relative_to(ROOT).as_posix()
        except ValueError: rel_path = path.as_posix()
        for number, line in prose_lines(read_text(path)):
            targets = [m.group(1) for m in LINK.finditer(line)] + [m.group(1) for m in HTML_LINK.finditer(line)]
            if ref := REFERENCE.match(line): targets.append(ref.group(1))
            for target in targets:
                target = target.strip()
                if not target or EXTERNAL.match(target) or PLACEHOLDER.search(target): continue
                loc, _, frag = target.partition("#")
                loc, frag = urllib.parse.unquote(loc.split("?")[0]), urllib.parse.unquote(frag)
                if not loc: resolved = path
                else:
                    resolved = ((ROOT / loc[1:]) if loc.startswith("/") else (path.parent / loc)).resolve()
                    if not resolved.exists(): findings.add("links", path, number, f"链接目标不存在：{target}"); continue
                    try: rel_target = resolved.relative_to(ROOT).as_posix()
                    except ValueError: rel_target = ""
                    if rel_target in FROZEN_HISTORY_TARGETS and rel_path not in HISTORY_REF_EXEMPT:
                        findings.add("links", path, number, f"现行文档不得引用已冻结的历史文件：{target}"); continue
                if frag and resolved.suffix.lower() == ".md":
                    known = anchors(resolved)
                    if frag not in known and loose(frag) not in {loose(a) for a in known}:
                        findings.add("links", path, number, f"锚点不存在：{target}")


def changelog_base(base=None):
    def git(*args):
        return subprocess.run(["git", "--no-replace-objects", *args], cwd=ROOT, capture_output=True, timeout=30,
                              env={**os.environ, "GIT_NO_LAZY_FETCH": "1"}, check=True).stdout.decode("utf-8")
    if base is None:
        if not (ROOT / ".git").exists(): return None
        base = "HEAD^1" if os.environ.get("GITHUB_EVENT_NAME") == "pull_request" else "refs/remotes/origin/main"
        try: git("rev-parse", "--verify", "--quiet", base + "^{commit}")
        except subprocess.CalledProcessError: return None
    oid = git("rev-parse", "--verify", "--end-of-options", base + "^{commit}").strip()
    return git("show", git("merge-base", "HEAD", oid).strip() + ":CHANGELOG.md")


def check_versions(findings, base=None):
    try: expected = VERSION_SOURCES["VERSION"](ROOT / "VERSION")
    except (OSError, ValueError) as err: findings.add("versions", ROOT / "VERSION", 0, f"无法读取版本号：{err}"); return
    notes = ROOT / "CHANGELOG.md"
    if notes.is_file():
        cur = read_text(notes)
        for line, reason in octo_changelog.validate(cur, expected.lstrip("v")): findings.add("changelog", notes, line, reason)
        try:
            prev = changelog_base(base)
            if prev is None: print("changelog: 缺少可用的本地基线，仅检查格式。可用 --base 指定已获取的基线。")
            else:
                for line, reason in octo_changelog.published_changes(prev, cur): findings.add("changelog", notes, line, reason)
        except (subprocess.SubprocessError, OSError, ValueError): findings.add("changelog", notes, 0, "无法读取日志基线，请核对 --base 与本地提交历史")
    else: findings.add("changelog", notes, 0, "缺少更新日志")
    for name, loader in VERSION_SOURCES.items():
        path = ROOT / name
        try: val = loader(path)
        except (OSError, ValueError, KeyError, AttributeError) as err: findings.add("versions", path, 0, f"无法解析版本号：{err}"); continue
        for key, actual in (val if isinstance(val, dict) else {"version": val}).items():
            if actual.lstrip("v") != expected.lstrip("v"): findings.add("versions", path, 0, f"{key} 是 {actual}，根 VERSION 是 {expected}；两处必须一致")


def check_secrets(files, findings, patterns=SECRET_PATTERNS):
    for path in files:
        try: text = read_text(path)
        except (OSError, ValueError) as err: findings.add("secrets", path, 0, f"无法读取（{err}）"); continue
        for number, line in enumerate(text.split("\n"), 1):
            for label, pat in patterns:
                if pat.search(line): findings.add("secrets", path, number, f"疑似{label}，请移出已跟踪文档")


def check_facts(files, findings):
    known = {p.name for p in (ROOT / "migrations").glob("**/*") if p.is_file()}
    for path in files:
        for number, line in prose_lines(read_text(path)):
            for name in MIGRATION_FILE.findall(line):
                if name not in known: findings.add("facts", path, number, f"引用的迁移文件不存在：{name}")
    for rel, needle, msg in (
        ("deploy/octo/compose.yaml", "AUTO_RECOVER_DIRTY=${AUTO_RECOVER_DIRTY:-false}", "compose.yaml 的 AUTO_RECOVER_DIRTY 默认值必须为 false"),
        ("deploy/octo/compose.env.example", "AUTO_RECOVER_DIRTY=false", "compose.env.example 的 AUTO_RECOVER_DIRTY 默认值必须为 false"),
    ):
        if (p := ROOT / rel).is_file() and needle not in read_text(p): findings.add("facts", p, 0, msg)


def check_layout(tracked, ignored, findings):
    for path in tracked:
        if path.split("/")[0] in LOCAL_ONLY_DIRS: findings.add("layout", ROOT / path, 0, "本机专有目录里的文件不能入库")
        elif path in ignored and path not in TRACKED_DESPITE_IGNORE: findings.add("layout", ROOT / path, 0, "被 .gitignore 忽略的文件被强行加入")
        elif path.startswith("docs/history/") and path not in HISTORY_FILES: findings.add("layout", ROOT / path, 0, "docs/history/ 已冻结，不能新增文件")


def env_names_in(text):
    return {n for _, line in prose_lines(text) for n in ENV_NAME.findall(line)}


def env_names_defined_outside_markdown(names):
    if not names: return set()
    cmd = ["git", "-C", str(ROOT), "grep", "-h", "-o", "-w", "-F", *[x for n in sorted(names) for x in ("-e", n)], "--", ":!*.md", ":!docs/history"]
    res = subprocess.run(cmd, capture_output=True, env=dict(os.environ, GIT_OPTIONAL_LOCKS="0"))
    if res.returncode not in (0, 1): raise RuntimeError(res.stderr.decode("utf-8", "replace").strip() or "git grep 失败")
    return {line.strip() for line in res.stdout.decode("utf-8", "replace").splitlines() if line.strip()}


def check_env_names(files, findings):
    mentioned = []
    for path in files:
        try:
            for number, line in prose_lines(read_text(path)):
                mentioned.extend((path, number, n) for n in ENV_NAME.findall(line))
        except (OSError, ValueError) as err: findings.add("facts", path, 0, f"无法读取文档（{err}）")
    try: defined = env_names_defined_outside_markdown({n for _, _, n in mentioned})
    except (OSError, RuntimeError) as err: findings.add("facts", None, 0, f"无法核对环境变量名：{err}"); return
    for path, number, name in mentioned:
        if name not in defined: findings.add("facts", path, number, f"环境变量 `{name}` 在代码和配置里找不到；改名时同步改文档")


def main(argv=None):
    p = argparse.ArgumentParser(description="检查项目文档与发布记录", allow_abbrev=False)
    p.add_argument("--base", help="指定本地基线引用，核对与 HEAD 共同祖先的已发布记录")
    args = p.parse_args(argv)
    findings, tracked = Findings(), []
    try:
        tracked = tracked_paths()
        check_layout(tracked, set(tracked_paths("-i", "-c", "--exclude-per-directory=.gitignore")), findings)
    except (OSError, RuntimeError, ValueError) as err: findings.add("layout", None, 0, f"无法检查文件布局：{err}")
    octo_docs = [p for p in doc_files(tracked) if p.is_file()]
    others = [p for p in other_markdown(tracked, octo_docs) if p.is_file()]
    check_links(octo_docs + others, findings)
    check_versions(findings, args.base)
    check_secrets(octo_docs + ([ROOT / "docs/roadmap/octo-rag/progress.json"] if (ROOT / "docs/roadmap/octo-rag/progress.json").is_file() else []), findings)
    check_secrets(others, findings, CREDENTIAL_PATTERNS)
    check_facts(octo_docs, findings)
    check_env_names(octo_docs, findings)
    for check in ("links", "versions", "changelog", "secrets", "facts", "layout"):
        items = findings.extend_check(check)
        print(f"{check}: {'ok' if not items else str(len(items)) + ' problem(s)'}")
        for _, loc, line, msg in items: print(f"  {f'{loc}:{line}' if line else loc}: {msg}")
    total = len(findings.items)
    print(f"docs checked: {len(octo_docs)}; problems: {total}")
    return 1 if total else 0


if __name__ == "__main__": sys.stdout.reconfigure(encoding="utf-8"); sys.exit(main())
