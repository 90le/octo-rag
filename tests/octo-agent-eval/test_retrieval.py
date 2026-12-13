"""Regression checks for the offline retrieval fixtures. No model or network."""

import contextlib
import hashlib
import io
import json
import sys
import tempfile
import unittest
from pathlib import Path

HERE = Path(__file__).resolve().parent
sys.path.insert(0, str(HERE))

from retrieval import InvalidInput, evaluate, main  # noqa: E402


class RetrievalTests(unittest.TestCase):
    def setUp(self):
        self.cases = HERE / "retrieval-cases.jsonl"
        self.demo = HERE / "retrieval-demo.jsonl"
        self.rows = [json.loads(line) for line in self.demo.read_text(encoding="utf-8").splitlines()]
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        self.private = Path(tmp.name) / "private.jsonl"

    def replay(self, rows, k=3):
        self.private.write_text("".join(json.dumps(r) + "\n" for r in rows), encoding="utf-8")
        return evaluate(self.cases, self.private, k)

    def test_snapshot_is_pinned(self):
        for name, digest in {
            "geo": "5d9a7e159e90c0771c2fc7f7a5ff6e997bfb87e8695f1425eeadb604e1339905",
            "media": "f3f91fa18b7d4db8434cbedf7b442dd0f7969477bfd6b19f516d59362945e4a2",
        }.items():
            raw = (HERE / "fixtures" / (name + ".md")).read_text(encoding="utf-8").encode()
            self.assertEqual(hashlib.sha256(raw).hexdigest(), digest)

    def test_bad_version_leak_and_fabrication(self):
        report = evaluate(self.cases, self.demo, 3)
        summary = report["summary"]
        self.assertEqual(summary["statuses"], {"pass": 7, "fail": 3})
        self.assertEqual(summary["scope_failures"], 1)
        self.assertEqual(summary["recall_at_k"], {"n": 6, "value": 5.5 / 6})
        self.assertEqual(summary["mrr"], {"n": 6, "value": 5 / 6})
        self.assertEqual(summary["accuracy"], {"n": 10, "value": 0.7})
        self.assertEqual(summary["citation_validity"], {"n": 8, "value": 0.75})
        self.assertEqual(summary["unsupported_rate"], {"n": 8, "value": 3 / 8})
        self.assertEqual(report["categories"]["no-answer"]["mrr"], {"n": 0, "value": None})
        self.assertEqual(report["categories"]["multi"]["recall_at_k"]["value"], 0.5)
        self.assertEqual(self.replay(self.rows, 4)["summary"]["recall_at_k"]["value"], 1)

    def test_no_review_or_observation_stays_pending(self):
        row = self.rows[1]
        del row["review"]
        report = self.replay([row])
        self.assertEqual(report["summary"]["statuses"], {"pending": 10})
        self.assertEqual(report["summary"]["accuracy"]["n"], 0)
        self.assertIsNone(report["summary"]["unsupported_rate"]["value"])

    def test_empty_results_count_as_zero_and_cannot_back_claim(self):
        row = self.rows[1]
        row["retrieved"] = []
        summary = self.replay([row])["summary"]
        for metric in ("recall_at_k", "mrr", "citation_validity"):
            self.assertEqual(summary[metric], {"n": 1, "value": 0})
        self.assertEqual(summary["unsupported_rate"]["value"], 1)
        self.assertEqual(summary["statuses"]["fail"], 1)

    def test_out_of_scope_results_after_k_and_untrusted_citation(self):
        row = self.rows[1]
        row["retrieved"].append(self.rows[2]["retrieved"][0])
        self.assertEqual(self.replay([row], 1)["summary"]["scope_failures"], 1)
        row["retrieved"].pop()
        row["sources"][0]["provenance_checked"] = False
        self.assertEqual(self.replay([row])["summary"]["citation_validity"]["value"], 0)
        row["sources"][0]["provenance_checked"] = True
        row["sources"][0]["version"] = "2"
        self.assertEqual(self.replay([row])["summary"]["statuses"]["fail"], 1)

    def test_mismatched_inputs_are_invalid(self):
        for field, value in (("snapshot", "new"), ("role", "other"), ("entry", "unknown"),
                             ("retrieved", [{}]), ("retrieved", None)):
            with self.subTest(field=field), self.assertRaises(InvalidInput):
                self.replay([dict(self.rows[0], **{field: value})])
        with self.assertRaises(InvalidInput):
            self.replay(self.rows, 0)

    def test_never_print_private_data(self):
        row = self.rows[1]
        row["answer"] = "PRIVATE_ANSWER"
        row["sources"][0]["url"] = "PRIVATE_URL"
        row["review"]["notes"] = "PRIVATE_NOTES"
        self.replay([row])
        output = io.StringIO()
        with contextlib.redirect_stdout(output):
            self.assertEqual(main(["--cases", self.cases.as_posix(),
                                   "--observations", self.private.as_posix()]), 0)
        self.assertNotIn("PRIVATE", output.getvalue())
