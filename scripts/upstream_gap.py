#!/usr/bin/env python3
"""Report upstream port evidence and candidates for review.

A PR number in release notes or a copied commit message is not proof of a
port. Keep the local commits behind each match so reviewers can inspect
partial adaptations. Even a verified source SHA can refer to just a test.

Usage:
    python3 scripts/upstream_gap.py
    python3 scripts/upstream_gap.py --through REF --local origin/main --list
    python3 scripts/upstream_gap.py --since v0.9.1 --audit --json
"""

import argparse
from collections import Counter, defaultdict
import json
import re
import subprocess
import sys


# The pull request number that ends an upstream subject, as in "… (#6804)".
PR_REF = re.compile(r"#(\d+)\)?\s*$")
PR_MENTION = re.compile(r"(?<![\w./-])(?:Tencent/WeKnora)?#(\d+)\b")

# The commit this fork was cut from. Everything up to it is shared history.
FORK_POINT = "3e22822c1"

# Keep documentation-only changes separate so the code list is easy to skim.
NOISE_PREFIXES = (
    "docs/",
    "website-docs/",
    "CHANGELOG",
    "README",
    "licenses/",
    "frontend/src/i18n/locales/",
)

# Ignore renamed migrations, generated documentation, fixtures and tests when
# checking whether a port touched any implementation files. Scope is deliberately
# narrower than the list of changes that merit review.
SOURCE_SUFFIXES = (
    ".go", ".py", ".rs", ".js", ".ts", ".vue", ".tsx", ".jsx", ".mjs", ".cjs", ".sh", ".proto",
)
TEST_PATH = re.compile(
    r"(?:^|/)(?:tests?|testdata|__tests__|fixtures)/|(?:^|/)test_|(?:_test|\.test|\.spec)\."
)


def git(*args, stdin=None):
    """A failed comparison must not look like a successful, empty report."""
    result = subprocess.run(
        ["git", *args], capture_output=True, encoding="utf-8", errors="surrogateescape", input=stdin
    )
    if result.returncode != 0:
        sys.exit(f"git {' '.join(args)} failed:\n{result.stderr.strip()}")
    return result.stdout


def resolve_commit(ref):
    return git("rev-parse", "--verify", "--end-of-options", f"{ref}^{{commit}}").strip()


def select_tips(through, local):
    if through is None:
        git("fetch", "upstream")
    return resolve_commit(through or "upstream/main"), resolve_commit(local)


def citation_candidates(messages):
    """Collect bare and upstream-qualified hashes for Git object verification."""
    candidates = set()
    for token in messages.split():
        token = token.strip("`'\"()[],.;:")
        token = token.removeprefix("Tencent/WeKnora@")
        if re.fullmatch(r"[0-9a-f]{7,40}", token):
            candidates.add(token)
    return candidates


def commit_log(base, tip):
    """Read whole records. Newlines and copied PR lists belong to one commit."""
    log = git(
        "log", "--no-merges", "--no-show-signature", "--no-notes", "--encoding=UTF-8", "-z",
        "--format=%H%x00%s%x00%B", f"{base}..{tip}",
    )
    # Strip exactly one record separator: an empty final message also
    # contains NULs separating its empty subject and body.
    fields = iter(log.removesuffix("\0").split("\0") if log else ())
    return {sha: (next(fields).strip(), next(fields)) for sha in fields}


def source_index(upstream, local):
    """Group SHA tokens by citing commit, then verify them in one Git call."""
    resolved = defaultdict(set)
    tokens = defaultdict(set)
    for sha, (_, body) in local.items():
        for token in citation_candidates(body):
            # Fully qualified object IDs in our pinned upstream log have
            # already been resolved. Only abbreviations need another lookup.
            if token in upstream:
                resolved[token].add(sha)
            elif len(token) < 40:
                tokens[token].add(sha)
    if tokens:
        # A digest, ambiguous abbreviation or missing object is not a commit.
        checks = git(
            "cat-file", "--buffer", "--batch-check=%(objectname) %(objecttype)",
            stdin="\n".join(tokens) + "\n",
        )
        for token, line in zip(tokens, checks.splitlines()):
            target, kind = line.split()
            if kind == "commit" and target in upstream and target.startswith(token):
                resolved[target].update(tokens[token])
    return resolved


def match_commits(upstream, local):
    """Return the strongest type of evidence and its local witnesses."""
    counts = Counter(subject for subject, _ in upstream.values())
    by_subject = defaultdict(set)
    by_pr = defaultdict(set)
    for sha, (subject, body) in local.items():
        if subject:
            by_subject[subject].add(sha)
        for pr in PR_MENTION.findall(body):
            by_pr[pr].add(sha)
    by_source = source_index(upstream, local)

    matches = {}
    for sha, (subject, _) in upstream.items():
        titles = by_subject.get(subject)
        ref = PR_REF.search(subject)
        if sha in local:
            kind, witnesses = "same_commit", {sha}
        elif sha in by_source:
            kind, witnesses = "source_sha", by_source[sha]
        elif titles and counts[subject] == 1 and len(titles) == 1:
            kind, witnesses = "unique_subject", titles
        elif titles:
            kind, witnesses = "ambiguous_subject", titles
        elif ref and ref[1] in by_pr:
            kind, witnesses = "pr_only", by_pr[ref[1]]
        else:
            kind, witnesses = "missing", set()
        matches[sha] = kind, sorted(witnesses)
    return matches


def changed_paths(shas):
    """Read name/status pairs without argv limits or quoting path names."""
    if not shas:
        return {}
    data = git(
        "diff-tree", "--stdin", "-r", "--root", "--always", "--no-renames", "--no-abbrev-commit",
        "--name-status", "-z", stdin="\n".join(shas) + "\n",
    )
    records = iter(data.rstrip("\0").split("\0"))
    result = {}
    current = None
    for field in records:
        if field in shas:
            result[field] = current = {}
        elif current is not None:
            current[next(records)] = field
        else:
            sys.exit("unexpected git diff-tree output")
    if result.keys() != set(shas):
        sys.exit("git diff-tree did not return every requested commit")
    return result


def source_paths(changes):
    return {
        path for path, status in changes.items()
        if status != "D" and path.endswith(SOURCE_SUFFIXES)
        and not path.startswith((*NOISE_PREFIXES, "misc/")) and not TEST_PATH.search(path)
    }


def tree_files(rev):
    """File paths at one pinned revision, independent of the working tree."""
    entries = git("ls-tree", "-r", "-z", rev).split("\0")
    return {path: header for header, path in (entry.split("\t", 1) for entry in entries if entry)}


def audit_match(entry, changes, upstream_files, local_files, strict_paths):
    """Flag path mismatches for review, never as definitive missing features."""
    upstream = changes[entry["sha"]]
    relevant = source_paths(upstream) & upstream_files.keys()
    if not relevant:
        return
    local = set()
    for witness in entry["local_shas"]:
        local.update(source_paths(changes[witness]))
    entry["source_overlap"] = sorted(relevant & local)
    # A later port may have brought the exact same bytes without citing the
    # original SHA. Compare blob IDs and file modes at both fixed revisions.
    uncovered = sorted(
        path for path in relevant - local
        if upstream_files[path] != local_files.get(path)
    )
    if uncovered:
        entry["uncovered_sources"] = uncovered
    absent = sorted(path for path in relevant - local_files.keys() if upstream[path] == "A")
    if absent:
        entry["missing_added_sources"] = absent
        entry["review_reasons"].append("missing_added_source")
    if not entry["source_overlap"]:
        entry["review_reasons"].append("no_source_overlap")
    elif strict_paths and uncovered and not absent:
        entry["review_reasons"].append("partial_source_overlap")


def compare(base, start, tip, local_tip, audit, strict_paths=False):
    for parent, child in ((base, start), (start, tip), (base, local_tip)):
        if parent != child and git("merge-base", parent, child).strip() != parent:
            sys.exit(f"invalid comparison: {parent} is not an ancestor of {child}")

    upstream = commit_log(base, tip)
    local = commit_log(base, local_tip)
    # Count repeated titles across the full range even if --since hides one.
    matches = match_commits(upstream, local)
    if start != base:
        selected = set(git("rev-list", "--no-merges", f"{start}..{tip}").split())
        matches = {sha: match for sha, match in matches.items() if sha in selected}
    shas = set(matches)
    if audit:
        shas.update(witness for _, witnesses in matches.values() for witness in witnesses)
        upstream_files, local_files = tree_files(tip), tree_files(local_tip)
    changes = changed_paths(shas)
    commits = []
    for sha, (kind, witnesses) in matches.items():
        weak = kind in ("missing", "pr_only", "ambiguous_subject")
        paths = sorted(changes[sha])
        scope = "code" if paths else "empty"
        if paths and all(path.startswith(NOISE_PREFIXES) for path in paths):
            scope = "documentation"
        entry = {
            "sha": sha,
            "subject": upstream[sha][0],
            "match": kind,
            "local_shas": witnesses,
            "paths": paths,
            "scope": scope,
            "review_reasons": [kind] if weak else [],
        }
        if audit and kind not in ("missing", "same_commit"):
            audit_match(entry, changes, upstream_files, local_files, strict_paths)
        commits.append(entry)
    review = [entry for entry in commits if entry["review_reasons"]]
    scopes = Counter(entry["scope"] for entry in review)
    by_match = Counter(entry["match"] for entry in commits)
    return {
        "base": base, "since": start, "upstream_tip": tip, "local_tip": local_tip, "audit": audit,
        "strict_paths": strict_paths,
        "counts": {
            "examined": len(commits),
            "by_match": {kind: by_match[kind] for kind in (
                "same_commit", "source_sha", "unique_subject", "pr_only", "ambiguous_subject", "missing"
            )},
            "review": len(review), "review_docs": scopes["documentation"],
            "review_code": scopes["code"], "review_empty": scopes["empty"],
        },
        "commits": commits,
    }


def print_report(report, show_list):
    counts = report["counts"]
    kinds = counts["by_match"]
    print(f"upstream tip: {report['upstream_tip']}")
    print(f"local tip   : {report['local_tip']}")
    print(f"upstream commits examined : {counts['examined']}")
    print(f"  same commit             : {kinds['same_commit']}")
    print(f"  cited by commit SHA     : {kinds['source_sha']}")
    print(f"  unique subject          : {kinds['unique_subject']}")
    print(f"  PR number only          : {kinds['pr_only']}")
    print(f"  ambiguous subject       : {kinds['ambiguous_subject']}")
    print(f"  no counterpart          : {kinds['missing']}")
    print(f"review candidates         : {counts['review']}")
    print(f"  empty commits           : {counts['review_empty']}")
    print(f"  documentation only      : {counts['review_docs']}")
    print(f"  touching real code      : {counts['review_code']}")
    if show_list:
        print()
        for entry in sorted(report["commits"], key=lambda item: (item["subject"], item["sha"])):
            if entry["scope"] != "code" or not entry["review_reasons"]:
                continue
            reasons = ",".join(entry["review_reasons"])
            witnesses = ",".join(sha[:10] for sha in entry["local_shas"]) or "-"
            print(f"{entry['sha'][:9]}  {entry['subject']}  [{reasons}; local={witnesses}]")


def main():
    parser = argparse.ArgumentParser(description=__doc__.splitlines()[0])
    parser.add_argument("--list", action="store_true", help="list code candidates and local witnesses")
    parser.add_argument("--audit", action="store_true", help="also flag partial ports by source paths")
    parser.add_argument("--strict-paths", action="store_true",
                        help="audit differences in existing source files outside the cited changes too")
    parser.add_argument("--json", action="store_true", help="emit evidence for all commits as JSON")
    parser.add_argument("--base", metavar="REF", default=FORK_POINT, help="shared fork point")
    parser.add_argument("--since", metavar="REF", help="only consider upstream commits after REF")
    parser.add_argument("--through", metavar="REF", help="use this upstream tip without fetching upstream")
    parser.add_argument("--local", metavar="REF", default="HEAD", help="compare against this local ref")
    args = parser.parse_args()

    tip, local = select_tips(args.through, args.local)
    base = resolve_commit(args.base)
    start = resolve_commit(args.since) if args.since else base
    report = compare(base, start, tip, local, args.audit or args.strict_paths, args.strict_paths)
    if args.json:
        print(json.dumps(report))
    else:
        print_report(report, args.list)


if __name__ == "__main__":
    sys.stdout.reconfigure(encoding="utf-8", errors="backslashreplace")
    main()
