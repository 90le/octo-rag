package octo

import (
	"context"
	"testing"

	"github.com/Tencent/WeKnora/internal/logger"
	"github.com/stretchr/testify/require"
)

func TestOctoTurnStateCopyOnWrite(t *testing.T) {
	t.Parallel()
	var nilCtx context.Context
	require.Nil(t, octoTurnStateFromContext(nilCtx))
	require.Nil(t, octoTurnStateFromContext(context.Background()))

	receipt1 := "r1"
	receipt2 := "r2"
	parent := withOctoTurnState(context.Background(), func(s *octoTurnState) {
		s.fileDeliveryOwner = "owner-1"
		s.frozenOriginal = ""
		s.hasFrozenOriginal = true
		s.batchObject = "batch-1"
		s.relayReceipt = &receipt1
	})
	parent = withRelayWindow(parent, relayWindow{Choice: "wait", Closed: false})

	childA := withOctoTurnState(parent, func(s *octoTurnState) {
		s.fileDeliveryOwner = "owner-2"
		s.frozenOriginal = "hash-2"
		s.batchObject = "batch-2"
		s.relayReceipt = &receipt2
	})
	childA = withRelayWindow(childA, relayWindow{Choice: "answer", Closed: true})

	childB := withOctoTurnState(parent, func(s *octoTurnState) {
		s.batchObject = "batch-b"
	})

	pState := octoTurnStateFromContext(parent)
	require.NotNil(t, pState)
	require.Equal(t, "owner-1", pState.fileDeliveryOwner)
	require.True(t, pState.hasFrozenOriginal)
	require.Equal(t, "", pState.frozenOriginal)
	require.Equal(t, "batch-1", pState.batchObject)
	require.Equal(t, &receipt1, pState.relayReceipt)
	require.NotNil(t, pState.relayWindow)
	require.Equal(t, "wait", pState.relayWindow.Choice)
	require.False(t, pState.relayWindow.Closed)

	aState := octoTurnStateFromContext(childA)
	require.Equal(t, "owner-2", aState.fileDeliveryOwner)
	require.Equal(t, "hash-2", aState.frozenOriginal)
	require.Equal(t, "batch-2", aState.batchObject)
	require.Equal(t, &receipt2, aState.relayReceipt)
	require.Equal(t, "answer", aState.relayWindow.Choice)
	require.True(t, aState.relayWindow.Closed)

	bState := octoTurnStateFromContext(childB)
	require.Equal(t, "owner-1", bState.fileDeliveryOwner)
	require.Equal(t, "batch-b", bState.batchObject)
	require.Equal(t, "wait", bState.relayWindow.Choice)

	// Detached logger clones must NEVER inherit request-scoped octoTurnState.
	cloned := logger.CloneContext(parent)
	require.Nil(t, octoTurnStateFromContext(cloned))
}
