package service

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Tencent/WeKnora/internal/agent"
	"github.com/Tencent/WeKnora/internal/models/chat"
	"github.com/Tencent/WeKnora/internal/sandbox"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"github.com/stretchr/testify/require"
)

type setupModelService struct {
	interfaces.ModelService
	loads int
}

func (m *setupModelService) chatModelWithInfo(context.Context, string) (chat.Chat, *types.Model, error) {
	m.loads++
	return &fakeAgentChatModel{}, &types.Model{Status: types.ModelStatusActive, Parameters: types.ModelParameters{SupportsVision: true, ContextWindow: 32768}}, nil
}

func TestTurnSetupUsesSingleModelReadAndSkipsVLMForActualVisionModel(t *testing.T) {
	models := &setupModelService{}
	s := &sessionService{modelService: models}
	req := &types.QARequest{ImageURLs: []string{"data:image/png;base64,AA=="}}
	n := 0
	ctx := WithAgentImageAnalysis(t.Context(), req, func() string { n++; return "image description" })
	_, row, err := s.agentChatModel(ctx, "selected")
	require.NoError(t, err)
	require.Equal(t, 1, models.loads)
	require.True(t, row.Parameters.SupportsVision)
	analyzeAgentImages(ctx, req, row.Parameters.SupportsVision)
	_, _, images := buildAgentModelInput(ctx, req, true, nil)
	require.Equal(t, req.ImageURLs, images)
	analyzeAgentImages(ctx, &types.QARequest{}, false)
	require.Zero(t, n)
	analyzeAgentImages(ctx, req, false)
	require.Equal(t, 1, n)
	require.Equal(t, "image description", req.ImageDescription)
}

type setupResolver struct {
	calls   int
	layouts int
	pinTestManager
}

func (r *setupResolver) Resolve(context.Context, uint64, string) (sandbox.Manager, error) {
	r.calls++
	return r, nil
}

func (r *setupResolver) SessionWorkspaceLayout(context.Context, string) (sandbox.WorkspaceLayout, error) {
	r.layouts++
	return sandbox.RemoteWorkspaceLayout(), nil
}

func TestTurnSetupSharesManagerPinAndLayoutOnlyWithinTurn(t *testing.T) {
	resolver := &setupResolver{pinTestManager: pinTestManager{typ: sandbox.SandboxTypeDocker}}
	s := &agentService{sandboxResolver: resolver}
	cfg := &types.AgentConfig{SandboxConfigID: "cfg"}
	ctx := types.WithExecutionTenant(t.Context(), 7)
	staged := s.prepareAgentSandbox(ctx, "session", cfg)
	require.NoError(t, staged.err)
	setup := s.engineSandboxContext(context.WithValue(ctx, agentSetupSandboxKey{}, staged), "session", cfg)
	for range 4 {
		manager, pin, err := s.registrationSandbox(setup, "session", cfg)
		require.NoError(t, err)
		require.Same(t, resolver, manager)
		require.Equal(t, SandboxPin{ConfigID: "cfg", TenantID: 7}, pin)
		require.True(t, s.lookupSessionWorkspaceLayout(setup, "session", cfg).HasRoot())
	}
	require.Equal(t, 1, resolver.calls)
	require.Equal(t, 1, resolver.layouts)
	require.Nil(t, s.setupSandbox(ctx, "session", "cfg", false))
	require.Nil(t, s.setupSandbox(setup, "other", "cfg", false))
	require.Nil(t, s.setupSandbox(setup, "session", "other", false))
	require.Nil(t, s.setupSandbox(setup, "session", "cfg", true))
	require.Nil(t, s.setupSandbox(types.WithExecutionTenant(setup, 8), "session", "cfg", false))
	blocked := types.WithPrincipalAuthSource(setup, types.AuthSourceEmbed)
	require.Nil(t, s.setupSandbox(blocked, "session", "cfg", false))
	s.sandboxPolicy = scriptsDisabledPolicy{}
	revoked := s.engineSandboxContext(setup, "session", cfg)
	manager, err := s.resolveWorkspaceSandbox(revoked, "session", cfg)
	require.NoError(t, err)
	require.Nil(t, manager)
}

type setupKnowledge struct {
	interfaces.KnowledgeService
	entered  chan string
	release  chan struct{}
	faqCalls atomic.Int32
}

func (k *setupKnowledge) ListPagedKnowledgeByKnowledgeBaseID(ctx context.Context, kbID string, page *types.Pagination, _ types.KnowledgeListFilter) (*types.PageResult, error) {
	k.entered <- kbID
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-k.release:
	}
	return types.NewPageResult(1, page, []*types.Knowledge{}), nil
}

func (k *setupKnowledge) ListFAQEntries(_ context.Context, _ string, p *types.Pagination, _ []string, _ int64, _ string, _ string, _ string, _ *bool) (*types.PageResult, error) {
	k.faqCalls.Add(1)
	return types.NewPageResult(0, p, []*types.FAQEntry{}), nil
}

func TestTurnSetupListsInParallelInRequestOrderAndSkipsEmptyFAQFallback(t *testing.T) {
	k := &setupKnowledge{entered: make(chan string, 8), release: make(chan struct{})}
	s := &agentService{knowledgeService: k}
	ids := []string{"a", "b", "c", "d", "e", "faq"}
	snap := &agentKnowledgeBaseSnapshot{byID: map[string]*types.KnowledgeBase{}}
	for _, id := range ids {
		snap.byID[id] = &types.KnowledgeBase{ID: id}
	}
	snap.byID["faq"].Type = types.KnowledgeBaseTypeFAQ
	type outcome struct {
		infos []*agent.KnowledgeBaseInfo
		err   error
	}
	got := make(chan outcome, 1)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	go func() { infos, err := s.getKnowledgeBaseInfos(ctx, ids, nil, snap); got <- outcome{infos, err} }()
	for range 4 {
		select {
		case <-k.entered:
		case <-ctx.Done():
			t.Fatal("did not start four concurrent lookups")
		}
	}
	require.Empty(t, k.entered)
	close(k.release)
	result := <-got
	require.NoError(t, result.err)
	require.Len(t, result.infos, len(ids))
	for i, id := range ids {
		require.Equal(t, id, result.infos[i].ID)
	}
	require.EqualValues(t, 1, k.faqCalls.Load())
	require.Len(t, k.entered, 1, "an empty FAQ must not trigger a document lookup")
	cancel()
	_, err := s.getKnowledgeBaseInfos(ctx, ids, nil, snap)
	require.ErrorIs(t, err, context.Canceled)
}

type setupIssueReader struct {
	interfaces.WikiPageService
	ids []string
}

func (r *setupIssueReader) ListIssuesByIDs(_ context.Context, kb string, ids []string) ([]*types.WikiPageIssue, error) {
	r.ids = ids
	return []*types.WikiPageIssue{{ID: "1", KnowledgeBaseID: kb}, {ID: "2", KnowledgeBaseID: "other"}, {ID: "3", KnowledgeBaseID: kb}}, nil
}

func TestTurnSetupScopesIssueBatchAndKeepsOrder(t *testing.T) {
	reader := &setupIssueReader{}
	s := &agentService{wikiPageService: reader}
	ids := []string{"3", "2", "1"}
	got := s.pageContextIssues(t.Context(), "kb", ids)
	require.Equal(t, ids, reader.ids)
	require.Len(t, got, 2)
	require.Equal(t, "3", got[0].ID)
	require.Equal(t, "1", got[1].ID)
}
