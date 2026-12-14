"""Read-only checks. Historical integration cases need full local Git objects."""
import os
from pathlib import Path
import subprocess
import sys
import unittest
from unittest.mock import patch

sys.path.insert(0, str(Path(__file__).resolve().parent))
import octo_replay as replay


class ReplayUnit(unittest.TestCase):
    def test_reject_partial_edit_and_mixed_migrations(self):
        paths = [f"A\tmigrations/{db}/000007_scope.{action}.sql"
                 for db in ("sqlite", "versioned") for action in ("up", "down")]
        self.assertEqual(len(replay.pair(paths)), 4)
        for invalid in (paths[:-1], paths + paths, ["M" + paths[0][1:]] + paths[1:],
                        [paths[0].replace("scope", "other")] + paths[1:],
                        [paths[0].replace("000007", "000008")] + paths[1:]):
            with self.subTest(invalid=invalid), self.assertRaises(ValueError):
                replay.pair(invalid)

    def test_duplicate_skip_and_omission_are_distinct(self):
        rows = [{"sha": sha, "status": status} for sha, status in
                (("a", "excluded"), ("b", "planned"), ("b", "review"), ("c", "partial"))]
        findings = replay.check_inventory({"a", "b", "d"}, rows)
        self.assertEqual(findings, dict(missing=["d"], duplicates=["b"], unexpected=["c"], wrong_skip=["a"]))

    def test_unknown_preview_is_not_clean(self):
        with patch.object(replay.touch, "report", return_value={"counts": {"unknown": 1}}):
            with self.assertRaises(ValueError):
                replay.preview(replay.LOCAL, [replay.DEFAULTS])


@unittest.skipUnless(os.environ.get("OCTO_REPLAY_HISTORY") == "1", "requires pinned upstream and Octo objects")
class HistoricalReplay(unittest.TestCase):
    def test_historical_windows_and_no_workspace_writes(self):
        def status():
            return subprocess.check_output(["git", "--no-optional-locks", "status", "--porcelain=v1", "-z"])

        before = status()
        report = replay.replay(replay.port.DEFAULT_LEDGER)
        self.assertTrue(report["repeat_identical"])
        self.assertEqual(report["second_migration_files"], 0)
        self.assertEqual(report["wiki"]["fewer_distinct_paths"], 4)
        self.assertEqual(status(), before)

    def test_both_collision_numbers_and_existing_pair(self):
        first = replay.migration(replay.DEFAULTS, replay.V101)
        for db, source, target in (("versioned", "000134", "000167"), ("sqlite", "000051", "000083")):
            self.assertEqual(first["mapping"][db], dict(source=source, target=target, occupied=True, present=False))
            for action in ("up", "down"):
                path = f"migrations/{db}/{target}_tenant_default_settings.{action}.sql"
                self.assertIn(replay.DEFAULTS, first["additions"][path].splitlines()[0])
        self.assertFalse(replay.migration(replay.DEFAULTS, replay.IMPORTED)["additions"])

    def test_same_name_different_body_requires_review(self):
        original = replay.gap.git

        def drift(*args):
            contents = original(*args)
            if args[0] == "show" and args[1].startswith(replay.IMPORTED + ":"):
                return contents + "ALTER TABLE unrelated ADD COLUMN extra TEXT;"
            return contents

        with patch.object(replay.gap, "git", side_effect=drift), self.assertRaisesRegex(ValueError, "同名"):
            replay.migration(replay.DEFAULTS, replay.IMPORTED)


if __name__ == "__main__":
    unittest.main()
