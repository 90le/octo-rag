package agent

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Tencent/WeKnora/internal/agent/collaboration"
	agenttools "github.com/Tencent/WeKnora/internal/agent/tools"
	"github.com/Tencent/WeKnora/internal/event"
	"github.com/Tencent/WeKnora/internal/models/chat"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
)

func TestFinishEvidenceDistinguishesRevocationFromProviderFailure(t *testing.T) {
	providerErr := errors.New("LLM 502")
	for _, tc := range []struct {
		name    string
		failure error
		revoke  string
	}{
		{"revoked", nil, "shared"},
		{"provider failure", providerErr, ""},
		{"cancelled", context.Canceled, ""},
		{"provider failure with revocation", providerErr, "shared"},
		{"sandbox denied", types.ErrIMSandboxDenied, "sandbox"},
		{"channel denied", collaboration.ErrScope, "channel"},
		{"membership lost", providerErr, "context"},
		{"paged source lost", context.Canceled, "page"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r, base := engineCollaboration(t)
			root, err := r.AcquireParent(t.Context(), base.Scope)
			require.NoError(t, err)
			ctx := types.WithPrincipal(types.WithExecutionTenant(t.Context(), root.Scope.TenantID),
				types.Principal{Type: types.PrincipalWebUser, ID: root.Scope.UserID})
			require.NoError(t, r.Configure(ctx, root.Scope, root.ParentOwner, nil))
			require.NoError(t, root.RememberEvidence(ctx, []collaboration.EvidenceVersion{{Library: "kb", Document: "doc", Chunk: "block", Version: "v1"}}))
			e, _ := newPageTestEngine(ctx, t, &mockChat{})
			e.SetCollaboration(root)
			require.NotEmpty(t, e.resultPages.store(agenttools.ToolSearchKnowledge, "preview", pageTestSource("preview").ResultSources))
			var contextChecks, pageChecks int
			e.SetContextGuard(func(call context.Context) error {
				contextChecks++
				require.NoError(t, call.Err())
				if tc.revoke == "context" {
					return errors.New("membership removed")
				}
				return nil
			})
			e.resultPages.current = func(call context.Context, refs []agenttools.ResultPageProof) bool {
				pageChecks++
				require.NoError(t, call.Err())
				return len(refs) == 1 && tc.revoke != "page"
			}
			checks := 0
			e.SetSharedEvidenceGuard(nil, func(call context.Context, refs []collaboration.EvidenceVersion) bool {
				checks++
				require.NoError(t, call.Err())
				return len(refs) == 1 && (checks == 1 || tc.revoke != "shared")
			})
			require.NoError(t, e.checkSharedEvidence(ctx))
			state := &types.AgentState{
				IsComplete: true, FinalAnswer: "answer",
				KnowledgeRefs:        []*types.SearchResult{{Content: "source"}},
				RoundSteps:           []types.AgentStep{{Thought: "step"}},
				PendingSteerMessages: []string{"pending"},
			}
			e.progress.collaborationDeliveries = []CollaborationDelivery{{Events: []collaboration.Event{{
				Kind: "succeeded", Content: `{"session_id":"child","result":{"artifacts":[{"url":"resource://report"}]}}`,
			}}}}
			require.Len(t, e.collaborationArtifacts(), 1)
			var terminal event.AgentCompleteData
			e.eventBus.On(event.EventAgentComplete, func(_ context.Context, evt event.Event) error {
				terminal = evt.Data.(event.AgentCompleteData)
				return nil
			})
			if tc.failure == context.Canceled || (tc.failure != nil && tc.revoke == "shared") {
				var cancel context.CancelFunc
				ctx, cancel = context.WithCancel(ctx)
				cancel()
			}
			err = e.finishEvidence(ctx, state, tc.failure)
			if tc.failure == nil {
				require.ErrorIs(t, err, errSharedEvidence)
			} else {
				require.ErrorIs(t, err, tc.failure)
			}
			e.emitCompletionEvent(ctx, state, "s", "msg", time.Now(), err)
			if tc.revoke != "" {
				require.False(t, state.IsComplete)
				require.Empty(t, state.FinalAnswer)
				require.Empty(t, state.RoundSteps)
				require.Empty(t, state.KnowledgeRefs)
				require.Empty(t, e.collaborationArtifacts())
				require.True(t, terminal.NoFiles)
				require.Empty(t, terminal.Artifacts)
				require.Empty(t, terminal.AgentSteps)
				require.Empty(t, terminal.KnowledgeRefs)
				require.Empty(t, terminal.FinalAnswer)
			} else {
				require.Equal(t, "answer", state.FinalAnswer)
				require.Len(t, state.RoundSteps, 1)
				require.NotEmpty(t, terminal.AgentSteps)
				require.Equal(t, "step", terminal.AgentSteps.([]types.AgentStep)[0].Thought)
			}
			require.Equal(t, 2, checks)
			require.Equal(t, 1, contextChecks)
			require.Equal(t, 1, pageChecks)
		})
	}
}

func TestAuthorityRevocationSurvivesSuccessfulFinalRecheck(t *testing.T) {
	ctx := t.Context()
	e := newTestEngine(t, &mockChat{})
	denied := errors.New("membership removed")
	e.SetContextGuard(func(context.Context) error { return denied })
	require.ErrorIs(t, e.recheckContext(ctx), denied)
	e.SetContextGuard(func(context.Context) error { return nil })
	state := &types.AgentState{FinalAnswer: "answer", RoundSteps: []types.AgentStep{{Thought: "step"}}}
	require.ErrorIs(t, e.finishEvidence(ctx, state, denied), denied)
	require.Empty(t, state.FinalAnswer)
	require.Empty(t, state.RoundSteps)
}

func TestSharedEvidenceWorkerResultRejectedBeforeSummaryOrDelivery(t *testing.T) {
	r, base := engineCollaboration(t)
	root, err := r.AcquireParent(t.Context(), base.Scope)
	require.NoError(t, err)
	ctx, stop := root.Start(t.Context())
	defer stop()
	require.NoError(t, r.Configure(ctx, root.Scope, root.ParentOwner, nil))
	r.Run = func(call context.Context, w collaboration.Work) (collaboration.Result, error) {
		child := &collaboration.Binding{Runtime: r, Scope: w.Scope, Child: &w}
		b, generation := collaboration.EvidenceBinding(collaboration.WithBinding(call, child))
		if b != child || generation != root.ParentOwner {
			return collaboration.Result{}, collaboration.ErrScope
		}
		refs := []collaboration.EvidenceVersion{{Library: "kb", Document: "doc", Chunk: "block", Version: "v1"}}
		if err := child.RememberEvidence(call, refs); err != nil {
			return collaboration.Result{}, err
		}
		return collaboration.Result{Answer: "private result"}, nil
	}
	_, err = r.Spawn(ctx, root.Scope, "spawn", "research", "a", "{}", "review")
	require.NoError(t, err)
	r.Tick(t.Context())
	require.Eventually(t, func() bool {
		g, err := r.Store.Read(ctx, root.Scope)
		return err == nil && len(g.SharedEvidence) == 1 && g.Members[0].Runs[0].State == "succeeded"
	}, 5*time.Second, 10*time.Millisecond)
	model := &mockChat{}
	e := newTestEngine(t, model)
	e.toolRegistry = agenttools.NewToolRegistry()
	e.SetCollaboration(root)
	version := "v1"
	e.SetSharedEvidenceGuard(nil, func(_ context.Context, refs []collaboration.EvidenceVersion) bool {
		return len(refs) == 1 && refs[0].Member != "" && refs[0].Version == version
	})
	require.NoError(t, e.recheckContext(ctx))
	version = "v2"
	messages := []chat.Message{{Role: "assistant", Content: "private result"}}
	_, _, err = e.startModelStream(ctx, messages, nil)
	require.ErrorIs(t, err, errSharedEvidence)
	_, err = e.summaryModel().ChatStream(ctx, messages, &chat.ChatOptions{})
	require.ErrorIs(t, err, errSharedEvidence)
	require.Zero(t, model.callCount)
	_, err = e.executeCheckpointed(ctx, "id", "deliver", nil)
	require.ErrorIs(t, err, errSharedEvidence)
	state := &types.AgentState{IsComplete: true, FinalAnswer: "private answer", KnowledgeRefs: []*types.SearchResult{{Content: "private"}}, RoundSteps: []types.AgentStep{{Thought: "private"}}}
	require.ErrorIs(t, e.finishEvidence(ctx, state, nil), errSharedEvidence)
	require.False(t, state.IsComplete)
	require.Empty(t, state.RoundSteps)
	require.Empty(t, state.KnowledgeRefs)
	require.Empty(t, state.FinalAnswer)
}

func TestSharedEvidenceRevokedDuringModelResponse(t *testing.T) {
	for _, name := range []string{"current", "revoked"} {
		t.Run(name, func(t *testing.T) {
			r, base := engineCollaboration(t)
			root, err := r.AcquireParent(t.Context(), base.Scope)
			require.NoError(t, err)
			require.NoError(t, r.Configure(t.Context(), root.Scope, root.ParentOwner, nil))
			require.NoError(t, root.RememberEvidence(t.Context(), []collaboration.EvidenceVersion{{Library: "kb", Document: "doc", Chunk: "block", Version: "v1"}}))
			model := &mockChat{responses: []mockResponse{{chunks: []types.StreamResponse{
				{ResponseType: types.ResponseTypeAnswer, Content: "secret"},
				{ResponseType: types.ResponseTypeAnswer, Content: "-derived", Done: true, FinishReason: "stop"},
			}}}}
			e := newTestEngine(t, model)
			e.toolRegistry = agenttools.NewToolRegistry()
			e.SetCollaboration(root)
			var revoked atomic.Bool
			e.SetSharedEvidenceGuard(nil, func(_ context.Context, _ []collaboration.EvidenceVersion) bool {
				model.mu.Lock()
				defer model.mu.Unlock()
				return !revoked.Load() && (name == "current" || model.callCount == 0)
			})
			var stream string
			var terminal event.AgentCompleteData
			e.eventBus.On(event.EventAgentFinalAnswer, func(_ context.Context, evt event.Event) error {
				stream += evt.Data.(event.AgentFinalAnswerData).Content
				return nil
			})
			e.eventBus.On(event.EventAgentComplete, func(_ context.Context, evt event.Event) error {
				terminal = evt.Data.(event.AgentCompleteData)
				return nil
			})
			ctx := types.WithPrincipal(types.WithExecutionTenant(t.Context(), root.Scope.TenantID), types.Principal{Type: types.PrincipalWebUser, ID: root.Scope.UserID})
			_, err = e.Execute(ctx, root.Scope.SessionID, root.Scope.ID, "review", nil)
			require.Equal(t, 1, model.callCount)
			if name == "current" {
				require.NoError(t, err)
				require.Equal(t, "secret-derived", stream)
				require.Equal(t, "secret-derived", terminal.FinalAnswer)
				require.True(t, terminal.RequiresEvidence)
				require.NotNil(t, terminal.RecheckEvidence)
				require.NoError(t, terminal.RecheckEvidence(ctx))
				require.ErrorIs(t, terminal.RecheckEvidence(t.Context()), errSharedEvidence)
				require.ErrorIs(t, terminal.RecheckEvidence(types.WithPrincipal(ctx, types.Principal{Type: types.PrincipalWebUser, ID: "other"})), errSharedEvidence)
				revoked.Store(true)
				require.ErrorIs(t, terminal.RecheckEvidence(ctx), errSharedEvidence)
			} else {
				require.ErrorIs(t, err, errSharedEvidence)
				require.Empty(t, stream)
				require.Empty(t, terminal.FinalAnswer)
				require.True(t, terminal.NoFiles)
				require.Empty(t, terminal.Artifacts)
				require.Empty(t, terminal.AgentSteps)
			}
		})
	}
}

func TestSharedEvidenceWorkersKeepTheirOwnTargetsAndActiveSourcesFailClosed(t *testing.T) {
	r, base := engineCollaboration(t)
	root, err := r.AcquireParent(t.Context(), base.Scope)
	require.NoError(t, err)
	ctx, stop := root.Start(t.Context())
	defer stop()
	require.NoError(t, r.Configure(ctx, root.Scope, root.ParentOwner, nil))
	_, err = r.Spawn(ctx, root.Scope, "secret", "alpha", "a", "{}", "read secret")
	require.NoError(t, err)
	_, err = r.Spawn(ctx, root.Scope, "public", "beta", "b", "{}", "read public")
	require.NoError(t, err)
	group, err := r.Store.Read(ctx, root.Scope)
	require.NoError(t, err)
	require.Len(t, group.Members, 2)
	alpha, beta := group.Members[0], group.Members[1]
	require.NotEmpty(t, alpha.Runs)
	require.NotEmpty(t, beta.Runs)
	alphaRun, betaRun := alpha.Runs[0].ID, beta.Runs[0].ID
	require.NoError(t, r.Store.Change(ctx, root.Scope, func(g *collaboration.Group) error {
		g.SharedEvidence = map[string]collaboration.EvidenceVersion{
			"parent:secret":      {Library: "secret", Document: "parent-doc", Chunk: "parent-chunk", Version: "v0"},
			alpha.ID + ":secret": {Library: "secret", Document: "secret-doc", Chunk: "secret-chunk", Version: "v1", Member: alpha.ID},
			beta.ID + ":public":  {Library: "public", Document: "public-doc", Chunk: "public-chunk", Version: "v2", Member: beta.ID},
		}
		return nil
	}))
	group, err = r.Store.Read(ctx, root.Scope)
	require.NoError(t, err)
	betaWork := collaboration.Work{Scope: root.Scope, Member: *group.Members[1], Run: *group.Members[1].Runs[0]}
	betaBinding := &collaboration.Binding{Runtime: r, Scope: root.Scope, Child: &betaWork}
	var betaSeen []collaboration.EvidenceVersion
	betaEngine := newTestEngine(t, nil)
	betaEngine.SetSharedEvidenceGuard(betaBinding, func(_ context.Context, refs []collaboration.EvidenceVersion) bool {
		betaSeen = append([]collaboration.EvidenceVersion(nil), refs...)
		return len(refs) == 1 && refs[0].Library == "public" && refs[0].Chunk == "public-chunk"
	})
	require.NoError(t, betaEngine.checkSharedEvidence(ctx), "parent secret evidence must not pollute a public-only worker")
	require.Len(t, betaSeen, 1)
	require.True(t, betaEngine.sharedEvidenceActive.Load())

	alphaWork := collaboration.Work{Scope: root.Scope, Member: *group.Members[0], Run: *group.Members[0].Runs[0]}
	alphaBinding := &collaboration.Binding{Runtime: r, Scope: root.Scope, Child: &alphaWork}
	alphaEngine := newTestEngine(t, nil)
	alphaEngine.SetSharedEvidenceGuard(alphaBinding, func(_ context.Context, refs []collaboration.EvidenceVersion) bool {
		return len(refs) == 1 && refs[0].Library == "secret" && refs[0].Chunk == "secret-chunk"
	})
	require.NoError(t, alphaEngine.checkSharedEvidence(ctx))

	require.NoError(t, r.Store.Change(ctx, root.Scope, func(g *collaboration.Group) error {
		for i := range g.Members {
			if g.Members[i].ID == beta.ID && len(g.Members[i].Runs) > 0 &&
				g.Members[i].Runs[len(g.Members[i].Runs)-1].ID == betaRun {
				g.Members[i].Runs[len(g.Members[i].Runs)-1].InputRuns = []string{alphaRun}
			}
		}
		return nil
	}))
	require.ErrorIs(t, betaEngine.checkSharedEvidence(ctx), errSharedEvidence,
		"explicitly inherited secret evidence must be checked against the receiving worker's guard")

	require.NoError(t, r.Store.Change(ctx, root.Scope, func(g *collaboration.Group) error {
		g.SharedEvidence = nil
		return nil
	}))
	require.ErrorIs(t, alphaEngine.checkSharedEvidence(ctx), errSharedEvidence,
		"an engine that previously relied on evidence must fail closed when its source set disappears")
}

func TestCompletionEventReportsSharedWikiEvidenceToRecorder(t *testing.T) {
	r, base := engineCollaboration(t)
	root, err := r.AcquireParent(t.Context(), base.Scope)
	require.NoError(t, err)
	require.NoError(t, r.Configure(t.Context(), root.Scope, root.ParentOwner, nil))
	digest := types.WikiContentDigest("wiki body")
	require.NoError(t, root.RememberEvidence(t.Context(), []collaboration.EvidenceVersion{{
		Library: "kb", WikiSlug: "guide", Version: "3", Digest: digest,
	}}))

	model := &mockChat{responses: []mockResponse{{chunks: []types.StreamResponse{{
		ResponseType: types.ResponseTypeAnswer, Content: "done", Done: true, FinishReason: "stop",
	}}}}}
	engine := newTestEngine(t, model)
	engine.toolRegistry = agenttools.NewToolRegistry()
	engine.SetCollaboration(root)
	engine.SetSharedEvidenceGuard(nil, func(_ context.Context, refs []collaboration.EvidenceVersion) bool {
		return len(refs) == 1 && refs[0].WikiOnly() && refs[0].WikiSlug == "guide"
	})
	var recorded []types.WikiReadEvidence
	engine.SetWikiEvidenceRecorder(func(_ context.Context, evidence []types.WikiReadEvidence) {
		recorded = append(recorded, evidence...)
	})
	ctx := types.WithPrincipal(
		types.WithExecutionTenant(t.Context(), root.Scope.TenantID),
		types.Principal{Type: types.PrincipalWebUser, ID: root.Scope.UserID},
	)
	_, err = engine.Execute(ctx, root.Scope.SessionID, root.Scope.ID, "summarize wiki", nil)
	require.NoError(t, err)
	require.Contains(t, recorded, types.WikiReadEvidence{
		KnowledgeBaseID: "kb", Slug: "guide", Version: 3, ContentDigest: digest,
	})
}

func TestCompletionEventReportsSharedDocumentEvidenceToRecorder(t *testing.T) {
	r, base := engineCollaboration(t)
	root, err := r.AcquireParent(t.Context(), base.Scope)
	require.NoError(t, err)
	require.NoError(t, r.Configure(t.Context(), root.Scope, root.ParentOwner, nil))
	digest := "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	require.NoError(t, root.RememberEvidence(t.Context(), []collaboration.EvidenceVersion{{
		Library: "kb", Document: "pdf-doc", Version: "fingerprint-v1", Digest: digest, Pages: "1,3",
	}}))

	model := &mockChat{responses: []mockResponse{{chunks: []types.StreamResponse{{
		ResponseType: types.ResponseTypeAnswer, Content: "done", Done: true, FinishReason: "stop",
	}}}}}
	engine := newTestEngine(t, model)
	engine.toolRegistry = agenttools.NewToolRegistry()
	engine.SetCollaboration(root)
	engine.SetSharedEvidenceGuard(nil, func(_ context.Context, refs []collaboration.EvidenceVersion) bool {
		return len(refs) == 1 && refs[0].DocumentOnly() && refs[0].Pages == "1,3"
	})
	var recorded []types.DocumentReadEvidence
	engine.SetDocumentEvidenceRecorder(func(_ context.Context, evidence []types.DocumentReadEvidence) {
		recorded = append(recorded, evidence...)
	})
	ctx := types.WithPrincipal(
		types.WithExecutionTenant(t.Context(), root.Scope.TenantID),
		types.Principal{Type: types.PrincipalWebUser, ID: root.Scope.UserID},
	)
	_, err = engine.Execute(ctx, root.Scope.SessionID, root.Scope.ID, "summarize pdf", nil)
	require.NoError(t, err)
	require.Contains(t, recorded, types.DocumentReadEvidence{
		KnowledgeBaseID: "kb", KnowledgeID: "pdf-doc", Version: "fingerprint-v1",
		Digest: digest, Pages: "1,3",
	})
}
