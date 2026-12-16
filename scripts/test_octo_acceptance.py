#!/usr/bin/env python3
"""Checks for named P0 evidence, independent of any Go installation."""
import json
import os
import subprocess
import unittest
from unittest.mock import patch

if __package__:
    from . import octo_acceptance as gate
else:
    import octo_acceptance as gate


SUITE = {"example": {"TestScope": ("revoked",)}}


def evidence(parent="pass", child="pass", package="pass"):
    for action, name in [
        ("run", "TestScope"), ("run", "TestScope/revoked"), (child, "TestScope/revoked"),
        (parent, "TestScope"), (package, ""),
    ]:
        yield json.dumps({"Action": action, "Package": f"{gate.MODULE}/example", "Test": name})


class AcceptanceTests(unittest.TestCase):
    def test_requires_parent_child_and_package(self):
        lines = list(evidence())
        self.assertEqual(gate.check_events(lines, SUITE, 0), [])
        for index in range(len(lines)):
            with self.subTest(index=index):
                self.assertTrue(gate.check_events(lines[:index] + lines[index + 1:], SUITE, 0))

    def test_top_level_and_child_can_fail_independently(self):
        for lines in (evidence(child="skip"), evidence(child="fail"), evidence(parent="fail"),
                      evidence(package="fail"), evidence(parent="skip")):
            self.assertTrue(gate.check_events(lines, SUITE, 0))
        self.assertTrue(gate.check_events(evidence(), SUITE, 1))

    def test_package_and_name_must_both_match(self):
        sibling = [line.replace("/example", "/wrong") for line in evidence()]
        self.assertTrue(gate.check_events(sibling, SUITE, 0))
        missing = [line.replace("/revoked", "/allowed") for line in evidence()]
        self.assertTrue(gate.check_events(missing, SUITE, 0))

    def test_truncated_input_and_unexpected_skip(self):
        lines = list(evidence())
        for extra in ('{"Action":', '[]', json.dumps({
            "Action": "skip", "Package": f"{gate.MODULE}/example", "Test": "TestScope/extra",
        })):
            self.assertTrue(gate.check_events([*lines, extra], SUITE, 0))

    def test_no_application_env_or_untargeted_tests(self):
        with patch.dict(os.environ, {"DATABASE_URL": "forbidden", "GOFLAGS": "-overlay=other.json"}):
            env = gate.isolated_env()
        self.assertNotIn("DATABASE_URL", env)
        self.assertNotIn("overlay", env["GOFLAGS"])
        self.assertEqual(env["GOPROXY"], "off")
        cmd = gate.command("go", 15, SUITE)
        self.assertEqual(cmd[-2:], ["^(TestScope)$", "./example"])
        self.assertIn("-count=1", cmd)
        self.assertIn("15s", cmd)

    def test_powershell_and_timeout_fail_closed(self):
        with patch.object(gate.shutil, "which", return_value="pwsh"):
            cmd = gate.command("go-cgo.ps1", 60, SUITE)
        self.assertEqual(cmd[:4], ["pwsh", "-NoProfile", "-NonInteractive", "-File"])
        with patch.object(gate.subprocess, "run", side_effect=subprocess.TimeoutExpired("go", 1)), \
                patch("sys.stderr"):
            self.assertEqual(gate.main([]), 1)

    def test_turn_matrix_requires_each_switch_and_restart_combination(self):
        matrix = gate.turn_scenarios()
        for package, tests in matrix.items():
            for name, subtests in tests.items():
                self.assertEqual(gate.SCENARIOS[package][name], subtests)
        for package, name, count in (
            ("internal/agent", "TestDocumentOriginKeepsRetrievedAnswer", 32),
            ("internal/agent", "TestExplicitProofRequiresEnabledReaderAndProvenance", 24),
            ("internal/im", "TestOctoArtifactRestartSavedOriginals", 29),
            ("internal/im/octo", "TestOctoHistoryTurnReplay", 4),
        ):
            self.assertEqual(len(set(matrix[package][name])), count)

    def test_full_plan_checks_every_required_case_and_suppresses_logs(self):
        events = []
        for package, name in sorted(gate.expected_cases(gate.SCENARIOS)):
            for action in ("run", "pass"):
                events.append({"Action": action, "Package": package, "Test": name})
        for package in gate.SCENARIOS:
            events.append({"Action": "pass", "Package": f"{gate.MODULE}/{package}"})
        events.append({"Action": "output", "Output": "private fixture log"})
        process = subprocess.CompletedProcess([], 0, stdout=b"", stderr=b"")
        with patch.object(gate.subprocess, "run", return_value=process), \
                patch("sys.stderr") as err, patch("sys.stdout") as out:
            for result in (0, 1):
                process.stdout = "\n".join(json.dumps(e) for e in events).encode()
                self.assertEqual(gate.main([]), result)
                events.pop(1)
            for stream in (out, err):
                self.assertNotIn("private fixture log", str(stream.mock_calls))


if __name__ == "__main__":
    unittest.main()
