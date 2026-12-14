#!/usr/bin/env python3
"""Find and normalize upstream branding in Octo product copy.

By default inspect new lines since HEAD, including untracked product files.
--base REF follows a topic back to its merge base. --staged examines the exact
index even when the editor has other changes. No writes without --write.
"""
from __future__ import annotations

import argparse
import json
from pathlib import Path, PurePosixPath
import os
import re
import subprocess
import sys
import tempfile

ROOT = Path(__file__).resolve().parents[1]
BRAND_FILE = "config/octo_brand.json"


def load_brand() -> dict:
    """Read the target copy policy. Never load or migrate a user's CLI profile."""
    config = ROOT / BRAND_FILE
    if config.resolve() != config:
        raise ValueError(f"{BRAND_FILE} 不接受符号链接")
    policy = json.loads(config.read_text(encoding="utf-8"))
    if not isinstance(policy, dict) or not all(isinstance(policy.get(section), dict)
                                               for section in ("target", "compatibility", "exceptions")):
        raise ValueError(f"{BRAND_FILE} 缺少目标、兼容或例外配置")
    for section, keys in (
        ("target", "name name_zh name_zh_tw vendor vendor_zh vendor_zh_tw cli repository "
                   "env_prefix config_dir mcp_server mcp_tool_prefix image_prefix compose_project skill_prefix"),
        ("compatibility", "name cli legacy_cli legacy_env_prefix repository go_module image_prefix"),
    ):
        for key in keys.split():
            value = policy[section].get(key)
            if not isinstance(value, str) or not value.strip() or not re.fullmatch(r"[\w .~/-]+", value):
                raise ValueError(f"{BRAND_FILE} 无效字段 {section}.{key}")
    for section, key in (
        ("compatibility", "config_paths"),
        ("exceptions", "vendor_services"),
        ("exceptions", "product_services"),
        ("exceptions", "technical_fields"),
    ):
        values = policy[section].get(key)
        if not isinstance(values, list) or not values or not all(isinstance(v, str) and v.strip() for v in values):
            raise ValueError(f"{BRAND_FILE} 无效例外 {key}")
    return policy


try:
    POLICY = load_brand()
except (OSError, ValueError) as exc:
    if __name__ != "__main__":
        raise
    print(f"品牌配置读取失败，{exc}", file=sys.stderr)
    sys.exit(2)
TARGET = POLICY["target"]


def literals(key: str) -> str:
    return "|".join(re.escape(item) for item in POLICY["exceptions"][key])


TECHNICAL = re.compile(
    rf"""(?:^|[\s{{,])["']?(?:{literals('technical_fields')})["']?\s*(?:=|:)\s*["']?""", re.I,
)
SKIP_PARTS = {
    ".git", ".scratch", ".weknora", ".octo-rag", "graphify-out", "本地运维资料", "third_party", "licenses", "vendor", "node_modules", "testdata",
    "tests", "__tests__", "fixtures", "migrations", "dist", "generated", "dataset",
}
SKIP_PREFIX = (
    BRAND_FILE, "miniprogram/project.private.config.json", "docs/history/", "docs/swagger.", "docs/docs.go", "docs/ops/releases", "docs/ops/acceptance",
    "docs/guides/07-releases/", "docs/guides/screenshots/", "examples/mcp-demo/sample-data/",
    "website-docs/public/", "website-docs/07-releases/", "website-docs/sample-data/",
    "scripts/cloud-image/", "internal/models/providers/", "internal/models/catalog/",
    "internal/models/parity/", "misc/intro-video/", "docreader/proto/", "scripts/test_", "scripts/test-",
    "scripts/check_", "scripts/octo_brand.", "scripts/upstream_", "scripts/ai_",
)
TYPES = {".md", ".mdx", ".vue", ".svelte", ".html", ".tsx", ".jsx", ".ts", ".js", ".mjs", ".go",
         ".py", ".json", ".yaml", ".yml", ".sh", ".ps1", ".wxml", ".toml", ".rb"}
# Preserve provenance and operations on previous versions, including bilingual
# compatibility tables. The displayed name of a real provider is not our brand.
HISTORICAL = re.compile(
    r"(?i)copyright|SPDX-|©|版权所有|原作者|署名|授权方|著作权|许可协议|"
    r"(?:作者|许可证|author(?:s)?|licen[sc]e)\s*[：:]|\b(?:authored|maintained|developed) by\b|"
    r"沿用旧名称|上[游遊]|衍生自|源自|旧版|舊版|旧命令|历史兼容|仍兼容|兼容旧|"
    r"\b(?:legacy|formerly|upstream|backwards? compatible|derived from|originally|fork of)\b"
)
PROTECTED = re.compile(
    r"(?i)https?://[^\s<>\"'，。]+|(?:github\.com/)?Tencent/[\w.-]+|"
    r"\bWeKnora\b(?=\]\(https://github\.com/Tencent/WeKnora)|"
    r"(?:配置目录内的|可执行文件名|原文件名)[ \t]*`WeKnora Lite`|"
    rf"WeKnora[ \t]*(?:{literals('product_services')})|"
    rf"(?:Tencent|腾讯|騰訊)[ \t]*(?:{literals('vendor_services')})|"
    r"(?:\b[a-z][a-z0-9+.-]{0,30}://|mailto:)[^\s<>\"'，。]+|"
    r"(?:User-Agent|X-[\w-]+|Authorization)\s*:\s*[^\x60\r\n]+|"
    r"[\w-]+-(?:WeKnora|Tencent)[\w.-]*|(?:[/@.]|[A-Za-z]:\\)(?:WeKnora|Tencent)(?=$|[\s/\\.])"
)
# ASCII word boundaries also work in Chinese without surrounding spaces. Do
# not reinterpret package names, header names, resource keys or file paths.
BRAND = re.compile(
    r"(?<![a-zA-Z0-9_./@\\-])(?:We[Kk]nora|Tencent|腾讯|騰訊)(?![a-zA-Z0-9_/@\\-]|\.[a-zA-Z0-9_])"
)
COMMAND = re.compile(
    r"(?<![a-zA-Z0-9_./@\\-])weknora(?=[ \t]+(?:--?[a-zA-Z]|"
    r"(?:cli|agent|api|auth|chat|chunk|config|doc|doctor|kb|knowledge|link|login|mcp|message|model|profile|search|session|skills?|ask|wiki|version|update|completion|help|tenant)"
    r"(?=[\s'\"`]|$)))"
)
MARKUP = (".html", ".vue", ".svelte", ".jsx", ".tsx", ".wxml")
STATIC_ATTRIBUTE = re.compile(
    r"""(?:^|\s)(?:alt|title|aria-label|aria-description|placeholder|label|tooltip)\s*=\s*(?:"[^"]*|'[^']*)$""",
    re.I,
)
COMPAT_COMMAND = re.compile(
    r"""(?:兼容(?:入口|命令)?|相容(?:入口|命令)?|旧入口|舊入口|仍支持|still supports?|old command)\s*[：:]*\s*[\x60'"]?$""", re.I,
)
CODE_COPY = re.compile(
    r"(?i)\b(?:short|long|example|title|label|placeholder|description|displayName|productName|"
    r"message|welcome|heading|help|banner|summary|hint|text|content|prompt|intro|footer|"
    r"subtitle|tooltip|appName|windowTitle|navigationBarTitleText)\b[\"']?\s*[:=]|"
    r"\b(?:print(?:ln|f)?|echo|write-host|errorf?|infof?|warnf?|sprintf|new\w*error)\s*[( ]"
)
HUNK = re.compile(rb"^@@ -[0-9,]+ \+(\d+)(?:,(\d+))? @@", re.M)


def eligible(name: str) -> bool:
    p = PurePosixPath(name)
    if p.is_absolute() or ".." in p.parts or SKIP_PARTS.intersection(p.parts):
        return False
    if name.endswith("/weknora/config.yaml") or name == "weknora/config.yaml":
        return False
    if name.startswith(SKIP_PREFIX) or p.name.startswith(("LICENSE", "NOTICE", "SECURITY", "CHANGELOG", "THIRD_PARTY")):
        return False
    if re.search(r"(?i)^(?:test_|package-lock\.|pnpm-lock\.|yarn\.lock)|(?:_test|\.test|\.spec|\.min|\.pb|\.gen)\.", p.name):
        return False
    return p.suffix.lower() in TYPES and not p.name.startswith(".env")


def display_line(name: str, line: str) -> bool:
    clean = line.strip()
    if not clean or HISTORICAL.search(line):
        return False
    if name.startswith(".github/workflows/"):
        return clean.startswith("name:") or clean.startswith("- name:")
    if TECHNICAL.match(clean):
        return False
    if clean.startswith(("import ", "package ", "module ", "require(", "from ", "//go:", "go get ", "go install ")):
        return False
    if name.startswith("cli/cmd/") and name.endswith(".go") and COMMAND.search(line):
        return not clean.startswith(("//", "/*", "*"))
    if name.endswith(MARKUP) and re.search(r"""(?:^|\s)(?:alt|title|aria-label|aria-description|placeholder|label|tooltip)\s*=""", line, re.I):
        return True
    if name.endswith((".md", ".mdx", ".html", ".wxml")):
        return not clean.startswith(("git remote ", "git fetch ", "git checkout ", "git clone ", "docker "))
    if name.startswith(("frontend/src/i18n/", "config/prompt_templates/", "config/builtin_agents.")):
        return not re.match(r"""["']?(?:id|key|name_id|path|url|slug|category|model|provider|type)["']?\s*:""", clean)
    if name.endswith((".vue", ".svelte", ".jsx", ".tsx")) and re.search(r">[^<>]+<|^(?:We[Kk]nora|腾讯|騰訊|Tencent)\s", clean):
        return True
    if name.endswith(("package.json", "app.json", "wails.json")) and CODE_COPY.search(line):
        return True
    # Keep API/config keys such as "name": "weknora", source identifiers and
    # file-system lookups intact. Only examine human-readable code literals.
    return not clean.startswith(("//", "#", "/*", "*")) and bool(CODE_COPY.search(line))


def rewrite(name: str, line: str) -> str:
    if not display_line(name, line):
        return line
    blocked = [m.span() for m in PROTECTED.finditer(line)]
    # A display string may be adjacent to a protocol key or legacy setting.
    for field in TECHNICAL.finditer(line):
        quote = line[field.end() - 1]
        if quote in ("'", '"'):
            end = line.find(quote, field.end())
            blocked.append((field.end(), end if end >= 0 else len(line)))

    def change(match):
        if any(start <= match.start() < end for start, end in blocked):
            return match[0]
        # A code line may contain a title and an unrelated key or identifier.
        prefix = line[:match.start()]
        if match[0] == "weknora" and COMPAT_COMMAND.search(prefix):
            return match[0]
        if name.endswith(MARKUP):
            # A label next to a technical attribute must not rename the
            # binding, CSS hook or component. Only static labels are copy.
            if STATIC_ATTRIBUTE.search(prefix):
                if prefix.rfind("{{") > prefix.rfind("}}"):
                    return match[0]
            elif prefix.rfind("<") > prefix.rfind(">") or re.match(r"""\s*[:@\w.-]+\s*=""", prefix):
                return match[0]
            elif prefix.rfind("{") > prefix.rfind("}") and prefix.rfind(">") > prefix.rfind("<"):
                return match[0]
        if name.endswith((".go", ".ts", ".js", ".tsx", ".jsx", ".mjs", ".vue", ".py", ".json")):
            in_text = name.endswith(MARKUP) and prefix.rfind(">") > prefix.rfind("<")
            example = name.startswith("cli/cmd/") and match[0] == "weknora"
            if not (in_text or example) and not any(prefix.count(q) % 2 for q in ("'", '"', "`")):
                return match[0]
        if re.search(r"[$#]?\{\{?\s*$", prefix):
            return match[0]
        if match[0] == "weknora":
            return TARGET["cli"]
        traditional = "zh-TW" in name or "zh-Hant" in name
        chinese = "zh-CN" in name or (
            re.search(r"[\u4e00-\u9fff]", line) and not re.search(r"[\u3040-\u30ff]", line)
        )
        if match[0] in ("腾讯", "騰訊", "Tencent"):
            if traditional or match[0] == "騰訊":
                return TARGET["vendor_zh_tw"]
            return TARGET["vendor_zh"] if chinese or match[0] == "腾讯" else TARGET["vendor"]
        if re.search(r"(?:业问|業問)\s*(?:·\s*)?$", prefix):
            return TARGET["name"]
        if traditional or chinese:
            zh = TARGET["name_zh_tw" if traditional else "name_zh"]
            return f"{zh} · {TARGET['name']}"
        return TARGET["name"]

    # One pass over the original offsets, including literal commands in guides.
    return TOKENS.sub(change, line)


TOKENS = re.compile(f"(?:{BRAND.pattern})|(?:{COMMAND.pattern})")


def git(*args: str) -> bytes:
    run = subprocess.run(["git", "--literal-pathspecs", *args], cwd=ROOT, capture_output=True)
    if run.returncode:
        raise RuntimeError(f"Git {args[0]} 失败，请确认基线与工作树状态")
    return run.stdout


def paths(*args: str) -> set[str]:
    return {os.fsdecode(p) for p in git(*args).split(b"\0") if p}


def plan(args):
    if args.all:
        return paths("ls-files", "-z"), set(), []
    if args.staged:
        diff = ["--cached"]
    else:
        ref = git("rev-parse", "--verify", "--end-of-options", f"{args.base or 'HEAD'}^{{commit}}").strip().decode()
        diff = [git("merge-base", ref, "HEAD").strip().decode()] if args.base else [ref]
    tracked = paths("diff", "--no-renames", "--diff-filter=AM", "--name-only", "-z", *diff, "--")
    new = set() if args.staged else paths("ls-files", "--others", "--exclude-standard", "-z")
    return tracked, new, diff


def changed_rows(name: str, diff: list[str]) -> set[int]:
    patch = git("diff", "--no-color", "--no-ext-diff", "--no-textconv", "--no-renames", "-U0", *diff, "--", name)
    return {i for match in HUNK.finditer(patch)
            for i in range(int(match[1]), int(match[1]) + int(match[2] or b"1"))}


def normalize(data: bytes, name: str, diff: list[str]):
    if b"\0" in data or not any(word in data for word in (b"WeKnora", b"Weknora", b"weknora", b"Tencent", "腾讯".encode(), "騰訊".encode())):
        return data, []
    lines = data.decode("utf-8").split("\n")
    changes = []
    allowed = None
    for no, line in enumerate(lines, 1):
        if not TOKENS.search(line):
            continue
        revised = rewrite(name, line)
        if revised == line:
            continue
        if diff and allowed is None:
            allowed = changed_rows(name, diff)
        if allowed is None or no in allowed:
            changes.append(no)
            lines[no - 1] = revised
    return "\n".join(lines).encode("utf-8"), changes


def save(path: Path, before: bytes, after: bytes):
    if path.resolve() != path or path.read_bytes() != before:
        raise RuntimeError(f"{path.name} 已变化，请复核后重试")
    with tempfile.NamedTemporaryFile(dir=path.parent, delete=False) as out:
        tmp = Path(out.name)
        try:
            out.write(after)
        except BaseException:
            out.close()
            tmp.unlink(missing_ok=True)
            raise
    try:
        tmp.chmod(path.stat().st_mode)
        if path.resolve() != path or path.read_bytes() != before:
            raise RuntimeError(f"{path.name} 写入前内容已变化")
        os.replace(tmp, path)
    finally:
        tmp.unlink(missing_ok=True)


def run(args) -> int:
    tracked, new, diff = plan(args)
    changed = {}
    dirty = paths("diff", "--no-renames", "--name-only", "-z", "--") if args.staged else set()
    if BRAND_FILE in dirty:
        raise RuntimeError("品牌配置存在未暂存更改，请先核对配置再检查暂存区")
    snapshot = git("ls-files", "-s", "-z") if args.staged and args.write else None
    if paths("diff", "--name-only", "--diff-filter=U", "-z"):
        raise RuntimeError("请先解决 Git 合并冲突")
    for name in sorted(tracked | new):
        if not eligible(name):
            continue
        path = ROOT / name
        if path.resolve() != path:
            continue
        if name in dirty:
            data = git("show", ":" + name)
        elif path.is_file():
            data = path.read_bytes()
        else:
            continue
        updated, numbers = normalize(data, name, [] if name in new else diff)
        if numbers:
            print(f"{name}:" + ",".join(map(str, numbers)))
            changed[name] = data, updated
    if not changed:
        print("Octo 产品文案检查通过")
        return 0
    if not args.write:
        print(f"发现 {len(changed)} 个文件含旧产品文案。核对范围后用 --write 规范化。")
        return 1
    if dirty.intersection(changed):
        raise RuntimeError("涉及部分暂存文件，未更改内容或索引。请先分开处理暂存与未暂存改动")
    for name, (before, after) in changed.items():
        save(ROOT / name, before, after)
    if args.staged:
        # Only previously fully staged files can reach here. Never add other
        # paths, user edits made in parallel, or new files on the user's behalf.
        if any((ROOT / name).read_bytes() != after for name, (_, after) in changed.items()):
            raise RuntimeError("写入期间文件发生变化，未自动暂存")
        if git("ls-files", "-s", "-z") != snapshot:
            raise RuntimeError("暂存内容已变化，未自动暂存")
        run = subprocess.run(
            ["git", "--literal-pathspecs", "add", "--pathspec-from-file=-", "--pathspec-file-nul"],
            cwd=ROOT, input=b"".join(os.fsencode(name) + b"\0" for name in changed), capture_output=True,
        )
        if run.returncode:
            raise RuntimeError("暂存失败，请手工核对工作区")
    print(f"已规范化 {len(changed)} 个文件，请检查差异")
    return 0


def main(argv=None):
    parser = argparse.ArgumentParser(description=__doc__)
    scope = parser.add_mutually_exclusive_group()
    scope.add_argument("--base", help="对比指定分支的合并基线")
    scope.add_argument("--staged", action="store_true", help="仅检测暂存内容，写入时同步已完整暂存的文件")
    scope.add_argument("--all", action="store_true", help="审查所有已跟踪的产品文件")
    parser.add_argument("--write", action="store_true", help="应用产品文案替换，默认只检查")
    args = parser.parse_args(argv)
    try:
        return run(args)
    except (OSError, ValueError, RuntimeError) as exc:
        print(f"产品文案检查未完成，{exc}", file=sys.stderr)
        return 2


if __name__ == "__main__":
    sys.stdout.reconfigure(encoding="utf-8")
    sys.exit(main())
