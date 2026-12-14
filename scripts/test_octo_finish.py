#!/usr/bin/env python3
"""Exercise finish operations in disposable repositories with a local bare remote."""
from __future__ import annotations

import contextlib
import io
import os
from pathlib import Path
import shutil
import subprocess
import tempfile
import unittest
from unittest.mock import patch

if __package__:
    from . import octo_finish as finish
else:
    import octo_finish as finish


def git(repo, *args):
    return subprocess.check_output(["git", *args], cwd=repo, stderr=subprocess.PIPE).decode().strip()


class FinishTests(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        # Do not inherit hooks, branch defaults or Git paths from a developer checkout.
        env = {k: v for k, v in os.environ.items() if not k.startswith("GIT_")}
        env.update(GIT_CONFIG_NOSYSTEM="1", GIT_CONFIG_GLOBAL=os.devnull, GIT_ALLOW_PROTOCOL="file")
        isolated = patch.dict(os.environ, env, clear=True)
        isolated.start()
        cls.addClassCleanup(isolated.stop)
        temp = tempfile.TemporaryDirectory()
        cls.addClassCleanup(temp.cleanup)
        cls.directory = Path(temp.name).resolve()
        source = cls.directory / "source"
        source.mkdir()
        git(source, "init", "-q", "-b", "main")
        git(source, "config", "user.name", "Octo tests")
        git(source, "config", "user.email", "test@example.org")
        git(source, "commit", "--allow-empty", "-qm", "base")
        cls.old = git(source, "rev-parse", "HEAD")
        git(source, "switch", "-qc", "fix/landed")
        git(source, "commit", "--allow-empty", "-qm", "fix")
        cls.tip = git(source, "rev-parse", "HEAD")
        git(source, "switch", "-q", "main")
        git(source, "merge", "--no-ff", "-qm", "merge", "fix/landed")
        cls.main_oid = git(source, "rev-parse", "HEAD")
        git(source, "switch", "-qc", "fix/open")
        git(source, "commit", "--allow-empty", "-qm", "pending")
        git(source, "switch", "-q", "main")
        git(source, "clone", "-q", "--bare", ".", str(cls.directory / "template.git"))

    def setUp(self):
        root = self.directory / self._testMethodName
        root.mkdir()
        self.remote = root / "origin.git"
        shutil.copytree(self.directory / "template.git", self.remote)
        self.repo = root / "checkout"
        git(root, "clone", "-q", str(self.remote), str(self.repo))
        self.git("branch", "--track", "fix/landed", "origin/fix/landed")
        local = patch.object(finish, "ROOT", self.repo)
        local.start()
        self.addCleanup(local.stop)
        self.single = ["--branch", "fix/landed", "--expect", self.tip, "--apply"]

    def git(self, *args):
        return git(self.repo, *args)

    def run_finish(self, *args, status=0):
        stream = io.StringIO()
        with contextlib.redirect_stdout(stream), contextlib.redirect_stderr(stream):
            result = finish.main(args)
        self.assertEqual(result, status, stream.getvalue())
        return stream.getvalue()

    def branches(self):
        return set(self.git("for-each-ref", "--format=%(refname:lstrip=2)", "refs/heads/").splitlines())

    def batch(self):
        preview = self.run_finish("--all-merged")
        return ["--all-merged", "--apply", "--expect-plan", preview.split("--expect-plan ")[1].split()[0]]

    def test_preview_offline_and_require_explicit_scope(self):
        self.git("remote", "set-url", "origin", "missing")
        before = self.git("show-ref")
        self.assertIn(f"可清理 fix/landed {self.tip}", self.run_finish())
        for args in (["--apply"], ["--all-merged", "--apply"], ["--branch", "fix/landed", "--apply"],
                     ["--branch", "fix/landed", "--expect", self.tip[:9], "--apply"],
                     ["--all-merged", "--branch", "fix/landed", "--apply"]):
            with self.subTest(args=args), contextlib.redirect_stderr(io.StringIO()), self.assertRaises(SystemExit):
                finish.main(args)
        self.assertIn("ls-remote", self.run_finish(*self.single, status=1))
        self.assertEqual(self.git("show-ref"), before)

    def test_exact_pr_head_removes_only_branch_and_standard_tracking(self):
        self.git("branch", "--no-track", "fix/other", self.tip)
        before = git(self.remote, "show-ref")
        self.assertIn("已清理 fix/landed", self.run_finish(*self.single))
        self.assertEqual(self.branches(), {"fix/other", "main"})
        self.assertNotIn("branch.fix/landed.", self.git("config", "--local", "--list"))
        self.assertEqual(self.git("rev-parse", "origin/fix/landed"), self.tip)
        self.assertEqual(self.git("rev-parse", "main"), self.main_oid)
        self.assertEqual(git(self.remote, "show-ref"), before)
        self.assertIn("未找到", self.run_finish(*self.single, status=1))

    def test_after_merge_collects_only_new_matching_tracked_heads(self):
        self.git("update-ref", "ORIG_HEAD", self.old)
        self.git("branch", "--no-track", "fix/bookmark", self.tip)
        self.git("branch", "--track", "fix/alias", "origin/fix/landed")
        self.git("branch", "--track", "fix/open", "origin/fix/open")
        self.git("branch", "--no-track", "fix/prior", self.old)
        self.git("config", "branch.fix/prior.remote", "origin")
        self.git("config", "branch.fix/prior.merge", "refs/heads/fix/prior")
        self.assertIn("可清理 fix/landed", self.run_finish("--after-merge"))
        self.assertIn("已清理 fix/landed", self.run_finish("--after-merge", "--apply"))
        self.assertEqual(self.branches(), {"main", "fix/prior", "fix/bookmark", "fix/alias", "fix/open"})

    def test_hook_is_opt_in_and_handles_actual_fast_forward(self):
        here = Path(__file__).resolve().parent
        scripts = self.repo / "scripts"
        hooks = scripts / "git-hooks"
        hooks.mkdir(parents=True)
        shutil.copy2(here / "octo_finish.py", scripts)
        hook = hooks / "post-merge"
        shutil.copy2(here / "git-hooks" / "post-merge", hook)
        hook.chmod(0o755)
        self.git("config", "core.hooksPath", "scripts/git-hooks")
        for enabled in (False, True):
            if enabled:
                self.git("config", "octo.cleanupMerged", "true")
            self.git("update-ref", "refs/heads/main", self.old, self.main_oid)
            with patch.dict(os.environ, {"SKIP_HOOKS": "0"}):
                self.git("merge", "--ff-only", "origin/main")
            self.assertEqual("fix/landed" in self.branches(), not enabled)

    def test_batch_preserves_unmerged_non_topic_and_custom_settings(self):
        self.git("branch", "--track", "fix/open", "origin/fix/open")
        for name in ("master", "release/stable", "fix/hold", "feat/custom", "docs/已合并"):
            self.git("branch", "--no-track", name, self.old)
        self.git("config", "branch.fix/hold.description", "keep")
        self.git("branch", "--set-upstream-to=origin/fix/open", "feat/custom")
        self.git("symbolic-ref", "refs/heads/fix/alias", "refs/heads/feat/custom")
        output = self.run_finish(*self.batch())
        self.assertIn("未合入", output)
        self.assertIn("符号引用", output)
        self.assertIn("自定义", output)
        self.assertEqual(self.branches(), {
            "main", "master", "release/stable", "fix/hold", "feat/custom", "fix/alias", "fix/open",
        })
        self.assertEqual(self.git("config", "branch.fix/hold.description"), "keep")
        self.assertEqual(self.git("config", "branch.feat/custom.merge"), "refs/heads/fix/open")
        self.assertIn("已清理 0 个", self.run_finish(*self.batch()))

    def test_batch_requires_preview_of_the_same_tips(self):
        args = self.batch()
        self.git("update-ref", "refs/heads/fix/landed", self.old, self.tip)
        self.assertIn("重新预览", self.run_finish(*args, status=1))
        self.assertIn("fix/landed", self.branches())
        args = self.batch()
        self.git("branch", "fix/extra", self.tip)
        self.assertIn("重新预览", self.run_finish(*args, status=1))
        self.assertEqual(self.branches(), {"main", "fix/landed", "fix/extra"})

    def test_batch_handles_packed_refs_without_per_branch_ancestry_calls(self):
        # Real migration batches can leave hundreds of local topic branches.
        payload = "".join(f"create refs/heads/feat/import-{i} {self.tip}\n" for i in range(164))
        subprocess.run(["git", "update-ref", "--stdin"], cwd=self.repo, input=payload.encode(), check=True)
        self.git("pack-refs", "--all")
        args = self.batch()
        with patch.object(finish, "git", wraps=finish.git) as run:
            self.assertIn("已清理 165 个", self.run_finish(*args))
        self.assertEqual(self.branches(), {"main"})
        scans = [c for c in run.call_args_list if any(s.startswith("--merged=") for s in c.args)]
        self.assertEqual(len(scans), 1)
        self.assertEqual(self.git("rev-parse", "origin/fix/landed"), self.tip)

    def test_rejects_moved_head_even_if_both_commits_are_merged(self):
        self.git("update-ref", "refs/heads/fix/landed", self.old, self.tip)
        self.assertIn("提交号", self.run_finish(*self.single, status=1))
        self.assertEqual(self.git("rev-parse", "fix/landed"), self.old)

    def test_ref_transaction_aborts_entire_batch_if_oid_changes_after_scan(self):
        self.git("branch", "docs/also-ready", self.old)
        with contextlib.redirect_stdout(io.StringIO()):
            base, selected = finish.inventory(apply=True)
        self.git("update-ref", "refs/heads/fix/landed", self.old, self.tip)
        with self.assertRaises(RuntimeError):
            finish.retire(base, selected)
        self.assertEqual(self.branches(), {"main", "docs/also-ready", "fix/landed"})
        self.assertEqual(self.git("config", "branch.fix/landed.remote"), "origin")

    def test_origin_tracking_ref_cannot_change_during_cleanup(self):
        with contextlib.redirect_stdout(io.StringIO()):
            base, selected = finish.inventory(apply=True)
        self.git("update-ref", "refs/remotes/origin/main", self.old, self.main_oid)
        with self.assertRaises(RuntimeError):
            finish.retire(base, selected)
        self.assertEqual(self.git("rev-parse", "fix/landed"), self.tip)

    def test_recreation_after_delete_keeps_new_tracking_config(self):
        original = finish.prepared

        @contextlib.contextmanager
        def recreate(commands):
            with original(commands):
                yield
            self.git("branch", "--track", "fix/landed", "origin/fix/landed")

        with patch.object(finish, "prepared", recreate):
            self.assertIn("跟踪配置", self.run_finish(*self.single, status=1))
        self.assertEqual(self.git("rev-parse", "fix/landed"), self.tip)
        self.assertEqual(self.git("config", "branch.fix/landed.merge"), "refs/heads/fix/landed")

    def test_baseline_must_be_local_remote_and_current_main(self):
        self.git("switch", "-q", "fix/landed")
        self.assertIn("工作树占用", self.run_finish("--branch", "fix/landed", status=1))
        self.assertIn("切换到 main", self.run_finish(*self.single, status=1))
        self.git("switch", "-q", "main")
        git(self.remote, "update-ref", "refs/heads/main", self.old, self.main_oid)
        self.assertIn("远端 main 已变化", self.run_finish(*self.single, status=1))
        self.git("update-ref", "refs/remotes/origin/main", self.old, self.main_oid)
        self.assertIn("快进", self.run_finish(*self.single, status=1))
        self.git("update-ref", "-d", "refs/remotes/origin/main", self.old)
        self.assertIn("fetch", self.run_finish(*self.single, status=1))
        self.assertEqual(self.git("rev-parse", "fix/landed"), self.tip)

    def locked_area(self):
        # Simulate a locked linked checkout on an unplugged drive.
        wt = self.repo / ".git" / "worktrees" / "unavailable"
        wt.mkdir(parents=True)
        (wt / "gitdir").write_text(str(self.repo.parent / "missing" / ".git"), encoding="utf-8")
        (wt / "commondir").write_text("../..", encoding="ascii")
        (wt / "HEAD").write_text("ref: refs/heads/fix/landed\n", encoding="ascii")
        (wt / "locked").write_text("keep", encoding="ascii")
        return wt

    def test_locked_worktree_and_new_occupancy_between_scan_and_apply(self):
        with contextlib.redirect_stdout(io.StringIO()):
            base, selected = finish.inventory(apply=True)
        wt = self.locked_area()
        self.assertIn("工作树占用", self.run_finish(*self.single, status=1))
        with self.assertRaises(RuntimeError):
            finish.retire(base, selected)
        self.assertEqual(self.git("rev-parse", "fix/landed"), self.tip)
        self.assertEqual((wt / "locked").read_text(), "keep")

    def linked(self):
        path = self.repo.parent / "linked area"
        self.git("worktree", "add", "-q", str(path), "fix/landed")
        return path, [*self.single[:-1], "--worktree", str(path)]

    def test_worktree_explicit_idle_confirmation_and_exact_tip(self):
        path, args = self.linked()
        self.assertIn("同时移除", self.run_finish(*args))
        self.assertIn("工作树占用", self.run_finish(*self.single, status=1))
        with self.assertRaises(SystemExit), contextlib.redirect_stderr(io.StringIO()):
            finish.main([*args, "--apply"])
        apply = [*args, "--apply", "--confirm-idle"]
        self.assertIn("提交号", self.run_finish(*[self.old if x == self.tip else x for x in apply], status=1))
        self.assertTrue(path.is_dir())
        self.assertIn("已移除指定工作树", self.run_finish(*apply))
        self.assertFalse(path.exists())
        self.assertEqual(self.branches(), {"main"})

    def test_worktree_preserves_lock_current_local_and_ignored_files(self):
        path, args = self.linked()
        apply = [*args, "--apply", "--confirm-idle"]
        self.git("worktree", "lock", str(path))
        self.assertIn("锁定", self.run_finish(*apply, status=1))
        self.git("worktree", "unlock", str(path))
        with patch.object(Path, "cwd", return_value=path):
            self.assertIn("当前", self.run_finish(*apply, status=1))
        self.run_finish(*[str(self.repo) if x == str(path) else x for x in apply], status=1)
        (self.repo / ".git/info/exclude").write_text("private/\n", encoding="ascii")
        local = path / "private" / "memo"
        local.parent.mkdir()
        local.write_text("keep ignored notes", encoding="ascii")
        self.assertIn("忽略文件", self.run_finish(*apply, status=1))
        self.assertEqual(local.read_text(), "keep ignored notes")
        self.assertIn("fix/landed", self.branches())

    def test_worktree_rechecks_local_files_while_refs_locked(self):
        path, args = self.linked()
        with contextlib.redirect_stdout(io.StringIO()):
            base, entries = finish.inventory("fix/landed", self.tip, worktree=path)
        local = path / "memo"
        local.write_text("keep", encoding="ascii")
        with self.assertRaisesRegex(RuntimeError, "本地资料"):
            finish.retire(base, entries, path)
        git(path, "add", "memo")
        self.run_finish(*args, "--apply", "--confirm-idle", status=1)
        self.assertEqual(local.read_text(), "keep")
        self.assertIn("fix/landed", self.branches())

    def test_detached_rebase_and_bisect_keep_reserved_branches(self):
        wt = self.locked_area()
        (wt / "HEAD").write_text(self.old + "\n", encoding="ascii")
        for operation, value in [
            ("BISECT_START", "fix/landed"),
            ("rebase-apply/head-name", "refs/heads/fix/landed"),
            ("rebase-merge/head-name", "refs/heads/fix/landed"),
            ("rebase-merge/update-refs", f"refs/heads/fix/landed\n{self.old}\n{self.tip}"),
        ]:
            with self.subTest(operation=operation):
                path = wt / operation
                path.parent.mkdir(exist_ok=True)
                path.write_text(value + "\n", encoding="ascii")
                self.assertIn("工作树占用", self.run_finish(*self.single, status=1))
                path.unlink()
        self.assertEqual(self.git("rev-parse", "fix/landed"), self.tip)


if __name__ == "__main__":
    unittest.main()
