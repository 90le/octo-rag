#!/usr/bin/env python3
"""Tests for scripts/ai_context.py and scripts/ai_verify.py."""
from __future__ import annotations

import importlib.util, json, os, shutil, subprocess, sys, tempfile, unittest
from pathlib import Path
from unittest.mock import patch

SCRIPTS_DIR = Path(__file__).resolve().parent


def _load(name: str):
    spec = importlib.util.spec_from_file_location(name, SCRIPTS_DIR / f"{name}.py")
    mod = importlib.util.module_from_spec(spec); spec.loader.exec_module(mod)
    return mod


ai_context, ai_verify = _load("ai_context"), _load("ai_verify")


class SkillContractTests(unittest.TestCase):
    def test_shared_boundaries_and_specialist_routes(self):
        root = SCRIPTS_DIR.parent
        rules = (root / "AGENTS.md").read_text(encoding="utf-8")
        for m in ("### 任务边界与交接", "config/octo_modules.json", "写入范围", "独立复核", "切换生产", "执行数据库迁移", "向真实群外发消息", "明确同意"):
            self.assertIn(m, rules)
        for name, evidence in {
            "octo-dev": ("exit-10", "未发布", "merge commit"), "octo-debug": ("最小复现", "验收台账"),
            "octo-review": ("独立复核", "服务端", "多租户隔离"), "octo-migration": ("--migrations", "expectedSQLiteMigrationVersion", "隔离环境"),
            "octo-release": ("备份", "排空", "回查", "release-clean.sh"), "octo-rollback": ("恢复点", "down.sql", "schema_migrations"),
            "octo-upstream-port": ("docs/workflow/upstream.md", "混合提交", "octo-review"),
        }.items():
            with self.subTest(skill=name):
                text = (root / ".agents/skills" / name / "SKILL.md").read_text(encoding="utf-8")
                self.assertIn(f"\nname: {name}\n", text); self.assertIn("../../../AGENTS.md#任务边界与交接", text)
                for req in evidence: self.assertIn(req, text)


class AiContextTests(unittest.TestCase):
    def test_summary_migrations_and_handoff(self):
        summary = ai_context.collect_summary(); m = summary["migrations"]
        self.assertTrue(summary["version"]); self.assertGreaterEqual(m["pg_latest"], 142); self.assertGreaterEqual(m["sqlite_latest"], 60)
        self.assertTrue(m["sqlite_aligned"], f"SQLite mismatch: {m}"); self.assertEqual(m["next_pg"], f"{m['pg_latest'] + 1:06d}")
        self.assertEqual(m["next_sqlite"], f"{m['sqlite_latest'] + 1:06d}")
        self.assertLessEqual({"octo-dev", "octo-debug", "octo-migration", "octo-review", "octo-release", "octo-rollback", "octo-upstream-port"}, {s["name"] for s in summary["skills"]})
        with patch.object(ai_context, "_remote_prs", side_effect=AssertionError("unexpected network")):
            data = ai_context.collect_handoff("HEAD", False, "T0704")
        self.assertIsNone(data["prs"]); self.assertEqual(data["task"]["id"], "T0704")
        self.assertEqual(len(set(data["read_once"])), len(data["read_once"]))

    def test_pr_path_matching_and_impact(self):
        self.assertTrue(ai_context._matches_pr_paths(["internal/foo/bar.go"], ["**/*.go", "!cli/**", "!client/**"], []))
        self.assertFalse(ai_context._matches_pr_paths(["cli/cmd/root.go"], ["**/*.go", "!cli/**", "!client/**"], []))
        self.assertIn("octo-compose.yml", {w["file"] for w in ai_context.collect_impact(["migrations/versioned/000143_test.up.sql"])["triggered_workflows"]})
        self.assertIn("frontend.yml", {w["file"] for w in ai_context.collect_impact(["frontend/src/i18n/locales/zh-CN.ts"])["triggered_workflows"]})
        self.assertIn("octo-im.yml", {w["file"] for w in ai_context.collect_impact(["internal/im/octo/adapter.go"])["triggered_workflows"]})
        res = subprocess.run([sys.executable, str(SCRIPTS_DIR / "ai_context.py"), "--migrations", "--json"], capture_output=True, text=True, encoding="utf-8", check=True)
        self.assertIn("pg_latest", json.loads(res.stdout))

    def test_detect_changed_paths(self):
        with tempfile.TemporaryDirectory() as folder, patch.object(ai_context, "ROOT", Path(folder)):
            root = Path(folder)
            git = lambda *a: subprocess.run(["git", *a], cwd=root, check=True, capture_output=True)
            git("init", "-q"); git("config", "user.email", "test@example.org"); git("config", "user.name", "Fixture"); git("config", "commit.gpgsign", "false")
            git("commit", "--allow-empty", "-m", "base"); git("branch", "base-test")
            (root / "first.go").write_text("package sample\n"); git("add", "first.go"); git("commit", "-m", "first")
            (root / "第二 份.ts").write_text("part two"); git("add", "第二 份.ts"); (root / "notes.md").write_text("unstaged")
            self.assertEqual(ai_context.detect_changed_paths("base-test"), ["first.go", "notes.md", "第二 份.ts"])
            with self.assertRaises(SystemExit): ai_context.detect_changed_paths("no-such-base")


class AiVerifyAndGofumptTests(unittest.TestCase):
    def test_gofumpt_attribution_and_deferral(self):
        with tempfile.TemporaryDirectory() as d:
            root = Path(d); name = "有 空格 [甲].go"; old = b"package sample\n\nconst old = 0644\n"
            env = {k: v for k, v in os.environ.items() if not k.startswith("GIT_")}; env.update(GIT_CONFIG_NOSYSTEM="1", GIT_CONFIG_GLOBAL=os.devnull)
            with patch.dict(os.environ, env, clear=True), patch.object(ai_verify, "ROOT", root):
                git = lambda *a: subprocess.run(["git", *a], cwd=root, check=True, capture_output=True)
                git("init", "-q"); git("config", "user.name", "Fixture"); git("config", "user.email", "fixture@example.org")
                (root / "go.mod").write_bytes(b"module example.org/sample\n\ngo 1.24.2\n"); (root / name).write_bytes(old); git("add", "."); git("commit", "-qm", "old")
                git("mv", name, "moved.go"); self.assertEqual(ai_verify._go_changed_lines("HEAD"), {"moved.go": []})
                git("mv", "moved.go", name); (root / name).write_bytes(old.replace(b"\n\n", b"\n")); self.assertEqual(ai_verify._go_changed_lines("HEAD"), {name: []})
                with patch.object(ai_verify, "_format_output", return_value=old):
                    self.assertEqual(ai_verify._gofumpt_violation(name, [range(1, 2)]), 1)
                    self.assertIsNone(ai_verify._gofumpt_violation(name, [range(2, 3)]))
        env = dict(python=sys.executable, bash=None, go=False, cgo=False, golangci_lint=False, gofumpt=False)
        with patch.object(ai_verify, "_run_step"), patch.object(ai_verify, "check_gofumpt") as checker:
            _, deferred = ai_verify.collect_checks(["cmd/server/main.go"], env, False, False, "HEAD")
            checker.assert_not_called(); self.assertTrue(any("gofumpt" in i and "CI Go Lint" in i for i in deferred))

    def test_gofmt_batches_and_env(self):
        paths = [f"internal/含 空格/📝/file_{i:04d}.go" for i in range(1800)]
        batches = list(ai_verify.gofmt_batches(paths))
        self.assertGreater(len(batches), 1); self.assertEqual([p for b in batches for p in b], paths)
        for b in batches: self.assertLess(len(subprocess.list2cmdline(["gofmt", "-l", "--", *b]).encode("utf-16-le")), 65534)
        res = ai_verify.detect_environment()
        self.assertTrue({"gofumpt", "cgo", "python"} <= res.keys())


if __name__ == "__main__": sys.stdout.reconfigure(encoding="utf-8"); unittest.main()
