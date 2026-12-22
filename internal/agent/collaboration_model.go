package agent

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/Tencent/WeKnora/internal/agent/collaboration"
	"github.com/Tencent/WeKnora/internal/agent/compaction"
	"github.com/Tencent/WeKnora/internal/models/api"
	"github.com/Tencent/WeKnora/internal/models/chat"
	"github.com/Tencent/WeKnora/internal/types"
)

// SetModelBudget binds only the model selected and approved by the server.
// A planner shares the budget but is not itself the entry.
func (e *AgentEngine) SetModelBudget(b *collaboration.ModelBudget, entry bool) {
	if b != nil && !b.ChannelOnly() && (!entry || !b.Solo()) && e.config != nil && (e.config.MaxIterations <= 0 || e.config.MaxIterations > collaboration.MaxTeamModelCalls) {
		// Do not mutate a stored or inherited configuration.
		cfg := *e.config
		cfg.MaxIterations = collaboration.MaxTeamModelCalls
		e.config = &cfg
	}
	e.modelBudget = b
	e.modelBudgetEntry = entry
}

func retryableModelStart(err error) bool {
	if errors.Is(err, context.Canceled) {
		return false
	}
	var status *api.HTTPError
	if errors.As(err, &status) {
		return status.StatusCode == http.StatusTooManyRequests || status.StatusCode == http.StatusServiceUnavailable || status.StatusCode == http.StatusRequestTimeout
	}
	return errors.Is(err, context.DeadlineExceeded)
}

// TeamFallback resolves a pinned alternate only after a fresh authorization check.
type TeamFallback func(context.Context) (chat.Chat, error)

// SetTeamFallbacks sets the ordered server-approved alternates before the first model call.
func (e *AgentEngine) SetTeamFallbacks(candidates []TeamFallback) {
	if e.modelBudget != nil && e.modelCalls == 0 && len(candidates) <= 2 {
		e.modelFallbacks = candidates
	}
}

// Keep the compactor's cut points, own retries, and watchdog unchanged. The
// budget is attached after engine construction, so resolve it at call time.
type summaryDelegate = chat.Chat

type chargedSummaryModel struct {
	summaryDelegate
	engine *AgentEngine
}

func (e *AgentEngine) summaryModel() chat.Chat {
	if e.chatModel == nil {
		return nil
	}
	return &chargedSummaryModel{summaryDelegate: e.chatModel, engine: e}
}

// Every history summary, split-turn prefix and retry is a separate provider
// call. Do not route them through the planner's fallback or retry loop.
func (m *chargedSummaryModel) ChatStream(ctx context.Context, messages []chat.Message, opts *chat.ChatOptions) (<-chan types.StreamResponse, error) {
	e := m.engine
	budget := e.modelBudget
	// Summaries spend the shared ceiling, but never a business iteration.
	model := e.chatModel
	retry := compaction.IsSummaryRetry(ctx)
	settle := func(u *types.TokenUsage) { e.standaloneMeter.Observe(true, retry, u) }
	if budget != nil {
		id, err := e.reserveModel(ctx, model, e.modelBudgetEntry, true, retry)
		if err != nil {
			return nil, err
		}
		settle = func(u *types.TokenUsage) { budget.Settle(id, u) }
	}
	stream, err := model.ChatStream(ctx, messages, opts)
	if err != nil || stream == nil {
		settle(nil)
		return stream, err
	}
	out := make(chan types.StreamResponse)
	go func() {
		var usage *types.TokenUsage
		defer close(out)
		defer func() { settle(usage) }()
		for {
			select {
			case <-ctx.Done():
				return
			case chunk, ok := <-stream:
				if !ok {
					return
				}
				if chunk.Usage != nil {
					value := *chunk.Usage
					usage = &value
				}
				select {
				case <-ctx.Done():
					return
				case out <- chunk:
				}
			}
		}
	}()
	return out, nil
}

// StandaloneUsage returns local, non-team provider counts for this turn.
// Collaboration turns always read the authoritative root group instead.
func (e *AgentEngine) StandaloneUsage() *types.CollaborationUsage {
	if e.modelBudget != nil {
		return nil
	}
	return e.standaloneMeter.Snapshot()
}

type businessRetryKey struct{}

func (e *AgentEngine) reserveModel(ctx context.Context, model chat.Chat, entry, summary, retry bool) (int, error) {
	var bound int64
	var rate types.ModelRate
	if e.config != nil {
		bound = e.config.ModelTokenBound
		rate = e.config.ModelRate
	}
	if alt, ok := model.(interface{ TeamTokenBound() int64 }); ok {
		bound = alt.TeamTokenBound()
	}
	if alt, ok := model.(interface{ TeamModelRate() types.ModelRate }); ok {
		rate = alt.TeamModelRate()
	}
	return e.modelBudget.ReserveAttempt(ctx, model.GetModelID(), entry, bound, rate, summary, retry)
}

func (e *AgentEngine) teamIterationLimit() int {
	if e.config == nil {
		return 0
	}
	if n := e.config.MaxIterations; n > 0 && n < collaboration.MaxTeamModelCalls {
		return n
	}
	return collaboration.MaxTeamModelCalls
}

// Only the first stream can retry, and only before accepting a channel.
// Once a stream has opened, output or a tool action may have escaped.
func (e *AgentEngine) startModelStream(ctx context.Context, messages []chat.Message, opts *chat.ChatOptions) (<-chan types.StreamResponse, int, error) {
	if e.modelBudget == nil {
		ch, err := e.chatModel.ChatStream(ctx, messages, opts)
		return ch, 0, err
	}
	retry := ctx.Value(businessRetryKey{}) == true
	// A Web or optional entry is still a single agent until it delegates.
	// Keep its normal overflow/protocol/retry handling and iteration limit;
	// each actual provider start, including a retry, still consumes a slot.
	if e.modelBudget.ChannelOnly() || (e.modelBudgetEntry && e.modelBudget.Solo()) {
		id, err := e.reserveModel(ctx, e.chatModel, e.modelBudgetEntry, false, retry)
		if err != nil {
			return nil, 0, err
		}
		e.modelCalls++
		ch, err := e.chatModel.ChatStream(ctx, messages, opts)
		if err != nil || ch == nil {
			e.modelBudget.Settle(id, nil)
			if err == nil {
				err = errors.New("model returned no stream")
			}
			return nil, 0, err
		}
		return ch, id, nil
	}
	iterationLimit := e.teamIterationLimit()
	initial := e.modelCalls == 0 && ctx.Value(recoveryAnswerHoldKey{}) == nil
	for {
		if err := ctx.Err(); err != nil {
			return nil, 0, err
		}
		if e.modelCalls >= iterationLimit {
			return nil, 0, collaboration.ErrModelBudget
		}
		id, err := e.reserveModel(ctx, e.chatModel, e.modelBudgetEntry, false, retry)
		if err != nil {
			return nil, 0, err
		}
		e.modelCalls++
		ch, err := e.chatModel.ChatStream(ctx, messages, opts)
		if err == nil && ch != nil {
			return ch, id, nil
		}
		e.modelBudget.Settle(id, nil)
		if err == nil {
			return nil, 0, errors.New("model returned no stream")
		}
		if ch != nil || !initial || !retryableModelStart(err) || e.modelCalls >= iterationLimit {
			return nil, 0, err
		}
		retry = true
		if e.modelCalls >= 2 {
			if len(e.modelFallbacks) == 0 {
				return nil, 0, err
			}
			resolve := e.modelFallbacks[0]
			e.modelFallbacks = e.modelFallbacks[1:]
			model, checkErr := resolve(ctx)
			if checkErr != nil || model == nil {
				return nil, 0, collaboration.ErrScope
			}
			// A replacement never inherits the original provider's bound.
			if e.config != nil {
				cfg := *e.config
				cfg.ModelTokenBound = 0
				cfg.ModelRate = types.ModelRate{}
				e.config = &cfg
			}
			e.chatModel = model
			continue
		}
		select {
		case <-ctx.Done():
			return nil, 0, ctx.Err()
		case <-time.After(llmRetryDelay(err, 1)):
		}
	}
}
