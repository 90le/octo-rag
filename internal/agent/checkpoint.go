package agent

import (
	"context"
	"encoding/json"
	"time"

	"github.com/Tencent/WeKnora/internal/agent/collaboration"
	agenttools "github.com/Tencent/WeKnora/internal/agent/tools"

	"github.com/Tencent/WeKnora/internal/agent/compaction"
	"github.com/Tencent/WeKnora/internal/logger"
	"github.com/Tencent/WeKnora/internal/types"
)

// executeCheckpointed keeps model action identifiers stable across a resumed
// call. Native member dispatch and delivery have their own transactional
// request handles; never wrap or replay those ledgers through this path.
func (e *AgentEngine) executeCheckpointed(ctx context.Context, id, name string, args json.RawMessage) (*types.ToolResult, error) {
	if err := e.checkSharedEvidence(ctx); err != nil {
		return nil, err
	}
	b := e.collaboration
	if b == nil || b.Scope.ID == "" {
		return e.toolRegistry.ExecuteTool(ctx, name, args)
	}
	var meta agenttools.ToolExecContext
	if existing, ok := agenttools.ToolExecFromContext(ctx); ok {
		meta = *existing
	}
	var claim *collaboration.EffectClaim
	meta.BeforeDispatch = func(call context.Context, target string, approved json.RawMessage) error {
		if err := e.checkSharedEvidence(call); err != nil {
			return err
		}
		if claim != nil {
			return collaboration.ErrEffectPending
		}
		c, err := b.BeginEffect(call, id, target, approved)
		if err == nil {
			claim = c
		}
		return err
	}
	result, err := e.toolRegistry.ExecuteTool(agenttools.WithToolExecContext(ctx, &meta), name, args)
	if claim != nil && err == nil && result != nil && result.Success && result.Suspend == nil {
		// A human decision can outlive the first call window. The durable
		// owner, deadline, plan and cancellation fences still apply.
		settle, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		if commitErr := claim.Finish(settle); commitErr != nil {
			return nil, commitErr
		}
	}
	return result, err
}

// SetContextCheckpointSink enables persisting compaction checkpoints. Nil (the
// default) keeps every compaction local to the turn that ran it.
func (e *AgentEngine) SetContextCheckpointSink(sink types.ContextCheckpointSink) {
	e.checkpointSink = sink
}

// saveContextCheckpoint writes a compaction that ends on a stored turn onto
// that turn. Best-effort: a failed write costs the next turn one more
// summarization, never this turn anything.
func (e *AgentEngine) saveContextCheckpoint(ctx context.Context, cp *compaction.Checkpoint, round int) {
	if cp == nil || e.checkpointSink == nil {
		return
	}
	err := e.checkpointSink.SaveContextCheckpoint(ctx, cp.TurnID, &types.ContextCheckpoint{
		Summary:   cp.Summary,
		CreatedAt: time.Now(),
		Degraded:  cp.Degraded,
	})
	if err != nil {
		logger.Warnf(ctx, "[Agent][Round-%d] Failed to save context checkpoint on turn %s: %v",
			round, cp.TurnID, err)
		return
	}
	if b := e.collaboration; b != nil && b.Runtime != nil && b.Scope.ID != "" {
		if err := b.RecordSummary(ctx, cp.TurnID, b.Seen); err != nil {
			logger.Warnf(ctx, "[Agent][Round-%d] Execution summary cursor unavailable", round)
		}
	}
	if cp.Degraded {
		logger.Warnf(ctx, "[Agent][Round-%d] Saved a degraded context checkpoint through turn %s "+
			"(raw archive, %d chars): the summarizer failed; the next compaction refines it",
			round, cp.TurnID, len(cp.Summary))
		return
	}
	logger.Infof(ctx, "[Agent][Round-%d] Saved context checkpoint through turn %s (%d chars)",
		round, cp.TurnID, len(cp.Summary))
}
