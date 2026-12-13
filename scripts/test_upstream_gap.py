#!/usr/bin/env python3
"""Offline checks of upstream_gap.py against a disposable Git repository."""

import json
import os
from pathlib import Path
import subprocess
import sys
import tempfile
import unittest


SCRIPT = Path(__file__).with_name("upstream_gap.py").resolve()


class UpstreamComparison(unittest.TestCase):
    @classmethod
    def run_in_repo(cls, *command, check=True):
        return subprocess.run(
            command,
            cwd=cls.repo,
            env=cls.env,
            encoding="utf-8",
            capture_output=True,
            check=check,
        )

    @classmethod
    def git(cls, *args):
        return cls.run_in_repo("git", *args).stdout.strip()

    @classmethod
    def commit(cls, message, *paths):
        for path in paths:
            dest = cls.repo / path
            dest.parent.mkdir(parents=True, exist_ok=True)
            dest.write_text(message + "\n", encoding="utf-8")
        cls.git("add", "--all")
        cls.git("commit", "--quiet", "--allow-empty", "--allow-empty-message", "-m", message)
        return cls.git("rev-parse", "HEAD")

    @classmethod
    def report(cls, *args):
        return cls.run_in_repo(
            sys.executable, str(SCRIPT), "--base", cls.base,
            "--through", cls.upstream, "--local", cls.local, *args,
        ).stdout

    @classmethod
    def setUpClass(cls):
        tmp = tempfile.TemporaryDirectory()
        cls.addClassCleanup(tmp.cleanup)
        cls.repo = Path(tmp.name)
        # Git hooks can export the caller's work tree or index. The fixture
        # must never stage or commit anything in the checkout under test.
        cls.env = {k: v for k, v in os.environ.items() if not k.startswith("GIT_")}
        cls.env.update(
            GIT_CONFIG_NOSYSTEM="1",
            GIT_CONFIG_GLOBAL=os.devnull,
            GIT_AUTHOR_NAME="Fixture",
            GIT_AUTHOR_EMAIL="fixture@example.org",
            GIT_COMMITTER_NAME="Fixture",
            GIT_COMMITTER_EMAIL="fixture@example.org",
            PYTHONUTF8="1",
        )
        cls.git("init", "--quiet")
        cls.base = cls.commit("fork", "base.go", "ui/page.vue")
        cls.shared = cls.commit("", "already.go")
        cls.first = cls.commit("format", "same1.go")
        cls.second = cls.commit("format", "same2.go")
        cls.unique = cls.commit("direct", "unique.go")
        cls.one = cls.commit("implement index cleanup (#11)", "folder/索引 cleanup.go")
        cls.two = cls.commit("implement gallery sort (#12)", "gallery.ts")
        cls.partial = cls.commit("configure defaults (#13)", "handler.go", "ui/defaults.vue")
        cls.test_only = cls.commit("update behavior (#14)", "ui/page.vue", "ui/page.test.ts")
        cls.mixed = cls.commit("multi-file edit", "base.go", "ui/page.vue", "backend/watch.go")
        cls.noise = cls.commit("unrelated reference (#15)", "new.go")
        cls.docs = cls.commit("docs only", "docs/feature.md")
        cls.empty = cls.commit("empty")
        cls.removed = cls.commit("temporary source", "old.py")
        cls.git("rm", "old.py")
        cls.upstream = cls.commit("retire old source")
        cls.git("checkout", "--quiet", "-b", "fork", cls.shared)
        cls.commit("format", "same1.go")
        cls.commit("direct", "unique.go")
        cls.commit(f"one part only\n\n{cls.mixed}", "backend/watch.go")
        cls.commit("multi-file edit", "base.go")  # same final bytes in an uncited commit
        cls.copied = cls.commit("fix unrelated wiki\n\n* unrelated (#11)\n* another (#12)", "wiki.go")
        cls.adapted = cls.commit(f"rewrite\n\n(cherry picked from commit {cls.partial})", "handler.go")
        cls.borrowed = cls.commit(f"tests\n\nPort Tencent/WeKnora@{cls.test_only[:10]}", "ui/page.test.ts")
        cls.commit(f"test fixture only\n\n{cls.removed}", "old_test.py")
        cls.local = cls.commit(f"other/project#15 other/repo@{cls.noise} 123abc deadbeef", "unrelated.py")
        # HEAD has additional valid evidence deliberately outside --local.
        cls.commit(f"later\n\n{cls.one}", "folder/索引 cleanup.go")
        cls.normal = json.loads(cls.report("--json"))
        cls.audit = json.loads(cls.report("--audit", "--json"))
        cls.by_sha = {row["sha"]: row for row in cls.audit["commits"]}

    def test_commits_and_counts_are_pinned(self):
        self.assertEqual(self.normal["base"], self.base)
        self.assertEqual(self.normal["local_tip"], self.local)
        self.assertEqual(self.normal["upstream_tip"], self.upstream)
        self.assertEqual(self.by_sha[self.shared]["match"], "same_commit")
        self.assertEqual(self.by_sha[self.shared]["subject"], "")
        self.assertEqual(self.by_sha[self.unique]["match"], "unique_subject")
        self.assertEqual(self.by_sha[self.docs]["scope"], "documentation")
        self.assertEqual(self.by_sha[self.empty]["scope"], "empty")
        counts = self.normal["counts"]
        self.assertEqual(counts["examined"], len(self.normal["commits"]))
        self.assertEqual(counts["examined"], sum(counts["by_match"].values()))
        self.assertEqual(counts["review"], counts["review_docs"] + counts["review_code"] + counts["review_empty"])
        self.assertEqual(counts["review_docs"], 1)
        self.assertEqual(counts["review_empty"], 1)

    def test_copied_pr_list_is_not_port_evidence(self):
        for sha in (self.one, self.two):
            entry = next(row for row in self.normal["commits"] if row["sha"] == sha)
            self.assertEqual(entry["match"], "pr_only")
            self.assertEqual(entry["local_shas"], [self.copied])
            self.assertEqual(entry["review_reasons"], ["pr_only"])
        self.assertEqual(self.by_sha[self.one]["paths"], ["folder/索引 cleanup.go"])
        self.assertEqual(self.by_sha[self.one]["missing_added_sources"], ["folder/索引 cleanup.go"])
        self.assertIn("no_source_overlap", self.by_sha[self.one]["review_reasons"])
        self.assertEqual(self.by_sha[self.noise]["match"], "missing")
        listing = self.report("--list")
        for sha in (self.one, self.two, self.noise):
            self.assertIn(sha[:9], listing)
        self.assertIn(self.copied[:10], listing)
        for sha in (self.partial, self.docs, self.empty):
            self.assertNotIn(sha[:9], listing)

    def test_partial_ports_are_review_candidates_not_false_certainties(self):
        partial = self.by_sha[self.partial]
        self.assertEqual(partial["match"], "source_sha")
        self.assertEqual(partial["local_shas"], [self.adapted])
        self.assertEqual(partial["source_overlap"], ["handler.go"])
        self.assertEqual(partial["missing_added_sources"], ["ui/defaults.vue"])
        self.assertEqual(partial["review_reasons"], ["missing_added_source"])
        test_only = self.by_sha[self.test_only]
        self.assertEqual(test_only["local_shas"], [self.borrowed])
        self.assertEqual(test_only["review_reasons"], ["no_source_overlap"])
        self.assertEqual(self.by_sha[self.removed]["review_reasons"], [])
        self.assertEqual(self.audit["counts"]["review_code"], self.normal["counts"]["review_code"] + 2)

    def test_strict_paths_highlights_existing_untouched_code_except_identical_files(self):
        report = json.loads(self.report("--strict-paths", "--json"))
        self.assertTrue(report["audit"])
        self.assertTrue(report["strict_paths"])
        self.assertEqual(self.by_sha[self.mixed]["review_reasons"], [])
        entry = next(row for row in report["commits"] if row["sha"] == self.mixed)
        self.assertEqual(entry["review_reasons"], ["partial_source_overlap"])
        self.assertEqual(entry["uncovered_sources"], ["ui/page.vue"])

    def test_since_does_not_make_a_duplicate_title_unique(self):
        narrowed = json.loads(self.report("--since", self.first, "--json"))
        rows = {row["sha"]: row for row in narrowed["commits"]}
        self.assertNotIn(self.first, rows)
        self.assertEqual(rows[self.second]["match"], "ambiguous_subject")
        self.assertEqual(rows[self.second]["review_reasons"], ["ambiguous_subject"])
        self.assertEqual(narrowed["since"], self.first)

    def test_empty_range_reports_zero_without_reading_newer_head_evidence(self):
        report = json.loads(self.report("--audit", "--since", self.upstream, "--json"))
        self.assertEqual(report["commits"], [])
        self.assertEqual(report["counts"]["review"], 0)
        self.assertTrue(all(count == 0 for count in report["counts"]["by_match"].values()))

    def test_invalid_revisions_do_not_look_like_zero_candidates(self):
        for ref in ("unknown-branch", self.local):
            result = self.run_in_repo(
                sys.executable, str(SCRIPT), "--base", self.base, "--through", self.upstream,
                "--local", self.local, "--since", ref, "--json", check=False,
            )
            self.assertNotEqual(result.returncode, 0)
            self.assertEqual(result.stdout, "")


if __name__ == "__main__":
    unittest.main()
