#!/usr/bin/env python3
"""Tests for scripts/check_docs.py.

The checks are what stop a stray note, a file from .scratch/ or a renamed
interface label from being committed unnoticed, so they get their own tests:
`python3 scripts/test_check_docs.py`.
"""

import contextlib
import io
import os
import subprocess
import sys
import tempfile
import unittest
from unittest.mock import patch
from pathlib import Path

if __package__:
    from . import check_docs
else:
    import check_docs

INDEX = check_docs.read_text(check_docs.ROOT / "docs" / "README.md")


def layout(tracked, ignored=()):
    findings = check_docs.Findings()
    check_docs.check_layout(tracked, set(ignored), INDEX, findings)
    return sorted((location, message) for _, location, _, message in findings.items)


def real_tracked():
    return check_docs.tracked_paths()


class Layout(unittest.TestCase):
    def test_repository_passes(self):
        self.assertEqual(layout(real_tracked()), [])

    def test_local_only_directory_is_rejected(self):
        for directory in check_docs.LOCAL_ONLY_DIRS:
            problems = layout(real_tracked() + [f"{directory}/notes.md"])
            self.assertIn((f"{directory}/notes.md", "本机专有目录里的文件不能入库"), problems)

    def test_file_ignored_by_gitignore_is_rejected(self):
        tracked = real_tracked()
        self.assertIn(
            ("internal/trace.log", "被 .gitignore 忽略的文件被强行加入"),
            layout(tracked + ["internal/trace.log"], ignored={"internal/trace.log"}),
        )
        # The upstream files that were tracked before the rules existed stay allowed.
        self.assertEqual(layout(tracked, ignored=set(check_docs.TRACKED_DESPITE_IGNORE)), [])

    def test_new_top_level_entry_is_rejected_and_a_removed_one_is_noticed(self):
        tracked = real_tracked()
        added = "顶层多出未登记的条目；确需新增时在 scripts/check_docs.py 登记"
        self.assertIn(("NOTES.md", added), layout(tracked + ["NOTES.md"]))
        self.assertIn(("reports", added), layout(tracked + ["reports/overview.md"]))
        removed = [p for p in tracked if not p.startswith("helm/")]
        self.assertTrue(any(location == "helm" and "被删除" in message for location, message in layout(removed)))

    def test_unregistered_markdown_is_rejected(self):
        tracked = real_tracked()
        stray = "未登记的 Markdown 文件；说明只写进已有文档，临时的内容放 .scratch/"
        for path in ["internal/event/HANDOFF.md", "cli/notes/plan.md", "website-docs/99-new/page.md"]:
            self.assertIn((path, stray), layout(tracked + [path]))
        for path in [
            "internal/im/octo/CAPABILITIES.md",
            ".agents/skills/octo-release/SKILL.md",
            "docreader/README.md",
            "docreader/testdata/test.md",
            "docs/guides/04-api/01-api-overview.md",
        ]:
            self.assertEqual(layout(tracked + [path]), [], path)

    def test_guide_index(self):
        path = "docs/guides/03-features/00-unlisted.md"
        self.assertIn((path, "产品参考未登记到 docs/guides/README.md"), layout(real_tracked() + [path]))

    def test_docs_tree(self):
        tracked = real_tracked()
        self.assertIn(
            ("docs/product/new-page.md", "新文档没有登记到 docs/README.md 的索引"),
            layout(tracked + ["docs/product/new-page.md"]),
        )
        self.assertIn(
            ("docs/history/2026-01-01-session.md", "docs/history/ 已冻结，不能新增文件"),
            layout(tracked + ["docs/history/2026-01-01-session.md"]),
        )
        unregistered = "docs/ 里未登记的文件；新增文档先在已有文档里加小节"
        self.assertIn(("docs/AI_HANDOFF.md", unregistered), layout(tracked + ["docs/AI_HANDOFF.md"]))
        self.assertIn(("docs/foo/product/architecture.md", unregistered), layout(tracked + ["docs/foo/product/architecture.md"]))
        # docs/images/ is for pictures that pages embed, not a place for notes.
        self.assertIn(("docs/images/notes.md", unregistered), layout(tracked + ["docs/images/notes.md"]))
        self.assertEqual(layout(tracked + ["docs/images/new-diagram.png"]), [])


class FrozenHistoryLinks(unittest.TestCase):
    def test_live_docs_reject_frozen_history_and_exempt_docs_allow_it(self):
        findings = check_docs.Findings()
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            (root / "docs/product").mkdir(parents=True)
            (root / "docs/ops").mkdir(parents=True)
            (root / "docs/history").mkdir(parents=True)
            plan = root / "docs/history/OCTO-PLAN.md"
            plan.write_text("# Plan\n", encoding="utf-8")
            live = root / "docs/product/feature.md"
            live.write_text("详见 [计划](../history/OCTO-PLAN.md)。\n", encoding="utf-8")
            exempt = root / "docs/ops/releases.md"
            exempt.write_text("历史见 [计划](../history/OCTO-PLAN.md)。\n", encoding="utf-8")
            original_root = check_docs.ROOT
            check_docs.ROOT = root
            try:
                check_docs.check_links([live, exempt], findings)
            finally:
                check_docs.ROOT = original_root
        self.assertEqual(
            [(loc, msg) for _, loc, _, msg in findings.items],
            [("docs/product/feature.md", "现行文档不得引用已冻结的历史文件：../history/OCTO-PLAN.md")],
        )


class UiNames(unittest.TestCase):
    """configuration.md quotes the labels the pages show; each must still exist."""
    CORPUS = "<h4>谁可以私聊</h4>\n{ value: 'creator_only', label: '仅创建者' }\n渠道接入\n\"保存草稿\""

    def missing(self, text):
        return check_docs.ui_name_findings(text, self.CORPUS)

    def test_labels_that_exist_pass_and_renamed_ones_are_reported(self):
        self.assertEqual(self.missing("在“谁可以私聊”里选“仅创建者”，卡片上是“保存草稿”。"), [])
        self.assertEqual(self.missing("点击「渠道接入」里的「保存草稿」。"), [])
        self.assertEqual(self.missing("勾选“继承主群知识”。"), [(1, "继承主群知识")])
        self.assertEqual(self.missing("打开「不存在的按钮」。"), [(1, "不存在的按钮")])

    def test_examples_concepts_and_section_references_are_exempt(self):
        text = "\n".join(
            [
                "## 最短配置顺序",
                "",
                "按“最短配置顺序”操作；上传完成不等于“待审核草稿”。",
                "| 目标 | 入口／自然语言示例 | 结果 |",
                "|---|---|---|",
                "| 查知识 | “列出本区待处理问题” | 只操作当前范围 |",
                "问“根据知识库，如何安装？”再继续。",
            ]
        )
        self.assertEqual(self.missing(text), [])

    def test_menu_paths_are_checked_segment_by_segment(self):
        self.assertEqual(self.missing("进入“渠道接入 → 不存在的页面”。"), [(1, "不存在的页面")])

    def test_repository_passes(self):
        findings = check_docs.Findings()
        check_docs.check_ui_names(check_docs.doc_files(), findings)
        self.assertEqual(findings.items, [])


class EnvNames(unittest.TestCase):
    def test_only_a_bare_name_in_backticks_counts(self):
        line = "设置 `AUTO_MIGRATE`；路径是 `graphify-out/GRAPH_REPORT.md`，写法 `SKIP_HOOKS=1` 不算。"
        self.assertEqual(check_docs.env_names_in(line), {"AUTO_MIGRATE"})

    def test_repository_passes(self):
        findings = check_docs.Findings()
        check_docs.check_env_names(check_docs.doc_files(), findings)
        self.assertEqual(findings.items, [])


class CiNames(unittest.TestCase):
    DOC = "\n".join(
        [
            "## 4. PR 与 CI",
            "",
            "- 检查项：",
            "  - **Docs check**：每个 PR",
            "  - **golangci-lint (.)**、**NoSuch check**：改名了",
            "- **必需检查失败**：怎么办",
            "",
            "## 5. 合并",
            "  - **Also outside**",
        ]
    )
    WORKFLOWS = [
        "# comment header\nname: Docs check\njobs:\n  docs:\n    name: Docs check\n",
        "name: Lint\njobs:\n  golangci:\n    name: golangci-lint (${{ matrix.module }})\n",
    ]

    def test_workflow_names_jobs_and_matrix_values_match(self):
        self.assertEqual(check_docs.ci_name_findings(self.DOC, check_docs.workflow_check_names(self.WORKFLOWS)), [(5, "NoSuch check")])

    def test_repository_passes(self):
        findings = check_docs.Findings()
        check_docs.check_ci_names(findings)
        self.assertEqual(findings.items, [])


class Secrets(unittest.TestCase):
    def test_credentials_and_topology_patterns_are_reported_in_octo_docs(self):
        with tempfile.TemporaryDirectory() as directory:
            octo_page, upstream_page = Path(directory) / "a.md", Path(directory) / "b.md"
            octo_page.write_text(
                "- 示例 `http://10.0.0.12:8080`\n"
                "- token: abcdefghijklmnop\n"
                "- 主机 desktop-l9fnllu 与路径 /srv/octo-staging/ 以及 octo-isolated-20261027\n",
                encoding="utf-8",
            )
            upstream_page.write_text("- 示例 `http://10.0.0.12:8080`\n- token: abcdefghijklmnop\n", encoding="utf-8")
            findings = check_docs.Findings()
            check_docs.check_secrets([octo_page], findings)
            check_docs.check_secrets([upstream_page], findings, check_docs.CREDENTIAL_PATTERNS)
            self.assertEqual(
                sorted((location, line) for _, location, line, _ in findings.items),
                [(str(octo_page), 1), (str(octo_page), 2), (str(octo_page), 3), (str(upstream_page), 2)],
            )

    def test_versions_include_lockfiles_and_pass(self):
        findings = check_docs.Findings()
        check_docs.check_versions(findings)
        self.assertIn("frontend/package-lock.json", check_docs.VERSION_SOURCES)
        self.assertNotIn("website-docs/package-lock.json", check_docs.VERSION_SOURCES)
        self.assertEqual(findings.items, [])

    def test_other_markdown_leaves_out_fixtures_and_frozen_history(self):
        octo_docs = [check_docs.ROOT / "README.md"]
        tracked = ["README.md", "cli/README.md", "docreader/testdata/test.md", "docs/history/OCTO-PLAN.md", "docs/history/README.md"]
        self.assertEqual(
            [path.relative_to(check_docs.ROOT).as_posix() for path in check_docs.other_markdown(tracked, octo_docs)],
            ["cli/README.md", "docs/history/README.md"],
        )


class TrackedPaths(unittest.TestCase):
    def test_reads_the_index_of_a_repository(self):
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            env = dict(os.environ, GIT_CONFIG_GLOBAL=str(root / "no-global-config"))
            env.pop("GIT_CONFIG_SYSTEM", None)

            def git(*args):
                return subprocess.run(
                    ["git", "-C", str(root), *args], capture_output=True, env=env, check=True
                )

            git("init", "-q")
            (root / ".gitignore").write_text("ignored.txt\n", encoding="utf-8")
            for name in ("ignored.txt", "kept.txt"):
                (root / name).write_text("", encoding="utf-8")
            git("add", "-f", "ignored.txt")
            git("add", "kept.txt")
            original_root, check_docs.ROOT = check_docs.ROOT, root
            try:
                self.assertEqual(check_docs.tracked_paths(), ["ignored.txt", "kept.txt"])
                self.assertEqual(
                    check_docs.tracked_paths("-i", "-c", "--exclude-per-directory=.gitignore"),
                    ["ignored.txt"],
                )
            finally:
                check_docs.ROOT = original_root


class Changelog(unittest.TestCase):
    text = """# Changelog

## [未发布]

### 修复

- **扫描 PDF**　首次读取更快。

## [1.10.0] - 2026-12-12

### 修复

- **扫描 PDF**　释放资源。

## [1.9.0] - 2026-12-01
"""

    def check(self, text):
        return check_docs.octo_changelog.validate(text, "1.10.0")

    def test_release_order_and_markdown_examples(self):
        self.assertEqual(self.check(self.text), [])
        self.assertEqual(self.check(self.text + "\n~~~md\n### 修复（第一批）\n~~~\n"), [])
        for before, after in (
            ("## [未发布]", ""), ("## [未发布]", "## [未发布]\n## [未发布]"),
            ("1.10.0", "1.11.0"), ("1.9.0", "1.10.0"), ("1.9.0", "1.12.0"),
            ("2026-12-12", "2026-02-30"), ("2026-12-01", "2026-12-13"),
        ):
            with self.subTest(after=after):
                self.assertTrue(self.check(self.text.replace(before, after)))

    def test_batches_and_duplicate_groups_are_rejected(self):
        for extra in (
            "### 修复", "### 修复（第四十一批）", "#### 第四批", "### 新增",
            "- **第45批**　扫描加速。", "- **扫描 pdf**　已改进。", "- 未归类。",
        ):
            with self.subTest(extra=extra):
                self.assertTrue(self.check(self.text.replace("## [1.10.0]", extra + "\n## [1.10.0]")))

    def test_add_preserves_history_and_merges_by_topic(self):
        add = check_docs.octo_changelog.add_topic
        for ending in ("\n", "\r\n"):
            original = self.text.replace("\n", ending)
            changed = add(original, "1.10.0", "新增", "助手", "按会话恢复。", 42)
            changed = add(changed, "1.10.0", "改进", "解析器", "优化预览。")
            changed = add(changed, "1.10.0", "修复", "引用", "定位正确。")
            self.assertEqual(self.check(changed), [])
            self.assertEqual(changed.split("## [1.10.0]")[1], original.split("## [1.10.0]")[1])
            self.assertIn("/pull/42)", changed)
            self.assertIn("### 改进" + ending + ending + "- **解析器**", changed)
            self.assertEqual(add(changed, "1.10.0", "新增", "助手", "按会话恢复。", 42), changed)
            with self.assertRaises(ValueError):
                add(changed, "1.10.0", "新增", "助手", "另一条。")
            with self.assertRaises(ValueError):
                add(changed, "1.10.0", "改进", "入口", "换行\n### 修复")

    def test_pending_topics_unique_across_categories_without_rewriting_history(self):
        repeated = "### 新增\n\n- **扫描 pdf**　另一个变化。\n\n### 修复"
        self.assertTrue(self.check(self.text.replace("### 修复", repeated, 1)))
        pending, history = self.text.split("## [1.10.0]")
        self.assertEqual(self.check(pending + "## [1.10.0]" + history.replace("### 修复", repeated)), [])

    def test_history_survives_pending_edits_and_next_release(self):
        changes = check_docs.octo_changelog.published_changes
        pending = self.text.replace("首次读取更快。", "更新待发布说明。")
        released = pending.replace("## [未发布]", "## [未发布]\n\n## [1.11.0] - 2026-12-13")
        for current in (pending, released, released.replace("\n", "\r\n")):
            self.assertEqual(changes(self.text, current), [])
            for error in (current.replace("释放资源。", "移植新功能。"), current.replace("2026-12-12", "2026-12-11"),
                          current.replace("## [1.9.0]", "## [1.9.1]"), current.split("## [1.9.0]")[0]):
                self.assertTrue(changes(self.text, error))

    def test_local_history_base_and_missing_explicit_ref(self):
        with tempfile.TemporaryDirectory() as tmp, patch.object(check_docs, "ROOT", Path(tmp)):
            env = {k: v for k, v in os.environ.items() if not k.startswith("GIT_")}
            env.update(GIT_CONFIG_NOSYSTEM="1", GIT_CONFIG_GLOBAL=os.devnull, GIT_ALLOW_PROTOCOL="file")
            with patch.dict(os.environ, env, clear=True):
                def git(*args):
                    subprocess.run(["git", *args], cwd=tmp, check=True, capture_output=True)
                git("init", "-q", "-b", "main")
                (Path(tmp) / "CHANGELOG.md").write_bytes(self.text.encode())
                git("add", "CHANGELOG.md")
                git("-c", "user.name=tests", "-c", "user.email=tests@example.org", "commit", "-qm", "base")
                self.assertIsNone(check_docs.changelog_base())
                self.assertEqual(check_docs.changelog_base("main"), self.text)
                git("update-ref", "refs/remotes/origin/main", "HEAD")
                with patch.dict(os.environ, GITHUB_EVENT_NAME=""):
                    self.assertEqual(check_docs.changelog_base(), self.text)
                for bad in ("missing", "--help"):
                    with self.assertRaises(subprocess.CalledProcessError):
                        check_docs.changelog_base(bad)

    def test_cli_writes_only_when_requested(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            path = root / "CHANGELOG.md"
            path.write_bytes(self.text.encode())
            (root / "VERSION").write_text("1.10.0\n", encoding="utf-8")
            args = ["octo_changelog.py", "新增", "对话", "可按目录检索。"]
            with patch.object(check_docs.octo_changelog, "ROOT", root), patch("sys.argv", args):
                with contextlib.redirect_stdout(io.StringIO()) as buf:
                    check_docs.octo_changelog.main()
                self.assertIn("+### 新增", buf.getvalue())
                self.assertEqual(path.read_bytes().decode(), self.text)
                args.append("--write")
                check_docs.octo_changelog.main()
                self.assertIn("**对话**", path.read_text(encoding="utf-8"))


class ChangelogMerge(unittest.TestCase):
    notes = check_docs.octo_changelog
    version = "1.10.0"
    base = Changelog.text.replace("## [未发布]\n", "## [未发布]\n\n仅记录本次变化。\n")

    def add(self, text, category, topic, message="说明。"):
        return self.notes.add_topic(text, self.version, category, topic, message)

    def test_parallel_insertions_keep_each_order_and_deduplicate(self):
        for newline in ("\n", "\r\n"):
            with self.subTest(newline=newline):
                base = self.base.replace("\n", newline)
                shared = self.add(base, "新增", "对话")
                left = self.add(self.add(shared, "修复", "甲"), "修复", "乙")
                right = self.add(self.add(shared, "改进", "预览"), "修复", "丙")
                expected = self.add(self.add(right, "修复", "甲"), "修复", "乙")
                for a, b in ((left, right), (right, left)):
                    self.assertEqual(self.notes.merge_unreleased(base, a, b, self.version), expected)
                self.assertEqual(self.notes.merge_unreleased(base, shared, shared, self.version), shared)

    def test_parallel_pr_order_is_stable_when_an_earlier_merge_contains_two_topics(self):
        a, b, c = (self.add(self.base, "改进", key) for key in ("A", "B", "C"))

        def merge(x, y):
            return self.notes.merge_unreleased(self.base, x, y, self.version)

        expected = self.add(self.add(a, "改进", "B"), "改进", "C")
        for x, y, z in ((a, b, c), (a, c, b), (c, b, a)):
            self.assertEqual(merge(merge(x, y), z), expected)

    def test_empty_pending_block_and_insertion_before_old_entries(self):
        empty = self.base.replace("### 修复\n\n- **扫描 PDF**　首次读取更快。\n\n", "", 1)
        one = self.add(empty, "修复", "加载")
        two = self.add(empty, "新增", "目录")
        self.assertEqual(self.notes.merge_unreleased(empty, one, two, self.version), self.add(two, "修复", "加载"))
        left = self.base.replace("- **扫描 PDF**", "- **目录**　按层级展开。\n- **扫描 PDF**", 1)
        right = self.add(self.base, "修复", "附件")
        self.assertEqual(self.notes.merge_unreleased(self.base, left, right, self.version), self.add(left, "修复", "附件"))

    def test_reject_edits_removals_reordering_and_non_items(self):
        first = "- **扫描 PDF**　首次读取更快。"
        second = "- **目录**　说明。"
        base = self.add(self.base, "修复", "目录")
        left = self.add(base, "新增", "接口")
        right = self.add(base, "修复", "引用")
        for bad in (
            base, right.replace(first, ""), right.replace("首次读取更快。", "改写。"),
            right.replace(first + "\n" + second, second + "\n" + first),
            right.replace("仅记录本次变化。", "替换说明。"),
            right.replace("# Changelog", "# Changelog\n新的导航"),
            right.replace("释放资源。", "改写已发布。"),
            right.replace("### 修复", "### 修复\n\n备注", 1),
            right.replace(second, second + "\n  续行"),
            right.replace(second, second + "\n<<<<<<< HEAD"),
            right.replace(second, second + "\n" + second),
            right.replace(second, second + "\n\n### 其他"),
            right.replace(first, first + " "),
            right.replace(second, second + "\r"),
            self.add(right, "新增", "接 口", "不同说明。"),
            self.add(right, "改进", "接口"),
        ):
            with self.subTest(bad=bad):
                with self.assertRaises(ValueError):
                    self.notes.merge_unreleased(base, left, bad, self.version)
        a = self.add(left, "新增", "文档")
        b = self.add(self.add(base, "新增", "文档"), "新增", "接口")
        with self.assertRaisesRegex(ValueError, "顺序"):
            self.notes.merge_unreleased(base, a, b, self.version)

    @contextlib.contextmanager
    def conflict(self, ours, theirs, crlf=False):
        env = {k: v for k, v in os.environ.items() if not k.startswith("GIT_")}
        env.update(GIT_CONFIG_GLOBAL=os.devnull, GIT_CONFIG_NOSYSTEM="1")
        with tempfile.TemporaryDirectory() as tmp, patch.dict(os.environ, env, clear=True):
            root = Path(tmp)
            path = root / "CHANGELOG.md"

            def git(*args, status=0):
                result = subprocess.run(
                    ["git", "-c", "user.name=Octo", "-c", "user.email=test@example.org",
                     "-c", "core.autocrlf=" + str(crlf).lower(), *args], cwd=root, capture_output=True,
                )
                self.assertEqual(result.returncode, status, result.stderr)
                return result.stdout

            def commit(content):
                path.write_bytes(content.encode())
                git("add", "CHANGELOG.md", "VERSION")
                git("commit", "-qm", "test")

            git("init", "-q", "-b", "main")
            (root / "VERSION").write_text(self.version, encoding="utf-8")
            commit(self.base)
            git("switch", "-qc", "topic")
            commit(theirs)
            git("switch", "-q", "main")
            commit(ours)
            git("-c", "merge.conflictstyle=diff3", "merge", "topic", status=1)
            self.assertIn(b"<<<<<<< HEAD", path.read_bytes())
            with patch.object(self.notes, "ROOT", root), patch.dict(
                    os.environ, GIT_CONFIG_COUNT="1", GIT_CONFIG_KEY_0="core.autocrlf",
                    GIT_CONFIG_VALUE_0=str(crlf).lower()):
                yield path, git

    def command(self, *args, fails=False):
        with patch("sys.argv", ["octo_changelog.py", "resolve", *args]), \
                contextlib.redirect_stdout(io.StringIO()) as out, contextlib.redirect_stderr(io.StringIO()) as err:
            if fails:
                with self.assertRaises(SystemExit) as exited:
                    self.notes.main()
                self.assertEqual(exited.exception.code, 2)
                return err.getvalue()
            self.notes.main()
            return out.getvalue()

    def test_real_git_conflict_preview_and_atomic_write_leave_index_unmerged(self):
        ours = self.add(self.base, "修复", "甲")
        theirs = self.add(self.base, "修复", "乙")
        expected = self.add(theirs, "修复", "甲")
        for left, right, crlf in ((ours, theirs, False), (theirs, ours, True)):
            with self.subTest(crlf=crlf), self.conflict(left, right, crlf) as (path, git):
                old = path.read_bytes()
                stages = git("ls-files", "--unmerged")
                self.command("--w", fails=True)
                self.command("--pr", "42", "--write", fails=True)
                self.assertTrue(self.notes.validate(old.decode(), self.version))
                self.assertIn("-<<<<<<< HEAD", self.command())
                self.assertEqual(path.read_bytes(), old)
                with patch.object(os, "replace", wraps=os.replace) as replace:
                    self.command("--write")
                self.assertEqual(replace.call_count, 1)
                self.assertEqual(path.read_bytes().decode(), expected.replace("\n", "\r\n" if crlf else "\n"))
                self.assertEqual(git("ls-files", "--unmerged"), stages)
                self.assertFalse(list(path.parent.glob(".CHANGELOG.*")))
                git("restore", "--source=AUTO_MERGE", "--worktree", "--", "CHANGELOG.md")
                self.assertEqual(path.read_bytes(), old)
                self.assertEqual(git("ls-files", "--unmerged"), stages)

    def test_refuse_manual_edits_changed_state_and_failed_replacement(self):
        ours = self.add(self.base, "修复", "甲")
        theirs = self.add(self.base, "修复", "乙")
        with self.conflict(ours, theirs) as (path, git):
            original = path.read_bytes()
            with patch.object(os, "replace", side_effect=OSError("file busy")):
                self.assertIn("file busy", self.command("--write", fails=True))
            self.assertEqual(path.read_bytes(), original)
            self.assertFalse(list(path.parent.glob(".CHANGELOG.*")))
            changed = original.replace(b"HEAD", b"manual")
            path.write_bytes(changed)
            self.assertIn("手工", self.command("--write", fails=True))
            self.assertEqual(path.read_bytes(), changed)
            path.write_bytes(original)
            state = self.notes._conflict_state()
            with patch.object(self.notes, "_conflict_state", side_effect=[state, ((), "changed")]):
                self.assertIn("变化", self.command("--write", fails=True))
            self.assertEqual(path.read_bytes(), original)

            def changed_on_recheck():
                yield state
                path.write_bytes(changed)
                yield state

            with patch.object(self.notes, "_conflict_state", side_effect=changed_on_recheck()):
                self.assertIn("已经变化", self.command("--write", fails=True))
            self.assertEqual(path.read_bytes(), changed)
            path.write_bytes(original)
            git("update-ref", "-d", "AUTO_MERGE")
            self.assertIn("AUTO_MERGE", self.command("--write", fails=True))
            self.assertEqual(path.read_bytes(), original)
            git("add", "CHANGELOG.md")
            self.assertIn("三方冲突", self.command("--write", fails=True))
            self.assertEqual(path.read_bytes(), original)

    def test_real_conflicting_wording_is_never_overwritten(self):
        ours = self.add(self.base, "修复", "目录", "显示完整路径。")
        theirs = self.add(self.base, "修复", "目录", "显示文件数。")
        with self.conflict(ours, theirs) as (path, _):
            conflict = path.read_bytes()
            self.assertIn("内容不同", self.command("--write", fails=True))
            self.assertEqual(path.read_bytes(), conflict)


if __name__ == "__main__":
    sys.stdout.reconfigure(encoding="utf-8")
    unittest.main()
