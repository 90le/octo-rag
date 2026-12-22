package collaboration

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestEvidenceDoesNotCarryResultsIntoSuccessor(t *testing.T) {
	store, scope := testStore(t)
	ctx := t.Context()
	r := New(store, nil)
	root, err := r.AcquireParent(ctx, scope)
	require.NoError(t, err)
	refs := []EvidenceVersion{{Library: "kb", Document: "doc", Chunk: "text", Version: "first"}}
	require.NoError(t, root.RememberEvidence(ctx, refs))
	refs[0].Version = "different"
	require.ErrorIs(t, root.RememberEvidence(ctx, refs), ErrScope)
	stored, err := root.EvidenceSources(ctx)
	require.NoError(t, err)
	require.Len(t, stored, 1)
	require.Equal(t, "first", stored[0].Version)
	_, err = r.Spawn(root.Context(ctx), scope, "spawn", "research", "a", "{}", "private query")
	require.NoError(t, err)
	require.NoError(t, store.Change(root.Context(ctx), scope, func(g *Group) error {
		m := g.Members[0]
		v := current(m)
		v.State = "succeeded"
		v.Result = Result{Answer: "private conclusion", Evidence: "private evidence"}
		publish(g, m, v)
		return nil
	}))
	g := read(t, store, scope)
	finished, err := r.Finish(root.Context(ctx), scope, g.NextSequence)
	require.NoError(t, err)
	require.True(t, finished)
	next := scope
	next.ID = "next"
	successor, err := r.AcquireParent(ctx, next)
	require.NoError(t, err)
	g = read(t, store, successor.Scope)
	require.Len(t, g.Members, 1)
	v := current(g.Members[0])
	require.True(t, v.Inherited)
	require.Empty(t, v.Result)
	require.Empty(t, v.Query)
	require.Empty(t, g.SharedEvidence)
}
