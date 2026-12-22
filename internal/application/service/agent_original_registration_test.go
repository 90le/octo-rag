package service

import (
	"context"
	"io"
	"testing"

	"github.com/Tencent/WeKnora/internal/agent/tools"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
)

type testReleaseReader struct{}

func (testReleaseReader) Revalidate(context.Context) error { return nil }
func (testReleaseReader) CanShowCandidates() bool          { return true }
func (testReleaseReader) Read(context.Context, *types.Knowledge, int, io.Writer) (types.KnowledgeOriginalRef, error) {
	return types.KnowledgeOriginalRef{}, io.EOF
}

func TestKnowledgeOriginalToolRegistration(t *testing.T) {
	kbService := &countingAgentKnowledgeBaseService{fakeAgentKnowledgeBaseService: &fakeAgentKnowledgeBaseService{}, kbs: map[string]*types.KnowledgeBase{"kb": {ID: "kb", TenantID: 7}}}
	svc := &agentService{knowledgeBaseService: kbService, knowledgeService: &fakeAgentKnowledgeService{}}
	ctx := types.WithIMKnowledgeScope(context.WithValue(t.Context(), types.TenantIDContextKey, uint64(7)), []string{"kb"})
	ctx = types.WithKnowledgeOriginals(types.WithIMOriginals(ctx, "revision"), testReleaseReader{})
	config := &types.AgentConfig{KnowledgeBases: []string{"kb"}, SearchTargets: types.SearchTargets{{Type: types.SearchTargetTypeKnowledgeBase, KnowledgeBaseID: "kb", TenantID: 7}}, AllowedTools: []string{tools.ToolListDocuments}}
	registry := tools.NewToolRegistry()
	require.NoError(t, svc.registerTools(ctx, registry, config, nil, nil, "session", loadAgentKnowledgeBaseSnapshot(ctx, kbService, agentKnowledgeBaseIDsForEngine(config))))
	list, err := registry.GetTool(tools.ToolListDocuments)
	require.NoError(t, err)
	require.Contains(t, string(list.Parameters()), "image_index")
	empty := tools.NewToolRegistry()
	config.AllowedTools = []string{}
	require.NoError(t, svc.registerTools(ctx, empty, config, nil, nil, "session", loadAgentKnowledgeBaseSnapshot(ctx, kbService, agentKnowledgeBaseIDsForEngine(config))))
	require.False(t, toolRegistered(empty, tools.ToolListDocuments))
}
