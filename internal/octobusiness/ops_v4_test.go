package octobusiness

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestWorkbenchSummaryEqualWindowDaysBucketsAndR06Guard(t *testing.T) {
	s := testService(t)
	seedV3ScopesAndInbox(t, s)
	ctx := consoleTestContext()

	// Seed a previous-window inbox turn so equal-window comparison is non-zero.
	prevTime := time.Now().UTC().AddDate(0, 0, -20)
	require.NoError(
		t,
		s.db.Exec(
			`INSERT INTO octo_message_inbox (tenant_id,channel_id,message_id,authority,input,reply,state,created`+
				`_at,updated_at) VALUES
		(1,'ch-1','msg-prev-1','{"AccountID":"bot","ScopeID":"scope-g1","KnowledgeBaseIDs":["kb-a"]}','{"Message`+
				`Type":"text","ChatType":"group","UserID":"u9","UserName":"旧提问人","Content":"历史问题？","Extra":{"octo_gr`+
				`oup_id":"g1","octo_message_id":"99"}}','已有答案。','delivered',?,?)`,
			prevTime,
			prevTime,
		).Error,
	)

	seedWorkbenchHealth(t, s)
	sum, err := s.workbenchSummary(ctx, "", qualityFilterV3{IncludeDM: true})
	require.NoError(t, err)
	require.Equal(t, 3, sum.KPIs.TotalQuestions)
	require.Equal(t, 1, sum.KPIs.PrevQuestions)
	require.Greater(t, sum.KPIs.QuestionDeltaPct, 0.0)
	require.NotEmpty(t, sum.Days)

	// R06: interrupted/failed turn must suggest "bug", never "missing".
	var failKind, gapKind string
	for _, item := range sum.ActionStream {
		if item.ID == "msg-fail-1" {
			failKind = item.SuggestedKind
		}
		if item.ID == "msg-group-1" {
			gapKind = item.SuggestedKind
		}
	}
	require.Equal(t, "bug", failKind)
	require.Equal(t, "missing", gapKind)
}

func TestQualityBatchV3CrossScopeAndPrivateDMDisposition(t *testing.T) {
	s := testService(t)
	seedV3ScopesAndInbox(t, s)
	ctx := consoleTestContext()

	// Private DM turn (scope_id == "") can now be dispositioned without ErrDenied!
	res, err := s.qualityBatch(ctx, qualityBatchInput{
		ScopeID:  "",
		Messages: []string{"msg-dm-1", "msg-group-1"},
		Action:   "disposition",
		Value:    "dismiss",
	})
	require.NoError(t, err)
	require.Len(t, res, 2)
	require.Equal(t, "updated", res[0].State)
	require.Equal(t, "updated", res[1].State)

	// Verify both DM and group turns now have disposition='dismiss'.
	page, err := s.queryQualityV3(ctx, "", qualityFilterV3{
		qualityFilter: qualityFilter{Outcome: "done"},
		IncludeDM:     true,
	})
	require.NoError(t, err)
	require.Equal(t, 2, page.Total)

	// Private DM turn cannot be merged with a group turn (strict dm: isolation).
	_, err = s.qualityBatch(ctx, qualityBatchInput{
		ScopeID:  "",
		Messages: []string{"msg-group-1"},
		Action:   "merge",
		Value:    "msg-dm-1",
	})
	require.ErrorIs(t, err, ErrDenied)
}

func TestConsoleManualIssueCreationClaimAndEnrichedHintFilter(t *testing.T) {
	s := testService(t)
	seedV3ScopesAndInbox(t, s)
	ctx := consoleTestContext()
	p, err := currentPrincipal(ctx)
	require.NoError(t, err)

	claimFalse := false
	created, err := s.createConsoleIssue(ctx, consoleIssueInput{
		Kind:            "missing",
		KnowledgeBaseID: "kb-a",
		ScopeID:         "scope-g1",
		Title:           "控制台手工登记的知识缺口",
		Description:     "会议纪要确认缺少退款时效条款",
		OriginalMessage: "退款一般几天到账？",
		ClaimSelf:       &claimFalse,
	})
	require.NoError(t, err)
	require.Equal(t, "unassigned", created.DerivedHint)
	require.Equal(t, "lightweight", created.VerificationMode)

	// Filter by hint="unassigned" returns the unclaimed issue.
	unassignedPage, err := s.ListIssues(ctx, IssueFilter{Visibility: "active", Hint: "unassigned"})
	require.NoError(t, err)
	require.EqualValues(t, 1, unassignedPage.Total)
	require.Equal(t, created.ID, unassignedPage.Items[0].ID)

	// Claiming as coordinator in lightweight mode moves it into "mine" and changes hint to "verify".
	require.NoError(t, s.claimIssueCoordinator(ctx, p, created))
	minePage, err := s.ListIssues(ctx, IssueFilter{Visibility: "mine"})
	require.NoError(t, err)
	require.EqualValues(t, 1, minePage.Total)
	require.Equal(t, p.UserID, minePage.Items[0].CoordinatorUID)
	require.Equal(t, "verify", minePage.Items[0].DerivedHint)

	// Evidence falls back to OriginalMessage for console-created issues so 1-click retest is enabled.
	ev, err := s.issueEvidence(ctx, created)
	require.NoError(t, err)
	require.NotNil(t, ev)
	require.Equal(t, "退款一般几天到账？", ev.Question)
}

func TestPrivateDMConvertSetsScopeAndAllowsEvidenceAndManualReply(t *testing.T) {
	s := testService(t)
	seedV3ScopesAndInbox(t, s)
	ctx := consoleTestContext()

	iss, err := s.convertQualityToIssue(ctx, "msg-dm-1", convertQualityInput{
		ChannelID:       "ch-1",
		IsDirect:        true,
		Title:           "私聊咨询聚光投放",
		KnowledgeBaseID: "kb-a",
		Kind:            "missing",
		Note:            "私聊一键转问题",
	})
	require.NoError(t, err)
	require.True(t, iss.IsDirect)
	require.Equal(t, "dm:u2", iss.ScopeID)

	// Evidence resolves original DM question and answer.
	ev, err := s.issueEvidence(ctx, iss)
	require.NoError(t, err)
	require.NotNil(t, ev)
	require.Equal(t, "支持小红书聚光吗？", ev.Question)
	require.Equal(t, "未找到相关说明。", ev.Answer)

	// Manual reply target resolves both for dm:u2 and legacy empty scope_id.
	target, msg, err := s.manualReplyTarget(ctx, iss, "question")
	require.NoError(t, err)
	require.True(t, target.IsDirect)
	require.Equal(t, "dm:u2", target.ScopeID)
	require.Equal(t, "u2", msg.UserID)

	legacy := *iss
	legacy.ScopeID = ""
	target2, _, err := s.manualReplyTarget(ctx, &legacy, "question")
	require.NoError(t, err)
	require.Equal(t, "dm:u2", target2.ScopeID)
}

func TestResolveUncertainIssueReplyAndReportDelivery(t *testing.T) {
	s := testService(t)
	ctx := consoleTestContext()
	p, err := currentPrincipal(ctx)
	require.NoError(t, err)

	issue, err := s.CreateIssue(principalContext(testPrincipal()), gapInput())
	require.NoError(t, err)
	now := time.Now().UTC()
	rp := manualReply{
		ID: "rp-unc-1", TenantID: p.TenantID, IssueID: issue.ID, ActorUID: p.UserID,
		ChannelID: issue.ChannelID, ScopeName: issue.ScopeName, Target: "question",
		UserName: "Alice", UserUID: "alice", MessageID: "101", Body: "【人工回复】\n更正说明",
		Signature: "sig", Status: "uncertain", CreatedAt: now, UpdatedAt: now,
	}
	require.NoError(t, s.db.Create(&rp).Error)

	// Enriched issue surfaces uncertain reply as blocked hint.
	got, _, err := s.GetIssue(ctx, issue.ID)
	require.NoError(t, err)
	require.Equal(t, 1, got.ReplyUncertain)
	require.Equal(t, "blocked", got.DerivedHint)

	// Resolving uncertain reply to "sent" clears block and records audit.
	resolved, err := s.resolveUncertainReply(ctx, issue.ID, rp.ID, "sent", "群内已确认收到")
	require.NoError(t, err)
	require.Equal(t, "sent", resolved.Status)
	require.Contains(t, resolved.Receipt, "群内已确认收到")

	// Second resolution on non-uncertain reply returns ErrConflict.
	_, err = s.resolveUncertainReply(ctx, issue.ID, rp.ID, "failed", "")
	require.ErrorIs(t, err, ErrConflict)

	// Report delivery uncertain resolution recomputes aggregate run status.
	run := ReportRun{
		ID:         "run-unc-1",
		TenantID:   p.TenantID,
		ScheduleID: "adhoc",
		DueAt:      now,
		Status:     "uncertain",
		Snapshot:   `{"total":1,"counts":{"open":1},"items":[]}`,
		CreatedAt:  now,
		UpdatedAt:  now,
	}
	require.NoError(t, s.db.Create(&run).Error)
	deliv := ReportRunDelivery{
		ID: "d-unc-1", TenantID: p.TenantID, RunID: run.ID, SenderChannel: "ch-1",
		TargetKey: "dm:u1", TargetKind: "dm", TargetLabel: "林敏", Status: "uncertain",
		IdempotencyKey: "k-unc-resolve", CreatedAt: now, UpdatedAt: now,
	}
	require.NoError(t, s.db.Create(&deliv).Error)

	view, err := s.resolveUncertainReportDelivery(ctx, p, run.ID, deliv.ID, "failed", "私聊未收到")
	require.NoError(t, err)
	require.Equal(t, "failed", view.Status)
	require.Equal(t, "failed", view.Deliveries[0].Status)
}
