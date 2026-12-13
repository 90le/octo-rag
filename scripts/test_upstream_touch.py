#!/usr/bin/env python3
"""Offline three-way checks against a throwaway fork and real cherry-picks."""

import json
import os
from pathlib import Path
import shutil
import subprocess
import sys
import tempfile
from types import SimpleNamespace
import unittest
from unittest.mock import patch

sys.path.insert(0, str(Path(__file__).resolve().parent))
import upstream_touch as touch  # noqa: E402


class UpstreamPreview(unittest.TestCase):
    @classmethod
    def run_cmd(cls, *args, cwd=None, check=True, stdin=None):
        return subprocess.run(
            args, cwd=cwd or cls.repo, env=cls.env, input=stdin, encoding="utf-8",
            capture_output=True, check=check,
        )

    @classmethod
    def git(cls, *args, cwd=None):
        return cls.run_cmd("git", *args, cwd=cwd).stdout.strip()

    @classmethod
    def commit(cls, subject, files):
        for name, contents in files.items():
            dest = cls.repo / name
            if contents is None:
                dest.unlink()
            else:
                dest.parent.mkdir(exist_ok=True, parents=True)
                dest.write_bytes((contents + "\n").encode("utf-8"))
        cls.git("add", "--all")
        cls.git("commit", "--quiet", "--allow-empty", "-m", subject)
        return cls.git("rev-parse", "HEAD")

    @classmethod
    def setUpClass(cls):
        tmp = tempfile.TemporaryDirectory()
        cls.addClassCleanup(tmp.cleanup)
        cls.repo = Path(tmp.name) / "预演 仓库"
        cls.repo.mkdir()
        # Hooks can export GIT_DIR, the index, and other checkout settings.
        cls.env = {k: v for k, v in os.environ.items() if not k.startswith("GIT_")}
        cls.env.pop("PYTHONDONTWRITEBYTECODE", None)
        cls.env.update(
            GIT_CONFIG_NOSYSTEM="1", GIT_CONFIG_GLOBAL=os.devnull, GIT_OPTIONAL_LOCKS="0",
            GIT_AUTHOR_NAME="Fixture", GIT_AUTHOR_EMAIL="fixture@example.org",
            GIT_COMMITTER_NAME="Fixture", GIT_COMMITTER_EMAIL="fixture@example.org",
            PYTHONUTF8="1",
        )
        cls.git("init", "--quiet", "--template=")
        cls.path = "知识库/索引 整理.go"
        lines = "first\n2\n3\n4\n5\n6\n7\n8\nlast"
        cls.base = cls.commit("fork", {cls.path: "base", "removed.go": "base", "shared.go": lines})
        cls.git("tag", "v0.8.3")
        cls.git("checkout", "-qb", "source")
        cls.conflict = cls.commit("整理索引", {
            cls.path: "upstream", "removed.go": "modified", "frontend/index.html": "upstream",
            "migrations/sqlite/000099_sample.sql": "schema", ".github/workflows/build.yml": "ci",
            "AGENTS.md": "rules", "scripts/docker-entrypoint.sh": "entry",
        })
        # These later picks must not see the earlier conflict. shared.go is
        # touched by both sides, but in cleanly separated hunks.
        cls.clean = cls.commit("clean", {"shared.go": lines.replace("first", "upstream"), "new.go": "new"})
        cls.same = cls.commit("same", {"same.go": "same"})
        cls.empty = cls.commit("empty", {})
        cls.git("checkout", "-qb", "side", cls.base)
        cls.side = cls.commit("extra", {"extra.go": "extra"})
        cls.git("checkout", "-q", "source")
        cls.git("merge", "--quiet", "--no-ff", "side", "-m", "merge")
        cls.multi = cls.git("rev-parse", "HEAD")
        cls.git("checkout", "-qb", "octo", cls.base)
        cls.local = cls.commit("Octo", {
            cls.path: "local", "removed.go": None, "frontend/index.html": "Octo",
            "shared.go": lines.replace("last", "fork"), "same.go": "same",
        })
        cls.head = cls.commit("later", {"new.go": "different"})
        # Run the actual entry point from this checkout. Leave a staged file,
        # unstaged changes and untracked content to detect accidental writes.
        (cls.repo / "new.go").write_text("staged", encoding="utf-8")
        cls.git("add", "new.go")
        (cls.repo / cls.path).write_text("unstaged", encoding="utf-8")
        (cls.repo / "scripts").mkdir()
        for name in ("upstream_touch.py", "check_octo_identity.py"):
            shutil.copyfile(Path(__file__).with_name(name), cls.repo / "scripts" / name)
        cls.script = str(cls.repo / "scripts/upstream_touch.py")
        help_output = cls.run_cmd("git", "merge-tree", "-h", check=False)
        cls.supported = "merge-base" in help_output.stdout + help_output.stderr

    def invoke(self, *args, code=0, stdin=None):
        run = self.run_cmd(sys.executable, self.script, *args, check=False, stdin=stdin)
        self.assertEqual(run.returncode, code, (run.stderr + run.stdout)[:1400])
        return json.loads(run.stdout) if "--json" in args else run.stdout

    def need_merge_tree(self):
        if not self.supported:
            row = self.invoke("--json", "--preview", self.clean, code=2)["revisions"][0]
            self.assertEqual(row["preview"]["status"], "unknown")
            self.skipTest("installed Git lacks merge-tree --merge-base")

    def test_plain_output_and_json_keep_guard_classes_and_paths(self):
        text = self.invoke("--all", self.conflict)
        self.assertIn(self.path, text)
        self.assertIn("上游编号 000099", text)
        self.assertNotIn(self.path, self.invoke("--quiet", self.conflict))
        data = self.invoke("--json", "--quiet", self.conflict[:12])
        self.assertEqual(data["baseline"], self.base)
        self.assertEqual(data["local_tip"], self.head)
        row = data["revisions"][0]
        self.assertNotIn("preview", row)
        self.assertEqual((row["sha"], row["base"], row["subject"]), (self.conflict, self.base, "整理索引"))
        self.assertEqual(row["groups"], {
            "identity": ["frontend/index.html"], "workflow": [".github/workflows/build.yml"],
            "fork-owned": ["AGENTS.md", "scripts/docker-entrypoint.sh"],
            "octo-modified": [self.path], "octo-removed": ["removed.go"],
            "migration": ["migrations/sqlite/000099_sample.sql"],
        })

    def cherry_pick(self, sha):
        # Never run checkout or cherry-pick in the target of the preview.
        with tempfile.TemporaryDirectory() as tmp:
            self.git("init", "--quiet", "--template=", cwd=tmp)
            shutil.copytree(self.repo / ".git/objects", Path(tmp) / ".git/objects", dirs_exist_ok=True)
            self.git("checkout", "--quiet", "--detach", self.local, cwd=tmp)
            pick = self.run_cmd("git", "cherry-pick", "--no-commit", sha, cwd=tmp, check=False)
            if pick.returncode:
                self.assertEqual(pick.returncode, 1, pick.stderr)
                conflicts = self.git("diff", "--name-only", "--diff-filter=U", "-z", cwd=tmp)
                self.assertTrue(conflicts, pick.stderr)
                return "conflict", sorted(conflicts.rstrip("\0").split("\0"))
            same = self.git("write-tree", cwd=tmp) == self.git("rev-parse", "HEAD^{tree}", cwd=tmp)
            return "unchanged" if same else "clean", []

    def test_batch_matches_real_picks_without_writing_any_checkout_or_object(self):
        self.need_merge_tree()

        def snapshot():
            return {p.relative_to(self.repo): p.read_bytes() for p in self.repo.rglob("*") if p.is_file()}

        shas = [self.conflict, self.clean, self.same, self.empty]
        before = snapshot()
        data = self.invoke("--json", "--preview", "--local", "HEAD^", *shas, code=1)
        self.assertEqual(snapshot(), before)
        self.assertEqual(data["local_tip"], self.local)
        self.assertEqual(data["counts"], {"clean": 1, "conflict": 1, "unchanged": 2})
        rows = data["revisions"]
        self.assertEqual([r["sha"] for r in rows], shas)
        for row in rows:
            result = row["preview"]
            self.assertEqual((result["status"], sorted(result["conflicts"])), self.cherry_pick(row["sha"]))
        self.assertEqual(rows[0]["preview"]["conflict_groups"]["identity"], ["frontend/index.html"])
        self.assertEqual(rows[0]["preview"]["conflict_groups"]["octo-modified"], [self.path])
        self.assertEqual(rows[1]["groups"], {"octo-modified": ["shared.go"], "untouched": ["new.go"]})
        self.assertEqual(rows[2]["groups"], {"octo-only": ["same.go"]})
        self.assertEqual(rows[3]["groups"], {})

    def test_single_target_and_independent_ranges_with_the_same_tip(self):
        self.need_merge_tree()
        hit = self.invoke("--json", "--preview", self.clean, code=1)["revisions"][0]
        self.assertEqual(hit["preview"]["conflicts"], ["new.go"])
        clean = self.invoke("--json", "--local", self.local, "--preview", self.clean)["revisions"][0]
        self.assertEqual(clean["preview"]["status"], "clean")
        narrow, wide, same = self.invoke(
            "--json", "--local", self.local, "--preview", f"{self.conflict}..{self.clean}",
            f"v0.8.3..{self.clean}", f"{self.clean}..{self.clean}", code=1,
        )["revisions"]
        self.assertEqual(narrow["preview"], clean["preview"])
        self.assertEqual(wide["base"], self.base)
        self.assertIn(self.path, wide["preview"]["conflicts"])
        self.assertEqual(same["preview"]["status"], "unchanged")
        self.assertEqual(same["groups"], {})

    def test_missing_and_multiple_parents_need_an_explicit_base(self):
        data = self.invoke("--json", "--preview", "v0.8.3", "source", code=2)
        self.assertEqual(data["counts"], {"unknown": 2})
        root, merge = data["revisions"]
        self.assertIn("缺少父提交", root["preview"]["reason"])
        self.assertIn("多父", merge["preview"]["reason"])
        self.assertIsNone(merge["base"])
        self.assertEqual(merge["parents"], [self.empty, self.side])
        self.assertIn(self.path, root["groups"]["octo-modified"])
        self.need_merge_tree()
        mixed = self.invoke("--json", "--preview", "source", self.conflict, self.same, code=2)
        self.assertEqual(mixed["counts"], {"unknown": 1, "conflict": 1, "unchanged": 1})
        row = self.invoke("--json", "--preview", "source^1..source")["revisions"][0]
        self.assertEqual(row["base"], self.empty)
        self.assertEqual(row["groups"], {"untouched": ["extra.go"]})
        self.assertEqual(row["preview"]["status"], "clean")

    def test_unknown_objects_and_invalid_ranges_fail_closed(self):
        for args in [("not-a-ref",), ("--local", "missing", "HEAD"), ("HEAD...source",), ("HEAD..",),
                     ("HEAD\nsource",), ("--baseline", "unknown", "source")]:
            self.assertIn("error", self.invoke("--json", "--preview", *args, code=2))

    def test_stdin_accepts_long_lists_without_an_argv_size_limit(self):
        shas = [self.clean, self.same] * 512
        data = self.invoke("--json", "--stdin", stdin="\n".join(shas))
        self.assertEqual([r["sha"] for r in data["revisions"]], shas)
        self.assertIn("error", self.invoke("--json", "--stdin", stdin="\n", code=2))

    def test_unsupported_git_and_incomplete_output_are_not_clean(self):
        pair = (self.base, self.conflict)
        for answer in [ValueError("unknown option merge-base"), (0, ""), (0, self.head + "\0oops\0")]:
            git = touch.git

            def unsupported(*args, **kwargs):
                if args[0] != "merge-tree":
                    return git(*args, **kwargs)
                if isinstance(answer, Exception):
                    raise answer
                return answer

            with patch.object(touch, "ROOT", self.repo), patch.object(touch, "git", side_effect=unsupported):
                result = touch.preview([pair], self.local, self.head)[pair]
                self.assertEqual(result["status"], "unknown")
                self.assertIn("Git", result["reason"])

    def test_batch_is_deduplicated_but_preserves_request_order(self):
        self.need_merge_tree()
        shas = [self.clean, self.same, self.empty, self.conflict] * 32
        args = SimpleNamespace(revisions=shas, baseline=self.base, local=self.local, preview=True)
        with patch.object(touch, "ROOT", self.repo), patch.object(touch, "git", wraps=touch.git) as calls:
            data = touch.report(args)
        self.assertEqual([r["sha"] for r in data["revisions"]], shas)
        self.assertLessEqual(calls.call_count, 7)
        merges = [call for call in calls.call_args_list if call.args[0] == "merge-tree"]
        self.assertEqual(len(merges), 1)
        self.assertEqual(len(merges[0].kwargs["stdin"].splitlines()), 4)


if __name__ == "__main__":
    unittest.main()
