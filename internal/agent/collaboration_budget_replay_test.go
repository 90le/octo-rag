package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/Tencent/WeKnora/internal/agent/collaboration"
	agenttools "github.com/Tencent/WeKnora/internal/agent/tools"
	"github.com/Tencent/WeKnora/internal/models/api"
	"github.com/Tencent/WeKnora/internal/models/chat"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

type budgetReplaySummaryKey struct{}

type budgetReplayCounts struct {
	requests        int
	businessSuccess int
	summaryRequests int
	failedRequests  int
}

// budgetReplayChat is a deterministic provider stub. It can fail the first
// stream once, produces a tool call for every configured round, and emits
// 10,001 reported tokens per successful provider response.
type budgetReplayChat struct {
	mu               sync.Mutex
	toolRounds       int
	firstErrorStatus int
	onRequest        func(context.Context, int) error
	counts           budgetReplayCounts
}

func (m *budgetReplayChat) ChatStream(
	ctx context.Context, _ []chat.Message, _ *chat.ChatOptions,
) (<-chan types.StreamResponse, error) {
	m.mu.Lock()
	m.counts.requests++
	request := m.counts.requests
	m.mu.Unlock()
	if m.onRequest != nil {
		if err := m.onRequest(ctx, request); err != nil {
			return nil, err
		}
	}
	if request == 1 && m.firstErrorStatus != 0 {
		m.mu.Lock()
		m.counts.failedRequests++
		m.mu.Unlock()
		return nil, &api.HTTPError{StatusCode: m.firstErrorStatus}
	}
	usage := &types.TokenUsage{PromptTokens: 10000, CompletionTokens: 1, TotalTokens: 10001}
	if summary, _ := ctx.Value(budgetReplaySummaryKey{}).(bool); summary {
		m.mu.Lock()
		m.counts.summaryRequests++
		m.mu.Unlock()
		return budgetReplayStream(types.StreamResponse{
			ResponseType: types.ResponseTypeAnswer,
			Content:      "summary checkpoint",
			Done:         true,
			FinishReason: "stop",
			Usage:        usage,
		}), nil
	}
	m.mu.Lock()
	m.counts.businessSuccess++
	round := m.counts.businessSuccess
	m.mu.Unlock()
	if round <= m.toolRounds {
		return budgetReplayStream(types.StreamResponse{
			ResponseType: types.ResponseTypeAnswer,
			Done:         true,
			FinishReason: "tool_calls",
			Usage:        usage,
			ToolCalls: []types.LLMToolCall{{
				ID:   fmt.Sprintf("replay-call-%d", round),
				Type: "function",
				Function: types.FunctionCall{
					Name:      agenttools.ToolSearchKnowledge,
					Arguments: fmt.Sprintf(`{"query":"Automotive conversions round %d"}`, round),
				},
			}},
		}), nil
	}
	return budgetReplayStream(types.StreamResponse{
		ResponseType: types.ResponseTypeAnswer,
		Content:      "completed after every replay round",
		Done:         true,
		FinishReason: "stop",
		Usage:        usage,
	}), nil
}

func (m *budgetReplayChat) Chat(context.Context, []chat.Message, *chat.ChatOptions) (*types.ChatResponse, error) {
	return nil, fmt.Errorf("unexpected non-streaming replay call")
}

func (m *budgetReplayChat) GetModelName() string { return "budget-replay" }
func (m *budgetReplayChat) GetModelID() string   { return "budget-replay-model" }

func (m *budgetReplayChat) snapshot() budgetReplayCounts {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.counts
}

func budgetReplayStream(chunk types.StreamResponse) <-chan types.StreamResponse {
	out := make(chan types.StreamResponse, 1)
	out <- chunk
	close(out)
	return out
}

type budgetReplayTool struct {
	*countingTool
	onCall func(context.Context, int) error
}

func newBudgetReplayTool(onCall func(context.Context, int) error) *budgetReplayTool {
	return &budgetReplayTool{countingTool: newCountingTool(agenttools.ToolSearchKnowledge), onCall: onCall}
}

func (t *budgetReplayTool) Execute(ctx context.Context, _ json.RawMessage) (*types.ToolResult, error) {
	t.calls++
	round := t.calls
	if t.onCall != nil {
		if err := t.onCall(ctx, round); err != nil {
			return nil, err
		}
	}
	content := fmt.Sprintf("Automotive conversions %d", 3100+round)
	return &types.ToolResult{
		Success: true,
		Output:  content,
		Data: map[string]any{"results": []map[string]any{{
			"knowledge_id":    "replay-doc",
			"chunk_id":        fmt.Sprintf("chunk-%d", round),
			"knowledge_title": "Automotive conversions report",
			"chunk_index":     round - 1,
			"content":         content,
		}}},
	}, nil
}

type blockingReplayChat struct {
	mu      sync.Mutex
	calls   int
	started chan struct{}
	once    sync.Once
}

func (m *blockingReplayChat) ChatStream(ctx context.Context, _ []chat.Message, _ *chat.ChatOptions) (<-chan types.StreamResponse, error) {
	m.mu.Lock()
	m.calls++
	m.mu.Unlock()
	if m.started != nil {
		m.once.Do(func() { close(m.started) })
	}
	out := make(chan types.StreamResponse)
	go func() {
		<-ctx.Done()
		close(out)
	}()
	return out, nil
}

func (m *blockingReplayChat) Chat(context.Context, []chat.Message, *chat.ChatOptions) (*types.ChatResponse, error) {
	return nil, fmt.Errorf("unexpected non-streaming blocking call")
}

func (m *blockingReplayChat) GetModelName() string { return "blocking-replay" }
func (m *blockingReplayChat) GetModelID() string   { return "blocking-replay-model" }

func (m *blockingReplayChat) callCount() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.calls
}

type budgetReplaySnapshot struct {
	request          int
	attempts         int
	lastPending      bool
	lastTicket       bool
	hotBytes         int
	runtimeBytes     int
	coldPayloadBytes int
}

func newBudgetReplayCollaboration(
	t *testing.T,
) (*collaboration.Runtime, *collaboration.Binding, *gorm.DB, collaboration.Scope) {
	t.Helper()
	db, err := gorm.Open(
		sqlite.Open(filepath.Join(t.TempDir(), "budget-replay.db")+"?_busy_timeout=5000&_journal_mode=WAL"),
		&gorm.Config{Logger: logger.Default.LogMode(logger.Silent)},
	)
	require.NoError(t, err)
	sql, err := db.DB()
	require.NoError(t, err)
	t.Cleanup(func() { _ = sql.Close() })
	require.NoError(t, db.AutoMigrate(
		&collaboration.Record{}, &collaboration.PayloadRecord{}, &collaboration.ChildRecord{},
	))
	store := collaboration.NewStore(db)
	scope := collaboration.Scope{TenantID: 1, UserID: "replay", SessionID: "s", ID: "m"}
	require.NoError(t, store.Ensure(context.Background(), scope))
	runtime := collaboration.New(store, nil)
	runtime.Poll = time.Millisecond
	runtime.Lease = time.Hour
	parent, err := runtime.AcquireParent(context.Background(), scope)
	require.NoError(t, err)
	require.NoError(t, runtime.Configure(context.Background(), scope, parent.ParentOwner, &types.CollaborationConfig{
		Mode: types.CollaborationModeAuto,
	}))
	parent.ModelBudget = parent.WebModelBudget()
	return runtime, parent, db, scope
}

func readBudgetReplayPayload(db *gorm.DB, scope collaboration.Scope) (
	hotBytes, runtimeBytes, coldPayloadBytes int, err error,
) {
	var record collaboration.Record
	if err := db.Select("id", "data", "runtime_data").Where("id = ?", scope.ID).Take(&record).Error; err != nil {
		return 0, 0, 0, err
	}
	var payload collaboration.PayloadRecord
	if err := db.Select("group_id", "body").Where("group_id = ?", scope.ID).Take(&payload).Error; err != nil {
		return 0, 0, 0, err
	}
	return len([]byte(record.Data)), len([]byte(record.RuntimeData)), len([]byte(payload.Body)), nil
}

func TestCollaborationBudgetReplayOver500ProviderRequests(t *testing.T) {
	runtime, parent, db, scope := newBudgetReplayCollaboration(t)
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	defer cancel()

	const (
		toolRounds             = 101
		summaryTools           = 100
		summaryPerTool         = 4
		expectedSummary        = summaryTools * summaryPerTool
		expectedCalls          = 1 + toolRounds + expectedSummary + 1 // failure + tools + summaries + final
		expectedBusiness       = 1 + toolRounds + 1
		expectedRetry          = 1
		expectedUnit           = 10001
		measuredCalls          = expectedCalls - 1 // the first failed request has no provider usage
		measuredBusinessCalls  = expectedBusiness - 1
		measuredTokens         = int64(measuredCalls * expectedUnit)
		measuredBusinessTokens = int64(measuredBusinessCalls * expectedUnit)
	)
	// The 101 real tool rounds cross the retired per-engine/Web thresholds;
	// 400 summary-wrapped provider starts bring the session past 500 requests
	// and five million reported tokens without making history growth under
	// the race detector dominate the collaboration-budget replay.
	var snapshot budgetReplaySnapshot
	model := &budgetReplayChat{
		toolRounds:       toolRounds,
		firstErrorStatus: http.StatusTooManyRequests,
		onRequest: func(ctx context.Context, request int) error {
			if request != 500 {
				return nil
			}
			g, err := runtime.Store.Read(ctx, scope)
			if err != nil {
				return err
			}
			hot, runtimeBytes, cold, err := readBudgetReplayPayload(db, scope)
			if err != nil {
				return err
			}
			last := len(g.ModelAccount.Attempts) - 1
			snapshot = budgetReplaySnapshot{
				request:          request,
				attempts:         len(g.ModelAccount.Attempts),
				lastPending:      last >= 0 && !g.ModelAccount.Attempts[last].Finished,
				lastTicket:       last >= 0 && g.ModelAccount.Attempts[last].Ticket != "",
				hotBytes:         hot,
				runtimeBytes:     runtimeBytes,
				coldPayloadBytes: cold,
			}
			return nil
		},
	}
	var engine *AgentEngine
	tool := newBudgetReplayTool(func(ctx context.Context, round int) error {
		if round > summaryTools {
			return nil
		}
		for range summaryPerTool {
			summaryCtx := context.WithValue(ctx, budgetReplaySummaryKey{}, true)
			stream, err := engine.summaryModel().ChatStream(summaryCtx,
				[]chat.Message{{Role: "user", Content: "summarize the verified evidence"}},
				&chat.ChatOptions{MaxTokens: 16})
			if err != nil {
				return fmt.Errorf("summary call: %w", err)
			}
			for chunk := range stream {
				_ = chunk
			}
		}
		return nil
	})
	engine = newTestEngine(
		t, model,
		withMaxIterations(types.UnlimitedMaxIterations),
		withMaxContextTokens(1_000_000),
		withMaxCompletionTokens(2048),
	)
	engine.toolRegistry = agenttools.NewToolRegistry()
	engine.toolRegistry.RegisterTool(tool)
	engine.SetCollaboration(parent)

	state, err := engine.executeLoop(
		ctx, &types.AgentState{}, "Automotive conversions",
		emptyMessages(), emptyTools(), "replay-session", "replay-message",
	)
	require.NoError(t, err)
	require.NotNil(t, state)
	require.True(t, state.IsComplete)
	require.Equal(t, "completed after every replay round", state.FinalAnswer)

	counts := model.snapshot()
	require.Equal(t, expectedCalls, counts.requests)
	require.Equal(t, 1, counts.failedRequests)
	require.Equal(t, expectedSummary, counts.summaryRequests)
	require.Equal(t, toolRounds+1, counts.businessSuccess)
	require.Equal(t, toolRounds, tool.calls)
	require.Equal(t, expectedCalls-expectedSummary, engine.modelCalls)

	require.Equal(t, 500, snapshot.request)
	require.Equal(t, 500, snapshot.attempts, "the 500th reservation must be durable before its provider starts")
	require.True(t, snapshot.lastPending)
	require.True(t, snapshot.lastTicket)
	require.Positive(t, snapshot.hotBytes)
	require.Positive(t, snapshot.runtimeBytes)
	require.Positive(t, snapshot.coldPayloadBytes)

	g, err := collaboration.NewStore(db).Read(ctx, scope)
	require.NoError(t, err)
	require.Equal(t, "completed", g.Status)
	require.NotNil(t, g.ModelAccount)
	require.Zero(t, g.ModelAccount.Limit)
	require.Zero(t, g.EntryReserve)
	require.Len(t, g.ModelAccount.Attempts, expectedCalls)

	business, summary, retry, finished, unknown := 0, 0, 0, 0, 0
	for _, attempt := range g.ModelAccount.Attempts {
		require.Equal(t, "budget-replay-model", attempt.ModelID)
		require.Empty(t, attempt.Ticket)
		if attempt.Finished {
			finished++
		}
		if attempt.Usage == nil {
			unknown++
		}
		switch attempt.Purpose {
		case "business":
			business++
		case "summary":
			summary++
		}
		if attempt.Retry {
			retry++
		}
	}
	require.Equal(t, expectedCalls, finished)
	require.Equal(t, 1, unknown)
	require.Equal(t, expectedBusiness, business)
	require.Equal(t, expectedSummary, summary)
	require.Equal(t, expectedRetry, retry)

	usage := g.OwnerUsage()
	require.NotNil(t, usage)
	require.EqualValues(t, expectedCalls, usage.Total.Calls)
	require.EqualValues(t, measuredTokens, usage.Total.TotalTokens)
	require.EqualValues(t, 1, usage.Total.Unknown)
	require.Zero(t, usage.Total.Pending)
	require.EqualValues(t, expectedBusiness, usage.Business.Calls)
	require.EqualValues(t, measuredBusinessTokens, usage.Business.TotalTokens)
	require.EqualValues(t, 1, usage.Business.Unknown)
	require.EqualValues(t, expectedSummary, usage.Summary.Calls)
	require.EqualValues(t, expectedSummary*expectedUnit, usage.Summary.TotalTokens)
	require.EqualValues(t, expectedRetry, usage.Retry.Calls)
	require.EqualValues(t, expectedUnit, usage.Retry.TotalTokens)
	require.Zero(t, usage.Legacy.Calls)
	require.Equal(t, usage.Total.TotalTokens, usage.Business.TotalTokens+usage.Summary.TotalTokens)

	hot, runtimeBytes, cold, err := readBudgetReplayPayload(db, scope)
	require.NoError(t, err)
	t.Logf(
		"T0421 A04 replay: requests=%d tools=%d tokens=%d summary=%d retry=%d unknown=%d; "+
			"at_request_500 attempts=%d pending=%t hot=%dB runtime=%dB cold=%dB total=%dB",
		counts.requests, tool.calls, measuredTokens, summary, retry, unknown,
		snapshot.attempts, snapshot.lastPending, snapshot.hotBytes, snapshot.runtimeBytes,
		snapshot.coldPayloadBytes, snapshot.hotBytes+snapshot.runtimeBytes+snapshot.coldPayloadBytes,
	)
	require.Positive(t, hot+runtimeBytes+cold)
}

func TestCollaborationBudgetReplay500thReservationLatencyAndPayload(t *testing.T) {
	runtime, parent, db, scope := newBudgetReplayCollaboration(t)
	ctx := t.Context()
	require.NoError(t, runtime.Store.Change(ctx, scope, func(g *collaboration.Group) error {
		g.ModelAccount = &collaboration.ModelAccount{Limit: 0, Attempts: make([]collaboration.ModelAttempt, 499)}
		for i := range g.ModelAccount.Attempts {
			g.ModelAccount.Attempts[i] = collaboration.ModelAttempt{
				ModelID: "seed-model", Purpose: "business", Finished: true,
				Usage: &collaboration.Usage{PromptTokens: 10000, CompletionTokens: 1, TotalTokens: 10001},
			}
		}
		return nil
	}))

	start := time.Now()
	id, err := parent.ModelBudget.ReserveAttempt(
		ctx, "reservation-probe", true, 10001, types.ModelRate{}, false, false,
	)
	latency := time.Since(start)
	require.NoError(t, err)
	require.Equal(t, 500, id)
	g, err := runtime.Store.Read(ctx, scope)
	require.NoError(t, err)
	require.Len(t, g.ModelAccount.Attempts, 500)
	require.False(t, g.ModelAccount.Attempts[499].Finished)
	hot, runtimeBytes, cold, err := readBudgetReplayPayload(db, scope)
	require.NoError(t, err)
	require.Positive(t, latency)
	require.Less(t, latency, 30*time.Second)
	require.Positive(t, hot+runtimeBytes+cold)
	t.Logf(
		"T0421 A04 500th durable reservation: latency=%s hot=%dB runtime=%dB cold=%dB total=%dB",
		latency, hot, runtimeBytes, cold, hot+runtimeBytes+cold,
	)
}

func TestCollaborationBudgetReplayKeepsGuardsAndCancellation(t *testing.T) {
	t.Run("no_progress", func(t *testing.T) {
		runtime, parent, _, scope := newBudgetReplayCollaboration(t)
		model := &mockChat{}
		for i := range 8 {
			model.responses = append(model.responses, progressCall(i, "repeat", `{"key":"a"}`))
		}
		engine := newTestEngine(t, model, withMaxIterations(types.UnlimitedMaxIterations))
		tool := newCountingTool("repeat")
		engine.toolRegistry = agenttools.NewToolRegistry()
		engine.toolRegistry.RegisterTool(tool)
		engine.SetCollaboration(parent)

		state, err := engine.executeLoop(
			t.Context(), &types.AgentState{}, "collect the same evidence",
			emptyMessages(), emptyTools(), "guard-session", "guard-message",
		)
		require.ErrorIs(t, err, types.ErrAgentNoProgress)
		require.NotNil(t, state)
		require.False(t, state.IsComplete)
		require.Equal(t, 6, tool.calls)
		require.Len(t, model.calls, 8) // 7 tool calls + 1 failed tool-less wrap-up attempt

		g, err := runtime.Store.Read(t.Context(), scope)
		require.NoError(t, err)
		require.Len(t, g.ModelAccount.Attempts, 8)
		usage := g.OwnerUsage()
		require.NotNil(t, usage)
		require.EqualValues(t, 8, usage.Total.Calls)
		require.EqualValues(t, 8, usage.Total.Unknown)
	})

	t.Run("permanent_provider_error", func(t *testing.T) {
		runtime, parent, _, scope := newBudgetReplayCollaboration(t)
		model := &budgetReplayChat{firstErrorStatus: http.StatusForbidden}
		engine := newTestEngine(t, model, withMaxIterations(types.UnlimitedMaxIterations))
		engine.SetCollaboration(parent)

		_, err := engine.executeLoop(
			t.Context(), &types.AgentState{}, "do not bypass a permanent rejection",
			emptyMessages(), emptyTools(), "error-session", "error-message",
		)
		require.Error(t, err)
		require.Equal(t, 1, model.snapshot().requests)
		g, readErr := runtime.Store.Read(t.Context(), scope)
		require.NoError(t, readErr)
		require.Len(t, g.ModelAccount.Attempts, 1)
		require.True(t, g.ModelAccount.Attempts[0].Finished)
		require.Nil(t, g.ModelAccount.Attempts[0].Usage)
		usage := g.OwnerUsage()
		require.NotNil(t, usage)
		require.EqualValues(t, 1, usage.Total.Calls)
		require.EqualValues(t, 1, usage.Total.Unknown)
	})

	t.Run("user_cancel", func(t *testing.T) {
		runtime, parent, _, scope := newBudgetReplayCollaboration(t)
		model := &blockingReplayChat{started: make(chan struct{})}
		engine := newTestEngine(t, model, withMaxIterations(types.UnlimitedMaxIterations))
		engine.SetCollaboration(parent)
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		go func() {
			select {
			case <-model.started:
				cancel()
			case <-ctx.Done():
			}
		}()

		state, err := engine.executeLoop(
			ctx, &types.AgentState{}, "stop while the provider is streaming",
			emptyMessages(), emptyTools(), "cancel-session", "cancel-message",
		)
		require.ErrorIs(t, err, context.Canceled)
		require.NotNil(t, state)
		require.False(t, state.IsComplete)
		require.Equal(t, 1, model.callCount())

		g, readErr := runtime.Store.Read(context.Background(), scope)
		require.NoError(t, readErr)
		require.Len(t, g.ModelAccount.Attempts, 1)
		require.True(t, g.ModelAccount.Attempts[0].Finished)
		require.Nil(t, g.ModelAccount.Attempts[0].Usage)
		usage := g.OwnerUsage()
		require.NotNil(t, usage)
		require.EqualValues(t, 1, usage.Total.Calls)
		require.EqualValues(t, 1, usage.Total.Unknown)
	})
}
