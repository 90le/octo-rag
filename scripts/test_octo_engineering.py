"""Exercise offline dispatch and Git archive modes."""
from __future__ import annotations

import contextlib, io, json, os, stat, subprocess, sys, tarfile, tempfile, unittest
from pathlib import Path
from unittest.mock import patch

if __package__: from . import octo, octo_modes
else: import octo, octo_modes


class EntryTests(unittest.TestCase):
    def test_help_guards_and_dispatch(self):
        buf = io.StringIO()
        with contextlib.redirect_stdout(buf), patch.object(subprocess, "run") as run:
            self.assertEqual(octo.main([]), 0); run.assert_not_called()
        self.assertIn("context", buf.getvalue())
        for bad in (["brand", "check", "--w"], ["brand", "check", "--write"], ["cleanup", "preview", "--apply"]):
            with self.assertRaises(SystemExit), contextlib.redirect_stderr(io.StringIO()): octo.main(bad)
        for args, script, opts in (
            (["impact", "a.go", "--json"], "ai_context.py", ["--impact", "a.go", "--json"]),
            (["context", "--task", "T0001"], "ai_context.py", ["--handoff", "--task", "T0001"]),
            (["brand", "fix"], "octo_brand.py", ["--base", "origin/main", "--write"]),
            (["cleanup", "preview"], "octo_finish.py", ["--all-merged"]),
            (["verify", "--json"], "ai_verify.py", ["--json"]),
            (["product", "check", "--json"], "octo_modules.py", ["--json"]),
        ):
            with patch.object(subprocess, "run") as run:
                run.return_value.returncode = 19
                self.assertEqual(octo.main(args), 19)
                run.assert_called_once_with([sys.executable, str(octo.ROOT / "scripts" / script), *opts], cwd=octo.ROOT)


class ModeTests(unittest.TestCase):
    def test_tree_and_unpack_masks(self):
        modes = {p: 0o755 for p in octo_modes.EXECUTABLES | octo_modes.RESOURCES}
        self.assertFalse(octo_modes.check_tree(modes))
        modes["scripts/docker-entrypoint.sh"] = 0o644; del modes["docreader/__main__.py"]
        self.assertEqual(len(octo_modes.check_tree(modes)), 2)
        m2 = {"app/bin": 0o755, "app/policy.xml": 0o644}
        for mask, fails in ((0o022, 0), (0o077, 3)):
            lookup = lambda p: os.stat_result(((stat.S_IFDIR | 0o755 if p.name == "app" else stat.S_IFREG | m2[p.as_posix()]) & ~mask,) + (0,) * 9)
            with patch.object(Path, "lstat", lookup): self.assertEqual(len(octo_modes.check_unpacked(Path("."), m2)), fails)
        with patch.object(Path, "lstat", return_value=os.stat_result((stat.S_IFLNK,) + (0,) * 9)) as lookup:
            self.assertEqual(len(octo_modes.check_unpacked(Path("."), m2)), 1); lookup.assert_called_once()

    def test_export_uses_commit(self):
        clean_env = {k: v for k, v in os.environ.items() if not k.startswith("GIT_")}
        with tempfile.TemporaryDirectory() as d, patch.object(octo_modes, "ROOT", Path(d)), patch.dict(os.environ, clean_env, clear=True):
            root = Path(d); octo_modes.git("init", "-q"); octo_modes.git("config", "tar.umask", "0077")
            (root / "entry").write_bytes(b"run"); octo_modes.git("add", "--chmod=+x", "entry")
            octo_modes.git("-c", "user.name=t", "-c", "user.email=t@e.invalid", "-c", "commit.gpgSign=false", "-c", "core.hooksPath=none", "commit", "-qm", "t")
            sha, modes = octo_modes.tree_modes("HEAD"); target = root / "export.tar"; octo_modes.export_tree(sha, target)
            with tarfile.open(target) as tar: self.assertEqual({i.name: i.mode for i in tar}, modes)


if __name__ == "__main__": unittest.main()
