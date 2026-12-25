#!/usr/bin/env python3
"""Checks for named P0 evidence, independent of any Go installation."""
import json, os, subprocess, unittest
from unittest.mock import patch

if __package__: from . import octo_acceptance as gate
else: import octo_acceptance as gate

SUITE = {"example": {"TestScope": ("revoked",)}}


def evidence(parent="pass", child="pass", package="pass"):
    for action, name in [("run", "TestScope"), ("run", "TestScope/revoked"), (child, "TestScope/revoked"), (parent, "TestScope"), (package, "")]:
        yield json.dumps({"Action": action, "Package": f"{gate.MODULE}/example", "Test": name})


class AcceptanceTests(unittest.TestCase):
    def test_requires_parent_child_and_package(self):
        lines = list(evidence())
        self.assertEqual(gate.check_events(lines, SUITE, 0), [])
        for i in range(len(lines)): self.assertTrue(gate.check_events(lines[:i] + lines[i + 1:], SUITE, 0))
        for bad in (evidence(child="skip"), evidence(child="fail"), evidence(parent="fail"), evidence(package="fail"), evidence(parent="skip")):
            self.assertTrue(gate.check_events(bad, SUITE, 0))
        self.assertTrue(gate.check_events(evidence(), SUITE, 1))
        self.assertTrue(gate.check_events([*lines, '{"Action":', json.dumps({"Action": "skip", "Package": f"{gate.MODULE}/example", "Test": "TestScope/extra"})], SUITE, 0))

    def test_env_isolation_and_command(self):
        with patch.dict(os.environ, {"DATABASE_URL": "forbidden", "GOFLAGS": "-overlay=other.json"}): env = gate.isolated_env()
        self.assertNotIn("DATABASE_URL", env); self.assertNotIn("overlay", env["GOFLAGS"]); self.assertEqual(env["GOPROXY"], "off")
        cmd = gate.command("go", 15, SUITE)
        self.assertEqual(cmd[-2:], ["^(TestScope)$", "./example"]); self.assertIn("-count=1", cmd)
        with patch.object(gate.shutil, "which", return_value="pwsh"): self.assertEqual(gate.command("go-cgo.ps1", 60, SUITE)[:4], ["pwsh", "-NoProfile", "-NonInteractive", "-File"])
        with patch.object(gate.subprocess, "run", side_effect=subprocess.TimeoutExpired("go", 1)), patch("sys.stderr"): self.assertEqual(gate.main([]), 1)

    def test_turn_matrix_and_full_plan(self):
        matrix = gate.turn_scenarios()
        for pkg, tests in matrix.items():
            for name, subtests in tests.items(): self.assertEqual(gate.SCENARIOS[pkg][name], subtests)
        for pkg, name, cnt in (("internal/agent", "TestDocumentOriginKeepsRetrievedAnswer", 32), ("internal/agent", "TestExplicitProofRequiresEnabledReaderAndProvenance", 24), ("internal/im", "TestOctoArtifactRestartSavedOriginals", 29), ("internal/im/octo", "TestOctoHistoryTurnReplay", 4)):
            self.assertEqual(len(set(matrix[pkg][name])), cnt)
        events = [{"Action": a, "Package": p, "Test": n} for p, n in sorted(gate.expected_cases(gate.SCENARIOS)) for a in ("run", "pass")]
        events.extend({"Action": "pass", "Package": f"{gate.MODULE}/{p}"} for p in gate.SCENARIOS)
        events.append({"Action": "output", "Output": "private fixture log"})
        proc = subprocess.CompletedProcess([], 0, stdout=b"", stderr=b"")
        with patch.object(gate.subprocess, "run", return_value=proc), patch("sys.stderr") as err, patch("sys.stdout") as out:
            for expected in (0, 1):
                proc.stdout = "\n".join(json.dumps(e) for e in events).encode()
                self.assertEqual(gate.main([]), expected)
                events.pop(1)
            for stream in (out, err):
                self.assertNotIn("private fixture log", str(stream.mock_calls))


if __name__ == "__main__": unittest.main()
