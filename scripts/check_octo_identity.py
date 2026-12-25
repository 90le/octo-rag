#!/usr/bin/env python3
"""Octo identity and fork guards."""
from __future__ import annotations

import re, sys
from pathlib import Path

ROOT = Path(__file__).resolve().parents[1]
UPSTREAM, GUARD, TITLE = "Tencent/WeKnora", "github.repository == 'Tencent/WeKnora'", "业问 · Octo RAG · 秒针"
BRAND_ASSETS = ["yewen-favicon.svg", "yewen-horizontal.svg", "yewen-horizontal-dark.svg", "yewen-mark.svg", "yewen-mark-dark.svg", "yewen-touch.png"]
GUARDED_JOBS = {
    ".github/workflows/docker-image.yml": ["build-ui", "build-docreader", "build-sandbox", "build-app", "merge"],
    ".github/workflows/mcp-server.yml": ["publish"],
    ".github/workflows/release-lite.yml": ["update-homebrew"],
}
FORK_WORKFLOWS = [f".github/workflows/{w}" for w in ("octo-draft-guard.yml", "octo-identity.yml", "octo-im.yml", "octo-scopes.yml", "octo-compose.yml", "client.yml", "docs-check.yml")]
OCTO_DIRECTORIES = ["internal/im/octo", "internal/octobusiness", "internal/octointegration", "deploy/octo", "cmd/octo-mount-broker", "deploy/octo-mount-broker", "patches/octo", "tests/octo-agent-eval", ".agents/skills"]
MIGRATION_ANCHORS = ["migrations/versioned/000119_octo_scopes.up.sql", "migrations/sqlite/000037_octo_scopes.up.sql"]


class Rule:
    def __init__(self, group, label, path, kind, value):
        self.group, self.label, self.path, self.kind, self.value = group, label, ROOT / path, kind, value


def rules():
    yield Rule("identity", "产品文案目标与协议兼容边界", "config/octo_brand.json", "contains", [
        '"name": "Octo RAG"', '"name_zh": "业问"', '"vendor_zh": "秒针"', '"cli": "octo-rag"',
        '"repository": "90le/octo-rag"', '"env_prefix": "OCTO_RAG_"', '"go_module": "github.com/Tencent/WeKnora"', '"legacy_env_prefix": "WEKNORA_"',
    ])
    yield Rule("identity", "业问 CLI 与兼容命令", "cli/internal/identity/identity.go", "contains", ['Primary = "octo-rag"', 'Alternate = "octo"', 'Legacy = "weknora"', '"OCTO_RAG_"', '"WEKNORA_"'])
    yield Rule("identity", "业问 CLI 命令入口", "cli/cmd/root.go", "contains", ["identity.Command()", "业问 · Octo RAG CLI", "octo-rag kb list"])
    yield Rule("identity", "业问 CLI 构建产物", "cli/Makefile", "contains", ["BINARY      := octo-rag$(GOEXE)", "install: build", "compat: build", "octo$(GOEXE) weknora$(GOEXE)"])
    for n in ("octo-shared", "octo-rag-search"):
        yield Rule("identity", f"CLI 技能 {n}", f"cli/skills/{n}/SKILL.md", "contains", [f"name: {n}", "`octo-rag`"])
    for k, v in (("Name", '"Octo"'), ("ChineseName", '"业问 " + Name'), ("Vendor", '"Miaozhen"'), ("ChineseVendor", '"秒针"'), ("Lite", 'Name + " Lite"'), ("RepositoryURL", '"https://github.com/90le/octo-rag"'), ("UserAgent", 'Name + "/1.0"')):
        yield Rule("identity", f"后端品牌 {k}", "internal/brand/identity.go", "line", rf"^\s*{k}\s*=\s*{re.escape(v)}\s*$")
    yield Rule("identity", "服务端 API 标题和项目地址", "cmd/server/main.go", "contains", ["Octo API", "业问 Octo 知识库管理系统 API 文档", "https://github.com/90le/octo-rag"])
    for p in ("application/service/session_product_identity.go", "types/prompt_instructions.go"):
        yield Rule("identity", "助手产品身份", f"internal/{p}", "contains", ["brand.ChineseName", "brand.Name", "brand.ChineseVendor", "brand.Vendor"])
    yield Rule("identity", "MCP 客户端与服务端", "internal/mcp/client.go", "contains", ["Name: brand.Name", "SetClientInfo(clientImplementation())"])
    yield Rule("identity", "MCP 服务端展示名", "internal/mcpserver/server.go", "contains", ["server.WithTitle(brand.Name)", 'brand.Name + " knowledge workspace.'])
    yield Rule("identity", "浏览器扩展与 Webhook", "internal/browserskill/authorization.go", "contains", ['"service_name": brand.Name', 'filename="browser-skill-octo.zip"'])
    yield Rule("identity", "Webhook 签名头", "internal/application/service/embed_webhook.go", "contains", ['brand.Name+"-Embed-Webhook/1.0"', 'Set("X-WeKnora-Signature",'])
    yield Rule("identity", "记忆导出与审核入口", "internal/handler/memory.go", "contains", ['filename="octo-memories.json"'])
    yield Rule("identity", "Lite 本机审核入口", "internal/handler/session/host_approval_mode.go", "contains", ["only available in Octo Lite", "types.CanManageHostApprovals(ctx)"])
    yield Rule("identity", "前端页面标题和图标", "frontend/index.html", "contains", [f"<title>{TITLE}</title>", "/brand/yewen-favicon.svg"])
    yield Rule("identity", "嵌入页标题和图标", "frontend/embed.html", "contains", [f"<title>{TITLE}</title>", "/brand/yewen-favicon.svg"])
    yield Rule("identity", "前端品牌和入口", "frontend/src/config/octoBrand.ts", "contains", ["OCTO_PRODUCT = '业问 Octo'", "OCTO_ID = 'octo'", "OCTO_WIDGET_FILE = 'octo-widget.js'"])
    yield Rule("fork", "业问渠道与运营入口", "frontend/src/config/octoWorkspace.ts", "contains", ["渠道接入", "知识运营", "integrations.im"])
    yield Rule("identity", "嵌入脚本及兼容别名", "frontend/public/weknora-widget.js", "contains", ["global.Octo = api", "global.Yewen = api", "global.WeKnora = api"])
    yield Rule("identity", "侧边栏和登录页的标志", "frontend/src/components/BrandLogo.vue", "contains", ["'yewen-mark'", "'yewen-horizontal'", "? '' : OCTO_PRODUCT"])
    for asset in BRAND_ASSETS: yield Rule("identity", f"品牌图片 {asset}", f"frontend/public/brand/{asset}", "exists", None)
    yield Rule("identity", "README 入口", "README.md", "first-line", "# 业问 · Octo RAG")
    yield Rule("identity", "README 产品与仓库", "README.md", "contains", ["秒针", "Octo IM", "`octo-rag`", "https://github.com/90le/octo-rag", "[Tencent/WeKnora](https://github.com/Tencent/WeKnora)"])
    yield Rule("identity", "文档索引品牌", "docs/README.md", "contains", ["业问 · Octo RAG"])
    yield Rule("identity", "独立 MCP 服务品牌", "mcp-server/octo_mcp_config.py", "contains", ["业问 Octo MCP Server · 秒针", '"OCTO_MCP_"', '"WEKNORA_"'])
    yield Rule("identity", "独立 MCP 主入口和兼容入口", "mcp-server/pyproject.toml", "contains", ['name = "octo-mcp-server"', 'octo-mcp-server = "main:sync_main"', 'weknora-mcp-server = "main:sync_main"'])
    yield Rule("identity", "独立 MCP 协议名称", "mcp-server/weknora_mcp_server.py", "contains", ['MCPServer("octo-mcp-server", version=VERSION)', "WeKnoraClient = OctoClient"])
    yield Rule("identity", "沙箱技能目录和兼容入口", "internal/sandbox/skill_paths.go", "contains", ['"OCTO_SKILL_DIR"', '"YEWEN_SKILL_DIR"', '"WEKNORA_SKILL_DIR"'])
    yield Rule("fork", "Octo IM 会话与容器隔离", "internal/types/session_sandbox_origin.go", "contains", ["WithOctoSessionCreation", "SessionAllowsWebSandbox", "AuthSourceIM"])
    yield Rule("fork", "IM 独立容器绑定", "internal/sandbox/im_binding.go", "contains", ["PrepareIMBinding", "IsIMSandboxMetadata", "octo-im-v1-"])
    yield Rule("identity", "工作区助手身份", "config/prompt_templates/agent_system_prompt.yaml", "contains", ["You are the 业问 Octo assistant from 秒针 (Miaozhen).", "octo-rag"])
    yield Rule("fork", "Go 模块路径", "go.mod", "line", r"^module github\.com/Tencent/WeKnora$")
    yield Rule("fork", "Go 客户端兼容模块路径", "client/go.mod", "line", r"^module github\.com/Tencent/WeKnora/client$")
    yield Rule("fork", "Helm 兼容名称", "helm/Chart.yaml", "line", r"^name: weknora$")
    yield Rule("fork", "独立的版本线（主版本号）", "VERSION", "major-at-least", 1)
    yield Rule("fork", "默认安全关闭开关", "deploy/octo/compose.yaml", "contains", [
        "WEKNORA_SANDBOX_ALLOW_PRIVATE_ENDPOINTS=${WEKNORA_SANDBOX_ALLOW_PRIVATE_ENDPOINTS:-false}",
        "WEKNORA_SANDBOX_USER_ALLOCATION=${WEKNORA_SANDBOX_USER_ALLOCATION:-disabled}",
        "OCTO_CREDENTIAL_VAULT=${OCTO_CREDENTIAL_VAULT:-disabled}",
    ])
    yield Rule("fork", "Docker Desktop 与挂载代理权限分离", "scripts/docker-entrypoint.sh", "contains", ['"${OCTO_DOCKER_DESKTOP_SOCKET:-}" != "enabled"', 'grant_mount_broker_group_to_appuser "$OCTO_MOUNT_BROKER_SOCKET"'])
    yield Rule("fork", "开发诊断不回显配置值", "scripts/check-env.sh", "excludes", ['log_success "$var_name = $var_value"'])
    for p in ("scripts/dev.sh", "scripts/quick-dev.sh", "scripts/start_all.sh", "scripts/build_images.sh", ".env.example"):
        yield Rule("identity", f"开发入口 {p}", p, "contains", ["业问 Octo"])
    yield Rule("fork", "贡献频率规则只做本地模拟测试", ".github/workflows/pr-rate-limit.yml", "contains", ["  pull_request:", "  contents: read", "persist-credentials: false", "node --test .github/scripts/pr-rate-limit.test.mjs"])
    yield Rule("fork", "贡献频率工作流禁止特权触发与写权限", ".github/workflows/pr-rate-limit.yml", "excludes", ["pull_request_target", "write", "github-script"])
    yield Rule("fork", "产品文案检查随身份守卫运行", ".github/workflows/octo-identity.yml", "contains", ["python3 scripts/octo_brand.py", "python3 scripts/test_octo_brand.py"])
    yield Rule("fork", "本地提交按暂存范围检查文案", "scripts/git-hooks/common.sh", "contains", ["scripts/octo_brand.py", "octo.normalizeBrand", "brand_args=(--staged)"])
    yield Rule("identity", "Lite 发布标题", ".github/workflows/release-lite.yml", "contains", ['--title "业问 Octo Lite ', "needs: build-binary", "pattern: release-*"])
    for wf, jobs in GUARDED_JOBS.items():
        for job in jobs: yield Rule("fork", f"{Path(wf).name} 的 {job} 作业只在上游仓库运行", wf, "job-if", job)
    for wf in FORK_WORKFLOWS: yield Rule("fork", f"fork 自己的工作流 {Path(wf).name}", wf, "exists", None)
    for d in OCTO_DIRECTORIES: yield Rule("fork", f"Octo 专属目录 {d}", d, "exists", None)
    for a in MIGRATION_ANCHORS: yield Rule("fork", f"Octo 迁移起点 {a}", a, "exists", None)


def read_text(path: Path):
    with open(path, "r", encoding="utf-8", newline="") as handle: return handle.read().replace("\r\n", "\n")


def job_if(path: Path, job):
    lines, inside, current, i = read_text(path).split("\n"), False, None, 0
    while i < len(lines):
        line = lines[i]; i += 1
        if not inside: inside = re.match(r"^jobs:\s*(#.*)?$", line) is not None; continue
        if line and not line[0].isspace() and not line.startswith("#"): break
        if m := re.match(r"^  ([A-Za-z0-9_-]+):\s*(#.*)?$", line): current = m.group(1); continue
        if current == job and (c := re.match(r"^    if:\s*(.*?)\s*$", line)):
            expr = c.group(1).split("#", 1)[0].strip()
            if re.fullmatch(r"[|>][+-]?", expr):
                folded = []
                while i < len(lines) and (not lines[i].strip() or lines[i].startswith("      ")):
                    if lines[i].strip(): folded.append(lines[i].strip())
                    i += 1
                expr = " ".join(folded)
            return expr
    return None


def broken(rule):
    if rule.kind == "exists": return None if rule.path.is_file() or (rule.path.is_dir() and any(c.is_file() for c in rule.path.rglob("*"))) else "文件或目录不存在"
    if not rule.path.is_file(): return "文件不存在"
    text = read_text(rule.path)
    if rule.kind == "excludes": return next((f"禁止使用 {x}" for x in rule.value if x in text), None)
    if rule.kind == "contains": return next((f"找不到 {x}" for x in rule.value if x not in text), None)
    if rule.kind == "first-line":
        first = next((l for l in text.split("\n") if l.strip()), "")
        return None if first == rule.value else f"第一行是 {first}"
    if rule.kind == "line": return None if re.search(rule.value, text, re.M) else "找不到这一行"
    if rule.kind == "major-at-least":
        m = re.match(r"\s*v?(\d+)", text)
        return None if (int(m.group(1)) if m else -1) >= rule.value else f"版本是 {text.strip()}"
    if rule.kind == "job-if":
        cond = job_if(rule.path, rule.value)
        return "作业没有 if 条件" if cond is None else (None if GUARD in cond else f"if 条件里没有仓库守卫：{cond}")
    return f"未知的检查类型 {rule.kind}"


def pinned_paths(group=None):
    return {r.path.relative_to(ROOT).as_posix() for r in rules() if r.kind != "exists" and (group is None or r.group == group)}


def main():
    problems = [(r.group, r.path.relative_to(ROOT).as_posix(), r.label, reason) for r in rules() if (reason := broken(r))]
    for grp in ("identity", "fork"):
        items = [i for i in problems if i[0] == grp]
        print(f"{grp}: {'ok' if not items else str(len(items)) + ' problem(s)'}")
        for _, path, label, reason in items: print(f"  {path}: {label}：{reason}")
    if problems: print("产品身份和 fork 专属配置是写死的，改动要在同一个提交里更新 scripts/check_octo_identity.py")
    return 1 if problems else 0


if __name__ == "__main__": sys.stdout.reconfigure(encoding="utf-8"); sys.exit(main())
