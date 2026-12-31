package octo

import (
	"context"
	"encoding/json"
	"net/http"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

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
			if json.NewDecoder(r.Body).Decode(&req) != nil || req.Payload.Content != "@expert_bot query" {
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
	require.NoError(t, claims.db.Exec(relayRuntimeMigrationSQL(t)).Error)
	require.NoError(t, claims.db.Exec("ALTER TABLE octo_relay_claims ADD COLUMN confirmed_at BIGINT NOT NULL DEFAULT 0").Error)
	require.NoError(t, claims.db.AutoMigrate(&oi.RelayTarget{}))
	require.NoError(t, claims.db.Create(&target).Error)
	n := &RelayNative{Adapter: a, Claims: claims, Check: func(_ context.Context, live oi.RelayTarget) error {
		if live != target {
			return oi.ErrRelayDenied
		}
		return nil
	}}
	return n, target, &writes
}

func TestRelayNativeResumesWithReceipts(t *testing.T) {
	t.Parallel()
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
	t.Parallel()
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
	t.Parallel()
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
	t.Parallel()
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
	for _, body := range []string{
		"正在查询，请稍候。", "请稍后", "好的，我来查一下…", "正在处理中\n" + relayDone,
		"已收到您的问题，正在查询相关资料，请稍等片刻。", "正在思考中，请耐心等待",
	} {
		m.Text = body
		event := read(m, true)
		require.False(t, event.Final)
		require.False(t, settleBody([]oi.RelayReply{event}, 1))
	}
	m.Text = "正在处理中是该工单的正常状态。"
	require.True(t, settleBody([]oi.RelayReply{read(m, true)}, 1))
	m.Text = "常规答复\n" + relayDone
	require.True(t, read(m, true).Final)
}

func TestRelayNativeReplyForms(t *testing.T) {
	t.Parallel()
	const mention = `"mention":{"uids":["source_bot"],"entities":[{"uid":"source_bot","offset":0,"length":5}]}`
	const quote = `"reply":{"message_id":500,"from_uid":"source_bot"}`
	for _, tc := range []struct {
		name, payload, want string
		start               uint32
	}{
		{"ordinary", `{"type":1,"content":"答案"}`, "答案", 1},
		{"mention", `{"type":1,"content":"@发问🤖 答案",` + mention + `}`, "答案", 1},
		{"uid only", `{"type":1,"content":"@source_bot 答案","mention":{"uids":["source_bot"]}}`, "答案", 1},
		{"display name is not identity", `{"type":1,"content":"@发问🤖 答案"}`, "@发问🤖 答案", 1},
		{"quote", `{"type":1,"content":"答案",` + quote + `}`, "答案", 8},
		{"both", `{"type":14,"plain":"@发问🤖 答案",` + mention + `,` + quote + `}`, "答案", 8},
		{"entity only", `{"type":1,"content":"@发问🤖 答案","mention":{"entities":[{"uid":"source_bot","length":5}]}}`, "答案", 1},
		{"progress", `{"type":1,"content":"@发问🤖 请稍候",` + mention + `}`, "", 1},
		{"unverified reused mention", `{"type":1,"content":"@发问🤖 答案",` + mention + `}`, "", 8},
		{"stale quote", `{"type":1,"content":"答案",` + mention + `,"reply":{"message_id":499}}`, "", 1},
		{"foreign quote", `{"type":1,"content":"答案","reply":{"message_id":500,"from_uid":"other_bot"}}`, "", 1},
		{"foreign mention", `{"type":1,"content":"答案","mention":{"uids":["other_bot"]},` + quote + `}`, "", 1},
		{"broadcast", `{"type":1,"content":"答案","mention":{"ais":1}}`, "", 1},
		{"multiple", `{"type":1,"content":"答案","mention":{"uids":["source_bot","other_bot"]}}`, "", 1},
		{"conflicting", `{"type":1,"content":"答案","mention":{"uids":["source_bot"],"entities":[{"uid":"other_bot"}]}}`, "", 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := newRelayTransportTest(t, func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/v1/bot/messages/sync" {
					t.Error("unexpected platform route")
				}
				writeRelayFixture(t, w, `{"messages":[{"channel_id":"%s","channel_type":5,"message_id":501,"message_seq":%d,"from_uid":"expert_bot","payload":%s}]}`, testRelayChannel, tc.start+1, tc.payload)
			})
			n := RelayNative{Adapter: a, Claims: relayClaims{}, Check: func(context.Context, oi.RelayTarget) error { return nil }, dedicated: true}
			target := oi.RelayTarget{TenantID: 1, ID: "target", Revision: 1, Enabled: true, GroupID: testRelayGroup, BotUID: "expert_bot"}
			page, err := n.readReplies(t.Context(), target, testRelayChild, "500", tc.start, tc.start, 0)
			require.NoError(t, err)
			require.Len(t, page.Messages, 1)
			require.Equal(t, tc.want, page.Messages[0].Text)
			require.Equal(t, tc.want != "", settleBody(page.Messages, tc.start))
		})
	}
}

func TestRelayNativeCardAndFile(t *testing.T) {
	t.Parallel()
	const card = `{"type":17,"profile":"octo/v1","card_version":"1.5","card":{"type":"AdaptiveCard","version":"1.5","body":[{"type":"TextBlock","text":"答案\n[RELAY_DONE]"}]}}`
	read := func(raw string) oi.RelayReply {
		m, err := decodeRelayMessage(syncedGroupMessage{Sender: "expert_bot", Sequence: 2, ID: json.RawMessage("501"), Payload: json.RawMessage(raw)})
		require.NoError(t, err)
		return nativeRelayReply(oi.RelayTarget{BotUID: "expert_bot"}, testRelayChild, "500", m, true)
	}
	answer := read(card)
	require.Equal(t, "card", answer.Kind)
	require.Equal(t, "答案", answer.Text)
	require.True(t, answer.Final)
	for _, raw := range []string{
		strings.Replace(card, "答案", "请稍候", 1),
		strings.Replace(card, `\n[RELAY_DONE]`, "", 1),
		strings.Replace(card, `"body"`, `"actions":[{"type":"Action.OpenUrl"}],"body"`, 1),
		strings.Replace(card, `"text"`, `"isVisible":false,"text"`, 1),
	} {
		got := read(raw)
		require.Equal(t, "progress", got.Kind)
		require.Empty(t, got.Text)
		require.False(t, got.Final)
	}
	file := read(`{"type":8,"url":"private","name":"secret"}`)
	require.Equal(t, "file", file.Kind)
	require.Empty(t, file.Text)
	require.False(t, settleBody([]oi.RelayReply{file}, 1))
}

func TestRelayFinalAfterProgress(t *testing.T) {
	t.Parallel()
	span := []oi.RelayReply{{Seq: 2, Kind: "text", Text: "答案"}, {Seq: 3, Kind: "file"}, {Seq: 4, Kind: "progress"}}
	require.True(t, settleBody(span, 1))
	require.Equal(t, 1, relayBodyEnd(span))
	require.False(t, settleBody(span, 3))
	span[0].Final = true
	require.False(t, settleBody(span, 1))
}

func TestRelayNativeDefaultSettleWait(t *testing.T) {
	t.Parallel()
	var nilNative *RelayNative
	require.Equal(t, 400*time.Millisecond, nilNative.settleWait())
	n := &RelayNative{Adapter: &Adapter{}}
	require.Equal(t, 400*time.Millisecond, n.settleWait())
	custom := 5 * time.Millisecond
	n.settleWaitOverride = &custom
	require.Equal(t, custom, n.settleWait())
	n.settleWaitOverride = nil
	n.Adapter.setRelaySettleWaitForTest(time.Millisecond)
	require.Equal(t, time.Millisecond, n.settleWait())
	require.Equal(t, []time.Duration{80 * time.Millisecond, 240 * time.Millisecond, 600 * time.Millisecond}, (&apiClient{}).readBackoffSchedule())
	require.Equal(t, []time.Duration{150 * time.Millisecond, 450 * time.Millisecond, 1200 * time.Millisecond}, (&Adapter{}).seqReconcileBackoffs())
	require.Equal(t, []time.Duration{100 * time.Millisecond, 250 * time.Millisecond}, (&Adapter{}).gapRetryBackoffs())
	initS, maxS := (&Adapter{}).relaySinglePollBounds()
	require.Equal(t, time.Second, initS)
	require.Equal(t, 5*time.Second, maxS)
	initM, maxM := (&Adapter{}).relayMemberPollBounds()
	require.Equal(t, 250*time.Millisecond, initM)
	require.Equal(t, 4*time.Second, maxM)
}
