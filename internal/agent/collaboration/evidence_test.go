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

func TestEvidenceWorkerIgnoresSiblingProgressAndFollowsRecordedInputs(t *testing.T) {
	store, scope := testStore(t)
	ctx := t.Context()
	r := New(store, nil)
	root, err := r.AcquireParent(ctx, scope)
	require.NoError(t, err)
	_, err = r.Spawn(ctx, root.Scope, "first", "alpha", "a", "{}", "read secret")
	require.NoError(t, err)
	_, err = r.Spawn(ctx, root.Scope, "second", "beta", "b", "{}", "read public")
	require.NoError(t, err)
	require.NoError(t, store.Change(ctx, scope, func(g *Group) error {
		alpha, beta := g.Members[0], g.Members[1]
		alphaRun, betaRun := current(alpha).ID, current(beta).ID
		g.Events = append(g.Events, Event{Sequence: g.NextSequence, From: alpha.Name, RunID: alphaRun, Kind: "message", Content: "progress"})
		g.SharedEvidence = map[string]EvidenceVersion{
			":parent":            {Library: "kb", Document: "parent", Chunk: "parent-chunk", Version: "v-parent"},
			alpha.ID + ":secret": {Library: "kb", Document: "secret", Chunk: "secret-chunk", Version: "v-secret", Member: alpha.ID},
			beta.ID + ":public":  {Library: "kb", Document: "public", Chunk: "public-chunk", Version: "v-public", Member: beta.ID},
		}
		if betaRun == "" {
			return ErrScope
		}
		return nil
	}))
	g := read(t, store, scope)
	betaWork := Work{Scope: scope, Member: *g.Members[1], Run: *g.Members[1].Runs[0]}
	binding := &Binding{Runtime: r, Scope: scope, Child: &betaWork}
	refs, err := binding.EvidenceSources(ctx)
	require.NoError(t, err)
	chunks := make(map[string]bool, len(refs))
	for _, ref := range refs {
		chunks[ref.Chunk] = true
	}
	require.False(t, chunks["parent-chunk"], "parent's own evidence stays at the parent aggregation boundary")
	require.True(t, chunks["public-chunk"], "member keeps its own evidence")
	require.False(t, chunks["secret-chunk"], "a sibling progress message is not a worker input")
	require.NotContains(t, chunks, "secret-chunk")
	parentRefs, err := root.EvidenceSources(ctx)
	require.NoError(t, err)
	require.Len(t, parentRefs, 3, "parent aggregation still sees its own and each member's evidence")

	alphaRun := g.Members[0].Runs[0].ID
	require.NoError(t, store.Change(ctx, scope, func(g *Group) error {
		current(g.Members[1]).InputRuns = []string{alphaRun}
		return nil
	}))
	refs, err = binding.EvidenceSources(ctx)
	require.NoError(t, err)
	chunks = make(map[string]bool, len(refs))
	for _, ref := range refs {
		chunks[ref.Chunk] = true
	}
	require.True(t, chunks["secret-chunk"], "an explicitly recorded input must propagate its evidence")
	require.False(t, chunks["parent-chunk"], "explicit dependencies do not broaden to parent evidence")
}

func TestEvidenceDocumentVersionUsesDocumentKey(t *testing.T) {
	store, scope := testStore(t)
	ctx := t.Context()
	r := New(store, nil)
	root, err := r.AcquireParent(ctx, scope)
	require.NoError(t, err)
	digest := "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	source := EvidenceVersion{
		Library: "kb", Document: "pdf", Version: "fingerprint", Digest: digest,
		Pages: "1,2", Release: "release", Scoped: true,
	}
	require.True(t, source.DocumentOnly())
	require.NoError(t, root.RememberEvidence(ctx, []EvidenceVersion{source}))
	changed := source
	changed.Digest = "fedcba9876543210fedcba9876543210fedcba9876543210fedcba9876543210"
	require.ErrorIs(t, root.RememberEvidence(ctx, []EvidenceVersion{changed}), ErrScope)
	missingDigest := source
	missingDigest.Digest = ""
	require.ErrorIs(t, root.RememberEvidence(ctx, []EvidenceVersion{missingDigest}), ErrScope)
	missingPages := source
	missingPages.Pages = ""
	require.ErrorIs(t, root.RememberEvidence(ctx, []EvidenceVersion{missingPages}), ErrScope)
	morePages := source
	morePages.Pages = "2,4"
	require.NoError(t, root.RememberEvidence(ctx, []EvidenceVersion{morePages}))
	stored, err := root.EvidenceSources(ctx)
	require.NoError(t, err)
	require.Len(t, stored, 1)
	require.True(t, stored[0].DocumentOnly())
	require.Equal(t, digest, stored[0].Digest)
	require.Equal(t, "1,2,4", stored[0].Pages)
}

func TestEvidenceWikiVersionUsesLibraryAndSlugKey(t *testing.T) {
	store, scope := testStore(t)
	ctx := t.Context()
	r := New(store, nil)
	root, err := r.AcquireParent(ctx, scope)
	require.NoError(t, err)
	digest := "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	source := EvidenceVersion{
		Library: "kb", WikiSlug: "guide", Version: "3", Digest: digest,
		Release: "release", Scoped: true,
	}
	require.True(t, source.WikiOnly())
	require.False(t, source.DocumentOnly())
	require.NoError(t, root.RememberEvidence(ctx, []EvidenceVersion{source}))
	changed := source
	changed.Version = "4"
	require.ErrorIs(t, root.RememberEvidence(ctx, []EvidenceVersion{changed}), ErrScope)
	missingDigest := source
	missingDigest.Digest = ""
	require.ErrorIs(t, root.RememberEvidence(ctx, []EvidenceVersion{missingDigest}), ErrScope)
	stored, err := root.EvidenceSources(ctx)
	require.NoError(t, err)
	require.Len(t, stored, 1)
	require.True(t, stored[0].WikiOnly())
	require.Equal(t, "guide", stored[0].WikiSlug)
	require.Equal(t, digest, stored[0].Digest)
}
