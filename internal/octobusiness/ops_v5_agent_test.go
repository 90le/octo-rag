package octobusiness

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/Tencent/WeKnora/internal/models/chat"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
)

type stubQualityChat struct {
	reply string
}

func (c stubQualityChat) Chat(_ context.Context, _ []chat.Message, _ *chat.ChatOptions) (*types.ChatResponse, error) {
	return &types.ChatResponse{Content: c.reply}, nil
}

func (c stubQualityChat) ChatStream(
	_ context.Context,
	_ []chat.Message,
	_ *chat.ChatOptions,
) (<-chan types.StreamResponse, error) {
	return nil, nil
}
func (c stubQualityChat) GetModelName() string { return "stub-model" }
func (c stubQualityChat) GetModelID() string   { return "stub-model" }

type stubQualityModelResolver struct {
	model chat.Chat
}

func (r stubQualityModelResolver) GetChatModel(_ context.Context, _ string) (chat.Chat, error) {
	return r.model, nil
}

func TestQualityMutualExclusionAndLifecycle(t *testing.T) {
	row := qualityRow{
		ID:                 "msg-1",
		Question:           "MixReach 报价怎么算",
		Answer:             "资料中没有明确说明",
		Outcome:            "suspected_gap",
		Repeats:            3,
		UnavailableSources: 1,
		Interrupted:        true,
		SourceType:         "group",
		CreatedAt:          time.Now().UTC(),
		GroupKey:           "g1",
		userID:             "u1",
		Review: &qualityReviewView{
			State:      "done",
			Suggestion: "process",
			Topic:      "MixReach 报价",
		},
	}

	// Unhandled row matches active diagnostic & AI buckets.
	require.True(t, qualityMatches(row, "attention"))
	require.True(t, qualityMatches(row, "all"))
	require.True(t, qualityMatches(row, "process"))
	require.True(t, qualityMatches(row, "repeated"))
	require.True(t, qualityMatches(row, "abnormal"))
	require.True(t, qualityMatches(row, "unavailable"))
	require.False(t, qualityMatches(row, "dismissed"))
	require.False(t, qualityMatches(row, "done"))

	// Once human marks "无需处理" (dismiss), it MUST NOT leak into ANY other active or AI bucket!
	row.Review.Disposition = "dismiss"
	for _, excluded := range []string{
		"attention", "all", "process",
		"repeated", "abnormal", "unavailable", "watch", "dismiss",
		"uncertain", "watching", "linked", "archived", "trash",
	} {
		require.Falsef(t, qualityMatches(row, excluded), "dismissed row must not appear in %s", excluded)
	}
	require.True(t, qualityMatches(row, "dismissed"))
	require.True(t, qualityMatches(row, "done"))

	// Stats exclude dismissed item from Groups, Topics, Failed, Unavailable.
	st := qualityStats([]qualityRow{row})
	require.Equal(t, 1, st.Questions)
	require.Empty(t, st.Groups)
	require.Empty(t, st.Topics)
	require.Zero(t, st.Failed)
	require.Zero(t, st.Unavailable)

	// Once moved to watching -> ONLY watching.
	row.Review.Disposition = "watch"
	require.True(t, qualityMatches(row, "watching"))
	require.False(t, qualityMatches(row, "attention"))
	require.False(t, qualityMatches(row, "all"))
	require.False(t, qualityMatches(row, "process"))
	require.False(t, qualityMatches(row, "done"))

	// Once archived -> ONLY archived.
	row.Review.Disposition = "archived"
	require.True(t, qualityMatches(row, "archived"))
	require.False(t, qualityMatches(row, "all"))
	require.False(t, qualityMatches(row, "done"))
	require.False(t, qualityMatches(row, "trash"))

	// Once trashed -> ONLY trash.
	row.Review.Disposition = "trash"
	require.True(t, qualityMatches(row, "trash"))
	require.False(t, qualityMatches(row, "archived"))
	require.False(t, qualityMatches(row, "all"))
	require.False(t, qualityMatches(row, "done"))

	// Once deleted -> nowhere at all.
	row.Review.Disposition = "deleted"
	for _, f := range []string{"attention", "all", "done", "dismissed", "archived", "trash"} {
		require.Falsef(t, qualityMatches(row, f), "deleted row must never appear in %s", f)
	}
}

func TestQualityBatchArchiveTrashDeleteAndLinkClearsDismiss(t *testing.T) {
	s := testService(t)
	seedOpsScopes(t, s)
	ctx := consoleTestContext()

	// Seed a DM inbox turn and an issue.
	dmInput, _ := json.Marshal(map[string]any{
		"MessageType": "text", "UserID": "u-dm-1", "UserName": "测试同学",
		"Content": "请问报价表最新口径是什么", "ChatType": "direct", "Extra": map[string]string{},
	})
	dmAuth, _ := json.Marshal(map[string]any{
		"AccountID": "acc-1", "ScopeID": "", "KnowledgeBaseIDs": []string{"kb-a"},
	})
	require.NoError(t, s.db.Exec(
		`INSERT INTO octo_message_inbox (tenant_id, channel_id, message_id, input, authority, reply, state, created_at)
		 VALUES (1, 'ch-1', 'dm-msg-lifecycle', ?, ?, '请查阅报价手册', 'delivered', ?)`,
		string(dmInput), string(dmAuth), time.Now().UTC(),
	).Error)

	// Mark dismiss first.
	res, err := s.qualityBatch(
		ctx,
		qualityBatchInput{Messages: []string{"dm-msg-lifecycle"}, Action: "disposition", Value: "dismiss"},
	)
	require.NoError(t, err)
	require.Equal(t, "updated", res[0].State)

	// Cannot delete directly before trash!
	res, err = s.qualityBatch(ctx, qualityBatchInput{Messages: []string{"dm-msg-lifecycle"}, Action: "delete"})
	require.NoError(t, err)
	require.Equal(t, "changed", res[0].State)

	// Link to an issue automatically clears stale "dismiss" disposition!
	iss, err := s.createConsoleIssue(ctx, consoleIssueInput{
		Kind: "missing", KnowledgeBaseID: "kb-a", Title: "报价口径缺失",
	})
	require.NoError(t, err)
	res, err = s.qualityBatch(
		ctx,
		qualityBatchInput{Messages: []string{"dm-msg-lifecycle"}, Action: "link", Value: iss.ID},
	)
	require.NoError(t, err)
	require.Equal(t, "updated", res[0].State)
	var saved qualityReview
	require.NoError(t, s.db.Where("tenant_id = 1 AND message_id = ?", "dm-msg-lifecycle").Take(&saved).Error)
	require.Equal(t, iss.ID, saved.IssueID)
	require.Equal(t, "", saved.Disposition)

	// Unlink clears issue_id cleanly.
	res, err = s.qualityBatch(ctx, qualityBatchInput{Messages: []string{"dm-msg-lifecycle"}, Action: "unlink"})
	require.NoError(t, err)
	require.Equal(t, "updated", res[0].State)
	require.NoError(t, s.db.Where("tenant_id = 1 AND message_id = ?", "dm-msg-lifecycle").Take(&saved).Error)
	require.Equal(t, "", saved.IssueID)

	// Archive -> Trash -> Delete succeeds and permanently hides row from queryQualityV3.
	res, err = s.qualityBatch(ctx, qualityBatchInput{Messages: []string{"dm-msg-lifecycle"}, Action: "archive"})
	require.NoError(t, err)
	require.Equal(t, "updated", res[0].State)

	res, err = s.qualityBatch(ctx, qualityBatchInput{Messages: []string{"dm-msg-lifecycle"}, Action: "trash"})
	require.NoError(t, err)
	require.Equal(t, "updated", res[0].State)

	trashPage, err := s.queryQualityV3(
		ctx,
		"",
		qualityFilterV3{qualityFilter: qualityFilter{Outcome: "trash"}, IncludeDM: true},
	)
	require.NoError(t, err)
	require.Equal(t, 1, trashPage.Total)

	res, err = s.qualityBatch(ctx, qualityBatchInput{Messages: []string{"dm-msg-lifecycle"}, Action: "delete"})
	require.NoError(t, err)
	require.Equal(t, "updated", res[0].State)

	trashAfter, err := s.queryQualityV3(
		ctx,
		"",
		qualityFilterV3{qualityFilter: qualityFilter{Outcome: "trash"}, IncludeDM: true},
	)
	require.NoError(t, err)
	require.Equal(t, 0, trashAfter.Total)
}

func TestIssueLifecycleQueuesAutoArchiveAndTrashDelete(t *testing.T) {
	s := testService(t)
	ctx := consoleTestContext()

	claimTrue := true
	iss1, err := s.createConsoleIssue(ctx, consoleIssueInput{
		Kind: "missing", KnowledgeBaseID: "kb-a", Title: "初始标题", ClaimSelf: &claimTrue,
	})
	require.NoError(t, err)

	// Edit title & kind + resolve with AutoArchive=true.
	newTitle := "更新后故障标题"
	newKind := "bug"
	updated, err := s.UpdateIssue(ctx, iss1.ID, IssueUpdate{
		Status: "resolved", Note: "已修复", Title: &newTitle, Kind: &newKind, AutoArchive: true,
	})
	require.NoError(t, err)
	require.Equal(t, "更新后故障标题", updated.Title)
	require.Equal(t, "bug", updated.Kind)
	require.Equal(t, "archived", updated.ArchiveState)

	// Verify open/done/archive counts.
	openPage, err := s.ListIssues(ctx, IssueFilter{Visibility: "open"})
	require.NoError(t, err)
	require.EqualValues(t, 0, openPage.Total)
	require.EqualValues(t, 1, openPage.Counts["archive"])

	// Second issue: resolve without AutoArchive -> moves into "done" queue, NOT "open".
	iss2, err := s.createConsoleIssue(ctx, consoleIssueInput{
		Kind: "suggestion", KnowledgeBaseID: "kb-a", Title: "待删除测试单",
	})
	require.NoError(t, err)
	_, err = s.UpdateIssue(ctx, iss2.ID, IssueUpdate{Status: "resolved", Note: "办结"})
	require.NoError(t, err)
	donePage, err := s.ListIssues(ctx, IssueFilter{Visibility: "done"})
	require.NoError(t, err)
	require.EqualValues(t, 1, donePage.Total)
	require.Equal(t, iss2.ID, donePage.Items[0].ID)

	// Permanent delete MUST fail while not in trash!
	require.ErrorIs(t, s.deleteTrashedIssue(ctx, iss2.ID), ErrConflict)

	// Move to trash, then permanent delete succeeds and cleans events.
	fresh2, _, err := s.GetIssue(ctx, iss2.ID)
	require.NoError(t, err)
	res, err := s.batchIssues(ctx, issueBatchInput{
		Targets: []issueBatchTarget{{ID: fresh2.ID, UpdatedAt: fresh2.UpdatedAt}},
		Action:  "trash",
	})
	require.NoError(t, err)
	require.Equal(t, "updated", res[0].State)

	require.NoError(t, s.deleteTrashedIssue(ctx, iss2.ID))
	_, _, err = s.GetIssue(ctx, iss2.ID)
	require.Error(t, err)
	var leftEvents int64
	require.NoError(t, s.db.Model(&IssueEvent{}).Where("issue_id = ?", iss2.ID).Count(&leftEvents).Error)
	require.Zero(t, leftEvents)
}

func TestBackgroundWorkerReviewsPrivateDMAndAgentTriageEndToEnd(t *testing.T) {
	s := testService(t)
	seedOpsScopes(t, s)
	ctx := consoleTestContext()

	// Enable quality worker settings.
	_, err := s.writeQualitySettings(ctx, stubQualityModelResolver{model: stubQualityChat{}}, qualitySettings{
		Enabled: true, ModelID: "stub-model", PerRun: 8, DailyLimit: 50, SamplePercent: 100,
	})
	require.NoError(t, err)

	insertInbox := func(msgID, chatType, scopeID, q, a, state string) {
		inJSON, _ := json.Marshal(map[string]any{
			"MessageType": "text", "UserID": "u-" + msgID, "UserName": "用户",
			"Content": q, "ChatType": chatType, "Extra": map[string]string{},
		})
		authJSON, _ := json.Marshal(map[string]any{
			"AccountID": "acc-1", "ScopeID": scopeID, "KnowledgeBaseIDs": []string{"kb-a"},
		})
		require.NoError(t, s.db.Exec(
			`INSERT INTO octo_message_inbox (tenant_id, channel_id, message_id, input, authority, reply, state, `+
				`created_at)
			 VALUES (1, 'ch-1', ?, ?, ?, ?, ?, ?)`,
			msgID,
			string(inJSON),
			string(authJSON),
			a,
			state,
			time.Now().UTC(),
		).Error)
	}

	// Seed 1 private DM that has NOT been reviewed yet (should be picked up by background worker!).
	insertInbox("dm-auto-1", "direct", "", "MixReach 跨城市计价规则是什么", "资料中没有明确说明跨城市计价", "delivered")
	// Seed 1 private DM already dismissed by human (worker MUST skip it!).
	insertInbox("dm-dismissed-skip", "direct", "", "你好在吗", "您好，请问有什么可以帮您", "delivered")
	require.NoError(t, s.db.Create(&qualityReview{
		TenantID: 1, ChannelID: "ch-1", ScopeID: "", MessageID: "dm-dismissed-skip",
		Disposition: "dismiss", UpdatedAt: time.Now().UTC(),
	}).Error)

	// Stub LLM returns JSON wrapped in prose & uppercase fence with normalized whitespace quote!
	llmOut := "分析完成：\n```JSON\n" + `{
		"category": "missing",
		"topic": "MixReach 报价",
		"title": "缺少 MixReach 跨城市计价规则",
		"reason": "当前知识库未写明跨城市计价口径",
		"suggestion": "补充跨城市计价说明",
		"confidence": "high",
		"issue_kind": "missing",
		"root_cause": "material",
		"suggested_reply": "我们正在补充跨城市计价口径，稍后同步给您。",
		"evidence": [{"ref": "A1", "quote": "资料中没有明确说明跨城市计价"}]
	}` + "\n```"

	models := stubQualityModelResolver{model: stubQualityChat{reply: llmOut}}
	require.NoError(t, s.runQualityReviewsForTenant(context.Background(), 1, models))

	var dmRev qualityReview
	require.NoError(t, s.db.Where("tenant_id = 1 AND message_id = ?", "dm-auto-1").Take(&dmRev).Error)
	require.Equal(t, "done", dmRev.State)
	require.Equal(t, "process", dmRev.Suggestion)
	require.Equal(t, "MixReach 报价", dmRev.Topic)
	view := dmRev.view()
	require.Equal(t, "high", view.Confidence)
	require.Equal(t, "missing", view.IssueKind)
	require.NotEmpty(t, view.SuggestedReply)

	// Dismissed DM was NEVER queued or reviewed!
	var skipRev qualityReview
	require.NoError(t, s.db.Where("tenant_id = 1 AND message_id = ?", "dm-dismissed-skip").Take(&skipRev).Error)
	require.Equal(t, "", skipRev.State)

	// Now test Agent Triage Preview + Apply across 4 scenarios!
	insertInbox("triage-ok", "direct", "", "CBP 产品是什么", "CBP 是秒针内容营销监测产品", "delivered")
	require.NoError(t, s.db.Create(&qualityReview{
		TenantID: 1, ChannelID: "ch-1", ScopeID: "", MessageID: "triage-ok", LibraryID: "kb-a",
		State: "done", Suggestion: "dismiss", UpdatedAt: time.Now().UTC(),
	}).Error)

	insertInbox("triage-watch", "direct", "", "偶尔导出变慢", "请稍后重试", "delivered")
	require.NoError(t, s.db.Create(&qualityReview{
		TenantID: 1, ChannelID: "ch-1", ScopeID: "", MessageID: "triage-watch", LibraryID: "kb-a",
		State: "done", Suggestion: "watch", UpdatedAt: time.Now().UTC(),
	}).Error)

	// Existing open issue matching dm-auto-1!
	existingIss, err := s.createConsoleIssue(ctx, consoleIssueInput{
		Kind: "missing", KnowledgeBaseID: "kb-a", Title: "MixReach 跨城市计价规则是什么",
	})
	require.NoError(t, err)

	// Failed/interrupted turn with no matching issue -> R06 must propose bug!
	insertInbox("triage-bug", "direct", "", "私有化部署升级报错 502 怎么处理", "", "failed")

	preview, err := s.previewAgentTriage(ctx, agentTriageFilterInput{})
	require.NoError(t, err)
	require.Len(t, preview.AutoDismiss, 1)
	require.Equal(t, "triage-ok", preview.AutoDismiss[0].MessageID)
	require.Len(t, preview.AutoWatch, 1)
	require.Equal(t, "triage-watch", preview.AutoWatch[0].MessageID)
	require.Len(t, preview.AutoLink, 1)
	require.Equal(t, "dm-auto-1", preview.AutoLink[0].MessageID)
	require.Equal(t, existingIss.ID, preview.AutoLink[0].TargetIssueID)
	require.Len(t, preview.CreateIssue, 1)
	require.Equal(t, "triage-bug", preview.CreateIssue[0].MessageID)
	require.Equal(t, "bug", preview.CreateIssue[0].SuggestedKind)

	// Apply the previewed plan!
	applied, err := s.applyAgentTriage(ctx, models, agentTriageApplyInput{
		DismissIDs: []string{"triage-ok"},
		WatchIDs:   []string{"triage-watch"},
		Links: []struct {
			MessageID string `json:"message_id"`
			IssueID   string `json:"issue_id"`
		}{{MessageID: "dm-auto-1", IssueID: existingIss.ID}},
		CreateIssues: []struct {
			MessageID       string `json:"message_id"`
			ScopeID         string `json:"scope_id"`
			ChannelID       string `json:"channel_id"`
			IsDirect        bool   `json:"is_direct"`
			Title           string `json:"title"`
			KnowledgeBaseID string `json:"knowledge_base_id"`
			Kind            string `json:"kind"`
			Note            string `json:"note"`
			Topic           string `json:"topic"`
		}{{
			MessageID: "triage-bug", ChannelID: "ch-1", IsDirect: true,
			Title: "私有化部署升级报错 502", KnowledgeBaseID: "kb-a", Kind: "bug",
			Note: "中断故障", Topic: "系统故障",
		}},
		ClaimCreated: true,
	})
	require.NoError(t, err)
	require.Equal(t, 1, applied.Dismissed)
	require.Equal(t, 1, applied.Watched)
	require.Equal(t, 1, applied.Linked)
	require.Equal(t, 1, applied.CreatedIssues)

	// After applying, ZERO items remain in active "attention" bucket!
	attPage, err := s.queryQualityV3(
		ctx,
		"",
		qualityFilterV3{qualityFilter: qualityFilter{Outcome: "attention"}, IncludeDM: true},
	)
	require.NoError(t, err)
	require.Equal(t, 0, attPage.Total)
	require.Equal(t, 2, attPage.Stats.Counts["dismissed"]) // dm-dismissed-skip + triage-ok
	require.Equal(t, 1, attPage.Stats.Counts["watching"])
	require.Equal(t, 2, attPage.Stats.Counts["linked"])
}

func TestQualityReviewFixesAndHighQuotaLimits(t *testing.T) {
	s := testService(t)
	seedOpsScopes(t, s)
	ctx := consoleTestContext()
	now := time.Now().UTC()
	require.NoError(
		t,
		s.db.Exec(
			"INSERT OR IGNORE INTO octo_scopes (id, tenant_id, account_id, group_id, subarea_id, display_name, "+
				"sync_status, name_source, verified_at,created_at,updated_at) VALUES ('sc-nobind', 1, 'acc-1', 'g-1', 'sub-1', "+
				"'测试专区', 'verified', 'octo', ?,CURRENT_TIMESTAMP,CURRENT_TIMESTAMP)",
			now,
		).Error,
	)

	// 1. High quota caps (per_run up to 100, daily_limit up to 10000).
	models := stubQualityModelResolver{model: stubQualityChat{reply: `{
		"category":"missing",
		"topic":"报价口径",
		"title":"缺少新版本阶梯报价",
		"reason":"现有答复未提供最新阶梯价",
		"suggestion":"补充最新报价表",
		"confidence":"high",
		"issue_kind":"missing",
		"root_cause":"material",
		"evidence":[{"ref":"A1","quote":"**这是经过模型轻微改写的引文**..."}]
	}`}}
	savedCfg, err := s.writeQualitySettings(ctx, models, qualitySettings{
		Enabled: true, ModelID: "stub-model", PerRun: 50, DailyLimit: 2000, SamplePercent: 100,
	})
	require.NoError(t, err)
	require.Equal(t, 50, savedCfg.PerRun)
	require.Equal(t, 2000, savedCfg.DailyLimit)
	_, err = s.writeQualitySettings(ctx, models, qualitySettings{
		Enabled: true, ModelID: "stub-model", PerRun: 50, DailyLimit: 10001, SamplePercent: 100,
	})
	require.ErrorIs(t, err, ErrInvalid)

	// 2. DM turn with authority.ScopeID = "dm:u-legacy":
	//    (a) batch review writes canonical scope_id = ""
	//    (b) pre-existing legacy row with scope_id = "dm:u-legacy" ALSO executes to state='done'
	dmInput := `{"MessageType":"text","UserID":"u-legacy","UserName":"王五","Content":"阶梯报价是多少","ChatType":"direct"}`
	dmAuth := `{"AccountID":"acc-1","ScopeID":"dm:u-legacy","KnowledgeBaseIDs":["kb-a"]}`
	require.NoError(
		t,
		s.db.Exec(
			"INSERT INTO octo_message_inbox (tenant_id, channel_id, message_id, input, authority, reply, state, "+
				"created_at) VALUES (1,'ch-1','dm-batch-1',?,?,?,'delivered',?)",
			dmInput,
			dmAuth,
			"目前资料里没有阶梯报价明细。",
			now,
		).Error,
	)
	require.NoError(
		t,
		s.db.Exec(
			"INSERT INTO octo_message_inbox (tenant_id, channel_id, message_id, input, authority, reply, state, "+
				"created_at) VALUES (1,'ch-1','dm-legacy-1',?,?,?,'delivered',?)",
			dmInput,
			dmAuth,
			"暂未找到该报价文档。",
			now,
		).Error,
	)

	// Enqueue dm-batch-1 via qualityBatch -> must canonicalize scope_id to ""!
	batchRes, err := s.qualityBatch(ctx, qualityBatchInput{Action: "review", Messages: []string{"dm-batch-1"}})
	require.NoError(t, err)
	require.Len(t, batchRes, 1)
	require.Equal(t, "updated", batchRes[0].State)
	var batchRow qualityReview
	require.NoError(t, s.db.Where("tenant_id = 1 AND message_id = ?", "dm-batch-1").Take(&batchRow).Error)
	require.Equal(t, "", batchRow.ScopeID)

	// Insert legacy dm:u-legacy queued row directly (reproducing pre-fix production rows).
	require.NoError(t, s.db.Create(&qualityReview{
		TenantID: 1, ChannelID: "ch-1", ScopeID: "dm:u-legacy", MessageID: "dm-legacy-1",
		LibraryID: "kb-a", State: "queued", UpdatedAt: now,
	}).Error)

	// 3. Group turn in a scope that has NO octo_scope_bindings (reproducing ce36431b failures).
	grpInput := `{"MessageType":"text","UserID":"u-2","UserName":"李四","Content":"Media Studio 支持导出吗",` +
		`"ChatType":"group"}`
	grpAuth := `{"AccountID":"acc-1","ScopeID":"sc-nobind","KnowledgeBaseIDs":["kb-a"]}`
	require.NoError(
		t,
		s.db.Exec(
			"INSERT INTO octo_message_inbox (tenant_id, channel_id, message_id, input, authority, reply, state, "+
				"created_at) VALUES (1,'ch-1','grp-nobind-1',?,?,?,'delivered',?)",
			grpInput,
			grpAuth,
			"当前文档未说明导出上限。",
			now,
		).Error,
	)
	require.NoError(t, s.db.Create(&qualityReview{
		TenantID: 1, ChannelID: "ch-1", ScopeID: "sc-nobind", MessageID: "grp-nobind-1",
		LibraryID: "kb-a", State: "queued", UpdatedAt: now,
	}).Error)

	// Run worker -> ALL 3 must complete cleanly with state='done' (even with drifted LLM quote)!
	require.NoError(t, s.runQualityReviews(ctx, models))
	for _, msgID := range []string{"dm-batch-1", "dm-legacy-1", "grp-nobind-1"} {
		var rv qualityReview
		require.NoError(t, s.db.Where("tenant_id = 1 AND message_id = ?", msgID).Take(&rv).Error)
		require.Equal(t, "done", rv.State, "expected done for %s", msgID)
		require.Equal(t, "process", rv.Suggestion)
		require.Equal(t, "报价口径", rv.Topic)
	}
}
