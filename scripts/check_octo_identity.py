#!/usr/bin/env python3
"""Octo identity and fork guards.

Octo's product identity is hardcoded: there is no setting for the product name
or logo. So are the fork-specific pieces of files that upstream also owns (CI
guards, the version line, the module path). A merge or cherry-pick from
Tencent/WeKnora can silently revert them while every other check stays green,
because the test suites cover behaviour, not branding. This script pins them.
It is the manifest of what makes this repository Octo: when one of these
values changes on purpose, change it here in the same commit.

  identity  the product name and brand where users and developers see them
  fork      pieces of upstream-owned files that belong to this fork only

Run by CI (.github/workflows/octo-identity.yml) and the pre-commit hook:
`python3 scripts/check_octo_identity.py`. The exit status is non-zero when any
rule fails.
"""
from __future__ import annotations

import re
import sys
from pathlib import Path

ROOT = Path(__file__).resolve().parents[1]

UPSTREAM = "Tencent/WeKnora"
GUARD = f"github.repository == '{UPSTREAM}'"
TITLE = "业问 Octo · 秒针"
LOCAL_NAMES = {"zh-CN": "业问", "zh-TW": "業問"}

# Preserve both previous floors for translated copy. Japanese and Korean
# particles may be adjacent to the Latin product name without a space.
LOCALES = {
    "frontend/src/i18n/locales/zh-CN.ts": 25,
    "frontend/src/i18n/locales/zh-TW.ts": 25,
    "frontend/src/i18n/locales/en-US.ts": 25,
    "frontend/src/i18n/locales/ja-JP.ts": 25,
    "frontend/src/i18n/locales/ko-KR.ts": 25,
    "frontend/src/i18n/locales/ru-RU.ts": 20,
}

BRAND_ASSETS = [
    "yewen-favicon.svg",
    "yewen-horizontal.svg",
    "yewen-horizontal-dark.svg",
    "yewen-mark.svg",
    "yewen-mark-dark.svg",
    "yewen-touch.png",
]

# Jobs in upstream's workflows that this fork must not run: they publish
# artifacts that belong to the upstream repository or need its secrets.
GUARDED_JOBS = {
    ".github/workflows/docker-image.yml": ["build-ui", "build-docreader", "build-sandbox", "build-app", "merge"],
    ".github/workflows/mcp-server.yml": ["publish"],
    ".github/workflows/dsh-plugin.yml": ["e2e", "drift", "publish"],
    ".github/workflows/release-lite.yml": ["update-homebrew"],
}

FORK_WORKFLOWS = [
    ".github/workflows/octo-draft-guard.yml",
    ".github/workflows/octo-identity.yml",
    ".github/workflows/octo-im.yml",
    ".github/workflows/octo-scopes.yml",
    ".github/workflows/octo-compose.yml",
    ".github/workflows/client.yml",
    ".github/workflows/docs-check.yml",
]

# Directories that exist only in this fork.
OCTO_DIRECTORIES = [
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

# The first migrations Octo added after the upstream baseline.
MIGRATION_ANCHORS = [
    "migrations/versioned/000119_octo_scopes.up.sql",
    "migrations/sqlite/000037_octo_scopes.up.sql",
]


class Rule:
    """One thing that must stay true. `value` depends on `kind`:

    contains     every string in the list is in the file
    excludes     none of the supplied strings can be present
    count        (plain string or regular expression, minimum number of occurrences)
    first-line   the first non-empty line equals the string
    line         the file has a line matching the regular expression
    exists       the path is a file, or a directory with at least one file
    major-at-least  the root VERSION has at least this major number
    job-if       the named job in the workflow file has an `if` condition that
                 contains the upstream-repository guard
    """

    def __init__(self, group, label, path, kind, value):
        self.group = group
        self.label = label
        self.path = ROOT / path
        self.kind = kind
        self.value = value


def cli_rules():
    """Keep CLI names and agent entry points aligned with the shared command tree."""
    yield Rule("identity", "业问 CLI 与兼容命令", "cli/internal/identity/identity.go", "contains",
               ['Primary = "octo-rag"', 'Alternate = "octo"', 'Legacy = "weknora"', '"OCTO_RAG_"', '"WEKNORA_"'])
    yield Rule("identity", "业问 CLI 命令入口", "cli/cmd/root.go", "contains",
               ["identity.Command()", "业问 · Octo RAG CLI", "octo-rag kb list"])
    yield Rule("identity", "业问 CLI 构建产物", "cli/Makefile", "contains",
               ["BINARY      := octo-rag$(GOEXE)", "install: build", "compat: build", "octo$(GOEXE) weknora$(GOEXE)"])
    for name in ("octo-shared", "octo-rag-search"):
        yield Rule("identity", f"CLI 技能 {name}", f"cli/skills/{name}/SKILL.md",
                   "contains", [f"name: {name}", "`octo-rag`"])


def kernel_brand_rules():
    """Pin display strings independently of upstream-compatible identifiers."""
    for key, value in (
        ("Name", '"Octo"'),
        ("ChineseName", '"业问 " + Name'),
        ("Vendor", '"Miaozhen"'),
        ("ChineseVendor", '"秒针"'),
        ("Lite", 'Name + " Lite"'),
        ("RepositoryURL", '"https://github.com/90le/octo-rag"'),
        ("UserAgent", 'Name + "/1.0"'),
    ):
        yield Rule("identity", f"后端品牌 {key}", "internal/brand/identity.go", "line",
                   rf"^\s*{key}\s*=\s*{re.escape(value)}\s*$")

    yield Rule("identity", "服务端 API 标题和项目地址", "cmd/server/main.go", "contains",
               ["Octo API", "业问 Octo 知识库管理系统 API 文档", "https://github.com/90le/octo-rag"])
    for path in ("application/service/workspace_reset.go", "sandbox/session_manager.go"):
        yield Rule("identity", "工作区提交显示名和兼容标识", f"internal/{path}", "contains",
                   ["config user.name 'Octo Agent'", "config user.email agent@weknora.local"])
    for path in ("application/service/session_product_identity.go", "types/prompt_instructions.go"):
        yield Rule("identity", "助手产品身份", f"internal/{path}", "contains",
                   ["brand.ChineseName", "brand.Name", "brand.ChineseVendor", "brand.Vendor"])
    yield Rule("identity", "中英文自我介绍", "internal/application/service/session_product_identity_test.go", "contains",
               ["我是业问 Octo，秒针的企业知识问答助手。", "I’m Octo, the enterprise knowledge assistant from Miaozhen."])
    yield Rule("identity", "MCP 客户端", "internal/mcp/client.go", "contains",
               ["Name: brand.Name", "SetClientInfo(clientImplementation())"])
    yield Rule("identity", "MCP 服务端展示名", "internal/mcpserver/server.go", "contains",
               ["server.WithTitle(brand.Name)", "brand.Name + \" knowledge workspace."])
    yield Rule("identity", "浏览器扩展", "internal/browserskill/authorization.go", "contains",
               ['"service_name": brand.Name', 'filename="browser-skill-octo.zip"'])
    yield Rule("identity", "模型请求", "internal/models/api/endpoint.go", "contains",
               ['Set("User-Agent", brand.Name)'])
    yield Rule("identity", "Webhook 展示名和兼容签名头", "internal/application/service/embed_webhook.go", "contains",
               ['brand.Name+"-Embed-Webhook/1.0"', 'Set("X-WeKnora-Signature",'])
    yield Rule("identity", "MCP 动态注册显示名", "internal/mcp/oauth_manager.go", "contains",
               ["clientRegistrationName = brand.ChineseName"])
    yield Rule("identity", "记忆导出文件名", "internal/handler/memory.go", "contains",
               ['filename="octo-memories.json"'])
    yield Rule("identity", "知识运营报告标题", "internal/octobusiness/ops_v4.go", "contains",
               ['brand.ChineseName + " 知识运营报告'])
    for source in ("connector", "public_ref", "release_catalog", "snapshot"):
        yield Rule("identity", f"GitHub 数据源请求 {source}", f"internal/datasource/connector/github/{source}.go",
                   "contains", ['Set("User-Agent", brand.UserAgent)'])
    for provider in ("duckduckgo", "searxng", "searchapi", "serply"):
        yield Rule("identity", f"搜索请求 {provider}", f"internal/infrastructure/web_search/{provider}.go",
                   "contains", ['Set("User-Agent", brand.UserAgent)'])
    for provider in ("ima", "nextcloud", "rss", "seafile", "yuque"):
        yield Rule("identity", f"数据源请求 {provider}", f"internal/datasource/connector/{provider}/client.go",
                   "contains", ["brand.Name"])


def rules():
    yield Rule("identity", "产品文案目标与协议兼容边界", "config/octo_brand.json", "contains", [
        '"name": "Octo RAG"', '"name_zh": "业问"', '"vendor_zh": "秒针"', '"cli": "octo-rag"',
        '"repository": "90le/octo-rag"', '"env_prefix": "OCTO_RAG_"',
        '"go_module": "github.com/Tencent/WeKnora"', '"legacy_env_prefix": "WEKNORA_"',
    ])
    yield from cli_rules()
    yield Rule(
        "fork", "Docker Desktop 与挂载代理权限分离", "scripts/docker-entrypoint.sh", "contains",
        ['"${OCTO_DOCKER_DESKTOP_SOCKET:-}" != "enabled"', 'grant_mount_broker_group_to_appuser "$OCTO_MOUNT_BROKER_SOCKET"'],
    )
    yield Rule("identity", "产品首页与文档站", "website-docs/shared/header.ts", "contains",
               ["productName = '业问 Octo'", "publisher = '秒针'", "https://github.com/90le/octo-rag",
                "/docs/brand/yewen-horizontal.svg", "/docs/brand/yewen-horizontal-dark.svg", "/docs/brand/yewen-favicon.svg"])
    yield Rule("fork", "业问渠道与运营入口", "frontend/src/config/octoWorkspace.ts", "contains",
               ["渠道接入", "知识运营", "integrations.im"])
    yield Rule("identity", "业问内置助手", "config/builtin_agents.yaml", "contains",
               ['name: "业问助手"', 'name: "Octo Assistant"', 'name: "業問助手"'])
    yield Rule("identity", "助手引导标志", "frontend/src/config/contextualGuides.ts", "contains",
               ["octo:assistant-entry-guide-done:v1"])
    yield Rule("identity", "助手引导中文标题", "frontend/src/i18n/locales/zh-CN.ts", "contains",
               ["认识业问助手"])
    yield Rule("identity", "助手引导英文标题", "frontend/src/i18n/locales/en-US.ts", "contains",
               ["Meet the Octo Assistant"])
    for locale, label in (
        ("zh-CN", "让业问助手按计划"),
        ("zh-TW", "讓業問助手按排程"),
        ("en-US", "Have the Octo assistant run tasks"),
    ):
        yield Rule("identity", f"自动化执行助手 {locale}", f"frontend/src/i18n/locales/{locale}.ts", "contains", [label])
    yield Rule("identity", "浏览器标签标题和图标", "frontend/index.html", "contains",
               [f"<title>{TITLE}</title>", "/brand/yewen-favicon.svg"])
    yield Rule("identity", "前端品牌和入口", "frontend/src/config/octoBrand.ts", "contains",
               ["OCTO_PRODUCT = '业问 Octo'", "OCTO_ID = 'octo'", "OCTO_WIDGET_FILE = 'octo-widget.js'"])
    yield Rule("identity", "登录页帮助入口", "frontend/src/views/auth/Login.vue", "contains", ["docsUrl('home')"])
    yield Rule("identity", "内置指南", "frontend/public/product-guide.html", "contains",
               ["<title>产品指南 · 业问 Octo</title>", "octo doctor", "octo-widget.js"])
    yield Rule("identity", "嵌入脚本及兼容别名", "frontend/public/weknora-widget.js", "contains",
               ["global.Octo = api", "global.Yewen = api", "global.WeKnora = api"])
    yield Rule("identity", "CLI 命令", "frontend/src/views/integrations/cliIntegration.ts", "contains",
               ["CLI_COMMANDS = [OCTO_ID, 'octo-rag']"])
    yield Rule("identity", "嵌入页标题和图标", "frontend/embed.html", "contains", [f"<title>{TITLE}</title>", "/brand/yewen-favicon.svg"])
    for asset in BRAND_ASSETS:
        yield Rule("identity", f"品牌图片 {asset}", f"frontend/public/brand/{asset}", "exists", None)
    yield Rule(
        "identity",
        "侧边栏和登录页的标志",
        "frontend/src/components/BrandLogo.vue",
        "contains",
        ["'yewen-mark'", "'yewen-horizontal'", "? '' : OCTO_PRODUCT"],
    )
    for locale, floor in LOCALES.items():
        embed = Path(locale).parent / "embed" / Path(locale).name
        language = embed.stem
        name = LOCAL_NAMES.get(language, "Octo")
        cli_title = f"{name} Octo CLI" if language in LOCAL_NAMES else "Octo CLI"
        yield Rule("identity", f"嵌入页目录授权和默认标题（{language}）", embed.as_posix(), "contains",
                   [f'"titleDenied": "{name}', f'"defaultChatTitle": "{name}"'])
        yield Rule("identity", f"本机目录授权品牌（{language}）", locale, "contains", [f"titleDenied: '{name}"])
        yield Rule("identity", f"登录产品名（{language}）", locale, "count", (rf"firstTime: '[^\n']*{name}", 1))
        yield Rule("identity", f"CLI 入口（{language}）", locale, "contains", [f"title: '{cli_title}'", "octo-rag"])
        pattern = name if language in LOCAL_NAMES else r"(?<![A-Za-z0-9_])Octo(?![A-Za-z0-9_])"
        minimum = floor if language in LOCAL_NAMES else floor + 4
        yield Rule("identity", f"界面文案里的产品名（{language}）", locale, "count", (pattern, minimum))
        yield Rule("identity", f"界面文案里的 Octo 字样（{language}）", locale, "count", (r"\bOcto\b", 4))
        yield Rule("identity", f"默认会话标题（{language}）", locale, "contains", [f"defaultChatTitle: '{name}'"])
    yield from kernel_brand_rules()
    yield Rule("identity", "README 标题", "README.md", "first-line", "# 业问 Octo（octo-rag）")
    yield Rule("identity", "README 产品与仓库入口", "README.md", "contains",
               ["Octo IM", "docs/product/knowledge-ops.md", "https://github.com/90le/octo-rag"])

    yield Rule("fork", "Go 模块路径", "go.mod", "line", r"^module github\.com/Tencent/WeKnora$")
    yield Rule("fork", "独立的版本线（主版本号）", "VERSION", "major-at-least", 1)
    yield Rule(
        "fork", "远端沙箱分配及私网端点独立选择", "deploy/octo/compose.yaml", "contains",
        [
            "WEKNORA_SANDBOX_ALLOW_PRIVATE_ENDPOINTS=${WEKNORA_SANDBOX_ALLOW_PRIVATE_ENDPOINTS:-false}",
            "WEKNORA_SANDBOX_USER_ALLOCATION=${WEKNORA_SANDBOX_USER_ALLOCATION:-disabled}",
        ],
    )
    for guide in (
        "cmd/milvus-migrate/README.md",
        "deploy/octo/SANDBOX-ARTIFACTS.md",
        "internal/datasource/CONNECTOR_IMPLEMENTATION_GUIDE.md",
        "internal/datasource/README.md",
        "internal/event/SUMMARY.md",
        "internal/event/usage_example.md",
        "internal/im/octo/CAPABILITIES.md",
        "internal/im/octo/README.md",
        "scripts/browserskill.md",
    ):
        yield Rule("identity", "模块文档入口", guide, "line", r"^# 业问 Octo ")
    yield from developer_brand_rules()
    quota = ".github/workflows/pr-rate-limit.yml"
    yield Rule("fork", "贡献频率规则只做本地模拟测试", quota, "contains", [
        "  pull_request:", "  contents: read", "persist-credentials: false",
        "node --test .github/scripts/pr-rate-limit.test.mjs",
    ])
    yield Rule("fork", "贡献频率工作流禁止特权触发与写权限", quota, "excludes", [
        "pull_request_target", "write", "github-script",
    ])
    yield Rule("fork", "产品文案检查随身份守卫运行", ".github/workflows/octo-identity.yml", "contains", [
        "python3 scripts/octo_brand.py", "python3 scripts/test_octo_brand.py",
    ])
    yield Rule("fork", "本地提交按暂存范围检查文案", "scripts/git-hooks/common.sh", "contains", [
        "scripts/octo_brand.py", "octo.normalizeBrand", "brand_args=(--staged)",
    ])
    for workflow, jobs in GUARDED_JOBS.items():
        for job in jobs:
            yield Rule("fork", f"{Path(workflow).name} 的 {job} 作业只在上游仓库运行", workflow, "job-if", job)
    yield from client_doc_rules()
    for workflow in FORK_WORKFLOWS:
        yield Rule("fork", f"fork 自己的工作流 {Path(workflow).name}", workflow, "exists", None)
    yield Rule(
        "fork", "站点账号登记册默认关闭", "deploy/octo/compose.yaml", "contains",
        ["OCTO_CREDENTIAL_VAULT=${OCTO_CREDENTIAL_VAULT:-disabled}"],
    )
    yield Rule("identity", "Lite 本机审核入口", "internal/handler/session/host_approval_mode.go", "contains", [
        "only available in Octo Lite", "types.CanManageHostApprovals(ctx)",
    ])
    yield from builtin_skill_rules()
    for directory in OCTO_DIRECTORIES:
        yield Rule("fork", f"Octo 专属目录 {directory}", directory, "exists", None)
    yield from native_client_rules()
    for anchor in MIGRATION_ANCHORS:
        yield Rule("fork", f"Octo 迁移起点 {anchor}", anchor, "exists", None)
    yield from mcp_rules()
    yield from dsh_rules()


def dsh_rules():
    plugin = "packages/dsh-weknora"
    yield Rule("identity", "业问 DSH 本地包", f"{plugin}/package.json", "contains", [
        '"name": "@90le/dsh-octo"', '"private": true', "github.com/90le/octo-rag",
    ])
    yield Rule("identity", "业问 DSH 插件入口", f"{plugin}/cordis.patch.yml", "contains", [
        'name: "@90le/dsh-octo"', "fromEnvironment: true",
    ])
    yield Rule("identity", "业问 DSH 工具与兼容配置", f"{plugin}/src/config.ts", "contains", [
        "'OCTO_DSH_'", "'WEKNORA_'", "'octo'", "'weknora'",
    ])


def mcp_rules():
    """Both launcher generations must survive future upstream ports."""
    yield Rule("identity", "独立 MCP 服务品牌", "mcp-server/octo_mcp_config.py", "contains",
               ["业问 Octo MCP Server · 秒针", '"OCTO_MCP_"', '"WEKNORA_"'])
    yield Rule("identity", "独立 MCP 服务主入口和兼容入口", "mcp-server/pyproject.toml", "contains",
               ['name = "octo-mcp-server"', 'octo-mcp-server = "main:sync_main"',
                'weknora-mcp-server = "main:sync_main"', 'weknora-server = "run_server:main"'])
    yield Rule("identity", "独立 MCP 协议名称与 Python 兼容入口", "mcp-server/weknora_mcp_server.py", "contains",
               ['MCPServer("octo-mcp-server", version=VERSION)', 'WeKnoraClient = OctoClient'])
    yield Rule("identity", "独立 MCP 服务镜像入口", "mcp-server/Dockerfile", "contains",
               ['CMD ["octo-mcp-server"'])
    yield Rule("identity", "独立 MCP 服务文档", "mcp-server/README.md", "contains",
               ["业问 Octo", "octo-mcp-server", "OCTO_MCP_BASE_URL", "OCTO_MCP_API_KEY"])


def native_client_rules():
    """Separate public branding from identifiers used by existing installs."""
    yield Rule("fork", "桌面版关于框的仓库地址", "cmd/desktop/identity.go", "line",
               r'^\s*desktopGitHubRepo\s*=\s*"90le/octo-rag"\s*$')
    yield Rule("fork", "桌面版更新检查的仓库地址", "cmd/desktop/update.go", "contains",
               ['https://api.github.com/repos/"+desktopGitHubRepo+"/releases/latest',
                'desktopGitHubRepoURL+"/releases/latest"'])
    yield Rule("identity", "桌面产品与开发者", "cmd/desktop/wails.json", "contains",
               ['"productName": "Octo Lite"', '"companyName": "Miaozhen"'])
    yield Rule("identity", "桌面启动和绑定窗口", "cmd/desktop/identity.go", "contains",
               ['"Octo Lite"', '"业问 " + desktopProductName', "秒针 Miaozhen"])
    for entry in ("main.go", "main_bindings.go"):
        yield Rule("identity", f"桌面标题 {entry}", f"cmd/desktop/{entry}", "line",
                   r'^\s*Title:\s+desktopWindowTitle,')
    yield Rule("identity", "Lite 发布标题", ".github/workflows/release-lite.yml",
               "contains", ['--title "业问 Octo Lite ', 'hdiutil create -volname "Octo Lite"'])
    yield Rule("identity", "微信小程序启动标题", "miniprogram/app.json", "contains",
               ['"navigationBarTitleText": "业问 Octo"'])
    yield Rule("identity", "微信小程序中英文入口", "miniprogram/utils/i18n.js", "contains",
               ["业问 Octo 知识库", "Octo Knowledge Bases", "https://github.com/90le/octo-rag"])
    yield Rule("identity", "小程序旧版配置兼容", "miniprogram/utils/config.js", "contains",
               ['STORAGE_KEY = "weknora_settings"'])


def read_text(path: Path):
    with open(path, "r", encoding="utf-8", newline="") as handle:
        return handle.read().replace("\r\n", "\n")


def client_doc_rules():
    """Guard product entry points without renaming the SDK or chart namespace."""
    for path, title in (
        ("client/README.md", "# 业问 Octo Go HTTP 客户端"),
        ("client/README_EN.md", "# Octo Go HTTP Client"),
        ("examples/mcp-demo/README.md", "# 业问 Octo 本地 MCP 演示"),
        ("docreader/README.md", "# 业问 Octo 文档解析服务（DocReader）"),
        ("helm/README.md", "# 业问 Octo Helm deployment reference"),
    ):
        yield Rule("identity", f"{path} 产品标题", path, "first-line", title)

    yield Rule("fork", "Go 客户端兼容模块路径", "client/go.mod", "line",
               r"^module github\.com/Tencent/WeKnora/client$")
    for path in ("client/README.md", "client/README_EN.md"):
        yield Rule("fork", f"{path} 使用本地客户端源码", path, "contains",
                   ["90le/octo-rag", "-replace=github.com/Tencent/WeKnora/client=../octo-rag/client"])
    yield Rule("identity", "MCP 演示服务名称", "examples/mcp-demo/server.py", "contains",
               ['MCPServer("octo-mcp-demo"'])
    yield Rule("identity", "MCP 演示入口", "examples/mcp-demo/start.sh", "contains",
               ["业问 Octo", "工具箱 → MCP 服务"])
    yield Rule("fork", "文档解析服务构建入口", "docreader/README.md", "contains",
               ["OCTO_DOCREADER_IMAGE", "deploy/octo/compose.yaml"])
    yield Rule("identity", "Helm 首页与维护者", "helm/Chart.yaml", "contains",
               ["业问 Octo", "home: https://github.com/90le/octo-rag", "name: 秒针"])
    yield Rule("fork", "Helm 兼容名称", "helm/Chart.yaml", "line", r"^name: weknora$")
    yield Rule("identity", "Helm 安装提示", "helm/templates/NOTES.txt", "contains",
               ["业问 Octo", "90le/octo-rag/blob/main/helm/README.md"])


def job_if(path: Path, job):
    """The `if:` expression of a top-level job, read without a YAML parser.

    Handles a plain expression and a folded block scalar (`if: >-` with the
    expression on the following, deeper-indented lines).
    """
    lines = read_text(path).split("\n")
    inside = False
    current = None
    index = 0
    while index < len(lines):
        line = lines[index]
        index += 1
        if not inside:
            inside = re.match(r"^jobs:\s*(#.*)?$", line) is not None
            continue
        if line and not line[0].isspace() and not line.startswith("#"):
            break  # next top-level key
        named = re.match(r"^  ([A-Za-z0-9_-]+):\s*(#.*)?$", line)
        if named:
            current = named.group(1)
            continue
        condition = re.match(r"^    if:\s*(.*?)\s*$", line)
        if not condition or current != job:
            continue
        expression = condition.group(1).split("#", 1)[0].strip()
        if re.fullmatch(r"[|>][+-]?", expression):
            folded = []
            while index < len(lines) and (not lines[index].strip() or lines[index].startswith("      ")):
                if lines[index].strip():
                    folded.append(lines[index].strip())
                index += 1
            expression = " ".join(folded)
        return expression
    return None


def developer_brand_rules():
    """Keep local Octo development distinct from the upstream Compose stack."""
    for path, anchors in {
        "scripts/dev.sh": ["docker-compose.dev.yml", "cp .env.example .env", "上游镜像名"],
        "scripts/quick-dev.sh": ["./scripts/dev.sh start", "./scripts/dev.sh app", "./scripts/dev.sh frontend"],
        "scripts/check-env.sh": ["./scripts/dev.sh start"],
        "scripts/build-anydoc-lib.sh": ["go build -tags anydoc ./cmd/server"],
        "scripts/start_all.sh": ["上游镜像", "./scripts/dev.sh start", "docs/ops/deploy.md"],
        "scripts/build_images.sh": ["local/octo-weknora-*", "docs/ops/deploy.md"],
        ".env.example": ["./scripts/dev.sh start", "./scripts/dev.sh app", "./scripts/dev.sh frontend"],
    }.items():
        yield Rule("identity", f"业问开发入口 {path}", path, "contains", ["业问 Octo", *anchors])
    yield Rule("fork", "开发诊断不回显配置值", "scripts/check-env.sh", "excludes", [
        'log_success "$var_name = $var_value"',
    ])


def directory_has_file(path: Path):
    return path.is_dir() and any(child.is_file() for child in path.rglob("*"))


LOCALE_DOMAINS = (
    "common", "auth", "chat", "agent", "knowledge", "datasource", "model", "settings", "system", "octo",
    "agentTeam", "channelTeam", "teamActivity",
)


def builtin_skill_rules():
    """Pin user-facing templates separately from stable runtime identifiers."""
    agent_prompt = "config/prompt_templates/agent_system_prompt.yaml"
    yield Rule("identity", "工作区助手身份与命令", agent_prompt, "contains", [
        "You are the 业问 Octo assistant from 秒针 (Miaozhen).",
        "For new Octo CLI examples, use octo-rag.", "octo-rag",
        "notifies them in Octo", "Results arrive as Octo notifications",
    ])
    for name in ("agent_system_prompt", "system_prompt", "intent_prompts", "fallback"):
        yield Rule("identity", f"内置提示词 {name}", f"config/prompt_templates/{name}.yaml",
                   "contains", ["业问 Octo (an enterprise Q&A product by 秒针)"])
    yield Rule("identity", "内置演示技能入口", "skills/executive-pptx/SKILL.md", "contains",
               ['os.environ["OCTO_SKILL_DIR"]', "$OCTO_SKILL_DIR/scripts/html2pptx_pro.mjs"])
    yield Rule("identity", "演示文稿署名", "skills/executive-pptx/scripts/html2pptx_pro.mjs", "contains",
               ["pptx.author = '业问 Octo'", "pptx.company = '秒针'"])
    yield Rule("fork", "Octo IM 会话与 Web 机器访问隔离", "internal/types/session_sandbox_origin.go",
               "contains", ["WithOctoSessionCreation", "SessionAllowsWebSandbox", "AuthSourceIM"])
    yield Rule("fork", "IM 独立容器绑定", "internal/sandbox/im_binding.go",
               "contains", ["PrepareIMBinding", "IsIMSandboxMetadata", "octo-im-v1-"])
    yield Rule("identity", "沙箱技能目录和兼容入口", "internal/sandbox/skill_paths.go", "contains",
               ['"OCTO_SKILL_DIR"', '"YEWEN_SKILL_DIR"', '"WEKNORA_SKILL_DIR"'])


def locale_modules(entry):
    return [entry.with_suffix("") / (domain + ".ts") for domain in LOCALE_DOMAINS]


def locale_barrel(locale):
    imports = [f"import {d} from './{locale}/{d}.ts'" for d in LOCALE_DOMAINS]
    return "\n".join([*imports, "", "export default {", *(f"  ...{d}," for d in LOCALE_DOMAINS), "}", ""])


def broken(rule):
    """Return a reason when the rule does not hold, else None."""
    if rule.kind == "exists":
        if rule.path.is_file() or directory_has_file(rule.path):
            return None
        return "文件或目录不存在"
    if not rule.path.is_file():
        return "文件不存在"
    text = read_text(rule.path)
    if rule.path.relative_to(ROOT).as_posix() in LOCALES and rule.path.with_suffix("").is_dir():
        if text != locale_barrel(rule.path.stem):
            return "语言入口必须导入并展开全部业务模块"
        modules = locale_modules(rule.path)
        for module in modules:
            if not module.is_file():
                return f"缺少语言模块 {module.name}"
        text = "\n".join(read_text(module) for module in modules)
    if rule.kind == "excludes":
        return next((f"禁止使用 {item}" for item in rule.value if item in text), None)
    if rule.kind == "contains":
        missing = [item for item in rule.value if item not in text]
        return f"找不到 {missing[0]}" if missing else None
    if rule.kind == "count":
        needle, floor = rule.value
        found = len(re.findall(needle, text))
        return f"只出现 {found} 次，少于 {floor} 次" if found < floor else None
    if rule.kind == "first-line":
        first = next((line for line in text.split("\n") if line.strip()), "")
        return f"第一行是 {first}" if first != rule.value else None
    if rule.kind == "line":
        pattern = re.compile(rule.value, re.M)
        return None if pattern.search(text) else "找不到这一行"
    if rule.kind == "major-at-least":
        found = re.match(r"\s*v?(\d+)", text)
        major = int(found.group(1)) if found else -1
        return f"版本是 {text.strip()}" if major < rule.value else None
    if rule.kind == "job-if":
        condition = job_if(rule.path, rule.value)
        if condition is None:
            return "作业没有 if 条件"
        return None if GUARD in condition else f"if 条件里没有仓库守卫：{condition}"
    return f"未知的检查类型 {rule.kind}"


def pinned_paths(group=None):
    """Paths the identity and fork rules read: the files a port must not revert."""
    paths = {
        rule.path.relative_to(ROOT).as_posix()
        for rule in rules()
        if rule.kind != "exists" and (group is None or rule.group == group)
    }
    for locale in LOCALES:
        if locale in paths and (ROOT / locale).with_suffix("").is_dir():
            paths.update(module.relative_to(ROOT).as_posix() for module in locale_modules(ROOT / locale))
    return paths


def main():
    problems = []
    for rule in rules():
        reason = broken(rule)
        if reason:
            problems.append((rule.group, rule.path.relative_to(ROOT).as_posix(), rule.label, reason))
    for group in ("identity", "fork"):
        items = [item for item in problems if item[0] == group]
        print(f"{group}: {'ok' if not items else str(len(items)) + ' problem(s)'}")
        for _, path, label, reason in items:
            print(f"  {path}: {label}：{reason}")
    if problems:
        print("产品身份和 fork 专属配置是写死的，改动要在同一个提交里更新 scripts/check_octo_identity.py")
    return 1 if problems else 0


if __name__ == "__main__":
    sys.stdout.reconfigure(encoding="utf-8")
    sys.exit(main())
