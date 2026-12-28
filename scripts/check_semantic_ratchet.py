#!/usr/bin/env python3
"""Static 0-intent-regex CI ratchet for semantic routing, relay, and types."""
from __future__ import annotations

import argparse, hashlib, re, sys
from bisect import bisect_right
from collections.abc import Iterator
from pathlib import Path

ROOT = Path(__file__).resolve().parents[1]
SNAPSHOT_DIRS = ("internal/answerevidence", "internal/agent")
REGEX_SCAN_DIRS = ("internal/types", "internal/im", "internal/octointegration", *SNAPSHOT_DIRS)
# Pin exact reviewed expressions, including inline calls and repeated slice
# entries. A file-level name or "<inline>" exception would allow new patterns.
# Hash ordered calls and the same-file package declarations they depend on.
REGEX_SNAPSHOTS: dict[str, str] = {
    "internal/answerevidence/contract.go": "d95bc4cad28cef32159d3fd3d32c0b253a705c42a193404008aa5c9475c972ea",
    "internal/answerevidence/document_lookup.go": "bc59ddec5966feb0dc11867a3986bd2d01e4e4d381c1eae3332d040d8be242f0",
    "internal/agent/collaboration/plan.go": "bfb67081833cbd7c4dc0f8e3d77da1fa17648984738d641a4d1ca4b093500f6a",
    "internal/agent/collaboration/runtime.go": "475d8299d5a9dfb801d6a0194d41cdb6ee69c8f27606cedd2b00530e6a609fe0",
    "internal/agent/compaction/evidence.go": "b7912605cfef96332fac942d5dbdb540926a0b4cb2c5458f3d8f74d1f11ebf1a",
    "internal/agent/compaction/overflow.go": "7d3017fe3da6eb48a3ba1585c2a4bb0e7daa2494f5b9b9832a5d0071f69cdebb",
    "internal/agent/const.go": "e104c103c6d71e1cc766421cb52c200025b4ea0be9c7370c89a77372a2a84ba1",
    "internal/agent/operations/catalog.go": "805212dcab9b25c11110e4dad63560cdfcd6f4041268b8831239e84c45a18975",
    "internal/agent/progress_guard.go": "581dcd99542ae4fa89505cc470fb5559315245181468b22f4f7edb866537db1d",
    "internal/agent/prompts.go": "1a371afcbfc228e8f1232855dc51ce11f5988c5d21d6b2687c8f611aabcb89b5",
    "internal/agent/skills/skill.go": "d10b638f227e021fd64e870ff964a12384f0b4ebb60460c947853b46ffe7240e",
    "internal/agent/skills/skill_frontmatter.go": "e1caab4f13a6d864b55e5b3e0a16cfee1f7210f58900ff3195d82a12bf7a3ab9",
    "internal/agent/tools/data_analysis.go": "3eadd09a920a5d89e4447b17a5a8ed7ae5ff1162bd0ce9afd5694a90dbd0c1d2",
    "internal/agent/tools/host_approval.go": "330af4ebdf31ba494d7290e8c5abc279de465dbe6223e3eb128fa48a1e34a1d0",
    "internal/agent/tools/normalize_id.go": "8dbe1d93b5d745bce4403dc07b722b4271ede329e9300afba10ff3de61658f90",
    "internal/agent/tools/protocol_artifact.go": "db2416babe116c7ca2c7a4319b1045acb5d7ef71d5a007db0e89061ccfa90ecf",
    "internal/agent/tools/read_document.go": "96fcb556f6afd355455af7b0d03f98dd5798653c236d3f41638819094656c43e",
    "internal/agent/tools/shell_exec.go": "f11086fda3084e8cd677fe3e2e5fac72d88ded71006ae8c1d7f51c3e06372634",
    "internal/agent/tools/web_egress_guard.go": "b2a89982e8dad93293f88beb50b6951e27df86488fdc4657cbab33062864e3e4",
    "internal/agent/tools/wiki_delete_page.go": "f403445d3c36f08724db4346ab2edf93ec41c17f1a8383096431264625c9a670",
    "internal/agent/tools/wiki_tools.go": "e1a3c6f98d77584b4dae4f4313783b6553485899463dc7de3c072473ff3e0d38",
    "internal/agent/tools/workspace_reader.go": "96fcb556f6afd355455af7b0d03f98dd5798653c236d3f41638819094656c43e",
}
ALLOWLIST: dict[str, set[str]] = {
    "internal/types/builtin_models_config.go": {"builtinModelEnvPattern"},
    "internal/types/collaboration.go": {"collaborationName"},
    "internal/types/credential_vault_site.go": {"hostLabelPattern"},
    "internal/types/employee_access.go": {"employeeExpertID"},
    "internal/types/faq.go": {"multiSpaceRegex", "urlRegex"},
    "internal/types/file_delivery_intent.go": {"NamedArtifactInText", "artifactNumericInput"},
    "internal/types/file_reference.go": {"StorageReferencePattern"},
    "internal/types/gallery_attr_source.go": {"gallerySourceIDPattern"},
    "internal/types/im_source_evidence.go": {"imEmbeddedAsset"},
    "internal/types/memory.go": {"sensitivePatterns[]", "relayDisclosurePatterns[]"},
    "internal/types/page_action.go": {"pageRefRE"},
    "internal/types/resource.go": {"resourceReferenceRE"},
    "internal/types/temporary_document.go": {"markdownImageRefPattern"},
    "internal/types/vectorstore.go": {"validIndexNamePattern"},
    "internal/types/wiki_evidence.go": {"wikiInlineChunkCitationRegex"},
    "internal/im/artifacts.go": {
        "imSandboxLink", "imBareSandboxLink", "imAnswerFileName", "imPPTRequest",
        "imCompoundClaim", "imGenerationClaim", "imDownloadBeforeLink", "imDeliveryClaim",
    },
    "internal/im/feishu/adapter.go": {"feishuMarkdownImageRe", "feishuMarkdownLinkRe"},
    "internal/im/feishu/mentions.go": {"mentionPlaceholder"},
    "internal/im/mattermost/adapter.go": {"mattermostID"},
    "internal/im/octo/artifacts.go": {"octoCOSHost"},
    "internal/im/octo/relay_transport.go": {"relayGroup", "relayBot"},
    "internal/im/octo_citations.go": {
        "octoSourceTagRE", "octoSourceAttrRE", "octoSourceHeadingRE", "octoQuotedSourceTitleRE",
        "octoGitCommitRE", "octoGitHubLineFragmentRE", "octoMarkdownGitHubLinkRE",
        "octoBareGitHubURLRE", "octoBareCredentialRE", "octoURLCredentialRE",
        "octoWindowsSlashPathRE", "octoEmbeddedAbsolutePathRE",
    },
    "internal/im/octo_external_sources.go": {"externalMarker", "externalFooter"},
    "internal/im/octo_original_tools.go": {"priorFile", "failedOriginals"},
    "internal/im/octo_ports.go": {"octoConfirmationRE"},
    "internal/im/octo_repo_alignment.go": {"octoRepoHeadingRE", "octoRepoListPrefixRE", "octoReferenceCodeLinkRE"},
    "internal/im/octo_resend.go": {"batchRequest"},
    "internal/im/service_content.go": {"imCitationTagRe", "imageXMLBlockRe", "imageOriginalRe", "incompleteXMLTagRe"},
    "internal/im/team_progress.go": {"teamProgressID"},
    "internal/im/telegram/adapter.go": {"addressedCommandRe"},
    "internal/octointegration/external_expert.go": {
        "expertInstruction", "relayUnsafeText", "relayDigitRun",
        "relayISODateCompact", "relayBareHost", "relayAddressSuffix",
    },
    "internal/octointegration/relay_answer.go": {"relayUnsupportedClaim", "relayAnswerNumber"},
    "internal/octointegration/relay_intent.go": {"employeeAssertion", "relayProhibited"},
    "internal/octointegration/relay_lead.go": {"mandateBoundary", "detachedScope"},
    "internal/octointegration/relay_recall.go": {
        "relayParen", "relayStandalone", "relayCode", "relayWord", "relayBotIdentifier",
    },
    "internal/octointegration/relay_replies.go": {"relayWaiting"},
    "internal/octointegration/relay_single.go": {"relayContacts"},
    "internal/octointegration/relay_summary.go": {"relayComparisonField"},
}
FORBIDDEN_RE = re.compile(
    r"\b(?:stopRelayFollowup|octoTeamIntentFor|teamOptOut|forbidProduct|forbidForwarding|maxExternalAssignBatch)\b"
)
SINGLE_IMP_RE = re.compile(r'\bimport\s+(?:([A-Za-z_]\w*|\.)\s+)?"regexp"')
BLOCK_IMP_RE = re.compile(r"\bimport\s*\(([^)]*)\)", re.S)
ENTRY_IMP_RE = re.compile(r'(?:^|[;\n])\s*(?:([A-Za-z_]\w*|\.)\s+)?"regexp"')
BIND_RE = re.compile(r"(?:^|[\n;({])\s*(?:var\s+)?([A-Za-z_]\w*)(?:\s+\*?(?:[A-Za-z_]\w*\.)?[A-Za-z_]\w*)?\s*:?=\s*$")


def strip_go_comments(src: str, *, mask_strings: bool = False) -> str:
    out, i, n, state = [], 0, len(src), "code"
    while i < n:
        ch, nxt = src[i], src[i + 1] if i + 1 < n else ""
        if state == "code":
            if ch == "/" and nxt == "/":
                out.append("  "); i += 2; state = "line"
            elif ch == "/" and nxt == "*":
                out.append("  "); i += 2; state = "block"
            else:
                out.append(ch); i += 1
                if ch in ('"', "'", "`"):
                    state = ch
        elif state in ("line", "block"):
            if state == "block" and ch == "*" and nxt == "/":
                out.append("  "); i += 2; state = "code"
            else:
                out.append("\n" if ch == "\n" else " "); i += 1
                if state == "line" and ch == "\n": state = "code"
        elif state == "`":
            out.append(ch if (not mask_strings or ch in ("\n", "`")) else " "); i += 1
            if ch == "`": state = "code"
        else:
            if ch == "\\" and i + 1 < n:
                out.append(src[i : i + 2] if not mask_strings else "  "); i += 2
            else:
                out.append(ch if (not mask_strings or ch in ("\n", state)) else " "); i += 1
                if ch == state: state = "code"
    return "".join(out)


def _brace_span(masked: str, open_idx: int, opening: str = "{", closing: str = "}") -> int:
    depth, idx, n = 1, open_idx + 1, len(masked)
    while idx < n and depth > 0:
        if masked[idx] == opening: depth += 1
        elif masked[idx] == closing: depth -= 1
        idx += 1
    return idx


def _regexp_imports(code: str) -> tuple[list[str], bool]:
    aliases, dot = [], False
    specs = [m.group(1) for m in SINGLE_IMP_RE.finditer(code)]
    for blk in BLOCK_IMP_RE.finditer(code):
        specs.extend(m.group(1) for m in ENTRY_IMP_RE.finditer(blk.group(1)))
    for sp in specs:
        if sp == ".": dot = True
        elif sp != "_": aliases.append(sp or "regexp")
    return list(dict.fromkeys(aliases)), dot


GO_DELIMITER = re.compile(r"`[^`]*`|[(){}\[\];\n]")
GO_DECLARATION = re.compile(r"\s*(const|var)\b\s*(\()?")
GO_IDENTIFIER = re.compile(r"\b[^\W\d]\w*")


def _go_statements(masked: str, start: int, end: int) -> Iterator[tuple[int, int]]:
    """Split at top-level semicolons or Go line endings, skipping nested bodies."""
    depth = 0
    for token in GO_DELIMITER.finditer(masked, start, end):
        ch = token.group()
        if ch.startswith("`"):
            continue
        if ch in "([{":
            depth += 1
        elif ch in ")]}":
            depth -= 1
        elif not depth:
            stop = token.start()
            if ch == "\n":
                statement = masked[start:stop].strip()
                if statement in ("const", "var") or not re.search(r"""[\w"'`)}\]]$""", statement):
                    continue
            yield start, stop
            start = stop + 1
    if start < end:
        yield start, end


def _pattern_definitions(code: str, masked: str, references: set[str]) -> list[str]:
    """Follow identifiers in pattern expressions through package const/var initializers."""
    definitions = {}
    for start, end in _go_statements(masked, 0, len(masked)):
        decl = GO_DECLARATION.match(masked, start, end)
        if not decl:
            continue
        if decl[2]:
            close = _brace_span(masked, decl.end() - 1, "(", ")") - 1
            specs = _go_statements(masked, decl.end(), close)
        else:
            specs = [(decl.end(), end)]
        for left, right in specs:
            names = re.match(r"\s*(\w+(?:\s*,\s*\w+)*)", masked[left:right])
            if names:
                for name in names[1].split(","):
                    definitions[name.strip()] = (decl[1], left, right)

    used = set()
    pending = references.copy()
    while pending:
        definition = definitions.get(pending.pop())
        if definition is None or definition in used:
            continue
        used.add(definition)
        _, left, right = definition
        pending.update(GO_IDENTIFIER.findall(masked[left:right].partition("=")[2]))
    return [f"{kind} {code[left:right].strip()}" for kind, left, right in sorted(used)]


def check_go_file(rel: str, raw: str, check_regex: bool) -> list[str]:
    if (not check_regex or "regexp" not in raw) and not FORBIDDEN_RE.search(raw):
        return []
    code = strip_go_comments(raw)
    nls = [i for i, ch in enumerate(code) if ch == "\n"]
    findings = [
        f"{rel}:{bisect_right(nls, m.start()) + 1}: forbidden legacy symbol/constant '{m.group(0)}'"
        for m in FORBIDDEN_RE.finditer(code)
    ]
    if not check_regex:
        return findings
    aliases, dot = _regexp_imports(code.replace("`regexp`", '"regexp"'))
    if not aliases and not dot:
        return findings
    masked = strip_go_comments(raw, mask_strings=True)
    alias_alt = "|".join(re.escape(a) for a in aliases)
    snapshot = rel.startswith(tuple(d + "/" for d in SNAPSHOT_DIRS))
    operations = r"(?:Must)?Compile(?:POSIX)?"
    if snapshot:
        operations = rf"(?:{operations}|Match(?:Reader|String)?)"
    parts = ([rf"\b(?:{alias_alt})\s*\.\s*{operations}\b"] if aliases else []) + (
        [rf"(?<![\w.]){operations}\b"] if dot else []
    )
    compile_re = re.compile("|".join(parts))
    if snapshot:
        matches = list(compile_re.finditer(masked))
        if not matches:
            return findings
        calls = []
        references = set()
        for m in matches:
            start = m.end()
            while start < len(masked) and masked[start].isspace():
                start += 1
            end = _brace_span(masked, start, "(", ")") if masked.startswith("(", start) else start
            calls.append(code[m.start():end])
            references.update(GO_IDENTIFIER.findall(masked, start, end))
        if references:
            calls.extend(_pattern_definitions(code, masked, references))
        digest = hashlib.sha256("\0".join(calls).encode()).hexdigest()
        if REGEX_SNAPSHOTS.get(rel) != digest:
            line = bisect_right(nls, matches[0].start()) + 1
            findings.append(f"{rel}:{line}: disallowed regexp compile or match (snapshot changed)")
        return findings
    slice_re = re.compile(
        rf"([A-Za-z_]\w*)\s*:?=\s*\[\]\*(?:(?:{alias_alt})\.)?Regexp\s*\{{" if aliases else r"([A-Za-z_]\w*)\s*:?=\s*\[\]\*Regexp\s*\{"
    )
    slices = [(m.group(1), m.end(), _brace_span(masked, m.end() - 1)) for m in slice_re.finditer(masked)]
    for m in compile_re.finditer(masked):
        pos = m.start() + (1 if m.group(0)[0] in "\n\r\t " or (not m.group(0)[0].isalnum() and m.group(0)[0] != "_") else 0)
        before = masked[max(0, pos - 200) : pos]
        if ma := BIND_RE.search(before):
            ident = ma.group(1)
        elif sl := next((name for name, s, e in slices if s <= pos < e), None):
            ident = f"{sl}[]"
        else:
            ident = "<inline>"
        if ident not in ALLOWLIST.get(rel, ()):
            findings.append(f"{rel}:{bisect_right(nls, pos) + 1}: disallowed regexp compile ({ident})")
    return findings


def check_explicit_retired(root: Path) -> list[str]:
    findings: list[str] = []
    ts_path = root / "frontend/src/utils/collaborationSummary.ts"
    if ts_path.is_file():
        ts = ts_path.read_text(encoding="utf-8")
        if m := re.search(r"export\s+const\s+policyStrategies\s*=\s*\[([^\]]*)\]", ts):
            if em := re.search(r"""['"]explicit['"]""", m.group(1)):
                ln = ts[: m.start(1) + em.start()].count("\n") + 1
                findings.append(f"frontend/src/utils/collaborationSummary.ts:{ln}: 'explicit' reintroduced in policyStrategies")
    ep_path = root / "internal/octointegration/expert_policy.go"
    if ep_path.is_file():
        raw = ep_path.read_text(encoding="utf-8")
        ep, masked = strip_go_comments(raw), strip_go_comments(raw, mask_strings=True)
        if m := re.search(r"func\s*\([^)]*\)\s*valid\s*\([^)]*\)[^{]*\{", masked):
            body = ep[m.end() : _brace_span(masked, m.end() - 1)]
            if em := re.search(r'"explicit"', body):
                ln = ep[: m.end() + em.start()].count("\n") + 1
                findings.append(f"internal/octointegration/expert_policy.go:{ln}: \"explicit\" reintroduced in valid()")
    return findings


def check_repo(root: Path = ROOT) -> list[str]:
    findings: list[str] = []
    internal_dir = root / "internal"
    if internal_dir.is_dir():
        for p in sorted(internal_dir.rglob("*.go")):
            if p.name.endswith("_test.go"):
                continue
            rel = p.relative_to(root).as_posix()
            findings.extend(check_go_file(rel, p.read_text(encoding="utf-8"), any(rel.startswith(d + "/") for d in REGEX_SCAN_DIRS)))
    findings.extend(check_explicit_retired(root))
    return findings


def main(argv: list[str] | None = None) -> int:
    ap = argparse.ArgumentParser(description="Verify static 0-intent-regex CI ratchet.")
    ap.add_argument("--root", type=Path, default=ROOT)
    args = ap.parse_args(argv)
    findings = check_repo(args.root)
    for item in findings:
        print(f"FAIL: {item}")
    print(f"semantic_ratchet: {'ok' if not findings else f'{len(findings)} violation(s)'}")
    return 1 if findings else 0


if __name__ == "__main__":
    sys.stdout.reconfigure(encoding="utf-8")
    sys.exit(main())
