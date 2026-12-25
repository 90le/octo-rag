#!/usr/bin/env python3
"""Exercise finish operations in disposable repositories with a local bare remote."""
from __future__ import annotations

import contextlib, io, os, shutil, subprocess, tempfile, unittest
from pathlib import Path
from unittest.mock import patch

if __package__: from . import octo_finish as finish
else: import octo_finish as finish


def git(repo, *args): return subprocess.check_output(["git", *args], cwd=repo, stderr=subprocess.PIPE).decode().strip()


class FinishTests(unittest.TestCase):
    def setUp(self):
        env = {k: v for k, v in os.environ.items() if not k.startswith("GIT_")}; env.update(GIT_CONFIG_NOSYSTEM="1", GIT_CONFIG_GLOBAL=os.devnull, GIT_ALLOW_PROTOCOL="file")
        p1 = patch.dict(os.environ, env, clear=True); p1.start(); self.addCleanup(p1.stop)
        tmp = tempfile.TemporaryDirectory(); self.addCleanup(tmp.cleanup); root = Path(tmp.name).resolve()
        src = root / "src"; src.mkdir(); git(src, "init", "-q", "-b", "main"); git(src, "config", "user.name", "Octo"); git(src, "config", "user.email", "t@example.org")
        git(src, "commit", "--allow-empty", "-qm", "base"); self.old = git(src, "rev-parse", "HEAD")
        git(src, "switch", "-qc", "fix/landed"); git(src, "commit", "--allow-empty", "-qm", "fix"); self.tip = git(src, "rev-parse", "HEAD")
        git(src, "switch", "-q", "main"); git(src, "merge", "--no-ff", "-qm", "merge", "fix/landed"); self.main_oid = git(src, "rev-parse", "HEAD")
        git(src, "switch", "-qc", "fix/open"); git(src, "commit", "--allow-empty", "-qm", "open"); git(src, "switch", "-q", "main")
        self.remote = root / "origin.git"; git(root, "clone", "-q", "--bare", str(src), str(self.remote))
        self.repo = root / "checkout"; git(root, "clone", "-q", str(self.remote), str(self.repo))
        git(self.repo, "branch", "--track", "fix/landed", "origin/fix/landed")
        p2 = patch.object(finish, "ROOT", self.repo); p2.start(); self.addCleanup(p2.stop)

    def run_finish(self, *args, status=0):
        buf = io.StringIO()
        with contextlib.redirect_stdout(buf), contextlib.redirect_stderr(buf): res = finish.main(args)
        self.assertEqual(res, status, buf.getvalue()); return buf.getvalue()

    def test_preview_exact_branch_and_after_merge(self):
        self.assertIn(f"可清理 fix/landed {self.tip}", self.run_finish())
        for bad in (["--apply"], ["--all-merged", "--apply"], ["--branch", "fix/landed", "--apply"]):
            with contextlib.redirect_stderr(io.StringIO()), self.assertRaises(SystemExit): finish.main(bad)
        git(self.repo, "update-ref", "ORIG_HEAD", self.old)
        git(self.repo, "branch", "--track", "fix/open", "origin/fix/open")
        self.assertIn("已清理 fix/landed", self.run_finish("--after-merge", "--apply"))
        self.assertEqual(set(git(self.repo, "for-each-ref", "--format=%(refname:lstrip=2)", "refs/heads/").splitlines()), {"main", "fix/open"})

    def test_batch_plan_and_safety_guards(self):
        git(self.repo, "branch", "--no-track", "fix/hold", self.old); git(self.repo, "config", "branch.fix/hold.description", "keep")
        token = self.run_finish("--all-merged").split("--expect-plan ")[1].split()[0]
        git(self.repo, "branch", "fix/extra", self.tip)
        self.assertIn("重新预览", self.run_finish("--all-merged", "--apply", "--expect-plan", token, status=1))
        self.assertIn("fix/landed", git(self.repo, "branch"))
        token2 = self.run_finish("--all-merged").split("--expect-plan ")[1].split()[0]
        self.assertIn("已清理 2 个", self.run_finish("--all-merged", "--apply", "--expect-plan", token2))
        self.assertIn("fix/hold", git(self.repo, "branch"))
if __name__ == "__main__": unittest.main()
