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
	"github.com/Tencent/WeKnora/internal/octobusiness"
	"github.com/Tencent/WeKnora/internal/octobusiness/shared"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
)

const supportedProgressProfile = `{
	"enabled":true,
	"config":{"card_enabled":true,"reasoning_enabled":true,
		"reasoning_template_ref":{"id":"ai.reasoning-process","version":"0.4.1"}},
	"templating":{"supported":true,"wire":"template-ref/v1","templates":[
		{"id":"ai.reasoning-process","version":"0.4.1","views":[
			{"name":"active","wire_profile":"octo/v2","states":["reasoning","answering"],"submit_actions":[]},
			{"name":"result","wire_profile":"octo/v1","states":["completed","stopped"],"submit_actions":[]},
			{"name":"error","wire_profile":"octo/v2","states":["error"],"submit_actions":[]}
		]}
	]}
}`

func TestProgressProfileFailsClosedForUnsupportedActionsAndVersions(t *testing.T) {
	t.Parallel()
	var profile progressProfile
	if err := json.Unmarshal([]byte(supportedProgressProfile), &profile); err != nil || !profile.supported() {
		t.Fatal("compatible advertised template rejected")
	}
	for _, replacement := range []struct{ old, new string }{
		{`"reasoning_enabled":true`, `"reasoning_enabled":false`},
		{`"submit_actions":[]`, `"submit_actions":["reasoning_stop"]`},
		{`"version":"0.4.1"`, `"version":"9.0.0"`},
	} {
		var p progressProfile
		raw := strings.Replace(supportedProgressProfile, replacement.old, replacement.new, 1)
		if err := json.Unmarshal([]byte(raw), &p); err != nil {
			t.Fatal(err)
		}
		if p.supported() {
			t.Fatalf("unsupported profile accepted: %s", replacement.new)
		}
	}
}

func TestProgressCardUsesFixedStagesAndScopedTarget(t *testing.T) {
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
	if err != nil {
		t.Fatal(err)
	}
	if err := a.db.Create(&Inbox{
		ChannelID: a.channelID, TenantID: a.tenantID, MessageID: msg.MessageID,
		Input: string(input), Authority: encodeAuthority(scope), State: "processing",
	}).Error; err != nil {
		t.Fatal(err)
	}
	sent := make(chan map[string]json.RawMessage, 1)
	edits := make(chan map[string]json.RawMessage, 3)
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
	if p == nil {
		t.Fatal("authorized direct-message progress unavailable")
	}
	select {
	case body := <-sent:
		if string(body["channel_id"]) != `"user"` || strings.Contains(string(body["payload"]), "Original question") {
			t.Fatal("progress target or content is unsafe")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("progress card not sent")
	}
	p.Report("knowledge")
	select {
	case body := <-edits:
		if string(body["state"]) != `"reasoning"` || !strings.Contains(string(body["data"]), "知识库") {
			t.Fatalf("unexpected knowledge progress: %s", body["data"])
		}
	case <-time.After(2 * time.Second):
		t.Fatal("progress update missing")
	}
	if err := a.SendReply(ctx, msg, &im.ReplyMessage{Content: "answer", IsFinal: true}); err != nil {
		t.Fatal(err)
	}
	p.Finish(im.ProcessingCompleted)
	// The QA worker cancels its context immediately after queuing the result.
	cancel()
	select {
	case body := <-edits:
		var data map[string]any
		if err := json.Unmarshal(body["data"], &data); err != nil || string(body["state"]) != `"completed"` ||
			data["traceExpanded"] != false || data["traceCollapsed"] != true ||
			!strings.Contains(string(body["data"]), "知识库") {
			t.Fatalf("unexpected terminal progress: state=%s data=%s err=%v", body["state"], body["data"], err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("progress completion missing")
	}
	select {
	case <-p.(*progressCard).done:
	case <-time.After(2 * time.Second):
		t.Fatal("progress worker did not finish")
	}
	var saved im.IncomingMessage
	if err := json.Unmarshal([]byte(inboxRow(t, a, msg.MessageID).Input), &saved); err != nil ||
		saved.Extra["octo_progress_message_id"] != "123456" || saved.Extra["octo_progress_closed"] != "true" {
		t.Fatal("progress identity and completion not persisted for recovery")
	}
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
	if err != nil {
		t.Fatal(err)
	}
	if err := a.db.Create(&Inbox{
		ChannelID: a.channelID, TenantID: a.tenantID, MessageID: msg.MessageID,
		Input: string(raw), Authority: encodeAuthority(scope), State: "processing",
	}).Error; err != nil {
		t.Fatal(err)
	}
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
	if p == nil {
		t.Fatal("authorized direct-message progress unavailable")
	}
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
	if a.StartProcessingProgress(context.Background(), msg) != nil {
		t.Fatal("group progress must not turn silent group messages into visible replies")
	}
	msg.Quote = &im.QuotedMessage{IsBotMessage: true}
	if a.StartProcessingProgress(context.Background(), msg) != nil {
		t.Fatal("a quote without a native mention must remain silent")
	}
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
	if err != nil {
		t.Fatal(err)
	}
	if err := a.db.Create(&Inbox{
		ChannelID: a.channelID, TenantID: a.tenantID, MessageID: msg.MessageID,
		Input: string(raw), Authority: encodeAuthority(scope), State: "processing",
	}).Error; err != nil {
		t.Fatal(err)
	}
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
		if target != msg.Extra["octo_channel_id"] {
			t.Fatalf("group progress redirected to %q", target)
		}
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
	if err := a.db.Create(&Inbox{
		ChannelID: a.channelID, TenantID: a.tenantID, MessageID: msg.MessageID,
		Input: string(raw), Authority: encodeAuthority(scope), State: "processing",
	}).Error; err != nil {
		t.Fatal(err)
	}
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
	if edits.Load() != 0 {
		t.Fatal("progress was sent after authorization was revoked")
	}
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
	if err := a.db.Create(&row).Error; err != nil {
		t.Fatal(err)
	}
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
				State string `json:"state"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			if body.State != "completed" {
				t.Errorf("wrong recovered state %q", body.State)
			}
			_, _ = w.Write([]byte(`{}`))
		}
	}))
	defer server.Close()
	a.api.base = server.URL
	a.recoverProgressCards(context.Background())
	a.recoverProgressCards(context.Background())
	if sends.Load() != 0 || edits.Load() != 1 {
		t.Fatalf("recovery sent %d new messages and %d edits", sends.Load(), edits.Load())
	}
}

func TestProgressWorkspaceEditAndDelivery(t *testing.T) {
	t.Parallel()
	for stage, want := range map[string]string{
		"workspace_edit": "编辑工作区文件", "workspace_edit:done": "编辑工作区文件", "save": "文件交付",
	} {
		frame := progressData("card", "reasoning", []string{stage}, false, 0)
		require.Equal(t, want, frame["title"])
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
	frame := p.completionFrame(t.Context(), "id", "completed", nil)
	require.Contains(t, frame["collapsedSummary"], "请按回复中的确认命令操作")
	require.NotContains(t, frame["collapsedSummary"], "请查看确认卡")
	insert("ordinary", `{"action":"save_draft"}`)
	require.Contains(t, p.completionFrame(t.Context(), "id", "completed", nil)["collapsedSummary"], "请查看确认卡")
}

func TestProgressRecoveryMinimalStoppedReceipt(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		teamCard bool
		profile  string
	}{
		{name: "ordinary_marker", profile: supportedProgressProfile},
		{name: "interactive_team_marker", teamCard: true, profile: `{"enabled":true,"limits":{"max_payload_bytes":16384},"config":{"card_enabled":true,"interaction_enabled":true,"reasoning_enabled":true,"reasoning_template_ref":{"id":"ai.reasoning-process","version":"0.4.1"}},"templating":{"supported":true,"wire":"template-ref/v1","templates":[{"id":"ai.reasoning-process","version":"0.4.1","views":[{"name":"active","wire_profile":"octo/v2","states":["reasoning","answering"],"actions":["reasoning_stop"]},{"name":"result","wire_profile":"octo/v1","states":["completed","stopped"]},{"name":"error","wire_profile":"octo/v2","states":["error"]}]}]}}`},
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
			edits := make(chan map[string]any, 2)
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/v1/bot/card/profile":
					_, _ = w.Write([]byte(tc.profile))
				case "/v1/bot/message/edit":
					var body struct {
						Data map[string]any `json:"data"`
					}
					if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
						t.Error(err)
					}
					edits <- body.Data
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
			data := <-edits
			want, err := json.Marshal(progressData(data["reasoningId"].(string), "stopped", nil, false, 0))
			require.NoError(t, err)
			got, err := json.Marshal(data)
			require.NoError(t, err)
			require.JSONEq(t, string(want), string(got))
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
		states := make(chan string, 2)
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/v1/bot/card/profile":
				_, _ = w.Write([]byte(supportedProgressProfile))
			case "/v1/bot/message/edit":
				var body struct {
					State string `json:"state"`
				}
				if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
					t.Error(err)
				}
				states <- body.State
				_, _ = w.Write([]byte(`{}`))
			default:
				t.Error("unexpected send")
			}
		}))
		defer server.Close()
		a.api.base = server.URL
		a.recoverProgressCards(t.Context())
		require.Len(t, states, 1)
		require.Equal(t, "error", <-states)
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
