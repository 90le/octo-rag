#!/usr/bin/env python3
"""Test copy replacements and index isolation using disposable local checkouts."""
import contextlib
import io
import json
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
            ("frontend/src/i18n/locales/zh-CN.ts", "intro: '腾讯的 WeKnora 助手'", "intro: '秒针的 业问 · Octo RAG 助手'"),
            ("frontend/src/i18n/locales/zh-TW.ts", "intro: '騰訊 WeKnora'", "intro: '秒針 業問 · Octo RAG'"),
            ("frontend/index.html", "<title>WeKnora · Tencent</title>", "<title>Octo RAG · Miaozhen</title>"),
            ("frontend/src/X.vue", "<p>WeKnora Lite</p>", "<p>Octo RAG Lite</p>"),
            ("cli/cmd/root.go", 'Short: "WeKnora CLI",', 'Short: "Octo RAG CLI",'),
            ("cli/skills/new/SKILL.md", "Run `weknora kb list` or `weknora --help`.", "Run `octo-rag kb list` or `octo-rag --help`."),
            ("config/prompt_templates/demo.yaml", "  You are WeKnora from Tencent.", "  You are Octo RAG from Miaozhen."),
            ("website-docs/help.md", "Connect WeKnora to Tencent Cloud.", "Connect Octo RAG to Tencent Cloud."),
            ("miniprogram/app.json", '"navigationBarTitleText": "WeKnora"', '"navigationBarTitleText": "Octo RAG"'),
            ("docs/product/intro.md", "业问 WeKnora 集成腾讯云", "业问 Octo RAG 集成腾讯云"),
            ("cli/main.go", 'Title: "WeKnora", ID: "WeKnora",', 'Title: "Octo RAG", ID: "WeKnora",'),
        ):
            with self.subTest(name=name):
                self.assertTrue(brand.eligible(name))
                actual = brand.rewrite(name, source)
                self.assertEqual(actual, expected)
                self.assertEqual(brand.rewrite(name, actual), actual)

    def test_target_and_compatibility_are_separate(self):
        current = brand.POLICY["compatibility"]
        self.assertEqual(current["cli"], "octo")
        self.assertEqual(current["legacy_cli"], "weknora")
        self.assertEqual(current["repository"], "90le/octo-weknora")
        self.assertEqual(current["go_module"], "github.com/Tencent/WeKnora")
        self.assertEqual(brand.TARGET["env_prefix"], "OCTO_RAG_")
        self.assertEqual(brand.TARGET["mcp_tool_prefix"], "octo_rag_")
        self.assertFalse(brand.eligible(brand.BRAND_FILE))
        for value in (current["cli"], current["legacy_env_prefix"], *current["config_paths"],
                      current["go_module"], current["repository"], current["image_prefix"]):
            self.assertEqual(brand.rewrite("help.md", value), value)

    def test_mixed_copy_and_technical_fields(self):
        for source, expected in (
            ('{"title":"WeKnora","userAgent":"Tencent Client","provider":"Tencent"}',
             '{"title":"Octo RAG","userAgent":"Tencent Client","provider":"Tencent"}'),
            ('{"label":"WeKnora","command":"weknora kb list","path":"WeKnora Lite"}',
             '{"label":"Octo RAG","command":"weknora kb list","path":"WeKnora Lite"}'),
            ('{"title":"WeKnora","protocol":"WeKnora","alias":"weknora --help"}',
             '{"title":"Octo RAG","protocol":"WeKnora","alias":"weknora --help"}'),
        ):
            rewritten = brand.rewrite("package.json", source)
            self.assertEqual(rewritten, expected)
            self.assertEqual(brand.rewrite("package.json", rewritten), expected)
        for line in ("原作者 Tencent", "维护者署名 腾讯", "Author: Tencent", "Developed by Tencent",
                     "User-Agent: WeKnora", "mcp://example.org/WeKnora", "Tencent WorkBuddy",
                     "腾讯元器", "腾讯云 OCR", "Tencent WeCom", "Tencent CodeBuddy"):
            self.assertEqual(brand.rewrite("help.md", line), line)
        mixed = "WeKnora connects to Tencent WorkBuddy via X-WeKnora-Signature"
        self.assertEqual(brand.rewrite("help.md", mixed), mixed.replace("WeKnora connects", "Octo RAG connects"))

    def test_static_markup_copy_only(self):
        for name in ("frontend/src/X.vue", "page.html", "view.tsx", "miniprogram/view.wxml"):
            for source, expected in (
                ('<img src="@/assets/img/weknora.png" alt="WeKnora" />',
                 '<img src="@/assets/img/weknora.png" alt="Octo RAG" />'),
                ('<div id="WeKnora" class="WeKnora">WeKnora</div>',
                 '<div id="WeKnora" class="WeKnora">Octo RAG</div>'),
                ('<p :title="WeKnora" title="WeKnora" aria-label="Try WeKnora">WeKnora</p>',
                 '<p :title="WeKnora" title="Octo RAG" aria-label="Try Octo RAG">Octo RAG</p>'),
                ('  aria-label="WeKnora"', '  aria-label="Octo RAG"'),
                ('<div title="{{ WeKnora }}" data-title="WeKnora">WeKnora</div>',
                 '<div title="{{ WeKnora }}" data-title="WeKnora">Octo RAG</div>'),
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
                                         f"{prefix}octo-rag {cmd} list")
        for name in ("cli/README.md", "cli/cmd/root.go"):
            for line in ("兼容 `weknora kb list`，建议使用 `octo kb list`",
                         "Still supports `weknora profile`", "Legacy `weknora --help`", "新旧命令 weknora auth"):
                self.assertEqual(brand.rewrite(name, line), line)
        self.assertEqual(brand.rewrite("cli/cmd/root.go", "// weknora kb"), "// weknora kb")
        self.assertEqual(brand.rewrite("help.md", "WeKnora 支持腾讯元宝和腾讯云"), "业问 · Octo RAG 支持腾讯元宝和腾讯云")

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
        for name in (".config/weknora/config.yaml", ".octo-rag/project.yaml", ".weknora/project.yaml",
                     "docs/history/old.md", "licenses/vendor.md", "docs/ops/releases.md", "CHANGELOG.md",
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
        self.assertEqual(self.path.read_bytes(), b"Existing WeKnora text\r\nOcto RAG Lite\r\n")
        self.assertEqual(path.read_bytes(), b"Try `octo-rag kb list`\r\n")
        self.assertIn("?? new.md", self.git("status", "--porcelain").decode())
        self.run_tool("--base", "HEAD^")
        self.run_tool("--all", status=1)
        self.run_tool("--base", "unknown", status=2)

    def test_preview_and_repeated_write_leave_existing_settings_intact(self):
        config = self.root / brand.BRAND_FILE
        config.parent.mkdir()
        config.write_text(json.dumps(brand.POLICY), encoding="utf-8")
        existing = self.root / ".weknora" / "project.yaml"
        existing.parent.mkdir()
        existing.write_bytes(b"host: https://example.invalid\ncommand: weknora kb list\n")
        self.path.write_bytes(b"Run `weknora kb list` with WeKnora.\r\n")
        original = {p: p.read_bytes() for p in (config, existing, self.path)}
        self.run_tool(status=1)
        self.assertEqual({p: p.read_bytes() for p in original}, original)
        self.run_tool("--write")
        original[self.path] = b"Run `octo-rag kb list` with Octo RAG.\r\n"
        self.assertEqual({p: p.read_bytes() for p in original}, original)
        self.run_tool("--write")
        self.assertEqual({p: p.read_bytes() for p in original}, original)
        self.assertEqual(brand.load_brand(), brand.POLICY)

    def test_missing_or_unsafe_policy_is_rejected(self):
        config = self.root / brand.BRAND_FILE
        config.parent.mkdir()
        with self.assertRaises(FileNotFoundError):
            brand.load_brand()
        for data in ({}, {**brand.POLICY, "target": {**brand.TARGET, "cli": "tool && unexpected"}},
                     {**brand.POLICY, "exceptions": {}}):
            config.write_text(json.dumps(data), encoding="utf-8")
            with self.assertRaises(ValueError):
                brand.load_brand()

    def test_staged_policy_must_match_checkout(self):
        config = self.root / brand.BRAND_FILE
        config.parent.mkdir()
        config.write_text(json.dumps(brand.POLICY), encoding="utf-8")
        self.git("add", brand.BRAND_FILE)
        config.write_text("{}", encoding="utf-8")
        self.run_tool("--staged", "--write", status=2)
        self.assertEqual(config.read_bytes(), b"{}")

    def test_only_restage_fully_staged_product_files(self):
        self.path.write_bytes(b"New WeKnora text\n")
        other = self.root / "other.md"
        other.write_bytes(b"Do not add WeKnora changes")
        self.git("add", "--", self.path.name)
        self.run_tool("--staged", "--write")
        self.assertEqual(self.git("show", ":" + self.path.name), b"New Octo RAG text\n")
        self.assertEqual(self.path.read_bytes(), b"New Octo RAG text\n")
        self.assertEqual(other.read_bytes(), b"Do not add WeKnora changes")
        self.run_tool("--staged")

    def test_partial_staging_refuses_write_even_if_worktree_is_already_fixed(self):
        self.path.write_bytes(b"WeKnora product\n")
        self.git("add", "--", self.path.name)
        self.path.write_bytes(b"Octo RAG product\nuser draft\n")
        self.run_tool("--staged", status=1)
        self.run_tool("--staged", "--write", status=2)
        self.assertEqual(self.path.read_bytes(), b"Octo RAG product\nuser draft\n")
        self.assertEqual(self.git("show", ":" + self.path.name), b"WeKnora product\n")


if __name__ == "__main__":
    unittest.main()
