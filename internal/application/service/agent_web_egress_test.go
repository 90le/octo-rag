package service

import (
	"context"
	"errors"
	"testing"

	"github.com/Tencent/WeKnora/internal/agent/tools"
	chatpipeline "github.com/Tencent/WeKnora/internal/application/service/chat_pipeline"
	"github.com/Tencent/WeKnora/internal/event"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"github.com/stretchr/testify/require"
)

func TestScopedWebEgressRequiresNativeIMAuthority(t *testing.T) {
	if tools.WebEgressGuardFromContext(tools.WithScopedWebEgress(context.Background(), "user question")) != nil {
		t.Fatal("ordinary sessions must not acquire an Octo web egress guard")
	}
	im := types.WithIMKnowledgeScope(types.WithSessionID(context.Background(), "root"), []string{"kb"})
	if tools.WebEgressGuardFromContext(tools.WithScopedWebEgress(im, "user question")) != nil {
		t.Fatal("a knowledge scope alone is not public-web authorization")
	}
	checks := 0
	im = types.WithIMPublicWebAuthorizer(im, func(context.Context) error {
		checks++
		return errors.New("revoked")
	})
	im = tools.WithScopedWebEgress(im, "user question")
	guard := tools.WebEgressGuardFromContext(im)
	if guard == nil || guard.SearchQuery() != "user question" {
		t.Fatal("trusted Octo question did not create its own egress guard")
	}
	if err := guard.Authorize(im); err == nil || checks != 1 {
		t.Fatal("network guard did not retain the current native authorization check")
	}
}

func TestIMGuardCannotBeReplayedByChildOrNextTurn(t *testing.T) {
	ctx := types.WithIMKnowledgeScope(types.WithSessionID(t.Context(), "root"), []string{"kb"})
	ctx = types.WithIMPublicWebAuthorizer(ctx, func(context.Context) error { return nil })
	root := tools.WithScopedWebEgress(ctx, "initial question")
	guard := tools.WebEgressGuardFromContext(root)
	require.NotNil(t, guard)
	for _, next := range []context.Context{
		types.WithSessionID(root, "child"),
		types.WithIMKnowledgeScope(root, []string{"kb"}),
		tools.WithScopedWebEgress(root, ""),
	} {
		require.Nil(t, tools.WebEgressGuardFromContext(next))
		require.Error(t, guard.Authorize(next))
	}
	require.Error(t, guard.Authorize(tools.WithScopedWebEgress(root, "later question")))
	require.NoError(t, guard.Authorize(root))
}

func TestIMWebToolsRequireBoundQuestion(t *testing.T) {
	ctx := types.WithIMKnowledgeScope(types.WithSessionID(t.Context(), "session"), []string{"kb"})
	ctx = types.WithIMPublicWebAuthorizer(ctx, func(context.Context) error { return nil })
	for _, bound := range []bool{false, true} {
		call := ctx
		if bound {
			call = tools.WithScopedWebEgress(call, "public query")
		}
		probe := &imQuickAnswerProbe{}
		svc := &agentService{webSearchService: probe}
		registry := tools.NewToolRegistry()
		cfg := types.RestrictIMAgentConfig(call, &types.AgentConfig{AllowedTools: []string{"web_fetch", "web_search"}, WebSearchEnabled: true})
		require.NoError(t, svc.registerTools(call, registry, cfg, nil, nil, "session", nil))
		for _, name := range []string{tools.ToolWebSearch, tools.ToolWebFetch} {
			_, err := registry.GetTool(name)
			require.Equal(t, bound, err == nil, name)
		}
		if bound {
			search, err := registry.GetTool(tools.ToolWebSearch)
			require.NoError(t, err)
			failed, err := search.Execute(call, []byte(`{"query":"private filename"}`))
			require.NoError(t, err)
			require.False(t, failed.Success)
			result, err := search.Execute(call, []byte(`{"query":""}`))
			require.NoError(t, err)
			require.True(t, result.Success)
			require.Equal(t, []string{"public query"}, probe.sent)
		} else {
			require.Empty(t, probe.sent)
		}
	}
}

func TestKnowledgeQARejectsUnboundIMWebBeforeSetup(t *testing.T) {
	ctx := types.WithIMKnowledgeScope(types.WithSessionID(t.Context(), "session"), []string{"kb"})
	req := &types.QARequest{Session: &types.Session{ID: "session"}, WebSearchEnabled: true, CustomAgent: &types.CustomAgent{Config: types.CustomAgentConfig{WebSearchEnabled: true}}}
	svc := &sessionService{}
	require.ErrorContains(t, svc.KnowledgeQA(ctx, req, nil), "public web permission")
	req.CustomAgent = nil
	ctx = types.WithIMPublicWebAuthorizer(ctx, func(context.Context) error { return nil })
	require.ErrorContains(t, svc.KnowledgeQA(ctx, req, nil), "public web permission")
}

// Exercise the service entry, actual parallel search and provider dispatch
// together. Only the provider, rewrite and underlying model are simulated.
type imQuickAnswerProbe struct {
	interfaces.WebClient
	sent       []string
	stages     []types.EventType
	authorized bool
}

func (p *imQuickAnswerProbe) ActivationEvents() []types.EventType {
	return []types.EventType{types.QUERY_UNDERSTAND, types.WEB_FETCH, types.DATA_ANALYSIS}
}

func (p *imQuickAnswerProbe) OnEvent(_ context.Context, kind types.EventType, cm *types.ChatManage, next func() *chatpipeline.PluginError) *chatpipeline.PluginError {
	p.stages = append(p.stages, kind)
	cm.RewriteQuery = "private rewrite"
	return next()
}

func (*imQuickAnswerProbe) Capabilities() types.WebSearchCapabilities {
	return types.WebSearchCapabilities{}
}

func (p *imQuickAnswerProbe) Resolve(context.Context, string) (interfaces.WebClient, error) {
	return p, nil
}

func (p *imQuickAnswerProbe) Search(_ context.Context, req types.WebSearchRequest) ([]*types.WebSearchResult, error) {
	p.sent = append(p.sent, req.Query)
	return []*types.WebSearchResult{{URL: "https://example.invalid/", Title: "public", Content: "answer"}}, nil
}

func TestKnowledgeQAIMWebDispatch(t *testing.T) {
	for _, tc := range []struct {
		name                       string
		scoped, revoked, noCaption bool
	}{
		{"authorized", true, false, false}, {"revoked", true, true, false}, {"other IM", false, false, false}, {"local file prompt", true, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, svc, _ := sharedChatFixture()
			ctx = types.WithPrincipalAuthSource(ctx, types.AuthSourceIM)
			probe := &imQuickAnswerProbe{}
			if tc.scoped {
				ctx = types.WithIMKnowledgeScope(ctx, []string{"kb"})
				ctx = types.WithIMPublicWebAuthorizer(ctx, func(context.Context) error {
					probe.authorized = true
					if tc.revoked {
						return errors.New("permission changed")
					}
					return nil
				})
				caption := "original question"
				if tc.noCaption {
					caption = ""
				}
				ctx = tools.WithScopedWebEgress(types.WithSessionID(ctx, "s"), caption)
			}
			svc.eventManager = chatpipeline.NewEventManager()
			svc.eventManager.Register(probe)
			chatpipeline.NewPluginSearchParallel(svc.eventManager, nil, nil, nil, svc.cfg, probe, &struct{ interfaces.TenantService }{}, nil, nil, nil, nil, nil, nil)
			agent := &types.CustomAgent{ID: "quick", TenantID: 2, Config: types.CustomAgentConfig{
				ModelID: "caller-model", KBSelectionMode: "none", WebSearchEnabled: true, WebSearchProviderID: "provider", WebFetchEnabled: true, DataAnalysisEnabled: true,
			}}
			err := svc.KnowledgeQA(ctx, &types.QARequest{
				Session: &types.Session{ID: "s", TenantID: 2}, CustomAgent: agent, TurnLeaseHeld: true,
				Query: "local attachment prompt", QuotedContext: "private quote", WebSearchEnabled: true,
			}, event.NewEventBus())
			require.Equal(t, tc.scoped && !tc.noCaption, probe.authorized)
			if tc.noCaption {
				require.NoError(t, err)
				require.Empty(t, probe.sent)
				require.Empty(t, probe.stages)
				return
			}
			if tc.revoked {
				require.ErrorContains(t, err, "public web permission")
				require.Empty(t, probe.sent)
				return
			}
			require.NoError(t, err)
			if tc.scoped {
				require.Equal(t, []string{"original question"}, probe.sent)
				require.Equal(t, []types.EventType{types.QUERY_UNDERSTAND}, probe.stages)
			} else {
				require.Equal(t, []string{"private rewrite"}, probe.sent)
				require.Equal(t, []types.EventType{types.QUERY_UNDERSTAND, types.WEB_FETCH, types.DATA_ANALYSIS}, probe.stages)
			}
			require.True(t, agent.Config.WebFetchEnabled && agent.Config.DataAnalysisEnabled)
		})
	}
}
