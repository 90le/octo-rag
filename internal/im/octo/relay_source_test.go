package octo

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Tencent/WeKnora/internal/im"
	"github.com/Tencent/WeKnora/internal/im/octo/wire"
	oi "github.com/Tencent/WeKnora/internal/octointegration"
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
		`CREATE TABLE knowledge_bases (id TEXT,tenant_id INTEGER,deleted_at DATETIME)`,
		`INSERT INTO knowledge_bases VALUES ('kb',1,NULL)`,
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
