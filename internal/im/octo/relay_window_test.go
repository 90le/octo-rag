package octo

import (
	"context"
	"strconv"
	"testing"
	"time"

	oi "github.com/Tencent/WeKnora/internal/octointegration"
	"github.com/stretchr/testify/require"
)

func TestRelayWindowBudget(t *testing.T) {
	now := time.Unix(500, 0)
	for _, tc := range []struct{ budget, reserve int }{{180, 18}, {10, 1}, {5, 1}, {1, 1}} {
		cutoff, hard := windowTimes(now, now.Add(time.Duration(tc.budget)*time.Second))
		require.Equal(t, time.Duration(tc.reserve)*time.Second, hard.Sub(cutoff))
	}
}

func TestRelayWindowRecoveryAndTerminalFence(t *testing.T) {
	f := newRelayFlow(t)
	in := f.question(t, "240", "alice", "Example 如何配置")
	makeChannel := func() *relayChannel {
		return &relayChannel{relaySource: &relaySource{source: f.a, origin: oi.RelayOrigin{ChannelID: "channel"}, original: in.Message.MessageID}, in: in, selected: []oi.RelayTarget{{TenantID: 1, ID: "test-id", Revision: 3, Enabled: true}}}
	}
	first := makeChannel()
	_, release, err := first.bindRelayWindow(t.Context(), time.Now().Add(110*time.Second))
	require.NoError(t, err)
	require.False(t, first.window.change(t.Context(), "partial"))
	release()
	// Simulate a restart after the choice threshold without sleeping.
	start := time.Now().Add(-65 * time.Second)
	end := time.Now().Add(80 * time.Second).Truncate(time.Second)
	require.NoError(t, f.a.db.Model(&relayClaim{}).Where("kind=?", "window").UpdateColumn("child", strconv.FormatInt(start.UnixNano(), 10)+":"+strconv.FormatInt(end.Unix(), 10)).Error)
	second := makeChannel()
	run, release, err := second.bindRelayWindow(t.Context(), time.Now().Add(179*time.Second))
	require.NoError(t, err)
	defer release()
	w := second.window
	require.Equal(t, end.Unix(), w.hard.Unix())
	expected, _ := windowTimes(start, end)
	require.True(t, w.cutoff.Equal(expected))
	require.True(t, w.canAsk(t.Context()))
	require.True(t, w.change(run, "wait"))
	require.True(t, w.change(run, "wait"))
	require.False(t, w.canAsk(t.Context()))
	require.NoError(t, w.partial.Err())
	require.True(t, w.change(run, "partial"))
	require.ErrorIs(t, w.partial.Err(), context.Canceled)
	require.NoError(t, run.Err())
	require.False(t, w.change(run, "wait"))
	require.NoError(t, f.a.db.Exec("CREATE TRIGGER reject_answer BEFORE INSERT ON octo_relay_claims WHEN NEW.kind='answer' BEGIN SELECT RAISE(ABORT, 'simulated claim failure'); END").Error)
	require.Error(t, w.claimAnswer(run, second.selected[0], "reply"))
	var persisted relayClaim
	require.NoError(t, f.a.db.Where("kind=?", "window").Take(&persisted).Error)
	require.Equal(t, "partial", persisted.Receipt)
	require.NoError(t, f.a.db.Exec("DROP TRIGGER reject_answer").Error)
	require.NoError(t, w.claimAnswer(run, second.selected[0], "reply"))
	require.Error(t, w.claimAnswer(run, second.selected[0], "reply"))
	require.False(t, w.change(run, "stop"))
	_, _, err = makeChannel().bindRelayWindow(t.Context(), end)
	require.ErrorIs(t, err, oi.ErrRelayDenied)
	require.Zero(t, f.asks.Load())
	require.Zero(t, f.creates.Load())
}

func TestRelayWindowCard(t *testing.T) {
	p := &progressCard{}
	now := time.Now()
	p.ReportRelayWait(now.Add(time.Minute), 1, 3, true)
	data := map[string]any{"state": "reasoning"}
	p.applyRelayWait(data, now)
	require.Contains(t, data["progressText"], "1/3")
	require.Contains(t, data["progressText"], "还可等待 60 秒")
	require.Contains(t, data["progressText"], "用已有结果回答")
	p.Report("answer")
	delete(data, "progressText")
	p.applyRelayWait(data, now)
	require.NotContains(t, data, "progressText")
}

func TestRelayWindowRecoveredChoiceNoRedispatch(t *testing.T) {
	for _, action := range []string{"stop", "partial"} {
		t.Run(action, func(t *testing.T) {
			f := newRelayFlow(t)
			path := f.activate(t, "Example", "expert_bot")
			in := f.question(t, "41", "alice", "Example 如何配置")
			now := time.Now()
			row := relayClaim{TenantID: 1, Kind: "window", RequestKey: relayKey(in.ChannelID, in.Message.MessageID), TargetID: path[len("/targets/"):], Revision: 3, Child: strconv.FormatInt(now.Add(-63*time.Second).UnixNano(), 10) + ":" + strconv.FormatInt(now.Add(time.Minute).Unix(), 10)}
			require.NoError(t, f.a.db.Create(&row).Error)
			accepted := false
			var answers []string
			in.Reply = func(_ context.Context, text string) error {
				answers = append(answers, text)
				return nil
			}
			in.Wait = func(_, _ time.Time, apply func(context.Context, string) bool) func() {
				accepted = apply(t.Context(), action)
				return func() {}
			}
			handled, err := f.run(t, in)
			require.True(t, handled)
			require.True(t, accepted)
			if action == "stop" {
				require.Error(t, err)
				require.Empty(t, answers)
			} else {
				require.ErrorIs(t, err, ErrRelayWriteUnknown) // fixture returned without a platform receipt
				require.Equal(t, []string{"本次未取得可核实的产品助手答复，请稍后再试。"}, answers)
			}
			require.Zero(t, f.replies.Load())
			require.Zero(t, f.asks.Load())
			require.Zero(t, f.creates.Load())
		})
	}
}

func TestRelayWindowOtherInstanceCannotReserve(t *testing.T) {
	for _, choice := range []string{"wait", "partial", "stop", "sealed"} {
		t.Run(choice, func(t *testing.T) {
			f := newRelayFlow(t)
			now := time.Now()
			target := oi.RelayTarget{TenantID: 1, ID: "demo", Revision: 1, Enabled: true}
			row := relayClaim{TenantID: 1, Kind: "window", RequestKey: relayKey("channel", "source"), TargetID: target.ID, Revision: target.Revision, Child: strconv.FormatInt(now.Add(-70*time.Second).UnixNano(), 10) + ":" + strconv.FormatInt(now.Add(time.Minute).Unix(), 10)}
			require.NoError(t, f.a.db.Create(&row).Error)
			bind := func() *relayWindow {
				ch := &relayChannel{relaySource: &relaySource{source: f.a, origin: oi.RelayOrigin{ChannelID: "channel"}, original: "source"}, selected: []oi.RelayTarget{target}}
				_, closeWindow, err := ch.bindRelayWindow(t.Context(), now.Add(time.Minute))
				require.NoError(t, err)
				t.Cleanup(closeWindow)
				return ch.window
			}
			a, b := bind(), bind()
			claims := windowClaims{relayClaims{f.a.db}, b}
			_, _, fresh, err := claims.Claim(t.Context(), target, "thread", "original", "")
			require.NoError(t, err)
			require.True(t, fresh)
			if choice == "sealed" {
				require.NoError(t, a.claimAnswer(t.Context(), target, "answer"))
			} else {
				require.True(t, a.change(t.Context(), choice))
			}
			require.False(t, b.canAsk(t.Context()))
			for kind, child := range map[string]string{"question": "child", "thread": ""} {
				_, _, fresh, err := claims.Claim(t.Context(), target, kind, "blocked", child)
				require.ErrorIs(t, err, oi.ErrRelayDenied)
				require.False(t, fresh)
			}
			var count int64
			require.NoError(t, f.a.db.Model(&relayClaim{}).Where("request_key=?", relayKey("blocked")).Count(&count).Error)
			require.Zero(t, count)
		})
	}
}
