#!/usr/bin/env python3
"""Offline T0003 checks that also work in a shallow CI checkout."""
import unittest
from unittest.mock import patch

if __package__:
    from . import octo_baseline as baseline
else:
    import octo_baseline as baseline


class BaselineTests(unittest.TestCase):
    def test_blob_paths_not_object_count_or_local_files(self):
        data = ("100644 blob abcd     17\ta b\0"
                "100755 blob abcd     17\tnested/tab\tfilename\0"
                "120000 blob cdef      4\tlink\0"
                "160000 commit dcba    -\tmodule\0")
        self.assertEqual({"a b": 17, "nested/tab\tfilename": 17, "link": 4},
                         baseline.tracked_sizes(data))

    def test_direct_and_indirect_ignore_replacements(self):
        text = """
require (
    a v1.0.0 // ordinary comment
    // no module
    b v0.2.0 // indirect
)
replace (
    c => ../c
)
require x v1.2.3
require y v1.2.3 // indirect
exclude unused v1.0.0
"""
        self.assertEqual({"direct": 2, "indirect": 2}, baseline.go_requirements(text))
        self.assertEqual({"direct": 0, "indirect": 0}, baseline.go_requirements("module demo"))

    def test_ci_filters_and_declared_steps(self):
        workflow = """name: app
on:
  pull_request:
    paths:
      - "internal/**"
      - "!internal/demo/**"
jobs:
  verify:
    strategy:
      matrix:
        edition:
          - dev
          - build
    steps:
      - uses: actions/checkout@v6
      - run: |
          echo hello
          - not-an-action
  report:
    steps:
      - name: report
        run: echo done
"""
        flows = {".github/workflows/app.yml": workflow,
                 ".github/workflows/release-lite.yml": workflow,
                 ".github/workflows/push.yml": workflow.replace("pull_request:", "push:")}
        self.assertEqual({"app.yml": 3}, baseline.pr_checks(flows, ["internal/worker.go"]))
        self.assertEqual({}, baseline.pr_checks(flows, ["internal/demo/example.go"]))

    def test_unknown_preview_is_not_clean(self):
        names = {"merge^1": "old", "local": "local", "source": "source", "source^1": "base"}
        with patch.object(baseline.upstream_touch, "resolve_commits", return_value=names), \
                patch.object(baseline, "git", return_value="tree"), \
                patch.object(baseline.upstream_touch, "preview",
                             return_value={("base", "source"): {"status": "unknown"}}):
            with self.assertRaisesRegex(ValueError, "预演"):
                baseline.sample("merge", "local", "source", (), {}, {}, [])

    def test_missing_snapshot_never_falls_back_to_head(self):
        with patch.object(baseline.upstream_touch, "resolve_commits",
                          side_effect=ValueError("missing")) as resolve:
            with self.assertRaisesRegex(ValueError, "missing"):
                baseline.collect("missing")
            resolve.assert_called_once_with(["missing"])


if __name__ == "__main__":
    unittest.main()
