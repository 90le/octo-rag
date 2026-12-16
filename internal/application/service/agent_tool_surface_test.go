package service

import (
	"context"
	"testing"

	"github.com/Tencent/WeKnora/internal/agent/tools"
	"github.com/Tencent/WeKnora/internal/datasource"
	"github.com/Tencent/WeKnora/internal/octobusiness"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

func newOctoToolSurfaceService(t *testing.T, kb *types.KnowledgeBase) *agentService {
	t.Helper()
	svc := newToolSurfaceService(kb)
	ext, err := NewOctoAgentToolExtensions(&gorm.DB{}, svc.knowledgeBaseService, svc.knowledgeService, datasource.NewConnectorRegistry())
	require.NoError(t, err)
	decorated, err := WithAgentToolExtensions(svc, ext)
	require.NoError(t, err)
	require.Same(t, svc, decorated)
	return svc
}

func TestRegisterMarkdownToolRequiresAdmittedNativeSink(t *testing.T) {
	kb := &types.KnowledgeBase{ID: "kb"}
	svc := newOctoToolSurfaceService(t, kb)
	registry := tools.NewToolRegistry()
	require.NoError(t, svc.registerTools(t.Context(), registry, toolSurfaceConfig(), nil, nil, "session", nil))
	require.NotContains(t, registry.ListTools(), "deliver_text_file")
	require.NotContains(t, registry.ListTools(), "octo_send_markdown")
	require.NotContains(t, registry.ListTools(), octobusiness.ToolReport)
	ctx := octobusiness.WithFileDeliverySink(t.Context(), func(context.Context, *octobusiness.ReportArtifact) error {
		return nil
	}, func(context.Context) error { return nil })
	registry = tools.NewToolRegistry()
	require.NoError(t, svc.registerTools(ctx, registry, toolSurfaceConfig(), nil, nil, "session", nil))
	require.Contains(t, registry.ListTools(), "deliver_text_file")
	_, err := registry.GetTool("octo_send_markdown")
	require.NoError(t, err, "old saved tool calls remain resolvable")
	var offered []string
	for _, definition := range registry.GetModelFunctionDefinitions() {
		require.NotEqual(t, "octo_send_markdown", definition.Name, "legacy alias must not clutter the model's tools")
		offered = append(offered, definition.Name)
	}
	require.Equal(t, 1, countName(offered, "deliver_text_file"))
}

type toolSurfaceKBService struct {
	fakeAgentKnowledgeBaseService
}

func (s *toolSurfaceKBService) GetKnowledgeBaseByIDOnly(context.Context, string) (*types.KnowledgeBase, error) {
	return s.kb, nil
}

func (s *toolSurfaceKBService) GetKnowledgeBasesByIDsOnly(
	context.Context, []string,
) ([]*types.KnowledgeBase, error) {
	if s.kb == nil {
		return nil, nil
	}
	return []*types.KnowledgeBase{s.kb}, nil
}

func newToolSurfaceService(kb *types.KnowledgeBase) *agentService {
	return &agentService{
		knowledgeBaseService: &toolSurfaceKBService{fakeAgentKnowledgeBaseService{kb: kb}},
		knowledgeService:     &fakeAgentKnowledgeService{},
	}
}

func toolSurfaceConfig(allowed ...string) *types.AgentConfig {
	return &types.AgentConfig{
		KnowledgeBases: []string{"kb"},
		SearchTargets: types.SearchTargets{&types.SearchTarget{
			Type: types.SearchTargetTypeKnowledgeBase, KnowledgeBaseID: "kb", TenantID: 7,
		}},
		AllowedTools: allowed,
	}
}

// A stored allowlist that still names the retired retrieval tools registers
// their successors, so agents saved before the consolidation keep working
// without a data migration.
func TestRegisterToolsMapsRetiredRetrievalToolsToSuccessors(t *testing.T) {
	kb := &types.KnowledgeBase{ID: "kb"}
	kb.IndexingStrategy.VectorEnabled = true
	svc := newToolSurfaceService(kb)
	registry := tools.NewToolRegistry()
	cfg := toolSurfaceConfig(
		tools.LegacyToolKnowledgeSearch, tools.LegacyToolGrepChunks,
		tools.LegacyToolListKnowledgeChunks, tools.LegacyToolGetDocumentInfo,
		tools.LegacyToolWikiReadSourceDoc, tools.ToolThinking,
	)
	require.NoError(t, svc.registerTools(t.Context(), registry, cfg, nil, nil, "session", nil))

	names := registry.ListTools()
	require.Contains(t, names, tools.ToolSearchKnowledge)
	require.Contains(t, names, tools.ToolReadDocument)
	require.Contains(t, names, tools.ToolThinking)
	for _, retired := range []string{
		tools.LegacyToolKnowledgeSearch, tools.LegacyToolGrepChunks, tools.LegacyToolListKnowledgeChunks,
		tools.LegacyToolGetDocumentInfo, tools.LegacyToolWikiReadSourceDoc,
	} {
		require.NotContains(t, names, retired)
	}
	require.Equal(t, 1, countName(names, tools.ToolSearchKnowledge), "duplicates collapse to one registration")
	require.Equal(t, 1, countName(names, tools.ToolReadDocument))
}

// The graph tool follows the graph capability of the scope, not the checkbox.
func TestRegisterToolsOffersGraphToolOnlyWithGraphEnabledKB(t *testing.T) {
	plain := &types.KnowledgeBase{ID: "kb"}
	plain.IndexingStrategy.VectorEnabled = true
	registry := tools.NewToolRegistry()
	require.NoError(t, newToolSurfaceService(plain).registerTools(
		t.Context(), registry, toolSurfaceConfig(tools.ToolSearchKnowledge, tools.ToolQueryKnowledgeGraph),
		nil, nil, "s", nil))
	require.Contains(t, registry.ListTools(), tools.ToolSearchKnowledge)
	require.NotContains(t, registry.ListTools(), tools.ToolQueryKnowledgeGraph)

	graph := &types.KnowledgeBase{ID: "kb", ExtractConfig: &types.ExtractConfig{Enabled: true}}
	graph.IndexingStrategy.VectorEnabled = true
	graph.IndexingStrategy.GraphEnabled = true
	registry = tools.NewToolRegistry()
	require.NoError(t, newToolSurfaceService(graph).registerTools(
		t.Context(), registry, toolSurfaceConfig(tools.ToolSearchKnowledge, tools.ToolQueryKnowledgeGraph),
		nil, nil, "s", nil))
	require.Contains(t, registry.ListTools(), tools.ToolQueryKnowledgeGraph)
}

// Default agents get the consolidated read surface.
func TestRegisterToolsDefaultSurface(t *testing.T) {
	kb := &types.KnowledgeBase{ID: "kb"}
	kb.IndexingStrategy.KeywordEnabled = true
	registry := tools.NewToolRegistry()
	require.NoError(t, newToolSurfaceService(kb).registerTools(
		t.Context(), registry, toolSurfaceConfig(), nil, nil, "s", nil))
	names := registry.ListTools()
	for _, want := range []string{tools.ToolSearchKnowledge, tools.ToolReadDocument, tools.ToolListDocuments} {
		require.Contains(t, names, want)
	}
}

func countName(names []string, want string) int {
	n := 0
	for _, name := range names {
		if name == want {
			n++
		}
	}
	return n
}

// A wiki-only knowledge base has no chunk index but still stores chunks, so
// the document readers the wiki agents use to check sources stay available
// while chunk search is dropped.
func TestRegisterToolsKeepsDocumentReadersForWikiOnlyScope(t *testing.T) {
	kb := &types.KnowledgeBase{ID: "kb"}
	kb.IndexingStrategy.WikiEnabled = true
	registry := tools.NewToolRegistry()
	cfg := toolSurfaceConfig(
		tools.ToolWikiSearch, tools.ToolWikiReadPage, tools.ToolReadDocument,
		tools.ToolListDocuments, tools.ToolSearchKnowledge, tools.LegacyToolWikiReadSourceDoc,
	)
	require.NoError(t, newToolSurfaceService(kb).registerTools(t.Context(), registry, cfg, nil, nil, "s", nil))
	names := registry.ListTools()
	for _, want := range []string{
		tools.ToolWikiSearch, tools.ToolWikiReadPage, tools.ToolReadDocument, tools.ToolListDocuments,
	} {
		require.Contains(t, names, want)
	}
	require.NotContains(t, names, tools.ToolSearchKnowledge, "chunk search needs a vector or keyword index")
}

// Search targets only need read access, so wiki mutation tools are registered
// only when a wiki KB in scope is writable for this caller.
func TestRegisterToolsOffersWikiWritesOnlyForWritableKBs(t *testing.T) {
	kb := &types.KnowledgeBase{ID: "kb"}
	kb.IndexingStrategy.WikiEnabled = true
	writeTools := []string{
		tools.ToolWikiWritePage, tools.ToolWikiReplaceText, tools.ToolWikiRenamePage,
		tools.ToolWikiDeletePage, tools.ToolWikiFlagIssue, tools.ToolWikiUpdateIssue,
	}
	allowed := append([]string{tools.ToolWikiReadPage, tools.ToolWikiReadIssue}, writeTools...)

	readOnly := toolSurfaceConfig(allowed...)
	registry := tools.NewToolRegistry()
	require.NoError(t, newToolSurfaceService(kb).registerTools(t.Context(), registry, readOnly, nil, nil, "s", nil))
	names := registry.ListTools()
	require.Contains(t, names, tools.ToolWikiReadPage)
	require.Contains(t, names, tools.ToolWikiReadIssue)
	for _, name := range writeTools {
		require.NotContains(t, names, name)
	}

	writable := toolSurfaceConfig(allowed...)
	writable.WritableKBIDs = []string{"kb"}
	registry = tools.NewToolRegistry()
	require.NoError(t, newToolSurfaceService(kb).registerTools(t.Context(), registry, writable, nil, nil, "s", nil))
	names = registry.ListTools()
	for _, name := range writeTools {
		require.Contains(t, names, name)
	}
}

func TestRegisterProductToolsHonorsSelectionAndKeepsFirstRegistration(t *testing.T) {
	svc := newOctoToolSurfaceService(t, &types.KnowledgeBase{ID: "kb"})
	register := func(cfg *types.AgentConfig, registry *tools.ToolRegistry) {
		t.Helper()
		require.NoError(t, svc.registerTools(t.Context(), registry, cfg, nil, nil, "s", nil))
	}
	for _, selection := range [][]string{{}, {"octo_report", "deliver_text_file", "octo_send_markdown"}} {
		registry := tools.NewToolRegistry()
		register(toolSurfaceConfig(selection...), registry)
		require.Empty(t, registry.ListTools(), "individual names cannot enable a group or file delivery")
	}

	registry := tools.NewToolRegistry()
	first := &productTestTool{Tool: tools.NewSequentialThinkingTool(), name: octobusiness.ToolReport}
	registry.RegisterTool(first)
	register(toolSurfaceConfig("octo_knowledge_operations", "octo_knowledge_operations"), registry)
	require.Len(t, registry.ListTools(), 7)
	report, err := registry.GetTool(octobusiness.ToolReport)
	require.NoError(t, err)
	require.Same(t, first, report)
	require.NotContains(t, registry.ListTools(), "octo_knowledge_operations")
}

func TestRegisterProductToolsPreservesCoreApprovalAndScope(t *testing.T) {
	kb := &types.KnowledgeBase{ID: "kb"}
	kb.IndexingStrategy.WikiEnabled = true
	svc := newOctoToolSurfaceService(t, kb)
	cfg := toolSurfaceConfig(tools.ToolWikiWritePage, tools.ToolThinking)
	cfg.WritableKBIDs = []string{"kb"}
	cfg.OperationsAgentID = "assistant"
	registry := tools.NewToolRegistry()
	require.NoError(t, svc.registerTools(t.Context(), registry, cfg, nil, nil, "s", nil))
	write, err := registry.GetTool(tools.ToolWikiWritePage)
	require.NoError(t, err)
	require.IsType(t, (*tools.ConfirmedTool)(nil), write)

	cfg.SharedAgentReadOnly = true
	registry = tools.NewToolRegistry()
	require.NoError(t, svc.registerTools(t.Context(), registry, cfg, nil, nil, "s", nil))
	require.Equal(t, []string{tools.ToolThinking}, registry.ListTools())
}

func TestRegisterProductToolsFiltersSourceReaders(t *testing.T) {
	kb := &types.KnowledgeBase{ID: "kb", TenantID: 7}
	kb.IndexingStrategy.VectorEnabled = true
	svc := newOctoToolSurfaceService(t, kb)
	names := []string{tools.ToolSourceBrowse, tools.ToolGitHubReleaseLookup}
	register := func(s *agentService, cfg *types.AgentConfig) []string {
		t.Helper()
		registry := tools.NewToolRegistry()
		require.NoError(t, s.registerTools(t.Context(), registry, cfg, nil, nil, "s", nil))
		return registry.ListTools()
	}
	// The product extension is installed and has a readable target. Neither
	// the default nor a document-only selection grants a repository tool.
	for _, selection := range [][]string{nil, {tools.ToolSearchKnowledge}} {
		offered := register(svc, toolSurfaceConfig(selection...))
		require.Contains(t, offered, tools.ToolSearchKnowledge)
		require.NotContains(t, offered, tools.ToolSourceBrowse)
		require.NotContains(t, offered, tools.ToolGitHubReleaseLookup)
	}
	require.Empty(t, register(newToolSurfaceService(kb), toolSurfaceConfig(names...)))
	noScope := toolSurfaceConfig(names...)
	noScope.KnowledgeBases, noScope.SearchTargets = nil, nil
	require.Empty(t, register(svc, noScope))
	require.ElementsMatch(t, names, register(svc, toolSurfaceConfig(names...)))
	for _, name := range names {
		require.Equal(t, []string{name}, register(svc, toolSurfaceConfig(name)))
	}
}

func TestAgentToolExtensionsRejectMissingAgent(t *testing.T) {
	result, err := WithAgentToolExtensions(nil, AgentToolExtensions{})
	require.Error(t, err)
	require.Nil(t, result)
}
