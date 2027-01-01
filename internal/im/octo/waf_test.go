package octo

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Tencent/WeKnora/internal/im"
	"github.com/Tencent/WeKnora/internal/im/octo/format"
	"github.com/stretchr/testify/require"
)

func TestWafSignalMatrixOfficial403VsWafHTML403AndCompact400(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name            string
		err             error
		wantOfficial403 bool
		wantWafBlock    bool
		wantCompact400  bool
		wantCompactNext CardRenderMode
		wantCompactDegr bool
		wantDisplayNext CardRenderMode
		wantDisplayDegr bool
	}{
		{
			name:            "official_err_shared_403_fails_closed",
			err:             &apiStatusError{Status: http.StatusForbidden, ContentType: "application/json; charset=utf-8", OfficialCode: "err.shared.permission_denied"},
			wantOfficial403: true,
			wantWafBlock:    false,
			wantCompactNext: CardModeCompact,
			wantDisplayNext: CardModeCompact,
		},
		{
			name:            "official_err_server_403_fails_closed",
			err:             &apiStatusError{Status: http.StatusForbidden, ContentType: "application/json", OfficialCode: "err.server.bot_api.forbidden"},
			wantOfficial403: true,
			wantWafBlock:    false,
			wantCompactNext: CardModeCompact,
			wantDisplayNext: CardModeCompact,
		},
		{
			name:            "generic_json_403_without_html_fails_closed",
			err:             &apiStatusError{Status: http.StatusForbidden, ContentType: "application/json"},
			wantOfficial403: false,
			wantWafBlock:    false,
			wantCompactNext: CardModeCompact,
			wantDisplayNext: CardModeCompact,
		},
		{
			name:            "html_waf_403_degrades_compact_to_display_to_typing",
			err:             &apiStatusError{Status: http.StatusForbidden, ContentType: "text/html; charset=utf-8", BodyIsHTML: true},
			wantOfficial403: false,
			wantWafBlock:    true,
			wantCompactNext: CardModeDisplay,
			wantCompactDegr: true,
			wantDisplayNext: CardModeTyping,
			wantDisplayDegr: true,
		},
		{
			name:            "html_body_with_wrong_ct_403_still_detected_as_waf",
			err:             &apiStatusError{Status: http.StatusForbidden, ContentType: "application/json", BodyIsHTML: true},
			wantOfficial403: false,
			wantWafBlock:    true,
			wantCompactNext: CardModeDisplay,
			wantCompactDegr: true,
			wantDisplayNext: CardModeTyping,
			wantDisplayDegr: true,
		},
		{
			name:            "plaintext_waf_403_degrades",
			err:             &apiStatusError{Status: http.StatusForbidden, ContentType: "text/plain"},
			wantOfficial403: false,
			wantWafBlock:    true,
			wantCompactNext: CardModeDisplay,
			wantCompactDegr: true,
			wantDisplayNext: CardModeTyping,
			wantDisplayDegr: true,
		},
		{
			name:            "compact_card_validation_400_degrades_compact_only",
			err:             &apiStatusError{Status: http.StatusBadRequest, ContentType: "application/json", OfficialCode: "err.server.bot_api.invalid_card"},
			wantCompact400:  true,
			wantCompactNext: CardModeDisplay,
			wantCompactDegr: true,
			wantDisplayNext: CardModeCompact,
			wantDisplayDegr: false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			require.Equal(t, tc.wantOfficial403, isOfficialBusiness403(tc.err))
			require.Equal(t, tc.wantWafBlock, isWafBlockSignal(tc.err))
			require.Equal(t, tc.wantCompact400, isCompactCardValidation400(tc.err))

			s1 := NewWafFallbackState()
			next, degraded := s1.RecordFailure(CardModeCompact, tc.err)
			require.Equal(t, tc.wantCompactNext, next)
			require.Equal(t, tc.wantCompactDegr, degraded)

			s2 := NewWafFallbackState()
			next2, degraded2 := s2.RecordFailure(CardModeDisplay, tc.err)
			require.Equal(t, tc.wantDisplayNext, next2)
			require.Equal(t, tc.wantDisplayDegr, degraded2)
		})
	}
}

func TestAPIClientRecordsStatusErrorMetadataWithoutLeakingBody(t *testing.T) {
	t.Parallel()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/official403":
			w.Header().Set("Content-Type", "application/json; charset=utf-8")
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`{"error":{"code":"err.server.bot_api.not_member","message":"secret internal trace"}}`))
		case "/waf403":
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`<!DOCTYPE html><html><title>403 Forbidden</title><body>WAF internal-node-01</body></html>`))
		default:
			w.WriteHeader(http.StatusBadRequest)
		}
	}))
	defer server.Close()

	api, err := newAPI("bf_test")
	require.NoError(t, err)
	api.base = server.URL

	err1 := api.post(context.Background(), "/official403", map[string]any{}, nil)
	require.Error(t, err1)
	require.True(t, isOfficialBusiness403(err1))
	require.False(t, isWafBlockSignal(err1))
	require.NotContains(t, err1.Error(), "secret internal trace")

	err2 := api.post(context.Background(), "/waf403", map[string]any{}, nil)
	require.Error(t, err2)
	require.False(t, isOfficialBusiness403(err2))
	require.True(t, isWafBlockSignal(err2))
	require.NotContains(t, err2.Error(), "internal-node-01")
}

func TestProgressCardWafElasticFallbackCompactToDisplayToTyping(t *testing.T) {
	t.Parallel()
	a, msg := durableAdapter(t)
	a.setProgressCoalesceIntervalForTest(20 * time.Millisecond)
	msg.ChatType = im.ChatTypeDirect
	msg.Extra["octo_channel_type"] = "1"
	scope := &im.ExecutionScope{AccountID: "a", ScopeID: "dm:user", Revision: "r", KnowledgeBaseIDs: []string{"kb"}}
	a.policy = func(context.Context, *im.IMChannel, *im.IncomingMessage) (*im.ExecutionScope, error) {
		return scope, nil
	}
	raw, err := json.Marshal(msg)
	require.NoError(t, err)
	require.NoError(t, a.db.Create(&Inbox{
		ChannelID: a.channelID, TenantID: a.tenantID, MessageID: msg.MessageID,
		Input: string(raw), Authority: encodeAuthority(scope), State: "processing",
	}).Error)

	var compactCalls, displayCalls, editCalls atomic.Int32
	displayCreated := make(chan map[string]any, 1)
	displayEdited := make(chan map[string]any, 4)

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/bot/card/profile":
			_, _ = w.Write([]byte(supportedProgressProfile))
		case "/v1/bot/sendMessage":
			var body struct {
				Payload map[string]any `json:"payload"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			rawPayload, _ := json.Marshal(body.Payload)
			if strings.Contains(string(rawPayload), "Action.ToggleVisibility") {
				compactCalls.Add(1)
				w.Header().Set("Content-Type", "text/html")
				w.WriteHeader(http.StatusForbidden)
				_, _ = w.Write([]byte("<html><body>Blocked by WAF</body></html>"))
				return
			}
			displayCalls.Add(1)
			displayCreated <- body.Payload
			_, _ = w.Write([]byte(`{"message_id":"777001"}`))
		case "/v1/bot/message/edit":
			editCalls.Add(1)
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			displayEdited <- body
			_, _ = w.Write([]byte(`{}`))
		}
	}))
	defer server.Close()
	a.api.base = server.URL

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	p := a.StartProcessingProgress(ctx, msg)
	require.NotNil(t, p)

	select {
	case payload := <-displayCreated:
		require.Equal(t, float64(17), payload["type"])
		require.Equal(t, "octo/v1", payload["profile"])
		raw, _ := json.Marshal(payload)
		require.NotContains(t, string(raw), "Action.ToggleVisibility")
		require.NotContains(t, string(raw), "data:image/svg+xml")
		require.Equal(t, CardModeDisplay, a.wafFallback().Mode())
	case <-time.After(2 * time.Second):
		t.Fatal("display fallback card was not created")
	}

	p.Report("knowledge")
	select {
	case edit := <-displayEdited:
		contentEdit, ok := edit["content_edit"].(string)
		require.True(t, ok)
		require.Contains(t, contentEdit, "AdaptiveCard")
		require.Contains(t, contentEdit, "知识库")
		require.NotContains(t, contentEdit, "Action.ToggleVisibility")
	case <-time.After(2 * time.Second):
		t.Fatal("display card edit missing")
	}

	p.Finish(im.ProcessingCompleted)
	cancel()
	select {
	case <-p.(*progressCard).done:
	case <-time.After(2 * time.Second):
		t.Fatal("progress card did not stop")
	}
	require.Equal(t, int32(1), compactCalls.Load())
	require.Equal(t, int32(1), displayCalls.Load())
	require.GreaterOrEqual(t, editCalls.Load(), int32(1))

	// Now simulate display mode also getting WAF HTML 403 -> degrades to typing.
	next, degraded := a.wafFallback().RecordFailure(CardModeDisplay, &apiStatusError{
		Status: http.StatusForbidden, ContentType: "text/html", BodyIsHTML: true,
	})
	require.True(t, degraded)
	require.Equal(t, CardModeTyping, next)
	require.Equal(t, CardModeTyping, a.wafFallback().Mode())
}

func TestProgressCardOfficial403NeverTriggersWafFallback(t *testing.T) {
	t.Parallel()
	a, msg := durableAdapter(t)
	msg.ChatType = im.ChatTypeDirect
	msg.Extra["octo_channel_type"] = "1"
	scope := &im.ExecutionScope{AccountID: "a", ScopeID: "dm:user", Revision: "r", KnowledgeBaseIDs: []string{"kb"}}
	a.policy = func(context.Context, *im.IMChannel, *im.IncomingMessage) (*im.ExecutionScope, error) {
		return scope, nil
	}
	raw, err := json.Marshal(msg)
	require.NoError(t, err)
	require.NoError(t, a.db.Create(&Inbox{
		ChannelID: a.channelID, TenantID: a.tenantID, MessageID: msg.MessageID,
		Input: string(raw), Authority: encodeAuthority(scope), State: "processing",
	}).Error)

	var sendCalls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/bot/card/profile":
			_, _ = w.Write([]byte(supportedProgressProfile))
		case "/v1/bot/sendMessage":
			sendCalls.Add(1)
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`{"error":{"code":"err.server.bot_api.forbidden"}}`))
		}
	}))
	defer server.Close()
	a.api.base = server.URL

	p := a.StartProcessingProgress(context.Background(), msg)
	require.NotNil(t, p)
	select {
	case <-p.(*progressCard).done:
	case <-time.After(2 * time.Second):
		t.Fatal("progress card did not fail closed")
	}
	require.Equal(t, int32(1), sendCalls.Load(), "official 403 must never retry as display card")
	require.Equal(t, CardModeCompact, a.wafFallback().Mode(), "official 403 must never degrade WAF mode")
}

func TestProgressFrameKeySHA256HourScaleDedupAndGroupDelayConfig(t *testing.T) {
	t.Parallel()
	renderAt := func(elapsed time.Duration, history []string) format.ProgressCardResult {
		p := &progressCard{started: time.Now().Add(-elapsed)}
		res, ok := p.renderCard(CardModeCompact, "rid", "reasoning", history, false, false, false, false, false, format.DefaultProgressMaxPayloadBytes, 0)
		require.True(t, ok)
		return res
	}
	d10s := renderAt(10*time.Second, []string{"knowledge"})
	d45m := renderAt(45*time.Minute+5*time.Second, []string{"knowledge"})
	d2h := renderAt(2*time.Hour+15*time.Minute, []string{"knowledge"})

	require.Len(t, d10s.Fingerprint, 64, "fingerprint must be a 64-char SHA-256 hex digest")
	require.Equal(t, d10s.Fingerprint, d45m.Fingerprint)
	require.Equal(t, d10s.Fingerprint, d2h.Fingerprint)
	require.Contains(t, d10s.Summary, "已用时 10 秒")
	require.Contains(t, d45m.Summary, "已用时 45 分 5 秒")
	require.Contains(t, d2h.Summary, "已用时 2 小时 15 分")

	// Different semantic state produces a different SHA-256 digest.
	dChanged := renderAt(2*time.Hour+15*time.Minute, []string{"knowledge:done", "documents"})
	require.NotEqual(t, d2h.Fingerprint, dChanged.Fingerprint)

	// Configurable group card delay with test override precedence.
	a := &Adapter{}
	require.Equal(t, 1200*time.Millisecond, a.groupProgressWait())
	a.SetGroupProgressDelay(2500 * time.Millisecond)
	require.Equal(t, 2500*time.Millisecond, a.groupProgressWait())
	a.setGroupProgressDelayForTest(15 * time.Millisecond)
	require.Equal(t, 15*time.Millisecond, a.groupProgressWait())

	// Concurrency safety check on WafFallbackState under -race.
	waf := NewWafFallbackState()
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			_ = waf.Mode()
			if idx%2 == 0 {
				waf.RecordFailure(CardModeCompact, &apiStatusError{Status: 403, ContentType: "text/html", BodyIsHTML: true})
			} else {
				waf.RecordFailure(CardModeCompact, &apiStatusError{Status: 403, ContentType: "application/json", OfficialCode: "err.shared.denied"})
			}
			_, _, _ = waf.Snapshot()
		}(i)
	}
	wg.Wait()
	require.Equal(t, CardModeDisplay, waf.Mode())
}

func TestReconcileTeamFilesHonorsDisplayCardMode(t *testing.T) {
	t.Parallel()
	a, msg := durableAdapter(t)
	msg.ChatType = im.ChatTypeDirect
	msg.Extra["octo_channel_type"] = "1"
	msg.Extra["octo_channel_id"] = msg.UserID
	taskID := "abcdef123456"
	now := time.Now()
	team := &teamProgress{
		TaskID:      taskID,
		StartedAt:   now.Add(-5 * time.Second),
		FinishedAt:  now,
		Outcome:     im.ProcessingCompleted,
		HasResult:   true,
		Partial:     true,
		Attachments: 1,
	}
	teamJSON, err := json.Marshal(team)
	require.NoError(t, err)
	outputJSON, err := json.Marshal(im.OutputProgress{Saved: 2, Sent: 1, Failed: 1})
	require.NoError(t, err)
	msg.Extra[teamClaimKey] = taskID
	msg.Extra[teamProgressKey] = string(teamJSON)
	msg.Extra[outputProgressKey] = string(outputJSON)
	msg.Extra["octo_progress_message_id"] = "777009"
	msg.Extra["octo_progress_closed"] = "true"
	msg.Extra[progressRenderModeKey] = string(CardModeDisplay)

	scope := &im.ExecutionScope{
		AccountID:        "a",
		ScopeID:          "dm:user",
		Revision:         "r",
		KnowledgeBaseIDs: []string{"kb"},
		TeamPolicy:       &im.OctoTeamPolicy{Mode: "auto", ProgressCard: true, ShowTools: true, ShowNames: true},
	}
	a.policy = func(context.Context, *im.IMChannel, *im.IncomingMessage) (*im.ExecutionScope, error) {
		return scope, nil
	}
	raw, err := json.Marshal(msg)
	require.NoError(t, err)
	require.NoError(t, a.db.Create(&Inbox{
		ChannelID: a.channelID, TenantID: a.tenantID, MessageID: msg.MessageID,
		Input: string(raw), Authority: encodeAuthority(scope), State: "delivered", Reply: "final answer",
	}).Error)

	var gotEdit map[string]any
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/bot/card/profile":
			_, _ = w.Write([]byte(supportedProgressProfile))
		case "/v1/bot/message/edit":
			_ = json.NewDecoder(r.Body).Decode(&gotEdit)
			_, _ = w.Write([]byte(`{}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer server.Close()
	a.api.base = server.URL

	a.ReconcileTeamFiles(context.Background(), msg, msg.MessageID, taskID, 2, true)
	require.NotNil(t, gotEdit, "ReconcileTeamFiles must edit the closed display-mode card")
	require.NotContains(t, gotEdit, "template_ref", "display-mode reconcile must not send template_ref")
	contentEdit, ok := gotEdit["content_edit"].(string)
	require.True(t, ok, "display-mode reconcile must send content_edit")
	require.Contains(t, contentEdit, `"profile":"octo/v1"`)
	require.Contains(t, contentEdit, `"AdaptiveCard"`)
}
