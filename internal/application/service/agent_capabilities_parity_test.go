package service

import (
	"context"
	"testing"

	"github.com/Tencent/WeKnora/internal/agent/approval"
	"github.com/Tencent/WeKnora/internal/agent/operations"
	"github.com/Tencent/WeKnora/internal/agent/tools"
	"github.com/Tencent/WeKnora/internal/config"
	"github.com/Tencent/WeKnora/internal/datasource"
	"github.com/Tencent/WeKnora/internal/event"
	"github.com/Tencent/WeKnora/internal/sandbox"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

type parityOperationDispatcher struct{}

func (parityOperationDispatcher) Dispatch(context.Context, operations.Identity, operations.Call) (*operations.Response, error) {
	return &operations.Response{}, nil
}

type parityApprovalGate struct {
	*approval.Gate
}

func (parityApprovalGate) AskUser(context.Context, approval.AskRequest) (approval.Answer, error) {
	return approval.Answer{}, nil
}

func (parityApprovalGate) ResumeAnswer(context.Context, *types.AgentPrompt, *event.EventBus) approval.Answer {
	return approval.Answer{}
}

type parityMemoryService struct {
	interfaces.MemoryService
	available bool
}

func (m parityMemoryService) MemoryAvailable(context.Context) bool {
	return m.available
}

type countingEngineMemory struct {
	interfaces.MemoryService
	calls int
}

func (m *countingEngineMemory) MemoryAvailable(context.Context) bool {
	m.calls++
	return false
}

func TestCreateAgentEngineResolvesMemoryOnce(t *testing.T) {
	memory := &countingEngineMemory{}
	svc := &agentService{memoryService: memory}
	for call := 1; call <= 2; call++ {
		_, err := svc.CreateAgentEngine(t.Context(), &types.AgentConfig{MaxIterations: 4},
			&fakeAgentChatModel{}, nil, nil, "session", "message")
		require.NoError(t, err)
		require.Equal(t, call, memory.calls)
	}
}

type parityChunkService struct {
	interfaces.ChunkService
}

func (parityChunkService) GetRepository() interfaces.ChunkRepository {
	return nil
}

func TestBuiltinToolRegistrationSpecsMatchAssistantWriteRisk(t *testing.T) {
	for name, risk := range assistantWriteToolRisk {
		spec, ok := builtinToolRegistrationByName[name]
		require.True(t, ok, "missing declarative spec for write tool %s", name)
		require.NotNil(t, spec.WriteRisk, "missing WriteRisk on declarative spec for %s", name)
		require.Equal(t, risk, *spec.WriteRisk, "WriteRisk mismatch for %s", name)
	}
	for _, spec := range builtinToolRegistrationSpecs {
		if spec.WriteRisk != nil {
			risk, ok := assistantWriteToolRisk[spec.Name]
			require.True(t, ok, "declarative spec %s has WriteRisk absent from assistantWriteToolRisk", spec.Name)
			require.Equal(t, risk, *spec.WriteRisk)
		}
	}
}

func TestResolveEffectiveCapabilities_RuntimeParityMatrix(t *testing.T) {
	fullKB := &types.KnowledgeBase{
		ID:            "kb-1",
		TenantID:      7,
		ExtractConfig: &types.ExtractConfig{Enabled: true},
	}
	fullKB.IndexingStrategy.VectorEnabled = true
	fullKB.IndexingStrategy.GraphEnabled = true
	fullKB.IndexingStrategy.WikiEnabled = true

	plainKB := &types.KnowledgeBase{ID: "kb-plain", TenantID: 7}

	allBuiltins := []string{
		tools.ToolThinking,
		tools.ToolTodoWrite,
		tools.ToolAskUser,
		tools.ToolSearchKnowledge,
		tools.ToolReadDocument,
		tools.ToolListDocuments,
		tools.ToolQueryKnowledgeGraph,
		tools.ToolSearchConversations,
		tools.ToolDatabaseQuery,
		tools.ToolDataAnalysis,
		tools.ToolDataSchema,
		tools.ToolWikiReadPage,
		tools.ToolWikiSearch,
		tools.ToolWikiFlagIssue,
		tools.ToolWikiReadIssue,
		tools.ToolWikiUpdateIssue,
		tools.ToolWikiWritePage,
		tools.ToolWikiReplaceText,
		tools.ToolWikiRenamePage,
		tools.ToolWikiDeletePage,
	}

	makeAgent := func(id string, builtin bool) *types.CustomAgent {
		return &types.CustomAgent{
			ID:        id,
			IsBuiltin: builtin,
			TenantID:  7,
			CreatedBy: "owner",
			Config: types.CustomAgentConfig{
				AgentMode:           types.AgentModeSmartReasoning,
				KBSelectionMode:     "selected",
				KnowledgeBases:      []string{fullKB.ID},
				WebSearchEnabled:    true,
				MCPSelectionMode:    "all",
				SandboxConfigID:     "sb-1",
				SkillsSelectionMode: "all",
				AllowedTools:        allBuiltins,
				Collaboration:       &types.CollaborationConfig{Mode: types.CollaborationModeAuto},
			},
		}
	}

	makeServices := func(kb *types.KnowledgeBase) (*sessionService, *agentService) {
		kbSvc := &toolSurfaceKBService{fakeAgentKnowledgeBaseService{kb: kb}}
		agentSvc := &agentService{
			cfg:                  &config.Config{},
			knowledgeBaseService: kbSvc,
			knowledgeService:     &fakeAgentKnowledgeService{},
			chunkService:         parityChunkService{},
			webSearchService:     &imQuickAnswerProbe{},
			memoryService:        parityMemoryService{available: true},
			toolApprovalGate:     parityApprovalGate{},
			operationDispatcher:  parityOperationDispatcher{},
			sandboxResolver: stubSandboxResolver{mgr: &capableManager{
				typ:          sandbox.SandboxTypeDocker,
				shell:        &stubShellExecutor{},
				files:        stubSessionFileStore{},
				installShell: &stubInstallShellExecutor{},
			}},
		}
		sessSvc := &sessionService{
			cfg:                   &config.Config{},
			knowledgeBaseService:  kbSvc,
			webSearchProviderRepo: &sharedAgentWebSearchRepo{},
			agentService:          agentSvc,
			memoryService:         agentSvc.memoryService,
			sandboxResolver:       agentSvc.sandboxResolver,
		}
		return sessSvc, agentSvc
	}

	webBaseCtx := func() context.Context {
		ctx := context.WithValue(t.Context(), types.TenantIDContextKey, uint64(7))
		ctx = context.WithValue(ctx, types.UserIDContextKey, "owner")
		ctx = types.WithCaller(ctx, types.Caller{TenantID: 7, UserID: "owner", Role: types.TenantRoleAdmin})
		ctx = types.WithPrincipal(ctx, types.Principal{Type: types.PrincipalWebUser, ID: "owner"})
		ctx = types.WithPrincipalAuthSource(ctx, types.AuthSourceWeb)
		return ctx
	}

	t.Run("web builtin assistant full vs shared read-only", func(t *testing.T) {
		sessSvc, agentSvc := makeServices(fullKB)
		agent := makeAgent(types.BuiltinWeKnoraAssistantID, true)
		ctx := webBaseCtx()
		req := &types.QARequest{
			Session:          &types.Session{ID: "s-web", TenantID: 7, UserID: "owner", OwnerAuthSource: types.AuthSourceWeb},
			CustomAgent:      agent,
			WebSearchEnabled: true,
		}

		// Preview vs runtime on full Web.
		preview := types.ResolveEffectiveCapabilities(types.EffectiveCapabilityInput{
			Agent:   agent,
			Channel: types.CapabilityChannelWeb,
		})
		cfg, err := sessSvc.buildAgentConfig(ctx, req, &types.Tenant{ID: 7}, 7)
		require.NoError(t, err)
		cfg.SearchTargets = types.SearchTargets{&types.SearchTarget{
			Type: types.SearchTargetTypeKnowledgeBase, KnowledgeBaseID: fullKB.ID, TenantID: 7,
		}}
		cfg.WritableKBIDs = []string{fullKB.ID}
		require.Equal(t, preview.WebSearchEnabled, cfg.WebSearchEnabled)
		require.Equal(t, preview.MCPEnabled, cfg.MCPSelectionMode != "none")
		require.Equal(t, preview.SkillsEnabled, cfg.SkillsEnabled)
		require.Equal(t, preview.ProductDocsEnabled, cfg.ProductDocs)
		require.Equal(t, preview.OperationCatalogEnabled, cfg.OperationsAgentID != "")

		engine, err := agentSvc.CreateAgentEngine(ctx, cfg, &fakeAgentChatModel{}, nil, nil, "s-web", "m1")
		require.NoError(t, err)
		require.NotNil(t, engine)
		reg := tools.NewToolRegistry()
		require.NoError(t, agentSvc.registerTools(ctx, reg, cfg, nil, nil, "s-web", nil))
		agentSvc.registerOperationTools(ctx, reg, cfg)
		registerProductDocTools(ctx, reg, cfg)
		names := reg.ListTools()
		require.Contains(t, names, tools.ToolWebSearch)
		require.Contains(t, names, tools.ToolWebFetch)
		require.Contains(t, names, tools.ToolSearchMemory)
		require.Contains(t, names, tools.ToolSearchKnowledge)
		require.Contains(t, names, tools.ToolQueryKnowledgeGraph)
		require.Contains(t, names, tools.ToolWikiReadPage)
		require.Contains(t, names, tools.ToolWikiWritePage)
		require.Contains(t, names, tools.ToolAskUser)
		require.Contains(t, names, tools.ToolTodoWrite)
		require.Contains(t, names, tools.ToolFindOperations)
		require.Contains(t, names, tools.ToolSearchWeKnoraDocs)

		// Shared read-only disables operation catalog, sandbox/skills, wiki writes, while keeping product docs & read tools.
		req.SharedAgentReadOnly = true
		previewRO := types.ResolveEffectiveCapabilities(types.EffectiveCapabilityInput{
			Agent:               agent,
			Channel:             types.CapabilityChannelWeb,
			SharedAgentReadOnly: true,
		})
		cfgRO, err := sessSvc.buildAgentConfig(ctx, req, &types.Tenant{ID: 7}, 7)
		require.NoError(t, err)
		cfgRO.SearchTargets = cfg.SearchTargets
		require.Equal(t, previewRO.OperationCatalogEnabled, cfgRO.OperationsAgentID != "")
		require.Equal(t, previewRO.ProductDocsEnabled, cfgRO.ProductDocs)
		require.Equal(t, previewRO.SkillsEnabled, cfgRO.SkillsEnabled)

		regRO := tools.NewToolRegistry()
		require.NoError(t, agentSvc.registerTools(ctx, regRO, cfgRO, nil, nil, "s-web", nil))
		if previewRO.OperationCatalogEnabled {
			agentSvc.registerOperationTools(ctx, regRO, cfgRO)
		}
		if previewRO.ProductDocsEnabled {
			registerProductDocTools(ctx, regRO, cfgRO)
		}
		namesRO := regRO.ListTools()
		require.NotContains(t, namesRO, tools.ToolFindOperations)
		require.NotContains(t, namesRO, tools.ToolWikiWritePage)
		require.NotContains(t, namesRO, tools.ToolWikiDeletePage)
		require.Contains(t, namesRO, tools.ToolWikiReadPage)
		require.Contains(t, namesRO, tools.ToolSearchWeKnoraDocs)
	})

	t.Run("scoped IM web capability parity", func(t *testing.T) {
		base := types.WithSessionID(types.WithIMKnowledgeScope(webBaseCtx(), []string{fullKB.ID}), "s-im")
		auth := types.WithIMPublicWebAuthorizer(base, func(context.Context) error { return nil })
		for _, tc := range []struct {
			name string
			ctx  context.Context
			want bool
		}{
			{"bound", tools.WithScopedWebEgress(auth, "public query"), true},
			{"empty caption", tools.WithScopedWebEgress(auth, ""), false},
			{"no authorizer", tools.WithScopedWebEgress(base, "public query"), false},
		} {
			t.Run(tc.name, func(t *testing.T) {
				sess, svc := makeServices(fullKB)
				req := &types.QARequest{
					Session:          &types.Session{ID: "s-im", TenantID: 7, IMPlatform: "octo"},
					CustomAgent:      makeAgent(types.BuiltinWeKnoraAssistantID, true),
					WebSearchEnabled: true,
				}
				turn := sess.resolveTurnCapabilities(tc.ctx, req, agentSandboxBlocked(tc.ctx), true)
				cfg, err := sess.buildAgentConfig(tc.ctx, req, &types.Tenant{ID: 7}, 7)
				require.NoError(t, err)
				require.Equal(t, tc.want, cfg.WebSearchEnabled)
				// Give both resolvers the same requested capability, even when the session blocked it.
				cfg.WebSearchEnabled = true
				engine, _ := svc.resolveEngineCapabilities(tc.ctx, cfg, nil)
				for _, caps := range []types.EffectiveCapabilities{turn, engine} {
					require.Equal(t, tc.want, caps.WebSearchEnabled)
					var web []types.CapabilityRestriction
					for _, r := range caps.Restrictions {
						if r.Capability == "web_search" {
							web = append(web, r)
						}
					}
					if tc.want {
						require.Empty(t, web)
					} else {
						require.Equal(t, []types.CapabilityRestriction{{
							Capability: "web_search", ReasonCode: "disabled_by_im_policy",
						}}, web)
					}
				}
				reg := tools.NewToolRegistry()
				require.NoError(t, svc.registerTools(tc.ctx, reg, cfg, nil, nil, "s-im", nil))
				for name, args := range map[string]string{
					tools.ToolWebSearch: `{"query":"unbound query"}`,
					tools.ToolWebFetch:  `{"items":[{"url":"https://example.invalid/private"}]}`,
				} {
					tool, err := reg.GetTool(name)
					require.Equal(t, tc.want, err == nil, name)
					if tc.want {
						result, err := tool.Execute(tc.ctx, []byte(args))
						require.NoError(t, err)
						require.False(t, result.Success, name)
						if name == tools.ToolWebSearch {
							require.Contains(t, result.Error, "not authorized")
						} else {
							rows := result.Data["results"].([]map[string]any)
							require.Equal(t, "web_egress_denied", rows[0]["error_code"])
						}
					}
				}
			})
		}
	})

	t.Run("scoped IM vs unscoped IM vs OriginalCatalog", func(t *testing.T) {
		sessSvc, agentSvc := makeServices(fullKB)
		agent := makeAgent(types.BuiltinWeKnoraAssistantID, true)

		// Scoped IM with all grants disabled.
		imCtx := types.WithIMKnowledgeScope(webBaseCtx(), []string{fullKB.ID})
		imCtx = types.WithSessionID(imCtx, "s-im")
		previewIM := types.ResolveEffectiveCapabilities(types.EffectiveCapabilityInput{
			Agent:   agent,
			Channel: types.CapabilityChannelIM,
		})
		reqIM := &types.QARequest{
			Session:          &types.Session{ID: "s-im", TenantID: 7, IMPlatform: "octo"},
			CustomAgent:      agent,
			WebSearchEnabled: true,
		}
		cfgIM, err := sessSvc.buildAgentConfig(imCtx, reqIM, &types.Tenant{ID: 7}, 7)
		require.NoError(t, err)
		cfgIM.SearchTargets = types.SearchTargets{&types.SearchTarget{
			Type: types.SearchTargetTypeKnowledgeBase, KnowledgeBaseID: fullKB.ID, TenantID: 7,
		}}
		restrictedIM := types.RestrictIMAgentConfig(imCtx, cfgIM)
		require.Equal(t, previewIM.WebSearchEnabled, restrictedIM.WebSearchEnabled)
		require.Equal(t, previewIM.MCPEnabled, restrictedIM.MCPSelectionMode != "none")
		require.Equal(t, previewIM.SkillsEnabled, restrictedIM.SkillsEnabled)
		require.Equal(t, previewIM.OperationCatalogEnabled, restrictedIM.OperationsAgentID != "")

		regIM := tools.NewToolRegistry()
		require.NoError(t, agentSvc.registerTools(imCtx, regIM, restrictedIM, nil, nil, "s-im", nil))
		namesIM := regIM.ListTools()
		require.NotContains(t, namesIM, tools.ToolWebSearch)
		require.NotContains(t, namesIM, tools.ToolWebFetch)
		require.NotContains(t, namesIM, tools.ToolWikiWritePage)
		require.Contains(t, namesIM, tools.ToolSearchKnowledge)
		require.Contains(t, namesIM, tools.ToolWikiReadPage)

		// Scoped IM with public web authorizer + egress guard enables web_search & web_fetch.
		imWebCtx := types.WithIMPublicWebAuthorizer(imCtx, func(context.Context) error { return nil })
		imWebCtx = tools.WithScopedWebEgress(imWebCtx, "what is octo")
		previewIMWeb := types.ResolveEffectiveCapabilities(types.EffectiveCapabilityInput{
			Agent:            agent,
			Channel:          types.CapabilityChannelIM,
			IMAllowWebSearch: true,
		})
		cfgIMWeb, err := sessSvc.buildAgentConfig(imWebCtx, reqIM, &types.Tenant{ID: 7}, 7)
		require.NoError(t, err)
		cfgIMWeb.SearchTargets = cfgIM.SearchTargets
		restrictedIMWeb := types.RestrictIMAgentConfig(imWebCtx, cfgIMWeb)
		require.Equal(t, previewIMWeb.WebSearchEnabled, restrictedIMWeb.WebSearchEnabled)
		regIMWeb := tools.NewToolRegistry()
		require.NoError(t, agentSvc.registerTools(imWebCtx, regIMWeb, restrictedIMWeb, nil, nil, "s-im", nil))
		require.Contains(t, regIMWeb.ListTools(), tools.ToolWebSearch)
		require.Contains(t, regIMWeb.ListTools(), tools.ToolWebFetch)

		// Scoped IM with OriginalCatalog on plain (non-vector, non-wiki) KB keeps read_document/list_documents.
		_, plainAgentSvc := makeServices(plainKB)
		origCtx := types.WithIMOriginals(types.WithKnowledgeOriginals(imCtx, nil), "rev-1")
		origCfg := &types.AgentConfig{
			KnowledgeBases: []string{plainKB.ID},
			SearchTargets: types.SearchTargets{&types.SearchTarget{
				Type: types.SearchTargetTypeKnowledgeBase, KnowledgeBaseID: plainKB.ID, TenantID: 7,
			}},
			AllowedTools: []string{tools.ToolSearchKnowledge, tools.ToolReadDocument, tools.ToolListDocuments},
		}
		regPlain := tools.NewToolRegistry()
		require.NoError(t, plainAgentSvc.registerTools(origCtx, regPlain, origCfg, nil, nil, "s-im", nil))
		require.Contains(t, regPlain.ListTools(), tools.ToolReadDocument)
		require.Contains(t, regPlain.ListTools(), tools.ToolListDocuments)
		require.NotContains(t, regPlain.ListTools(), tools.ToolSearchKnowledge)

		// Unscoped IM adapter keeps configured WebSearch, MCP, Sandbox, Skills.
		unscopedCtx := types.WithPrincipalAuthSource(webBaseCtx(), types.AuthSourceIM)
		previewUnscoped := types.ResolveEffectiveCapabilities(types.EffectiveCapabilityInput{
			Agent:      agent,
			Channel:    types.CapabilityChannelIM,
			UnscopedIM: true,
		})
		reqUnscoped := &types.QARequest{
			Session:          &types.Session{ID: "s-feishu", TenantID: 7, IMPlatform: "feishu"},
			CustomAgent:      agent,
			WebSearchEnabled: true,
		}
		cfgUnscoped, err := sessSvc.buildAgentConfig(unscopedCtx, reqUnscoped, &types.Tenant{ID: 7}, 7)
		require.NoError(t, err)
		require.Equal(t, previewUnscoped.WebSearchEnabled, cfgUnscoped.WebSearchEnabled)
		require.Equal(t, previewUnscoped.MCPEnabled, cfgUnscoped.MCPSelectionMode != "none")
		require.Equal(t, previewUnscoped.SkillsEnabled, cfgUnscoped.SkillsEnabled)
		require.Equal(t, previewUnscoped.OperationCatalogEnabled, cfgUnscoped.OperationsAgentID != "")
	})

	t.Run("embed API and MCP endpoint surfaces", func(t *testing.T) {
		sessSvc, agentSvc := makeServices(fullKB)
		agent := makeAgent(types.BuiltinWeKnoraAssistantID, true)

		// Embed blocks sandbox/skills/operation catalog, keeps MCP, honors channel WebSearch opt-in at runtime.
		embedCtx := types.WithPrincipalAuthSource(context.WithValue(t.Context(), types.TenantIDContextKey, uint64(7)), types.AuthSourceEmbed)
		embedCtx = types.WithPrincipal(embedCtx, types.EmbedSessionPrincipal(7, "ch-1", "s-embed"))
		embedReq := &types.QARequest{
			Session:          &types.Session{ID: "s-embed", TenantID: 7, OwnerAuthSource: types.AuthSourceEmbed},
			CustomAgent:      agent,
			WebSearchEnabled: true,
		}
		cfgEmbed, err := sessSvc.buildAgentConfig(embedCtx, embedReq, &types.Tenant{ID: 7}, 7)
		require.NoError(t, err)
		require.Empty(t, cfgEmbed.SandboxConfigID)
		require.False(t, cfgEmbed.SkillsEnabled)
		require.Empty(t, cfgEmbed.OperationsAgentID)
		require.NotEqual(t, "none", cfgEmbed.MCPSelectionMode)
		require.True(t, cfgEmbed.WebSearchEnabled)

		// API allows sandbox/skills/MCP/WebSearch, denies operation catalog.
		apiCtx := types.WithPrincipalAuthSource(context.WithValue(t.Context(), types.TenantIDContextKey, uint64(7)), types.AuthSourceAPITenantKey)
		apiCtx = types.WithPrincipal(apiCtx, types.Principal{Type: types.PrincipalAPITenant, ID: "7"})
		previewAPI := types.ResolveEffectiveCapabilities(types.EffectiveCapabilityInput{
			Agent:   agent,
			Channel: types.CapabilityChannelAPI,
		})
		cfgAPI, err := sessSvc.buildAgentConfig(apiCtx, &types.QARequest{
			Session:          &types.Session{ID: "s-api", TenantID: 7, OwnerAuthSource: types.AuthSourceAPITenantKey},
			CustomAgent:      agent,
			WebSearchEnabled: true,
		}, &types.Tenant{ID: 7}, 7)
		require.NoError(t, err)
		require.Equal(t, previewAPI.WebSearchEnabled, cfgAPI.WebSearchEnabled)
		require.Equal(t, previewAPI.MCPEnabled, cfgAPI.MCPSelectionMode != "none")
		require.Equal(t, previewAPI.SkillsEnabled, cfgAPI.SkillsEnabled)
		require.Equal(t, previewAPI.OperationCatalogEnabled, cfgAPI.OperationsAgentID != "")

		// AuthSourceMCPEndpoint restricts strictly to read-only KB retrieval tools.
		mcpCtx := types.WithPrincipalAuthSource(context.WithValue(t.Context(), types.TenantIDContextKey, uint64(7)), types.AuthSourceMCPEndpoint)
		mcpCtx = types.WithPrincipal(mcpCtx, types.MCPEndpointPrincipal(7, "ep-1"))
		cfgMCP, err := sessSvc.buildAgentConfig(mcpCtx, &types.QARequest{
			Session:          &types.Session{ID: "s-mcp", TenantID: 7, OwnerAuthSource: types.AuthSourceMCPEndpoint},
			CustomAgent:      agent,
			WebSearchEnabled: true,
		}, &types.Tenant{ID: 7}, 7)
		require.NoError(t, err)
		cfgMCP.SearchTargets = types.SearchTargets{&types.SearchTarget{
			Type: types.SearchTargetTypeKnowledgeBase, KnowledgeBaseID: fullKB.ID, TenantID: 7,
		}}
		cfgMCP.WritableKBIDs = []string{fullKB.ID}
		require.False(t, cfgMCP.WebSearchEnabled)
		require.Equal(t, "none", cfgMCP.MCPSelectionMode)
		require.False(t, cfgMCP.SkillsEnabled)
		require.Empty(t, cfgMCP.OperationsAgentID)
		regMCP := tools.NewToolRegistry()
		require.NoError(t, agentSvc.registerTools(mcpCtx, regMCP, cfgMCP, nil, nil, "s-mcp", nil))
		require.ElementsMatch(t, []string{
			tools.ToolSearchKnowledge,
			tools.ToolReadDocument,
			tools.ToolListDocuments,
			tools.ToolQueryKnowledgeGraph,
			tools.ToolWikiReadPage,
			tools.ToolWikiSearch,
		}, regMCP.ListTools())
	})

	t.Run("quick-answer skill-install-mode and pure agent parity", func(t *testing.T) {
		_, agentSvc := makeServices(fullKB)
		quick := makeAgent("quick-1", false)
		quick.Config.AgentMode = types.AgentModeQuickAnswer
		qCaps := types.ResolveEffectiveCapabilities(types.EffectiveCapabilityInput{
			Agent:   quick,
			Channel: types.CapabilityChannelWeb,
		})
		require.False(t, qCaps.MCPEnabled || qCaps.SandboxEnabled || qCaps.SkillsEnabled || qCaps.CollaborationEnabled)

		installCfg := &types.AgentConfig{
			SandboxConfigID: "sb-1",
			AllowedTools:    []string{tools.ToolShellExec},
		}
		installCfg.EnableSkillInstallMode(types.BuiltinSkillInstallerID, sandbox.SkillsImageRoot+"/pptx")
		installCaps, _ := agentSvc.resolveEngineCapabilities(webBaseCtx(), installCfg, nil)
		require.True(t, installCaps.SandboxEnabled)
		require.False(t, installCaps.SkillsEnabled)

		// Pure agent without KB scope: drops KB/source-browse tools, keeps todo_write iff WebSearchEnabled, keeps group extensions.
		ext, err := NewOctoAgentToolExtensions(&gorm.DB{}, agentSvc.knowledgeBaseService, agentSvc.knowledgeService, datasource.NewConnectorRegistry())
		require.NoError(t, err)
		agentSvc.productTools = ext
		for _, webOn := range []bool{false, true} {
			pureCfg := &types.AgentConfig{
				WebSearchEnabled: webOn,
				AllowedTools: []string{
					tools.ToolThinking,
					tools.ToolTodoWrite,
					tools.ToolSearchKnowledge,
					tools.ToolWikiReadPage,
					tools.ToolSourceBrowse,
					"octo_knowledge_operations",
				},
			}
			regPure := tools.NewToolRegistry()
			require.NoError(t, agentSvc.registerTools(webBaseCtx(), regPure, pureCfg, nil, nil, "s-pure", nil))
			names := regPure.ListTools()
			require.Contains(t, names, tools.ToolThinking)
			require.NotContains(t, names, tools.ToolSearchKnowledge)
			require.NotContains(t, names, tools.ToolWikiReadPage)
			require.NotContains(t, names, tools.ToolSourceBrowse)
			require.Contains(t, names, "octo_report")
			if webOn {
				require.Contains(t, names, tools.ToolTodoWrite)
				require.Contains(t, names, tools.ToolWebSearch)
			} else {
				require.NotContains(t, names, tools.ToolTodoWrite)
				require.NotContains(t, names, tools.ToolWebSearch)
			}
		}
	})
}
