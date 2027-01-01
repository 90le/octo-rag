package agent

import (
	"context"
	"errors"
	"net/http"
	"slices"

	"github.com/Tencent/WeKnora/internal/agent/collaboration"
	"github.com/Tencent/WeKnora/internal/agent/compaction"
	agenttools "github.com/Tencent/WeKnora/internal/agent/tools"
	"github.com/Tencent/WeKnora/internal/models/api"
	"github.com/Tencent/WeKnora/internal/models/chat"
	"github.com/Tencent/WeKnora/internal/types"
)

var errContextTooLarge = errors.New("context cannot safely fit the model window; narrow the request or start a new turn")

// SetContextGuard binds a live authority check, separate from the tool
// execution guard which also marks tools as started.
func (e *AgentEngine) SetContextGuard(check func(context.Context) error) { e.contextGuard = check }

func (e *AgentEngine) recheckContext(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if e.contextFailure != nil {
		return e.contextFailure
	}
	if e.contextGuard != nil {
		if err := e.contextGuard(ctx); err != nil {
			// A cancelled lookup is inconclusive and ErrConflict indicates a
			// stopped or revised run rather than a security revocation.
			if !errors.Is(err, collaboration.ErrConflict) &&
				(ctx.Err() == nil || !errors.Is(err, ctx.Err()) ||
					errors.Is(err, collaboration.ErrScope) || errors.Is(err, types.ErrIMSandboxDenied)) {
				e.authorityRevoked.Store(true)
			}
			return err
		}
	}
	if err := e.checkSharedEvidence(ctx); err != nil {
		return err
	}
	if err := e.checkPagedEvidence(ctx); err != nil {
		if errors.Is(err, errExpiredPage) {
			e.authorityRevoked.Store(true)
		}
		return err
	}
	return nil
}

// SetModelBudget binds only the model selected and approved by the server.
// A planner shares the budget but is not itself the entry.
func (e *AgentEngine) SetModelBudget(b *collaboration.ModelBudget, entry bool) {
	// The root policy owns cumulative limits. Never replace an inherited
	// unlimited or explicit iteration policy with the retired 16-call cap.
	e.modelBudget = b
	e.modelBudgetEntry = entry
}

func retryableModelStart(err error) bool {
	if permanentProviderFailure(err) {
		return false
	}
	var status *api.HTTPError
	if errors.As(err, &status) {
		switch status.StatusCode {
		case http.StatusTooManyRequests,
			http.StatusServiceUnavailable,
			http.StatusRequestTimeout,
			http.StatusInternalServerError,
			http.StatusBadGateway,
			http.StatusGatewayTimeout,
			529:
			return true
		default:
			return false
		}
	}
	var transport *api.TransportError
	if errors.As(err, &transport) {
		return true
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
	if err := e.recheckContext(ctx); err != nil {
		return nil, err
	}
	if e.config != nil && e.config.MaxContextTokens > 0 && opts != nil && e.tokenEstimator.EstimateMessages(messages)+max(opts.MaxTokens, opts.MaxCompletionTokens) > e.config.MaxContextTokens {
		return nil, errContextTooLarge
	}
	budget := e.modelBudget
	// Summaries spend the shared ceiling, but never a business iteration.
	// Prefer the configured fastChatModel when the request fits its context
	// window, falling back cleanly to the primary chatModel otherwise.
	model := e.chatModel
	if e.fastChatModel != nil {
		fitsFastWindow := e.fastModelContextWindow <= 0
		if !fitsFastWindow && opts != nil {
			est := e.tokenEstimator.EstimateMessages(messages) + max(opts.MaxTokens, opts.MaxCompletionTokens)
			fitsFastWindow = est <= e.fastModelContextWindow
		} else if !fitsFastWindow {
			fitsFastWindow = e.tokenEstimator.EstimateMessages(messages) <= e.fastModelContextWindow
		}
		if fitsFastWindow {
			model = e.fastChatModel
		}
	}
	retry := compaction.IsSummaryRetry(ctx)
	settle := func(u *types.TokenUsage) { e.standaloneMeter.Observe(true, retry, u) }
	if budget != nil {
		id, err := e.reserveModel(ctx, model, e.modelBudgetEntry, true, retry)
		if err != nil {
			return nil, err
		}
		settle = func(u *types.TokenUsage) { budget.Settle(id, u) }
	}
	if err := agenttools.CheckModelCallGuard(ctx); err != nil {
		if budget != nil {
			settle(nil)
		}
		return nil, err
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

// A fallback is admitted after validating its own tool and vision contract.
// Keep a narrower configured safety ceiling. Do not use the previous
// provider's usage or its scale as a predictor for the new model.
func (e *AgentEngine) rebindWindow(model chat.Chat, messages []chat.Message, opts *chat.ChatOptions) error {
	limits, ok := model.(interface{ TeamWindow() (int, int) })
	if !ok || e.config == nil {
		return nil
	}
	window, output := limits.TeamWindow()
	if window <= 0 || output <= 0 {
		return collaboration.ErrScope
	}
	cfg := *e.config
	if cfg.MaxContextTokens <= 0 || cfg.MaxContextTokens > window {
		cfg.MaxContextTokens = window
	}
	cfg.ModelMaxOutputTokens = output
	e.config = &cfg
	e.lastUsage = types.TokenUsage{}
	e.lastSentMsgCount = 0
	e.compactionExhaustedAt = 0
	e.calibration = tokenCalibration{}
	e.tokenEstimator.SetScale(1)
	e.contextGeneration.Add(1)
	e.resetCompactor()
	tokens := e.tokenEstimator.EstimateMessages(messages)
	reserve := e.getCompletionTokenBudget()
	if opts != nil {
		tokens += e.tokenEstimator.EstimateTools(opts.Tools) + e.tokenEstimator.EstimateRuntimeNotice(opts.RuntimeNotice)
		if n := max(opts.MaxTokens, opts.MaxCompletionTokens); n > 0 {
			reserve = n
		}
	}
	if tokens+reserve+contextSafetyTokens > cfg.MaxContextTokens || reserve > output {
		return errContextTooLarge
	}
	return nil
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

// teamIterationLimit returns the explicit per-engine iteration ceiling, or
// zero when the engine has no business-iteration cap. Shared model calls are
// still metered by ModelBudget when the root policy is finite.
func (e *AgentEngine) teamIterationLimit() int {
	if e.config == nil || e.config.MaxIterations <= 0 {
		return 0
	}
	return e.config.MaxIterations
}

// Only the first stream can retry, and only before accepting a channel.
// Once a stream has opened, output or a tool action may have escaped.
func (e *AgentEngine) startModelStream(ctx context.Context, messages []chat.Message, opts *chat.ChatOptions) (<-chan types.StreamResponse, int, error) {
	if e.contextFailure != nil {
		return nil, 0, e.contextFailure
	}
	// Recheck authority for tool observations independently of cache residency.
	guardTools := e.contextGuard != nil && slices.ContainsFunc(messages, func(m chat.Message) bool { return m.Role == "tool" })
	if e.contextRewrites > 0 || guardTools || e.hasPagedEvidence() || (e.evidenceBinding != nil && e.sharedEvidenceGuard != nil) {
		if err := e.recheckContext(ctx); err != nil {
			return nil, 0, err
		}
	}
	if e.sharedEvidenceActive.Load() {
		e.holdCollaborationAnswer = true
	}
	if e.modelBudget == nil {
		if err := agenttools.CheckModelCallGuard(ctx); err != nil {
			return nil, 0, err
		}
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
		if err := agenttools.CheckModelCallGuard(ctx); err != nil {
			e.modelBudget.Settle(id, nil)
			return nil, 0, err
		}
		ch, err := e.chatModel.ChatStream(ctx, messages, opts)
		e.modelCalls++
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
	for attempt := 0; ; attempt++ {
		if err := ctx.Err(); err != nil {
			return nil, 0, err
		}
		if attempt > 0 && (e.hasPagedEvidence() || (e.evidenceBinding != nil && e.sharedEvidenceGuard != nil)) {
			if err := e.recheckContext(ctx); err != nil {
				return nil, 0, err
			}
		}
		if iterationLimit > 0 && e.modelCalls >= iterationLimit {
			return nil, 0, collaboration.ErrModelBudget
		}
		id, err := e.reserveModel(ctx, e.chatModel, e.modelBudgetEntry, false, retry)
		if err != nil {
			return nil, 0, err
		}
		if err := agenttools.CheckModelCallGuard(ctx); err != nil {
			e.modelBudget.Settle(id, nil)
			return nil, 0, err
		}
		ch, err := e.chatModel.ChatStream(ctx, messages, opts)
		e.modelCalls++
		if err == nil && ch != nil {
			return ch, id, nil
		}
		e.modelBudget.Settle(id, nil)
		if err == nil {
			return nil, 0, errors.New("model returned no stream")
		}
		if ch != nil || !initial || !retryableModelStart(err) || (iterationLimit > 0 && e.modelCalls >= iterationLimit) {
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
			if err := e.recheckContext(ctx); err != nil {
				return nil, 0, err
			}
			// A replacement never inherits the original provider's bound.
			if e.config != nil {
				cfg := *e.config
				cfg.ModelTokenBound = 0
				cfg.ModelRate = types.ModelRate{}
				e.config = &cfg
			}
			e.chatModel = model
			if err := e.rebindWindow(model, messages, opts); err != nil {
				return nil, 0, err
			}
			continue
		}
		delay, ok := providerRetryDelay(err, 1)
		if !ok {
			return nil, 0, err
		}
		if waitErr := e.waitProviderRetry(ctx, delay); waitErr != nil {
			return nil, 0, waitErr
		}
	}
}
