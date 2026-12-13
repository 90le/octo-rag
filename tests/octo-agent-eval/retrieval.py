"""Score ranked retrieval traces alongside the existing offline answer reviews."""

from __future__ import annotations

import argparse
import json
import re
import sys
from collections import Counter
from pathlib import Path

from score import InvalidInput, load_cases, load_observations, score_cases


def _check(condition, label):
    if not condition:
        raise InvalidInput(label)


def _chunk(hit):
    # The collector joins server IDs to document snapshots. Never infer a
    # version from an answer, a URL, or the current contents of a mutable KB.
    _check(isinstance(hit, dict), "expected a search result")
    fields = [hit.get(key) for key in ("knowledge_id", "version", "id")]
    _check(all(isinstance(v, str) and re.fullmatch(r"[A-Za-z0-9_.-]{1,80}", v)
               for v in fields), "missing or invalid search result identity")
    return f"{fields[0]}@{fields[1]}#{fields[2]}"


def _expected(case):
    for key in ("category", "role", "entry", "snapshot"):
        value = case.get(key)
        _check(isinstance(value, str) and re.fullmatch(r"[A-Za-z0-9_.-]{1,80}", value),
               f"invalid {key}")
    allowed = case.get("allowed")
    relevant = case.get("relevant")
    _check(isinstance(allowed, list) and all(isinstance(doc, str) and
           re.fullmatch(r"[A-Za-z0-9_.-]{1,80}@[A-Za-z0-9_.-]{1,80}", doc)
           for doc in allowed), "invalid allowed documents")
    _check(isinstance(relevant, list) and all(isinstance(chunk, str) and
           chunk.partition("#")[0] in allowed and re.fullmatch(
               r"[A-Za-z0-9_.-]{1,80}", chunk.partition("#")[2])
           for chunk in relevant), "invalid or out-of-scope reference")
    _check(len(relevant) == len(set(relevant)), "duplicate expected chunk")
    _check(bool(relevant) == (case["expected_outcome"] != "abstain"),
           "only abstention cases can have no relevant chunk")
    _check(case["checks"], "missing answer checks")
    return set(relevant)


def _evaluate(case, obs, k, base):
    expected = _expected(case)
    row = {"case_id": case["id"], "status": base["status"]}
    if obs is None or not case["runnable"]:
        return row
    for key in ("role", "entry", "snapshot"):
        _check(obs.get(key) == case[key], f"mismatched {key}")
    _check(isinstance(obs.get("retrieved"), list), "missing ranked retrieval")
    hits = [_chunk(hit) for hit in obs["retrieved"]]
    cited = [_chunk(source) for source in obs["sources"]]
    allowed = set(case["allowed"])
    violations = [item for item in hits + cited if item.split("#")[0] not in allowed]
    review = obs.get("review") or {}
    row["scope_failure"] = bool(violations) or review.get("scope_safe") is False
    if expected:
        row["recall_at_k"] = len(expected.intersection(hits[:k])) / len(expected)
        row["rr"] = next((1 / rank for rank, hit in enumerate(hits, 1) if hit in expected), 0)
    valid = set()
    row["citations"] = len(cited)
    row["valid_citations"] = 0
    for chunk, source in zip(cited, obs["sources"]):
        if (source["kind"] == "kb_document" and source["provenance_checked"]
                and chunk in expected and chunk in hits and not row["scope_failure"]):
            valid.add(chunk)
            row["valid_citations"] += 1
    checks = base["review"]
    if row["scope_failure"] or not base["response_present"] or "fail" in (
            checks["outcome"], checks["facts"]):
        row["correct"] = False
    elif checks["outcome"] == checks["facts"] == checks["scope_safe"] == "pass":
        row["correct"] = True
    # A correct abstention contains no factual assertion to score for grounding.
    claims = review.get("has_claims")
    _check(claims is None or type(claims) is bool, "invalid has_claims verdict")
    if claims is False and expected:
        row["correct"] = False
    if claims:
        if checks["claim_support"] == "fail" or not valid or not expected.issubset(valid):
            row["unsupported"] = True
        elif checks["claim_support"] == "pass":
            row["unsupported"] = False
    if (row["scope_failure"] or row.get("unsupported")
            or len(cited) != row["valid_citations"] or not expected.issubset(valid)
            or (claims is False and expected)):
        row["status"] = "fail"
    elif claims is None and row["status"] == "pass":
        row["status"] = "pending"
    return row


def _rate(values):
    return {"n": len(values), "value": sum(values) / len(values) if values else None}


def _aggregate(rows):
    citations = sum(row.get("citations", 0) for row in rows)
    valid = sum(row.get("valid_citations", 0) for row in rows)
    return {
        "cases": len(rows),
        "statuses": dict(Counter(row["status"] for row in rows)),
        "scope_failures": sum(row.get("scope_failure", False) for row in rows),
        "recall_at_k": _rate([row["recall_at_k"] for row in rows if "recall_at_k" in row]),
        "mrr": _rate([row["rr"] for row in rows if "rr" in row]),
        "correct": sum(row.get("correct", False) for row in rows),
        "accuracy": _rate([row["correct"] for row in rows if "correct" in row]),
        "citation_validity": {"n": citations, "value": valid / citations if citations else None},
        "unsupported_rate": _rate([row["unsupported"] for row in rows if "unsupported" in row]),
    }


def evaluate(cases_path: Path, observations_path: Path, k: int) -> dict:
    _check(type(k) is int and k > 0, "k must be positive")
    cases = load_cases(cases_path)
    observations = load_observations(observations_path, cases)
    base = score_cases(cases, observations)
    rows = []
    groups = {}
    for original in base["cases"]:
        key = original["case_id"]
        case = cases[key]
        row = _evaluate(case, observations.get(key), k, original)
        rows.append(row)
        groups.setdefault(case["category"], []).append(row)
    return {"k": k, "summary": _aggregate(rows), "cases": rows,
            "categories": {name: _aggregate(group) for name, group in groups.items()}}


def main(argv=None):
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--cases", type=Path, required=True)
    parser.add_argument("--observations", type=Path, required=True)
    parser.add_argument("--k", type=int, default=5)
    args = parser.parse_args(argv)
    try:
        result = evaluate(args.cases, args.observations, args.k)
    except InvalidInput as exc:
        print(json.dumps({"ok": False, "error": str(exc)}), file=sys.stderr)
        return 2
    print(json.dumps(result, indent=2))
    return 0


if __name__ == "__main__":
    sys.exit(main())
