package im

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestProductRelayWaitChoiceScope(t *testing.T) {
	f := newBridgeFixture(t)
	f.send(t, f.input(t, "owner", "group", "如何配置"))
	req := f.service.qaQueue.dequeue()
	require.NotNil(t, req)
	defer req.cancel()
	channel, err := req.octoBinding.liveChannel(req.ctx)
	require.NoError(t, err)
	turn := &productRelayTurn{ctx: req.ctx, cancel: req.cancel, binding: req.octoBinding, req: req, policy: OctoTeamPolicyFor(channel)}
	var choices []string
	closeWait := turn.beginWait(time.Now().Add(-70*time.Second), time.Now().Add(time.Minute), func(_ context.Context, choice string) bool { choices = append(choices, choice); return true })
	send := func(user, room, quote, text string) {
		msg := f.input(t, user, room, text)
		msg.Quote = &QuotedMessage{MessageID: quote, SenderID: user}
		f.send(t, msg)
	}
	for _, row := range [][3]string{{"other", "group", "1"}, {"owner", "subarea", "1"}, {"owner", "group", "2"}} {
		send(row[0], row[1], row[2], "停止")
	}
	require.Empty(t, choices)
	send("owner", "group", "1", "继续等到收答截止")
	require.Equal(t, []string{"wait"}, choices)
	closeWait()
	send("owner", "group", "1", "用已有结果回答")
	require.Len(t, choices, 1)
	require.Empty(t, f.service.qaQueue.queue)
}
