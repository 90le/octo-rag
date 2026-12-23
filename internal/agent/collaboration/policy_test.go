package collaboration

import (
	"context"
	"encoding/json"
	"math"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/Tencent/WeKnora/internal/types"
)

func TestTeamProjectionCountsOnlyCurrentTurnsForAdmin(t *testing.T) {
	price := &types.CollaborationPricing{Currency: "CNY", InputPerMillion: 2, OutputPerMillion: 5}
	m := &Member{ID: "member", Name: "worker", ConfigJSON: "PRIVATE_CONFIG", Runs: []*Run{
		{Inherited: true, Result: Result{Usage: &Usage{PromptTokens: 1_000_000}}},
		{ID: "old", State: "failed", Result: Result{ModelID: "m", Usage: &Usage{PromptTokens: 300, CompletionTokens: 60}}},
		{ID: "new", State: "succeeded", Query: "PRIVATE_QUERY", Result: Result{
			ModelID: "m", Answer: "Done", Usage: &Usage{PromptTokens: 700, CompletionTokens: 40, TotalTokens: 740},
		}},
	}}
	g := &Group{
		Status: "completed", Members: []*Member{m}, LocalOwner: "PRIVATE_LOCAL",
		Config: &types.CollaborationConfig{Members: []types.CollaborationMember{
			{Name: "worker", Role: "analysis", ModelID: "m", Pricing: price, SkillNames: []string{"PRIVATE_SKILL"}},
		}},
	}
	publish(g, m, current(m))
	require.NotContains(t, g.Events[0].Content, "usage")
	require.NotContains(t, g.Events[0].Content, "model_id")
	require.Contains(t, g.Events[0].Content, "Done")
	snapshot := g.StatusView()
	require.Equal(t, "completed", snapshot.Status)
	require.Equal(t, "analysis", snapshot.Tasks[0].Role)
	require.Equal(t, "m", snapshot.Tasks[0].ModelID)
	require.Empty(t, snapshot.Tasks[0].Actions)
	require.Nil(t, snapshot.Tasks[0].Usage)
	data, err := json.Marshal(snapshot)
	require.NoError(t, err)
	for _, secret := range []string{"PRIVATE_", "usage", "pricing", "estimated_cost", "prompt_tokens"} {
		require.NotContains(t, string(data), secret)
	}
	u := g.StatusViewForAdmin().Tasks[0].Usage
	require.NotNil(t, u)
	require.Equal(t, 1000, u.PromptTokens)
	require.Equal(t, 100, u.CompletionTokens)
	require.Equal(t, 1100, u.TotalTokens)
	require.Equal(t, "CNY", u.Currency)
	require.NotNil(t, u.EstimatedCost)
	require.InDelta(t, 0.0025, *u.EstimatedCost, 1e-12)
	u.TotalTokens = 0
	require.Equal(t, 1100, g.StatusViewForAdmin().Tasks[0].Usage.TotalTokens)
	require.Nil(t, g.StatusView().Tasks[0].Usage)

	current(m).Result.ModelID = "other"
	require.Nil(t, g.StatusViewForAdmin().Tasks[0].Usage.EstimatedCost, "no quote for a different model")
	current(m).Result.ModelID = "m"
	g.Config.Members[0].Pricing = nil
	require.Nil(t, g.StatusViewForAdmin().Tasks[0].Usage.EstimatedCost)
	g.Config.Members[0].Pricing = price
	current(m).Result.Usage = &Usage{TotalTokens: 12}
	require.Nil(t, g.StatusViewForAdmin().Tasks[0].Usage.EstimatedCost, "no price without a split")
	current(m).Result.Usage = &Usage{TotalTokens: math.MaxInt}
	require.Nil(t, g.StatusViewForAdmin().Tasks[0].Usage, "overflow must not wrap")
	current(m).Result.Usage = &Usage{PromptTokens: -1}
	require.Nil(t, g.StatusViewForAdmin().Tasks[0].Usage)
}

func TestTeamDefaultsDeadlinesAndControlValidation(t *testing.T) {
	r := New(nil, nil)
	g := &Group{Status: "active"}
	require.Equal(t, 3, r.groupLimit(g))
	g.Config = &types.CollaborationConfig{MaxConcurrency: 4, TimeoutSeconds: 10}
	require.Equal(t, 4, r.groupLimit(g))
	r.Concurrency = 2
	require.Equal(t, 2, r.groupLimit(g))
	g.Config.MaxConcurrency = 1
	require.Equal(t, 1, r.groupLimit(g))
	v := &Run{ID: "run", State: "queued"}
	m := &Member{ID: "m", Runs: []*Run{v}}
	now := time.Now()
	m.startLogicalClock(g, v, now)
	m.startLogicalClock(g, v, now.Add(9*time.Second))
	require.True(t, g.Deadline.IsZero(), "member policy never creates a root deadline")
	require.Equal(t, now.Add(10*time.Second), m.Clock.Deadline)
	require.False(t, m.expired(v, now))
	require.True(t, m.expired(v, now.Add(10*time.Second)))
	ctx, cancel := executionContext(t.Context(), *v)
	defer cancel()
	until, ok := ctx.Deadline()
	require.True(t, ok)
	require.Equal(t, *v.Deadline, until)
	m.startLogicalClock(g, v, time.Now())
	require.NoError(t, ValidateControl("takeover", "人工结论"))
	for _, input := range []string{"", "    ", "\xff", "a\x00", strings.Repeat("x", 16001)} {
		require.ErrorIs(t, ValidateControl("takeover", input), ErrInvalidControl)
	}
	for _, action := range []string{"pause", "resume", "retry"} {
		require.NoError(t, ValidateControl(action, ""))
		require.ErrorIs(t, ValidateControl(action, "text"), ErrInvalidControl)
	}
	require.ErrorIs(t, ValidateControl("approve", ""), ErrInvalidControl)
	expired := time.Now().Add(-time.Second)
	v.Deadline = &expired
	expiredCtx, stop := executionContext(t.Context(), *v)
	defer stop()
	require.ErrorIs(t, expiredCtx.Err(), context.DeadlineExceeded)
}

func TestTeamLegacyRunsDoNotGainRetryOrBypassApproval(t *testing.T) {
	g := &Group{}
	require.NoError(t, json.Unmarshal([]byte(`{"Status":"active","Members":[{"member_id":"id",
		"task_name":"legacy","runs":[{"run_id":"r","query":"task","status":"failed","attempt":1}]}]}`), g))
	task := func() TaskStatus { return g.StatusView().Tasks[0] }
	require.NotContains(t, task().Actions, "retry")
	v := current(g.Members[0])
	v.RetrySafe = true
	require.Contains(t, task().Actions, "retry")
	v.ToolStarted = true
	require.NotContains(t, task().Actions, "retry")
	v.ToolStarted = false
	v.Attempt++
	require.NotContains(t, task().Actions, "retry")
	v.Attempt = 1
	v.DeliveredSequence = 1
	require.NotContains(t, task().Actions, "retry")
	v.PromptID = "approval"
	for _, state := range []string{"queued", "running", "waiting", "timed_out", "failed", "needs_attention"} {
		v.State = state
		v.Lease = time.Now().Add(time.Hour)
		require.Empty(t, task().Actions)
	}
	v.PromptID = ""
	require.Empty(t, task().Actions)
	v.State, v.Paused = "running", true
	require.Equal(t, "paused", task().Status)
	require.Equal(t, []string{"resume", "takeover"}, task().Actions)
	v.CancelRequested = true
	require.Empty(t, task().Actions)
	require.Equal(t, "cancelling", task().Status)
}
