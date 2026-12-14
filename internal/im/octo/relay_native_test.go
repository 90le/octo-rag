package octo

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"

	oi "github.com/Tencent/WeKnora/internal/octointegration"
	"github.com/stretchr/testify/require"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

func openNativeClaims(t *testing.T, file string) relayClaims {
	t.Helper()
	db, err := gorm.Open(sqlite.Open(file), &gorm.Config{})
	require.NoError(t, err)
	raw, err := db.DB()
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, raw.Close()) })
	return relayClaims{db: db}
}

func reopenNativeClaims(t *testing.T, n *RelayNative) *RelayNative {
	t.Helper()
	db := n.Claims.(relayClaims).db
	var dbFile struct{ File string }
	require.NoError(t, db.Raw("PRAGMA database_list").Scan(&dbFile).Error)
	require.NotEmpty(t, dbFile.File)
	raw, err := db.DB()
	require.NoError(t, err)
	require.NoError(t, raw.Close())
	return &RelayNative{Adapter: n.Adapter, Claims: openNativeClaims(t, dbFile.File), Check: n.Check}
}

func nativeFixture(t *testing.T) (*RelayNative, oi.RelayTarget, *atomic.Int32) {
	t.Helper()
	const base = "/v1/bot/groups/" + testRelayGroup + "/threads"
	const thread = `{"group_no":"%s","short_id":"%s","channel_id":"%s","creator_uid":"source_bot","channel_type":5,"status":1}`
	var writes atomic.Int32
	a := newRelayTransportTest(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case base:
			writes.Add(1)
			writeRelayFixture(t, w, thread, testRelayGroup, testRelayChild, testRelayChannel)
		case base + "/" + testRelayChild:
			writeRelayFixture(t, w, thread, testRelayGroup, testRelayChild, testRelayChannel)
		case "/v1/bot/sendMessage":
			writes.Add(1)
			var req struct {
				Payload struct {
					Content string `json:"content"`
				} `json:"payload"`
			}
			if json.NewDecoder(r.Body).Decode(&req) != nil || req.Payload.Content != "@expert_bot query"+relayInstruction {
				t.Error("wrong question or protocol")
			}
			writeRelayFixture(t, w, "%s", `{"message_id":"500","message_seq":50}`)
		case "/v1/bot/messages/sync":
			var req struct {
				Seq uint32 `json:"start_message_seq"`
			}
			if json.NewDecoder(r.Body).Decode(&req) != nil {
				t.Error("bad sync request")
			}
			switch req.Seq {
			case 51:
				writeRelayFixture(t, w, `{"messages":[
 {"channel_id":"%[1]s","channel_type":5,"message_id":501,"message_seq":51,"from_uid":"expert_bot","payload":{"type":1,"content":"old\n[RELAY_DONE]","reply":{"message_id":499}}},
 {"channel_id":"%[1]s","channel_type":5,"message_id":502,"message_seq":52,"from_uid":"expert_bot","payload":{"type":1,"content":"first","reply":{"message_id":500}}}]}`, testRelayChannel)
			case 53:
				writeRelayFixture(t, w, `{"messages":[
 {"channel_id":"%[1]s","channel_type":5,"message_id":503,"message_seq":53,"from_uid":"expert_bot","payload":{"type":1,"content":"second\n[RELAY_DONE]","reply":{"message_id":500}}},
 {"channel_id":"%[1]s","channel_type":5,"message_id":504,"message_seq":54,"from_uid":"other_bot","payload":{"type":1,"content":"private","reply":{"message_id":500}}}]}`, testRelayChannel)
			case 55:
				writeRelayFixture(t, w, "%s", `{"messages":[]}`)
			default:
				t.Error("sync lost question sequence")
			}
		default:
			t.Error("unexpected platform route")
		}
	})
	target := oi.RelayTarget{TenantID: 1, Enabled: true, Revision: 2, ID: "target", GroupID: testRelayGroup, AccountID: "relay", BotUID: "expert_bot"}
	claims := openNativeClaims(t, filepath.Join(t.TempDir(), "claims.db"))
	migration, err := os.ReadFile("../../../migrations/sqlite/000087_octo_relay_runtime.up.sql")
	require.NoError(t, err)
	require.NoError(t, claims.db.Exec(string(migration)).Error)
	n := &RelayNative{Adapter: a, Claims: claims, Check: func(_ context.Context, live oi.RelayTarget) error {
		if live != target {
			return oi.ErrRelayDenied
		}
		return nil
	}}
	return n, target, &writes
}

func TestRelayNativeResumesWithReceipts(t *testing.T) {
	n, target, writes := nativeFixture(t)
	ctx := t.Context()
	for range 2 {
		child, err := n.ResolveRelayThread(ctx, target, "new", "")
		require.NoError(t, err)
		require.Equal(t, testRelayChild, child.SubareaID)
		id, err := n.AskRelayProduct(ctx, target, child.SubareaID, "query", "query")
		require.NoError(t, err)
		require.Equal(t, "500", id)
		n = reopenNativeClaims(t, n)
	}
	require.EqualValues(t, 2, writes.Load())
	first, err := n.SyncReplies(ctx, target, testRelayChild, "500", 0)
	require.NoError(t, err)
	require.True(t, first.Complete)
	require.Len(t, first.Messages, 2)
	require.Empty(t, first.Messages[0].Text)
	require.False(t, first.Messages[0].Final)
	require.False(t, first.Messages[1].Final)
	final, err := n.SyncReplies(ctx, target, testRelayChild, "500", 52)
	require.NoError(t, err)
	require.Len(t, final.Messages, 2)
	require.Equal(t, "second", final.Messages[0].Text)
	require.True(t, final.Messages[0].Final)
	require.Empty(t, final.Messages[1].Text)
	replay, err := n.ReplayReplies(ctx, target, testRelayChild, "500", 53)
	require.NoError(t, err)
	require.True(t, replay.Complete)
	require.Equal(t, append(first.Messages, final.Messages[0]), replay.Messages)
	for _, end := range []uint32{49, 50, 55, 500} {
		incomplete, err := n.ReplayReplies(ctx, target, testRelayChild, "500", end)
		require.Error(t, err)
		require.False(t, incomplete.Complete)
	}
	_, err = n.SyncReplies(ctx, target, testRelayChild, "500", 49)
	require.ErrorIs(t, err, oi.ErrRelayDenied)
	_, err = n.SyncReplies(ctx, target, testRelayChild, "501", 0)
	require.ErrorIs(t, err, oi.ErrRelayDenied)
}

func TestRelayNativeUnconfirmedAndRevoked(t *testing.T) {
	n, target, writes := nativeFixture(t)
	ctx := t.Context()
	db := n.Claims.(relayClaims).db
	// Preexisting uncertain writes from another worker are never replayed.
	require.NoError(t, db.Create(&relayClaim{TenantID: 1, Kind: "thread", RequestKey: relayKey("unconfirmed"), TargetID: target.ID, Revision: target.Revision}).Error)
	require.NoError(t, db.Create(&relayClaim{TenantID: 1, Kind: "question", RequestKey: relayKey("unconfirmed"), TargetID: target.ID, Revision: target.Revision, Child: testRelayChild}).Error)
	_, err := n.ResolveRelayThread(ctx, target, "unconfirmed", "")
	require.ErrorIs(t, err, ErrRelayWriteUnknown)
	_, err = n.AskRelayProduct(ctx, target, testRelayChild, "unconfirmed", "query")
	require.ErrorIs(t, err, ErrRelayWriteUnknown)
	require.Zero(t, writes.Load())
	// Lose the durable confirmation after the remote endpoint has acknowledged.
	require.NoError(t, db.Exec("CREATE TRIGGER lose_confirmation BEFORE UPDATE ON octo_relay_claims BEGIN SELECT RAISE(ABORT,'lost'); END").Error)
	for range 2 {
		_, err := n.ResolveRelayThread(ctx, target, "new", "")
		require.ErrorIs(t, err, ErrRelayWriteUnknown)
		_, err = n.AskRelayProduct(ctx, target, testRelayChild, "query", "query")
		require.ErrorIs(t, err, ErrRelayWriteUnknown)
		n = reopenNativeClaims(t, n)
	}
	require.EqualValues(t, 2, writes.Load())
	n.Check = func(context.Context, oi.RelayTarget) error { return oi.ErrRelayRevoked }
	_, err = n.ResolveRelayThread(ctx, target, "new2", "")
	require.ErrorIs(t, err, oi.ErrRelayRevoked)
	_, err = n.AskRelayProduct(ctx, target, testRelayChild, "query2", "query")
	require.ErrorIs(t, err, oi.ErrRelayRevoked)
	_, err = n.SyncReplies(ctx, target, testRelayChild, "500", 0)
	require.ErrorIs(t, err, oi.ErrRelayRevoked)
	n.Check = nil
	_, err = n.ResolveRelayThread(ctx, target, "new3", "")
	require.ErrorIs(t, err, oi.ErrRelayDenied)
	require.EqualValues(t, 2, writes.Load())
}

func TestRelayNativeRequiresQuotedTerminal(t *testing.T) {
	target := oi.RelayTarget{BotUID: "expert_bot"}
	for _, msg := range []RelayMessage{
		{Type: 1, SenderID: "other_bot", QuoteID: "500", Text: relayDone},
		{Type: 1, SenderID: target.BotUID, Text: relayDone},
		{Type: 1, SenderID: target.BotUID, QuoteID: "500", Text: "inline " + relayDone},
		{Type: 1, SenderID: target.BotUID, QuoteID: "500", Text: "请稍候"},
		{Type: 1, SenderID: target.BotUID, QuoteID: "499", Text: relayDone},
		{Type: 9, SenderID: target.BotUID, QuoteID: "500", Text: relayDone},
	} {
		require.False(t, nativeRelayReply(target, testRelayChild, "500", msg, false).Final)
	}
	end := nativeRelayReply(target, testRelayChild, "500", RelayMessage{Type: 1, SenderID: target.BotUID, QuoteID: "500", Text: relayDone}, false)
	require.True(t, end.Final)
	require.Equal(t, "end", end.Kind)
	require.Empty(t, end.Text)
}

func TestRelayPlainAssociation(t *testing.T) {
	target := oi.RelayTarget{BotUID: "expert_bot"}
	m := RelayMessage{ID: "501", Seq: 2, SenderID: target.BotUID, Type: 1, Text: "常规答复"}
	read := func(m RelayMessage, exclusive bool) oi.RelayReply {
		return nativeRelayReply(target, testRelayChild, "500", m, exclusive)
	}
	plain := read(m, true)
	require.Equal(t, "500", plain.VerifiedQuestionID)
	require.Empty(t, plain.QuoteID)
	require.False(t, plain.Final)
	require.True(t, settleBody([]oi.RelayReply{plain}, 1))
	require.Empty(t, read(m, false).Text)
	m.QuoteID = "499"
	require.Empty(t, read(m, true).Text)
	m.QuoteID = "500"
	require.True(t, settleBody([]oi.RelayReply{read(m, false)}, 1))
	m.SenderID = "observer"
	require.Empty(t, read(m, true).Text)
	m.SenderID = target.BotUID
	m.QuoteID = ""
	for _, body := range []string{"正在查询，请稍候。", "请稍后", "好的，我来查一下…", "正在处理中\n" + relayDone} {
		m.Text = body
		event := read(m, true)
		require.False(t, event.Final)
		require.False(t, settleBody([]oi.RelayReply{event}, 1))
	}
	m.Text = "常规答复\n" + relayDone
	require.True(t, read(m, true).Final)
}
