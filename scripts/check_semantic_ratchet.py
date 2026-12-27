#!/usr/bin/env python3
"""Static 0-intent-regex CI ratchet for semantic routing, relay, and types."""
from __future__ import annotations

import argparse, re, sys
from bisect import bisect_right
from pathlib import Path

ROOT = Path(__file__).resolve().parents[1]
REGEX_SCAN_DIRS = ("internal/types", "internal/im", "internal/octointegration")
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


def _brace_span(masked: str, open_idx: int) -> int:
    depth, idx, n = 1, open_idx + 1, len(masked)
    while idx < n and depth > 0:
        if masked[idx] == "{": depth += 1
        elif masked[idx] == "}": depth -= 1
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


def check_go_file(rel: str, raw: str, check_regex: bool) -> list[str]:
    code = strip_go_comments(raw)
    nls = [i for i, ch in enumerate(code) if ch == "\n"]
    findings = [
        f"{rel}:{bisect_right(nls, m.start()) + 1}: forbidden legacy symbol/constant '{m.group(0)}'"
        for m in FORBIDDEN_RE.finditer(code)
    ]
    if not check_regex:
        return findings
    aliases, dot = _regexp_imports(code)
    if not aliases and not dot:
        return findings
    masked = strip_go_comments(raw, mask_strings=True)
    alias_alt = "|".join(re.escape(a) for a in aliases)
    parts = ([rf"\b(?:{alias_alt})\s*\.\s*(?:Must)?Compile(?:POSIX)?\b"] if aliases else []) + (
        [r"(?:^|[^\w.])(?:Must)?Compile(?:POSIX)?\b"] if dot else []
    )
    compile_re = re.compile("|".join(parts))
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
