package agent

import (
	"context"
	"encoding/json"
	"time"

	agenttools "github.com/Tencent/WeKnora/internal/agent/tools"

	"github.com/Tencent/WeKnora/internal/agent/compaction"
	"github.com/Tencent/WeKnora/internal/logger"
	"github.com/Tencent/WeKnora/internal/types"
)

// executeCheckpointed keeps model action identifiers stable across a resumed
// call. Native member dispatch and delivery have their own transactional
// request handles; never wrap or replay those ledgers through this path.
func (e *AgentEngine) executeCheckpointed(ctx context.Context, id, name string, args json.RawMessage) (*types.ToolResult, error) {
	b := e.collaboration
	if b == nil || b.Scope.ID == "" || !e.requiresExecutionClaim(name, args) {
		return e.toolRegistry.ExecuteTool(ctx, name, args)
	}
	claim, err := b.BeginEffect(ctx, id, name, args)
	if err != nil {
		return nil, err
	}
	result, err := e.toolRegistry.ExecuteTool(ctx, name, args)
	// A failure after dispatch cannot prove the remote side did nothing.
	// Only a pre-execution approval suspension may resume the same call.
	if err == nil && result != nil && (result.Success || result.Suspend != nil) {
		if commitErr := claim.Finish(ctx, result.Suspend != nil); commitErr != nil {
			return nil, commitErr
		}
	}
	return result, err
}

func (e *AgentEngine) requiresExecutionClaim(name string, args json.RawMessage) bool {
	switch name {
	case agenttools.ToolWriteSandboxFile, agenttools.ToolEditSandboxFile, agenttools.ToolShellExec,
		agenttools.ToolShellExecAsync, agenttools.ToolExecuteApprovedSkill,
		agenttools.ToolCallMCPTool, agenttools.ToolWikiWritePage, agenttools.ToolWikiReplaceText,
		agenttools.ToolWikiRenamePage, agenttools.ToolWikiDeletePage, agenttools.ToolWikiFlagIssue, agenttools.ToolWikiUpdateIssue:
		return true
	}
	tool, err := e.toolRegistry.GetTool(name)
	if err != nil {
		return false
	}
	switch actual := tool.(type) {
	case *agenttools.RunOperationTool:
		return actual.RequiresExecutionClaim(args)
	case *agenttools.MCPTool, *agenttools.MCPRegisteredTool, *agenttools.ConfirmedTool:
		return true
	default:
		return false
	}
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
