#!/usr/bin/env python3
"""Find and normalize upstream branding in Octo product copy (no writes without --write)."""
from __future__ import annotations
import argparse, json, os, re, subprocess, sys, tempfile
from pathlib import Path, PurePosixPath
ROOT, BRAND_FILE = Path(__file__).resolve().parents[1], "config/octo_brand.json"
def load_brand() -> dict:
    cfg = ROOT / BRAND_FILE
    if cfg.resolve() != cfg: raise ValueError(f"{BRAND_FILE} 不接受符号链接")
    p = json.loads(cfg.read_text(encoding="utf-8"))
    if not isinstance(p, dict) or not all(isinstance(p.get(s), dict) for s in ("target", "compatibility", "exceptions")):
        raise ValueError(f"{BRAND_FILE} 缺少目标、兼容或例外配置")
    for sec, keys in (("target", "name name_zh name_zh_tw vendor vendor_zh vendor_zh_tw cli repository env_prefix config_dir mcp_server mcp_tool_prefix image_prefix compose_project skill_prefix"),
                      ("compatibility", "name cli legacy_cli legacy_env_prefix repository go_module image_prefix")):
        for k in keys.split():
            if not isinstance(v := p[sec].get(k), str) or not v.strip() or not re.fullmatch(r"[\w .~/-]+", v): raise ValueError(f"{BRAND_FILE} 无效字段 {sec}.{k}")
    for sec, k in (("compatibility", "config_paths"), ("exceptions", "vendor_services"), ("exceptions", "product_services"), ("exceptions", "technical_fields")):
        if not isinstance(vs := p[sec].get(k), list) or not vs or not all(isinstance(v, str) and v.strip() for v in vs): raise ValueError(f"{BRAND_FILE} 无效例外 {k}")
    return p
try: POLICY = load_brand()
except (OSError, ValueError) as exc:
    if __name__ != "__main__": raise
    print(f"品牌配置读取失败，{exc}", file=sys.stderr); sys.exit(2)
TARGET = POLICY["target"]
lit = lambda k: "|".join(re.escape(i) for i in POLICY["exceptions"][k])
TECHNICAL = re.compile(rf"""(?:^|[\s{{,])["']?(?:{lit('technical_fields')})["']?\s*(?:=|:)\s*["']?""", re.I)
SKIP_PARTS = {".git", ".scratch", ".weknora", ".octo-rag", "graphify-out", "本地运维资料", "third_party", "licenses", "vendor", "node_modules", "testdata", "tests", "__tests__", "fixtures", "migrations", "dist", "generated", "dataset"}
SKIP_PREFIX = (BRAND_FILE, "miniprogram/project.private.config.json", "docs/history/", "docs/swagger.", "docs/docs.go", "docs/ops/releases", "docs/ops/acceptance", "docs/guides/07-releases/", "docs/guides/screenshots/", "examples/mcp-demo/sample-data/", "website-docs/public/", "website-docs/07-releases/", "website-docs/sample-data/", "scripts/cloud-image/", "internal/models/providers/", "internal/models/catalog/", "internal/models/parity/", "docreader/proto/", "scripts/test_", "scripts/test-", "scripts/check_", "scripts/octo_brand.", "scripts/upstream_", "scripts/ai_")
TYPES = {".md", ".mdx", ".vue", ".svelte", ".html", ".tsx", ".jsx", ".ts", ".js", ".mjs", ".go", ".py", ".json", ".yaml", ".yml", ".sh", ".ps1", ".toml", ".rb"}
HISTORICAL = re.compile(r"(?i)copyright|SPDX-|©|版权所有|原作者|署名|授权方|著作权|许可协议|(?:作者|许可证|author(?:s)?|licen[sc]e)\s*[：:]|\b(?:authored|maintained|developed) by\b|沿用旧名称|上[游遊]|衍生自|源自|旧版|舊版|旧命令|历史兼容|仍兼容|兼容旧|\b(?:legacy|formerly|upstream|backwards? compatible|derived from|originally|fork of)\b")
PROTECTED = re.compile(rf"(?i)https?://[^\s<>\"'，。]+|(?:github\.com/)?Tencent/[\w.-]+|\bWeKnora\b(?=\]\(https://github\.com/Tencent/WeKnora)|(?:配置目录内的|可执行文件名|原文件名)[ \t]*`WeKnora Lite`|WeKnora[ \t]*(?:{lit('product_services')})|(?:Tencent|腾讯|騰訊)[ \t]*(?:{lit('vendor_services')})|(?:\b[a-z][a-z0-9+.-]{{0,30}}://|mailto:)[^\s<>\"'，。]+|(?:User-Agent|X-[\w-]+|Authorization)\s*:\s*[^\x60\r\n]+|[\w-]+-(?:WeKnora|Tencent)[\w.-]*|(?:[/@.]|[A-Za-z]:\\)(?:WeKnora|Tencent)(?=$|[\s/\\.])")
BRAND = re.compile(r"(?<![a-zA-Z0-9_./@\\-])(?:We[Kk]nora|Tencent|腾讯|騰訊)(?![a-zA-Z0-9_/@\\-]|\.[a-zA-Z0-9_])")
COMMAND = re.compile(r"(?<![a-zA-Z0-9_./@\\-])weknora(?=[ \t]+(?:--?[a-zA-Z]|(?:cli|agent|api|auth|chat|chunk|config|doc|doctor|kb|knowledge|link|login|mcp|message|model|profile|search|session|skills?|ask|wiki|version|update|completion|help|tenant)(?=[\s'\"`]|$)))")
TOKENS, MARKUP = re.compile(f"(?:{BRAND.pattern})|(?:{COMMAND.pattern})"), (".html", ".vue", ".svelte", ".jsx", ".tsx")
STATIC_ATTR = re.compile(r"""(?:^|\s)(?:alt|title|aria-label|aria-description|placeholder|label|tooltip)\s*=\s*(?:"[^"]*|'[^']*)$""", re.I)
COMPAT_CMD = re.compile(r"""(?:兼容(?:入口|命令)?|相容(?:入口|命令)?|旧入口|舊入口|仍支持|still supports?|old command)\s*[：:]*\s*[\x60'"]?$""", re.I)
CODE_COPY = re.compile(r"(?i)\b(?:short|long|example|title|label|placeholder|description|displayName|productName|message|welcome|heading|help|banner|summary|hint|text|content|prompt|intro|footer|subtitle|tooltip|appName|windowTitle|navigationBarTitleText)\b[\"']?\s*[:=]|" r"\b(?:print(?:ln|f)?|echo|write-host|errorf?|infof?|warnf?|sprintf|new\w*error)\s*[( ]")
HUNK = re.compile(rb"^@@ -[0-9,]+ \+(\d+)(?:,(\d+))? @@", re.M)

def eligible(name: str) -> bool:
    p = PurePosixPath(name)
    if p.is_absolute() or ".." in p.parts or SKIP_PARTS & set(p.parts) or name.endswith("/weknora/config.yaml") or name == "weknora/config.yaml" or name.startswith(SKIP_PREFIX) or p.name.startswith(("LICENSE", "NOTICE", "SECURITY", "CHANGELOG", "THIRD_PARTY")): return False
    return not re.search(r"(?i)^(?:test_|package-lock\.|pnpm-lock\.|yarn\.lock)|(?:_test|\.test|\.spec|\.min|\.pb|\.gen)\.", p.name) and p.suffix.lower() in TYPES and not p.name.startswith(".env")


def display_line(name: str, line: str) -> bool:
    c = line.strip()
    if not c or HISTORICAL.search(line) or TECHNICAL.match(c): return False
    if name.startswith(".github/workflows/"): return c.startswith(("name:", "- name:"))
    if c.startswith(("import ", "package ", "module ", "require(", "from ", "//go:", "go get ", "go install ")): return False
    if name.startswith("cli/cmd/") and name.endswith(".go") and COMMAND.search(line): return not c.startswith(("//", "/*", "*"))
    if name.endswith(MARKUP) and re.search(r"""(?:^|\s)(?:alt|title|aria-label|aria-description|placeholder|label|tooltip)\s*=""", line, re.I): return True
    if name.endswith((".md", ".mdx", ".html")): return not c.startswith(("git remote ", "git fetch ", "git checkout ", "git clone ", "docker "))
    if name.startswith(("frontend/src/i18n/", "config/prompt_templates/", "config/builtin_agents.")): return not re.match(r"""["']?(?:id|key|name_id|path|url|slug|category|model|provider|type)["']?\s*:""", c)
    if name.endswith((".vue", ".svelte", ".jsx", ".tsx")) and re.search(r">[^<>]+<|^(?:We[Kk]nora|腾讯|騰訊|Tencent)\s", c): return True
    return bool(CODE_COPY.search(line)) and (name.endswith(("package.json", "app.json", "wails.json")) or not c.startswith(("//", "#", "/*", "*")))

def rewrite(name: str, line: str) -> str:
    if not display_line(name, line): return line
    blocked = [m.span() for m in PROTECTED.finditer(line)]
    for f in TECHNICAL.finditer(line):
        if (q := line[f.end() - 1]) in ("'", '"'): blocked.append((f.end(), end if (end := line.find(q, f.end())) >= 0 else len(line)))
    def change(m):
        if any(s <= m.start() < e for s, e in blocked): return m[0]
        pre = line[:m.start()]
        if (m[0] == "weknora" and COMPAT_CMD.search(pre)) or re.search(r"[$#]?\{\{?\s*$", pre): return m[0]
        if name.endswith(MARKUP) and ((STATIC_ATTR.search(pre) and pre.rfind("{{") > pre.rfind("}}")) or (not STATIC_ATTR.search(pre) and (pre.rfind("<") > pre.rfind(">") or re.match(r"""\s*[:@\w.-]+\s*=""", pre) or (pre.rfind("{") > pre.rfind("}") and pre.rfind(">") > pre.rfind("<"))))): return m[0]
        if name.endswith((".go", ".ts", ".js", ".tsx", ".jsx", ".mjs", ".vue", ".py", ".json")) and not ((name.endswith(MARKUP) and pre.rfind(">") > pre.rfind("<")) or (name.startswith("cli/cmd/") and m[0] == "weknora")) and not any(pre.count(q) % 2 for q in ("'", '"', "`")): return m[0]
        if m[0] == "weknora": return TARGET["cli"]
        trad, zh = "zh-TW" in name or "zh-Hant" in name, "zh-CN" in name or (re.search(r"[\u4e00-\u9fff]", line) and not re.search(r"[\u3040-\u30ff]", line))
        if m[0] in ("腾讯", "騰訊", "Tencent"): return TARGET["vendor_zh_tw"] if trad or m[0] == "騰訊" else (TARGET["vendor_zh"] if zh or m[0] == "腾讯" else TARGET["vendor"])
        return TARGET["name"] if re.search(r"(?:业问|業問)\s*(?:·\s*)?$", pre) else (f"{TARGET['name_zh_tw' if trad else 'name_zh']} · {TARGET['name']}" if trad or zh else TARGET["name"])
    return TOKENS.sub(change, line)

def git(*args: str) -> bytes:
    if (r := subprocess.run(["git", "--literal-pathspecs", *args], cwd=ROOT, capture_output=True)).returncode: raise RuntimeError(f"Git {args[0]} 失败，请确认基线与工作树状态")
    return r.stdout

def paths(*args: str) -> set[str]: return {os.fsdecode(p) for p in git(*args).split(b"\0") if p}

def normalize(data: bytes, name: str, diff: list[str]):
    if b"\0" in data or not any(w in data for w in (b"WeKnora", b"Weknora", b"weknora", b"Tencent", "腾讯".encode(), "騰訊".encode())): return data, []
    lines, changes, allowed = data.decode("utf-8").split("\n"), [], None
    for no, line in enumerate(lines, 1):
        if TOKENS.search(line) and (rev := rewrite(name, line)) != line:
            if diff and allowed is None: allowed = {i for m in HUNK.finditer(git("diff", "--no-color", "--no-ext-diff", "--no-textconv", "--no-renames", "-U0", *diff, "--", name)) for i in range(int(m[1]), int(m[1]) + int(m[2] or b"1"))}
            if allowed is None or no in allowed: changes.append(no); lines[no - 1] = rev
    return "\n".join(lines).encode("utf-8"), changes

def run(args) -> int:
    diff = ["--cached"] if args.staged else ([git("merge-base", git("rev-parse", "--verify", "--end-of-options", f"{args.base}^{{commit}}").strip().decode(), "HEAD").strip().decode()] if args.base else [git("rev-parse", "--verify", "--end-of-options", "HEAD^{commit}").strip().decode()])
    tracked = paths("ls-files", "-z") if args.all else paths("diff", "--no-renames", "--diff-filter=AM", "--name-only", "-z", *diff, "--")
    new, dirty = (set() if args.all or args.staged else paths("ls-files", "--others", "--exclude-standard", "-z")), (paths("diff", "--no-renames", "--name-only", "-z", "--") if args.staged else set())
    if BRAND_FILE in dirty: raise RuntimeError("品牌配置存在未暂存更改，请先核对配置再检查暂存区")
    if paths("diff", "--name-only", "--diff-filter=U", "-z"): raise RuntimeError("请先解决 Git 合并冲突")
    snap, changed = (git("ls-files", "-s", "-z") if args.staged and args.write else None), {}
    for name in sorted(tracked | new):
        if not eligible(name) or (p := ROOT / name).resolve() != p: continue
        data = git("show", ":" + name) if name in dirty else (p.read_bytes() if p.is_file() else None)
        if data is not None and (res := normalize(data, name, [] if args.all or name in new else diff))[1]: print(f"{name}:" + ",".join(map(str, res[1]))); changed[name] = data, res[0]
    if not changed: print("Octo 产品文案检查通过"); return 0
    if not args.write: print(f"发现 {len(changed)} 个文件含旧产品文案。核对范围后用 --write 规范化。"); return 1
    if dirty & changed.keys(): raise RuntimeError("涉及部分暂存文件，未更改内容或索引。请先分开处理暂存与未暂存改动")
    for name, (before, after) in changed.items():
        p = ROOT / name; fd, tmp_name = tempfile.mkstemp(dir=p.parent); os.close(fd); tmp = Path(tmp_name)
        try:
            tmp.write_bytes(after); tmp.chmod(p.stat().st_mode)
            if p.resolve() != p or p.read_bytes() != before: raise RuntimeError(f"{p.name} 已变化，请复核后重试")
            os.replace(tmp, p)
        finally: tmp.unlink(missing_ok=True)
    if args.staged:
        if any((ROOT / n).read_bytes() != a for n, (_, a) in changed.items()) or git("ls-files", "-s", "-z") != snap: raise RuntimeError("写入期间内容变化，未自动暂存")
        if subprocess.run(["git", "--literal-pathspecs", "add", "--pathspec-from-file=-", "--pathspec-file-nul"], cwd=ROOT, input=b"".join(os.fsencode(n) + b"\0" for n in changed), capture_output=True).returncode: raise RuntimeError("暂存失败")
    print(f"已规范化 {len(changed)} 个文件，请检查差异"); return 0

def main(argv=None):
    p = argparse.ArgumentParser(description=__doc__)
    g = p.add_mutually_exclusive_group(); g.add_argument("--base"); g.add_argument("--staged", action="store_true"); g.add_argument("--all", action="store_true")
    p.add_argument("--write", action="store_true")
    try: return run(p.parse_args(argv))
    except (OSError, ValueError, RuntimeError) as exc: print(f"产品文案检查未完成，{exc}", file=sys.stderr); return 2

if __name__ == "__main__": sys.stdout.reconfigure(encoding="utf-8"); sys.exit(main())
