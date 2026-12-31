package octo

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/Tencent/WeKnora/internal/im"
	"github.com/Tencent/WeKnora/internal/im/octo/wire"
	"github.com/stretchr/testify/require"
)

func newVoiceTestAdapter(t *testing.T, token, uid, owner string, allowVoice bool, handler http.HandlerFunc) (*Adapter, *httptest.Server) {
	t.Helper()
	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)

	a := &Adapter{
		uid:           uid,
		verifiedOwner: owner,
		api: &apiClient{
			token: token,
			base:  srv.URL,
			http:  srv.Client(),
		},
		policy: func(_ context.Context, _ *im.IMChannel, msg *im.IncomingMessage) (*im.ExecutionScope, error) {
			if msg == nil {
				return nil, im.ErrScopeDenied
			}
			scopeID := "group:g1"
			if msg.ChatType == im.ChatTypeDirect {
				scopeID = "dm:" + msg.UserID
			}
			return &im.ExecutionScope{
				AccountID:               "acc1",
				ScopeID:                 scopeID,
				Revision:                "rev1",
				KnowledgeBaseIDs:        []string{"kb1"},
				AllowVoiceTranscription: allowVoice,
			}, nil
		},
	}
	return a, srv
}

func TestVoiceTranscribeOptInOffVsOn(t *testing.T) {
	t.Parallel()

	var calls atomic.Int32
	aOff, _ := newVoiceTestAdapter(t, "bf_user_token", "knowledge_bot", "owner_u1", false, func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"success":true,"data":{"text":"hello"}}`))
	})
	dm := &im.IncomingMessage{
		Platform: Platform, UserID: "owner_u1", ChatType: im.ChatTypeDirect,
		MessageID: "octo:knowledge_bot:100",
	}
	text, err := aOff.TranscribeVoice(t.Context(), dm, "https://cdn.deepminer.com.cn/voice/a.ogg", 1024)
	require.ErrorIs(t, err, ErrVoiceDisabled)
	require.Empty(t, text)
	require.Zero(t, calls.Load(), "voice transcription disabled must not call API")

	var gotPath, gotAuth string
	var gotBody map[string]any
	aOn, _ := newVoiceTestAdapter(t, "bf_user_token", "knowledge_bot", "owner_u1", true, func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		gotPath = r.URL.Path
		gotAuth = r.Header.Get("Authorization")
		_ = json.NewDecoder(r.Body).Decode(&gotBody)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"success":true,"data":{"text":"  帮我查询年假制度  ","language":"zh"}}`))
	})
	text, err = aOn.TranscribeVoice(t.Context(), dm, "voice/2026/a.ogg", 4096)
	require.NoError(t, err)
	require.Equal(t, "帮我查询年假制度", text)
	require.Equal(t, "/v1/bot/voice/transcribe", gotPath)
	require.Equal(t, "Bearer bf_user_token", gotAuth)
	require.Equal(t, "https://cdn.deepminer.com.cn/voice/2026/a.ogg", gotBody["audio_url"])
	require.Equal(t, float64(4096), gotBody["size"])
	require.Equal(t, int32(1), calls.Load())
}

func TestVoiceTranscribeDeniesAppBotOversizedUntrustedCDNAndRevokedAuth(t *testing.T) {
	t.Parallel()

	var calls atomic.Int32
	handler := func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		_, _ = w.Write([]byte(`{"success":true,"data":{"text":"should not be called"}}`))
	}
	dm := &im.IncomingMessage{
		Platform: Platform, UserID: "owner_u1", ChatType: im.ChatTypeDirect,
		MessageID: "octo:knowledge_bot:101",
	}

	// 1. App Bot token (non-bf_) must be denied before any HTTP call.
	appBot, _ := newVoiceTestAdapter(t, "ba_app_bot_token", "app_bot", "owner_u1", true, handler)
	_, err := appBot.TranscribeVoice(t.Context(), dm, "https://cdn.deepminer.com.cn/v.ogg", 1024)
	require.ErrorIs(t, err, ErrVoiceUserBotOnly)
	require.Zero(t, calls.Load())

	// 2. Audio exceeding 20 MiB must be denied before any HTTP call.
	userBot, _ := newVoiceTestAdapter(t, "bf_user_token", "knowledge_bot", "owner_u1", true, handler)
	_, err = userBot.TranscribeVoice(t.Context(), dm, "https://cdn.deepminer.com.cn/v.ogg", maxVoiceAudioBytes+1)
	require.ErrorIs(t, err, ErrVoiceAudioTooLarge)
	require.Zero(t, calls.Load())

	// 3. Untrusted CDN URL must be denied before any HTTP call.
	for _, badURL := range []string{
		"http://cdn.deepminer.com.cn/v.ogg",
		"https://evil.example.com/v.ogg",
		"https://127.0.0.1/v.ogg",
		"https://cdn.deepminer.com.cn:8443/v.ogg",
		"https://user:pass@cdn.deepminer.com.cn/v.ogg",
	} {
		_, err = userBot.TranscribeVoice(t.Context(), dm, badURL, 1024)
		require.Error(t, err, "URL should be rejected: %s", badURL)
	}
	require.Zero(t, calls.Load())

	// 4. Live AuthorizeExecution revocation denies before any HTTP call.
	userBot.policy = func(_ context.Context, _ *im.IMChannel, _ *im.IncomingMessage) (*im.ExecutionScope, error) {
		return nil, im.ErrScopeDenied
	}
	_, err = userBot.TranscribeVoice(t.Context(), dm, "https://cdn.deepminer.com.cn/v.ogg", 1024)
	require.ErrorIs(t, err, im.ErrScopeDenied)
	require.Zero(t, calls.Load())
}

func TestVoiceTranscribeBoundedResponseAndTextCap(t *testing.T) {
	t.Parallel()

	// Oversized text gets capped at maxVoiceTranscriptRunes.
	longText := strings.Repeat("语", maxVoiceTranscriptRunes+500)
	a, _ := newVoiceTestAdapter(t, "bf_user_token", "knowledge_bot", "owner_u1", true, func(w http.ResponseWriter, _ *http.Request) {
		payload, _ := json.Marshal(map[string]any{
			"success": true,
			"data":    map[string]any{"text": longText},
		})
		_, _ = w.Write(payload)
	})
	dm := &im.IncomingMessage{Platform: Platform, UserID: "owner_u1", ChatType: im.ChatTypeDirect, MessageID: "octo:knowledge_bot:102"}
	got, err := a.TranscribeVoice(t.Context(), dm, "https://cdn.deepminer.com.cn/v.ogg", 512)
	require.NoError(t, err)
	require.Len(t, []rune(got), maxVoiceTranscriptRunes)

	// Oversized JSON response (> wire.MaxPacket) fails closed.
	aBig, _ := newVoiceTestAdapter(t, "bf_user_token", "knowledge_bot", "owner_u1", true, func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"success":true,"data":{"text":"` + strings.Repeat("a", wire.MaxPacket+100) + `"}}`))
	})
	_, err = aBig.TranscribeVoice(t.Context(), dm, "https://cdn.deepminer.com.cn/v.ogg", 512)
	require.Error(t, err)

	// Empty transcript fails honestly.
	aEmpty, _ := newVoiceTestAdapter(t, "bf_user_token", "knowledge_bot", "owner_u1", true, func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"success":true,"data":{"text":"   "}}`))
	})
	_, err = aEmpty.TranscribeVoice(t.Context(), dm, "https://cdn.deepminer.com.cn/v.ogg", 512)
	require.ErrorIs(t, err, ErrVoiceEmptyTranscript)
}

func TestVoiceContextStrictlyOwnerDMHumanUserBotAndBounded(t *testing.T) {
	t.Parallel()

	var stored string
	var calls atomic.Int32
	a, _ := newVoiceTestAdapter(t, "bf_user_token", "knowledge_bot", "owner_u1", true, func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		require.Equal(t, "/v1/bot/voice/context", r.URL.Path)
		switch r.Method {
		case http.MethodGet:
			payload, _ := json.Marshal(map[string]any{"success": true, "data": map[string]any{"content": stored}})
			_, _ = w.Write(payload)
		case http.MethodPut:
			var body struct {
				Content string `json:"content"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			stored = body.Content
			_, _ = w.Write([]byte(`{"success":true}`))
		case http.MethodDelete:
			stored = ""
			_, _ = w.Write([]byte(`{"success":true}`))
		default:
			w.WriteHeader(http.StatusMethodNotAllowed)
		}
	})

	ownerDM := &im.IncomingMessage{Platform: Platform, UserID: "owner_u1", ChatType: im.ChatTypeDirect, MessageID: "octo:knowledge_bot:201"}
	otherDM := &im.IncomingMessage{Platform: Platform, UserID: "other_u2", ChatType: im.ChatTypeDirect, MessageID: "octo:knowledge_bot:202"}
	botDM := &im.IncomingMessage{Platform: Platform, UserID: "helper_bot", ChatType: im.ChatTypeDirect, MessageID: "octo:knowledge_bot:203"}
	groupMsg := &im.IncomingMessage{Platform: Platform, UserID: "owner_u1", ChatType: im.ChatTypeGroup, ChatID: "g1", MessageID: "octo:knowledge_bot:204"}

	// Non-owner, bot principal, and group messages are all denied with zero HTTP calls.
	for _, bad := range []*im.IncomingMessage{otherDM, botDM, groupMsg} {
		require.ErrorIs(t, a.PutVoiceContext(t.Context(), bad, "术语表"), ErrVoiceContextDenied)
		_, err := a.GetVoiceContext(t.Context(), bad)
		require.ErrorIs(t, err, ErrVoiceContextDenied)
		require.ErrorIs(t, a.DeleteVoiceContext(t.Context(), bad), ErrVoiceContextDenied)
	}
	require.Zero(t, calls.Load())

	// App Bot denied even for verified owner DM.
	appBot, _ := newVoiceTestAdapter(t, "ba_app_token", "knowledge_bot", "owner_u1", true, func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		w.WriteHeader(http.StatusOK)
	})
	require.ErrorIs(t, appBot.PutVoiceContext(t.Context(), ownerDM, "术语表"), ErrVoiceUserBotOnly)
	require.Zero(t, calls.Load())

	// > 10,000 runes rejected before HTTP call; exactly 10,000 runes accepted.
	require.ErrorIs(t, a.PutVoiceContext(t.Context(), ownerDM, strings.Repeat("词", maxVoiceContextRunes+1)), ErrVoiceContextTooLong)
	require.Zero(t, calls.Load())

	exact := strings.Repeat("词", maxVoiceContextRunes)
	require.NoError(t, a.PutVoiceContext(t.Context(), ownerDM, exact))
	got, err := a.GetVoiceContext(t.Context(), ownerDM)
	require.NoError(t, err)
	require.Equal(t, exact, got)
	require.NoError(t, a.DeleteVoiceContext(t.Context(), ownerDM))
	got, err = a.GetVoiceContext(t.Context(), ownerDM)
	require.NoError(t, err)
	require.Empty(t, got)
}

func TestNormalizeVoiceNeverSetsCommandTextAndPreservesAudioMetadata(t *testing.T) {
	t.Parallel()
	a, err := NewAdapter("bf_test", "knowledge_bot")
	require.NoError(t, err)

	// Direct voice message (type: 4) with mention metadata must NOT set octo_command_text.
	raw := &wire.Message{
		ID:          "2098355867442221099",
		Sender:      "user1",
		Channel:     "group1",
		ChannelType: 2,
		Payload: json.RawMessage(`{
			"type": 4,
			"content": "@bot /clear",
			"url": "audio/2026/msg.ogg",
			"size": 2048,
			"mention": {
				"uids": ["knowledge_bot"],
				"entities": [{"uid": "knowledge_bot", "offset": 0, "length": 4}]
			}
		}`),
	}
	msg, err := a.Normalize(raw)
	require.NoError(t, err)
	require.NotNil(t, msg)
	require.Empty(t, msg.Content)
	require.Empty(t, msg.FileKey)
	require.Empty(t, msg.Extra["octo_command_text"])
	require.Equal(t, "audio", msg.Extra["raw_msgtype"])
	require.Equal(t, "https://cdn.deepminer.com.cn/audio/2026/msg.ogg", msg.Extra["octo_voice_url"])
	require.Equal(t, "2048", msg.Extra["octo_voice_size"])

	// Quoted voice message records octo_quoted_voice_url while keeping Quote.FileKey empty.
	rawQuoted := &wire.Message{
		ID:          "2098355867442221100",
		Sender:      "user1",
		Channel:     "group1",
		ChannelType: 2,
		Payload: json.RawMessage(`{
			"type": 1,
			"content": "@bot 总结一下这条语音",
			"mention": {"uids": ["knowledge_bot"]},
			"reply": {
				"message_id": "2098355867442221098",
				"from_uid": "user2",
				"payload": {"type": 4, "url": "audio/quoted.ogg", "size": 4096}
			}
		}`),
	}
	msgQuoted, err := a.Normalize(rawQuoted)
	require.NoError(t, err)
	require.NotNil(t, msgQuoted.Quote)
	require.Equal(t, "voice", msgQuoted.Quote.NonTextType)
	require.Empty(t, msgQuoted.Quote.FileKey)
	require.Equal(t, "https://cdn.deepminer.com.cn/audio/quoted.ogg", msgQuoted.Extra["octo_quoted_voice_url"])
	require.Equal(t, "4096", msgQuoted.Extra["octo_quoted_voice_size"])
}

func TestPermitsReplyRevokesWhenVoiceTranscriptionDisabled(t *testing.T) {
	t.Parallel()
	admitted := &im.ExecutionScope{
		AccountID:               "acc1",
		ScopeID:                 "dm:owner",
		Revision:                "rev1",
		KnowledgeBaseIDs:        []string{"kb1"},
		AllowVoiceTranscription: true,
	}
	auth := encodeAuthority(admitted)
	stillAllowed := *admitted
	require.True(t, permitsReply(auth, &stillAllowed))

	revoked := *admitted
	revoked.AllowVoiceTranscription = false
	require.False(t, permitsReply(auth, &revoked))
}

func TestVerifyAndReserveSteerEnforcesInboxPersistenceLiveAuthAndNoAmbiguousReceipts(t *testing.T) {
	t.Parallel()
	db := openFastMemorySQLite(t, true)
	require.NoError(t, db.AutoMigrate(&Inbox{}))

	allow := true
	a := &Adapter{
		db:        db,
		channelID: "ch1",
		tenantID:  1,
		uid:       "knowledge_bot",
		policy: func(_ context.Context, _ *im.IMChannel, _ *im.IncomingMessage) (*im.ExecutionScope, error) {
			if !allow {
				return nil, im.ErrScopeDenied
			}
			return &im.ExecutionScope{
				AccountID:        "acc1",
				ScopeID:          "dm:u1",
				Revision:         "rev1",
				KnowledgeBaseIDs: []string{"kb1"},
			}, nil
		},
	}
	scope, err := a.AuthorizeExecution(t.Context(), nil, &im.IncomingMessage{Platform: Platform})
	require.NoError(t, err)
	auth := encodeAuthority(scope)

	targetMsg := &im.IncomingMessage{Platform: Platform, UserID: "u1", MessageID: "octo:knowledge_bot:1", Content: "first", Extra: map[string]string{}}
	followMsg := &im.IncomingMessage{Platform: Platform, UserID: "u1", MessageID: "octo:knowledge_bot:2", Content: "second", Extra: map[string]string{}}
	targetJSON, _ := json.Marshal(targetMsg)
	followJSON, _ := json.Marshal(followMsg)

	// 1. Missing follow-up inbox row fails closed.
	require.NoError(t, db.Create(&Inbox{
		ChannelID: "ch1", MessageID: targetMsg.MessageID, TenantID: 1,
		Input: string(targetJSON), Authority: auth, State: "processing",
	}).Error)
	_, err = a.VerifyAndReserveSteer(t.Context(), followMsg, targetMsg.MessageID)
	require.Error(t, err)

	// 2. Persisted follow-up + clean processing target succeeds.
	require.NoError(t, db.Create(&Inbox{
		ChannelID: "ch1", MessageID: followMsg.MessageID, TenantID: 1,
		Input: string(followJSON), Authority: auth, State: "processing",
	}).Error)
	gotScope, err := a.VerifyAndReserveSteer(t.Context(), followMsg, targetMsg.MessageID)
	require.NoError(t, err)
	require.NotNil(t, gotScope)

	// 3. CompleteSteeredFollowup transitions follow-up row to finished with octo_steered_into metadata.
	require.NoError(t, a.CompleteSteeredFollowup(t.Context(), followMsg.MessageID, targetMsg.MessageID))
	var updated Inbox
	require.NoError(t, db.Where("message_id = ?", followMsg.MessageID).First(&updated).Error)
	require.Equal(t, "finished", updated.State)
	var decoded im.IncomingMessage
	require.NoError(t, json.Unmarshal([]byte(updated.Input), &decoded))
	require.Equal(t, targetMsg.MessageID, decoded.Extra[steeredIntoKey])

	// 3b. ReopenSteeredFollowup rejects wrong targetMessageID, then restores
	// state="processing" and removes octo_steered_into for the matching target.
	require.Error(t, a.ReopenSteeredFollowup(t.Context(), followMsg.MessageID, "octo:knowledge_bot:999"))
	require.NoError(t, a.ReopenSteeredFollowup(t.Context(), followMsg.MessageID, targetMsg.MessageID))
	var reopened Inbox
	require.NoError(t, db.Where("message_id = ?", followMsg.MessageID).First(&reopened).Error)
	require.Equal(t, "processing", reopened.State)
	var reopenedDecoded im.IncomingMessage
	require.NoError(t, json.Unmarshal([]byte(reopened.Input), &reopenedDecoded))
	require.Empty(t, reopenedDecoded.Extra[steeredIntoKey])
	// Reopening a non-"finished" row fails closed.
	require.Error(t, a.ReopenSteeredFollowup(t.Context(), followMsg.MessageID, targetMsg.MessageID))

	// 4. Target with reply_pending / ambiguous receipt fails closed.
	follow3 := &im.IncomingMessage{Platform: Platform, UserID: "u1", MessageID: "octo:knowledge_bot:3", Content: "third", Extra: map[string]string{}}
	follow3JSON, _ := json.Marshal(follow3)
	require.NoError(t, db.Create(&Inbox{
		ChannelID: "ch1", MessageID: follow3.MessageID, TenantID: 1,
		Input: string(follow3JSON), Authority: auth, State: "processing",
	}).Error)
	require.NoError(t, db.Model(&Inbox{}).Where("message_id = ?", targetMsg.MessageID).Update("state", "reply_pending").Error)
	_, err = a.VerifyAndReserveSteer(t.Context(), follow3, targetMsg.MessageID)
	require.Error(t, err)

	// 4b. Target hot columns (ack_digest, team_claim_id, reply_plan_state) fail closed.
	require.NoError(t, db.Model(&Inbox{}).Where("message_id = ?", targetMsg.MessageID).Updates(map[string]any{
		"state": "processing", "ack_digest": "digest-1",
	}).Error)
	_, err = a.VerifyAndReserveSteer(t.Context(), follow3, targetMsg.MessageID)
	require.Error(t, err)
	require.NoError(t, db.Model(&Inbox{}).Where("message_id = ?", targetMsg.MessageID).Updates(map[string]any{
		"ack_digest": "", "team_claim_id": "team-1",
	}).Error)
	_, err = a.VerifyAndReserveSteer(t.Context(), follow3, targetMsg.MessageID)
	require.Error(t, err)
	require.NoError(t, db.Model(&Inbox{}).Where("message_id = ?", targetMsg.MessageID).Updates(map[string]any{
		"team_claim_id": "", "reply_plan_state": "uncertain",
	}).Error)
	_, err = a.VerifyAndReserveSteer(t.Context(), follow3, targetMsg.MessageID)
	require.Error(t, err)
	require.NoError(t, db.Model(&Inbox{}).Where("message_id = ?", targetMsg.MessageID).Update("reply_plan_state", "").Error)

	// 5. Revoked live authorization returns ErrScopeDenied.
	require.NoError(t, db.Model(&Inbox{}).Where("message_id = ?", targetMsg.MessageID).Update("state", "processing").Error)
	allow = false
	_, err = a.VerifyAndReserveSteer(t.Context(), follow3, targetMsg.MessageID)
	require.ErrorIs(t, err, im.ErrScopeDenied)
}
