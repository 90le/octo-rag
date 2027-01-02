package octo

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Tencent/WeKnora/internal/im"
	"github.com/Tencent/WeKnora/internal/im/octo/format"
	"github.com/Tencent/WeKnora/internal/octobusiness"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
)

const teamCardTaskID = "012345abcdef"

type teamCardFrame struct {
	MessageID   string `json:"message_id"`
	ChannelID   string `json:"channel_id"`
	ChannelType int    `json:"channel_type"`
	ClientID    string `json:"client_msg_no"`
	ContentEdit string `json:"content_edit"`
	Sequence    int64  `json:"card_seq"`
	Transient   bool   `json:"transient"`
	Payload     struct {
		Type    int             `json:"type"`
		Profile string          `json:"profile"`
		Plain   string          `json:"plain"`
		Card    json.RawMessage `json:"card"`
	} `json:"payload"`
}

type teamCardFixture struct {
	adapter        *Adapter
	msg            *im.IncomingMessage
	policy         atomic.Pointer[im.OctoTeamPolicy]
	revoked        atomic.Bool
	failedEdits    atomic.Int32
	holdPending    atomic.Bool
	releasePending chan struct{}
	sends, edits   chan teamCardFrame
	events         atomic.Value
}

func newTeamCardFixture(t *testing.T, profile string) *teamCardFixture {
	t.Helper()
	a, msg := durableAdapter(t)
	return bindTeamCardFixture(t, a, msg, profile)
}

func bindTeamCardFixture(t *testing.T, a *Adapter, msg *im.IncomingMessage, profile string) *teamCardFixture {
	t.Helper()
	a.setGroupProgressDelayForTest(25 * time.Millisecond)
	a.setProgressCoalesceIntervalForTest(25 * time.Millisecond)
	fixture := &teamCardFixture{adapter: a, msg: msg, sends: make(chan teamCardFrame, 8), edits: make(chan teamCardFrame, 32)}
	fixture.releasePending = make(chan struct{})
	cfg := im.DefaultOctoTeamPolicy()
	fixture.policy.Store(&cfg)
	fixture.events.Store(`{"results":[]}`)
	a.policy = func(_ context.Context, _ *im.IMChannel, call *im.IncomingMessage) (*im.ExecutionScope, error) {
		if fixture.revoked.Load() {
			return nil, im.ErrScopeDenied
		}
		return &im.ExecutionScope{
			ScopeID: "scope", AccountID: "account", Revision: "r",
			TeamPolicy: fixture.policy.Load(), CanManageScope: call.UserID == "manager", KnowledgeBaseIDs: []string{"kb"},
		}, nil
	}
	require.NoError(t, a.accept(t.Context(), msg, func(context.Context, *im.IncomingMessage) error { return nil }))
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/bot/card/profile":
			_, _ = w.Write([]byte(profile))
		case "/v1/bot/events":
			response, _ := fixture.events.Load().(string)
			_, _ = w.Write([]byte(response))
		case "/v1/bot/sendMessage", "/v1/bot/message/edit":
			var frame teamCardFrame
			if err := json.NewDecoder(r.Body).Decode(&frame); err != nil {
				t.Errorf("invalid frame: %v", err)
				http.Error(w, "bad frame", http.StatusBadRequest)
				return
			}
			if r.URL.Path == "/v1/bot/sendMessage" {
				fixture.sends <- frame
				_, _ = w.Write([]byte(`{"message_id":"123456"}`))
				return
			}
			fixture.edits <- frame
			if fixture.holdPending.CompareAndSwap(true, false) {
				select {
				case <-fixture.releasePending:
				case <-r.Context().Done():
					return
				}
			}
			if fixture.failedEdits.Load() > 0 {
				fixture.failedEdits.Add(-1)
				http.Error(w, "temporary", http.StatusServiceUnavailable)
				return
			}
			_, _ = w.Write([]byte(`{}`))
		default:
			t.Errorf("unexpected request: %s", r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	a.api.base = srv.URL
	return fixture
}

func (f *teamCardFixture) start(t *testing.T) *progressCard {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	ctx = im.WithTeamProgressConfig(ctx, teamCardTaskID, *f.policy.Load(), "feedback", "product_data", "competitors", "strategy")
	card, ok := f.adapter.StartProcessingProgress(ctx, f.msg).(*progressCard)
	if !ok {
		cancel()
		t.Fatal("team progress was not started")
	}
	t.Cleanup(func() {
		card.Finish(im.ProcessingFailed)
		cancel()
		select {
		case <-card.done:
		case <-time.After(3 * time.Second):
			t.Error("progress worker did not exit")
		}
	})
	return card
}

func teamCardRead(t *testing.T, frames <-chan teamCardFrame) teamCardFrame {
	t.Helper()
	select {
	case frame := <-frames:
		return frame
	case <-time.After(4 * time.Second):
		t.Fatal("missing progress frame")
		return teamCardFrame{}
	}
}

func awaitTeamCardDone(t *testing.T, card *progressCard) {
	t.Helper()
	select {
	case <-card.done:
	case <-time.After(4 * time.Second):
		t.Fatal("progress worker timed out")
	}
}

func TestTeamProgressWireBoundsForLargestTeam(t *testing.T) {
	t.Parallel()
	cfg := im.TeamProgressConfig{TaskID: teamCardTaskID, Policy: im.DefaultOctoTeamPolicy()}
	for range types.MaxCollaborationMembers {
		cfg.PlannedNames = append(cfg.PlannedNames, "competitors")
	}
	card := &progressCard{
		message: &im.IncomingMessage{ChatType: im.ChatTypeGroup},
		team:    newTeamProgress(cfg, time.Now()),
	}
	for _, state := range []string{"reasoning", "answering", "completed", "stopped", "error"} {
		res, ok := card.renderCard(CardModeCompact, "id", state, nil, false, false, false, false, false, format.DefaultProgressMaxPayloadBytes, 64)
		require.True(t, ok, "state %s must fit in 16 KiB", state)
		raw, err := json.Marshal(res.Payload)
		require.NoError(t, err)
		require.Less(t, len(raw), format.DefaultProgressMaxPayloadBytes)
		if state != "stopped" {
			require.Contains(t, string(raw), "智能体分工")
			require.Contains(t, string(raw), "成员 16")
		}
	}
}

func TestTeamProgressReceiptRecoveryKeepsTerminalMeaning(t *testing.T) {
	t.Parallel()
	for _, outcome := range []im.ProcessingResult{im.ProcessingStopped, im.ProcessingFailed} {
		t.Run(string(outcome), func(t *testing.T) {
			f := newTeamCardFixture(t, supportedProgressProfile)
			card := f.start(t)
			teamCardRead(t, f.sends)
			require.NoError(t, f.adapter.SendReply(t.Context(), f.msg, &im.ReplyMessage{Content: "receipt", IsFinal: true}))
			teamCardRead(t, f.sends)
			f.failedEdits.Store(1)
			card.Finish(outcome)
			awaitTeamCardDone(t, card)
			initial := teamCardRead(t, f.edits)
			f.adapter.recoverProgressCards(t.Context())
			recovered := teamCardRead(t, f.edits)
			require.False(t, initial.Transient)
			require.False(t, recovered.Transient)
			require.Equal(t, initial.MessageID, recovered.MessageID)
			if outcome == im.ProcessingStopped {
				require.Contains(t, initial.ContentEdit, "已中断")
				require.Contains(t, recovered.ContentEdit, "已中断")
			} else {
				require.Contains(t, initial.ContentEdit, "未完成")
				require.Contains(t, recovered.ContentEdit, "未完成")
			}
			require.NotContains(t, recovered.ContentEdit, "回复已发送")
			require.NotContains(t, recovered.ContentEdit, "协作已回复")
			require.Empty(t, f.sends)
		})
	}
}

func TestTeamProgressCardCoalescesDeliversAndRecovers(t *testing.T) {
	t.Parallel()
	fixture := newTeamCardFixture(t, supportedProgressProfile)
	a, msg := fixture.adapter, fixture.msg
	card := fixture.start(t)
	first := teamCardRead(t, fixture.sends)
	require.Eventually(t, func() bool { return im.TeamProgressVisible(card) }, 2*time.Second, 10*time.Millisecond)
	require.Equal(t, 17, first.Payload.Type)
	require.Equal(t, format.CardProfileOctoV1, first.Payload.Profile)
	require.Equal(t, msg.ChatID, first.ChannelID)
	require.Equal(t, 5, first.ChannelType)
	require.NotEmpty(t, first.ClientID)
	for _, label := range []string{
		"智能体分工", "客户反馈", "产品数据", "竞品研究", "产品策略", "已启动 0/4", "排队中",
		"查看详情 " + teamCardTaskID, "停止任务 " + teamCardTaskID, "/stop", "补充指令 " + teamCardTaskID, "已用时",
	} {
		require.Contains(t, string(first.Payload.Card), label)
	}

	// A burst produces only the newest frame. Mutating the input after
	// publication must not mutate the display or reintroduce unsafe data.
	status := types.ChannelCollaborationStatus{GroupID: "private-group", Revision: 1, Tasks: []types.ChannelCollaborationTask{
		{Name: "feedback", Status: "running", Started: true, Phase: "tool_running", ToolName: "search_knowledge", RunID: "private-run", Role: "private-role"},
		{Name: "product_data", Status: "waiting", Started: true},
		{Name: "competitors", Status: "succeeded", Started: true},
		{Name: "private-name", Status: "queued", ToolName: "private-params"},
	}}
	require.False(t, card.ReportTeamProgress("ffffffffffff", status))
	require.True(t, card.ReportTeamProgress(teamCardTaskID, status))
	for revision := int64(2); revision <= 80; revision++ {
		status.Revision = revision
		require.False(t, card.ReportTeamProgress(teamCardTaskID, status))
	}
	status.Tasks[0].Status = "failed"
	require.False(t, card.ReportTeamProgress(teamCardTaskID, status))
	status.Revision = 12
	require.False(t, card.ReportTeamProgress(teamCardTaskID, status))
	status.GroupID, status.Revision = "other", 81
	require.False(t, card.ReportTeamProgress(teamCardTaskID, status))
	card.Report("knowledge:failed")
	second := teamCardRead(t, fixture.edits)
	require.Equal(t, "123456", second.MessageID)
	require.Equal(t, first.ChannelID, second.ChannelID)
	require.Equal(t, first.ChannelType, second.ChannelType)
	require.True(t, second.Transient)
	require.Positive(t, second.Sequence)
	for _, label := range []string{"正在检索知识库", "等待审批", "已启动 3/4", "已完成 1/4", "1 项待回应"} {
		require.Contains(t, second.ContentEdit, label)
	}
	require.NotContains(t, second.ContentEdit, "private")
	require.NotContains(t, second.ContentEdit, "Original question")
	require.NotContains(t, second.ContentEdit, "执行失败")

	status.GroupID = "private-group"
	for i := range status.Tasks {
		status.Tasks[i].Started = true
		status.Tasks[i].Status = "succeeded"
	}
	require.True(t, card.ReportTeamProgress(teamCardTaskID, status))
	collected := teamCardRead(t, fixture.edits)
	require.True(t, collected.Transient)
	require.Contains(t, collected.ContentEdit, "子任务已结束")
	require.NotContains(t, collected.ContentEdit, "正在汇总")
	card.Report("answer")
	third := teamCardRead(t, fixture.edits)
	require.True(t, third.Transient)
	require.Equal(t, second.MessageID, third.MessageID)
	require.Greater(t, third.Sequence, second.Sequence)
	require.Contains(t, third.ContentEdit, "主智能体正在汇总")
	require.NotContains(t, third.ContentEdit, "100%")

	// Simulate an acknowledged reply followed by an interrupted card edit.
	require.NoError(t, a.SendReply(t.Context(), msg, &im.ReplyMessage{Content: "private-answer", IsFinal: true}))
	reply := teamCardRead(t, fixture.sends)
	require.Equal(t, 1, reply.Payload.Type)
	require.NotEqual(t, first.ClientID, reply.ClientID)
	fixture.failedEdits.Store(1)
	card.ReportTeamResult(7, 2)
	card.Finish(im.ProcessingCompleted)
	card.Finish(im.ProcessingFailed)
	awaitTeamCardDone(t, card)
	status.Revision++
	require.False(t, card.ReportTeamProgress(teamCardTaskID, status))
	last := teamCardRead(t, fixture.edits)
	require.False(t, last.Transient)
	require.Greater(t, last.Sequence, third.Sequence)
	for _, label := range []string{"已完成", "参与 4 个智能体", "引用 7 条", "附件 2 个", "继续追问 " + teamCardTaskID, "已用时"} {
		require.Contains(t, last.ContentEdit, label)
	}
	require.NotContains(t, last.ContentEdit, "private")
	raw := inboxRow(t, a, msg.MessageID).Input
	require.NotContains(t, raw, "private")
	require.NotContains(t, raw, "octo_progress_closed")
	a.recoverProgressCards(t.Context())
	a.recoverProgressCards(t.Context())
	recovered := teamCardRead(t, fixture.edits)
	require.Greater(t, recovered.Sequence, last.Sequence)
	require.Equal(t, second.MessageID, recovered.MessageID)
	// Compare rendered AdaptiveCard bodies (card_seq differs monotonically).
	var lastMap, recMap map[string]any
	require.NoError(t, json.Unmarshal([]byte(last.ContentEdit), &lastMap))
	require.NoError(t, json.Unmarshal([]byte(recovered.ContentEdit), &recMap))
	delete(lastMap, "card_seq")
	delete(recMap, "card_seq")
	lastCard, _ := json.Marshal(lastMap)
	recCard, _ := json.Marshal(recMap)
	require.JSONEq(t, string(lastCard), string(recCard))
	require.Empty(t, fixture.sends)
	require.Empty(t, fixture.edits)
	require.Contains(t, inboxRow(t, a, msg.MessageID).Input, "octo_progress_closed")
}

func TestTeamProgressCardRechecksDisplayAndDelivery(t *testing.T) {
	t.Parallel()
	fixture := newTeamCardFixture(t, supportedProgressProfile)
	card := fixture.start(t)
	teamCardRead(t, fixture.sends)
	cfg := im.DefaultOctoTeamPolicy()
	cfg.ShowNames, cfg.ShowTools = false, false
	fixture.policy.Store(&cfg)
	fixture.failedEdits.Store(1)
	status := types.ChannelCollaborationStatus{GroupID: "g", Revision: 1, Tasks: []types.ChannelCollaborationTask{
		{Name: "strategy", Status: "running", Started: true, ToolName: "read_document", Phase: "tool_running"},
	}}
	require.True(t, card.ReportTeamProgress(teamCardTaskID, status))
	failed := teamCardRead(t, fixture.edits)
	retried := teamCardRead(t, fixture.edits)
	require.Equal(t, failed.MessageID, retried.MessageID)
	require.Greater(t, retried.Sequence, failed.Sequence)
	require.Contains(t, retried.ContentEdit, "成员 1")
	require.NotContains(t, retried.ContentEdit, "产品策略")
	require.NotContains(t, retried.ContentEdit, "文档")
	require.NoError(t, fixture.adapter.inboxQuery(t.Context(), fixture.msg.MessageID).UpdateColumn("state", "reply_pending").Error)
	card.ReportTeamResult(0, 0)
	card.Finish(im.ProcessingCompleted)
	awaitTeamCardDone(t, card)
	last := teamCardRead(t, fixture.edits)
	require.False(t, last.Transient)
	require.Contains(t, last.ContentEdit, "未完成")
	require.NotContains(t, last.ContentEdit, "引用 0")
	require.NotContains(t, inboxRow(t, fixture.adapter, fixture.msg.MessageID).Input, "octo_progress_closed")
	require.NoError(t, fixture.adapter.inboxQuery(t.Context(), fixture.msg.MessageID).UpdateColumn("state", "delivered").Error)
	fixture.adapter.recoverProgressCards(t.Context())
	late := teamCardRead(t, fixture.edits)
	require.False(t, late.Transient)
	require.Contains(t, late.ContentEdit, "已完成")
	require.Contains(t, late.ContentEdit, "引用 0 条")
	require.Contains(t, late.ContentEdit, "附件 0 个")
	require.Empty(t, fixture.sends)
}

func TestTeamProgressDeliveryAckRacingFinalEdit(t *testing.T) {
	t.Parallel()
	f := newTeamCardFixture(t, supportedProgressProfile)
	ctx, a, msg := t.Context(), f.adapter, f.msg
	claimed, err := a.ClaimTeamTurn(ctx, msg, teamCardTaskID)
	require.NoError(t, err)
	require.True(t, claimed)
	card := f.start(t)
	teamCardRead(t, f.sends)
	require.Eventually(t, card.TeamProgressVisible, 2*time.Second, 10*time.Millisecond)
	require.NoError(t, a.inboxQuery(ctx, msg.MessageID).Updates(map[string]any{
		"state": "reply_pending", "reply": "original answer", "attempts": 1, "error_code": "send_failed",
	}).Error)
	f.holdPending.Store(true)
	card.ReportTeamResult(3, 1)
	card.Finish(im.ProcessingFailed)
	pending := teamCardRead(t, f.edits)
	require.Contains(t, pending.ContentEdit, "投递待确认")
	a.recoverInbox(ctx, func(context.Context, *im.IncomingMessage) error {
		t.Fatal("pending team dispatched again")
		return nil
	})
	require.Equal(t, 1, teamCardRead(t, f.sends).Payload.Type)
	require.Equal(t, "delivered", inboxRow(t, a, msg.MessageID).State)
	close(f.releasePending)
	awaitTeamCardDone(t, card)
	final := teamCardRead(t, f.edits)
	require.Equal(t, pending.MessageID, final.MessageID)
	require.False(t, final.Transient)
	require.Contains(t, final.ContentEdit, "已完成")
	require.Greater(t, final.Sequence, pending.Sequence)
	require.Contains(t, final.ContentEdit, "引用 3 条")
	a.recoverProgressCards(ctx)
	require.Empty(t, f.sends)
	require.Empty(t, f.edits)
}

func TestTeamProgressCardGateAndCapabilityFallback(t *testing.T) {
	t.Parallel()
	for _, profile := range []string{
		`{"enabled":false}`,
		strings.Replace(supportedProgressProfile, `"max_payload_bytes":16384`, `"max_payload_bytes":100`, 1),
		strings.Replace(supportedProgressProfile, `"display_enabled":true`, `"display_enabled":false`, 1),
		strings.Replace(supportedProgressProfile, `"card_version":"1.5"`, `"card_version":"9.0"`, 1),
		strings.Replace(supportedProgressProfile, `"profiles":["octo/v1","octo/v2"]`, `"profiles":["octo/v2"]`, 1),
	} {
		fixture := newTeamCardFixture(t, profile)
		card := fixture.start(t)
		awaitTeamCardDone(t, card)
		require.False(t, im.TeamProgressVisible(card))
		require.Empty(t, fixture.sends)
		require.Empty(t, fixture.edits)
		require.NoError(t, fixture.adapter.SendReply(t.Context(), fixture.msg, &im.ReplyMessage{Content: "answer", IsFinal: true}))
		require.Equal(t, 1, teamCardRead(t, fixture.sends).Payload.Type)
		require.Empty(t, fixture.sends)
	}
	fixture := newTeamCardFixture(t, supportedProgressProfile)
	cfg := im.DefaultOctoTeamPolicy()
	cfg.ProgressCard = false
	ctx := im.WithTeamProgressConfig(t.Context(), teamCardTaskID, cfg)
	require.Nil(t, fixture.adapter.StartProcessingProgress(ctx, fixture.msg))
	card := fixture.start(t)
	teamCardRead(t, fixture.sends)
	fixture.policy.Store(&cfg)
	card.Finish(im.ProcessingStopped)
	awaitTeamCardDone(t, card)
	require.Empty(t, fixture.edits)
}

func TestTeamProgressInboxAndDeliveredContext(t *testing.T) {
	t.Parallel()
	assertTeamProgressInbox(t, newTeamCardFixture(t, supportedProgressProfile))
}

func assertTeamProgressInbox(t *testing.T, fixture *teamCardFixture) {
	t.Helper()
	a, msg, ctx := fixture.adapter, fixture.msg, t.Context()
	claimed, err := a.ClaimTeamTurn(ctx, msg, teamCardTaskID)
	require.NoError(t, err)
	require.True(t, claimed)
	stale := inboxRow(t, a, msg.MessageID)
	card := &progressCard{adapter: a, message: msg}
	require.NoError(t, card.saveProgress(ctx, "123456", false))
	ok, err := a.preparePendingReply(ctx, msg, stale, "delivered answer", "quality evidence")
	require.NoError(t, err)
	require.True(t, ok)
	var saved im.IncomingMessage
	row := inboxRow(t, a, msg.MessageID)
	require.NoError(t, json.Unmarshal([]byte(row.Input), &saved))
	require.Equal(t, "123456", saved.Extra["octo_progress_message_id"])
	require.Equal(t, teamCardTaskID, saved.Extra[teamClaimKey])
	require.Equal(t, "quality evidence", saved.Extra[octobusiness.QualityTurnKey])
	require.Equal(t, 1, row.Attempts)
	ok, err = a.preparePendingReply(ctx, msg, stale, "stale answer", "old")
	require.Error(t, err)
	require.False(t, ok)
	require.Equal(t, "delivered answer", inboxRow(t, a, msg.MessageID).Reply)
	_, err = a.DeliveredTeamReply(ctx, msg.MessageID, msg)
	require.Error(t, err)
	require.NoError(t, a.inboxQuery(ctx, msg.MessageID).UpdateColumn("state", "delivered").Error)
	text, err := a.DeliveredTeamReply(ctx, msg.MessageID, msg)
	require.NoError(t, err)
	require.Equal(t, "delivered answer", text)
	ok, err = a.preparePendingReply(ctx, msg, stale, "new answer", "new evidence")
	require.NoError(t, err)
	require.False(t, ok)
	for _, field := range []string{"UserID", "ChatID", "ThreadID", "octo_subarea_id", "octo_channel_id", "octo_group_id"} {
		var other im.IncomingMessage
		require.NoError(t, json.Unmarshal([]byte(row.Input), &other))
		switch field {
		case "UserID":
			other.UserID = "another"
		case "ChatID":
			other.ChatID = "another"
		case "ThreadID":
			other.ThreadID = "another"
		default:
			other.Extra[field] = "another"
		}
		_, err = a.DeliveredTeamReply(ctx, msg.MessageID, &other)
		require.ErrorIs(t, err, im.ErrScopeDenied, field)
	}
	fixture.revoked.Store(true)
	_, err = a.DeliveredTeamReply(ctx, msg.MessageID, msg)
	require.ErrorIs(t, err, im.ErrScopeDenied)
}

func TestTeamProgressNativeStopBoundToLiveCardAndOperator(t *testing.T) {
	t.Parallel()
	fixture := newTeamCardFixture(t, supportedProgressProfile)
	a, msg, ctx := fixture.adapter, fixture.msg, t.Context()
	require.NoError(t, a.db.AutoMigrate(&storedCardEvent{}, &cardEventCursor{}))
	claimed, err := a.ClaimTeamTurn(ctx, msg, teamCardTaskID)
	require.NoError(t, err)
	require.True(t, claimed)
	card := fixture.start(t)
	first := teamCardRead(t, fixture.sends)
	require.Contains(t, string(first.Payload.Card), "/stop")
	require.Eventually(t, card.TeamProgressVisible, 2*time.Second, 10*time.Millisecond)
	// Plan A cards use native /stop; still exercise acceptProgressStop security
	// invariants directly against a bound stop owner.
	owner := &progressOwner{sourceID: msg.MessageID, stopTaskID: teamCardTaskID}
	a.progressOwners.Store("123456", owner)
	makeEvent := func(id int, cardID, target, operator string) string {
		return fmt.Sprintf(`{"event_id":%d,"event_type":"card_action","event_data":{"message_id":%q,
            "channel_id":%q,"channel_type":5,"operator_uid":%q,"action_id":"reasoning_stop",
            "data":{"action":"reasoning_stop","owner":"ai","action_type":"reasoning.control","task_id":"not-trusted"}}}`,
			id, cardID, target, operator)
	}
	click := makeEvent(9, "123456", msg.ChatID, msg.UserID)
	fixture.events.Store(`{"results":[` + strings.Join([]string{
		makeEvent(12, "123456", msg.ChatID, msg.UserID),
		makeEvent(8, "123456", msg.ChatID, "peer"),
		makeEvent(8, "987654", msg.ChatID, msg.UserID),
		makeEvent(7, "123456", "another____123", msg.UserID),
		strings.Replace(click, `"owner":"ai"`, `"owner":"user"`, 1),
		strings.Replace(click, `"data":`, `"inputs":{"task":"fake"},"data":`, 1),
		click, click,
	}, ",") + `]}`)
	var calls []string
	handler := func(_ context.Context, in *im.IncomingMessage) error {
		require.Equal(t, msg.ChatID, in.ChatID)
		require.Equal(t, msg.Extra["octo_subarea_id"], in.Extra["octo_subarea_id"])
		require.Equal(t, "停止任务 "+teamCardTaskID, in.Content)
		require.Equal(t, "true", in.Extra["octo_progress_control"])
		require.Empty(t, in.Extra["octo_original_payload"])
		require.NotEqual(t, msg.MessageID, in.MessageID)
		calls = append(calls, in.UserID)
		return nil
	}
	a.pollConfirmationEvents(ctx, handler)
	a.pollConfirmationEvents(ctx, handler)
	require.Equal(t, []string{msg.UserID}, calls)
	cfg := im.DefaultOctoTeamPolicy()
	cfg.AllowAdminStop = false
	fixture.policy.Store(&cfg)
	fixture.events.Store(`{"results":[` + makeEvent(13, "123456", msg.ChatID, "manager") + `]}`)
	a.pollConfirmationEvents(ctx, handler)
	require.Len(t, calls, 1)
	enabled := im.DefaultOctoTeamPolicy()
	fixture.policy.Store(&enabled)
	fixture.events.Store(`{"results":[` + makeEvent(14, "123456", msg.ChatID, "manager") + `]}`)
	a.pollConfirmationEvents(ctx, handler)
	require.Equal(t, []string{msg.UserID, "manager"}, calls)
	a.progressOwners.CompareAndDelete("123456", owner)
	card.Finish(im.ProcessingStopped)
	awaitTeamCardDone(t, card)
	stopped := teamCardRead(t, fixture.edits)
	require.False(t, stopped.Transient)
	require.Contains(t, stopped.ContentEdit, "已中断")
	require.False(t, a.hasActiveProgressStops())
	require.Empty(t, fixture.sends)
	fixture.events.Store(`{"results":[` + makeEvent(15, "123456", msg.ChatID, "manager") + `]}`)
	a.pollConfirmationEvents(ctx, handler)
	require.Len(t, calls, 2)
}

func TestTeamProgressNoDelegationUsesPublicParentHistory(t *testing.T) {
	t.Parallel()
	cfg := im.TeamProgressConfig{TaskID: teamCardTaskID, Policy: im.DefaultOctoTeamPolicy()}
	card := &progressCard{message: &im.IncomingMessage{ChatType: im.ChatTypeGroup}, team: newTeamProgress(cfg, time.Now())}
	for _, allowed := range []bool{true, false} {
		card.team.ShowTools = allowed
		res, ok := card.renderCard(CardModeCompact, "stable", "reasoning", []string{"knowledge"}, false, false, false, false, false, format.DefaultProgressMaxPayloadBytes, 0)
		require.True(t, ok)
		raw, err := json.Marshal(res.Payload)
		require.NoError(t, err)
		require.NotContains(t, string(raw), "多智能体协作")
		require.NotContains(t, string(raw), "智能体分工")
		require.NotContains(t, string(raw), "分配任务")
		require.Equal(t, allowed, strings.Contains(string(raw), "检索知识库"))
	}
}

func TestTeamProgressRootStallWithoutDelegation(t *testing.T) {
	t.Parallel()
	card := &progressCard{message: &im.IncomingMessage{}, team: newTeamProgress(im.TeamProgressConfig{TaskID: teamCardTaskID, Policy: im.DefaultOctoTeamPolicy()}, time.Now())}
	require.True(t, card.ReportTeamProgress(teamCardTaskID, types.ChannelCollaborationStatus{GroupID: "root", Revision: 1, StopReason: "no_progress"}))
	res, ok := card.renderCard(CardModeCompact, "stable", "error", nil, false, false, false, false, false, format.DefaultProgressMaxPayloadBytes, 0)
	require.True(t, ok)
	raw, _ := json.Marshal(res.Payload)
	require.Equal(t, "等待调整要求", res.StatusLabel)
	require.Contains(t, string(raw), "没有进展")
	require.NotContains(t, string(raw), "已暂停该分支")
}

func TestTeamProgressParentStallWithCompletedChild(t *testing.T) {
	t.Parallel()
	card := &progressCard{message: &im.IncomingMessage{}, team: newTeamProgress(im.TeamProgressConfig{TaskID: teamCardTaskID, Policy: im.DefaultOctoTeamPolicy()}, time.Now())}
	require.True(t, card.ReportTeamProgress(teamCardTaskID, types.ChannelCollaborationStatus{
		GroupID: "root", Revision: 1, FirstIssue: "no_progress", StopReason: "no_progress",
		Tasks: []types.ChannelCollaborationTask{{Status: "succeeded", Started: true}},
	}))
	res, ok := card.renderCard(CardModeCompact, "stable", "error", nil, false, false, false, false, false, format.DefaultProgressMaxPayloadBytes, 0)
	require.True(t, ok)
	raw, _ := json.Marshal(res.Payload)
	require.Contains(t, string(raw), "主流程重复调用已暂停")
	require.Contains(t, string(raw), "已完成的子任务结果已保留")
	require.NotContains(t, string(raw), "已暂停该分支")
}

func TestTeamProgressFirstIssueRoundTrip(t *testing.T) {
	t.Parallel()
	cfg := im.TeamProgressConfig{TaskID: teamCardTaskID, Policy: im.DefaultOctoTeamPolicy()}
	team := newTeamProgress(cfg, time.Now())
	team.FirstIssue, team.StopReason = "model_token_budget", "deadline"
	team.Tasks = []types.ChannelCollaborationTask{{Status: "succeeded"}, {Status: "failed", Failure: "private"}}
	buf, err := json.Marshal(team)
	require.NoError(t, err)
	saved := readTeamProgress(string(buf))
	require.NotNil(t, saved)
	card := &progressCard{message: &im.IncomingMessage{ChatType: im.ChatTypeGroup}, team: saved}
	res, ok := card.renderCard(CardModeCompact, "stable", "completed", nil, false, false, false, false, false, format.DefaultProgressMaxPayloadBytes, 0)
	require.True(t, ok)
	raw, _ := json.Marshal(res.Payload)
	require.Contains(t, string(raw), "Token 余量不足")
	require.Contains(t, string(raw), "执行超时")
	require.Empty(t, saved.Tasks[1].Failure)
}

func TestTeamProgressPartialOutcomesRetained(t *testing.T) {
	t.Parallel()
	cfg := im.TeamProgressConfig{TaskID: teamCardTaskID, Policy: im.DefaultOctoTeamPolicy()}
	team := newTeamProgress(cfg, time.Now())
	for _, status := range []string{"timed_out", "taken_over", "succeeded", "cancelled"} {
		team.Tasks = append(team.Tasks, types.ChannelCollaborationTask{Status: status, Started: true})
	}
	card := &progressCard{message: &im.IncomingMessage{ChatType: im.ChatTypeGroup}, team: team}
	res, ok := card.renderCard(CardModeCompact, "stable", "completed", nil, false, false, false, false, false, format.DefaultProgressMaxPayloadBytes, 0)
	require.True(t, ok)
	require.Equal(t, "Warning", res.StatusTone)
	raw, _ := json.Marshal(res.Payload)
	for _, part := range []string{"已完成 1/4", "1 项超时", "1 项接管", "1 项停止"} {
		require.Contains(t, string(raw), part)
	}
	waitRes, ok := card.renderCard(CardModeCompact, "stable", "completed", nil, true, false, false, false, false, format.DefaultProgressMaxPayloadBytes, 0)
	require.True(t, ok)
	require.Equal(t, "等待发起人确认", waitRes.StatusLabel)
	reasonRes, ok := card.renderCard(CardModeCompact, "stable", "reasoning", nil, false, false, false, false, false, format.DefaultProgressMaxPayloadBytes, 0)
	require.True(t, ok)
	require.NotContains(t, reasonRes.StatusLabel, "正在汇总")
}

func TestTeamProgressReconcilesFailedOriginalOnSameCard(t *testing.T) {
	t.Parallel()
	f := newTeamCardFixture(t, supportedProgressProfile)
	ctx := t.Context()
	claimed, err := f.adapter.ClaimTeamTurn(ctx, f.msg, teamCardTaskID)
	require.NoError(t, err)
	require.True(t, claimed)
	card := f.start(t)
	teamCardRead(t, f.sends)
	require.Eventually(t, func() bool { return card.TeamProgressVisible() }, 2*time.Second, 10*time.Millisecond)
	card.ReportTeamProgress(teamCardTaskID, types.ChannelCollaborationStatus{GroupID: "g", Revision: 1, Tasks: []types.ChannelCollaborationTask{
		{Started: true, Status: "succeeded"}, {Started: true, Status: "succeeded"}, {Started: true, Status: "succeeded"},
	}})
	card.ReportOutput(im.OutputProgress{Saved: 2, Sent: 1, Failed: 1})
	card.ReportGoalReview(true)
	card.ReportTeamResult(0, 1)
	require.NoError(t, f.adapter.SendReply(ctx, f.msg, &im.ReplyMessage{Content: "partial", IsFinal: true}))
	teamCardRead(t, f.sends)
	card.Finish(im.ProcessingCompleted)
	awaitTeamCardDone(t, card)
	var terminal teamCardFrame
	for terminal.Transient || !strings.Contains(terminal.ContentEdit, "已完成") {
		terminal = teamCardRead(t, f.edits)
	}
	require.Contains(t, terminal.ContentEdit, "未发出")
	peer := *f.msg
	peer.UserID = "other"
	f.adapter.ReconcileTeamFiles(ctx, &peer, f.msg.MessageID, teamCardTaskID, 2, true)
	require.Empty(t, f.edits)
	f.adapter.ReconcileTeamFiles(ctx, f.msg, f.msg.MessageID, teamCardTaskID, 2, true)
	updated := teamCardRead(t, f.edits)
	require.Equal(t, terminal.MessageID, updated.MessageID)
	require.Greater(t, updated.Sequence, terminal.Sequence)
	require.Contains(t, updated.ContentEdit, "平台已确认 2 份")
	require.NotContains(t, updated.ContentEdit, "未发出")
	f.adapter.ReconcileTeamFiles(ctx, f.msg, f.msg.MessageID, teamCardTaskID, 2, true)
	require.Empty(t, f.edits)
	require.Empty(t, f.sends)
}

func TestTeamProgressAutoModeWithoutDelegationOmitsTeamSection(t *testing.T) {
	t.Parallel()
	cfg := im.TeamProgressConfig{
		TaskID: teamCardTaskID,
		Policy: im.OctoTeamPolicy{
			Mode:         types.CollaborationModeAuto,
			ProgressCard: true,
			ShowNames:    true,
			ShowTools:    true,
		},
	}
	card := &progressCard{
		started: time.Now().Add(-2 * time.Second),
		message: &im.IncomingMessage{ChatType: im.ChatTypeDirect},
		team:    newTeamProgress(cfg, time.Now().Add(-2*time.Second)),
	}

	// Neither active nor completed single-agent auto-mode replies should emit
	// a spurious "智能体分工 / 多智能体协作" section when 0 sub-agents ran.
	for _, state := range []string{"reasoning", "completed"} {
		res, ok := card.renderCard(CardModeCompact, "ping", state, []string{"sandbox:done", "answer"}, false, false, false, false, false, format.DefaultProgressMaxPayloadBytes, 0)
		require.True(t, ok)
		raw, err := json.Marshal(res.Payload)
		require.NoError(t, err)
		text := string(raw)
		require.NotContains(t, text, "智能体分工")
		require.NotContains(t, text, "多智能体协作")
		require.NotContains(t, text, "查看详情")
		require.NotContains(t, text, "继续追问")
		require.NotContains(t, text, teamCardTaskID)
	}

	// Once real sub-agents are delegated, the team section renders normally.
	card.ReportTeamProgress(teamCardTaskID, types.ChannelCollaborationStatus{
		GroupID:  "g-real",
		Revision: 1,
		Tasks: []types.ChannelCollaborationTask{
			{Name: "research_1", Started: true, Status: "running", Phase: "检索资料"},
		},
	})
	delegated, ok := card.renderCard(CardModeCompact, "delegated", "reasoning", nil, false, false, false, false, false, format.DefaultProgressMaxPayloadBytes, 0)
	require.True(t, ok)
	raw, err := json.Marshal(delegated.Payload)
	require.NoError(t, err)
	require.Contains(t, string(raw), "智能体分工")
	require.Contains(t, string(raw), "多智能体协作")
	require.Contains(t, string(raw), teamCardTaskID)
}
