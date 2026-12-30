package service

import (
	"context"
	"slices"

	"github.com/Tencent/WeKnora/internal/agent/approval"
	"github.com/Tencent/WeKnora/internal/agent/operations"
	"github.com/Tencent/WeKnora/internal/agent/tools"
	"github.com/Tencent/WeKnora/internal/logger"
	"github.com/Tencent/WeKnora/internal/models/chat"
	"github.com/Tencent/WeKnora/internal/models/rerank"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
)

type toolGroup string

const (
	toolGroupCore      toolGroup = "core"
	toolGroupRAG       toolGroup = "rag"
	toolGroupDocument  toolGroup = "document"
	toolGroupWikiRead  toolGroup = "wiki_read"
	toolGroupWikiWrite toolGroup = "wiki_write"
	toolGroupWeb       toolGroup = "web"
	toolGroupMemory    toolGroup = "memory"
	toolGroupOps       toolGroup = "ops"
	toolGroupDocs      toolGroup = "docs"
	toolGroupSandbox   toolGroup = "sandbox"
)

// ToolRegistrationContext carries the turn's resolved capability intersection
// and tool construction dependencies into declarative tool descriptors.
type ToolRegistrationContext struct {
	Ctx                 context.Context
	Config              *types.AgentConfig
	Capabilities        types.EffectiveCapabilities
	RerankModel         rerank.Reranker
	ChatModel           chat.Chat
	SessionID           string
	WikiKBIDs           []string
	WikiScopes          []tools.WikiScope
	WikiRoutes          *tools.WikiRouteResolver
	WritableWikiKBIDs   []string
	WritableWikiTenants map[string]uint64
	WebClient           interfaces.WebClient
	UserAsker           approval.UserAsker
}

// Member templates already narrow Config.AllowedTools. Apply that same
// effective list to embedded tool results, including an explicit empty list.
func (c ToolRegistrationContext) graphWikiAllowed() bool {
	if c.Config == nil || !c.Capabilities.WikiReadEnabled || !c.Capabilities.GraphSearchEnabled {
		return false
	}
	allowed := tools.EffectiveAllowedTools(c.Config.AllowedTools)
	return slices.Contains(allowed, tools.ToolWikiReadPage) && slices.Contains(allowed, tools.ToolQueryKnowledgeGraph)
}

type toolRegistrationSpec struct {
	Name              string
	Group             toolGroup
	HandledSeparately bool
	WriteRisk         *operations.Risk
	Requires          func(ToolRegistrationContext) bool
	Build             func(*agentService, ToolRegistrationContext) types.Tool
}

type kbCapabilityFacts struct {
	hasKnowledge        bool
	hasVectorKB         bool
	hasGraphKB          bool
	hasWikiKB           bool
	wikiKBIDs           []string
	wikiScopes          []tools.WikiScope
	writableWikiKBIDs   []string
	writableWikiTenants map[string]uint64
}

func resolveRuntimeCapabilityChannel(ctx context.Context, session *types.Session) (types.CapabilityChannel, bool) {
	if types.HasIMKnowledgeScope(ctx) {
		return types.CapabilityChannelIM, false
	}
	switch types.PrincipalAuthSourceFromContext(ctx) {
	case types.AuthSourceEmbed:
		return types.CapabilityChannelEmbed, false
	case types.AuthSourceIM:
		return types.CapabilityChannelIM, true
	case types.AuthSourceAPITenantKey, types.AuthSourceAPIPlatformKey,
		types.AuthSourceAPIDirectHeader, types.AuthSourceAPISignedToken,
		types.AuthSourceMCPEndpoint:
		return types.CapabilityChannelAPI, false
	}
	if p, ok := types.PrincipalFromContext(ctx); ok {
		switch p.Type {
		case types.PrincipalEmbedChannel, types.PrincipalEmbedSession,
			types.PrincipalEmbedVisitor, types.PrincipalEmbedUser:
			return types.CapabilityChannelEmbed, false
		case types.PrincipalIMUser:
			return types.CapabilityChannelIM, true
		case types.PrincipalAPITenant, types.PrincipalAPIPlatform,
			types.PrincipalAPIExternalUser, types.PrincipalMCPEndpoint:
			return types.CapabilityChannelAPI, false
		}
	}
	if session != nil && session.IMPlatform != "" {
		return types.CapabilityChannelIM, true
	}
	return types.CapabilityChannelWeb, false
}

func imPublicWebAuthorized(ctx context.Context) bool {
	return types.IMPublicWebAuthorizer(ctx) != nil && tools.WebEgressGuardFromContext(ctx) != nil
}

func isMCPEndpointRequest(ctx context.Context) bool {
	if types.PrincipalAuthSourceFromContext(ctx) == types.AuthSourceMCPEndpoint {
		return true
	}
	p, ok := types.PrincipalFromContext(ctx)
	return ok && p.Type == types.PrincipalMCPEndpoint
}

func detectKBCapabilityFacts(
	ctx context.Context,
	config *types.AgentConfig,
	snapshot *agentKnowledgeBaseSnapshot,
) kbCapabilityFacts {
	facts := kbCapabilityFacts{
		hasKnowledge:        agentHasKnowledgeScope(config),
		writableWikiTenants: make(map[string]uint64),
	}
	if config == nil {
		return facts
	}
	wikiKBTenantIDs := make(map[string]uint64)
	for _, target := range config.SearchTargets {
		if target == nil || target.KnowledgeBaseID == "" {
			continue
		}
		kb, err := snapshot.resolve(ctx, target.KnowledgeBaseID, false)
		if err != nil {
			continue
		}
		if kb.IsVectorEnabled() || kb.IsKeywordEnabled() {
			facts.hasVectorKB = true
		}
		if kb.IsGraphEnabled() {
			facts.hasGraphKB = true
		}
		if kb.IsWikiEnabled() {
			facts.wikiKBIDs = append(facts.wikiKBIDs, kb.ID)
			if kb.TenantID != 0 {
				wikiKBTenantIDs[kb.ID] = kb.TenantID
			}
		}
	}
	facts.wikiKBIDs = dedupStrings(facts.wikiKBIDs)
	facts.wikiScopes = tools.NewWikiScopesFromSearchTargets(config.SearchTargets, facts.wikiKBIDs)
	scopedWikiKBIDs := make([]string, 0, len(facts.wikiScopes))
	for _, scope := range facts.wikiScopes {
		scopedWikiKBIDs = append(scopedWikiKBIDs, scope.KnowledgeBaseID)
	}
	facts.wikiKBIDs = scopedWikiKBIDs
	facts.hasWikiKB = len(facts.wikiKBIDs) > 0
	facts.writableWikiKBIDs = intersectStrings(facts.wikiKBIDs, config.WritableKBIDs)
	for _, kbID := range facts.writableWikiKBIDs {
		if tenantID := wikiKBTenantIDs[kbID]; tenantID != 0 {
			facts.writableWikiTenants[kbID] = tenantID
		}
	}
	return facts
}

func (s *agentService) resolveEngineCapabilities(
	ctx context.Context,
	config *types.AgentConfig,
	snapshot *agentKnowledgeBaseSnapshot,
) (types.EffectiveCapabilities, kbCapabilityFacts) {
	facts := detectKBCapabilityFacts(ctx, config, snapshot)
	channel, unscopedIM := resolveRuntimeCapabilityChannel(ctx, nil)
	grant, hasGrant := types.IMSandboxGrantFromContext(ctx)
	blocked := agentSandboxBlocked(ctx)
	var (
		memoryAvailable bool
		hasUserAsker    bool
	)
	if s != nil {
		if s.memoryService != nil && config != nil {
			memoryAvailable = s.memoryService.MemoryAvailable(types.ApplyAgentMemoryPreference(ctx, config.MemoryEnabled))
		}
		_, hasUserAsker = s.toolApprovalGate.(approval.UserAsker)
	}
	imWebAuthorized := imPublicWebAuthorized(ctx)
	in := types.EffectiveCapabilityInput{
		RuntimeConfig:         config,
		Channel:               channel,
		SharedAgentReadOnly:   config != nil && config.SharedAgentReadOnly,
		UnscopedIM:            unscopedIM,
		IMAllowSandboxShell:   hasGrant && grant.AllowShell,
		IMAllowSandboxSkills:  hasGrant && grant.AllowSkills,
		IMAllowProject:        hasGrant && grant.AllowProject,
		IMAllowWebSearch:      imWebAuthorized,
		HasRuntimeTurnState:   true,
		RequestWebSearch:      config != nil && config.WebSearchEnabled,
		IMPublicWebAuthorized: imWebAuthorized,
		IsMCPEndpoint:         isMCPEndpointRequest(ctx),
		SandboxBlocked:        blocked,
		SkillInstallMode:      config != nil && config.SkillInstallMode(),
		HostDesktop:           s != nil && (s.hostDesktop || s.hostSandbox != nil),
		ActivePromptSkill:     config != nil && config.SkillsEnabled && !blocked,
		MemoryAvailable:       memoryAvailable,
		HasKnowledgeScope:     facts.hasKnowledge,
		HasVectorKB:           facts.hasVectorKB,
		HasGraphKB:            facts.hasGraphKB,
		HasWikiKB:             facts.hasWikiKB,
		HasWritableWikiKB:     len(facts.writableWikiKBIDs) > 0,
		HasOriginalCatalog:    types.OriginalCatalog(ctx) != nil,
		HasUserAsker:          hasUserAsker,
	}
	return types.ResolveEffectiveCapabilities(in), facts
}

func riskPtr(r operations.Risk) *operations.Risk { return &r }

var (
	writeRisk            = riskPtr(operations.RiskWrite)
	destructiveWriteRisk = riskPtr(operations.RiskDestructive)
)

var builtinToolRegistrationSpecs = []toolRegistrationSpec{
	{
		Name:     tools.ToolThinking,
		Group:    toolGroupCore,
		Requires: func(c ToolRegistrationContext) bool { return !c.Capabilities.ReadOnlyRetrievalOnly },
		Build:    func(_ *agentService, _ ToolRegistrationContext) types.Tool { return tools.NewSequentialThinkingTool() },
	},
	{
		Name:     tools.ToolTodoWrite,
		Group:    toolGroupCore,
		Requires: func(c ToolRegistrationContext) bool { return c.Capabilities.TodoWriteEnabled },
		Build:    func(_ *agentService, _ ToolRegistrationContext) types.Tool { return tools.NewTodoWriteTool() },
	},
	{
		Name:     tools.ToolAskUser,
		Group:    toolGroupCore,
		Requires: func(c ToolRegistrationContext) bool { return c.Capabilities.AskUserEnabled && c.UserAsker != nil },
		Build:    func(_ *agentService, c ToolRegistrationContext) types.Tool { return tools.NewAskUserTool(c.UserAsker) },
	},
	{
		Name:     tools.ToolSearchConversations,
		Group:    toolGroupCore,
		Requires: func(c ToolRegistrationContext) bool { return !c.Capabilities.ReadOnlyRetrievalOnly },
		Build: func(s *agentService, c ToolRegistrationContext) types.Tool {
			// The owner is captured from the caller's identity here, not read
			// from the model's arguments, so no prompt can redirect the search
			// at somebody else's conversations.
			return tools.NewSearchConversationsTool(
				s.messageService, types.SessionOwnerIDFromContext(c.Ctx), c.SessionID)
		},
	},
	{
		Name:     tools.ToolSearchKnowledge,
		Group:    toolGroupRAG,
		Requires: func(c ToolRegistrationContext) bool { return c.Capabilities.VectorSearchEnabled },
		Build: func(s *agentService, c ToolRegistrationContext) types.Tool {
			return tools.NewSearchKnowledgeTool(
				s.knowledgeBaseService,
				s.knowledgeService,
				s.chunkService,
				c.Config.SearchTargets,
				c.RerankModel,
				s.cfg,
			).WithContextImages(c.Config.ChatModelSupportsVision).
				WithImageResourceMetaLookup(newKBImageResourceMetaLookup(s.db, c.Config.SearchTargets))
		},
	},
	{
		Name:     tools.ToolQueryKnowledgeGraph,
		Group:    toolGroupRAG,
		Requires: func(c ToolRegistrationContext) bool { return c.Capabilities.GraphSearchEnabled },
		Build: func(s *agentService, c ToolRegistrationContext) types.Tool {
			var chunkRepo interfaces.ChunkRepository
			if s.chunkService != nil {
				chunkRepo = s.chunkService.GetRepository()
			}
			tool := tools.NewQueryKnowledgeGraphTool(s.knowledgeBaseService, c.Config.SearchTargets).
				WithKnowledgeScope(s.knowledgeService).
				WithGraph(s.graphRepo, chunkRepo)
			if s.graphRepo != nil {
				history := &agentHistoryEvidence{documents: s.knowledgeService, chunks: s.chunkService, wikiPages: s.wikiPageService, targets: c.Config.SearchTargets}
				tool.WithGraphEvidenceRecorder(history.rememberWikiGraph)
				if c.graphWikiAllowed() {
					tool.WithWikiScope(c.WikiScopes).
						WithWikiEvidenceRecorder(history.rememberWiki).
						WithLinkedWikiEvidenceRecorder(history.rememberLinkedWiki)
				}
			}
			return tool
		},
	},
	{
		Name:  tools.ToolDatabaseQuery,
		Group: toolGroupRAG,
		Requires: func(c ToolRegistrationContext) bool {
			return c.Capabilities.VectorSearchEnabled && !c.Capabilities.ReadOnlyRetrievalOnly
		},
		Build: func(s *agentService, c ToolRegistrationContext) types.Tool {
			return tools.NewDatabaseQueryTool(s.db, c.Config.SearchTargets)
		},
	},
	{
		Name:  tools.ToolDataAnalysis,
		Group: toolGroupRAG,
		Requires: func(c ToolRegistrationContext) bool {
			return c.Capabilities.KnowledgeScopeEnabled && !c.Capabilities.ReadOnlyRetrievalOnly
		},
		Build: func(s *agentService, c ToolRegistrationContext) types.Tool {
			logger.Infof(c.Ctx, "Registered data_analysis tool for session: %s", c.SessionID)
			return tools.NewDataAnalysisTool(
				s.knowledgeBaseService, s.knowledgeService, s.tenantService,
				s.fileService, s.duckdb, c.SessionID, s.storageResolver,
			).WithSearchTargets(c.Config.SearchTargets)
		},
	},
	{
		Name:  tools.ToolDataSchema,
		Group: toolGroupRAG,
		Requires: func(c ToolRegistrationContext) bool {
			return c.Capabilities.KnowledgeScopeEnabled && !c.Capabilities.ReadOnlyRetrievalOnly
		},
		Build: func(s *agentService, c ToolRegistrationContext) types.Tool {
			var chunkRepo interfaces.ChunkRepository
			if s.chunkService != nil {
				chunkRepo = s.chunkService.GetRepository()
			}
			logger.Infof(c.Ctx, "Registered data_schema tool")
			return tools.NewDataSchemaTool(s.knowledgeService, chunkRepo).
				WithSearchTargets(c.Config.SearchTargets)
		},
	},
	{
		Name:     tools.ToolReadDocument,
		Group:    toolGroupDocument,
		Requires: func(c ToolRegistrationContext) bool { return c.Capabilities.DocumentReadEnabled },
		Build: func(s *agentService, c ToolRegistrationContext) types.Tool {
			history := &agentHistoryEvidence{documents: s.knowledgeService, chunks: s.chunkService, targets: c.Config.SearchTargets}
			return tools.NewReadDocumentTool(s.knowledgeService, s.chunkService, c.Config.SearchTargets).ForOriginals(c.Ctx).
				WithEvidenceRecorder(history.rememberDocument).WithDocumentEvidenceRecorder(history.rememberDocumentVersion)
		},
	},
	{
		Name:     tools.ToolListDocuments,
		Group:    toolGroupDocument,
		Requires: func(c ToolRegistrationContext) bool { return c.Capabilities.DocumentReadEnabled },
		Build: func(s *agentService, c ToolRegistrationContext) types.Tool {
			return tools.NewListDocumentsTool(s.knowledgeService, c.Config.SearchTargets).ForOriginals(c.Ctx)
		},
	},
	{
		Name:     tools.ToolWikiReadPage,
		Group:    toolGroupWikiRead,
		Requires: func(c ToolRegistrationContext) bool { return c.Capabilities.WikiReadEnabled },
		Build: func(s *agentService, c ToolRegistrationContext) types.Tool {
			history := &agentHistoryEvidence{
				documents: s.knowledgeService, chunks: s.chunkService, wikiPages: s.wikiPageService, targets: c.Config.SearchTargets,
			}
			var options []tools.WikiReadOption
			if c.graphWikiAllowed() && s.graphRepo != nil && s.chunkService != nil && s.knowledgeBaseService != nil {
				options = append(options,
					tools.WithWikiGraph(s.graphRepo, s.chunkService.GetRepository(), c.Config.SearchTargets, s.knowledgeBaseService),
					tools.WithWikiGraphEvidenceRecorder(history.rememberWikiGraph))
			}
			readTool := tools.NewWikiReadPageTool(s.wikiPageService, s.knowledgeService, c.WikiScopes, c.WikiRoutes, options...)
			if s.wikiPageService != nil && s.knowledgeService != nil {
				return tools.WithWikiReadEvidenceRecorder(readTool, history.rememberWiki)
			}
			return readTool
		},
	},
	{
		Name:     tools.ToolWikiSearch,
		Group:    toolGroupWikiRead,
		Requires: func(c ToolRegistrationContext) bool { return c.Capabilities.WikiReadEnabled },
		Build: func(s *agentService, c ToolRegistrationContext) types.Tool {
			searchTool := tools.NewWikiSearchTool(s.wikiPageService, s.knowledgeService, c.WikiScopes, c.WikiRoutes)
			if s.wikiPageService != nil && s.knowledgeService != nil {
				history := &agentHistoryEvidence{
					documents: s.knowledgeService, chunks: s.chunkService, wikiPages: s.wikiPageService, targets: c.Config.SearchTargets,
				}
				return tools.WithWikiReadEvidenceRecorder(searchTool, history.rememberWiki)
			}
			return searchTool
		},
	},
	{
		Name:  tools.ToolWikiReadIssue,
		Group: toolGroupWikiRead,
		Requires: func(c ToolRegistrationContext) bool {
			return c.Capabilities.WikiReadEnabled && !c.Capabilities.ReadOnlyRetrievalOnly
		},
		Build: func(s *agentService, c ToolRegistrationContext) types.Tool {
			return tools.NewWikiReadIssueTool(s.wikiPageService, c.WikiKBIDs)
		},
	},
	{
		Name:      tools.ToolWikiFlagIssue,
		Group:     toolGroupWikiWrite,
		WriteRisk: writeRisk,
		Requires:  func(c ToolRegistrationContext) bool { return c.Capabilities.WikiWriteEnabled },
		Build: func(s *agentService, c ToolRegistrationContext) types.Tool {
			return tools.NewWikiFlagIssueTool(s.wikiPageService, c.WritableWikiKBIDs, c.WikiRoutes).
				WithKnowledgeScope(s.knowledgeService, c.Config.SearchTargets)
		},
	},
	{
		Name:      tools.ToolWikiUpdateIssue,
		Group:     toolGroupWikiWrite,
		WriteRisk: writeRisk,
		Requires:  func(c ToolRegistrationContext) bool { return c.Capabilities.WikiWriteEnabled },
		Build: func(s *agentService, c ToolRegistrationContext) types.Tool {
			return tools.NewWikiUpdateIssueTool(s.wikiPageService, c.WritableWikiKBIDs)
		},
	},
	{
		Name:      tools.ToolWikiWritePage,
		Group:     toolGroupWikiWrite,
		WriteRisk: writeRisk,
		Requires:  func(c ToolRegistrationContext) bool { return c.Capabilities.WikiWriteEnabled },
		Build: func(s *agentService, c ToolRegistrationContext) types.Tool {
			return tools.NewWikiWritePageTool(
				s.wikiPageService, c.WritableWikiKBIDs, s.knowledgeService, c.WikiRoutes,
			).WithKnowledgeBaseTenants(c.WritableWikiTenants).
				WithSearchTargets(c.Config.SearchTargets)
		},
	},
	{
		Name:      tools.ToolWikiReplaceText,
		Group:     toolGroupWikiWrite,
		WriteRisk: writeRisk,
		Requires:  func(c ToolRegistrationContext) bool { return c.Capabilities.WikiWriteEnabled },
		Build: func(s *agentService, c ToolRegistrationContext) types.Tool {
			return tools.NewWikiReplaceTextTool(
				s.wikiPageService, c.WritableWikiKBIDs, s.knowledgeService, c.WikiRoutes,
			).WithSearchTargets(c.Config.SearchTargets)
		},
	},
	{
		Name:      tools.ToolWikiRenamePage,
		Group:     toolGroupWikiWrite,
		WriteRisk: writeRisk,
		Requires:  func(c ToolRegistrationContext) bool { return c.Capabilities.WikiWriteEnabled },
		Build: func(s *agentService, c ToolRegistrationContext) types.Tool {
			return tools.NewWikiRenamePageTool(s.wikiPageService, c.WritableWikiKBIDs, c.WikiRoutes)
		},
	},
	{
		Name:      tools.ToolWikiDeletePage,
		Group:     toolGroupWikiWrite,
		WriteRisk: destructiveWriteRisk,
		Requires:  func(c ToolRegistrationContext) bool { return c.Capabilities.WikiWriteEnabled },
		Build: func(s *agentService, c ToolRegistrationContext) types.Tool {
			return tools.NewWikiDeletePageTool(s.wikiPageService, c.WritableWikiKBIDs, c.WikiRoutes)
		},
	},
	{
		Name:     tools.ToolWebSearch,
		Group:    toolGroupWeb,
		Requires: func(c ToolRegistrationContext) bool { return c.Capabilities.WebSearchEnabled },
		Build: func(_ *agentService, c ToolRegistrationContext) types.Tool {
			search := tools.NewWebSearchTool(c.WebClient, c.Config.WebSearchMaxResults)
			if guard := tools.WebEgressGuardFromContext(c.Ctx); guard != nil {
				search.WithEgressGuard(guard)
			}
			logger.Infof(c.Ctx, "Registered web_search tool for session: %s, maxResults: %d, providerID: %s",
				c.SessionID, c.Config.WebSearchMaxResults, c.Config.WebSearchProviderID)
			return search
		},
	},
	{
		Name:     tools.ToolWebFetch,
		Group:    toolGroupWeb,
		Requires: func(c ToolRegistrationContext) bool { return c.Capabilities.WebSearchEnabled },
		Build: func(_ *agentService, c ToolRegistrationContext) types.Tool {
			fetch := tools.NewWebFetchTool(c.WebClient)
			if guard := tools.WebEgressGuardFromContext(c.Ctx); guard != nil {
				fetch.WithEgressGuard(guard)
			}
			logger.Infof(c.Ctx, "Registered web_fetch tool for session: %s", c.SessionID)
			return fetch
		},
	},
	{
		Name:     tools.ToolSearchMemory,
		Group:    toolGroupMemory,
		Requires: func(c ToolRegistrationContext) bool { return c.Capabilities.MemorySearchEnabled },
		Build: func(s *agentService, _ ToolRegistrationContext) types.Tool {
			return tools.NewSearchMemoryTool(s.memoryService)
		},
	},
	{Name: tools.ToolShellExec, Group: toolGroupSandbox, HandledSeparately: true},
	{Name: tools.ToolReadFile, Group: toolGroupSandbox, HandledSeparately: true},
	{Name: tools.LegacyToolReadSkill, Group: toolGroupSandbox, HandledSeparately: true},
	{Name: tools.LegacyToolExecuteSkillScript, Group: toolGroupSandbox, HandledSeparately: true},
	{Name: tools.ToolListSandboxFiles, Group: toolGroupSandbox, HandledSeparately: true},
	{Name: tools.LegacyToolReadSandboxFile, Group: toolGroupSandbox, HandledSeparately: true},
	{Name: tools.ToolWriteSandboxFile, Group: toolGroupSandbox, HandledSeparately: true},
	{Name: tools.ToolEditSandboxFile, Group: toolGroupSandbox, HandledSeparately: true},
}

var builtinToolRegistrationByName = func() map[string]toolRegistrationSpec {
	m := make(map[string]toolRegistrationSpec, len(builtinToolRegistrationSpecs))
	for _, spec := range builtinToolRegistrationSpecs {
		m[spec.Name] = spec
	}
	return m
}()
