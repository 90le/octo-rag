package octo

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Tencent/WeKnora/internal/agent/executionguard"
	"github.com/Tencent/WeKnora/internal/im"
	"github.com/Tencent/WeKnora/internal/im/octo/format"
	"github.com/Tencent/WeKnora/internal/octobusiness"
	"github.com/Tencent/WeKnora/internal/octobusiness/shared"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
)

const supportedProgressProfile = `{
	"enabled":true,
	"card_version":"1.5",
	"profiles":["octo/v1","octo/v2"],
	"elements":["TextBlock","Container","ColumnSet","Image"],
	"actions":["Action.ToggleVisibility"],
	"limits":{"max_payload_bytes":16384},
	"config":{"card_enabled":true,"display_enabled":true,"reasoning_enabled":true}
}`

func TestProgressProfileNegotiatesCompactDisplayAndFailsClosed(t *testing.T) {
	t.Parallel()
	var profile progressProfile
	require.NoError(t, json.Unmarshal([]byte(supportedProgressProfile), &profile))
	require.True(t, profile.supported())
	require.Equal(t, CardModeCompact, profile.resolveMode())

	// Missing ToggleVisibility or Image negotiates flat display fallback.
	displayOnly := strings.Replace(supportedProgressProfile, `"actions":["Action.ToggleVisibility"]`, `"actions":[]`, 1)
	var dp progressProfile
	require.NoError(t, json.Unmarshal([]byte(displayOnly), &dp))
	require.True(t, dp.supported())
	require.Equal(t, CardModeDisplay, dp.resolveMode())

	// Disabled or unsupported versions/profiles must fail closed.
	for _, replacement := range []struct{ old, new string }{
		{`"enabled":true`, `"enabled":false`},
		{`"card_enabled":true`, `"card_enabled":false`},
		{`"display_enabled":true`, `"display_enabled":false`},
		{`"card_version":"1.5"`, `"card_version":"9.0"`},
		{`"profiles":["octo/v1","octo/v2"]`, `"profiles":["octo/v2"]`},
	} {
		var p progressProfile
		raw := strings.Replace(supportedProgressProfile, replacement.old, replacement.new, 1)
		require.NoError(t, json.Unmarshal([]byte(raw), &p))
		require.False(t, p.supported(), "unsupported profile accepted: %s", replacement.new)
		require.Empty(t, p.resolveMode())
	}
}

func TestProgressCardUsesCompactAdaptiveCardAndScopedTarget(t *testing.T) {
	t.Parallel()
	a, msg := durableAdapter(t)
	a.setProgressCoalesceIntervalForTest(20 * time.Millisecond)
	msg.ChatType = im.ChatTypeDirect
	msg.Extra["octo_channel_type"] = "1"
	scope := &im.ExecutionScope{
		AccountID: "account", ScopeID: "dm:user", Revision: "r", KnowledgeBaseIDs: []string{"kb"},
	}
	a.policy = func(context.Context, *im.IMChannel, *im.IncomingMessage) (*im.ExecutionScope, error) {
		return scope, nil
	}
	input, err := json.Marshal(msg)
	require.NoError(t, err)
	require.NoError(t, a.db.Create(&Inbox{
		ChannelID: a.channelID, TenantID: a.tenantID, MessageID: msg.MessageID,
		Input: string(input), Authority: encodeAuthority(scope), State: "processing",
	}).Error)
	sent := make(chan map[string]json.RawMessage, 2)
	edits := make(chan map[string]json.RawMessage, 4)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/bot/card/profile":
			_, _ = w.Write([]byte(supportedProgressProfile))
		case "/v1/bot/sendMessage":
			var body map[string]json.RawMessage
			_ = json.NewDecoder(r.Body).Decode(&body)
			sent <- body
			_, _ = w.Write([]byte(`{"message_id":"123456"}`))
		case "/v1/bot/message/edit":
			var body map[string]json.RawMessage
			_ = json.NewDecoder(r.Body).Decode(&body)
			edits <- body
			_, _ = w.Write([]byte(`{}`))
		default:
			t.Errorf("unexpected request %s", r.URL.Path)
		}
	}))
	defer server.Close()
	a.api.base = server.URL
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	p := a.StartProcessingProgress(ctx, msg)
	require.NotNil(t, p)

	select {
	case body := <-sent:
		require.Equal(t, `"user"`, string(body["channel_id"]))
		payload := string(body["payload"])
		require.NotContains(t, payload, "Original question")
		require.Contains(t, payload, `"profile":"octo/v1"`)
		require.Contains(t, payload, `"card_version":"1.5"`)
		require.Contains(t, payload, `"AdaptiveCard"`)
		require.NotContains(t, payload, `"template_ref"`)
	case <-time.After(2 * time.Second):
		t.Fatal("progress card not sent")
	}

	// Report telemetry through ProgressDetailObserver and legacy Report.
	obs := p.(im.ProgressDetailObserver)
	obs.ReportStep(1)
	obs.ReportThoughtStats(240, 2*time.Second)
	obs.ReportToolStart("tc-1", "search_knowledge")
	p.Report("knowledge")
	select {
	case body := <-edits:
		var contentEdit string
		require.NoError(t, json.Unmarshal(body["content_edit"], &contentEdit))
		require.Equal(t, "true", string(body["transient"]))
		require.Contains(t, contentEdit, "正在检索知识库")
		require.Contains(t, contentEdit, "第 1 步")
		require.Contains(t, contentEdit, "深度思考")
		require.Contains(t, contentEdit, `"Action.ToggleVisibility"`)
		require.Contains(t, contentEdit, "data:image/svg+xml,")
	case <-time.After(2 * time.Second):
		t.Fatal("progress update missing")
	}

	obs.ReportToolFinish("tc-1", "search_knowledge", true, 450*time.Millisecond)
	obs.ReportOutputStats(1240, 900*time.Millisecond)
	p.Report("answer")
	require.NoError(t, a.SendReply(ctx, msg, &im.ReplyMessage{Content: "answer", IsFinal: true}))
	p.Finish(im.ProcessingCompleted)
	// The QA worker cancels its context immediately after queuing the result.
	cancel()

	var terminalEdit string
	deadline := time.After(2 * time.Second)
	for {
		select {
		case body := <-edits:
			if string(body["transient"]) == "" {
				require.NoError(t, json.Unmarshal(body["content_edit"], &terminalEdit))
				goto gotTerminal
			}
		case <-deadline:
			t.Fatal("progress completion missing")
		}
	}
gotTerminal:
	require.Contains(t, terminalEdit, "已完成")
	require.Contains(t, terminalEdit, "检索知识库 (450ms)")
	require.Contains(t, terminalEdit, `"id":"p_details","isVisible":false`)
	require.NotContains(t, terminalEdit, "实时动态")

	select {
	case <-p.(*progressCard).done:
	case <-time.After(2 * time.Second):
		t.Fatal("progress worker did not finish")
	}
	var saved im.IncomingMessage
	require.NoError(t, json.Unmarshal([]byte(inboxRow(t, a, msg.MessageID).Input), &saved))
	require.Equal(t, "123456", saved.Extra["octo_progress_message_id"])
	require.Equal(t, "true", saved.Extra["octo_progress_closed"])
}

func TestProgressCardRepeatedFailuresNeverImpactMainReply(t *testing.T) {
	t.Parallel()
	a, msg := durableAdapter(t)
	a.setProgressCoalesceIntervalForTest(15 * time.Millisecond)
	msg.ChatType = im.ChatTypeDirect
	msg.Extra["octo_channel_type"] = "1"
	scope := &im.ExecutionScope{
		AccountID: "account", ScopeID: "dm:user", Revision: "r", KnowledgeBaseIDs: []string{"kb"},
	}
	a.policy = func(context.Context, *im.IMChannel, *im.IncomingMessage) (*im.ExecutionScope, error) {
		return scope, nil
	}
	input, err := json.Marshal(msg)
	require.NoError(t, err)
	require.NoError(t, a.db.Create(&Inbox{
		ChannelID: a.channelID, TenantID: a.tenantID, MessageID: msg.MessageID,
		Input: string(input), Authority: encodeAuthority(scope), State: "processing",
	}).Error)

	var editFails atomic.Int32
	var replySent atomic.Bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/bot/card/profile":
			_, _ = w.Write([]byte(supportedProgressProfile))
		case "/v1/bot/sendMessage":
			var body struct {
				Payload struct {
					Type int `json:"type"`
				} `json:"payload"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			if body.Payload.Type == 17 {
				_, _ = w.Write([]byte(`{"message_id":"123456"}`))
				return
			}
			replySent.Store(true)
			_, _ = w.Write([]byte(`{"message_id":"999"}`))
		case "/v1/bot/message/edit":
			editFails.Add(1)
			http.Error(w, "card edit unavailable", http.StatusInternalServerError)
		}
	}))
	defer server.Close()
	a.api.base = server.URL

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	p := a.StartProcessingProgress(ctx, msg)
	require.NotNil(t, p)
	for range 5 {
		p.Report("knowledge")
		time.Sleep(10 * time.Millisecond)
	}
	require.NoError(t, a.SendReply(ctx, msg, &im.ReplyMessage{Content: "main answer intact", IsFinal: true}))
	p.Finish(im.ProcessingCompleted)
	cancel()
	select {
	case <-p.(*progressCard).done:
	case <-time.After(2 * time.Second):
		t.Fatal("progress worker did not finish")
	}
	require.True(t, replySent.Load(), "main answer delivery must succeed regardless of card edit failures")
	require.Equal(t, "delivered", inboxRow(t, a, msg.MessageID).State)
	require.GreaterOrEqual(t, editFails.Load(), int32(1))
}

func TestProgressCardCancellationHonorsTaskSideEffectGuard(t *testing.T) {
	t.Parallel()
	a, msg := durableAdapter(t)
	msg.ChatType = im.ChatTypeDirect
	msg.Extra["octo_channel_type"] = "1"
	scope := &im.ExecutionScope{
		AccountID: "account", ScopeID: "dm:user", Revision: "r", KnowledgeBaseIDs: []string{"kb"},
	}
	a.policy = func(context.Context, *im.IMChannel, *im.IncomingMessage) (*im.ExecutionScope, error) {
		return scope, nil
	}
	raw, err := json.Marshal(msg)
	require.NoError(t, err)
	require.NoError(t, a.db.Create(&Inbox{
		ChannelID: a.channelID, TenantID: a.tenantID, MessageID: msg.MessageID,
		Input: string(raw), Authority: encodeAuthority(scope), State: "processing",
	}).Error)
	sent := make(chan struct{}, 1)
	var edits atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/bot/card/profile":
			_, _ = w.Write([]byte(supportedProgressProfile))
		case "/v1/bot/sendMessage":
			sent <- struct{}{}
			_, _ = w.Write([]byte(`{"message_id":"123456"}`))
		case "/v1/bot/message/edit":
			edits.Add(1)
			_, _ = w.Write([]byte(`{}`))
		default:
			t.Errorf("unexpected request %s", r.URL.Path)
		}
	}))
	defer server.Close()
	a.api.base = server.URL
	base, cancel := context.WithCancel(context.Background())
	var denied atomic.Bool
	deniedErr := errors.New("task authority lost")
	ctx := executionguard.WithSideEffectGuard(base, func(context.Context) error {
		if denied.Load() {
			return deniedErr
		}
		return nil
	})
	p := a.StartProcessingProgress(ctx, msg)
	require.NotNil(t, p)
	select {
	case <-sent:
	case <-time.After(2 * time.Second):
		t.Fatal("progress card not sent")
	}
	denied.Store(true)
	cancel()
	select {
	case <-p.(*progressCard).done:
	case <-time.After(2 * time.Second):
		t.Fatal("progress cancellation did not stop")
	}
	require.Zero(t, edits.Load(), "the cancellation branch must not edit the card after the task gate closes")
}

func TestProgressCardIgnoresUnaddressedGroups(t *testing.T) {
	t.Parallel()
	a, msg := durableAdapter(t)
	msg.Extra["octo_addressed"] = "false"
	require.Nil(t, a.StartProcessingProgress(context.Background(), msg))
	msg.Quote = &im.QuotedMessage{IsBotMessage: true}
	require.Nil(t, a.StartProcessingProgress(context.Background(), msg))
}

func TestProgressCardGroupMentionUsesOriginalGroup(t *testing.T) {
	t.Parallel()
	a, msg := durableAdapter(t)
	a.setGroupProgressDelayForTest(25 * time.Millisecond)
	a.setProgressCoalesceIntervalForTest(20 * time.Millisecond)
	msg.Extra["octo_addressed"] = "true"
	scope := &im.ExecutionScope{AccountID: "a", ScopeID: "group", Revision: "r", KnowledgeBaseIDs: []string{"kb"}}
	a.policy = func(context.Context, *im.IMChannel, *im.IncomingMessage) (*im.ExecutionScope, error) {
		return scope, nil
	}
	raw, err := json.Marshal(msg)
	require.NoError(t, err)
	require.NoError(t, a.db.Create(&Inbox{
		ChannelID: a.channelID, TenantID: a.tenantID, MessageID: msg.MessageID,
		Input: string(raw), Authority: encodeAuthority(scope), State: "processing",
	}).Error)
	sent := make(chan string, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/bot/card/profile":
			_, _ = w.Write([]byte(supportedProgressProfile))
		case "/v1/bot/sendMessage":
			var body struct {
				Channel string `json:"channel_id"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			sent <- body.Channel
			_, _ = w.Write([]byte(`{"message_id":"123456"}`))
		default:
			_, _ = w.Write([]byte(`{}`))
		}
	}))
	defer server.Close()
	a.api.base = server.URL
	p := a.StartProcessingProgress(context.Background(), msg)
	select {
	case target := <-sent:
		require.Equal(t, msg.Extra["octo_channel_id"], target)
	case <-time.After(groupProgressDelay + 2*time.Second):
		t.Fatal("authorized group progress was not sent")
	}
	p.Finish(im.ProcessingCompleted)
	select {
	case <-p.(*progressCard).done:
	case <-time.After(2 * time.Second):
		t.Fatal("group progress worker did not stop")
	}
}

func TestProgressCardStopsSendingAfterAuthorizationRevoked(t *testing.T) {
	t.Parallel()
	a, msg := durableAdapter(t)
	msg.ChatType = im.ChatTypeDirect
	msg.Extra["octo_channel_type"] = "1"
	scope := &im.ExecutionScope{AccountID: "a", ScopeID: "dm", Revision: "r", KnowledgeBaseIDs: []string{"kb"}}
	var revoked atomic.Bool
	a.policy = func(context.Context, *im.IMChannel, *im.IncomingMessage) (*im.ExecutionScope, error) {
		if revoked.Load() {
			return nil, im.ErrScopeDenied
		}
		return scope, nil
	}
	raw, _ := json.Marshal(msg)
	require.NoError(t, a.db.Create(&Inbox{
		ChannelID: a.channelID, TenantID: a.tenantID, MessageID: msg.MessageID,
		Input: string(raw), Authority: encodeAuthority(scope), State: "processing",
	}).Error)
	sent := make(chan struct{}, 1)
	var edits atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/bot/card/profile":
			_, _ = w.Write([]byte(supportedProgressProfile))
		case "/v1/bot/sendMessage":
			sent <- struct{}{}
			_, _ = w.Write([]byte(`{"message_id":"123456"}`))
		case "/v1/bot/message/edit":
			edits.Add(1)
			_, _ = w.Write([]byte(`{}`))
		}
	}))
	defer server.Close()
	a.api.base = server.URL
	p := a.StartProcessingProgress(context.Background(), msg)
	select {
	case <-sent:
	case <-time.After(2 * time.Second):
		t.Fatal("progress card not sent")
	}
	revoked.Store(true)
	p.Report("knowledge")
	p.Finish(im.ProcessingCompleted)
	select {
	case <-p.(*progressCard).done:
	case <-time.After(2 * time.Second):
		t.Fatal("progress worker did not stop")
	}
	require.Zero(t, edits.Load(), "progress was sent after authorization was revoked")
}

func TestProgressRecoveryFinishesCardWithoutSendingAnotherMessage(t *testing.T) {
	t.Parallel()
	a, msg := durableAdapter(t)
	msg.ChatType = im.ChatTypeDirect
	msg.Extra["octo_channel_type"] = "1"
	msg.Extra["octo_progress_message_id"] = "123456"
	scope := &im.ExecutionScope{AccountID: "a", ScopeID: "dm", Revision: "r", KnowledgeBaseIDs: []string{"kb"}}
	a.policy = func(context.Context, *im.IMChannel, *im.IncomingMessage) (*im.ExecutionScope, error) {
		return scope, nil
	}
	raw, _ := json.Marshal(msg)
	row := Inbox{
		ChannelID: a.channelID, TenantID: a.tenantID, MessageID: msg.MessageID,
		Input: string(raw), Authority: encodeAuthority(scope), State: "delivered", UpdatedAt: time.Now(),
	}
	require.NoError(t, a.db.Create(&row).Error)
	var sends, edits atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/bot/card/profile":
			_, _ = w.Write([]byte(supportedProgressProfile))
		case "/v1/bot/sendMessage":
			sends.Add(1)
		case "/v1/bot/message/edit":
			edits.Add(1)
			var body struct {
				ContentEdit string `json:"content_edit"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			require.Contains(t, body.ContentEdit, "已完成")
			require.Contains(t, body.ContentEdit, `"AdaptiveCard"`)
			_, _ = w.Write([]byte(`{}`))
		}
	}))
	defer server.Close()
	a.api.base = server.URL
	a.recoverProgressCards(context.Background())
	a.recoverProgressCards(context.Background())
	require.Zero(t, sends.Load())
	require.Equal(t, int32(1), edits.Load())
}

func TestProgressWorkspaceEditAndDelivery(t *testing.T) {
	t.Parallel()
	for stage, want := range map[string]string{
		"workspace_edit":      "正在编辑工作区文件",
		"workspace_edit:done": "编辑工作区文件",
		"save":                "正在交付文件",
	} {
		p := &progressCard{}
		res, ok := p.renderCard(CardModeCompact, "card", "reasoning", []string{stage}, false, false, false, false, false, format.DefaultProgressMaxPayloadBytes, 0)
		require.True(t, ok)
		raw, err := json.Marshal(res.Payload)
		require.NoError(t, err)
		require.Contains(t, string(raw), want)
		require.NotContains(t, string(raw), "仅在独立工作区中编辑文件")
	}
}

func TestProgressWorkspaceDraftTextConfirmation(t *testing.T) {
	t.Parallel()
	a, msg := durableAdapter(t)
	a.business = octobusiness.NewService(a.db, nil, nil)
	require.NoError(t, a.db.AutoMigrate(&shared.Proposal{}))
	p := &progressCard{adapter: a, message: msg}
	insert := func(id, payload string) {
		require.NoError(t, a.db.Create(&shared.Proposal{ID: id, TenantID: a.tenantID, ChannelID: a.channelID, SourceMessageID: msg.MessageID, UserID: msg.UserID, Status: "pending", Action: "save_draft", IdempotencyKey: id, ExpiresAt: time.Now().Add(time.Minute), Payload: types.JSON(payload)}).Error)
	}
	insert("workspace", `{"workspace_path":"notes.md"}`)
	waiting, textCmd := p.pendingProposals(t.Context(), "completed")
	require.True(t, waiting)
	require.True(t, textCmd)
	frame, ok := p.renderCard(CardModeCompact, "id", "completed", nil, waiting, textCmd, false, false, false, format.DefaultProgressMaxPayloadBytes, 0)
	require.True(t, ok)
	require.Contains(t, frame.Plain, "请按回复中的确认命令操作")
	require.NotContains(t, frame.Plain, "请查看确认卡")

	insert("ordinary", `{"action":"save_draft"}`)
	waiting2, textCmd2 := p.pendingProposals(t.Context(), "completed")
	require.True(t, waiting2)
	require.False(t, textCmd2)
	frame2, ok := p.renderCard(CardModeCompact, "id", "completed", nil, waiting2, textCmd2, false, false, false, format.DefaultProgressMaxPayloadBytes, 0)
	require.True(t, ok)
	require.Contains(t, frame2.Plain, "请查看确认卡")
}

func TestProgressRecoveryMinimalStoppedReceipt(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		teamCard bool
		profile  string
	}{
		{name: "ordinary_marker", profile: supportedProgressProfile},
		{name: "team_marker", teamCard: true, profile: supportedProgressProfile},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a, msg := durableAdapter(t)
			msg.ChatType = im.ChatTypeDirect
			msg.Extra["octo_channel_type"] = "1"
			msg.Extra["octo_progress_message_id"] = "123456"
			msg.Extra["octo_progress_history"] = `["workspace_edit","save"]`
			msg.Extra[teamProgressKey] = "stale-team"
			msg.Extra[outputProgressKey] = "stale-output"
			msg.Extra[relayWaitProgressKey] = "stale-relay"
			msg.Extra["octo_progress_state"] = "stopped"
			if tc.teamCard {
				msg.Extra[progressTeamCardKey] = "1"
			}
			scope := &im.ExecutionScope{AccountID: "a", ScopeID: "dm", Revision: "r", KnowledgeBaseIDs: []string{"kb"}}
			a.policy = func(context.Context, *im.IMChannel, *im.IncomingMessage) (*im.ExecutionScope, error) {
				return scope, nil
			}
			raw, err := json.Marshal(msg)
			require.NoError(t, err)
			row := Inbox{
				ChannelID: a.channelID, TenantID: a.tenantID, MessageID: msg.MessageID, Input: string(raw),
				Authority: encodeAuthority(scope), State: "failed", ErrorCode: "execution_interrupted", UpdatedAt: time.Now(),
			}
			require.NoError(t, a.db.Create(&row).Error)
			edits := make(chan string, 2)
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/v1/bot/card/profile":
					_, _ = w.Write([]byte(tc.profile))
				case "/v1/bot/message/edit":
					var body struct {
						ContentEdit string `json:"content_edit"`
					}
					require.NoError(t, json.NewDecoder(r.Body).Decode(&body))
					edits <- body.ContentEdit
					_, _ = w.Write([]byte(`{}`))
				default:
					t.Error("unexpected send")
				}
			}))
			defer server.Close()
			a.api.base = server.URL
			// Simulate a crash after saving the frame, before the platform edit.
			blocked := executionguard.WithSideEffectGuard(t.Context(), func(context.Context) error { return im.ErrScopeDenied })
			a.recoverProgressCards(blocked)
			require.Empty(t, edits)
			var saved im.IncomingMessage
			require.NoError(t, json.Unmarshal([]byte(inboxRow(t, a, msg.MessageID).Input), &saved))
			require.Equal(t, "stopped", saved.Extra["octo_progress_state"])
			require.NotEqual(t, "true", saved.Extra["octo_progress_closed"])
			for _, key := range []string{"octo_progress_history", teamProgressKey, outputProgressKey, relayWaitProgressKey} {
				require.NotContains(t, saved.Extra, key)
			}
			a.recoverProgressCards(t.Context())
			a.recoverProgressCards(t.Context())
			require.Len(t, edits, 1)
			contentEdit := <-edits
			require.Contains(t, contentEdit, "任务已停止")
			require.Contains(t, contentEdit, "已中断")
			require.NotContains(t, contentEdit, "编辑工作区文件")
			require.NotContains(t, contentEdit, "stale-team")
		})
	}

	t.Run("task_cancelled_without_stop_marker_recovers_as_error", func(t *testing.T) {
		a, msg := durableAdapter(t)
		msg.ChatType = im.ChatTypeDirect
		msg.Extra["octo_channel_type"] = "1"
		msg.Extra["octo_progress_message_id"] = "123457"
		msg.Extra["octo_progress_history"] = `["workspace_edit"]`
		scope := &im.ExecutionScope{AccountID: "a", ScopeID: "dm", Revision: "r", KnowledgeBaseIDs: []string{"kb"}}
		a.policy = func(context.Context, *im.IMChannel, *im.IncomingMessage) (*im.ExecutionScope, error) {
			return scope, nil
		}
		raw, err := json.Marshal(msg)
		require.NoError(t, err)
		require.NoError(t, a.db.Create(&Inbox{
			ChannelID: a.channelID, TenantID: a.tenantID, MessageID: msg.MessageID, Input: string(raw),
			Authority: encodeAuthority(scope), State: "failed", ErrorCode: im.FailureCodeTaskCancelled, UpdatedAt: time.Now(),
		}).Error)
		edits := make(chan string, 2)
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/v1/bot/card/profile":
				_, _ = w.Write([]byte(supportedProgressProfile))
			case "/v1/bot/message/edit":
				var body struct {
					ContentEdit string `json:"content_edit"`
				}
				require.NoError(t, json.NewDecoder(r.Body).Decode(&body))
				edits <- body.ContentEdit
				_, _ = w.Write([]byte(`{}`))
			default:
				t.Error("unexpected send")
			}
		}))
		defer server.Close()
		a.api.base = server.URL
		a.recoverProgressCards(t.Context())
		require.Len(t, edits, 1)
		got := <-edits
		require.Contains(t, got, "未完成")
		require.NotContains(t, got, "已中断")
	})
}

func TestProgressDefaultTimings(t *testing.T) {
	t.Parallel()
	var nilAdapter *Adapter
	require.Equal(t, 1200*time.Millisecond, nilAdapter.groupProgressWait())
	require.Equal(t, 800*time.Millisecond, nilAdapter.progressCoalesceInterval())
	a := &Adapter{}
	require.Equal(t, 1200*time.Millisecond, a.groupProgressWait())
	require.Equal(t, 800*time.Millisecond, a.progressCoalesceInterval())
}
