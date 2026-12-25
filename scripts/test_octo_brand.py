#!/usr/bin/env python3
"""Test copy replacements and index isolation using disposable local checkouts."""
import contextlib, io, json, os, subprocess, tempfile, unittest
from pathlib import Path
from unittest.mock import patch

if __package__: from . import octo_brand as brand
else: import octo_brand as brand


class CopyTests(unittest.TestCase):
    def test_display_copy_commands_and_compat(self):
        for name, src, exp in (
            ("frontend/src/i18n/locales/zh-CN.ts", "intro: '腾讯的 WeKnora 助手'", "intro: '秒针的 业问 · Octo RAG 助手'"),
            ("frontend/index.html", "<title>WeKnora · Tencent</title>", "<title>Octo RAG · Miaozhen</title>"),
            ("cli/cmd/root.go", 'Short: "WeKnora CLI",', 'Short: "Octo RAG CLI",'),
            ("cli/skills/new/SKILL.md", "Run `weknora kb list`.", "Run `octo-rag kb list`."),
            ("docs/product/intro.md", "业问 WeKnora 集成腾讯云", "业问 Octo RAG 集成腾讯云"),
        ):
            self.assertTrue(brand.eligible(name)); self.assertEqual(brand.rewrite(name, src), exp)
        for line in ("MIT Copyright (c) Tencent WeKnora", "X-WeKnora-Signature", "WEKNORA_API_KEY", "Tencent WorkBuddy", "腾讯元宝", "github.com/Tencent/WeKnora/client"):
            self.assertEqual(brand.rewrite("docs/new.md", line), line)
        for bad in (".weknora/project.yaml", "docs/history/old.md", "CHANGELOG.md", "migrations/up.sql", "scripts/test_detector.py"):
            self.assertFalse(brand.eligible(bad), bad)

    def test_static_markup_and_technical_fields(self):
        self.assertEqual(brand.rewrite("frontend/src/X.vue", '<p :title="WeKnora" title="WeKnora">WeKnora</p>'), '<p :title="WeKnora" title="Octo RAG">Octo RAG</p>')
        self.assertEqual(brand.rewrite("package.json", '{"title":"WeKnora","provider":"Tencent"}'), '{"title":"Octo RAG","provider":"Tencent"}')


class GitTests(unittest.TestCase):
    def test_staged_and_base_normalization(self):
        env = {k: v for k, v in os.environ.items() if not k.startswith("GIT_")}; env.update(GIT_CONFIG_NOSYSTEM="1", GIT_CONFIG_GLOBAL=os.devnull)
        with tempfile.TemporaryDirectory() as d, patch.dict(os.environ, env, clear=True), patch.object(brand, "ROOT", Path(d).resolve()):
            root = Path(d).resolve(); path = root / "文 档.md"
            git = lambda *a: subprocess.check_output(["git", *a], cwd=root, stderr=subprocess.PIPE)
            git("init", "-q", "-b", "main"); git("config", "user.name", "Octo"); git("config", "user.email", "t@example.org"); git("config", "core.autocrlf", "false")
            path.write_bytes(b"Existing WeKnora text\r\n"); git("add", "."); git("commit", "-qm", "base")
            path.write_bytes(b"New WeKnora text\r\n"); git("add", "--", path.name)
            with contextlib.redirect_stdout(io.StringIO()), contextlib.redirect_stderr(io.StringIO()):
                self.assertEqual(brand.main(["--staged"]), 1)
                self.assertEqual(brand.main(["--staged", "--write"]), 0)
            self.assertEqual(path.read_bytes(), b"New Octo RAG text\r\n")
            self.assertEqual(git("show", ":" + path.name), b"New Octo RAG text\r\n")
            path.write_bytes(b"WeKnora product\n"); git("add", "--", path.name); path.write_bytes(b"Octo RAG product\nuser draft\n")
            with contextlib.redirect_stdout(io.StringIO()), contextlib.redirect_stderr(io.StringIO()):
                self.assertEqual(brand.main(["--staged", "--write"]), 2)
            with self.assertRaises(FileNotFoundError): brand.load_brand()
            cfg = root / brand.BRAND_FILE; cfg.parent.mkdir(); cfg.write_text(json.dumps({}), encoding="utf-8")
            with self.assertRaises(ValueError): brand.load_brand()


if __name__ == "__main__": unittest.main()
