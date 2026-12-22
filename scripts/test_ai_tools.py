#!/usr/bin/env python3
"""Tests for scripts/ai_context.py and scripts/ai_verify.py."""
from __future__ import annotations

import importlib.util
import json
import os
import shutil
import subprocess
import sys
import tempfile
import unittest
from pathlib import Path
from unittest.mock import call, patch

SCRIPTS_DIR = Path(__file__).resolve().parent


def _load(name: str):
    qualified_name = f"{__package__}.{name}" if __package__ else name
    spec = importlib.util.spec_from_file_location(qualified_name, SCRIPTS_DIR / f"{name}.py")
    mod = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(mod)
    return mod


ai_context = _load("ai_context")
ai_verify = _load("ai_verify")
upstream_gap = _load("upstream_gap")


class UpstreamGapTests(unittest.TestCase):
    def test_qualified_citations_only_accept_the_upstream_repository(self):
        full = "abcdef01" * 5
        messages = (
            f"Port Tencent/WeKnora@{full}\n"
            "(`Tencent/WeKnora@123abcd`), 7654321. "
            "other/WeKnora@deadbee Tencent/WeKnora@123abc "
            f"Tencent/WeKnora@{full}0 Tencent/WeKnora@abc1234-extra"
        )
        self.assertEqual(upstream_gap.citation_candidates(messages), {full, "123abcd", "7654321"})

    def test_frozen_comparison_does_not_fetch_or_use_head(self):
        with patch.object(upstream_gap, "git", side_effect=["upstream-id", "local-id"]) as git:
            self.assertEqual(upstream_gap.select_tips("frozen", "origin/main"), ("upstream-id", "local-id"))
            self.assertEqual(git.call_args_list, [
                call("rev-parse", "--verify", "--end-of-options", "frozen^{commit}"),
                call("rev-parse", "--verify", "--end-of-options", "origin/main^{commit}"),
            ])

    def test_live_comparison_fetches_upstream(self):
        with patch.object(upstream_gap, "git", side_effect=["", "tip", "local"]) as git:
            self.assertEqual(upstream_gap.select_tips(None, "HEAD"), ("tip", "local"))
            self.assertEqual(git.call_args_list[0], call("fetch", "upstream"))

    def test_same_title_cannot_retire_distinct_patches(self):
        upstream = {
            "a": ("lint", ""), "b": ("lint", ""), "c": ("unique", ""), "d": ("port (#9876)", ""),
        }
        local = {"x": ("lint", "lint"), "y": ("unique", "unique\nRelated #9876")}
        with patch.object(upstream_gap, "source_index", return_value={"b": {"x"}}):
            matches = upstream_gap.match_commits(upstream, local)
        self.assertEqual(matches["a"], ("ambiguous_subject", ["x"]))
        self.assertEqual(matches["b"], ("source_sha", ["x"]))
        self.assertEqual(matches["c"], ("unique_subject", ["y"]))
        self.assertEqual(matches["d"], ("pr_only", ["y"]))


class SkillContractTests(unittest.TestCase):
    def test_shared_boundaries_and_specialist_routes(self):
        root = SCRIPTS_DIR.parent
        rules = (root / "AGENTS.md").read_text(encoding="utf-8")
        for marker in ("### 任务边界与交接", "config/octo_modules.json", "config/octo_port.json",
                       "写入范围", "独立复核", "切换生产", "执行数据库迁移", "向真实群外发消息", "明确同意"):
            self.assertIn(marker, rules)
        for name, evidence in {
            "octo-dev": ("exit-10", "未发布", "merge commit"),
            "octo-debug": ("最小复现", "验收台账"),
            "octo-review": ("独立复核", "服务端", "多租户隔离"),
            "octo-migration": ("--migrations", "expectedSQLiteMigrationVersion", "隔离环境"),
            "octo-release": ("备份", "排空", "回查", "release-clean.sh"),
            "octo-rollback": ("恢复点", "down.sql", "schema_migrations"),
            "octo-upstream-port": ("upstream preview", "混合提交", "octo-review"),
        }.items():
            with self.subTest(skill=name):
                text = (root / ".agents/skills" / name / "SKILL.md").read_text(encoding="utf-8")
                self.assertIn(f"\nname: {name}\n", text)
                self.assertIn("../../../AGENTS.md#任务边界与交接", text)
                for required in evidence:
                    self.assertIn(required, text)

    def test_upstream_prompt_starts_read_only(self):
        root = SCRIPTS_DIR.parent
        guide = (root / "docs/workflow/upstream.md").read_text(encoding="utf-8")
        prompt = guide.split("\n## 上游迁移提示词\n")
        self.assertEqual(len(prompt), 2)
        text = prompt[1].split("\n## ", 1)[0]
        for marker in ("Tencent/WeKnora", "90le/octo-rag", "任务边界与交接", "完整来源 SHA",
                       "upstream plan --since", "--through", "--local", "batches", "blocked",
                       "独立审查", "upstream verify", "upstream report", "未发布"):
            self.assertIn(marker, text)
        for forbidden in ("--write", "--replace", "git merge upstream/", "--apply"):
            self.assertNotIn(forbidden, text)


class AiContextTests(unittest.TestCase):
    def test_summary_and_migrations_align(self):
        summary = ai_context.collect_summary()
        self.assertTrue(summary["version"])
        m = summary["migrations"]
        self.assertGreaterEqual(m["pg_latest"], 142)
        self.assertGreaterEqual(m["sqlite_latest"], 60)
        self.assertTrue(m["sqlite_aligned"], f"SQLite migration mismatch: {m}")
        self.assertEqual(m["next_pg"], f"{m['pg_latest'] + 1:06d}")
        self.assertEqual(m["next_sqlite"], f"{m['sqlite_latest'] + 1:06d}")
        skill_names = {s["name"] for s in summary["skills"]}
        for expected in ("octo-dev", "octo-debug", "octo-migration", "octo-review", "octo-release", "octo-rollback", "octo-upstream-port"):
            self.assertIn(expected, skill_names)

    def test_pr_path_matching_handles_exclusions(self):
        self.assertTrue(ai_context._matches_pr_paths(["internal/foo/bar.go"], ["**/*.go", "!cli/**", "!client/**"], []))
        self.assertFalse(ai_context._matches_pr_paths(["cli/cmd/root.go"], ["**/*.go", "!cli/**", "!client/**"], []))
        self.assertFalse(ai_context._matches_pr_paths(["client/kb.go"], ["**/*.go", "!cli/**", "!client/**"], []))
        self.assertTrue(ai_context._matches_pr_paths(["migrations/versioned/000143_x.up.sql"], ["migrations/versioned/**"], []))

    def test_impact_routes_to_expected_workflows_and_guides(self):
        imp_mig = ai_context.collect_impact(["migrations/versioned/000143_test.up.sql"])
        wf_files = {w["file"] for w in imp_mig["triggered_workflows"]}
        self.assertIn("octo-compose.yml", wf_files)
        self.assertIn("octo-scopes.yml", wf_files)
        self.assertIn("octo-migration", imp_mig["recommended_skills"])
        self.assertIn("docs/ops/runbook.md", imp_mig["sync_targets"])

        imp_fe = ai_context.collect_impact(["frontend/src/i18n/locales/zh-CN.ts"])
        fe_wfs = {w["file"] for w in imp_fe["triggered_workflows"]}
        self.assertIn("frontend.yml", fe_wfs)
        self.assertIn("frontend/AGENTS.md", imp_fe["required_guides"])

        imp_im = ai_context.collect_impact(["internal/im/octo/adapter.go"])
        im_wfs = {w["file"] for w in imp_im["triggered_workflows"]}
        self.assertIn("octo-im.yml", im_wfs)
        self.assertIn("internal/im/octo/AGENTS.md", imp_im["required_guides"])

        imp_dot = ai_context.collect_impact([".github/workflows/docs-check.yml", ".agents/skills/octo-dev/SKILL.md"])
        self.assertEqual(imp_dot["changed_paths"], [".github/workflows/docs-check.yml", ".agents/skills/octo-dev/SKILL.md"])
        self.assertIn("docs/workflow/development.md", imp_dot["sync_targets"])

    def test_follow_up_changes_keep_committed_and_staged_paths(self):
        with tempfile.TemporaryDirectory() as folder, patch.object(ai_context, "ROOT", Path(folder)):
            root = Path(folder)

            def git(*args):
                subprocess.run(["git", *args], cwd=root, check=True, capture_output=True)

            git("init", "-q")
            git("config", "user.email", "test@example.org")
            git("config", "user.name", "Fixture")
            git("config", "commit.gpgsign", "false")
            git("commit", "--allow-empty", "-m", "base")
            git("branch", "base-test")
            (root / "first.go").write_text("package sample\n")
            git("add", "first.go")
            git("commit", "-m", "first change")
            (root / "第二 份.ts").write_text("part two")
            git("add", "第二 份.ts")
            (root / "notes.md").write_text("not staged")
            self.assertEqual(ai_context.detect_changed_paths("base-test"),
                             ["first.go", "notes.md", "第二 份.ts"])
            with self.assertRaises(SystemExit):
                ai_context.detect_changed_paths("no-such-base")

    def test_product_entries_and_workflow_guidance(self):
        for path in ["mcp-server/main.py", "packages/example/index.ts", "skills/tool/SKILL.md", "CHANGELOG.md"]:
            with self.subTest(path=path):
                impact = ai_context.collect_impact([path])
                self.assertIn("CHANGELOG.md", impact["sync_targets"])
                self.assertIn("docs/workflow/development.md", impact["required_guides"])
        impact = ai_context.collect_impact([".agents/skills/octo-upstream-port/SKILL.md"])
        self.assertIn("docs/workflow/upstream.md", impact["required_guides"])
        self.assertIn("octo-upstream-port", impact["recommended_skills"])

    def test_cli_json_output_is_valid(self):
        res = subprocess.run(
            [sys.executable, str(SCRIPTS_DIR / "ai_context.py"), "--migrations", "--json"],
            capture_output=True,
            text=True,
            encoding="utf-8",
            check=True,
        )
        payload = json.loads(res.stdout)
        self.assertIn("pg_latest", payload)
        self.assertIn("next_sqlite", payload)


class RoadmapFreezeTests(unittest.TestCase):
    def setUp(self):
        self.r = ai_context.octo_roadmap
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        self.root = Path(tmp.name)
        self.docs = self.root / self.r.DIRECTORY
        self.docs.mkdir(parents=True)
        for name in (*self.r.TABLES, "PLAN.md", "progress.json"):
            shutil.copyfile(self.r.ROOT / self.r.DIRECTORY / name, self.docs / name)
        self.plan = (self.docs / "PLAN.md").read_text(encoding="utf-8")
        _, self.cases = self.r.frozen_contracts(self.docs, self.plan)

    def test_reject_missing_spec_and_changed_assertions(self):
        self.r.load(self.root)
        path = self.docs / "knowledge-originals.md"
        text = path.read_text(encoding="utf-8")
        for changed in ("", text.replace("| U09 |", "| U01 |"),
                        text.replace("| U02 |", "| U02 | 仅需返回链接")):
            with self.subTest(changed=changed[:12]):
                path.write_text(changed, encoding="utf-8")
                with self.assertRaises(ValueError):
                    self.r.load(self.root)

    def test_reject_web_before_im(self):
        changed = self.plan.replace("T0594,T0442,T0715 |", "T0594,T0442 |")
        self.assertNotEqual(changed, self.plan)
        (self.docs / "PLAN.md").write_text(changed, encoding="utf-8")
        with self.assertRaisesRegex(ValueError, "T0595"):
            self.r.load(self.root)

    def test_reject_lowered_level_missing_protection_and_replay(self):
        for original, changed in (("T0420,T0422,T0429,T0431 |", "T0420,T0422 |"),
                                  ("T0445 | I | IM 原件", "T0445 | S | IM 原件")):
            self.assertIn(original, self.plan)
            (self.docs / "PLAN.md").write_text(self.plan.replace(original, changed), encoding="utf-8")
            with self.assertRaises(ValueError):
                self.r.load(self.root)
        (self.docs / "PLAN.md").write_text(self.plan, encoding="utf-8")
        path = self.docs / "knowledge-originals.md"
        path.write_text(path.read_text(encoding="utf-8").partition("### 连续回放")[0], encoding="utf-8")
        with self.assertRaisesRegex(ValueError, "连续回放"):
            self.r.load(self.root)

    def test_joint_gates_and_replay_evidence(self):
        sha = "a" * 40
        tasks = {k: {"status": "completed", "commit": sha}
                 for ids in self.r.GATES.values() for k in ids}
        freeze = {"sample_sha256": "b" * 64, "releases": {}}
        for stage in self.r.GATES:
            cases = {k for k, (first, _) in self.cases.items() if first == stage}
            if stage in {"M5", "M6"}:
                cases = set(self.cases) | {"sequence"}
            if stage == "M6":
                cases |= {"web", "matrix"}
            freeze["releases"][stage] = {
                "candidate": sha, "sample_sha256": "b" * 64, "review": f"{stage}#review",
                "evidence": {k: f"{stage}#{k}" for k in cases},
            }
        self.r.validate_releases(tasks, freeze, self.cases)
        m1 = freeze["releases"]["M1"]
        with patch.dict(m1, candidate="c" * 40), patch.dict(
            m1["evidence"], U02="M5#U02"
        ), self.assertRaisesRegex(ValueError, "跨候选"):
            self.r.validate_releases(tasks, freeze, self.cases)
        for key in ("T0434", "T0618"):
            with patch.dict(tasks[key], status="pending"), self.assertRaises(ValueError):
                self.r.validate_releases(tasks, freeze, self.cases)
        for stage, key in (("M3", "U09"), ("M5", "sequence"), ("M6", "matrix")):
            refs = freeze["releases"][stage]["evidence"]
            with patch.dict(refs), self.assertRaises(ValueError):
                del refs[key]
                self.r.validate_releases(tasks, freeze, self.cases)
        for key, value in (("candidate", "f" * 40), ("sample_sha256", "a" * 64), ("review", "通过")):
            with patch.dict(freeze["releases"]["M5"], {key: value}), self.assertRaises(ValueError):
                self.r.validate_releases(tasks, freeze, self.cases)


class RoadmapTests(unittest.TestCase):
    def setUp(self):
        self.roadmap = ai_context.octo_roadmap
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        self.root = Path(tmp.name)
        self.directory = self.root / self.roadmap.DIRECTORY
        self.directory.mkdir(parents=True)
        self.prd = "PRD v1.0 · 基线 v1.0.2 ·\n"
        self.plan = "（计划 v1.0）\n"
        self.records = {}
        for i, decision in enumerate("①②③④⑤⑥⑦⑧"):
            key = f"T0{i}01"
            dep = f"T0{i-1}01" if i else "-"
            self.prd += f"| G{i+1} | 目标 |\n| {decision} | 决策 |\n"
            self.plan += f"| {decision} 决策 | {key} |\n## 阶段 {i} 任务\n"
            self.plan += f"| {key} | P0 | G{i+1} | {dep} | R | 功能 | 验收 |\n"
            self.records[key] = {"status": "pending"}
        self.first = self.records["T0001"]
        self.proof = {name: "PR #1 的验收记录" for name in self.roadmap.LAYERS.values()}

    def read(self):
        data = {"project": "octo-rag", "plan_version": "1.0", "baseline": "v1.0.2", "tasks": self.records}
        for name, content in [("PLAN.md", self.plan), ("PRD.md", self.prd), ("progress.json", json.dumps(data))]:
            (self.directory / name).write_text(content, encoding="utf-8")
        return self.roadmap.load(self.root)

    def test_merged_does_not_unlock_next_task(self):
        self.assertEqual(self.roadmap.summary(self.read())["ready"], ["T0001"])
        self.first.update(status="merged", pr=1, commit="a" * 40, next_action="核对真实验收")
        report = self.roadmap.summary(self.read())
        self.assertEqual(report["next"], "T0001")
        self.assertEqual(report["ready"], [])
        self.assertEqual(report["completed"], 0)
        self.assertEqual(self.read()["T0101"]["waiting_on"], ["T0001"])
        self.first.update(status="completed", evidence=self.proof)
        report = self.roadmap.summary(self.read())
        self.assertEqual(report["ready"], ["T0101"])
        self.assertEqual(report["completed"], 1)
        self.assertEqual(self.records["T0101"]["status"], "pending")

    def test_priority_before_phase_without_unblocking_deferred_work(self):
        self.plan = self.plan.replace("T0001 | P0", "T0001 | P1").replace("G2 | T0001", "G2 | -")
        self.assertEqual(self.roadmap.summary(self.read())["ready"], ["T0101", "T0001"])
        self.records["T0101"].update(status="deferred", reason="等待环境", next_action="核对设备")
        self.assertEqual(self.roadmap.summary(self.read())["ready"], ["T0001"])
        self.assertEqual(self.read()["T0201"]["waiting_on"], ["T0101"])

    def test_ready_p0_precedes_active_p1_but_does_not_unlock_blocked_work(self):
        self.plan = self.plan.replace("T0001 | P0", "T0001 | P1").replace("G2 | T0001", "G2 | -")
        self.first.update(status="in_progress", branch="codex/open", next_action="继续")
        report = self.roadmap.summary(self.read())
        self.assertEqual(report["next"], "T0101")
        self.assertEqual(report["queue"], ["T0101", "T0001"])
        self.records["T0101"].update(status="blocked", reason="待授权", next_action="等待")
        self.assertEqual(self.roadmap.summary(self.read())["queue"], ["T0001"])
        self.records["T0101"] = {"status": "pending"}
        self.records["T0001"] = {"status": "pending"}
        self.records["T0101"].update(status="in_progress", branch="codex/other", next_action="继续")
        self.plan = self.plan.replace("T0001 | P1", "T0001 | P0")
        self.assertEqual(self.roadmap.summary(self.read())["queue"], ["T0101", "T0001"])

    def test_real_evidence_and_commit_required(self):
        self.first.update(status="completed", pr=1, evidence=self.proof)
        with self.assertRaisesRegex(ValueError, "SHA"):
            self.read()
        self.first.update(commit="a" * 40)
        del self.proof["real"]
        with self.assertRaisesRegex(ValueError, "real"):
            self.read()

    def test_invalid_transitions_and_cancelled_dependency(self):
        self.first.update(status="cancelled", reason="范围变更")
        with self.assertRaisesRegex(ValueError, "取消依据"):
            self.read()
        self.first["decision"] = "PR #1"
        self.assertIsNone(self.roadmap.summary(self.read())["next"])
        self.records["T0101"].update(status="in_progress", branch="test", next_action="test")
        with self.assertRaisesRegex(ValueError, "前置"):
            self.read()

    def test_invalid_plan(self):
        original = self.plan
        for before, after, message in [
            ("| - |", "| T0101 |", "成环"),
            ("| - |", "| T0099 |", "未知或重复依赖"),
            ("| G1 |", "| G9 |", "目标"),
            ("① 决策", "无映射", "决策"),
            ("计划 v1.0", "计划 v2.0", "版本"),
        ]:
            with self.subTest(message=message), self.assertRaisesRegex(ValueError, message):
                self.plan = original.replace(before, after)
                self.read()

    def test_ledger_drift_and_duplicate_keys(self):
        del self.records["T0101"]
        with self.assertRaisesRegex(ValueError, "T0101"):
            self.read()
        with self.assertRaisesRegex(ValueError, "重复 JSON"):
            json.loads('{"T0001": {}, "T0001": {}}', object_pairs_hook=self.roadmap.unique_pairs)

    def test_read_only_cli_and_context(self):
        ledger = self.roadmap.ROOT / self.roadmap.DIRECTORY / "progress.json"
        original = ledger.read_bytes()
        result = subprocess.check_output(
            [sys.executable, str(SCRIPTS_DIR / "octo_roadmap.py"), "status", "--json"], cwd=self.root,
        )
        self.assertEqual(json.loads(result), ai_context.collect_summary()["roadmap"])
        self.assertEqual(ledger.read_bytes(), original)
        impact = ai_context.collect_impact(["docs/roadmap/octo-rag/progress.json"])
        self.assertIn("docs/roadmap/octo-rag/PLAN.md", impact["required_guides"])


class GofumptTests(unittest.TestCase):
    def setUp(self):
        temp = tempfile.TemporaryDirectory()
        self.addCleanup(temp.cleanup)
        self.root = Path(temp.name)
        # A caller might be running inside a hook in another worktree.
        env = {k: v for k, v in os.environ.items() if not k.startswith("GIT_")}
        env.update(GIT_CONFIG_NOSYSTEM="1", GIT_CONFIG_GLOBAL=os.devnull)
        for mock in (patch.dict(os.environ, env, clear=True), patch.object(ai_verify, "ROOT", self.root)):
            mock.start()
            self.addCleanup(mock.stop)
        self.git("init", "-q")
        self.git("config", "user.name", "Fixture")
        self.git("config", "user.email", "fixture@example.org")
        self.name = "有 空格 [甲].go"
        self.old = b"package sample\n\nconst old = 0644\n"
        (self.root / "go.mod").write_bytes(b"module example.org/sample\n\ngo 1.24.2\n")
        (self.root / self.name).write_bytes(self.old)
        self.git("add", ".")
        self.git("commit", "-qm", "old formatting debt")

    def git(self, *args):
        subprocess.run(["git", *args], cwd=self.root, check=True, capture_output=True)

    def test_ignore_old_lines_in_same_file_but_report_new_edits(self):
        path = self.root / self.name
        run = ai_verify._format_output

        def formatter(*cmd):
            if cmd[0] == "git":
                return run(*cmd)
            if cmd[1] == "-l":
                self.assertEqual(cmd[2:], ("--", self.name))
                return (self.name + "\n").encode()
            self.assertEqual(cmd, ("gofumpt", "--", self.name))
            return path.read_bytes().replace(b"0644", b"0o644")

        with patch.object(ai_verify, "_format_output", side_effect=formatter):
            path.write_bytes(self.old + b"\nconst good = 1\n")
            self.git("commit", "-qam", "committed")
            self.assertEqual(ai_verify.check_gofumpt([self.name], "HEAD^")["status"], "PASS")
            path.write_bytes(path.read_bytes() + b"\nconst bad = 0644\n")
            self.git("add", self.name)
            result = ai_verify.check_gofumpt([self.name], "HEAD^")
            self.assertEqual(result["status"], "FAIL")
            self.assertIn(f"{self.name}:7:", result["output"])
            path.write_bytes(self.old)
            self.assertEqual(ai_verify.check_gofumpt([self.name], "HEAD^")["status"], "PASS")

    def test_rename_and_deletion_do_not_recheck_historical_lines(self):
        self.git("mv", self.name, "moved.go")
        self.assertEqual(ai_verify._go_changed_lines("HEAD"), {"moved.go": []})
        self.git("mv", "moved.go", self.name)
        (self.root / self.name).write_bytes(self.old.replace(b"\n\n", b"\n"))
        self.assertEqual(ai_verify._go_changed_lines("HEAD"), {self.name: []})

    def test_insertion_is_attributed_to_preceding_line_only(self):
        path = self.root / self.name
        data = self.old.replace(b"\n\n", b"\n")
        path.write_bytes(data)
        with patch.object(ai_verify, "_format_output", return_value=self.old):
            self.assertEqual(ai_verify._gofumpt_violation(self.name, [range(1, 2)]), 1)
            self.assertIsNone(ai_verify._gofumpt_violation(self.name, [range(2, 3)]))
        self.assertEqual(path.read_bytes(), data)

    @unittest.skipUnless(shutil.which("gofumpt"), "standalone gofumpt not installed")
    def test_real_formatter_uses_nearest_module_and_never_writes(self):
        (self.root / "client").mkdir()
        (self.root / "client/go.mod").write_bytes(b"module example.org/client\n\ngo 1.12\n")
        nested = f"client/{self.name}"
        # Octal literals are rewritten only with Go 1.13 and newer.
        (self.root / nested).write_bytes(self.old.replace(b"\n", b"\r\n"))
        (self.root / "-flag.go").write_bytes(self.old)
        (self.root / self.name).write_bytes(self.old + b"\nconst good = 1\n")
        paths = [nested, "-flag.go", self.name]
        before = [(self.root / p).read_bytes() for p in paths]
        result = ai_verify.check_gofumpt(paths, "HEAD")
        self.assertEqual(result["status"], "FAIL", result)
        self.assertIn("-flag.go:3:", result["output"])
        self.assertNotIn(self.name, result["output"])
        self.assertEqual(before, [(self.root / p).read_bytes() for p in paths])
        self.assertEqual(ai_verify.check_gofumpt([nested, self.name], "HEAD")["status"], "PASS")

    def test_missing_tool_is_deferred_but_broken_tool_is_a_failure(self):
        env = dict(python=sys.executable, bash=None, go=False, cgo=False, golangci_lint=False, gofumpt=False)
        with patch.object(ai_verify, "_run_step"), patch.object(ai_verify, "check_gofumpt") as checker:
            _, deferred = ai_verify.collect_checks([self.name], env, False, False, "HEAD")
            checker.assert_not_called()
            self.assertTrue(any("gofumpt" in item and "CI Go Lint" in item for item in deferred))
        error = subprocess.CalledProcessError(2, ["gofumpt"], stderr=b"parse error")
        with patch.object(ai_verify, "_go_changed_lines", return_value={self.name: None}), \
                patch.object(ai_verify, "_format_output", side_effect=error):
            result = ai_verify.check_gofumpt([self.name], "HEAD")
            self.assertEqual(result["status"], "FAIL")
            self.assertIn("parse error", result["output"])


class AiVerifyTests(unittest.TestCase):
    def test_large_port_checks_every_go_file_once(self):
        paths = [f"internal/含 空格/📝/file_{i:04d}.go" for i in range(1800)]
        batches = list(ai_verify.gofmt_batches(paths))
        self.assertGreater(len(batches), 1)
        self.assertEqual([p for batch in batches for p in batch], paths)
        for batch in batches:
            for tool in ("gofmt", "gofumpt"):
                command = subprocess.list2cmdline([tool, "-l", "--", *batch])
                self.assertLess(len(command.encode("utf-16-le")), 65534)
        self.assertEqual(list(ai_verify.gofmt_batches([])), [])
        with patch.object(ai_verify, "_format_output", side_effect=lambda *cmd: "\n".join(cmd[3:]).encode()) as run:
            self.assertEqual(list(ai_verify._gofumpt_candidates(paths)), paths)
            self.assertEqual(run.call_count, len(batches))
        self.assertEqual(list(ai_verify._gofumpt_candidates(["name\nline.go"])), ["name\nline.go"])

    def test_gofmt_preserves_early_format_errors_and_later_command_failures(self):
        responses = [
            {"status": "PASS", "output": "a.go"},
            {"status": "PASS", "output": ""},
            {"status": "FAIL", "output": "invalid syntax"},
        ]
        with patch.object(ai_verify, "gofmt_batches", return_value=[["a.go"], ["b.go"], ["c.go"]]), \
                patch.object(ai_verify, "_run_step", side_effect=responses) as run:
            results = ai_verify.check_go_format(["a.go", "b.go", "c.go"])
        self.assertEqual(run.call_count, 3)
        self.assertEqual([r["status"] for r in results], ["FAIL", "PASS", "FAIL"])
        self.assertIn("a.go", results[0]["output"])
        self.assertEqual(results[2]["output"], "invalid syntax")

    def test_environment_detection_and_bash_probe(self):
        env_info = ai_verify.detect_environment()
        self.assertIn("gofumpt", env_info)
        self.assertIn("cgo", env_info)
        self.assertIn("python", env_info)
        if env_info["bash"]:
            res = subprocess.run([env_info["bash"], "-c", "exit 0"], capture_output=True)
            self.assertEqual(res.returncode, 0)


if __name__ == "__main__":
    sys.stdout.reconfigure(encoding="utf-8")
    unittest.main()
