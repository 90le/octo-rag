package im

import (
	"context"
	"errors"
	"testing"

	"github.com/Tencent/WeKnora/internal/event"
	"github.com/stretchr/testify/require"
)

func TestCheckPlatformWriteHonorsCancellationAndCompletionEvidence(t *testing.T) {
	require.NoError(t, CheckPlatformWrite(t.Context()))

	cancelled, cancel := context.WithCancel(t.Context())
	cancel()
	require.ErrorIs(t, CheckPlatformWrite(cancelled), context.Canceled)
	require.True(t, IsPlatformWriteBlocked(context.Canceled))

	ctx := event.WithCompletionEvidence(t.Context())
	event.BindCompletionEvidence(ctx, event.AgentCompleteData{
		RequiresEvidence: true,
		RecheckEvidence:  func(context.Context) error { return errors.New("revoked") },
	})
	require.ErrorIs(t, CheckPlatformWrite(ctx), ErrScopeDenied)
	require.True(t, IsPlatformWriteBlocked(ErrScopeDenied))
	require.False(t, IsPlatformWriteBlocked(errors.New("transport failure")))
}
