package octo

import (
	"context"
	"net/http"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	oi "github.com/Tencent/WeKnora/internal/octointegration"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

// Synthetic grants and a simulated terminal event deliberately live only in
// tests. The real channel must establish both independently before delivery.
type relayLoopback struct {
	native    *Adapter
	target    oi.RelayTarget
	source    oi.RelayOrigin
	receipt   RelayReceipt
	delivered []string
	finalID   string
}

func (f *relayLoopback) CheckRelay(ctx context.Context, t oi.RelayTarget, o *oi.RelayOrigin, child string) error {
	if t.ID != f.target.ID || (o != nil && (*o != f.source || child != testRelayChild)) {
		return oi.ErrRelayDenied
	}
	_, err := f.native.PreflightRelay(ctx, f.native.uid, t.GroupID, t.BotUID)
	return err
}

func (f *relayLoopback) CheckRelayOrigin(ctx context.Context, t oi.RelayTarget, o oi.RelayOrigin) error {
	if o != f.source {
		return oi.ErrRelayDenied
	}
	return f.CheckRelay(ctx, t, nil, "")
}

func (f *relayLoopback) AllowedRelayTargets(context.Context, uint64, oi.RelayOrigin, string) (string, []string, error) {
	return "member", []string{f.target.ID}, nil
}

func (f *relayLoopback) LoadRelayInput(_ context.Context, _ uint64, o oi.RelayOrigin, id string) (oi.RelayRouteInput, error) {
	return oi.RelayRouteInput{Origin: o, AgentID: "agent", Question: "Example 如何配置", LocalOnly: id == "local"}, nil
}

func (f *relayLoopback) CheckRelayText(context.Context, oi.RelayTarget, oi.RelayOrigin, string, string, string) error {
	return nil
}

func (f *relayLoopback) ResolveRelayThread(ctx context.Context, t oi.RelayTarget, key, current string) (oi.RelayThreadStatus, error) {
	if current != "" {
		return oi.RelayThreadStatus{}, oi.ErrRelayDenied
	}
	info, err := f.native.CreateRelayThread(ctx, t.GroupID, key)
	return oi.RelayThreadStatus{GroupID: info.GroupID, SubareaID: info.SubareaID, Writable: info.Writable}, err
}

func (f *relayLoopback) AskRelayProduct(ctx context.Context, t oi.RelayTarget, child, _, text string) (string, error) {
	receipt, err := f.native.SendRelayQuestion(ctx, t.GroupID, child, t.BotUID, text)
	f.receipt = receipt
	return receipt.ID, err
}

func (f *relayLoopback) ReviewRelayAnswer(_ context.Context, evidence []oi.RelaySummarySource) (string, error) {
	if len(evidence) != 1 || evidence[0].Text != "参考设置说明" {
		return "", oi.ErrRelayDenied
	}
	return "请查看配置指南。", nil
}

func (f *relayLoopback) ReplyRelayOrigin(_ context.Context, _ uint64, o oi.RelayOrigin, id, _, text string) (string, error) {
	if o != f.source || id != "original" {
		return "", oi.ErrRelayDenied
	}
	f.delivered = append(f.delivered, text)
	return "received", nil
}

func (f *relayLoopback) SyncReplies(ctx context.Context, t oi.RelayTarget, child, q string, after uint32) (oi.RelayReplyPage, error) {
	if q != f.receipt.ID {
		return oi.RelayReplyPage{}, oi.ErrRelayDenied
	}
	input, err := f.native.ReadRelayPage(ctx, t.GroupID, child, max(after, f.receipt.Seq))
	page := oi.RelayReplyPage{Complete: err == nil}
	for _, m := range input {
		page.Messages = append(page.Messages, oi.RelayReply{GroupID: t.GroupID, SubareaID: child, Seq: m.Seq, ID: m.ID, SenderID: m.SenderID, QuoteID: m.QuoteID, Text: m.Text, Kind: "text", Final: m.ID == f.finalID})
	}
	return page, err
}

func (f *relayLoopback) ReplayReplies(ctx context.Context, t oi.RelayTarget, child, q string, through uint32) (oi.RelayReplyPage, error) {
	page, err := f.SyncReplies(ctx, t, child, q, 0)
	if len(page.Messages) == 0 || page.Messages[len(page.Messages)-1].Seq != through {
		return oi.RelayReplyPage{}, oi.ErrRelayDenied
	}
	return page, err
}

func TestRelayConfiguredLoopback(t *testing.T) {
	var creates, sends atomic.Int32
	const groupPath = "/v1/bot/groups/" + testRelayGroup
	a := newRelayTransportTest(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case groupPath:
			writeRelayFixture(t, w, `{"group_no":"%s","status":1}`, testRelayGroup)
		case groupPath + "/members":
			writeRelayFixture(t, w, "%s", `[{"uid":"source_bot","role":2,"robot":1,"owner_uid":"one"},{"uid":"other_bot","role":0,"robot":1,"owner_uid":"two"}]`)
		case groupPath + "/threads":
			creates.Add(1)
			writeRelayFixture(t, w, `{"group_no":"%s","short_id":"%s","channel_type":5,"channel_id":"%s","creator_uid":"source_bot","status":1}`, testRelayGroup, testRelayChild, testRelayChannel)
		case "/v1/bot/sendMessage":
			sends.Add(1)
			writeRelayFixture(t, w, "%s", `{"message_id":"81","message_seq":1}`)
		case "/v1/bot/messages/sync":
			writeRelayFixture(t, w, `{"messages":[
 {"channel_id":"%[1]s","channel_type":5,"message_id":"82","message_seq":2,"from_uid":"other_bot","payload":{"type":1,"content":"旧答案","reply":{"message_id":"80"}}},
 {"channel_id":"%[1]s","channel_type":5,"message_id":"83","message_seq":3,"from_uid":"other_bot","payload":{"type":1,"content":"请稍候","reply":{"message_id":"81"}}},
 {"channel_id":"%[1]s","channel_type":5,"message_id":"84","message_seq":4,"from_uid":"other_bot","payload":{"type":1,"content":"参考设置说明","reply":{"message_id":"81"}}}]}`, testRelayChannel)
		default:
			t.Error("unexpected endpoint")
			w.WriteHeader(404)
		}
	})
	db, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "relay.db")), &gorm.Config{})
	require.NoError(t, err)
	raw, err := db.DB()
	require.NoError(t, err)
	defer func() { require.NoError(t, raw.Close()) }()
	require.NoError(t, db.AutoMigrate(&oi.Connection{}, &oi.Scope{}, &types.AuditLog{}))
	for _, name := range []string{"000084_octo_relay", "000085_octo_relay_rule"} {
		sql, err := os.ReadFile("../../../migrations/sqlite/" + name + ".up.sql")
		require.NoError(t, err)
		require.NoError(t, db.Exec(string(sql)).Error)
	}
	for _, statement := range []string{
		"ALTER TABLE octo_relay_turns ADD COLUMN wait_seconds BIGINT NOT NULL DEFAULT 0 CHECK (wait_seconds >= 0)",
		"ALTER TABLE octo_relay_turns ADD COLUMN confirmed_at BIGINT NOT NULL DEFAULT 0 CHECK (confirmed_at >= 0)",
	} {
		require.NoError(t, db.Exec(statement).Error)
	}
	now := time.Now()
	require.NoError(t, db.Create(&oi.Connection{TenantID: 1, AccountID: "test", Token: "unused", VerifiedIdentity: types.JSON(`{"bot_uid":"source_bot"}`), UpdatedAt: now}).Error)
	require.NoError(t, db.Create(&oi.Scope{TenantID: 1, ID: "scope", GroupID: "source", AccountID: "test", NameSource: "octo", SyncStatus: "verified", VerifiedAt: &now, MemberQuestionsEnabled: true}).Error)
	ctx := t.Context()
	o := oi.RelayOrigin{ChannelID: "channel", ScopeID: "scope", SessionID: "session", UserID: "user", Generation: 1}
	grant := &relayLoopback{native: a, source: o, finalID: "84"}
	s := oi.NewStore(db).Relay(grant)
	grant.target, err = s.RegisterTarget(ctx, 1, "test", testRelayGroup, "other_bot")
	require.NoError(t, err)
	require.NoError(t, db.Model(&oi.RelayTarget{}).Where("id = ?", grant.target.ID).UpdateColumn("rule_json", `{"name":"Example","responsibility":"配置","scope_ids":["scope"],"roles":["member"],"strategy":"auto"}`).Error)
	require.NoError(t, s.SetEnabled(ctx, 1, grant.target.ID, 1, true))
	deadline := now.Add(time.Minute)
	_, err = s.StartSingleRelay(ctx, 1, o, "local", deadline)
	require.NoError(t, err)
	require.Zero(t, creates.Load())
	step, err := s.StartSingleRelay(ctx, 1, o, "original", deadline)
	require.NoError(t, err)
	require.Equal(t, "waiting", step.Status)
	_, err = s.StartSingleRelay(ctx, 1, o, "original", deadline)
	require.ErrorIs(t, err, oi.ErrRelayInFlight)
	for range 2 {
		result, err := s.ResumeSingleRelay(ctx, 1, o, step.TurnID)
		require.NoError(t, err)
		require.Equal(t, "delivered", result.Status)
	}
	require.EqualValues(t, 1, creates.Load())
	require.EqualValues(t, 1, sends.Load())
	require.Equal(t, []string{"请查看配置指南。"}, grant.delivered)
}
