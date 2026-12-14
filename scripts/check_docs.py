#!/usr/bin/env python3
"""Check the Octo documentation set.

Six read-only checks, run by CI and before committing doc changes
(`python3 scripts/check_docs.py`, works from any directory):

  changelog release dates, version order, unique categories and product topics
  links     relative links in the Octo docs resolve, and their anchors exist
  versions  the files that docs/workflow/development.md says must stay in sync
            all carry the same version as the root VERSION
  secrets   no credential-like strings in any tracked Markdown outside test
            fixtures, and no private IP literals in the Octo docs
  facts     what the docs quote from the code still matches the code: numbers,
            environment variable names, the interface labels configuration.md
            quotes, the CI check names development.md lists, migration files
  layout    tracked files sit where AGENTS.md says they may: nothing from a
            local-only directory, nothing forced in past .gitignore, no new
            top-level entry, and every Markdown file registered

The exit status is non-zero when any check fails.
"""
from __future__ import annotations

import argparse
import fnmatch
import json
import os
import re
import subprocess
import sys
import urllib.parse
from pathlib import Path

if __package__:
    from . import octo_changelog, octo_roadmap
else:
    import octo_changelog
    import octo_roadmap

ROOT = Path(__file__).resolve().parents[1]

# The Octo documentation set. Frozen files under docs/history/ are not checked
# (only the directory's README): their links were re-pointed once and they are
# never edited again. the other upstream sub-projects keep
# their own docs and tooling.
DOC_FILES = [
    "docs/guides/README.md",
    "AGENTS.md",
    "README.md",
    "CHANGELOG.md",
    "SECURITY.md",
    "cli/AGENTS.md",
    "cli/README.md",
    "frontend/AGENTS.md",
    "docreader/AGENTS.md",
    "docs/README.md",
    "docs/LITE.md",
    "docs/history/README.md",
]
DOC_GLOBS = [
    "docs/guides/0*/*.md",
    "docs/product/*.md",
    "docs/ops/*.md",
    "docs/workflow/*.md",
    "docs/roadmap/octo-rag/*.md",
    "deploy/octo/*.md",
    "internal/im/octo/*.md",
    "patches/octo/*.md",
    "tests/octo-agent-eval/*.md",
    ".agents/skills/*/SKILL.md",
]

# Where tracked files may live. AGENTS.md ("文件与文档") states the rules;
# these lists make them stick, because this script runs before every commit and
# as a required check on every PR. Adding to a list is a deliberate act: do it
# in the same commit and say why.

# Directories that hold work from one machine. .gitignore excludes them, so a
# tracked path inside one was forced in.
LOCAL_ONLY_DIRS = (".scratch", "graphify-out", "本地运维资料")

# Tracked files that match a .gitignore rule for reasons that predate these
# checks. Any other tracked file matching an ignore rule is rejected.
TRACKED_DESPITE_IGNORE = {
    "docreader/.pylintrc",
    "helm/.helmignore",
    "packages/.gitkeep",
}

# The top level is closed.
ROOT_FILES = {
    ".air.toml",
    ".dockerignore",
    ".env.example",
    ".env.lite.example",
    ".gitattributes",
    ".gitignore",
    ".golangci.yml",
    "AGENTS.md",
    "CHANGELOG.md",
    "LICENSE",
    "Makefile",
    "README.md",
    "SECURITY.md",
    "THIRD_PARTY_NOTICES.md",
    "VERSION",
    "docker-compose.dev.yml",
    "docker-compose.yml",
    "go.mod",
    "go.sum",
    "rerank_server_demo.py",
    "test_agent_config.sh",
}
ROOT_DIRS = {
    ".agents",
    ".github",
    "Formula",
    "cli",
    "client",
    "cmd",
    "config",
    "dataset",
    "deploy",
    "docker",
    "docreader",
    "docs",
    "examples",
    "frontend",
    "helm",
    "internal",
    "licenses",
    "mcp-server",
    "migrations",
    "miniprogram",
    "misc",
    "packages",
    "patches",
    "scripts",
    "skills",
    "testdata",
    "tests",
    "third_party",
}

# docs/history/ is frozen: nothing is added and nothing is checked there.
HISTORY_FILES = {
    "docs/history/CHANGELOG-upstream.md",
    "docs/history/OCTO-PLAN.md",
    "docs/history/OCTO-STATUS.md",
    "docs/history/README.md",
    "docs/history/prototypes/knowledge-ops-v2.html",
    "docs/history/release-v0.8.3-audit.md",
}

# Files under docs/ that are not documentation pages: the generated API
# reference and the images that pages embed.
DOC_RESOURCE_FILES = {
    "docs/guides/embed.go",
    "docs/docs.go",
    "docs/octo_guides.go",  # Go embed declarations for the four public Octo product guides.
    "docs/swagger.json",
    "docs/swagger.yaml",
    "docs/swagger_contract_test.go",
    "docs/swagger_sync_test.go",
    # Ported from upstream with their commits: swag reads this override file,
    # and the design note arrived with the Confluence table fix.
    "docs/swag.overrides",
    "docs/design/confluence-table-markdown.md",
}
DOC_RESOURCE_PREFIXES = (
    "docs/guides/screenshots/",
    "docs/images/",
    # Upstream keeps trace/trace-settings screenshots here; the ported docs
    # reference them by relative path.
    "docs/assets/",
)
DOC_ASSET_SUFFIXES = (".png", ".jpg", ".jpeg", ".gif", ".svg", ".webp")

DOC_PAGE = re.compile(r"(product|ops|workflow|roadmap/octo-rag)/([^/]+)\.md$")

# Markdown outside the Octo documentation set that ships with the code. It is
# left unchecked and is not a place to add to: new documentation goes under
# docs/ and is registered in DOC_FILES or DOC_GLOBS. Test
# fixtures are exempt and not listed.
UPSTREAM_MARKDOWN = {
    "examples/mcp-demo/sample-data/01-产品手册-智能家居中控.md",
    "examples/mcp-demo/sample-data/02-会议纪要-Q1产品规划.md",
    "examples/mcp-demo/sample-data/03-员工手册-报销与休假.md",
    "examples/mcp-demo/sample-data/04-技术方案-售后知识库POC.md",
    ".github/pull_request_template.md",
    # the noVNC e2e notes that ship with the lazy-load change
    "frontend/e2e/README.md",
    "frontend/e2e/novnc.md",
    "cli/CHANGELOG.md",
    "cli/skills/octo-rag-search/SKILL.md",
    "cli/skills/octo-rag-search/references/chat.md",
    "cli/skills/octo-rag-search/references/search-chunks.md",
    "cli/skills/octo-shared/SKILL.md",
    "client/README.md",
    "client/README_EN.md",
    "cmd/milvus-migrate/README.md",
    "dataset/README_zh.md",
    "docreader/README.md",
    "docreader/THIRD_PARTY_NOTICES.md",
    "examples/mcp-demo/README.md",
    "examples/skills/README.md",
    "examples/skills/pdf-processing/FORMS.md",
    "examples/skills/pdf-processing/SKILL.md",
    "frontend/tests/source-locate/README.md",
    "helm/README.md",
    "internal/application/access/README.md",
    "internal/application/attachment/README.md",
    "internal/datasource/CONNECTOR_IMPLEMENTATION_GUIDE.md",
    "internal/datasource/README.md",
    "internal/datasource/connector/github/README.md",
    "internal/event/SUMMARY.md",
    "internal/event/usage_example.md",
    "internal/modelcontext/README.md",
    "internal/textconv/data/README.md",
    "mcp-server/CHANGELOG.md",
    "mcp-server/EXAMPLES.md",
    "mcp-server/INSTALL.md",
    "mcp-server/MCP_CONFIG.md",
    "mcp-server/PROJECT_SUMMARY.md",
    "mcp-server/README.md",
    "migrations/mysql/README.md",
    "miniprogram/README.md",
    "misc/intro-video/README.md",
    "packages/dsh-weknora/README.md",
    "packages/dsh-weknora/README_CN.md",
    "scripts/browserskill.md",
    "scripts/cloud-image/README.md",
    "skills/executive-pptx/SKILL.md",
    "third_party/anydoc-go/README.md",
    "third_party/anydoc-go/UPGRADE-0.2.4.md",
}

# development.md §7: the root VERSION is the single source of truth.
def _read_version_file(path: Path) -> str:
    return path.read_text(encoding="utf-8").strip()


def _read_package_version(path: Path) -> str:
    return json.loads(path.read_text(encoding="utf-8"))["version"]


def _read_chart_version(path: Path) -> dict:
    text = path.read_text(encoding="utf-8")
    return {
        "appVersion": re.search(r"^appVersion:\s*[\"']?([^\"'\s]+)", text, re.M).group(1),
        "version": re.search(r"^version:\s*[\"']?([^\"'\s]+)", text, re.M).group(1),
    }


VERSION_SOURCES = {
    "VERSION": _read_version_file,
    "frontend/package.json": _read_package_version,
    "frontend/package-lock.json": _read_package_version,
    "helm/Chart.yaml": _read_chart_version,
}

# Frozen historical files that live docs must not cite as current truth or procedure.
FROZEN_HISTORY_TARGETS = {
    "docs/history/OCTO-PLAN.md",
    "docs/history/OCTO-STATUS.md",
}
HISTORY_REF_EXEMPT = {
    "docs/README.md",
    "docs/history/README.md",
    "docs/ops/releases.md",
}

# The repository is public. These are tripwires for the worst cases, not a
# substitute for review.
CREDENTIAL_PATTERNS = [
    ("私钥内容", re.compile(r"-----BEGIN (?:RSA |EC |OPENSSH |DSA )?PRIVATE KEY-----")),
    (
        "已知令牌前缀",
        re.compile(
            r"\b(?:sk-[A-Za-z0-9]{20,}|ghp_[A-Za-z0-9]{30,}|github_pat_[A-Za-z0-9_]{20,}"
            r"|gho_[A-Za-z0-9]{20,}|xox[baprs]-[A-Za-z0-9-]{10,}|AKID[A-Za-z0-9]{20,}|AKIA[0-9A-Z]{16})\b"
        ),
    ),
    (
        "凭据赋值",
        re.compile(
            r"(?i)\b(?:password|passwd|secret|token|api[_-]?key|bearer)\s*[:=]\s*['\"]?"
            r"[A-Za-z0-9_./+=-]{12,}"
        ),
    ),
    (
        "数据库连接凭据",
        re.compile(r"postgres(?:ql)?://(?!.*(?:<[^>]+>|change-me|\$\{?[A-Z_]+))[^:\s/@]+:[^@\s]+@"),
    ),
]
TOPOLOGY_PATTERNS = [
    (
        "特定主机拓扑标识",
        re.compile(r"(?:desktop-l9fnllu|Deploy-Engine|/srv/octo-|octo-isolated-\d{8})", re.IGNORECASE),
    ),
]
# Private addresses and host-specific topology identifiers are only a deployment's
# private business, so upstream material may keep its own examples; the Octo docs may not.
SECRET_PATTERNS = CREDENTIAL_PATTERNS + TOPOLOGY_PATTERNS + [
    (
        "内网 IP",
        re.compile(
            r"(?<![\d.])(?:10\.\d{1,3}\.\d{1,3}\.\d{1,3}"
            r"|172\.(?:1[6-9]|2\d|3[01])\.\d{1,3}\.\d{1,3}"
            r"|192\.168\.\d{1,3}\.\d{1,3}"
            r"|100\.(?:6[4-9]|[7-9]\d|1[01]\d|12[0-7])\.\d{1,3}\.\d{1,3})(?![\d.])"
        ),
    ),
]


class Fact:
    """A number the docs quote from code: (code file, regex) -> (doc file, text)."""

    def __init__(self, name, code, pattern, convert, doc, expect):
        self.name = name
        self.code = ROOT / code
        self.pattern = re.compile(pattern, re.M)
        self.convert = convert
        self.doc = ROOT / doc
        self.expect = expect


FACTS = [
    Fact(
        "IM 沙箱 CPU 上限",
        "internal/sandbox/im_policy.go",
        r"IMMaxCPU\s*=\s*([\d.]+)",
        lambda m: str(int(float(m))),
        "docs/product/im-sandbox.md",
        lambda n: f"CPU {n} 核",
    ),
    Fact(
        "IM 沙箱内存上限",
        "internal/sandbox/im_policy.go",
        r"IMMaxMemoryBytes\s+int64\s*=\s*(\d+)\s*\*\s*1024\s*\*\s*1024\s*\*\s*1024",
        lambda m: m,
        "docs/product/im-sandbox.md",
        lambda n: f"内存 {n} GiB",
    ),
    Fact(
        "IM 沙箱 PIDs 上限",
        "internal/sandbox/im_policy.go",
        r"IMMaxPIDs\s+int64\s*=\s*(\d+)",
        lambda m: m,
        "docs/product/im-sandbox.md",
        lambda n: f"PIDs {n}",
    ),
    Fact(
        "/workspace tmpfs 大小",
        "internal/sandbox/im_docker_budget.go",
        r'imWorkspaceTmpfs\s*=\s*"[^"]*?size=(\d+)',
        lambda m: str(int(m) // (1024 * 1024)),
        "docs/product/im-sandbox.md",
        lambda n: f"{n} MiB `/workspace`",
    ),
    Fact(
        "/tmp tmpfs 大小",
        "internal/sandbox/im_docker_budget.go",
        r'imTmpTmpfs\s*=\s*"[^"]*?size=(\d+)',
        lambda m: str(int(m) // (1024 * 1024)),
        "docs/product/im-sandbox.md",
        lambda n: f"{n} MiB `/tmp`",
    ),
    Fact(
        "IM 沙箱命令超时",
        "internal/sandbox/im_policy.go",
        r"IMMaxCommandTime\s*=\s*(\d+)\s*\*\s*time\.Second",
        lambda m: m,
        "docs/product/im-sandbox.md",
        lambda n: f"{n} 秒",
    ),
    Fact(
        "IM 沙箱枚举超时",
        "internal/sandbox/im_policy.go",
        r"IMMaxListingTime\s*=\s*(\d+)\s*\*\s*time\.Second",
        lambda m: m,
        "docs/product/im-sandbox.md",
        lambda n: f"运行 {n} 秒",
    ),
    Fact(
        "IM 沙箱单流输出上限",
        "internal/sandbox/im_policy.go",
        r"IMMaxOutputBytes\s*=\s*(\d+)\s*\*\s*1024",
        lambda m: str(int(m) // 2),
        "docs/product/im-sandbox.md",
        lambda n: f"各最多 {n} KiB",
    ),
    Fact(
        "沙箱同时运行的容器数",
        "deploy/octo/sandbox-limit.py",
        r"^LIMIT\s*=\s*(\d+)",
        lambda m: m,
        "docs/ops/maintenance.md",
        lambda n: f"最多 {n} 个容器",
    ),
    Fact(
        "沙箱准入文档容器数",
        "deploy/octo/sandbox-limit.py",
        r"^LIMIT\s*=\s*(\d+)",
        lambda m: m,
        "deploy/octo/README.md",
        lambda n: f"限制为 {n} 个",
    ),
    Fact(
        "Embedding 适配器监听端口",
        "deploy/octo/embedding-adapter.py",
        r"ThreadingHTTPServer\(\('0\.0\.0\.0',\s*(\d+)\)",
        lambda m: m,
        "docs/ops/runbook.md",
        lambda n: f"`:{n}`",
    ),
    Fact(
        "Embedding 适配器文档端口",
        "deploy/octo/embedding-adapter.py",
        r"ThreadingHTTPServer\(\('0\.0\.0\.0',\s*(\d+)\)",
        lambda m: m,
        "deploy/octo/README.md",
        lambda n: f"`:{n}`",
    ),
    Fact(
        "Embedding 适配器向量维度",
        "deploy/octo/embedding-adapter.py",
        r"^DIMENSIONS\s*=\s*(\d+)",
        lambda m: m,
        "deploy/octo/README.md",
        lambda n: f"维度为 {n}",
    ),
    Fact(
        "SQLite 迁移版本常量",
        "internal/database/migration_sqlite_versioned_schema_test.go",
        r"expectedSQLiteMigrationVersion\s*=\s*(\d+)",
        lambda m: m,
        "docs/ops/runbook.md",
        lambda n: f"当前是 {n}",
    ),
    # The drain queries in release-procedure.md name tables and states; keep
    # them tied to the code that defines those states.
    Fact(
        "消息收件表",
        "migrations/versioned/000124_octo_message_inbox.up.sql",
        r"CREATE TABLE IF NOT EXISTS (\w+)",
        lambda m: m,
        "docs/ops/release-procedure.md",
        lambda n: f"FROM {n}",
    ),
    Fact(
        "消息收件的未完成状态",
        "internal/im/octo/inbox.go",
        r"(\[\]string\{\"queued\", \"processing\", \"reply_pending\"\})",
        lambda m: ", ".join(f"'{name}'" for name in re.findall(r"\"(\w+)\"", m)),
        "docs/ops/release-procedure.md",
        lambda n: f"IN ({n})",
    ),
    Fact(
        "数据源同步的运行中状态",
        "internal/types/datasource.go",
        r'SyncLogStatusRunning\s*=\s*"(\w+)"',
        lambda m: m,
        "docs/ops/release-procedure.md",
        lambda n: f"sync_logs WHERE status = '{n}'",
    ),
    Fact(
        "GitHub 文档同步的运行中状态",
        "internal/types/github_document_sync.go",
        r'GitHubDocumentRunRunning\s*=\s*"(\w+)"',
        lambda m: m,
        "docs/ops/release-procedure.md",
        lambda n: f"github_document_sync_runs WHERE status = '{n}'",
    ),
    Fact(
        "知识解析状态：排队",
        "internal/types/knowledge.go",
        r'ParseStatusPending\s*=\s*"(\w+)"',
        lambda m: m,
        "docs/ops/release-procedure.md",
        lambda n: f"'{n}'",
    ),
    Fact(
        "知识解析状态：处理中",
        "internal/types/knowledge.go",
        r'ParseStatusProcessing\s*=\s*"(\w+)"',
        lambda m: m,
        "docs/ops/release-procedure.md",
        lambda n: f"'{n}'",
    ),
    Fact(
        "知识解析状态：收尾中",
        "internal/types/knowledge.go",
        r'ParseStatusFinalizing\s*=\s*"(\w+)"',
        lambda m: m,
        "docs/ops/release-procedure.md",
        lambda n: f"'{n}'",
    ),
]

MIGRATION_FILE = re.compile(r"\b\d{6}_[A-Za-z0-9_]+\.(?:up|down)\.sql\b")


class Findings:
    def __init__(self):
        self.items = []

    def add(self, check, path, line, message):
        try:
            location = path.relative_to(ROOT).as_posix() if path else "-"
        except ValueError:
            location = str(path)
        self.items.append((check, location, line, message))

    def extend_check(self, check):
        return [item for item in self.items if item[0] == check]


def read_text(path: Path):
    # newline="" keeps line breaks intact so line numbers stay stable.
    try:
        with open(path, "r", encoding="utf-8", newline="") as handle:
            return handle.read()
    except UnicodeDecodeError as error:
        # Name the file: a page that is not UTF-8 cannot be checked, and a bare
        # traceback would not say which one.
        raise ValueError(f"{path.relative_to(ROOT).as_posix()} 不是 UTF-8 编码（{error}）") from error


def doc_files():
    files = [ROOT / name for name in DOC_FILES]
    for pattern in DOC_GLOBS:
        files.extend(sorted(p for p in ROOT.glob(pattern) if p.is_file()))
    return files


def prose_lines(text):
    """Yield (line number, line) for lines outside ``` and ~~~ fences."""
    fence = None
    for number, line in enumerate(text.split("\n"), 1):
        marker = re.match(r"^\s{0,3}(`{3,}|~{3,})", line)
        if marker:
            char = marker.group(1)[0]
            fence = char if fence is None else (None if fence == char else fence)
            continue
        if fence is None:
            yield number, line


def slugify(heading):
    """GitHub-style heading anchor."""
    heading = re.sub(r"`([^`]*)`", r"\1", heading)
    heading = re.sub(r"\[([^\]]*)\]\([^)]*\)", r"\1", heading)
    heading = re.sub(r"<[^>]+>", "", heading)
    heading = heading.strip().lower()
    heading = re.sub(r"[^\w\- ]", "", heading)
    return heading.replace(" ", "-")


def loose(anchor):
    return re.sub(r"[^0-9a-z\w]", "", anchor.lower())


_anchor_cache = {}


def anchors(path: Path):
    if path in _anchor_cache:
        return _anchor_cache[path]
    found = set()
    if path.is_file() and path.suffix.lower() == ".md":
        seen = {}
        for _, line in prose_lines(read_text(path)):
            match = re.match(r"^ {0,3}#{1,6}\s+(.*?)\s*#*\s*$", line)
            if match:
                base = slugify(match.group(1))
                count = seen.get(base, 0)
                seen[base] = count + 1
                found.add(base if count == 0 else f"{base}-{count}")
            found.update(re.findall(r"<a\s+(?:id|name)=[\"']([^\"']+)[\"']", line))
    _anchor_cache[path] = found
    return found


LINK = re.compile(r"!?\[(?:[^\]\\]|\\.)*\]\(\s*<?([^\s)>]+)>?(?:\s+[^)]*?)?\s*\)")
HTML_LINK = re.compile(r"\b(?:src|href)\s*=\s*[\"']([^\"']+)[\"']")
REFERENCE = re.compile(r"^ {0,3}\[[^\]]+\]:\s*<?(\S+?)>?(?:\s|$)")
EXTERNAL = re.compile(r"^(?:[a-z][a-z0-9+.-]*:|//)", re.IGNORECASE)
PLACEHOLDER = re.compile(r"[<>{}|\s]")


def check_links(files, findings):
    for path in files:
        try:
            rel_path = path.relative_to(ROOT).as_posix()
        except ValueError:
            rel_path = path.as_posix()
        for number, line in prose_lines(read_text(path)):
            targets = [m.group(1) for m in LINK.finditer(line)]
            targets += [m.group(1) for m in HTML_LINK.finditer(line)]
            reference = REFERENCE.match(line)
            if reference:
                targets.append(reference.group(1))
            for target in targets:
                target = target.strip()
                if not target or EXTERNAL.match(target) or PLACEHOLDER.search(target):
                    continue
                location, _, fragment = target.partition("#")
                location = urllib.parse.unquote(location.split("?")[0])
                fragment = urllib.parse.unquote(fragment)
                if not location:
                    resolved = path
                else:
                    resolved = (ROOT / location[1:]) if location.startswith("/") else (path.parent / location)
                    resolved = Path(resolved).resolve()
                    if not resolved.exists():
                        findings.add("links", path, number, f"链接目标不存在：{target}")
                        continue
                    try:
                        rel_target = resolved.relative_to(ROOT).as_posix()
                    except ValueError:
                        rel_target = ""
                    if rel_target in FROZEN_HISTORY_TARGETS and rel_path not in HISTORY_REF_EXEMPT:
                        findings.add("links", path, number, f"现行文档不得引用已冻结的历史文件：{target}")
                        continue
                if fragment and resolved.suffix.lower() == ".md":
                    known = anchors(resolved)
                    if fragment not in known and loose(fragment) not in {loose(a) for a in known}:
                        findings.add("links", path, number, f"锚点不存在：{target}")


def changelog_base(base=None):
    """Read the PR base locally only. A shallow checkout may lack its parent."""
    def git(*args):
        return subprocess.run(
            ["git", "--no-replace-objects", *args], cwd=ROOT, capture_output=True, timeout=30,
            env={**os.environ, "GIT_NO_LAZY_FETCH": "1"}, check=True,
        ).stdout.decode("utf-8")

    if base is None:
        if not (ROOT / ".git").exists():
            return None
        if os.environ.get("GITHUB_EVENT_NAME") == "pull_request":
            base = "HEAD^1"
        else:
            base = "refs/remotes/origin/main"
        try:
            git("rev-parse", "--verify", "--quiet", base + "^{commit}")
        except subprocess.CalledProcessError:
            return None
    oid = git("rev-parse", "--verify", "--end-of-options", base + "^{commit}").strip()
    ancestor = git("merge-base", "HEAD", oid).strip()
    return git("show", ancestor + ":CHANGELOG.md")


def check_versions(findings, base=None):
    try:
        expected = _read_version_file(ROOT / "VERSION")
    except (OSError, ValueError) as error:
        findings.add("versions", ROOT / "VERSION", 0, f"无法读取版本号：{error}")
        return
    notes = ROOT / "CHANGELOG.md"
    if notes.is_file():
        current = read_text(notes)
        for line, reason in octo_changelog.validate(current, expected.lstrip("v")):
            findings.add("changelog", notes, line, reason)
        try:
            previous = changelog_base(base)
            if previous is None:
                print("changelog: 缺少可用的本地基线，仅检查格式。可用 --base 指定已获取的基线。")
            else:
                for line, reason in octo_changelog.published_changes(previous, current):
                    findings.add("changelog", notes, line, reason)
        except (subprocess.SubprocessError, OSError, ValueError):
            findings.add("changelog", notes, 0, "无法读取日志基线，请核对 --base 与本地提交历史")
    else:
        findings.add("changelog", notes, 0, "缺少更新日志")
    for name, loader in VERSION_SOURCES.items():
        path = ROOT / name
        try:
            value = loader(path)
        except (OSError, ValueError, KeyError, AttributeError) as error:
            findings.add("versions", path, 0, f"无法解析版本号：{error}")
            continue
        values = value if isinstance(value, dict) else {"version": value}
        for key, actual in values.items():
            if actual.lstrip("v") != expected.lstrip("v"):
                findings.add(
                    "versions",
                    path,
                    0,
                    f"{key} 是 {actual}，根 VERSION 是 {expected}；两处必须一致",
                )


def check_secrets(files, findings, patterns=SECRET_PATTERNS):
    for path in files:
        try:
            text = read_text(path)
        except (OSError, ValueError) as error:
            findings.add("secrets", path, 0, f"无法读取（{error}）")
            continue
        for number, line in enumerate(text.split("\n"), 1):
            for label, pattern in patterns:
                if pattern.search(line):
                    findings.add("secrets", path, number, f"疑似{label}，请移出已跟踪文档")


def other_markdown(tracked, octo_docs):
    """Tracked Markdown outside the Octo documentation set, minus test fixtures
    and the frozen docs/history/: scanned for credentials only."""
    octo = {path.relative_to(ROOT).as_posix() for path in octo_docs}
    pages = []
    for name in tracked:
        if not name.lower().endswith(".md") or name in octo or is_fixture(name):
            continue
        if name.startswith("docs/history/") and name not in DOC_FILES:
            continue
        pages.append(ROOT / name)
    return pages

def check_facts(files, findings):
    for fact in FACTS:
        try:
            text = read_text(fact.code)
        except OSError as error:
            findings.add("facts", fact.code, 0, f"{fact.name}：无法读取代码文件（{error}）")
            continue
        match = fact.pattern.search(text)
        if not match:
            findings.add("facts", fact.code, 0, f"{fact.name}：代码里找不到匹配的模式，请更新 scripts/check_docs.py")
            continue
        expected = fact.expect(fact.convert(match.group(1)))
        try:
            doc_text = read_text(fact.doc)
        except OSError as error:
            findings.add("facts", fact.doc, 0, f"{fact.name}：无法读取文档（{error}）")
            continue
        if expected not in doc_text:
            findings.add(
                "facts",
                fact.doc,
                0,
                f"{fact.name}：代码是“{expected}”，文档里没有找到；改了代码要同步改文档",
            )

    known = {p.name for p in (ROOT / "migrations").glob("**/*") if p.is_file()}
    for path in files:
        for number, line in prose_lines(read_text(path)):
            for name in MIGRATION_FILE.findall(line):
                if name not in known:
                    findings.add("facts", path, number, f"引用的迁移文件不存在：{name}")

    pg_nums = [
        int(m.group(1))
        for p in (ROOT / "migrations/versioned").glob("*.up.sql")
        if (m := re.match(r"^(\d+)_", p.name))
    ]
    if pg_nums:
        latest_pg = max(pg_nums)
        runbook_path = ROOT / "docs/ops/runbook.md"
        if runbook_path.is_file() and f"**{latest_pg}**" not in read_text(runbook_path):
            findings.add(
                "facts",
                runbook_path,
                0,
                f"PostgreSQL 最新迁移版本是 **{latest_pg}**，文档里没有找到；新增迁移后同步更新运维手册",
            )

    compose_path = ROOT / "deploy/octo/compose.yaml"
    if compose_path.is_file() and "AUTO_RECOVER_DIRTY=${AUTO_RECOVER_DIRTY:-false}" not in read_text(compose_path):
        findings.add("facts", compose_path, 0, "compose.yaml 的 AUTO_RECOVER_DIRTY 默认值必须为 false")
    compose_env_path = ROOT / "deploy/octo/compose.env.example"
    if compose_env_path.is_file() and "AUTO_RECOVER_DIRTY=false" not in read_text(compose_env_path):
        findings.add("facts", compose_env_path, 0, "compose.env.example 的 AUTO_RECOVER_DIRTY 默认值必须为 false")


def tracked_paths(*options):
    """Paths in the index, read without taking the index lock (the pre-commit
    hook runs this script while git itself holds that lock)."""
    env = dict(os.environ, GIT_OPTIONAL_LOCKS="0")
    result = subprocess.run(
        ["git", "-C", str(ROOT), "ls-files", "-z", *options], capture_output=True, env=env
    )
    if result.returncode != 0:
        raise RuntimeError(result.stderr.decode("utf-8", "replace").strip() or "git ls-files 失败")
    return [p.decode("utf-8") for p in result.stdout.split(b"\0") if p]


def is_fixture(path):
    return path.startswith("testdata/") or "/testdata/" in path or "/fixtures/" in path


def is_registered_doc(path):
    return path in DOC_FILES or any(fnmatch.fnmatchcase(path, pattern) for pattern in DOC_GLOBS)


def is_doc_asset(path):
    return path.startswith(DOC_RESOURCE_PREFIXES) and path.lower().endswith(DOC_ASSET_SUFFIXES)


def check_layout(tracked, ignored, index_text, findings):
    """`tracked` is what git tracks, `ignored` the subset that matches a
    .gitignore rule, `index_text` the content of docs/README.md."""
    top_level = set()
    for path in tracked:
        top_level.add(path.split("/")[0])
        if path.split("/")[0] in LOCAL_ONLY_DIRS:
            findings.add("layout", ROOT / path, 0, "本机专有目录里的文件不能入库")
        elif path in ignored and path not in TRACKED_DESPITE_IGNORE:
            findings.add("layout", ROOT / path, 0, "被 .gitignore 忽略的文件被强行加入")
        elif path.startswith("docs/"):
            check_docs_tree(path, index_text, findings)
        elif path.lower().endswith(".md") and "/" in path:
            if not (
                is_fixture(path)
                or is_registered_doc(path)
                or path in UPSTREAM_MARKDOWN
            ):
                findings.add(
                    "layout",
                    ROOT / path,
                    0,
                    "未登记的 Markdown 文件；说明只写进已有文档，临时的内容放 .scratch/",
                )
    for entry in sorted(top_level - ROOT_DIRS - ROOT_FILES):
        findings.add("layout", ROOT / entry, 0, "顶层多出未登记的条目；确需新增时在 scripts/check_docs.py 登记")
    for entry in sorted((ROOT_DIRS | ROOT_FILES) - top_level):
        findings.add("layout", ROOT / entry, 0, "顶层条目被删除，但没有更新 scripts/check_docs.py 的清单")


def check_docs_tree(path, index_text, findings):
    rest = path[len("docs/") :]
    if rest == "roadmap/octo-rag/progress.json" and f"({rest})" in index_text:
        return
    if rest.startswith("guides/") and rest.endswith(".md"):
        index = ROOT / "docs/guides/README.md"
        if "(guides/README.md)" not in index_text:
            findings.add("layout", index, 0, "产品参考缺少文档索引入口")
        if rest != "guides/README.md" and not (
            re.fullmatch(r"guides/0[1-7]-[a-z-]+/[^/]+\.md", rest)
            and index.is_file() and f"({rest[7:]})" in read_text(index)
        ):
            findings.add("layout", ROOT / path, 0, "产品参考未登记到 docs/guides/README.md")
        return
    page = DOC_PAGE.match(rest)
    if rest == "README.md" or path in DOC_FILES or path in HISTORY_FILES:
        return
    if page and f"({page.group(1)}/{page.group(2)}.md" in index_text:
        return
    if path in DOC_RESOURCE_FILES or is_doc_asset(path):
        return
    if rest.startswith("history/"):
        findings.add("layout", ROOT / path, 0, "docs/history/ 已冻结，不能新增文件")
    elif page:
        findings.add("layout", ROOT / path, 0, "新文档没有登记到 docs/README.md 的索引")
    else:
        findings.add("layout", ROOT / path, 0, "docs/ 里未登记的文件；新增文档先在已有文档里加小节")


# configuration.md quotes the labels the pages and the Bot show. A label that
# is renamed in the frontend leaves the docs pointing at a name nobody can
# find, and nothing else notices. So every quoted name has to exist verbatim in
# the sources that produce user-facing text. Example questions, concept words
# and section references are exempt; see ui_name_findings.
UI_NAME_PAGES = ("docs/product/configuration.md", "docs/product/knowledge-ops.md")
UI_NAME_SCAN_ROOTS = ("frontend/src", "internal/im/octo", "internal/octobusiness")
UI_NAME_SUFFIXES = (".vue", ".ts", ".tsx", ".js", ".json", ".go")
UI_NAME_CONCEPTS = {"待审核草稿"}  # the page itself says this is not a real state
UI_NAME_SENTENCE = re.compile(r"[？?。！；，]")
UI_NAME_QUOTE = re.compile(r"[“「]([^“”「」]+)[”」]")
UI_NAME_HEADING = re.compile(r"^ {0,3}#{1,6}\s+(.*?)\s*#*\s*$")
UI_NAME_TABLE_ROW = re.compile(r"^\s*\|.*\|\s*$")

# An environment variable the docs name in backticks has to exist in the code
# or the configuration, or a renamed variable quietly stays in the docs. Only
# a name that fills the whole span counts, so paths and assignments do not.
ENV_NAME = re.compile(r"`([A-Z][A-Z0-9]*(?:_[A-Z0-9]+)+)`")

# development.md §4 names the CI checks in bold, as nested list items. A
# renamed job has to be reflected there, or the next agent waits for a check
# that does not exist.
CI_NAMES_DOC = "docs/workflow/development.md"
CI_NAMES_SECTION = re.compile(r"^## 4\..*?$(.*?)(?=^## |\Z)", re.M | re.S)
CI_NAMES_LIST_ITEM = re.compile(r"^\s+-\s+")
CI_NAMES_BOLD = re.compile(r"\*\*(.+?)\*\*")
CI_NAMES_WORKFLOW_NAME = re.compile(r"^name:\s*(.+?)\s*$", re.M)
CI_NAMES_JOBS = re.compile(r"^jobs:\s*$(.*?)(?=^\S|\Z)", re.M | re.S)
CI_NAMES_JOB_ID = re.compile(r"^ {2}([A-Za-z0-9_-]+):", re.M)
CI_NAMES_JOB_NAME = re.compile(r"^ {4}name:\s*(.+?)\s*$", re.M)
CI_NAMES_EXPRESSION = re.compile(r"\$\{\{[^}]*\}\}")


def _scan_corpus(roots, suffixes):
    parts = []
    for root in roots:
        base = ROOT / root
        if not base.is_dir():
            continue
        for path in sorted(base.rglob("*")):
            if not path.is_file() or path.suffix.lower() not in suffixes or "node_modules" in path.parts:
                continue
            try:
                parts.append(read_text(path))
            except (OSError, ValueError):
                pass
    return "\n".join(parts)


def ui_name_findings(text, corpus):
    """(line number, name) for every quoted label in `text` that `corpus` lacks."""
    headings = set()
    example_columns = set()
    for _, line in prose_lines(text):
        heading = UI_NAME_HEADING.match(line)
        if heading:
            headings.add(heading.group(1).strip())
        if UI_NAME_TABLE_ROW.match(line):
            cells = [cell.strip() for cell in line.strip().strip("|").split("|")]
            example_columns.update(i for i, cell in enumerate(cells) if "自然语言" in cell)
    missing = []
    for number, line in prose_lines(text):
        for match in UI_NAME_QUOTE.finditer(line):
            if UI_NAME_TABLE_ROW.match(line) and line[: match.start()].count("|") - 1 in example_columns:
                continue
            name = match.group(1).strip()
            if len(name) > 40 or name in UI_NAME_CONCEPTS or UI_NAME_SENTENCE.search(name):
                continue
            parts = [part.strip() for part in name.split("→")] if "→" in name else [name]
            missing.extend((number, part) for part in parts if part and part not in headings and part not in corpus)
    return missing


def check_ui_names(files, findings):
    pages = [path for path in files if path.relative_to(ROOT).as_posix() in UI_NAME_PAGES]
    if not pages:
        return
    corpus = _scan_corpus(UI_NAME_SCAN_ROOTS, UI_NAME_SUFFIXES)
    for path in pages:
        try:
            text = read_text(path)
        except (OSError, ValueError) as error:
            findings.add("facts", path, 0, f"无法读取文档（{error}）")
            continue
        for number, name in ui_name_findings(text, corpus):
            findings.add(
                "facts",
                path,
                number,
                f"界面名称在页面源码里找不到：“{name}”；界面改名时同步改文档，概念词加进 UI_NAME_CONCEPTS",
            )


def env_names_defined_outside_markdown(names):
    """The subset of `names` that also occurs as a whole word in a tracked file
    other than Markdown: code, workflows, Compose files, env examples."""
    if not names:
        return set()
    command = ["git", "-C", str(ROOT), "grep", "-h", "-o", "-w", "-F"]
    for name in sorted(names):
        command += ["-e", name]
    command += ["--", ":!*.md", ":!docs/history"]
    result = subprocess.run(command, capture_output=True, env=dict(os.environ, GIT_OPTIONAL_LOCKS="0"))
    if result.returncode not in (0, 1):
        raise RuntimeError(result.stderr.decode("utf-8", "replace").strip() or "git grep 失败")
    return {line.strip() for line in result.stdout.decode("utf-8", "replace").splitlines() if line.strip()}


def env_names_in(text):
    """Environment variable names that the prose of `text` sets in backticks."""
    names = set()
    for _, line in prose_lines(text):
        names.update(ENV_NAME.findall(line))
    return names


def check_env_names(files, findings):
    mentioned = []
    for path in files:
        try:
            for number, line in prose_lines(read_text(path)):
                mentioned.extend((path, number, name) for name in ENV_NAME.findall(line))
        except (OSError, ValueError) as error:
            findings.add("facts", path, 0, f"无法读取文档（{error}）")
    try:
        defined = env_names_defined_outside_markdown({name for _, _, name in mentioned})
    except (OSError, RuntimeError) as error:
        findings.add("facts", None, 0, f"无法核对环境变量名：{error}")
        return
    for path, number, name in mentioned:
        if name not in defined:
            findings.add("facts", path, number, f"环境变量 `{name}` 在代码和配置里找不到；改名时同步改文档")


def workflow_check_names(texts):
    """Workflow names, job names and job ids found in the text of workflow files."""
    known = set()
    for text in texts:
        workflow = CI_NAMES_WORKFLOW_NAME.search(text)
        if workflow:
            known.add(workflow.group(1).strip("'\""))
        jobs = CI_NAMES_JOBS.search(text)
        if jobs:
            known.update(CI_NAMES_JOB_ID.findall(jobs.group(1)))
            known.update(name.strip("'\"") for name in CI_NAMES_JOB_NAME.findall(jobs.group(1)))
    return known


def ci_name_findings(doc_text, known):
    """(line number, name) for bold check names in the CI section of
    `doc_text` that no workflow in `known` defines. A `${{ matrix.x }}` in a
    job name matches any single value."""
    section = CI_NAMES_SECTION.search(doc_text)
    if not section:
        return []
    offset = doc_text[: section.start(1)].count("\n")
    exact = {name for name in known if not CI_NAMES_EXPRESSION.search(name)}
    templates = [
        "(.+)".join(re.escape(part) for part in CI_NAMES_EXPRESSION.split(name))
        for name in known
        if CI_NAMES_EXPRESSION.search(name)
    ]
    missing = []
    for number, line in enumerate(section.group(1).split("\n"), 1):
        if not CI_NAMES_LIST_ITEM.match(line):
            continue
        plain_line = re.sub(r"`[^`]*`", "", line)
        for name in CI_NAMES_BOLD.findall(plain_line):
            name = name.strip()
            if name not in exact and not any(re.fullmatch(template, name) for template in templates):
                missing.append((offset + number, name))
    return missing


def check_ci_names(findings):
    path = ROOT / CI_NAMES_DOC
    try:
        text = read_text(path)
    except (OSError, ValueError) as error:
        findings.add("facts", path, 0, f"无法读取文档（{error}）")
        return
    texts = []
    for workflow in sorted((ROOT / ".github/workflows").glob("*.yml")):
        try:
            texts.append(read_text(workflow))
        except (OSError, ValueError) as error:
            findings.add("facts", workflow, 0, f"无法读取工作流（{error}）")
    for number, name in ci_name_findings(text, workflow_check_names(texts)):
        findings.add("facts", path, number, f"CI 里没有名为“{name}”的检查；检查改名时同步改文档")


def main(argv=None):
    parser = argparse.ArgumentParser(description="检查项目文档与发布记录", allow_abbrev=False)
    parser.add_argument("--base", help="指定本地基线引用，核对与 HEAD 共同祖先的已发布记录")
    args = parser.parse_args(argv)
    findings = Findings()
    files = doc_files()
    missing = [str(p.relative_to(ROOT)) for p in files if not p.is_file()]
    for name in missing:
        findings.add("links", ROOT / name, 0, "文档清单里的文件不存在")
    present = [p for p in files if p.is_file()]
    check_links(present, findings)
    check_versions(findings, args.base)
    check_secrets(present, findings)
    check_secrets([ROOT / octo_roadmap.DIRECTORY / "progress.json"], findings)
    try:
        octo_roadmap.load(ROOT)
    except (OSError, ValueError) as error:
        findings.add("facts", ROOT / octo_roadmap.DIRECTORY, 0, f"路线图：{error}")
    check_facts(present, findings)
    check_ui_names(present, findings)
    check_env_names(present, findings)
    check_ci_names(findings)
    tracked = []
    try:
        tracked = tracked_paths()
        check_layout(
            tracked,
            set(tracked_paths("-i", "-c", "--exclude-per-directory=.gitignore")),
            read_text(ROOT / "docs/README.md"),
            findings,
        )
    except (OSError, RuntimeError, ValueError) as error:
        findings.add("layout", None, 0, f"无法检查文件布局：{error}")
    # An empty `tracked` means the call above failed, which is already a finding.
    check_secrets(other_markdown(tracked, present), findings, CREDENTIAL_PATTERNS)

    for check in ("links", "versions", "changelog", "secrets", "facts", "layout"):
        items = findings.extend_check(check)
        print(f"{check}: {'ok' if not items else str(len(items)) + ' problem(s)'}")
        for _, location, line, message in items:
            where = f"{location}:{line}" if line else location
            print(f"  {where}: {message}")
    total = len(findings.items)
    print(f"docs checked: {len(present)}; problems: {total}")
    return 1 if total else 0


if __name__ == "__main__":
    sys.stdout.reconfigure(encoding="utf-8")
    sys.exit(main())
