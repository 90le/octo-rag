package im

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
)

type waitControlAdapter struct {
	*relayBridgeAdapter
	calls []string
}

func (a *waitControlAdapter) ControlProductWait(_ context.Context, m *IncomingMessage, owner, session string, ch *IMChannel) (bool, error) {
	if owner == "" || session != "s-owner-subarea" || ch.ID != "channel" {
		return true, ErrScopeDenied
	}
	a.calls = append(a.calls, ProductWaitChoice(m))
	return true, nil
}

func TestOctoProductWaitControlBeforeQueue(t *testing.T) {
	f, relay := relayFixture(t)
	a := &waitControlAdapter{relayBridgeAdapter: relay}
	f.service.channels["channel"].Adapter = a
	for _, text := range []string{"继续", "先答", "停止"} {
		msg := f.input(t, "owner", "subarea", text)
		msg.Quote = &QuotedMessage{MessageID: "101", SenderID: "owner", Content: "批准"}
		f.send(t, msg)
	}
	require.Equal(t, []string{"continue", "answer", "stop"}, a.calls)
	require.Empty(t, f.service.qaQueue.queue)
	require.Empty(t, f.sessions.calls)
}

func TestOctoProductWaitChoiceIgnoresQuotedInstructions(t *testing.T) {
	f, _ := relayFixture(t)
	for _, text := range []string{"请继续上轮问题", "我想先答一个问题", "停止任务", "确认", "1", "已停止", ""} {
		m := f.input(t, "owner", "group", text)
		m.Quote = &QuotedMessage{MessageID: "1", SenderID: "owner", Content: "停止"}
		require.Empty(t, ProductWaitChoice(m))
	}
	for _, m := range []*IncomingMessage{f.input(t, "worker_bot", "group", "停止"), f.input(t, "owner", "", "先答")} {
		require.Empty(t, ProductWaitChoice(m))
	}
	m := f.input(t, "owner", "group", "继续")
	m.Quote = &QuotedMessage{MessageID: "1", SenderID: "owner", FileKey: "picture"}
	require.Empty(t, ProductWaitChoice(m))
	m.Quote = nil
	m.Extra["octo_card_event_key"] = "approval"
	require.Empty(t, ProductWaitChoice(m))
}

func TestProductWaitDirectRequiresOwnQuote(t *testing.T) {
	m := &IncomingMessage{
		Platform: platformOcto, ChatType: ChatTypeDirect, UserID: "alice", MessageType: MessageTypeText,
		Extra: map[string]string{"octo_channel_type": "1", "octo_addressed": "false"},
	}
	for text, action := range map[string]string{"继续": "continue", "先答": "answer", "停止": "stop"} {
		m.Content = text
		m.Quote = nil
		require.Empty(t, ProductWaitChoice(m))
		m.Quote = &QuotedMessage{MessageID: "42", SenderID: "bob"}
		require.Empty(t, ProductWaitChoice(m))
		m.Quote.SenderID = "alice"
		require.Equal(t, action, ProductWaitChoice(m))
	}
	m.ChatType = ChatTypeGroup
	require.Empty(t, ProductWaitChoice(m))
}
