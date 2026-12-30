package im

import (
	"context"
	"testing"

	"github.com/Tencent/WeKnora/internal/logger"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
)

type testRelayAuthCache struct{ id string }

func (testRelayAuthCache) IsRelayAuthCache() {}

func TestIMTurnStateCopyOnWrite(t *testing.T) {
	var nilCtx context.Context
	require.Nil(t, imTurnStateFromContext(nilCtx))
	require.Nil(t, imTurnStateFromContext(context.Background()))

	parent := withIMTurnState(context.Background(), func(s *imTurnState) {
		s.executionContext = "parent-ctx"
		s.saveOnly = true
		s.hasSaveOnly = true
		s.teamOutputOrigins = []string{"origin-1"}
		s.hasTeamOutputOrigins = true
		s.externalFileOrigins = []externalFileOrigin{{Target: "t1", Revision: 1}}
		s.hasExternalFileOrigins = true
		s.projectOutputRevision = "rev-1"
	})
	parent = WithTeamProgressConfig(parent, "012345abcdef", OctoTeamPolicy{ProgressCard: true}, "alpha")
	parent = WithRelayAuthCache(parent, testRelayAuthCache{id: "cache-1"})

	// Child A overrides fields and slices; parent and sibling B must remain untouched.
	childA := withIMTurnState(parent, func(s *imTurnState) {
		s.executionContext = "child-a"
		s.saveOnly = false
		s.teamOutputOrigins[0] = "mutated-a"
		s.teamOutputOrigins = append(s.teamOutputOrigins, "origin-2")
		s.externalFileOrigins[0].Revision = 99
		s.projectOutputRevision = "rev-2"
	})
	childA = WithTeamProgressConfig(childA, "fedcba654321", OctoTeamPolicy{ProgressCard: false}, "beta")
	childA = WithRelayAuthCache(childA, testRelayAuthCache{id: "cache-2"})

	childB := withIMTurnState(parent, func(s *imTurnState) {
		s.fileRequest = true
	})

	pState := imTurnStateFromContext(parent)
	require.NotNil(t, pState)
	require.Equal(t, "parent-ctx", pState.executionContext)
	require.True(t, pState.saveOnly)
	require.True(t, pState.hasSaveOnly)
	require.False(t, pState.fileRequest)
	require.Equal(t, []string{"origin-1"}, pState.teamOutputOrigins)
	require.Equal(t, []externalFileOrigin{{Target: "t1", Revision: 1}}, pState.externalFileOrigins)
	require.Equal(t, "rev-1", pState.projectOutputRevision)

	pTeam, ok := TeamProgressConfigFromContext(parent)
	require.True(t, ok)
	require.Equal(t, "012345abcdef", pTeam.TaskID)
	require.Equal(t, []string{"alpha"}, pTeam.PlannedNames)

	pCache, ok := RelayAuthCacheFromContext(parent)
	require.True(t, ok)
	require.Equal(t, testRelayAuthCache{id: "cache-1"}, pCache)

	aState := imTurnStateFromContext(childA)
	require.Equal(t, "child-a", aState.executionContext)
	require.False(t, aState.saveOnly)
	require.True(t, aState.hasSaveOnly)
	require.Equal(t, []string{"mutated-a", "origin-2"}, aState.teamOutputOrigins)
	require.Equal(t, int64(99), aState.externalFileOrigins[0].Revision)
	require.Equal(t, "rev-2", aState.projectOutputRevision)

	aCache, ok := RelayAuthCacheFromContext(childA)
	require.True(t, ok)
	require.Equal(t, testRelayAuthCache{id: "cache-2"}, aCache)

	bState := imTurnStateFromContext(childB)
	require.True(t, bState.fileRequest)
	require.Equal(t, "parent-ctx", bState.executionContext)
	require.Equal(t, []string{"origin-1"}, bState.teamOutputOrigins)
	require.Equal(t, int64(1), bState.externalFileOrigins[0].Revision)

	// Nil cache and nil ctx handling.
	require.Nil(t, WithRelayAuthCache(nilCtx, testRelayAuthCache{id: "x"}))
	require.Equal(t, parent, WithRelayAuthCache(parent, nil))
	_, ok = RelayAuthCacheFromContext(nilCtx)
	require.False(t, ok)

	// Detached logger clones must NEVER inherit request-scoped imTurnState.
	cloned := logger.CloneContext(parent)
	require.Nil(t, imTurnStateFromContext(cloned))
	_, ok = RelayAuthCacheFromContext(cloned)
	require.False(t, ok)
}

func TestTurnPortAndOutputIsolation(t *testing.T) {
	b, i := &testOctoBusinessPort{}, &testOctoIntegrationPort{}
	parent := withOctoPorts(t.Context(), b, i)
	hashes := []string{"original"}
	parent = withOutputVerification(parent, &octoExecutionBinding{}, outputPointer{Message: "parent", Hashes: hashes})
	hashes[0] = "bad"
	detached := logger.CloneContext(types.WithIMAuthoritySnapshot(parent, types.IMAuthoritySnapshot{QueryKnowledgeBaseIDs: []string{"kb"}}))
	require.Nil(t, imTurnStateFromContext(detached))
	require.False(t, types.HasIMKnowledgeScope(detached))
	b2, i2 := &testOctoBusinessPort{}, &testOctoIntegrationPort{}
	child := withOctoBusinessPort(parent, b2)
	require.Same(t, i, octoIntegrationPortFromContext(child))
	child = withOctoIntegrationPort(child, i2)
	require.Same(t, b2, octoBusinessPortFromContext(child))
	require.Same(t, i2, octoIntegrationPortFromContext(child))
	selection := outputVerificationFromContext(child)
	selection.item.Message = "child"
	selection.item.Hashes[0] = "child"
	require.Same(t, b, octoBusinessPortFromContext(parent))
	require.Same(t, i, octoIntegrationPortFromContext(parent))
	require.Equal(t, "parent", outputVerificationFromContext(parent).item.Message)
	require.Equal(t, "original", outputVerificationFromContext(parent).item.Hashes[0])
	require.Same(t, parent, withOctoBusinessPort(parent, nil))
	require.Same(t, parent, withOctoIntegrationPort(parent, nil))
	var missing context.Context
	require.Nil(t, withOctoBusinessPort(missing, b))
	require.Nil(t, withOctoIntegrationPort(missing, i))
	require.Nil(t, octoBusinessPortFromContext(missing))
	require.Nil(t, octoIntegrationPortFromContext(missing))
}
