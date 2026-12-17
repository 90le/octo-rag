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
		require.ErrorIs(t, check("answer", "请访问 https://example.invalid"), oi.ErrRelayDenied)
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

func TestRelaySourceRejectsSensitiveOrActionableText(t *testing.T) {
	for _, text := range []string{"", "／clear", "Example 执行 SQL 查询", "Example 跑 数", "SELECT 1", "Example 导出报表", "Example 请转给 @other", "https://example.invalid", "example.invalid", "密码：演示值", "Example\u200b查询", "[RELAY_DONE]"} {
		require.False(t, relayDisclosureSafe(text, true), text)
	}
	require.True(t, relayDisclosureSafe("Example 的 SQL 语法是什么？", true))
}

func TestRelayAnswerBodyPreservesMarkdown(t *testing.T) {
	raw := "## 配置说明\n\n1. 指标\n2. example.invalid/path?q=value\n\n   - 下一步"
	safe := relayAnswerBody(raw)
	require.Equal(t, "## 配置说明\n\n1. 指标\n2. 〔已隐藏疑似地址〕\n\n   - 下一步", safe)
	require.True(t, relayDisclosureSafe(safe, false))
	require.Equal(t, "示例 〔长数字已隐藏〕\n- 〔长数字已隐藏〕", relayAnswerBody("示例 1234567890\n- １２３４５６７８"))
	require.False(t, relayDisclosureSafe(relayAnswerBody("密码：1234567890"), false))
	for _, unsafe := range []string{"https://example.invalid/path", "actor@example.invalid", "private\nkey example.invalid", "密码：example.invalid", "验证码 example.invalid"} {
		require.False(t, relayDisclosureSafe(relayAnswerBody(unsafe), false))
	}
}

func TestRelayAnswerReferenceDoesNotDiscardBody(t *testing.T) {
	const address = "https://example.invalid/docs/topic?id=42"
	for _, label := range []string{"来源：", "参考来源: ", "Source: "} {
		body := "## Features\n\n- First\n- Second\n" + label
		got := relayAnswerBody(body + address + "（说明）")
		require.Equal(t, body+"〔来源地址已隐藏〕（说明）", got)
		require.True(t, relayDisclosureSafe(got, false))
	}
	for _, unsafe := range []string{"来源：" + address, "\n来源：" + address + "\n", "来源：" + address + "\n来源：" + address, "请访问 " + address, "禁止外传\n来源：" + address, "说明\n来源：" + address + "禁止外传", "联系 @someone\n来源：" + address, "密码：不公开\n来源：" + address} {
		require.False(t, relayDisclosureSafe(relayAnswerBody(unsafe), false))
	}
}

func TestRelaySourceRequiresLeadProofForNativeExcerpt(t *testing.T) {
	original := "甲如何配置？乙如何使用？"
	a := oi.RelayTarget{ID: "a", Revision: 1}
	b := oi.RelayTarget{ID: "b", Revision: 1}
	assigned := []im.ProductAssignment{{Target: a, Question: "甲如何配置？"}, {Target: b, Question: "乙如何使用？"}}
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

func TestRelayContactInsideAnswer(t *testing.T) {
	const mail = "support-team@example.invalid"
	const body = "## 指标\n\n- 地域维度\n**反馈**：可在产品内申请，或邮件 "
	got := relayAnswerBody(body + mail + "。")
	require.Equal(t, body+"〔联系地址已隐藏〕。", got)
	require.True(t, relayDisclosureSafe(got, false))
	require.NotContains(t, got, mail)
	for _, unsafe := range []string{"邮件 " + mail, "邮箱：" + mail + "\n", "邮箱：" + mail + "\n邮箱：" + mail, "指标\n联系 @other", "指标\n邮箱：" + mail + "/suffix", "禁止外传\n邮件 " + mail, "密码：test\n邮件 " + mail, "来源：https://example.invalid\n邮件 " + mail} {
		require.False(t, relayDisclosureSafe(relayAnswerBody(unsafe), false))
	}
}
