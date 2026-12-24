package event

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestCompletionEvidenceIsPerRunAndDenialIsTerminal(t *testing.T) {
	ctx := WithCompletionEvidence(t.Context())
	out := context.WithoutCancel(ctx)
	require.False(t, HasCompletionEvidence(out))
	require.True(t, HasCompletionEvidenceGuard(out))
	allowed := true
	BindCompletionEvidence(ctx, AgentCompleteData{RequiresEvidence: true, RecheckEvidence: func(context.Context) error {
		if !allowed {
			return errors.New("private failure")
		}
		return nil
	}})
	require.True(t, HasCompletionEvidence(out))
	require.NoError(t, CheckCompletionEvidence(out))
	child := WithCompletionEvidence(ctx)
	BindCompletionEvidence(child, AgentCompleteData{RequiresEvidence: true})
	require.ErrorIs(t, CheckCompletionEvidence(child), ErrCompletionEvidence)
	require.NoError(t, CheckCompletionEvidence(out))
	allowed = false
	require.ErrorIs(t, CheckCompletionEvidence(out), ErrCompletionEvidence)
	allowed = true
	require.ErrorIs(t, CheckCompletionEvidence(ctx), ErrCompletionEvidence)
}

func TestEnsureCompletionEvidenceDoesNotArmAnExplicitBoundary(t *testing.T) {
	direct := EnsureCompletionEvidence(t.Context())
	require.False(t, HasCompletionEvidenceGuard(direct))
	require.False(t, AwaitingCompletionEvent(direct))

	guarded := GuardCompletionEvidence(direct)
	require.True(t, HasCompletionEvidenceGuard(guarded))
	require.False(t, AwaitingCompletionEvent(guarded))

	required := RequireCompletionEvidence(direct)
	require.True(t, HasCompletionEvidenceGuard(required))
	require.True(t, AwaitingCompletionEvent(required))

	nested := EnsureCompletionEvidence(WithCompletionEvidence(t.Context()))
	require.True(t, HasCompletionEvidenceGuard(nested))
	require.True(t, AwaitingCompletionEvent(nested))

	DenyCompletionEvidence(nested)
	require.ErrorIs(t, CheckCompletionEvidence(nested), ErrCompletionEvidence)
}
