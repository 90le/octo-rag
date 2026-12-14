"""Exercise offline dispatch, interruption recovery and Git archive modes."""
from __future__ import annotations

import contextlib
import io
import json
import os
from pathlib import Path
import stat
import subprocess
import sys
import tarfile
import tempfile
import unittest
from unittest.mock import patch

if __package__:
    from . import ai_context, octo, octo_modes
else:
    import ai_context
    import octo
    import octo_modes


class EntryTests(unittest.TestCase):
    def test_default_help_has_no_actions(self):
        text = io.StringIO()
        with contextlib.redirect_stdout(text), patch.object(subprocess, "run") as run:
            self.assertEqual(octo.main([]), 0)
            run.assert_not_called()
        self.assertIn("context", text.getvalue())

    def test_read_only_commands_cannot_be_abbreviated_into_mutations(self):
        for args in (["brand", "check", "--w"], ["brand", "check", "--write"],
                     ["cleanup", "preview", "--apply"]):
            with self.subTest(args=args), self.assertRaises(SystemExit), contextlib.redirect_stderr(io.StringIO()):
                octo.main(args)

    def test_preserves_argv_and_status(self):
        for args, script, options in (
            (["impact", "changed file.go", "--json"], "ai_context.py", ["--impact", "changed file.go", "--json"]),
            (["context", "--task", "T0001"], "ai_context.py", ["--handoff", "--task", "T0001"]),
            (["brand", "fix"], "octo_brand.py", ["--base", "origin/main", "--write"]),
            (["cleanup", "preview"], "octo_finish.py", ["--all-merged"]),
            (["verify", "--json"], "ai_verify.py", ["--json"]),
            (["upstream", "preview", "HEAD"], "upstream_touch.py", ["--preview", "HEAD"]),
        ):
            with self.subTest(args=args), patch.object(subprocess, "run") as run:
                run.return_value.returncode = 19
                self.assertEqual(octo.main(args), 19)
                run.assert_called_once_with([sys.executable, str(octo.ROOT / "scripts" / script), *options], cwd=octo.ROOT)

    def test_old_and_new_impact_match_from_other_directory(self):
        def invoke(*args):
            with tempfile.TemporaryDirectory() as d:
                command = [sys.executable, str(octo.ROOT / "scripts" / args[0]), *args[1:],
                           "cli/main.go", "./cli/main.go", "internal/im/worker.go", "--json"]
                return json.loads(subprocess.check_output(command, cwd=d))
        data = invoke("octo.py", "impact")
        self.assertEqual(data, invoke("ai_context.py", "--impact"))
        self.assertEqual(data["changed_paths"], ["cli/main.go", "internal/im/worker.go"])
        self.assertIn("cli/AGENTS.md", data["required_guides"])
        self.assertIn("go -C cli test -count=1 ./...", data["recommended_tests"])


class HandoffTests(unittest.TestCase):
    def test_repeated_guidance_returns_locations_only(self):
        with tempfile.TemporaryDirectory() as d:
            paths = ["guide.md", "skill.md"]
            for name in paths:
                (Path(d) / name).write_text(name + "\n\n" + "sample paragraph " * 8, encoding="utf-8")
            self.assertEqual(ai_context.duplicate_guidance(Path(d), paths), [paths])

    def test_failed_ci_stale_ledger_and_merged_pr(self):
        summary = dict(git_branch="topic", git_head="1", dirty_count=1, roadmap={})
        task = dict(pr=42, status="ci_pending", commit="2")
        pr = dict(number=42, state="OPEN", head="2", branch="topic", ci="failed")
        notes = " ".join(ai_context.resume_notes(summary, task, [pr], True))
        for fragment in ("未提交", "CI 失败", "提交不一致", "账本"):
            self.assertIn(fragment, notes)
        pr.update(state="MERGED", merge="3")
        notes = " ".join(ai_context.resume_notes(summary, task, [pr], False))
        self.assertIn("账本不符", notes)
        self.assertIn("不重做", notes)

    def test_no_implicit_network_or_checkout_on_interruption(self):
        snapshot = ai_context._git("status", "--porcelain")
        with patch.object(ai_context, "_remote_prs", side_effect=AssertionError("unexpected network")):
            data = ai_context.collect_handoff("HEAD", False, "T0001")
        self.assertIsNone(data["prs"])
        self.assertEqual(len(set(data["read_once"])), len(data["read_once"]))
        self.assertEqual(snapshot, ai_context._git("status", "--porcelain"))

    def test_unavailable_github_does_not_look_green(self):
        with patch.object(ai_context, "_remote_prs", side_effect=OSError("credential helper")):
            data = ai_context.collect_handoff("HEAD", True, "T0001")
        self.assertIsNone(data["prs"])
        self.assertIn("未核实", " ".join(data["notes"]))
        self.assertNotIn("credential helper", str(data))

    def test_explicit_repo_and_failed_checks(self):
        item = dict(number=16, state="OPEN", baseRefName="main", headRefName="topic",
                    headRefOid="123", isCrossRepository=False, statusCheckRollup=[dict(conclusion="FAILURE")])
        with patch.object(ai_context, "_git", return_value="git@github.com:example/fork.git"), \
                patch.object(subprocess, "run") as run:
            run.return_value.stdout = json.dumps([item, dict(item, number=17, isCrossRepository=True)])
            prs = ai_context._remote_prs("topic", {})
            self.assertIn("example/fork", run.call_args.args[0])
        self.assertEqual([(p["number"], p["ci"]) for p in prs], [(16, "failed")])


class ModeTests(unittest.TestCase):
    def test_executable_and_missing_resource(self):
        modes = {p: 0o755 for p in octo_modes.EXECUTABLES | octo_modes.RESOURCES}
        self.assertFalse(octo_modes.check_tree(modes))
        modes["scripts/docker-entrypoint.sh"] = 0o644
        del modes["docreader/__main__.py"]
        self.assertEqual(len(octo_modes.check_tree(modes)), 2)

    def test_unpack_masks_and_symlink_traversal(self):
        modes = {"app/bin": 0o755, "app/policy.xml": 0o644}
        for mask, failures in ((0o022, 0), (0o002, 0), (0o077, 3)):
            def lookup(p):
                if p.name == "app":
                    mode = stat.S_IFDIR | 0o755
                else:
                    mode = stat.S_IFREG | modes[p.as_posix()]
                return os.stat_result((mode & ~mask,) + (0,) * 9)
            with self.subTest(mask=mask), patch.object(Path, "lstat", lookup):
                self.assertEqual(len(octo_modes.check_unpacked(Path("."), modes)), failures)
        with patch.object(Path, "lstat", return_value=os.stat_result((stat.S_IFLNK,) + (0,) * 9)) as lookup:
            self.assertEqual(len(octo_modes.check_unpacked(Path("."), modes)), 1)
            lookup.assert_called_once()

    def test_export_uses_commit_not_local_data(self):
        # Test fixtures must not inherit a pre-commit hook's Git index or tree.
        clean_env = {k: v for k, v in os.environ.items() if not k.startswith("GIT_")}
        with tempfile.TemporaryDirectory() as d, patch.object(octo_modes, "ROOT", Path(d)), \
                patch.dict(os.environ, clean_env, clear=True):
            root = Path(d)
            git = octo_modes.git
            git("init", "-q")
            git("config", "tar.umask", "0077")
            (root / "entry").write_bytes(b"run")
            (root / "policy").write_bytes(b"policy")
            git("add", "--chmod=+x", "entry")
            git("add", "--chmod=-x", "policy")
            git("-c", "user.name=test", "-c", "user.email=test@example.invalid",
                "-c", "commit.gpgSign=false", "-c", "core.hooksPath=none", "commit", "-qm", "test")
            sha, modes = octo_modes.tree_modes("HEAD")
            self.assertEqual(modes, {"entry": 0o755, "policy": 0o644})
            (root / "entry").write_bytes(b"changed")
            (root / "private").write_bytes(b"local only")
            target = root / "export.tar"
            octo_modes.export_tree(sha, target)
            with tarfile.open(target) as tar:
                self.assertEqual({item.name: item.mode for item in tar}, modes)
                self.assertEqual(tar.extractfile("entry").read(), b"run")
            if os.name == "posix":
                (root / "entry").chmod(0o700)
                (root / "policy").chmod(0o600)
                self.assertEqual(len(octo_modes.check_unpacked(root, modes)), 2)
                (root / "entry").chmod(0o755)
                (root / "policy").chmod(0o644)
                self.assertFalse(octo_modes.check_unpacked(root, modes))
            with self.assertRaises(FileExistsError):
                octo_modes.export_tree(sha, target)
            self.assertEqual((root / "entry").read_bytes(), b"changed")


if __name__ == "__main__":
    unittest.main()
