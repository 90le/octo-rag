#!/usr/bin/env python3
"""Tests for scripts/check_docs.py and scripts/octo_changelog.py."""
from __future__ import annotations

import contextlib, io, os, subprocess, sys, tempfile, unittest
from pathlib import Path
from unittest.mock import patch

if __package__: from . import check_docs
else: import check_docs


def layout(tracked, ignored=()):
    f = check_docs.Findings()
    check_docs.check_layout(tracked, set(ignored), f)
    return sorted((loc, msg) for _, loc, _, msg in f.items)


class LayoutAndLinks(unittest.TestCase):
    def test_layout_rules(self):
        tracked = check_docs.tracked_paths()
        self.assertEqual(layout(tracked), [])
        self.assertEqual(layout(tracked, ignored=set(check_docs.TRACKED_DESPITE_IGNORE)), [])
        for d in check_docs.LOCAL_ONLY_DIRS:
            self.assertIn((f"{d}/notes.md", "本机专有目录里的文件不能入库"), layout(tracked + [f"{d}/notes.md"]))
        self.assertIn(("internal/trace.log", "被 .gitignore 忽略的文件被强行加入"), layout(tracked + ["internal/trace.log"], ignored={"internal/trace.log"}))
        self.assertIn(("docs/history/2026-01-01-session.md", "docs/history/ 已冻结，不能新增文件"), layout(tracked + ["docs/history/2026-01-01-session.md"]))
        self.assertEqual(layout(tracked + ["docs/history/roadmap-v1.x-archive.md"]), [])

    def test_frozen_history_links(self):
        f = check_docs.Findings()
        with tempfile.TemporaryDirectory() as d:
            root = Path(d)
            for sub in ("docs/product", "docs/ops", "docs/history"): (root / sub).mkdir(parents=True)
            (root / "docs/history/OCTO-PLAN.md").write_text("# Plan\n", encoding="utf-8")
            (root / "docs/history/roadmap-v1.x-archive.md").write_text("# Archive\n", encoding="utf-8")
            live = root / "docs/product/feature.md"; live.write_text("[a](../history/OCTO-PLAN.md)\n[b](../history/roadmap-v1.x-archive.md)\n", encoding="utf-8")
            exempt = root / "docs/ops/releases.md"; exempt.write_text("[a](../history/OCTO-PLAN.md)\n[b](../history/roadmap-v1.x-archive.md)\n", encoding="utf-8")
            with patch.object(check_docs, "ROOT", root): check_docs.check_links([live, exempt], f)
        self.assertEqual([(loc, line) for _, loc, line, _ in f.items], [("docs/product/feature.md", 1), ("docs/product/feature.md", 2)])


class EnvSecretsAndVersions(unittest.TestCase):
    def test_env_names_and_scope(self):
        self.assertEqual(check_docs.env_names_in("设置 `AUTO_MIGRATE`；`graphify-out/X.md` 与 `SKIP_HOOKS=1` 不算。"), {"AUTO_MIGRATE"})
        octo = {p.relative_to(check_docs.ROOT).as_posix() for p in check_docs.doc_files()}
        self.assertNotIn("docreader/README.md", octo); self.assertNotIn("client/README.md", octo)
        with tempfile.TemporaryDirectory() as d:
            p = Path(d) / "doc.md"; p.write_text("`MISSING_ENV_VAR_XYZ`\n", encoding="utf-8"); f = check_docs.Findings()
            with patch.object(check_docs, "env_names_defined_outside_markdown", return_value=set()): check_docs.check_env_names([p], f)
            self.assertEqual(len(f.items), 1)

    def test_secrets_versions_and_other_markdown(self):
        with tempfile.TemporaryDirectory() as d:
            octo_p, up_p = Path(d) / "a.md", Path(d) / "b.md"
            octo_p.write_text("- `http://10.0.0.12:8080`\n- token: abcdefghijklmnop\n- desktop-l9fnllu /srv/octo-staging/\n- https://node.tail123.ts.net\n", encoding="utf-8")
            up_p.write_text("- `http://10.0.0.12:8080`\n- token: abcdefghijklmnop\n", encoding="utf-8")
            f = check_docs.Findings()
            check_docs.check_secrets([octo_p], f); check_docs.check_secrets([up_p], f, check_docs.CREDENTIAL_PATTERNS)
            self.assertEqual(sorted((loc, ln) for _, loc, ln, _ in f.items), [(str(octo_p), 1), (str(octo_p), 2), (str(octo_p), 3), (str(octo_p), 4), (str(up_p), 2)])
        fv = check_docs.Findings(); check_docs.check_versions(fv)
        self.assertIn("frontend/package-lock.json", check_docs.VERSION_SOURCES)
        self.assertEqual(fv.items, [])
        tracked = ["README.md", "cli/README.md", "docreader/testdata/test.md", "docs/history/OCTO-PLAN.md", "docs/history/README.md"]
        self.assertEqual([p.relative_to(check_docs.ROOT).as_posix() for p in check_docs.other_markdown(tracked, [check_docs.ROOT / "README.md"])], ["cli/README.md", "docs/history/README.md"])


class ChangelogTests(unittest.TestCase):
    text = "# Changelog\n\n## [未发布]\n\n### 修复\n\n- **扫描 PDF**　首次读取更快。\n\n## [1.10.0] - 2026-12-12\n\n### 修复\n\n- **扫描 PDF**　释放资源。\n\n## [1.9.0] - 2026-12-01\n"

    def test_validate_add_and_published(self):
        c = check_docs.octo_changelog
        self.assertEqual(c.validate(self.text, "1.10.0"), [])
        for old, new in (("## [未发布]", ""), ("1.10.0", "1.11.0"), ("1.9.0", "1.12.0"), ("2026-12-12", "2026-02-30"), ("2026-12-01", "2026-12-13")):
            self.assertTrue(c.validate(self.text.replace(old, new), "1.10.0"))
        for extra in ("### 修复", "### 新增", "- **扫描 pdf**　已改进。", "- 未归类。"):
            self.assertTrue(c.validate(self.text.replace("## [1.10.0]", extra + "\n## [1.10.0]"), "1.10.0"))
        for eol in ("\n", "\r\n"):
            orig = self.text.replace("\n", eol)
            upd = c.add_topic(c.add_topic(orig, "1.10.0", "新增", "助手", "按会话恢复。", 42), "1.10.0", "改进", "解析器", "优化预览。")
            self.assertEqual(c.validate(upd, "1.10.0"), [])
            self.assertIn("/pull/42)", upd)
            self.assertEqual(upd.split("## [1.10.0]")[1], orig.split("## [1.10.0]")[1])
            with self.assertRaises(ValueError): c.add_topic(upd, "1.10.0", "新增", "助手", "另一条。")
        pending = self.text.replace("首次读取更快。", "更新待发布说明。")
        released = pending.replace("## [未发布]", "## [未发布]\n\n## [1.11.0] - 2026-12-13")
        self.assertEqual(c.published_changes(self.text, released), [])
        self.assertTrue(c.published_changes(self.text, released.replace("释放资源。", "改写历史。")))

    def test_cli_and_tracked_paths(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp); path = root / "CHANGELOG.md"; path.write_bytes(self.text.encode())
            (root / "VERSION").write_text("1.10.0\n", encoding="utf-8")
            args = ["octo_changelog.py", "新增", "对话", "可按目录检索。"]
            with patch.object(check_docs.octo_changelog, "ROOT", root), patch("sys.argv", args):
                with contextlib.redirect_stdout(io.StringIO()) as buf: check_docs.octo_changelog.main()
                self.assertIn("+### 新增", buf.getvalue()); self.assertEqual(path.read_bytes().decode(), self.text)
                args.append("--write"); check_docs.octo_changelog.main(); self.assertIn("**对话**", path.read_text(encoding="utf-8"))
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp); env = dict(os.environ, GIT_CONFIG_GLOBAL=str(root / "none")); env.pop("GIT_CONFIG_SYSTEM", None)
            git = lambda *a: subprocess.run(["git", "-C", str(root), *a], capture_output=True, env=env, check=True)
            git("init", "-q"); (root / ".gitignore").write_text("ignored.txt\n", encoding="utf-8")
            (root / "ignored.txt").write_text("", encoding="utf-8"); (root / "kept.txt").write_text("", encoding="utf-8")
            git("add", "-f", "ignored.txt"); git("add", "kept.txt")
            with patch.object(check_docs, "ROOT", root):
                self.assertEqual(check_docs.tracked_paths(), ["ignored.txt", "kept.txt"])
                self.assertEqual(check_docs.tracked_paths("-i", "-c", "--exclude-per-directory=.gitignore"), ["ignored.txt"])
if __name__ == "__main__": sys.stdout.reconfigure(encoding="utf-8"); unittest.main()
