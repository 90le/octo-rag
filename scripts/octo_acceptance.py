#!/usr/bin/env python3
"""T0560 and T0570: replay synthetic knowledge-service scenarios with no live IM client."""
from __future__ import annotations

import argparse
import json
import os
from pathlib import Path
import shutil
import subprocess
import sys

ROOT = Path(__file__).resolve().parents[1]
MODULE = (ROOT / "go.mod").read_text(encoding="utf-8").split()[1]

# Only run these top-level tests. Require the named subtests as well, since
# a table can disappear without failing an otherwise green parent package.
SCENARIOS = {
    "tests/lite_smoke": {
        "TestLiteEditionEndToEndSmoke": (
            "basic_knowledge_without_extensions", "employee_retrieval",
            "employee_retrieval/same_query_scope", "employee_retrieval/owner_after_revocation",
        ),
    },
    "internal/agent/collaboration": {
        "TestGroupLimitAndQueuedPauseAcrossSchedulers": (),
        "TestRunningPauseRetainsLeaseAndRevalidatesTool": (),
        "TestRetryAndTakeoverFenceOldExecutors": (),
        "TestConcurrentRetriesConsumeExactlyOneTurnAndRespectBudget": (),
        "TestNoRetryAfterToolPanicOrPendingApproval": (),
    },
    "internal/application/service": {
        "TestCollaborationControlsConcurrentTakeoverPublishesOnce": (),
        "TestCollaborationControlsRejectForeignAndRevokedScopes": (),
        "TestCollaborationControlsDoNotSupersedeApprovalsOrReplayTools": (),
        "TestOctoKnowledgeReplay": ("granted", "restricted", "absent", "outage"),
        "TestOctoAcceptanceExpiry": (),
        "TestManagedKnowledgeFileAliasesAndBindings": (),
        "TestTraceableOctoArtifactAccess": (),
        "TestResolvePageContextWikiScope": ("selected_document", "selected_tag", "issue_only_in_scope"),
        "TestDraftKnowledgeVisibility": (),
        "TestDraftExcludedFromPrimaryAndEnrichmentResults": (),
        "TestAgentHistoryCurrentEvidence": ("valid", "revoked", "checkpoint", "im_scope", "app_scope"),
        "TestAgentResumeCurrentEvidence": (),
        "TestCurrentStreamReferences": (),
    },
    "internal/agent/tools": {
        "TestWikiAnswerRechecksSourcesAndRebuild": (),
        "TestWikiAnswerSuppressesStaleSearchReadNeighborAndIndex": (),
        "TestWikiAnswerDirectoryReadsCurrentSQLSource": (),
    },
    "internal/application/repository": {
        "TestGraphAnswerLifecycleUsesLiveDocumentFingerprint": (),
    },
    "internal/handler": {
        "TestManagedKnowledgeReviewBoundary": (),
    },
    "internal/router": {
        "TestOctoFilesProxyUnregisteredArtifact": (),
        "TestOctoFilesProxyChecksBeforeStorage": (),
    },
    "internal/handler/session": {
        "TestStreamCurrentEvidence": ("current", "redis", "revoked", "malformed", "ordinary", "uncited_tool"),
        "TestStreamRechecksBeforeNextDelta": (),
    },
    "internal/octointegration": {
        "TestKnowledgeLifecycle": (),
        "TestScopeIsolationAndInheritance": (),
        "TestSingleRelayRoundTripAndFollowup": (),
        "TestSingleRelayStopsBeforeDelivery": (
            "cancel", "source_removed", "revoke", "answer_denied", "wrong_user", "cross_tenant",
        ),
        "TestSingleRelayAmbiguousSendNeverRetried": ("ask", "answer"),
        "TestRelayRepliesResumeAndRecover": (),
        "TestRelayRepliesLatePriorRoundAndExplicitEnd": (),
    },
    "internal/octobusiness": {
        "TestKnowledgeOperationsLoop": (),
        "TestQualityConversionPreservesInboxAuthority": (),
    },
    "internal/im": {
        "TestOctoResendOriginalWithoutGeneration": (),
        "TestOctoResendUncertainNeedsExplicitQuotedConfirmation": (),
        "TestOctoResendNothingLeavesOnDenialOrStop": (
            "other-owner", "other-room", "revoked", "stop-during-read", "changed",
        ),
        "TestOctoResendImmutableOutputVersion": (),
        "TestOctoResendDetectsMissingOutputWrite": (),
        "TestOctoOutputSelection": ("known", "unknown"),
        "TestOctoOutputEditDelivery": (),
        "TestOctoOutputEditRejectsUnsafeRequests": (),
        "TestOctoOutputEditFailureBoundaries": (),
    },
    "internal/im/octo": {
        "TestOctoTeamE2E": (
            "auto_group", "explicit_subarea_without_card_support", "required_group",
            "stop_running_and_queued", "simple_auto", "single_document_auto",
            "required_user_opt_out", "admin_disabled",
        ),
        "TestOctoTeamE2EApproval": ("confirm", "expired", "asset_changed", "grant_revoked"),
        "TestOctoReplyPartsQuoteAndRecover": ("group", "subarea", "private"),
        "TestOctoReplyPartsReauthorizeAndBind": (),
        "TestOctoReplyPartsCancelBetweenResults": (),
        "TestOriginalArtifactInput": ("user", "group", "group____7"),
        "TestFileDeliveryCrashWindowsAndRecovery": (),
        "TestFileDeliveryRevocationAfterUploadIsNotSentOrReplayed": (),
        "TestOutputProgressSummary": (),
    },
}


# T0570 includes the real entry points with local transports. Run it in the
# same gate so removing a generated variant cannot silently reduce coverage.
def turn_scenarios():
    surfaces = [
        f"im={im}/source={source}/release={release}"
        for im in ("false", "true")
        for source in ("false", "true")
        for release in ("false", "true")
    ]
    documents = (
        "提到旧版指标对比的是哪个文件，文件叫什么名字？",
        "错误码_5002_怎么处理",
        "文档里的函数叫什么",
        "最新合同版本在哪个文件",
    )
    originals = (
        "文件发我？", "把刚才三个都发来", "把暂存的三个文件发给我",
        "现在发我吧", "把暂存的那几个发出来",
    )
    return {
        "internal/agent": {
            "TestDocumentOriginKeepsRetrievedAnswer": tuple(
                f"{q}/{surface}" for q in documents for surface in surfaces
            ),
            "TestExplicitProofRequiresEnabledReaderAndProvenance": tuple(
                f"{tool}/{surface}/trusted={trusted}"
                for tool, flag in (("source_browse", "source"), ("github_release_lookup", "release"))
                for surface in surfaces for trusted in ("false", "true")
                if trusted == "false" or f"{flag}=true" in surface
            ),
            "TestDisabledProofToolDoesNotRetryOrStreamUnverifiedClaims": (),
            "TestDocumentOriginRefusesStaleRepositoryCall": (),
            "TestUnavailableReaderCannotReplayOldEvidence": (),
            "TestResumeHidesDisabledEvidenceFromModel": (),
        },
        "internal/agent/tools": {
            "TestSearchPerSourceStatus": (
                "ok_and_empty", "ok_and_error", "empty_and_error", "ok_and_denied",
                "revoked", "limit_drops_source", "budget_drops_source", "limit_drops_part",
            ),
            "TestSearchDocumentProvenance": (),
            "TestSearchImageStatusAndProvenance": (),
            "TestSearchDeniedOnlyAndMisroutedRows": (),
            "TestSearchSharedModelIsolation": (
                "one_denied", "denied_embedding_owner", "partial", "same_wording", "shared_result_limit",
            ),
            "TestSearchScopedTargetPreservesDocumentFilter": (),
            "TestSearchDenialSurvivesSiblingFallback": (),
            "TestSearchCopiesRemainSeparateAcrossVersions": (),
            "TestSearchGalleryDocumentLookup": ("timeout", "permission", "missing", "wrong_library", "draft"),
            "TestSearchGalleryRequiresSuccessfulScope": (),
        },
        "internal/modelcontext": {
            "TestSearchResultsScopeAndProvenance": (),
            "TestSearchResultsNoRowsStateLimitations": (),
        },
        "internal/handler": {
            "TestCollaborationAgentSettingsHTTP": (),
        },
        "internal/application/repository": {
            "TestPurgeExpiredArtifactsRespectsProtectionAndNotice": (),
        },
        "internal/octointegration": {
            "TestInternalExpertInputOnlyRequiresExplicitPublishedScope": (),
            "TestInternalExpertDynamicDepartmentShareAndRealHTTPFlow": (),
            "TestInternalExpertIMGrants": (),
            "TestTeamTemplateExpertAndIM": (),
        },
        "internal/application/service": {
            "TestRegisterProductToolsFiltersSourceReaders": (),
            "TestCollaborationMemberCannotExpandTemplateOrParentScope": (),
            "TestCollaborationMemberExplicitEmptyRevokesInsteadOfInheritingAll": (),
            "TestCollaborationRecoveryDoesNotReinstateRemovedGrants": (),
            "TestCollaborationLegacyFollowupRespectsCurrentTurnGrants": (),
            "TestChannelCollaborationGroupRevocationIsLocalAndSharedWorkersStayReadOnly": (),
            "TestOctoAgentToolExtensionDeliveryIsTurnLocal": (),
            "TestOctoSharedModelSearchReplay": ("shared_wording", "revoked", "timeout"),
            "TestSearchQueryEmbeddingRejectsRevokedOwner": (),
            "TestLoadAgentHistoryAcrossChannels": (),
            "TestCollaborationEmptyKBRoleReuse": ("unbound", "no_targets", "inherited"),
            "TestCollaborationSpecialistSkillRevocationAndRegrant": (),
            "TestCollaborationRoleRestrictionsSurviveLegacyUpdate": (),
            "TestCollaborationMemberInstructionsWithoutSandbox": (),
        },
        "internal/octobusiness": {
            "TestIncompletenessBlocksGapAfterAnotherSuccessfulSearch": (),
            "TestRetrievalReadyRequiresEverySource": (
                "ok", "empty", "complete_replay", "error", "denied", "truncated",
                "mixed_denied", "mixed_truncated", "mixed_error", "unknown", "malformed", "no_sources",
            ),
            "TestSourceNavigationAndPartialSearchCannotRegisterKnowledgeGap": (),
            "TestMissingIssueRequiresTrustedSearchAndRejectsLatchedFailure": (),
        },
        "internal/im": {
            "TestScopedAgentDistinguishesMissingAndEmptyToolsAfterRoundTrip": (),
            "TestScopedAgentPreservesExplicitNativeSourceReader": (),
            "TestScopedAgentPreservesExplicitGitHubReleaseLookup": (),
            "TestOctoStreamingFinalKeepsTrustedKBAndSourceLinksBesideTheirClaims": (),
            "TestOctoSlashOriginals": (),
            "TestOctoResendOralBoundaries": (),
            "TestIMSaveOnlyNoStageNeverFallsBackToUpload": (),
            "TestOctoResendOralPartialRetry": (),
            "TestOctoResendDoesNotGuessBetweenTasks": (),
            "TestOctoResendSavedAndExpiring": (),
            "TestOctoCollaborationSameLeadIndependentGroupGrants": (),
            "TestOctoCollaborationPinsOnlyExplicitMemberPrompt": (),
            "TestNativeOverlappingQuestions": (),
            "TestOctoCollaborationStopTargetCannotCrossTurns": (),
            "TestOctoScopedQueueCommands": (),
            "TestOctoLiveTeamCommands": (),
            "TestNativeExactQueueAndLegacyPointer": (),
            "TestOctoArtifactRestartSavedOriginals": tuple(
                f"{kind}/{q}" for kind in ("text", "sandbox", "mixed", "single_text", "single_sandbox")
                for q in originals + (("把刚才那个发来", "把暂存的那个文件发给我") if kind.startswith("single_") else ())
            ),
            "TestOctoSessionArtifactToolsSelectedOriginal": (),
            "TestOctoSessionArtifactToolsPartialRetry": (),
            "TestOctoSessionArtifactToolsNoSendIntent": (),
            "TestOctoSessionArtifactToolsRecheck": (
                "stopped", "revoked", "changed", "deleted", "closed", "different-turn", "different-tenant",
                "new-selection", "revoked-on-read", "quote-changed",
            ),
            "TestOctoSessionArtifactToolsFailClosed": (
                "other-owner", "other-room", "bad-quote", "disabled", "unknown",
            ),
            "TestOctoSessionArtifactToolsSameName": (),
        },
        "internal/im/octo": {
            "TestOctoHistorySaveAndEvidence": ("stage_three", "document_reply"),
            "TestOctoHistoryTurnReplay": ("web", "octo_scoped", "wecom", "wecom_scoped"),
            "TestNativeLeadingMentionNormalizesCommandAfterBotRename": (),
            "TestNativeCommandDoesNotStripOtherUserOrBrokenUTF16Entity": (),
        },
    }


for _package, _tests in turn_scenarios().items():
    SCENARIOS.setdefault(_package, {}).update(_tests)


def expected_cases(scenarios):
    return {
        (f"{MODULE}/{package}", name)
        for package, tests in scenarios.items()
        for parent, children in tests.items()
        for name in [parent, *(f"{parent}/{child}" for child in children)]
    }


def check_events(lines, scenarios, exit_code):
    """Return only test identifiers. Logs can contain generated credentials."""
    expected = expected_cases(scenarios)
    packages = {package for package, _ in expected}
    ran, passed, completed, failures = set(), set(), set(), set()
    for line in lines:
        try:
            event = json.loads(line)
        except (ValueError, UnicodeError):
            failures.add("invalid go test JSON stream")
            continue
        if not isinstance(event, dict):
            failures.add("invalid go test event")
            continue
        package, name, action = event.get("Package"), event.get("Test"), event.get("Action")
        if action in {"skip", "fail", "build-fail"}:
            failures.add(f"{action} {package or 'build'} {name or ''}".strip())
        if package not in packages:
            continue
        if not name:
            if action == "pass":
                completed.add(package)
            continue
        case = (package, name)
        if action == "run":
            ran.add(case)
        elif action == "pass" and case in ran:
            passed.add(case)
    for package, name in (expected | ran) - passed:
        failures.add(f"missing pass {package} {name}")
    for package in packages - completed:
        failures.add(f"missing package pass {package}")
    if exit_code:
        failures.add(f"go test exit {exit_code}")
    return sorted(failures)


def command(go, timeout, scenarios):
    prefix = [go]
    if go.lower().endswith(".ps1"):
        shell = shutil.which("pwsh") or shutil.which("powershell")
        if not shell:
            raise OSError("PowerShell is required for --go *.ps1")
        prefix = [shell, "-NoProfile", "-NonInteractive", "-File", str(Path(go).resolve())]
    names = sorted({name for tests in scenarios.values() for name in tests})
    return [
        *prefix, "test", "-json", "-count=1", "-p", "1", "-timeout", f"{timeout}s",
        "-tags", "sqlite_fts5", "-run", "^(" + "|".join(names) + ")$",
        *("./" + package for package in scenarios),
    ]


def isolated_env():
    # No application credentials, production endpoints, GOFLAGS overlays or
    # user-selected test filters. The Go toolchain and modules must be cached.
    keep = {
        "PATH", "HOME", "USERPROFILE", "SYSTEMROOT", "WINDIR", "PATHEXT", "COMSPEC",
        "TEMP", "TMP", "TMPDIR", "APPDATA", "LOCALAPPDATA", "PROGRAMDATA", "PROGRAMFILES",
        "LANG", "LC_ALL", "GOROOT", "GOPATH", "GOCACHE", "GOMODCACHE", "GOTMPDIR",
        "CC", "CXX", "GOMAXPROCS", "GOMEMLIMIT",
    }
    env = {k: v for k, v in os.environ.items() if k.upper() in keep}
    env.update(CGO_ENABLED="1", GOFLAGS="-mod=readonly -p=1", GOWORK="off",
               GOENV="off", GOPROXY="off", GOTOOLCHAIN="local", GOTELEMETRY="off")
    return env


def main(argv=None):
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--go", default="go", help="Go binary or local go-cgo.ps1 wrapper")
    parser.add_argument("--timeout", type=int, default=600, help="positive timeout in seconds per package")
    args = parser.parse_args(argv)
    if args.timeout < 1:
        parser.error("--timeout must be positive")
    try:
        process = subprocess.run(
            command(args.go, args.timeout, SCENARIOS), cwd=ROOT, env=isolated_env(),
            capture_output=True, check=False, timeout=(len(SCENARIOS) + 1) * args.timeout,
        )
    except (OSError, subprocess.TimeoutExpired) as exc:
        print(f"T0560/T0570 could not finish: {type(exc).__name__}", file=sys.stderr)
        return 1
    failures = check_events(process.stdout.splitlines(), SCENARIOS, process.returncode)
    if failures:
        print("\n".join(failures), file=sys.stderr)
        return 1
    shutdown = "Windows child cleanup, no SIGTERM" if os.name == "nt" else "SIGTERM"
    print(f"T0560/T0570 isolated PASS: {len(expected_cases(SCENARIOS))} required cases, "
          f"{len(SCENARIOS)} packages; {shutdown}. No live client verification.")
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
