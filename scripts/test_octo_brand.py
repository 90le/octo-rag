#!/usr/bin/env python3
"""Test copy replacements and index isolation using disposable local checkouts."""
import contextlib
import io
import os
from pathlib import Path
import subprocess
import tempfile
import unittest
from unittest.mock import patch

if __package__:
    from . import octo_brand as brand
else:
    import octo_brand as brand


class CopyTests(unittest.TestCase):
    def test_display_copy_and_commands(self):
        for name, source, expected in (
            ("frontend/src/i18n/locales/zh-CN.ts", "intro: '腾讯的 WeKnora 助手'", "intro: '秒针的 业问 Octo 助手'"),
            ("frontend/src/i18n/locales/zh-TW.ts", "intro: '騰訊 WeKnora'", "intro: '秒針 業問 Octo'"),
            ("frontend/index.html", "<title>WeKnora · Tencent</title>", "<title>Octo · Miaozhen</title>"),
            ("frontend/src/X.vue", "<p>WeKnora Lite</p>", "<p>Octo Lite</p>"),
            ("cli/cmd/root.go", 'Short: "WeKnora CLI",', 'Short: "Octo CLI",'),
            ("cli/skills/new/SKILL.md", "Run `weknora kb list` or `weknora --help`.", "Run `octo kb list` or `octo --help`."),
            ("config/prompt_templates/demo.yaml", "  You are WeKnora from Tencent.", "  You are Octo from Miaozhen."),
            ("website-docs/help.md", "Connect WeKnora to Tencent Cloud.", "Connect Octo to Tencent Cloud."),
            ("miniprogram/app.json", '"navigationBarTitleText": "WeKnora"', '"navigationBarTitleText": "Octo"'),
            ("docs/product/intro.md", "业问 WeKnora 集成腾讯云", "业问 Octo 集成腾讯云"),
            ("cli/main.go", 'Title: "WeKnora", ID: "WeKnora",', 'Title: "Octo", ID: "WeKnora",'),
        ):
            with self.subTest(name=name):
                self.assertTrue(brand.eligible(name))
                actual = brand.rewrite(name, source)
                self.assertEqual(actual, expected)
                self.assertEqual(brand.rewrite(name, actual), actual)

    def test_static_markup_copy_only(self):
        for name in ("frontend/src/X.vue", "page.html", "view.tsx", "miniprogram/view.wxml"):
            for source, expected in (
                ('<img src="@/assets/img/weknora.png" alt="WeKnora" />',
                 '<img src="@/assets/img/weknora.png" alt="Octo" />'),
                ('<div id="WeKnora" class="WeKnora">WeKnora</div>',
                 '<div id="WeKnora" class="WeKnora">Octo</div>'),
                ('<p :title="WeKnora" title="WeKnora" aria-label="Try WeKnora">WeKnora</p>',
                 '<p :title="WeKnora" title="Octo" aria-label="Try Octo">Octo</p>'),
                ('  aria-label="WeKnora"', '  aria-label="Octo"'),
                ('<div title="{{ WeKnora }}" data-title="WeKnora">WeKnora</div>',
                 '<div title="{{ WeKnora }}" data-title="WeKnora">Octo</div>'),
                ('<div title={WeKnora}>{WeKnora}</div>', '<div title={WeKnora}>{WeKnora}</div>'),
            ):
                with self.subTest(name=name, source=source):
                    self.assertEqual(brand.rewrite(name, source), expected)

    def test_cli_examples_and_compatibility(self):
        for cmd in "agent api auth chat chunk config doc doctor kb link mcp message model profile search session skills".split():
            for name in ("cli/skills/new/SKILL.md", "cli/cmd/root.go"):
                for prefix in ("  ", "  $ ", "Example: `  ", "Use: ", '   "'):
                    with self.subTest(cmd=cmd, name=name, prefix=prefix):
                        self.assertEqual(brand.rewrite(name, f"{prefix}weknora {cmd} list"),
                                         f"{prefix}octo {cmd} list")
        for name in ("cli/README.md", "cli/cmd/root.go"):
            for line in ("兼容 `weknora kb list`，建议使用 `octo kb list`",
                         "Still supports `weknora profile`", "Legacy `weknora --help`", "新旧命令 weknora auth"):
                self.assertEqual(brand.rewrite(name, line), line)
        self.assertEqual(brand.rewrite("cli/cmd/root.go", "// weknora kb"), "// weknora kb")
        self.assertEqual(brand.rewrite("help.md", "WeKnora 支持腾讯元宝和腾讯云"), "业问 Octo 支持腾讯元宝和腾讯云")

    def test_technical_identifiers_attribution_and_providers(self):
        for line in (
            "MIT Copyright (c) Tencent WeKnora", "Based on Tencent/WeKnora (© 2026 Tencent)",
            "用户配置目录内的 `WeKnora Lite`", "使用兼容入口 `weknora skills install`。", "上游 Tencent/WeKnora", "兼容旧命令 weknora kb list",
            "Legacy: `weknora kb list`", "Originally derived from WeKnora", "github.com/Tencent/WeKnora/client",
            "https://github.com/Tencent/WeKnora/releases", "X-WeKnora-Signature", "WeKnora.refreshToken()",
            "WEKNORA_API_KEY", "github.repository == 'Tencent/WeKnora'", "Tencent/BrowserSkill", "腾讯开源方案",
            "腾讯混元、腾讯云和腾讯文档", "Tencent VectorDB", "Tencent LKEAP", "Tencent Yuanbao", "腾讯元宝", "騰訊元寶", "WeKnora Cloud", "腾讯 WeMM-Embedding", "WeKnora 云服务",
            "wechatopenai/weknora-app", "90le/octo-weknora", "weknora-server", "`~/.weknora/config`",
            "WeKnoraAgent", "TencentCloud", "weknora_ask", "WeKnora.exe", "Yewen.refreshToken()", "{{ WeKnora }}",
        ):
            with self.subTest(line=line):
                self.assertEqual(brand.rewrite("docs/new.md", line), line)
        for line in ('Title: WeKnora,', 'module github.com/Tencent/WeKnora', 'req.Header.Set("X-WeKnora-Signature", key)',
                     'p := filepath.Join(home, "WeKnora Lite")', 'ServiceName: "WeKnora"', 'ID: "WeKnora"'):
            self.assertEqual(brand.rewrite("internal/demo.go", line), line)

    def test_historical_generated_and_untrusted_files_not_edited(self):
        for name in ("docs/history/old.md", "licenses/vendor.md", "docs/ops/releases.md", "CHANGELOG.md",
                     "docs/guides/07-releases/v0.8.3.md", "website-docs/07-releases/v0.8.3.md", "third_party/foreign/config.yml", "module/vendor/foo.js",
                     "migrations/up.sql", "docs/swagger.yaml", "frontend/src/guard.test.ts", "scripts/test_detector.py", "scripts/test-git-hooks.sh",
                     "config/key.env", ".env.production", "tools/package-lock.json", "tests/old.md", "../escape.md", "graphify-out/wiki/index.md",
                     "本地运维资料/示例.md", "miniprogram/project.private.config.json"):
            self.assertFalse(brand.eligible(name), name)


class GitTests(unittest.TestCase):
    def setUp(self):
        env = {k: v for k, v in os.environ.items() if not k.startswith("GIT_")}
        env.update(GIT_CONFIG_NOSYSTEM="1", GIT_CONFIG_GLOBAL=os.devnull, GIT_ALLOW_PROTOCOL="file")
        isolated = patch.dict(os.environ, env, clear=True)
        isolated.start()
        self.addCleanup(isolated.stop)
        folder = tempfile.TemporaryDirectory()
        self.addCleanup(folder.cleanup)
        self.root = Path(folder.name).resolve()
        local = patch.object(brand, "ROOT", self.root)
        local.start()
        self.addCleanup(local.stop)
        self.path = self.root / "文 档.md"
        self.git("init", "-q", "-b", "main")
        self.git("config", "user.name", "Octo tests")
        self.git("config", "user.email", "test@example.org")
        self.git("config", "core.autocrlf", "false")
        self.path.write_bytes(b"Existing WeKnora text\r\n")
        self.git("add", ".")
        self.git("commit", "-qm", "base")

    def git(self, *args):
        return subprocess.check_output(["git", *args], cwd=self.root, stderr=subprocess.PIPE)

    def run_tool(self, *args, status=0):
        output = io.StringIO()
        with contextlib.redirect_stdout(output), contextlib.redirect_stderr(output):
            actual = brand.main(args)
        self.assertEqual(actual, status, output.getvalue())
        return output.getvalue()

    def test_compare_committed_untracked_and_worktree_preserves_crlf(self):
        path = self.root / "new.md"
        path.write_bytes(b"Try `weknora kb list`\r\n")
        self.path.write_bytes(self.path.read_bytes() + b"WeKnora Lite\r\n")
        self.git("commit", "-am", "ported")
        path.write_bytes(b"Try `weknora kb list`\r\n")
        self.run_tool("--base", "HEAD^", status=1)
        self.assertIn(b"WeKnora Lite", self.path.read_bytes())
        self.run_tool("--base", "HEAD^", "--write")
        self.assertEqual(self.path.read_bytes(), b"Existing WeKnora text\r\nOcto Lite\r\n")
        self.assertEqual(path.read_bytes(), b"Try `octo kb list`\r\n")
        self.assertIn("?? new.md", self.git("status", "--porcelain").decode())
        self.run_tool("--base", "HEAD^")
        self.run_tool("--all", status=1)
        self.run_tool("--base", "unknown", status=2)

    def test_only_restage_fully_staged_product_files(self):
        self.path.write_bytes(b"New WeKnora text\n")
        other = self.root / "other.md"
        other.write_bytes(b"Do not add WeKnora changes")
        self.git("add", "--", self.path.name)
        self.run_tool("--staged", "--write")
        self.assertEqual(self.git("show", ":" + self.path.name), b"New Octo text\n")
        self.assertEqual(self.path.read_bytes(), b"New Octo text\n")
        self.assertEqual(other.read_bytes(), b"Do not add WeKnora changes")
        self.run_tool("--staged")

    def test_partial_staging_refuses_write_even_if_worktree_is_already_fixed(self):
        self.path.write_bytes(b"WeKnora product\n")
        self.git("add", "--", self.path.name)
        self.path.write_bytes(b"Octo product\nuser draft\n")
        self.run_tool("--staged", status=1)
        self.run_tool("--staged", "--write", status=2)
        self.assertEqual(self.path.read_bytes(), b"Octo product\nuser draft\n")
        self.assertEqual(self.git("show", ":" + self.path.name), b"WeKnora product\n")


if __name__ == "__main__":
    unittest.main()
