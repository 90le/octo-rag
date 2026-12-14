#!/usr/bin/env python3
"""Independent Git histories for the offline migration planner."""
import contextlib
import io
import json
import os
from pathlib import Path
import subprocess
import sys
import tempfile
import unittest
from unittest.mock import patch

sys.path.insert(0, str(Path(__file__).resolve().parent))
import octo_port as port  # noqa: E402


class Decisions(unittest.TestCase):
    def test_changed_or_busy_ledger_is_not_overwritten(self):
        with tempfile.TemporaryDirectory() as folder:
            path = Path(folder) / "ledger.json"
            path.write_bytes(b"concurrent change")
            with self.assertRaises(ValueError):
                port.save_ledger(path, {}, {}, b"stale")
            self.assertEqual(path.read_bytes(), b"concurrent change")
            lock = Path(folder) / "ledger.json.lock"
            lock.write_bytes(b"writer")
            with self.assertRaises(FileExistsError):
                port.save_ledger(path, {}, {}, b"concurrent change")
            self.assertEqual(lock.read_bytes(), b"writer")

    def test_invalid_reference_and_conflicting_import(self):
        entry = {"sha": "f" * 40, "status": "review"}
        for key, value in (("sha", "123abcd"), ("depends_on", ["ab"]), ("depends_on", ["f" * 40]),
                           ("octo_prs", [True]), ("upstream_pr", 0), ("status", "success")):
            with self.subTest(key=key), self.assertRaises(ValueError):
                port.parse_records([{**entry, key: value}])
        with self.assertRaises(ValueError):
            port.parse_records([entry, {**entry, "status": "ported"}])
        with self.assertRaises(ValueError):
            json.loads('{"status":"planned","status":"ported"}', object_pairs_hook=port.unique)

    def test_semantic_candidates_preserve_complements_and_compatibility(self):
        self.assertEqual([], port.duplicates(["examples/wiki/WikiBrowser.vue", "unrelated/search.go"]))
        for path, expected in (
            ("frontend/src/views/knowledge/wiki/WikiBrowser.vue", "overlap"),
            ("frontend/src/views/knowledge/wiki/WikiDocumentRecovery.vue", "complementary"),
            ("cli/cmd/search/kb.go", "multi-entry"),
            (r"cli\cmd\root.go", "compatibility"),
        ):
            with self.subTest(expected=expected):
                hint, = port.duplicates([path])
                self.assertEqual(expected, hint["relation"])
                self.assertGreaterEqual(len(hint["compare"]), 2)
                self.assertTrue(hint["check"])
                self.assertNotIn("delete", hint)

    def test_conflicts_cycles_and_unresolved_prerequisites_are_not_executable(self):
        def row(key, module, deps=(), preview="clean"):
            return dict(sha=key, modules=[module], module_dependencies=[], depends_on=deps,
                        preview={"status": preview}, status="planned", unknown=[])
        rows = [row("a", "api", ["b"]), row("b", "storage", ["a"]), row("c", "im", ["missing"]),
                row("d", "frontend", preview="conflict"), row("e", "docs", preview="unknown")]
        self.assertEqual(port.schedule(rows), [])
        self.assertEqual(rows[2]["blocked_by"], ["missing"])
        parallel = [row("api", "api"), row("cli", "cli"), row("ui", "ui", ["api"]),
                    row("next", "api")]
        self.assertEqual(port.schedule(parallel), [["api", "cli"], ["ui", "next"]])

    def test_mixed_exclusion_and_unverified_equivalence_require_review(self):
        groups = {"src": {"status": "core", "module": "knowledge"},
                  "old": {"status": "retired", "module": "desktop"}}
        for state, evidence in (("excluded", "reviewed"), ("equivalent", ""), ("ported", "ok")):
            with self.subTest(state=state):
                row = dict(subject="test", paths=list(groups), match="pr_only", review_reasons=[])
                result = port.classify(row, groups, {"status": "clean"},
                                       dict(status=state, evidence=evidence, recheck="on change",
                                            reason="test", octo_prs=[]))
                self.assertEqual("review", result["status"])
                self.assertTrue(result["review_reasons"])


class OfflinePlan(unittest.TestCase):
    @classmethod
    def git(cls, *args):
        return subprocess.run(["git", *args], cwd=cls.repo, env=cls.env, text=True,
                              capture_output=True, check=True).stdout.strip()

    @classmethod
    def commit(cls, subject, *paths):
        for name in paths:
            path = cls.repo / name
            path.parent.mkdir(parents=True, exist_ok=True)
            path.write_text(subject + "\n", encoding="utf-8")
        cls.git("add", "--all")
        cls.git("commit", "-qm", subject)
        return cls.git("rev-parse", "HEAD")

    @classmethod
    def setUpClass(cls):
        tmp = tempfile.TemporaryDirectory()
        cls.addClassCleanup(tmp.cleanup)
        cls.repo = Path(tmp.name) / "test"
        cls.repo.mkdir()
        cls.env = {k: v for k, v in os.environ.items() if not k.startswith("GIT_")}
        cls.env.update(GIT_CONFIG_NOSYSTEM="1", GIT_CONFIG_GLOBAL=os.devnull,
                       GIT_AUTHOR_NAME="Test", GIT_COMMITTER_NAME="Test",
                       GIT_AUTHOR_EMAIL="test@example.org", GIT_COMMITTER_EMAIL="test@example.org")
        cls.git("init", "--quiet", "--template=")
        cls.base = cls.commit("fork", "internal/types/a.go")
        cls.first = cls.commit("types (#1)", "internal/types/b.go")
        cls.second = cls.commit("cli (#1)", "cli/cmd/search/kb.go")
        cls.third = cls.commit("schema (#2)", "migrations/sqlite/000089_sample.sql")
        cls.retired = cls.commit("client", "miniprogram/new.ts")
        cls.mixed = cls.commit("mixed", "cmd/desktop/root.go", "website-docs/embed.go")
        cls.git("checkout", "-qb", "feature")
        cls.unknown = cls.commit("new", "unknown-surprise/root.file")
        cls.conflict = cls.commit("conflict", "internal/types/a.go")
        cls.git("checkout", "-qb", "upstream", cls.mixed)
        cls.git("merge", "--no-ff", "feature", "-qm", "Merge pull request #3 from demo/feature")
        cls.tip = cls.git("rev-parse", "HEAD")
        cls.git("checkout", "-qb", "local", cls.base)
        cls.git("checkout", "-qb", "topic")
        cls.commit("different local", "internal/types/a.go")
        cls.git("checkout", "-q", "local")
        cls.git("merge", "--no-ff", "topic", "-qm", "Merge pull request #52 from demo/local")
        cls.local = cls.git("rev-parse", "HEAD")
        cls.window = dict(base=cls.base, since=cls.base, through=cls.tip, local=cls.local)

    def setUp(self):
        # Existing Git probes share one throwaway repository, never a checkout of the product.
        for ctx in (patch.object(port.touch, "ROOT", self.repo),
                    patch.object(port.gap, "git", port.touch.git)):
            ctx.start()
            self.addCleanup(ctx.stop)

    def test_fixed_window_conflict_split_hotspots_and_parallel_batches(self):
        before = self.git("status", "--porcelain")
        plan = port.plan(self.window, {}, {})
        rows = {r["sha"]: r for r in plan["commits"]}
        self.assertEqual(rows[self.retired]["status"], "excluded")
        self.assertEqual(rows[self.mixed]["keep"], ["website-docs/embed.go"])
        self.assertEqual(rows[self.mixed]["retired"], ["cmd/desktop/root.go"])
        self.assertEqual(rows[self.mixed]["status"], "review")
        self.assertEqual(rows[self.unknown]["status"], "review")
        self.assertEqual(rows[self.second]["candidates"][0]["relation"], "multi-entry")
        self.assertEqual(plan["counts"]["commits"], 7)
        self.assertEqual(plan["counts"]["upstream_prs"], 3)
        self.assertEqual(rows[self.unknown]["upstream_pr"], 3)
        self.assertEqual(rows[self.conflict]["upstream_pr"], 3)
        self.assertEqual(plan["counts"]["remaining"], 6)
        self.assertEqual(plan["conflicts"], {"internal/types/a.go": 1})
        self.assertIn(self.conflict, plan["blocked"])
        self.assertIn(self.first, plan["batches"][0])
        self.assertIn(self.third, plan["batches"][1])
        self.assertEqual(self.git("status", "--porcelain"), before)
        self.assertEqual(self.git("rev-parse", "HEAD"), self.local)
        self.assertEqual(port.merged_prs(self.base, self.local)[self.git("rev-parse", "topic")], 52)

    def test_independent_check_of_parallel_port_claims(self):
        # The coordinator assigns disjoint paths. A conflict stays unassigned.
        before = self.git("status", "--porcelain")
        plan = port.plan(self.window, {}, {})
        rows = {row["sha"]: row for row in plan["commits"]}
        self.assertTrue({self.first, self.second} <= set(plan["batches"][0]))
        self.assertTrue(set(rows[self.first]["keep"]).isdisjoint(rows[self.second]["keep"]))
        self.assertIn(self.conflict, plan["blocked"])
        # Recompute against the pinned history instead of trusting a handoff
        # which cites an upstream PR as a merged local PR.
        claim = dict(sha=self.conflict, status="adapted", feature="types", octo_prs=[3],
                     reason="ported", evidence="handoff", recheck="source changes")
        report = port.plan(dict(self.window), port.parse_records([claim]), {})
        checked = next(row for row in report["commits"] if row["sha"] == self.conflict)
        self.assertEqual(checked["status"], "review")
        self.assertTrue(any("PR" in reason for reason in checked["review_reasons"]))
        self.assertIn(self.conflict, report["blocked"])
        self.assertEqual(report["counts"]["remaining"], plan["counts"]["remaining"])
        self.assertEqual(self.git("status", "--porcelain"), before)
        self.assertEqual(self.git("rev-parse", "HEAD"), self.local)

    def test_explicit_write_repeat_resume_and_reject_unsafe_overwrite(self):
        with tempfile.TemporaryDirectory() as folder:
            ledger = Path(folder) / "ledger.json"
            source = Path(folder) / "actions.json"
            row = dict(sha=self.first, status="adapted", feature="typed", octo_prs=[52, 52],
                       reason="compat", evidence="fixture", recheck="type changes")
            source.write_text(json.dumps([row, row]), encoding="utf-8")

            def run(*args, code=0):
                out = io.StringIO()
                with contextlib.redirect_stdout(out):
                    actual = port.main([*args, "--json", "--ledger", str(ledger)])
                self.assertEqual(actual, code, out.getvalue()[:200])
                return json.loads(out.getvalue())

            args = ["plan", "--base", self.base, "--local", self.local,
                    "--through", self.tip, "--decisions", str(source)]
            self.assertEqual(run(*args)["counts"]["remaining"], 5)
            self.assertFalse(ledger.exists())
            plan = run(*args, "--write")
            initial = ledger.read_bytes()
            self.assertEqual(plan, run("report"))
            self.assertEqual(plan, run(*args, "--write"))
            self.assertEqual(len(port.read_ledger(ledger)[1]), 1)
            self.assertEqual(plan["counts"]["features"], 1)
            self.assertEqual(plan["counts"]["octo_prs"], 1)
            self.assertNotIn(self.first, str(plan["batches"]))
            self.assertEqual(run("verify", code=1), plan)
            source.write_text(json.dumps([{**row, "status": "partial"}]), encoding="utf-8")
            run(*args, "--write", code=2)
            run("status", "--write", code=2)
            self.assertEqual(ledger.read_bytes(), initial)
            pending = run(*args, "--replace", "--write")
            self.assertEqual(pending["commits"][0]["status"], "review")


if __name__ == "__main__":
    unittest.main()
