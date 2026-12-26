package service

import (
	"context"
	"errors"
	"testing"

	"github.com/Tencent/WeKnora/internal/logger"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
)

func TestServiceTurnStateCopyOnWriteIsolation(t *testing.T) {
	parent := context.Background()
	parent = withChildSource(parent, childSource{
		Agent:           &types.CustomAgent{ID: "parent-agent", TenantID: 7},
		ModelID:         "parent-model",
		SandboxConfigID: "sbx-parent",
	})
	parent = withChildSearchScope(parent, types.SearchTargets{
		{KnowledgeBaseID: "kb-1", TenantID: 7},
	})
	parent = WithIMProjectSourceEvidence(parent, IMProjectSourceEvidence{
		Originals: []types.KnowledgeOriginalRef{{KnowledgeID: "doc-1"}},
	})
	parent = withKnowledgeCleanup(parent, 7, map[string]string{"k1": "kb-1"})
	parent = withWorkspaceLanded(parent, 0)
	parent = withEvidenceRelease(parent, "")
	parent = withIMSandboxFreshTurn(parent, true)

	// Derived child A overrides scalar, bool, and map/slice-backed fields.
	childA := withChildSource(parent, childSource{
		Agent:           &types.CustomAgent{ID: "child-a", TenantID: 7},
		ModelID:         "child-a-model",
		SandboxConfigID: "sbx-a",
	})
	childA = withIMSandboxFreshTurn(childA, false)
	childA = withWorkspaceLanded(childA, 42)
	childA = withEvidenceRelease(childA, "rel-a")
	childA = withChildSearchScope(childA, nil)

	// Mutating childA's cloned maps/slices must not affect parent.
	stateA := serviceTurnStateFromContext(childA)
	require.NotNil(t, stateA)
	stateA.imProjectSourceEvidence.Originals[0].KnowledgeID = "mutated-doc"
	stateA.knowledgeCleanup.bindings["k1"] = "mutated-kb"

	// Derived sibling B overrides independently.
	childB := withIMSandboxConfigBaselineValue(parent, [32]byte{})
	childB = withIMSkillFingerprint(childB, [32]byte{9})

	// Parent retains its exact original values.
	pSrc, ok := childSourceFromContext(parent)
	require.True(t, ok)
	require.Equal(t, "parent-agent", pSrc.Agent.ID)
	require.True(t, IsIMSandboxFreshTurn(parent))

	pLanded, ok := workspaceLandedFromContext(parent)
	require.True(t, ok)
	require.Zero(t, pLanded)

	require.Equal(t, "", evidenceRelease(types.WithIMOriginals(parent, "should-not-override-empty")))

	pEv, ok := imProjectSourceEvidenceFromContext(parent)
	require.True(t, ok)
	require.Equal(t, "doc-1", pEv.Originals[0].KnowledgeID)

	pCleanup, ok := knowledgeCleanupFromContext(parent)
	require.True(t, ok)
	require.Equal(t, "kb-1", pCleanup.bindings["k1"])

	pScope, ok := childSearchScopeFromContext(parent)
	require.True(t, ok)
	require.Equal(t, uint64(7), pScope.owners["kb-1"])

	_, hasBaselineOnParent := imSandboxConfigBaselineFromContext(parent)
	require.False(t, hasBaselineOnParent)
	_, hasSkillsOnParent := imSkillFingerprintFromContext(parent)
	require.False(t, hasSkillsOnParent)

	// Child A sees its own overrides.
	aSrc, ok := childSourceFromContext(childA)
	require.True(t, ok)
	require.Equal(t, "child-a", aSrc.Agent.ID)
	require.False(t, IsIMSandboxFreshTurn(childA))
	aLanded, ok := workspaceLandedFromContext(childA)
	require.True(t, ok)
	require.Equal(t, int64(42), aLanded)
	require.Equal(t, "rel-a", evidenceRelease(childA))
	aScope, ok := childSearchScopeFromContext(childA)
	require.True(t, ok)
	require.Empty(t, aScope.owners)

	// Child B sees zero-value baseline with has=true and does not see childA overrides.
	bBaseline, ok := imSandboxConfigBaselineFromContext(childB)
	require.True(t, ok)
	require.Equal(t, [32]byte{}, bBaseline)
	bSkills, ok := imSkillFingerprintFromContext(childB)
	require.True(t, ok)
	require.Equal(t, [32]byte{9}, bSkills)
	require.True(t, IsIMSandboxFreshTurn(childB))
}

func TestServiceTurnStateProjectSourceCheckCompositionAndDetach(t *testing.T) {
	errFirst := errors.New("first check failed")
	errSecond := errors.New("second check failed")

	var calls []string
	base := WithIMProjectSourceCheck(context.Background(), func(context.Context) error {
		calls = append(calls, "first")
		return nil
	})
	child := WithIMProjectSourceCheck(base, func(context.Context) error {
		calls = append(calls, "second")
		return errSecond
	})

	require.NoError(t, CheckIMProjectSources(base))
	require.Equal(t, []string{"first"}, calls)

	calls = nil
	require.ErrorIs(t, CheckIMProjectSources(child), errSecond)
	require.Equal(t, []string{"first", "second"}, calls)

	// Failing parent short-circuits composed child check.
	failing := WithIMProjectSourceCheck(context.Background(), func(context.Context) error {
		return errFirst
	})
	composed := WithIMProjectSourceCheck(failing, func(context.Context) error {
		t.Fatal("second check must not run when first check fails")
		return nil
	})
	require.ErrorIs(t, CheckIMProjectSources(composed), errFirst)

	// logger.CloneContext must never carry serviceTurnState across detach.
	detached := logger.CloneContext(withAgentSandboxBlocked(withWorkspaceLanded(base, 99), true))
	require.Nil(t, serviceTurnStateFromContext(detached))
	_, hasLanded := workspaceLandedFromContext(detached)
	require.False(t, hasLanded)
	require.False(t, agentSandboxBlocked(detached))
}
