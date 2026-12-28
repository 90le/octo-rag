#!/usr/bin/env python3
"""Unit tests for scripts/check_semantic_ratchet.py."""
from __future__ import annotations

import contextlib, io, tempfile, unittest
from pathlib import Path

if __package__:
    from . import check_semantic_ratchet as ratchet
else:
    import check_semantic_ratchet as ratchet


def _write(root: Path, rel: str, content: str) -> None:
    p = root / rel
    p.parent.mkdir(parents=True, exist_ok=True)
    p.write_text(content, encoding="utf-8")


class SemanticRatchetTests(unittest.TestCase):
    def test_real_repository_passes(self):
        self.assertEqual(ratchet.check_repo(ratchet.ROOT), [])
        with contextlib.redirect_stdout(io.StringIO()):
            self.assertEqual(ratchet.main(["--root", str(ratchet.ROOT)]), 0)

    def test_synthetic_intent_regexp_fails(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            _write(
                root,
                "internal/octointegration/relay_route.go",
                'package octointegration\nimport "regexp"\nvar badIntent = regexp.MustCompile("转给专家")\n',
            )
            _write(
                root,
                "internal/im/octo/relay_evidence.go",
                'package octo\nimport "regexp"\nfunc f() { _, _ = regexp.Compile("stop") }\n',
            )
            _write(
                root,
                "internal/types/ok_test.go",
                'package types\nimport "regexp"\nvar testOnly = regexp.MustCompile("x")\n// regexp.MustCompile("ignored")\n',
            )
            _write(
                root,
                "internal/types/comment_only.go",
                'package types\n// var c = regexp.MustCompile("comment")\n',
            )
            findings = ratchet.check_repo(root)
            self.assertEqual(
                findings,
                [
                    "internal/im/octo/relay_evidence.go:3: disallowed regexp compile (<inline>)",
                    "internal/octointegration/relay_route.go:3: disallowed regexp compile (badIntent)",
                ],
            )
            with contextlib.redirect_stdout(io.StringIO()):
                self.assertEqual(ratchet.main(["--root", str(root)]), 1)

    def test_evasion_vectors_alias_dot_multiline_and_typed_const(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            _write(root, "internal/octointegration/alias.go", 'package octointegration\nimport re "regexp"\nvar badAlias = re.MustCompile("intent")\n')
            _write(root, "internal/im/dot.go", 'package im\nimport (\n\t. "regexp"\n)\nvar badDot = MustCompile("intent")\n')
            _write(root, "internal/im/octo/multiline.go", 'package octo\nimport "regexp"\nvar badMulti = regexp.\n\tMustCompile("intent")\n')
            _write(root, "internal/agent/tools/member_delegate.go", "package tools\nconst maxExternalAssignBatch int = 3\nfunc f() { maxExternalAssignBatch := 3; _ = 1 }\n")
            findings = ratchet.check_repo(root)
            self.assertEqual(
                findings,
                [
                    "internal/agent/tools/member_delegate.go:2: forbidden legacy symbol/constant 'maxExternalAssignBatch'",
                    "internal/agent/tools/member_delegate.go:3: forbidden legacy symbol/constant 'maxExternalAssignBatch'",
                    "internal/im/dot.go:5: disallowed regexp compile (badDot)",
                    "internal/im/octo/multiline.go:3: disallowed regexp compile (badMulti)",
                    "internal/octointegration/alias.go:3: disallowed regexp compile (badAlias)",
                ],
            )

    def test_agent_and_evidence_reject_new_calls(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            _write(root, "internal/agent/sub/router.go",
                   'package sub\nimport rx "regexp"\nvar route = rx.\n MustCompilePOSIX("intent")\n')
            _write(root, "internal/answerevidence/intent.go",
                   'package answerevidence\nimport . `regexp`\nfunc f() { _, _ = MatchString("intent", q) }\n')
            _write(root, "internal/agent/tools/fixture_test.go",
                   'package tools\nimport "regexp"\nvar fixture = regexp.MustCompile("test")\n')
            findings = ratchet.check_repo(root)
            self.assertEqual(len(findings), 2)
            self.assertIn("internal/agent/sub/router.go:3:", findings[0])
            self.assertIn("internal/answerevidence/intent.go:3:", findings[1])

    def test_structural_snapshots_do_not_allow_reuse(self):
        for rel in ("internal/answerevidence/contract.go", "internal/agent/tools/shell_exec.go",
                    "internal/agent/compaction/overflow.go"):
            with self.subTest(rel=rel):
                raw = (ratchet.ROOT / rel).read_text(encoding="utf-8")
                check = lambda src: ratchet.check_go_file(rel, src, True)
                self.assertEqual(check(raw + '\n// regexp.MustCompile("ignored")'), [])
                self.assertTrue(check(raw.replace('regexp.MustCompile(', 'regexp.MustCompile("intent" + ', 1)))
                self.assertTrue(check(raw + '\nvar _ = regexp.MustCompile("intent")'))

    def test_snapshot_pins_source_extensions_without_changing_calls(self):
        rel = "internal/answerevidence/document_lookup.go"
        raw = (ratchet.ROOT / rel).read_text(encoding="utf-8")
        self.assertEqual(ratchet.check_go_file(rel, raw, True), [])
        changed = raw.replace('const sourceExtensions = "', 'const sourceExtensions = "intent|', 1)
        self.assertNotEqual(raw, changed)
        self.assertTrue(ratchet.check_go_file(rel, changed, True))

    def test_pattern_dependencies_follow_package_initializers_only(self):
        raw = '''package example
const (
    prefix string = "a" +
        "b"
    unrelated = "ignored"
)
var pattern = prefix + "unrelated"
func local() { var prefix = "shadow" }
'''
        code = ratchet.strip_go_comments(raw)
        masked = ratchet.strip_go_comments(raw, mask_strings=True)
        self.assertEqual(ratchet._pattern_definitions(code, masked, {"pattern"}), [
            'const prefix string = "a" +\n        "b"',
            'var pattern = prefix + "unrelated"',
        ])

    def test_forbidden_legacy_symbols_fail(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            _write(root, "internal/im/octo/relay_fixed.go", "package octo\nvar _ = stopRelayFollowup\n")
            _write(root, "internal/im/plan.go", "package im\nfunc octoTeamIntentFor() {}\n")
            _write(root, "internal/types/turn.go", "package types\nvar teamOptOut = 1\nvar forbidProduct = 2\nvar forbidForwarding = 3\n")
            _write(root, "internal/agent/tools/member_delegate.go", "package tools\nconst maxExternalAssignBatch = 3\n")
            findings = ratchet.check_repo(root)
            self.assertEqual(len(findings), 6)
            for sym in ("stopRelayFollowup", "octoTeamIntentFor", "teamOptOut", "forbidProduct", "forbidForwarding", "maxExternalAssignBatch"):
                self.assertTrue(any(sym in item for item in findings), f"missing {sym} in {findings}")

    def test_explicit_strategy_regression_fails(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            _write(
                root,
                "frontend/src/utils/collaborationSummary.ts",
                "export const policyStrategies = ['inherit', 'explicit', 'auto'] as const\n",
            )
            _write(
                root,
                "internal/octointegration/expert_policy.go",
                'package octointegration\nfunc Normalize(s string) string { if s == "explicit" { return "auto" }; return s }\n'
                'func (p expertPolicyView) valid(kind string) bool {\n\tswitch p.Strategy {\n\tcase "explicit":\n\t\treturn true\n\t}\n\treturn false\n}\n',
            )
            findings = ratchet.check_repo(root)
            self.assertEqual(
                findings,
                [
                    "frontend/src/utils/collaborationSummary.ts:1: 'explicit' reintroduced in policyStrategies",
                    'internal/octointegration/expert_policy.go:5: "explicit" reintroduced in valid()',
                ],
            )
            _write(
                root,
                "frontend/src/utils/collaborationSummary.ts",
                "export const policyStrategies = ['inherit', 'auto', 'local_first', 'joint', 'local_only'] as const\n"
                "const accepted = [...policyStrategies, 'explicit']\n",
            )
            _write(
                root,
                "internal/octointegration/expert_policy.go",
                'package octointegration\nfunc Normalize(s string) string { if s == "explicit" { return "auto" }; return s }\n'
                'func (p expertPolicyView) valid(kind string) bool { return p.Strategy == "auto" }\n',
            )
            self.assertEqual(ratchet.check_repo(root), [])


if __name__ == "__main__":
    unittest.main()
