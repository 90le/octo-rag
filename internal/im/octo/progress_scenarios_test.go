package octo

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Tencent/WeKnora/internal/im"
	"github.com/Tencent/WeKnora/internal/im/octo/wire"
	"github.com/Tencent/WeKnora/internal/octobusiness"
	"github.com/stretchr/testify/require"
)

type scenarioFrame struct {
	Target      string `json:"channel_id"`
	Kind        int    `json:"channel_type"`
	Nonce       string `json:"client_msg_no"`
	ID          string `json:"message_id"`
	ContentEdit string `json:"content_edit"`
	Transient   bool   `json:"transient"`
	Payload     struct {
		Type    int             `json:"type"`
		Content string          `json:"content"`
		Card    json.RawMessage `json:"card"`
		Reply   struct {
			ID       string          `json:"message_id"`
			Sender   string          `json:"from_uid"`
			Original json.RawMessage `json:"payload"`
		} `json:"reply"`
	} `json:"payload"`
}

type scenarioPlatform struct {
	sends, edits chan scenarioFrame
	loseAck      atomic.Bool
}

func scenarioAdapter(t *testing.T, profile string) (*Adapter, *scenarioPlatform) {
	t.Helper()
	a, _ := durableAdapter(t)
	a.setGroupProgressDelayForTest(300 * time.Millisecond)
	a.setProgressCoalesceIntervalForTest(20 * time.Millisecond)
	require.NoError(t, a.db.AutoMigrate(&octobusiness.Contact{}))
	a.policy = func(context.Context, *im.IMChannel, *im.IncomingMessage) (*im.ExecutionScope, error) {
		return &im.ExecutionScope{ScopeID: "scope", AccountID: "account", Revision: "r", KnowledgeBaseIDs: []string{"kb"}}, nil
	}
	p := &scenarioPlatform{sends: make(chan scenarioFrame, 12), edits: make(chan scenarioFrame, 12)}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/bot/card/profile" {
			_, _ = w.Write([]byte(profile))
			return
		}
		var f scenarioFrame
		if err := json.NewDecoder(r.Body).Decode(&f); err != nil {
			t.Error(err)
			return
		}
		switch r.URL.Path {
		case "/v1/bot/sendMessage":
			p.sends <- f
			if f.Payload.Type == 17 {
				_, _ = w.Write([]byte(`{"message_id":"600"}`))
				return
			}
			if p.loseAck.Swap(false) {
				_, _ = w.Write([]byte(`{}`))
				return
			}
			_, _ = w.Write([]byte(`{"message_id":"700"}`))
		case "/v1/bot/message/edit":
			p.edits <- f
			_, _ = w.Write([]byte(`{}`))
		default:
			t.Errorf("unexpected endpoint %s", r.URL.Path)
		}
	}))
	t.Cleanup(server.Close)
	a.api.base = server.URL
	return a, p
}

func scenarioInput(t *testing.T, a *Adapter, user, id, room string, kind byte) *im.IncomingMessage {
	t.Helper()
	msg, err := a.Normalize(&wire.Message{
		ID: id, Sender: user, Channel: room, ChannelType: kind,
		Payload: json.RawMessage(`{"type":1,"content":"private sample","mention":{"uids":["bot"]}}`),
	})
	require.NoError(t, err)
	require.NoError(t, a.accept(t.Context(), msg, func(context.Context, *im.IncomingMessage) error { return nil }))
	return msg
}

func nextScenarioFrame(t *testing.T, frames <-chan scenarioFrame) scenarioFrame {
	t.Helper()
	select {
	case f := <-frames:
		return f
	case <-time.After(6 * time.Second):
		t.Fatal("missing progress or answer")
		return scenarioFrame{}
	}
}

func TestProgressScenarioInterleavedGroup(t *testing.T) {
	t.Parallel()
	a, p := scenarioAdapter(t, supportedProgressProfile)
	ctx := t.Context()
	slow := scenarioInput(t, a, "alice", "21", "room", 2)
	card := a.StartProcessingProgress(ctx, slow).(*progressCard)
	defer card.Finish(im.ProcessingFailed)
	first := nextScenarioFrame(t, p.sends)
	require.Equal(t, 17, first.Payload.Type)
	require.Equal(t, "room", first.Target)
	require.Equal(t, "21", first.Payload.Reply.ID)
	require.Equal(t, "alice", first.Payload.Reply.Sender)
	require.Empty(t, first.Payload.Reply.Original)
	require.Eventually(t, func() bool {
		var saved im.IncomingMessage
		var row Inbox
		return a.inboxQuery(ctx, slow.MessageID).Select("input").First(&row).Error == nil &&
			json.Unmarshal([]byte(row.Input), &saved) == nil && saved.Extra["octo_progress_message_id"] == "600"
	}, time.Second, 10*time.Millisecond)
	fast := scenarioInput(t, a, "bob", "22", "room", 2)
	brief := a.StartProcessingProgress(ctx, fast).(*progressCard)
	require.NoError(t, a.SendReply(ctx, fast, &im.ReplyMessage{Content: "hidden partial", IsStreaming: true}))
	require.NoError(t, a.SendReply(ctx, fast, &im.ReplyMessage{Content: "fast", IsFinal: true}))
	brief.Finish(im.ProcessingCompleted)
	awaitTeamCardDone(t, brief)
	reply := nextScenarioFrame(t, p.sends)
	require.Equal(t, "22", reply.Payload.Reply.ID)
	require.Equal(t, "bob", reply.Payload.Reply.Sender)
	require.Equal(t, "@bob fast", reply.Payload.Content)
	require.Empty(t, p.sends)
	require.Empty(t, p.edits)
	for range 5 {
		card.Report("knowledge")
	}
	require.Equal(t, "600", nextScenarioFrame(t, p.edits).ID)
	answer := &im.ReplyMessage{Content: "slow", IsFinal: true}
	require.NoError(t, a.SendReply(ctx, slow, answer))
	require.NoError(t, a.SendReply(ctx, slow, answer))
	card.Finish(im.ProcessingCompleted)
	awaitTeamCardDone(t, card)
	reply = nextScenarioFrame(t, p.sends)
	require.Equal(t, "21", reply.Payload.Reply.ID)
	require.Equal(t, "alice", reply.Payload.Reply.Sender)
	require.Equal(t, "@alice slow", reply.Payload.Content)
	last := nextScenarioFrame(t, p.edits)
	require.Equal(t, "600", last.ID)
	require.False(t, last.Transient)
	require.Contains(t, last.ContentEdit, "已完成")
	require.Empty(t, p.edits)
	require.Empty(t, p.sends)
}

func TestProgressScenarioNoCardSubarea(t *testing.T) {
	t.Parallel()
	a, p := scenarioAdapter(t, `{"enabled":false}`)
	msg := scenarioInput(t, a, "alice", "44", "room____33", 5)
	card := a.StartProcessingProgress(t.Context(), msg).(*progressCard)
	awaitTeamCardDone(t, card)
	require.NoError(t, a.SendReply(t.Context(), msg, &im.ReplyMessage{Content: "answer", IsFinal: true}))
	only := nextScenarioFrame(t, p.sends)
	require.Equal(t, 1, only.Payload.Type)
	require.Equal(t, "room____33", only.Target)
	require.Equal(t, 5, only.Kind)
	require.Equal(t, "44", only.Payload.Reply.ID)
	require.Empty(t, p.sends)
	require.Empty(t, p.edits)
}

func TestProgressScenarioPrivatePendingReceipt(t *testing.T) {
	t.Parallel()
	a, p := scenarioAdapter(t, supportedProgressProfile)
	ctx := t.Context()
	msg := scenarioInput(t, a, "alice", "88", "alice", 1)
	card := a.StartProcessingProgress(ctx, msg).(*progressCard)
	defer card.Finish(im.ProcessingFailed)
	first := nextScenarioFrame(t, p.sends)
	require.Equal(t, "alice", first.Target)
	require.Equal(t, 17, first.Payload.Type)
	card.Report("answer")
	require.Equal(t, "600", nextScenarioFrame(t, p.edits).ID)
	require.NoError(t, a.SendReply(ctx, msg, &im.ReplyMessage{Content: "partial", IsStreaming: true}))
	require.Empty(t, p.sends)
	p.loseAck.Store(true)
	require.Error(t, a.SendReply(ctx, msg, &im.ReplyMessage{Content: "answer", IsFinal: true}))
	card.Finish(im.ProcessingFailed)
	awaitTeamCardDone(t, card)
	original := nextScenarioFrame(t, p.sends)
	require.Equal(t, "88", original.Payload.Reply.ID)
	require.Equal(t, "alice", original.Target)
	pending := nextScenarioFrame(t, p.edits)
	require.False(t, pending.Transient)
	require.Contains(t, pending.ContentEdit, "投递待确认")
	saved := inboxRow(t, a, msg.MessageID)
	require.Equal(t, "reply_pending", saved.State)
	var in im.IncomingMessage
	require.NoError(t, json.Unmarshal([]byte(saved.Input), &in))
	a.retryStoredReply(ctx, &in, saved.Reply)
	retried := nextScenarioFrame(t, p.sends)
	require.NotEmpty(t, original.Nonce)
	require.Equal(t, original.Nonce, retried.Nonce)
	require.Equal(t, original.Payload.Content, retried.Payload.Content)
	require.Equal(t, "delivered", inboxRow(t, a, msg.MessageID).State)
	terminal := nextScenarioFrame(t, p.edits)
	require.Equal(t, "600", terminal.ID)
	require.False(t, terminal.Transient)
	require.Contains(t, terminal.ContentEdit, "已完成")
	a.recoverProgressCards(ctx)
	require.Empty(t, p.sends)
	require.Empty(t, p.edits)
}

// Keep the transport and its durable workers on the same adapter. This
// contract does not bypass per-turn profile negotiation or authorization.
var _ interface {
	im.Adapter
	im.ProcessingProgressNotifier
	im.FileDownloader
	SendGeneratedFile(context.Context, *im.IncomingMessage, string, []byte, string) error
	sendConfirmationCards(context.Context, *im.IncomingMessage)
	runConfirmationEvents(context.Context, func(context.Context, *im.IncomingMessage) error)
	recoverInbox(context.Context, func(context.Context, *im.IncomingMessage) error)
	retryDeliveries(context.Context)
	recoverProgressCards(context.Context)
} = (*Adapter)(nil)
