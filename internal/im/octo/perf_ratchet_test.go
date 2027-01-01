package octo

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Tencent/WeKnora/internal/event"
	"github.com/Tencent/WeKnora/internal/im"
	"github.com/Tencent/WeKnora/internal/im/octo/wire"
	"github.com/Tencent/WeKnora/internal/octobusiness"
	"github.com/Tencent/WeKnora/internal/octointegration"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

func TestP0HTTPTransportPoolsPreserveSecurityAndKeepAlive(t *testing.T) {
	client, err := newAPI("bf_perf_transport_pool_token")
	require.NoError(t, err)
	require.Equal(t, 20*time.Second, client.http.Timeout)
	require.ErrorIs(t, client.http.CheckRedirect(nil, nil), http.ErrUseLastResponse)

	tr, ok := client.http.Transport.(*http.Transport)
	require.True(t, ok, "apiClient must use a dedicated *http.Transport")
	require.Equal(t, 64, tr.MaxIdleConns)
	require.Equal(t, 32, tr.MaxIdleConnsPerHost)
	require.Equal(t, 64, tr.MaxConnsPerHost)
	require.Equal(t, 90*time.Second, tr.IdleConnTimeout)
	require.True(t, tr.ForceAttemptHTTP2)
	require.NotNil(t, tr.Proxy)

	t.Setenv("SSRF_DNS_WHITELIST_ONLY", "false")
	attClient, err := attachmentClient(testCDNURL, "8.8.4.4")
	require.NoError(t, err)
	require.ErrorIs(t, attClient.CheckRedirect(nil, nil), http.ErrUseLastResponse)
	attTr, ok := attClient.Transport.(*http.Transport)
	require.True(t, ok)
	require.False(t, attTr.DisableKeepAlives)
	require.Equal(t, 16, attTr.MaxIdleConnsPerHost)
	require.Equal(t, 60*time.Second, attTr.IdleConnTimeout)
	require.Nil(t, attTr.Proxy)
	require.Nil(t, attTr.TLSClientConfig)
}

type perfRatchetFixture struct {
	db              *gorm.DB
	adapter         *Adapter
	channel         *im.IMChannel
	server          *httptest.Server
	memberCalls     atomic.Int32
	sendCalls       atomic.Int32
	batchUserCalls  atomic.Int32
	singleUserCalls atomic.Int32
	presignCalls    atomic.Int32
	cardProfileCall atomic.Int32
	mdCalls         atomic.Int32

	mu             sync.Mutex
	memberAdmitted bool
	batchMode      string // "array", "object", "404"
	lastPayloads   []map[string]any
	onSend         func(n int)
}

func newPerfRatchetFixture(t *testing.T, allowFileDelivery bool) *perfRatchetFixture {
	t.Helper()
	db, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "perf-ratchet.db")), &gorm.Config{})
	require.NoError(t, err)
	sqlDB, err := db.DB()
	require.NoError(t, err)
	t.Cleanup(func() { _ = sqlDB.Close() })

	require.NoError(t, db.AutoMigrate(
		&octointegration.Connection{},
		&octointegration.Scope{},
		&octointegration.Binding{},
		&octointegration.RelayTarget{},
		&octobusiness.Contact{},
		&Inbox{},
		&fileDeliveryEntry{},
	))
	for _, stmt := range []string{
		`CREATE TABLE im_channels (id TEXT PRIMARY KEY, tenant_id INTEGER, agent_id TEXT, platform TEXT, enabled BOOLEAN, mode TEXT, session_mode TEXT, credentials TEXT, knowledge_base_id TEXT, updated_at DATETIME, deleted_at DATETIME)`,
		`CREATE TABLE knowledge_bases (id TEXT PRIMARY KEY, tenant_id INTEGER, deleted_at DATETIME, im_visibility TEXT NOT NULL DEFAULT 'restricted', is_temporary BOOLEAN NOT NULL DEFAULT FALSE)`,
		`CREATE TABLE octo_scope_knowledge_grants (tenant_id INTEGER, scope_id TEXT, knowledge_base_id TEXT, PRIMARY KEY (tenant_id, scope_id, knowledge_base_id))`,
		`INSERT INTO knowledge_bases(id, tenant_id, deleted_at) VALUES ('kb-1', 1, NULL)`,
	} {
		require.NoError(t, db.Exec(stmt).Error)
	}
	creds := map[string]any{
		"account_id":          "acct-1",
		"bot_uid":             "bot-1",
		"allow_file_delivery": allowFileDelivery,
	}
	credsRaw, err := json.Marshal(creds)
	require.NoError(t, err)
	require.NoError(t, db.Exec(
		`INSERT INTO im_channels(id, tenant_id, agent_id, platform, enabled, mode, session_mode, credentials, knowledge_base_id, updated_at) VALUES ('ch-1', 1, 'agent-1', 'octo', 1, 'websocket', 'user', ?, 'kb-1', CURRENT_TIMESTAMP)`,
		string(credsRaw),
	).Error)
	now := time.Now()
	require.NoError(t, db.Create(&octointegration.Connection{
		TenantID: 1, AccountID: "acct-1", Token: "enc:snapshot",
		VerifiedIdentity: types.JSON(`{"bot_uid":"bot-1","owner_uid":"owner-1"}`),
	}).Error)
	require.NoError(t, db.Create(&octointegration.Scope{
		ID: "scope-1", TenantID: 1, AccountID: "acct-1", GroupID: "grp001", SubareaID: "",
		DisplayName: "Perf Group", NameSource: "octo", SyncStatus: "verified",
		VerifiedAt: &now, MemberQuestionsEnabled: true,
	}).Error)
	require.NoError(t, db.Create(&octointegration.Binding{
		TenantID: 1, ScopeID: "scope-1", KnowledgeBaseID: "kb-1",
	}).Error)

	f := &perfRatchetFixture{
		db:             db,
		memberAdmitted: true,
		batchMode:      "array",
		channel: &im.IMChannel{
			ID: "ch-1", TenantID: 1, AgentID: "agent-1", Platform: "octo",
			Enabled: true, Mode: "websocket", SessionMode: "user",
			Credentials: im.Credentials(credsRaw),
		},
	}

	f.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/v1/bot/groups/grp001/members":
			f.memberCalls.Add(1)
			f.mu.Lock()
			admitted := f.memberAdmitted
			f.mu.Unlock()
			if admitted {
				_, _ = w.Write([]byte(`[{"uid":"u-alice","name":"Alice","robot":0,"role":0}]`))
			} else {
				_, _ = w.Write([]byte(`[{"uid":"u-other","name":"Other","robot":0,"role":0}]`))
			}
		case r.Method == http.MethodPost && r.URL.Path == "/v1/bot/sendMessage":
			n := int(f.sendCalls.Add(1))
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			f.mu.Lock()
			f.lastPayloads = append(f.lastPayloads, body)
			onSend := f.onSend
			f.mu.Unlock()
			if onSend != nil {
				onSend(n)
			}
			_, _ = w.Write([]byte(`{"message_id":"9000` + string(rune('0'+n%10)) + `"}`))
		case r.Method == http.MethodPost && r.URL.Path == "/v1/bot/users/batch":
			f.batchUserCalls.Add(1)
			f.mu.Lock()
			mode := f.batchMode
			f.mu.Unlock()
			if mode == "404" {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			var req struct {
				UIDs []string `json:"uids"`
			}
			_ = json.NewDecoder(r.Body).Decode(&req)
			users := make([]map[string]string, 0, len(req.UIDs))
			for _, u := range req.UIDs {
				users = append(users, map[string]string{"uid": u, "name": "Name-" + u})
			}
			if mode == "object" {
				_ = json.NewEncoder(w).Encode(map[string]any{"users": users})
				return
			}
			_ = json.NewEncoder(w).Encode(users)
		case r.Method == http.MethodGet && r.URL.Path == "/v1/bot/user/info":
			f.singleUserCalls.Add(1)
			uid := r.URL.Query().Get("uid")
			_ = json.NewEncoder(w).Encode(map[string]string{"uid": uid, "name": "Single-" + uid})
		case r.Method == http.MethodGet && r.URL.Path == "/v1/bot/upload/presigned":
			f.presignCalls.Add(1)
			w.WriteHeader(http.StatusForbidden)
		case r.Method == http.MethodGet && r.URL.Path == "/v1/bot/card/profile":
			f.cardProfileCall.Add(1)
			_, _ = w.Write([]byte(supportedProgressProfile))
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/md"):
			f.mdCalls.Add(1)
			_, _ = w.Write([]byte(`{"content":"group instructions","version":1}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(f.server.Close)

	a, err := NewAdapter("bf_perf_ratchet_token", "bot-1")
	require.NoError(t, err)
	a.api.base = f.server.URL
	a.db, a.channelID, a.tenantID = db, "ch-1", 1
	a.policy = runtimePolicy(db, a, "ch-1", 1, "acct-1", "enc:snapshot")
	zeroDelay := time.Duration(0)
	a.segmentDelayOverride = &zeroDelay
	f.adapter = a
	return f
}

func (f *perfRatchetFixture) groupMessage(id, text string) *im.IncomingMessage {
	return &im.IncomingMessage{
		Platform:    Platform,
		ChatType:    im.ChatTypeGroup,
		ChatID:      "grp001",
		UserID:      "u-alice",
		UserName:    "Alice",
		MessageID:   "octo:bot-1:" + id,
		MessageType: im.MessageTypeText,
		Content:     text,
		Extra: map[string]string{
			"octo_message_id":       id,
			"octo_channel_id":       "grp001",
			"octo_channel_type":     "2",
			"octo_group_id":         "grp001",
			"octo_subarea_id":       "",
			"octo_addressed":        "true",
			"octo_original_payload": `{"type":1,"content":"` + text + `"}`,
		},
	}
}

// Ratchet (a): 1-segment group QA makes <= 3 HTTP /members calls
// (1 intake + 1 post-dequeue monotonic recheck + 1 terminal write-boundary check).
func TestPerfRatchetOneSegmentGroupQA(t *testing.T) {
	f := newPerfRatchetFixture(t, false)
	msg := f.groupMessage("10001", "什么是业问")

	var qaScope *im.ExecutionScope
	err := f.adapter.accept(t.Context(), msg, func(_ context.Context, m *im.IncomingMessage) error {
		// Simulate HandleMessage consuming the freshly admitted scope without
		// a redundant AuthorizeExecution call on the same goroutine.
		// Verify that fresh scope is carried and valid.
		require.EqualValues(t, 1, f.memberCalls.Load(), "intake must do exactly 1 /members call")

		// Simulate dequeue into QA worker: install turn-wide TurnAuthCache and
		// perform the live post-dequeue monotonic recheck (call #2).
		qaCtx := im.WithRelayAuthCache(t.Context(), f.adapter.NewTurnAuthCache(m))
		postDequeue, authErr := f.adapter.AuthorizeExecution(withForceFresh(qaCtx), f.channel, m)
		require.NoError(t, authErr)
		qaScope = postDequeue
		require.EqualValues(t, 2, f.memberCalls.Load(), "post-dequeue recheck must run live")

		// Bind completion evidence that re-verifies AuthorizeExecution (mirroring imSourceProof).
		qaCtx = event.WithCompletionEvidence(qaCtx)
		event.BindCompletionEvidence(qaCtx, event.AgentCompleteData{
			RequiresEvidence: true,
			RecheckEvidence: func(checkCtx context.Context) error {
				cur, e := f.adapter.AuthorizeExecution(checkCtx, f.channel, m)
				if e != nil || !cur.MonotonicallyCovers(qaScope) {
					return im.ErrScopeDenied
				}
				return nil
			},
		})

		// Simulate intermediate runQA CheckCompletionEvidence calls (hit turnAuthCache -> 0 HTTP).
		require.NoError(t, event.CheckCompletionEvidence(qaCtx))
		require.NoError(t, event.CheckCompletionEvidence(qaCtx))
		require.NoError(t, event.CheckCompletionEvidence(qaCtx))
		require.EqualValues(t, 2, f.memberCalls.Load(), "intermediate QA rechecks must reuse TurnAuthCache")

		// Terminal write boundary (single external write): executes live ONCE (call #3).
		writeCtx := withNewWriteBoundary(qaCtx)
		require.NoError(t, event.CheckCompletionEvidence(writeCtx))
		return f.adapter.SendReply(writeCtx, m, &im.ReplyMessage{Content: "业问是企业级知识助理。", IsFinal: true})
	})
	require.NoError(t, err)
	require.EqualValues(t, 1, f.sendCalls.Load())
	require.LessOrEqual(t, f.memberCalls.Load(), int32(3),
		"1-segment group QA must make <= 3 HTTP /members calls, got %d", f.memberCalls.Load())
	require.Equal(t, "delivered", inboxRow(t, f.adapter, msg.MessageID).State)
}

// Ratchet (b): 5-segment reply makes <= 6 HTTP /members calls.
func TestPerfRatchetFiveSegmentReply(t *testing.T) {
	f := newPerfRatchetFixture(t, false)
	msg := f.groupMessage("10002", "请详细列出全部五段内容")

	// Seed contacts so protectedContactTokens + contactEntities run on every segment.
	require.NoError(t, f.db.Create(&octobusiness.Contact{
		ID: "c1", TenantID: 1, KnowledgeBaseID: "kb-1", UID: "u-contact-1", Name: "张工",
	}).Error)

	// Build a 5-segment reply (5 paragraphs each ~1400 Chinese runes / ~4.2 KiB
	// UTF-8 so every paragraph occupies its own segment under the 1800-rune & 9KiB caps).
	para := strings.Repeat("这是用于分段性能防回退验证的中文知识条目说明。", 62)
	longAnswer := strings.Join([]string{para, para, para, para, para}, "\n\n")

	err := f.adapter.accept(t.Context(), msg, func(_ context.Context, m *im.IncomingMessage) error {
		// Reset counter to measure the 5-segment delivery itself (or count including intake).
		// Even including intake (1) + 5 segments (5) = 6 <= 6!
		qaCtx := im.WithRelayAuthCache(t.Context(), f.adapter.NewTurnAuthCache(m))
		qaCtx = event.WithCompletionEvidence(qaCtx)
		event.BindCompletionEvidence(qaCtx, event.AgentCompleteData{
			RequiresEvidence: true,
			RecheckEvidence: func(checkCtx context.Context) error {
				_, e := f.adapter.AuthorizeExecution(checkCtx, f.channel, m)
				return e
			},
		})
		return f.adapter.SendReply(qaCtx, m, &im.ReplyMessage{Content: longAnswer, IsFinal: true})
	})
	require.NoError(t, err)
	require.EqualValues(t, 5, f.sendCalls.Load(), "expected 5-segment delivery")
	require.LessOrEqual(t, f.memberCalls.Load(), int32(6),
		"5-segment reply must make <= 6 HTTP /members calls, got %d", f.memberCalls.Load())
	require.Equal(t, "delivered", inboxRow(t, f.adapter, msg.MessageID).State)
}

// Ratchet (c): Revoked scope or revoked AllowFileDelivery ALWAYS fails closed with 0 sends.
func TestPerfRatchetRevocationAlwaysFailsClosed(t *testing.T) {
	t.Run("revoked_scope_before_send_blocks_with_zero_sends", func(t *testing.T) {
		f := newPerfRatchetFixture(t, false)
		msg := f.groupMessage("10003", "撤权测试")
		err := f.adapter.accept(t.Context(), msg, func(_ context.Context, m *im.IncomingMessage) error {
			qaCtx := im.WithRelayAuthCache(t.Context(), f.adapter.NewTurnAuthCache(m))
			// Populate TurnAuthCache while still admitted.
			_, e := f.adapter.AuthorizeExecution(qaCtx, f.channel, m)
			require.NoError(t, e)
			// Revoke group membership before terminal delivery.
			f.mu.Lock()
			f.memberAdmitted = false
			f.mu.Unlock()
			return f.adapter.SendReply(qaCtx, m, &im.ReplyMessage{Content: "绝不可发出", IsFinal: true})
		})
		require.ErrorIs(t, err, im.ErrScopeDenied)
		require.Zero(t, f.sendCalls.Load())
		require.Equal(t, "failed", inboxRow(t, f.adapter, msg.MessageID).State)
	})

	t.Run("revoked_scope_mid_segment_stops_next_segment", func(t *testing.T) {
		f := newPerfRatchetFixture(t, false)
		msg := f.groupMessage("10004", "分段中途撤权")
		f.mu.Lock()
		f.onSend = func(n int) {
			if n == 1 {
				// Revoke immediately after segment 1 is sent.
				f.memberAdmitted = false
			}
		}
		f.mu.Unlock()
		para := strings.Repeat("这是用于分段中途撤权验证的内容。", 90)
		longAnswer := strings.Join([]string{para, para, para}, "\n\n")
		err := f.adapter.accept(t.Context(), msg, func(_ context.Context, m *im.IncomingMessage) error {
			qaCtx := im.WithRelayAuthCache(t.Context(), f.adapter.NewTurnAuthCache(m))
			return f.adapter.SendReply(qaCtx, m, &im.ReplyMessage{Content: longAnswer, IsFinal: true})
		})
		require.ErrorIs(t, err, im.ErrScopeDenied)
		require.EqualValues(t, 1, f.sendCalls.Load(), "segment 2 must NOT be sent after mid-delivery revocation")
	})

	t.Run("revoked_allow_file_delivery_blocks_with_zero_file_sends", func(t *testing.T) {
		f := newPerfRatchetFixture(t, true)
		msg := f.groupMessage("10005", "文件投递撤权")
		err := f.adapter.accept(t.Context(), msg, func(_ context.Context, m *im.IncomingMessage) error {
			qaCtx := im.WithRelayAuthCache(t.Context(), f.adapter.NewTurnAuthCache(m))
			scope, e := f.adapter.AuthorizeExecution(qaCtx, f.channel, m)
			require.NoError(t, e)
			require.True(t, scope.AllowFileDelivery)

			// Revoke allow_file_delivery on the channel before file delivery.
			require.NoError(t, f.db.Exec(
				`UPDATE im_channels SET credentials = '{"account_id":"acct-1","bot_uid":"bot-1","allow_file_delivery":false}' WHERE id = 'ch-1'`,
			).Error)

			return f.adapter.sendGeneratedFileCtx(qaCtx, m, "report.md", []byte("secret"), "text/markdown", func(checkCtx context.Context) error {
				live, authErr := f.adapter.AuthorizeExecution(checkCtx, nil, m)
				if authErr != nil || !live.AllowFileDelivery {
					return im.ErrScopeDenied
				}
				return nil
			})
		})
		require.Error(t, err)
		require.Zero(t, f.presignCalls.Load(), "revoked AllowFileDelivery must fail before presign")
		require.Zero(t, f.sendCalls.Load(), "revoked AllowFileDelivery must perform 0 sends")
	})

	t.Run("completion_evidence_denial_is_permanent_and_lock_free", func(t *testing.T) {
		blocked := make(chan struct{})
		release := make(chan struct{})
		var allow atomic.Bool
		allow.Store(true)

		ctx := event.WithCompletionEvidence(t.Context())
		event.BindCompletionEvidence(ctx, event.AgentCompleteData{
			RequiresEvidence: true,
			RecheckEvidence: func(context.Context) error {
				select {
				case <-blocked:
				default:
					close(blocked)
				}
				<-release
				if !allow.Load() {
					return errors.New("revoked")
				}
				return nil
			},
		})

		done := make(chan error, 1)
		go func() {
			done <- event.CheckCompletionEvidence(ctx)
		}()
		<-blocked
		// Concurrent HasCompletionEvidence must NOT block behind state.mu while check() is in flight!
		probeDone := make(chan bool, 1)
		go func() {
			probeDone <- event.HasCompletionEvidence(ctx)
		}()
		select {
		case has := <-probeDone:
			require.True(t, has)
		case <-time.After(500 * time.Millisecond):
			t.Fatal("HasCompletionEvidence deadlocked waiting on state.mu during slow check()")
		}

		allow.Store(false)
		close(release)
		require.ErrorIs(t, <-done, event.ErrCompletionEvidence)

		// Even after re-enabling allow and opening a brand-new write boundary,
		// state.denied MUST remain permanently denied.
		allow.Store(true)
		newBoundary := event.WithCompletionWriteBoundary(ctx)
		require.ErrorIs(t, event.CheckCompletionEvidence(newBoundary), event.ErrCompletionEvidence)
	})

	t.Run("stateless_multi_segment_opens_fresh_write_boundary_per_segment", func(t *testing.T) {
		f := newPerfRatchetFixture(t, false)
		f.adapter.db = nil // force sendStatelessSegments path
		msg := f.groupMessage("10008", "无状态分段撤权")

		var revoked atomic.Bool
		f.mu.Lock()
		f.onSend = func(n int) {
			if n == 1 {
				revoked.Store(true)
			}
		}
		f.mu.Unlock()

		ctx := event.WithCompletionEvidence(t.Context())
		event.BindCompletionEvidence(ctx, event.AgentCompleteData{
			RequiresEvidence: true,
			RecheckEvidence: func(context.Context) error {
				if revoked.Load() {
					return errors.New("revoked after segment 1")
				}
				return nil
			},
		})
		para := strings.Repeat("这是用于无状态分段新鲜写边界验证的内容。", 80)
		longAnswer := strings.Join([]string{para, para, para}, "\n\n")
		err := f.adapter.SendReply(ctx, msg, &im.ReplyMessage{Content: longAnswer, IsFinal: true})
		require.ErrorIs(t, err, im.ErrScopeDenied)
		require.EqualValues(t, 1, f.sendCalls.Load(), "stateless segment 2 must recheck live and fail closed")
	})

	t.Run("relay_receipt_overflow_fallback_opens_fresh_write_boundary_before_seg0", func(t *testing.T) {
		f := newPerfRatchetFixture(t, true)
		msg := f.groupMessage("10009", "转询超长回退新鲜边界")
		// Seed processing inbox row without running accept so sendRelayReceipt claims it cleanly.
		scope, err := f.adapter.AuthorizeExecution(t.Context(), nil, msg)
		require.NoError(t, err)
		rawMsg, err := json.Marshal(msg)
		require.NoError(t, err)
		require.NoError(t, f.db.Create(&Inbox{
			ChannelID: f.adapter.channelID,
			MessageID: msg.MessageID,
			TenantID:  f.adapter.tenantID,
			Input:     string(rawMsg),
			Authority: encodeAuthority(scope),
			State:     "processing",
		}).Error)

		// Presign returns 403 -> overflow returns "failed" and falls through to inline chunks.
		// Revoke group membership as soon as presign fails so inline seg 0 MUST fail closed.
		prevHandler := f.server.Config.Handler
		f.server.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/v1/bot/upload/presigned" {
				f.mu.Lock()
				f.memberAdmitted = false
				f.mu.Unlock()
			}
			prevHandler.ServeHTTP(w, r)
		})

		para := strings.Repeat("这是用于转询超长附件回退分段验证的中文内容。", 62)
		overflowAnswer := strings.Join([]string{para, para, para, para, para, para}, "\n\n") // 6 segments > 5
		ctx := im.WithRelayAuthCache(t.Context(), f.adapter.NewTurnAuthCache(msg))
		ctx, receipt := relayReceiptContext(ctx)
		err = f.adapter.SendReply(ctx, msg, &im.ReplyMessage{Content: overflowAnswer, IsFinal: true})
		require.ErrorIs(t, err, im.ErrScopeDenied)
		require.Empty(t, *receipt)
		require.Zero(t, f.sendCalls.Load(), "inline seg 0 after overflow fallback must open fresh write boundary and fail closed")
	})
}

// Ratchet (d): Batch user resolution coalesces into 1 /v1/bot/users/batch call,
// caches for 5m, and falls back cleanly to /v1/bot/user/info when unsupported.
func TestPerfRatchetBatchUserResolutionAndFallback(t *testing.T) {
	t.Run("coalesces_into_single_batch_call_and_caches_for_5m", func(t *testing.T) {
		f := newPerfRatchetFixture(t, false)
		for _, c := range []octobusiness.Contact{
			{ID: "c1", TenantID: 1, KnowledgeBaseID: "kb-1", UID: "u1", Name: "张三"},
			{ID: "c2", TenantID: 1, KnowledgeBaseID: "kb-1", UID: "u2", Name: "李四"},
			{ID: "c3", TenantID: 1, KnowledgeBaseID: "kb-1", UID: "u3", Name: "王五"},
			{ID: "c4", TenantID: 1, KnowledgeBaseID: "kb-1", UID: "u4", Name: "赵六"},
		} {
			require.NoError(t, f.db.Create(&c).Error)
		}
		now := time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC)
		f.adapter.profileNow = func() time.Time { return now }

		msg := f.groupMessage("10006", "谁负责这个模块")
		scope := &im.ExecutionScope{ScopeID: "scope-1", AccountID: "acct-1", Revision: "r1", KnowledgeBaseIDs: []string{"kb-1"}}
		payload := map[string]any{"type": 1, "content": "请联系 @张三 @李四 @王五 @赵六 确认。"}
		preloaded := f.adapter.loadScopeContacts(t.Context(), scope)

		f.adapter.contactEntitiesWithPreloaded(t.Context(), msg, payload["content"].(string), payload, scope, preloaded, true)
		require.EqualValues(t, 1, f.batchUserCalls.Load(), "4 contacts must coalesce into 1 /v1/bot/users/batch call")
		require.Zero(t, f.singleUserCalls.Load(), "must not fall back to /v1/bot/user/info when batch succeeds")
		mention := payload["mention"].(map[string]any)
		entities := mention["entities"].([]wire.Entity)
		require.Len(t, entities, 4)

		// Second call within 5m hits profileCache -> 0 HTTP calls.
		now = now.Add(4 * time.Minute)
		payload2 := map[string]any{"type": 1, "content": "再次联系 @张三 和 @王五。"}
		f.adapter.contactEntitiesWithPreloaded(t.Context(), msg, payload2["content"].(string), payload2, scope, preloaded, true)
		require.EqualValues(t, 1, f.batchUserCalls.Load(), "within 5m TTL must hit profileCache")

		// After 5m TTL expires -> fetches batch again.
		now = now.Add(2 * time.Minute)
		payload3 := map[string]any{"type": 1, "content": "过期后联系 @张三 和 @李四。"}
		f.adapter.contactEntitiesWithPreloaded(t.Context(), msg, payload3["content"].(string), payload3, scope, preloaded, true)
		require.EqualValues(t, 2, f.batchUserCalls.Load(), "expired profileCache must refresh via batch")
	})

	t.Run("falls_back_cleanly_to_user_info_when_batch_returns_404", func(t *testing.T) {
		f := newPerfRatchetFixture(t, false)
		f.mu.Lock()
		f.batchMode = "404"
		f.mu.Unlock()
		resolved := f.adapter.resolveOctoUsers(t.Context(), []string{"u10", "u11"})
		require.EqualValues(t, 1, f.batchUserCalls.Load())
		require.EqualValues(t, 2, f.singleUserCalls.Load())
		require.Equal(t, "Single-u10", resolved["u10"])
		require.Equal(t, "Single-u11", resolved["u11"])

		// Subsequent lookup hits profileCache without extra HTTP calls.
		resolved2 := f.adapter.resolveOctoUsers(t.Context(), []string{"u10", "u11"})
		require.EqualValues(t, 1, f.batchUserCalls.Load())
		require.EqualValues(t, 2, f.singleUserCalls.Load())
		require.Equal(t, "Single-u10", resolved2["u10"])
	})
}

func TestPerfRatchetMetadataCachesAndAdmissionTicket(t *testing.T) {
	t.Run("card_profile_5m_cache_and_400_403_invalidation", func(t *testing.T) {
		f := newPerfRatchetFixture(t, false)
		now := time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC)
		f.adapter.cardProfile.now = func() time.Time { return now }

		var p1, p2 progressProfile
		require.NoError(t, f.adapter.fetchCardProfile(t.Context(), &p1))
		require.True(t, p1.supported())
		require.NoError(t, f.adapter.fetchCardProfile(t.Context(), &p2))
		require.EqualValues(t, 1, f.cardProfileCall.Load(), "second card/profile within 5m must hit cache")

		// HTTP 400/403 immediately invalidates cardProfileCache.
		f.adapter.invalidateCardProfileCacheOnStatus(&apiStatusError{Status: http.StatusForbidden})
		require.NoError(t, f.adapter.fetchCardProfile(t.Context(), &p2))
		require.EqualValues(t, 2, f.cardProfileCall.Load(), "403 must immediately invalidate card/profile cache")

		f.adapter.invalidateCardProfileCacheOnStatus(&apiStatusError{Status: http.StatusBadRequest})
		require.NoError(t, f.adapter.fetchCardProfile(t.Context(), &p2))
		require.EqualValues(t, 3, f.cardProfileCall.Load(), "400 must immediately invalidate card/profile cache")

		// After 5m TTL expires, cache refreshes.
		now = now.Add(5 * time.Minute)
		require.NoError(t, f.adapter.fetchCardProfile(t.Context(), &p2))
		require.EqualValues(t, 4, f.cardProfileCall.Load())
	})

	t.Run("scope_md_60s_cache_and_invalidation", func(t *testing.T) {
		f := newPerfRatchetFixture(t, false)
		now := time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC)
		f.adapter.scopeDocs.now = func() time.Time { return now }

		scope, err := wire.ParseScope("grp001", 2)
		require.NoError(t, err)
		docs1, err := f.adapter.ContextDocuments(t.Context(), scope)
		require.NoError(t, err)
		require.Len(t, docs1, 1)
		docs2, err := f.adapter.ContextDocuments(t.Context(), scope)
		require.NoError(t, err)
		require.Len(t, docs2, 1)
		require.EqualValues(t, 1, f.mdCalls.Load(), "second /md within 60s must hit cache")

		f.adapter.InvalidateScopeDocumentCache("grp001", "")
		_, err = f.adapter.ContextDocuments(t.Context(), scope)
		require.NoError(t, err)
		require.EqualValues(t, 2, f.mdCalls.Load(), "invalidation must force fresh /md fetch")

		now = now.Add(30 * time.Second)
		_, err = f.adapter.ContextDocuments(t.Context(), scope)
		require.NoError(t, err)
		require.EqualValues(t, 2, f.mdCalls.Load(), "/md must stay cached at 30s within 60s TTL")

		now = now.Add(30 * time.Second)
		_, err = f.adapter.ContextDocuments(t.Context(), scope)
		require.NoError(t, err)
		require.EqualValues(t, 3, f.mdCalls.Load(), "60s TTL expiry must refresh /md")
	})

	t.Run("admission_ticket_strictly_progress_tick_only_and_5s_ttl", func(t *testing.T) {
		msg := &im.IncomingMessage{MessageID: "m1", UserID: "u1"}
		now := time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC)
		ticket := newProgressTickTicket(now, msg, "ch-1", false)
		require.Equal(t, admissionTicketProgressTickOnly, ticket.purpose)
		require.True(t, ticket.validForProgressTick(now.Add(4*time.Second), msg, "ch-1"))
		require.False(t, ticket.validForProgressTick(now.Add(5*time.Second), msg, "ch-1"), "ticket must expire at 5s")
		require.False(t, ticket.validForProgressTick(now, &im.IncomingMessage{MessageID: "m2", UserID: "u1"}, "ch-1"))
		require.False(t, ticket.validForProgressTick(now, msg, "ch-2"))

		// Mutating purpose rejects immediately.
		bad := *ticket
		bad.purpose = "admission"
		require.False(t, bad.validForProgressTick(now, msg, "ch-1"))

		// Revoking ticket rejects permanently.
		ticket.revoke()
		require.False(t, ticket.validForProgressTick(now, msg, "ch-1"))
	})

	t.Run("has_enabled_relay_targets_cache_skips_probes_and_invalidates", func(t *testing.T) {
		f := newPerfRatchetFixture(t, false)
		require.False(t, f.adapter.HasEnabledRelayTargets(t.Context()))
		// Insert an enabled relay target and verify cache still serves false until invalidated,
		// then immediately reflects true once invalidated.
		require.NoError(t, f.db.Create(&octointegration.RelayTarget{
			TenantID: 1, ID: "rt-1", AccountID: "acct-1", GroupID: "grp002", BotUID: "expert_bot",
			Enabled: true, Revision: 1,
		}).Error)
		require.False(t, f.adapter.HasEnabledRelayTargets(t.Context()), "cached 0-target result avoids DB probe")
		octointegration.InvalidateEnabledRelayTargetsCache(f.db, 1)
		require.True(t, f.adapter.HasEnabledRelayTargets(t.Context()), "invalidation refreshes relay target presence")
	})
}
