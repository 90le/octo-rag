package octo

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Tencent/WeKnora/internal/event"
	"github.com/Tencent/WeKnora/internal/im"
	"github.com/Tencent/WeKnora/internal/im/octo/wire"
	oi "github.com/Tencent/WeKnora/internal/octointegration"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

func newRelaySourceFixture(t *testing.T, role int) (*relaySource, *atomic.Value) {
	t.Helper()
	db, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "source.db")), &gorm.Config{})
	require.NoError(t, err)
	raw, err := db.DB()
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, raw.Close()) })
	require.NoError(t, db.AutoMigrate(&Inbox{}, &oi.Scope{}, &oi.Binding{}, &oi.Connection{}, &oi.KnowledgeManagementGrant{}))
	for _, statement := range []string{
		`CREATE TABLE im_channels (id TEXT,tenant_id INTEGER,agent_id TEXT,platform TEXT,enabled BOOLEAN,credentials TEXT,deleted_at DATETIME)`,
		`INSERT INTO im_channels VALUES ('channel',1,'agent','octo',1,'{"account_id":"account","bot_uid":"help_bot","allowed_bot_uids":["human"]}',NULL)`,
		`CREATE TABLE knowledge_bases (id TEXT,tenant_id INTEGER,deleted_at DATETIME, im_visibility TEXT NOT NULL DEFAULT 'restricted', is_temporary BOOLEAN NOT NULL DEFAULT FALSE)`,
		`INSERT INTO knowledge_bases(id,tenant_id,deleted_at) VALUES ('kb',1,NULL)`,
	} {
		require.NoError(t, db.Exec(statement).Error)
	}
	now := time.Now()
	require.NoError(t, db.Create(&oi.Connection{TenantID: 1, AccountID: "account", Token: "snapshot"}).Error)
	require.NoError(t, db.Create(&oi.Scope{TenantID: 1, ID: "area", AccountID: "account", GroupID: "group", SubareaID: "123", NameSource: "octo", SyncStatus: "verified", VerifiedAt: &now, MemberQuestionsEnabled: true}).Error)
	require.NoError(t, db.Create(&oi.Binding{TenantID: 1, ScopeID: "area", KnowledgeBaseID: "kb"}).Error)
	roster := &atomic.Value{}
	roster.Store(fmt.Sprintf(`[{"uid":"human","role":%d,"robot":0}]`, role))
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			t.Error("unexpected write")
			w.WriteHeader(405)
			return
		}
		switch r.URL.Path {
		case "/v1/bot/groups/group/members":
			_, _ = fmt.Fprint(w, roster.Load())
		case "/v1/bot/groups/group/threads/123/members":
			_, _ = fmt.Fprint(w, `[{"uid":"human"}]`)
		default:
			t.Error("unexpected path")
			w.WriteHeader(404)
		}
	}))
	t.Cleanup(server.Close)
	a := &Adapter{db: db, tenantID: 1, uid: "help_bot", channelID: "channel", api: &apiClient{base: server.URL, http: server.Client()}}
	a.policy = runtimePolicy(db, a, "channel", 1, "account", "snapshot")
	ch := &im.IMChannel{ID: "channel", TenantID: 1, AgentID: "agent", Platform: "octo", Enabled: true}
	msg, err := a.Normalize(&wire.Message{
		ID: "101", Sender: "human", Channel: "group____123", ChannelType: 5,
		Payload: []byte(`{"type":1,"content":"@Help Example 如何配置？","mention":{"uids":["help_bot"],"entities":[{"uid":"help_bot","offset":0,"length":5}]},"reply":{"message_id":"100","from_uid":"help_bot","payload":{"type":1,"content":"quoted private text"}}}`),
	})
	require.NoError(t, err)
	require.NotNil(t, msg)
	scope, err := a.AuthorizeExecution(t.Context(), ch, msg)
	require.NoError(t, err)
	data, err := json.Marshal(msg)
	require.NoError(t, err)
	require.NoError(t, db.Create(&Inbox{TenantID: 1, ChannelID: ch.ID, MessageID: msg.MessageID, State: "processing", Input: string(data), Authority: encodeAuthority(scope)}).Error)
	return &relaySource{source: a, channel: ch, msg: msg, scope: scope, original: msg.MessageID, origin: oi.RelayOrigin{ChannelID: ch.ID, ScopeID: "area", UserID: "human", SessionID: "session", Generation: 1}}, roster
}

func TestRelaySourceTrustedReceipt(t *testing.T) {
	for value, role := range []string{"member", "owner", "admin"} {
		s, _ := newRelaySourceFixture(t, value)
		ctx := t.Context()
		s.msg.Content = "untrusted replacement"
		s.msg.Extra[im.OctoQuestionTextKey] = "untrusted replacement"
		in, err := s.load(ctx)
		require.NoError(t, err)
		require.Equal(t, "Example 如何配置？", in.Question)
		require.Equal(t, "agent", in.AgentID)
		got, err := s.role(ctx)
		require.NoError(t, err)
		require.Equal(t, role, got)
		target := oi.RelayTarget{TenantID: 1, GroupID: "other", Enabled: true}
		check := func(direction, text string) error {
			return s.CheckRelayText(ctx, target, s.origin, s.original, direction, text)
		}
		require.NoError(t, check("question", "Example 如何配置?"))
		require.NoError(t, check("answer", "【产品助手 · Example】打开设置即可"))
		require.ErrorIs(t, check("question", "quoted private text"), oi.ErrRelayDenied)
		require.NoError(t, check("answer", "请访问 https://example.invalid"))
		for _, malformed := range []string{"", "  ", "a\x00b", "\xff"} {
			require.ErrorIs(t, check("answer", malformed), oi.ErrRelayDenied)
		}
		require.ErrorIs(t, check("file", "text"), oi.ErrRelayDenied)
		target.GroupID = "group"
		require.ErrorIs(t, check("question", "Example 如何配置?"), oi.ErrRelayDenied)
	}
}

func TestRelaySourceReauthorization(t *testing.T) {
	s, roster := newRelaySourceFixture(t, 0)
	ctx := t.Context()
	for _, members := range []string{`[]`, `[{"uid":"human","role":0,"robot":1}]`, `[{"uid":"human","role":0}]`, `[{"uid":"human","robot":0,"role":9}]`, `[{"uid":"human","robot":0,"role":0},{"uid":"human","robot":0,"role":0}]`} {
		roster.Store(members)
		_, err := s.load(ctx)
		require.ErrorIs(t, err, oi.ErrRelayDenied)
	}
	roster.Store(`[{"uid":"human","role":0,"robot":0}]`)
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	_, err := s.load(cancelled)
	require.ErrorIs(t, err, oi.ErrRelayDenied)
	_, err = s.load(ctx)
	require.NoError(t, err)
	for _, statement := range []string{
		`UPDATE im_channels SET agent_id='replacement'`,
		`UPDATE im_channels SET tenant_id=2`,
		`UPDATE octo_message_inbox SET state='delivered'`,
		`UPDATE octo_scope_bindings SET knowledge_base_id='new'`,
		`UPDATE octo_message_inbox SET authority='{}'`,
		`UPDATE octo_message_inbox SET input=json_set(input,'$.FileKey','private')`,
		`UPDATE octo_message_inbox SET input=json_set(input,'$.Extra.octo_question_text','/clear')`,
		`UPDATE octo_message_inbox SET input=json_set(input,'$.Extra.octo_group_id','other')`,
	} {
		db := s.source.db
		tx := db.Begin()
		require.NoError(t, tx.Error)
		s.source.db = tx
		s.source.policy = runtimePolicy(tx, s.source, "channel", 1, "account", "snapshot")
		require.NoError(t, tx.Exec(statement).Error)
		_, err = s.load(ctx)
		require.NoError(t, tx.Rollback().Error)
		s.source.db = db
		require.ErrorIs(t, err, oi.ErrRelayDenied, statement)
	}
}

func TestRelaySourceProtectsIdentityWithoutBlockingTaskTerms(t *testing.T) {
	for _, text := range []string{"", "／clear", "密码：演示值", "Example\u200b查询", "[RELAY_DONE]", "sk-1234567890abcdef123456", "Bearer tok_abc123", "api_key=secret123"} {
		require.False(t, relayDisclosureSafe(text, true), text)
	}
	for _, text := range []string{"Example 的 SQL 语法是什么？", "Example 执行 SQL 查询", "Example 跑 数", "SELECT 1", "Example 导出报表", "请核实公开用途，整理成 use751.txt 发给我。", "Example 请转给 @other", "https://example.invalid", "example.invalid"} {
		require.True(t, relayDisclosureSafe(text, true), text)
	}
}

func TestRelaySourceRequiresLeadProofForNativeExcerpt(t *testing.T) {
	original := "甲如何配置？乙如何使用？"
	a := oi.RelayTarget{ID: "a", Revision: 1}
	b := oi.RelayTarget{ID: "b", Revision: 1}
	assigned := []im.ProductAssignment{{Target: toIMRelayTarget(a), Question: "甲如何配置？"}, {Target: toIMRelayTarget(b), Question: "乙如何使用？"}}
	v, ok := assignedRelayQuestion(original, "甲如何配置?", a, assigned)
	require.True(t, ok)
	require.Equal(t, assigned[0].Question, v)
	for _, question := range []string{"甲", "如何配置?", "乙如何使用?", "甲如何配置?乙如何使用?"} {
		_, ok := assignedRelayQuestion(original, question, a, assigned)
		require.False(t, ok)
	}
	_, ok = assignedRelayQuestion(original, "甲如何配置?", a, nil)
	require.False(t, ok)
}

func TestNativeRelayPreservesEvidenceVerbatim(t *testing.T) {
	target := oi.RelayTarget{GroupID: "group", BotUID: "expert_bot"}
	for _, body := range []string{
		"\r\n  ## 说明\r\n\r\n1. [链接](https://example.invalid/doc?id=42)  \n   - 下一步\n",
		"可对外的接入说明：<https://example.invalid/guide?q=read>",
		"https://example.invalid/file.pdf",
		"邮件 support-team@example.invalid；工单 1234567890；编号 １２３４５６７８",
		"| 字段 | 含义 |\n| --- | --- |\n| example.invalid/path | 版本 X² |",
		"\x60\x60\x60sql\nSELECT a.b.c FROM inventory\n\x60\x60\x60",
	} {
		m := RelayMessage{Type: 1, SenderID: target.BotUID, QuoteID: "500", Text: body}
		event := nativeRelayReply(target, testRelayChild, "500", m, false)
		require.Equal(t, "text", event.Kind)
		require.Equal(t, body, event.Text)
		require.True(t, oi.ValidRelayAnswerText(event.Text))
		m.Text = body + "\r\n" + relayDone + "\r\n"
		event = nativeRelayReply(target, testRelayChild, "500", m, false)
		require.True(t, event.Final)
		require.Equal(t, body, event.Text)
		m.QuoteID = "501"
		require.Empty(t, nativeRelayReply(target, testRelayChild, "500", m, false).Text)
	}
}

// Keep the real runtimePolicy and CheckDMFriendForRevalidation. Only the
// network transport is replaced, and the source has no DM scope row.
func newDMRelayFlow(t *testing.T) (*relayFlow, *atomic.Bool) {
	t.Helper()
	f := newRelayFlow(t)
	f.direct = true
	db := f.a.db
	credentials := im.Credentials(`{"account_id":"origin","bot_uid":"source_bot","dm_access_mode":"creator_and_friends","dm_knowledge_base_ids":["kb"],"allow_file_delivery":true,"collaboration":{"mode":"auto","allow_dm_external_relay":true,"policy_version":1,"policy_explicit":["mode"]}}`)
	require.NoError(t, db.Exec("UPDATE im_channels SET credentials=?", credentials).Error)
	require.NoError(t, db.First(&f.channel).Error)
	require.NoError(t, db.Model(&types.CustomAgent{}).Where("id = ?", "agent").Update("config", types.CustomAgentConfig{AgentMode: types.AgentModeSmartReasoning}).Error)
	var friend atomic.Bool
	friend.Store(true)
	transport := f.a.api.http.Transport
	f.a.api.http.Transport = privateFriendRoundTrip(func(r *http.Request) (*http.Response, error) {
		status, body := http.StatusOK, ""
		switch r.URL.Path {
		case "/api/v1/bot/messages/sync":
			body = `{"start_message_seq":0,"end_message_seq":0,"messages":[]}`
			if !friend.Load() {
				status, body = http.StatusBadRequest, `{"error":{"code":"err.server.bot_api.not_friend"}}`
			}
		case "/v1/bot/user/info":
			body = `{"uid":"alice","name":"Alice"}`
		default:
			if strings.HasSuffix(r.URL.Path, "/members") && r.URL.Path != "/v1/bot/groups/"+testRelayGroup+"/members" {
				t.Errorf("queried source group for a DM: %s", r.URL.Path)
			}
			if strings.HasPrefix(r.URL.String(), f.a.api.base+"/") {
				return transport.RoundTrip(r)
			}
			return nil, oi.ErrRelayDenied
		}
		return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(body))}, nil
	})
	return f, &friend
}

func TestRelayDMDiscoveryDispatchAndRevocation(t *testing.T) {
	for _, reason := range []string{"allowed", "friend", "toggle", "claimed_friend", "claimed_toggle"} {
		t.Run(reason, func(t *testing.T) {
			f, friend := newDMRelayFlow(t)
			id := strings.TrimPrefix(f.activate(t, "Example", "expert_bot"), "/targets/")
			f.activate(t, "Sample", "second_bot")
			require.NoError(t, f.a.db.Create(&oi.ExpertPolicy{TenantID: 1, Kind: "agent", OwnerID: "agent", Mode: "selected", TargetIDs: `["` + id + `"]`, Strategy: "inherit", Revision: 1}).Error)
			in := f.question(t, "42", "alice", "Example 如何配置")
			require.Equal(t, "dm:alice", in.ScopeID)
			require.Equal(t, "false", in.Message.Extra["octo_addressed"])
			in.Model = nil
			res, err := f.a.DiscoverCapabilities(t.Context(), in.toDiscoverRequest())
			require.NoError(t, err)
			require.Len(t, res.Capabilities, 1)
			card := res.Capabilities[0]
			require.Equal(t, id, card.Target.ID)
			raw, err := json.Marshal(res)
			require.NoError(t, err)
			require.NotContains(t, string(raw), "Sample")
			require.NotContains(t, string(raw), "second_bot")
			in.Assignments = []im.ProductAssignment{{Target: card.Target, Question: "Example 如何配置"}}
			f.wantReply = "统一核实的答复"
			// Install the origin verifier supplied by leadEvidenceForTargets at
			// the real CheckPlatformWrite -> authorizeIMSources boundary.
			var claimedChecks atomic.Int32
			var verify func(context.Context) error
			in.Track = func(_ string, check func(context.Context) error) { verify = check }
			reply := in.Reply
			in.Reply = func(ctx context.Context, text string) error {
				if verify == nil {
					return im.ErrScopeDenied
				}
				ctx = event.WithCompletionEvidence(ctx)
				event.BindCompletionEvidence(ctx, event.AgentCompleteData{RecheckEvidence: func(check context.Context) error {
					var row Inbox
					if err := f.a.inboxQuery(check, in.Message.MessageID).Take(&row).Error; err != nil {
						return err
					}
					if row.State == "relay_unknown" {
						claimedChecks.Add(1)
						switch reason {
						case "claimed_friend":
							friend.Store(false)
						case "claimed_toggle":
							if err := f.a.db.Exec(`UPDATE im_channels SET credentials=json_remove(credentials,'$.collaboration.allow_dm_external_relay')`).Error; err != nil {
								return err
							}
						}
						if verify(t.Context()) == nil {
							t.Error("unrelated caller inherited the pending claim")
						}
					}
					return verify(check)
				}})
				return reply(ctx, text)
			}
			var reviewed atomic.Bool
			in.Review = func(_ context.Context, _ string) (string, error) {
				reviewed.Store(true)
				if reason == "friend" {
					friend.Store(false)
				}
				if reason == "toggle" {
					if err := f.a.db.Exec(`UPDATE im_channels SET credentials=json_set(credentials,'$.collaboration.allow_dm_external_relay',json('false'))`).Error; err != nil {
						return "", err
					}
				}
				return f.wantReply, nil
			}
			handled, err := f.run(t, in)
			require.True(t, reviewed.Load(), "handled=%t err=%v", handled, err)
			require.EqualValues(t, 1, f.asks.Load())
			if strings.HasPrefix(reason, "claimed_") {
				require.Positive(t, claimedChecks.Load())
				require.Error(t, err)
			}
			if reason == "allowed" {
				require.NoError(t, err)
				require.True(t, handled)
				require.EqualValues(t, 1, f.replies.Load())
				require.Positive(t, claimedChecks.Load())
				require.Equal(t, "delivered", inboxRow(t, f.a, in.Message.MessageID).State)
				again, _ := relayReceiptContext(t.Context())
				require.Error(t, reply(again, f.wantReply))
				require.EqualValues(t, 1, f.replies.Load())
			} else {
				require.Zero(t, f.replies.Load())
			}
		})
	}
}

func TestRelayDMWaitAndExternalOriginal(t *testing.T) {
	f, friend := newDMRelayFlow(t)
	_, ch, w := waitFixtureFor(t, f)
	ctx := t.Context()
	target := ch.selected[0]
	check := func(user string) error {
		return f.a.CheckExternalOriginal(ctx, "agent", "dm:alice", "", user, target.ID, target.Revision)
	}
	require.NoError(t, check("alice"))
	require.Error(t, check("bob"))
	f.changed.Store(true)
	require.Error(t, check("alice"))
	f.changed.Store(false)
	card := &progressCard{message: ch.msg, updates: make(chan struct{}, 1)}
	card.ReportProductWait(im.ProductWaitProgress{Phase: "choose", CollectBy: time.Now().Add(time.Minute), Total: 1})
	detail := card.frame("one", "reasoning", nil, false)["collapsedSummary"].(string)
	require.Contains(t, detail, "先答")
	require.NotContains(t, detail, "@我")
	cmd := waitMessage(t, f, "43", "alice", "继续")
	ok, err := f.a.ControlProductWait(ctx, cmd, w.Owner, ch.origin.SessionID, ch.channel)
	require.True(t, ok)
	require.NoError(t, err)
	restored, err := ch.openRelayWindow(ctx, time.Now().Add(time.Minute))
	require.NoError(t, err)
	require.Equal(t, "continue", restored.Choice)
	cmd = waitMessage(t, f, "44", "alice", "先答")
	friend.Store(false)
	require.Error(t, check("alice"))
	_, err = f.a.ControlProductWait(ctx, cmd, w.Owner, ch.origin.SessionID, ch.channel)
	require.ErrorIs(t, err, im.ErrScopeDenied)
	friend.Store(true)
	require.NoError(t, f.a.db.Exec(`UPDATE im_channels SET credentials=json_remove(credentials,'$.collaboration.allow_dm_external_relay')`).Error)
	require.Error(t, check("alice"))
	_, err = f.a.ControlProductWait(ctx, cmd, w.Owner, ch.origin.SessionID, ch.channel)
	require.ErrorIs(t, err, im.ErrScopeDenied)
}

func TestRelayDMUnknownReceiptCannotBeRetried(t *testing.T) {
	f, _ := newDMRelayFlow(t)
	in := f.question(t, "42", "alice", "Example 如何配置")
	transport := f.a.api.http.Transport
	var attempts atomic.Int32
	f.a.api.http.Transport = privateFriendRoundTrip(func(r *http.Request) (*http.Response, error) {
		if r.URL.Path == "/v1/bot/sendMessage" {
			attempts.Add(1)
			return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(`{}`))}, nil
		}
		return transport.RoundTrip(r)
	})
	ctx, receipt := relayReceiptContext(t.Context())
	require.ErrorIs(t, in.Reply(ctx, "未确认的答复"), ErrRelayWriteUnknown)
	require.Empty(t, *receipt)
	require.ErrorIs(t, in.Reply(ctx, "重复发送"), im.ErrScopeDenied)
	require.EqualValues(t, 1, attempts.Load())
	require.Equal(t, "failed", inboxRow(t, f.a, in.Message.MessageID).State)
}

func TestRelayDMWaitTerminalControls(t *testing.T) {
	for text, choice := range map[string]string{"先答": "answer", "停止": "stop"} {
		t.Run(choice, func(t *testing.T) {
			f, _ := newDMRelayFlow(t)
			_, ch, w := waitFixtureFor(t, f)
			ctx := t.Context()
			// The original progress card owns the stop acknowledgement.
			row := inboxRow(t, f.a, ch.original)
			var source im.IncomingMessage
			require.NoError(t, json.Unmarshal([]byte(row.Input), &source))
			source.Extra["octo_progress_message_id"] = "98"
			body, err := json.Marshal(source)
			require.NoError(t, err)
			require.NoError(t, f.a.inboxQuery(ctx, ch.original).UpdateColumn("input", string(body)).Error)
			msg := waitMessage(t, f, "43", "alice", text)
			ok, err := f.a.ControlProductWait(ctx, msg, w.Owner, ch.origin.SessionID, ch.channel)
			require.NoError(t, err)
			require.True(t, ok)
			require.NoError(t, json.Unmarshal([]byte(inboxRow(t, f.a, ch.original).Input), &source))
			window, ok := readRelayWindow(source.Extra[relayWindowKey])
			require.True(t, ok)
			require.Equal(t, choice, window.Choice)
		})
	}
}

func TestRelayDMUnmentionedAttachmentCaption(t *testing.T) {
	f, _ := newDMRelayFlow(t)
	for j, caption := range []string{
		"Example 如何配置", "", "spec.pdf", "https://cdn.invalid/spec.pdf", "https://other.invalid/a https://other.invalid/b",
		"引用的正文", "[图片]", "我上传了文件「spec.pdf」。请确认已收到，并告知我接下来可以如何协助。",
	} {
		payload, err := json.Marshal(map[string]any{
			"type": 8, "name": "spec.pdf", "url": "https://cdn.invalid/spec.pdf", "content": caption,
			"reply": map[string]any{"message_id": "1", "from_uid": "alice", "payload": map[string]any{"type": 1, "content": "引用的正文"}},
		})
		require.NoError(t, err)
		msg, err := f.a.Normalize(&wire.Message{ID: fmt.Sprint(j + 10), Sender: "alice", Channel: "alice", ChannelType: 1, Payload: payload})
		require.NoError(t, err)
		require.Equal(t, "false", msg.Extra["octo_addressed"])
		scope, err := f.a.AuthorizeExecution(t.Context(), &f.channel, msg)
		require.NoError(t, err)
		raw, err := json.Marshal(msg)
		require.NoError(t, err)
		require.NoError(t, f.a.db.Create(&Inbox{
			TenantID: 1, ChannelID: "channel", MessageID: msg.MessageID, State: "processing", Authority: encodeAuthority(scope), Input: string(raw),
		}).Error)
		msg.Content = "mutated QA prompt"
		src := relaySource{
			source: f.a, channel: &f.channel, msg: msg, scope: scope, original: msg.MessageID,
			origin: oi.RelayOrigin{ChannelID: "channel", ScopeID: "dm:alice", SessionID: "session", UserID: "alice"},
		}
		q, role, err := src.inspectLive(t.Context())
		if j == 0 {
			require.NoError(t, err)
			require.Equal(t, caption, q)
			require.Equal(t, relayRoleDM, role)
		} else {
			require.ErrorIs(t, err, oi.ErrRelayDenied, caption)
			require.Empty(t, q)
		}
	}
}
