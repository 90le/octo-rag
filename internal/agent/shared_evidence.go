package agent

import (
	"context"
	"errors"

	"github.com/Tencent/WeKnora/internal/agent/collaboration"
	"github.com/Tencent/WeKnora/internal/types"
)

var errSharedEvidence = errors.New("team evidence changed or is no longer authorized; start a fresh search")

// SetSharedEvidenceGuard binds the server's live source verifier. No model
// argument may replace the verifier or supply the accepted versions.
func (e *AgentEngine) SetSharedEvidenceGuard(b *collaboration.Binding, guard func(context.Context, []collaboration.EvidenceVersion) bool) {
	if b == nil {
		b = e.collaboration
	}
	e.evidenceBinding = b
	e.sharedEvidenceGuard = guard
}

func (e *AgentEngine) checkSharedEvidence(ctx context.Context) error {
	b := e.evidenceBinding
	if b == nil || e.sharedEvidenceGuard == nil {
		return nil
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	refs, err := b.EvidenceSources(ctx)
	if err != nil {
		return errors.Join(errSharedEvidence, err)
	}
	if len(refs) > 0 {
		e.sharedEvidenceActive.Store(true)
		if !e.sharedEvidenceGuard(ctx, refs) {
			return errSharedEvidence
		}
	}
	return ctx.Err()
}

func (e *AgentEngine) finishEvidence(ctx context.Context, state *types.AgentState, err error) error {
	if err == nil && state.Suspended == nil {
		err = e.checkSharedEvidence(ctx)
	}
	if e.withholdDerived(err) {
		state.FinalAnswer = ""
		state.RoundSteps = nil
		state.SuspendedStep = nil
		e.progress.mu.Lock()
		e.progress.collaborationDeliveries = nil
		e.progress.mu.Unlock()
		state.KnowledgeRefs = nil
		state.IsComplete = false
		e.closeResultPages()
	}
	return err
}

func (e *AgentEngine) withholdDerived(err error) bool {
	return err != nil && (e.sharedEvidenceActive.Load() || errors.Is(err, errSharedEvidence) || errors.Is(err, errExpiredPage))
}
