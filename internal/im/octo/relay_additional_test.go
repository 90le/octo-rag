package octo

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Tencent/WeKnora/internal/agent/collaboration"
	"github.com/Tencent/WeKnora/internal/im"
	oi "github.com/Tencent/WeKnora/internal/octointegration"
	"github.com/stretchr/testify/require"
)

func TestLeadAdditionalMemberUsesSeparateReceipt(t *testing.T) {
	f := newRelayFlow(t)
	f.activate(t, "Example", "expert_bot")
	f.activate(t, "Sample", "second_bot")
	in := f.question(t, "42", "alice", "Example 如何配置？Sample 如何使用？")
	var cards []im.ProductCapability
	in.Discover = func(c []im.ProductCapability) { cards = c }
	handled, err := f.run(t, in)
	require.NoError(t, err)
	require.False(t, handled)
	require.Len(t, cards, 2)
	if !strings.Contains(cards[0].Summary, "Example") {
		cards[0], cards[1] = cards[1], cards[0]
	}
	in.Discover = nil
	in.Assignments = []im.ProductAssignment{{Target: cards[0].Target, Question: "Example 如何配置？"}}
	collected := 0
	in.Review = func(_ context.Context, first string) (string, error) {
		require.Contains(t, first, "参考设置说明")
		extra := in
		extra.Reply, extra.Review = nil, nil
		extra.Collect = func(body string) error {
			require.Contains(t, body, "第二份资料")
			require.NotContains(t, body, "参考设置说明")
			collected++
			return nil
		}
		extra.PriorTargets = []im.ProductAssignment{{Target: cards[0].Target, Question: "Example 其他问题"}}
		extra.Assignments = []im.ProductAssignment{{Target: cards[1].Target, Question: "Sample 如何使用？"}}
		_, e := f.run(t, extra)
		require.ErrorIs(t, e, oi.ErrRelayDenied)
		require.EqualValues(t, 1, f.asks.Load())
		extra.PriorTargets = in.Assignments
		handled, e := f.run(t, extra)
		require.NoError(t, e)
		require.True(t, handled)
		require.Equal(t, 1, collected)
		require.Zero(t, f.replies.Load())
		_, e = f.run(t, extra)
		require.ErrorIs(t, e, oi.ErrRelayDenied)
		require.EqualValues(t, 2, f.asks.Load())
		return "参考设置说明、第二份资料", nil
	}
	handled, err = f.run(t, in)
	require.NoError(t, err)
	require.True(t, handled)
	require.EqualValues(t, 2, f.asks.Load())
	require.EqualValues(t, 1, f.replies.Load())
	require.Equal(t, 1, collected)
	require.Contains(t, inboxRow(t, f.a, in.Message.MessageID).Reply, "第二份资料")
}

func TestLeadCollectAcrossMembersAndFollowups(t *testing.T) {
	f := newRelayFlow(t)
	f.additionalFlow = true
	for _, p := range [][2]string{{"Example", "expert_bot"}, {"Sample", "second_bot"}, {"Third", "third_bot"}} {
		f.activate(t, p[0], p[1])
	}
	in := f.question(t, "42", "alice", "请分别了解三个平台的使用说明。")
	in.MaxIterations = 6 // five requests and one final synthesis
	targets := map[string]im.OctoRelayTarget{}
	in.Discover = func(cards []im.ProductCapability) {
		for _, c := range cards {
			targets[c.Target.BotUID] = c.Target
		}
	}
	handled, err := f.run(t, in)
	require.NoError(t, err)
	require.False(t, handled)
	require.Len(t, targets, 3)
	in.Discover = nil
	a, b, c := targets["expert_bot"], targets["second_bot"], targets["third_bot"]
	in.Assignments = []im.ProductAssignment{{Target: a, Question: "Example 如何配置"}}
	in.Review = func(_ context.Context, first string) (string, error) {
		require.Contains(t, first, "参考设置说明")
		extra := in
		extra.PriorTargets = in.Assignments
		extra.Reply, extra.Review = nil, nil
		for _, task := range []im.ProductAssignment{
			{Target: b, Question: "Sample 怎么使用"},
			{Target: a, Question: "Example 能否进一步解释？", ContinueTopic: true},
			{Target: c, Question: "Third 配置范围"},
			{Target: b, Question: "Sample 进一步说明授权条件", ContinueTopic: true},
		} {
			var body string
			extra.Collect = func(text string) error { body = text; return nil }
			extra.Assignments = []im.ProductAssignment{task}
			owned, e := f.run(t, extra)
			require.True(t, owned)
			require.NoError(t, e, task.Question)
			require.NotEmpty(t, body)
			if task.ContinueTopic {
				require.Contains(t, body, "补充答复")
			}
			require.Zero(t, f.replies.Load())
			extra.PriorTargets = append(extra.PriorTargets, task)
		}
		extra.Assignments = []im.ProductAssignment{{Target: c, Question: "Third 能否进一步核实？", ContinueTopic: true}}
		_, e := f.run(t, extra)
		require.ErrorIs(t, e, oi.ErrRelayDenied)
		require.EqualValues(t, 3, f.creates.Load())
		require.EqualValues(t, 5, f.asks.Load())
		return "参考设置说明与补充答复", nil
	}
	handled, err = f.run(t, in)
	require.NoError(t, err)
	require.True(t, handled)
	require.EqualValues(t, 1, f.replies.Load())
}

func TestLeadReconcileCollectedMembers(t *testing.T) {
	for _, mode := range []string{"recover", "edited", "missing", "expired", "unknown", "revoked", "stop", "answer"} {
		t.Run(mode, func(t *testing.T) {
			f := newRelayFlow(t)
			f.additionalFlow = true
			f.activate(t, "Example", "expert_bot")
			f.activate(t, "Sample", "second_bot")
			in := f.question(t, "42", "alice", "分别说明两个平台的用法")
			var cards []im.ProductCapability
			in.Discover = func(c []im.ProductCapability) { cards = c }
			_, err := f.run(t, in)
			require.NoError(t, err)
			require.Len(t, cards, 2)
			if cards[0].Target.BotUID != "expert_bot" {
				cards[0], cards[1] = cards[1], cards[0]
			}
			replay := in
			replay.Discover = func([]im.ProductCapability) { t.Fatal("recovered turns must not rediscover") }
			in.Discover = nil
			in.Assignments = []im.ProductAssignment{{Target: cards[0].Target, Question: "Example 如何配置"}}
			in.Review = func(_ context.Context, _ string) (string, error) {
				extra := in
				extra.PriorTargets = in.Assignments
				extra.Review, extra.Reply = nil, nil
				extra.Collect = func(string) error { return nil }
				for _, task := range []im.ProductAssignment{{Target: cards[1].Target, Question: "Sample 使用步骤"}, {Target: cards[0].Target, Question: "Example 进一步解释一下", ContinueTopic: true}} {
					extra.Assignments = []im.ProductAssignment{task}
					_, e := f.run(t, extra)
					require.NoError(t, e)
					extra.PriorTargets = append(extra.PriorTargets, task)
				}
				return "", oi.ErrRelayDenied // parent interrupted after reading all results
			}
			_, err = f.run(t, in)
			require.Error(t, err)
			require.EqualValues(t, 3, f.asks.Load())
			require.Zero(t, f.replies.Load())
			db := f.a.db
			switch mode {
			case "stop", "answer":
				row := inboxRow(t, f.a, in.Message.MessageID)
				var source im.IncomingMessage
				require.NoError(t, json.Unmarshal([]byte(row.Input), &source))
				plan, e := f.a.relayPlan(t.Context(), in.Message.MessageID)
				require.NoError(t, e)
				w, e := relayWindowLimits(time.Now().Add(-70 * time.Second))
				require.NoError(t, e)
				w.Owner = "unbound:" + relayKey(in.SessionID, in.Message.MessageID)
				w.Plan = plan.Child
				w.Ready = 2
				w.BatchSize = 2
				require.True(t, w.choose(time.Now(), mode))
				w.Closed = mode == "answer"
				data, e := json.Marshal(w)
				require.NoError(t, e)
				source.Extra[relayWindowKey] = string(data)
				data, e = json.Marshal(source)
				require.NoError(t, e)
				require.NoError(t, f.a.inboxQuery(t.Context(), in.Message.MessageID).UpdateColumn("input", string(data)).Error)
			case "edited":
				f.editedQuestion.Store(true)
			case "revoked":
				f.changed.Store(true)
			case "missing":
				require.NoError(t, db.Where("kind='lead_return'").Delete(&relayClaim{}).Error)
			case "expired":
				require.NoError(t, db.Model(&relayClaim{}).Where("kind='lead_members'").UpdateColumn("receipt", "1").Error)
			case "unknown":
				require.NoError(t, db.Model(&oi.RelayTurn{}).Where("state='ready'").UpdateColumn("state", "unknown").Error)
			}
			handled, err := f.run(t, replay)
			require.True(t, handled)
			switch mode {
			case "recover":
				require.NoError(t, err)
				require.EqualValues(t, 1, f.replies.Load())
				reply := inboxRow(t, f.a, in.Message.MessageID).Reply
				require.Contains(t, reply, "补充答复")
				require.Contains(t, reply, "第二份资料")
				_, _ = f.run(t, replay)
				require.EqualValues(t, 1, f.replies.Load())
			case "answer":
				require.NoError(t, err)
				require.EqualValues(t, 1, f.replies.Load())
				reply := inboxRow(t, f.a, in.Message.MessageID).Reply
				require.NotEmpty(t, reply)
				require.Contains(t, reply, "未取得可核实答复")
				_, _ = f.run(t, replay)
				require.EqualValues(t, 1, f.replies.Load(), "explicit answer recovery must deliver exactly once")
			case "stop":
				require.NoError(t, err)
				require.Zero(t, f.replies.Load(), "explicit stop survives restart without delivery")
				require.Equal(t, "finished", inboxRow(t, f.a, in.Message.MessageID).State)
				_, _ = f.run(t, replay)
				require.Zero(t, f.replies.Load())
			default:
				require.Error(t, err)
				require.Zero(t, f.replies.Load())
			}
			require.EqualValues(t, 3, f.asks.Load())
			require.EqualValues(t, 2, f.creates.Load())
		})
	}
}

func TestRecoveredAnswerUsesFrozenReadyMask(t *testing.T) {
	for _, tc := range []struct {
		name      string
		readyMask uint32
		states    [2]string
		want      string
		notWant   string
	}{
		{"verified_member_kept_after_gap", 4, [2]string{"waiting", "ready"}, "第二份资料", ""},
		{"late_ready_member_excluded", 2, [2]string{"ready", "ready"}, "参考设置说明", "第二份资料"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newRelayFlow(t)
			f.additionalFlow = true
			f.activate(t, "Example", "expert_bot")
			f.activate(t, "Sample", "second_bot")
			in := f.question(t, "42", "alice", "分别说明两个平台的用法")
			var cards []im.ProductCapability
			in.Discover = func(c []im.ProductCapability) { cards = c }
			_, err := f.run(t, in)
			require.NoError(t, err)
			require.Len(t, cards, 2)
			if cards[0].Target.BotUID != "expert_bot" {
				cards[0], cards[1] = cards[1], cards[0]
			}
			replay := in
			replay.Discover = func([]im.ProductCapability) { t.Fatal("recovered turns must not rediscover") }
			in.Discover = nil
			in.Assignments = []im.ProductAssignment{{Target: cards[0].Target, Question: "Example 如何配置"}}
			in.Review = func(_ context.Context, _ string) (string, error) {
				extra := in
				extra.PriorTargets = in.Assignments
				extra.Review, extra.Reply, extra.Discover = nil, nil, nil
				extra.Collect = func(string) error { return nil }
				extra.Assignments = []im.ProductAssignment{{Target: cards[1].Target, Question: "Sample 使用步骤"}}
				_, e := f.run(t, extra)
				require.NoError(t, e)
				return "", oi.ErrRelayDenied
			}
			_, err = f.run(t, in)
			require.Error(t, err)
			require.EqualValues(t, 2, f.asks.Load())

			db := f.a.db
			var turns []struct {
				oi.RelayTurn
				TargetID string
			}
			require.NoError(t, db.Table("octo_relay_turns AS r").Select("r.*,h.target_id").
				Joins("JOIN octo_relay_threads AS h ON h.tenant_id=r.tenant_id AND h.id=r.thread_id").
				Where("r.tenant_id=? AND r.original_id=?", in.TenantID, in.Message.MessageID).Find(&turns).Error)
			require.Len(t, turns, 2)
			for _, turn := range turns {
				require.NotEmpty(t, turn.QuestionID)
				require.NotEmpty(t, turn.AnswerRef)
				require.NotZero(t, turn.CursorSeq)
				state := tc.states[0]
				if turn.TargetID == cards[1].Target.ID {
					state = tc.states[1]
				}
				require.NoError(t, db.Model(&oi.RelayTurn{}).Where("tenant_id=? AND id=?", in.TenantID, turn.ID).Update("state", state).Error)
			}

			row := inboxRow(t, f.a, in.Message.MessageID)
			var source im.IncomingMessage
			require.NoError(t, json.Unmarshal([]byte(row.Input), &source))
			plan, e := f.a.relayPlan(t.Context(), in.Message.MessageID)
			require.NoError(t, e)
			w, e := relayWindowLimits(time.Now().Add(-70 * time.Second))
			require.NoError(t, e)
			w.Owner = "unbound:" + relayKey(in.SessionID, in.Message.MessageID)
			w.Plan = plan.Child
			w.PerRequest = true
			w.Closed = true
			w.Choice = "answer"
			w.BatchSize = 2
			w.Ready = tc.readyMask
			data, e := json.Marshal(w)
			require.NoError(t, e)
			source.Extra[relayWindowKey] = string(data)
			data, e = json.Marshal(source)
			require.NoError(t, e)
			require.NoError(t, f.a.inboxQuery(t.Context(), in.Message.MessageID).UpdateColumn("input", string(data)).Error)

			f.wantReply = tc.want
			handled, err := f.run(t, replay)
			require.True(t, handled)
			require.NoError(t, err)
			require.EqualValues(t, 1, f.replies.Load())
			reply := inboxRow(t, f.a, in.Message.MessageID).Reply
			require.Contains(t, reply, tc.want)
			require.Contains(t, reply, "未取得可核实答复")
			if tc.notWant != "" {
				require.NotContains(t, reply, tc.notWant)
			}
			_, _ = f.run(t, replay)
			require.EqualValues(t, 1, f.replies.Load(), "recovered answer must deliver exactly once")
			require.EqualValues(t, 2, f.asks.Load(), "recovered answer must not re-ask")
		})
	}
}

func TestPinnedExternalBudgetCompatibility(t *testing.T) {
	for _, tc := range []struct {
		receipt       string
		total, member int
	}{{"1234", 5, 3}, {"1234/2", 1, 1}, {"1234/10", 9, 9}, {"1234/17", 16, 16}, {"1234/10:900", 9, 9}} {
		end, total, member, err := pinnedExternalBudget(tc.receipt)
		require.NoError(t, err)
		require.EqualValues(t, 1234, end)
		require.Equal(t, tc.total, total)
		require.Equal(t, tc.member, member)
	}
	for _, bad := range []string{"", "1234/", "1234/0", "1234/-1", "1234/1", "1234/3/4", "1234/10:", "1234/10:1234", "1234:1300"} {
		_, _, _, err := pinnedExternalBudget(bad)
		require.ErrorIs(t, err, oi.ErrRelayDenied)
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (fn roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return fn(r) }

func TestRelayAdditionalWakeupResponsiveness(t *testing.T) {
	f := newRelayFlow(t)
	f.additionalFlow = true
	f.activate(t, "Example", "expert_bot")
	f.activate(t, "Sample", "second_bot")

	var secondReady, followReady atomic.Bool
	var secondPolls, followPolls atomic.Int32
	secondBackedOff, followBackedOff := make(chan struct{}), make(chan struct{})
	var secondOnce, followOnce sync.Once
	baseRT := f.a.api.http.Transport
	if baseRT == nil {
		baseRT = http.DefaultTransport
	}
	const alternateSubarea = "1234567890123457"
	f.a.api.http.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		if r.URL.Path == "/v1/bot/messages/sync" && r.Body != nil {
			raw, _ := io.ReadAll(r.Body)
			r.Body = io.NopCloser(bytes.NewReader(raw))
			var req struct {
				ChannelID  string `json:"channel_id"`
				StartSeq   uint32 `json:"start_message_seq"`
				LimitCount int    `json:"limit"`
			}
			_ = json.Unmarshal(raw, &req)
			if strings.Contains(req.ChannelID, alternateSubarea) && req.StartSeq == 2 && !secondReady.Load() {
				if secondPolls.Add(1) >= 3 {
					secondOnce.Do(func() { close(secondBackedOff) })
				}
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     http.Header{"Content-Type": []string{"application/json"}},
					Body:       io.NopCloser(strings.NewReader(`{"messages":[]}`)),
					Request:    r,
				}, nil
			}
			if req.ChannelID == testRelayChannel && req.StartSeq == 5 && !followReady.Load() {
				if followPolls.Add(1) >= 3 {
					followOnce.Do(func() { close(followBackedOff) })
				}
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     http.Header{"Content-Type": []string{"application/json"}},
					Body:       io.NopCloser(strings.NewReader(`{"messages":[]}`)),
					Request:    r,
				}, nil
			}
		}
		return baseRT.RoundTrip(r)
	})

	in := f.question(t, "42", "alice", "分别说明 Example 与 Sample 的用法")
	in.MaxIterations = 5
	var cards []im.ProductCapability
	in.Discover = func(c []im.ProductCapability) { cards = c }
	handled, err := f.run(t, in)
	require.NoError(t, err)
	require.False(t, handled)
	require.Len(t, cards, 2)
	if cards[0].Target.BotUID != "expert_bot" {
		cards[0], cards[1] = cards[1], cards[0]
	}

	in.Discover = nil
	in.Assignments = []im.ProductAssignment{{Target: cards[0].Target, Question: "Example 如何配置"}}
	in.Review = func(_ context.Context, _ string) (string, error) {
		extra := in
		extra.PriorTargets = in.Assignments
		extra.Review, extra.Reply = nil, nil
		extra.Collect = func(string) error { return nil }

		// 1. Additional member (collectAdditional) wakes on turnID in <200ms after backoff.
		extra.Assignments = []im.ProductAssignment{{Target: cards[1].Target, Question: "Sample 使用步骤"}}
		addDone := make(chan error, 1)
		go func() {
			_, e := f.run(t, extra)
			addDone <- e
		}()
		select {
		case <-secondBackedOff:
		case <-time.After(5 * time.Second):
			t.Fatal("collectAdditional did not reach backoff polls")
		}
		var turnID string
		require.NoError(t, f.a.db.Table("octo_relay_turns r").
			Joins("JOIN octo_relay_threads h ON h.tenant_id = r.tenant_id AND h.id = r.thread_id").
			Where("r.tenant_id = ? AND h.target_id = ? AND r.state = 'waiting'", in.TenantID, cards[1].Target.ID).
			Pluck("r.id", &turnID).Error)
		require.NotEmpty(t, turnID)
		time.Sleep(50 * time.Millisecond)
		secondReady.Store(true)
		start := time.Now()
		collaboration.NotifyRemoteWakeup(turnID)
		select {
		case e := <-addDone:
			require.NoError(t, e)
		case <-time.After(200 * time.Millisecond):
			t.Fatal("collectAdditional wakeup took >200ms")
		}
		require.Less(t, time.Since(start), 200*time.Millisecond)

		// 2. Follow-up (askPriorMember) wakes on subarea_id in <200ms after backoff.
		extra.PriorTargets = append(slices.Clone(extra.PriorTargets), extra.Assignments[0])
		extra.Assignments = []im.ProductAssignment{{Target: cards[0].Target, Question: "Example 进一步解释一下", ContinueTopic: true}}
		followDone := make(chan error, 1)
		go func() {
			_, e := f.run(t, extra)
			followDone <- e
		}()
		select {
		case <-followBackedOff:
		case <-time.After(5 * time.Second):
			t.Fatal("askPriorMember did not reach backoff polls")
		}
		var subareaID string
		require.NoError(t, f.a.db.Table("octo_relay_threads").
			Where("tenant_id = ? AND target_id = ?", in.TenantID, cards[0].Target.ID).
			Pluck("subarea_id", &subareaID).Error)
		require.NotEmpty(t, subareaID)
		time.Sleep(50 * time.Millisecond)
		followReady.Store(true)
		start = time.Now()
		collaboration.NotifyRemoteWakeup(subareaID)
		select {
		case e := <-followDone:
			require.NoError(t, e)
		case <-time.After(200 * time.Millisecond):
			t.Fatal("askPriorMember wakeup took >200ms")
		}
		require.Less(t, time.Since(start), 200*time.Millisecond)

		return "参考设置说明、第二份资料、补充答复", nil
	}
	f.wantReply = "参考设置说明"
	handled, err = f.run(t, in)
	require.NoError(t, err)
	require.True(t, handled)
}
