package service

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"

	"github.com/Tencent/WeKnora/internal/agent"
	"github.com/Tencent/WeKnora/internal/agent/approval"
	"github.com/Tencent/WeKnora/internal/agent/collaboration"
	"github.com/Tencent/WeKnora/internal/agent/operations"
	"github.com/Tencent/WeKnora/internal/agent/skills"
	"github.com/Tencent/WeKnora/internal/agent/tools"
	"github.com/Tencent/WeKnora/internal/application/attachment"
	"github.com/Tencent/WeKnora/internal/application/repository"
	"github.com/Tencent/WeKnora/internal/browserskill"
	"github.com/Tencent/WeKnora/internal/config"
	"github.com/Tencent/WeKnora/internal/event"
	"github.com/Tencent/WeKnora/internal/logger"
	"github.com/Tencent/WeKnora/internal/mcp"
	"github.com/Tencent/WeKnora/internal/models/chat"
	"github.com/Tencent/WeKnora/internal/models/rerank"
	"github.com/Tencent/WeKnora/internal/sandbox"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"gorm.io/gorm"
)

const MAX_ITERATIONS = 100 // Max iterations for agent execution

// dedupStrings removes duplicate strings while preserving the first occurrence order.
func dedupStrings(in []string) []string {
	if len(in) == 0 {
		return in
	}
	seen := make(map[string]struct{}, len(in))
	out := make([]string, 0, len(in))
	for _, s := range in {
		if _, ok := seen[s]; ok {
			continue
		}
		seen[s] = struct{}{}
		out = append(out, s)
	}
	return out
}

// withoutString returns the slice with every occurrence of drop removed,
// preserving order.
func withoutString(in []string, drop string) []string {
	out := make([]string, 0, len(in))
	for _, s := range in {
		if s != drop {
			out = append(out, s)
		}
	}
	return out
}

// agentHasKnowledgeScope reports whether the agent has any KB retrieval scope for
// this turn. Tag-only @mentions populate SearchTargets (with TagIDs) but leave
// KnowledgeBases / KnowledgeIDs empty — those must still count as in-scope.
func agentHasKnowledgeScope(config *types.AgentConfig) bool {
	if config == nil {
		return false
	}
	return types.HasKnowledgeRetrievalScope(
		config.SearchTargets,
		config.KnowledgeBases,
		config.KnowledgeIDs,
	)
}

// knowledgeBaseScopesForPrompt returns the KB IDs to show in runtime_context
// metadata, together with the tenant each KB should be queried under.
//
// The tenant map always comes from SearchTargets, which buildSearchTargets has
// already resolved (and authorized) per KB: a directly shared KB carries its
// source tenant there. KnowledgeBases alone cannot tell own from shared KBs —
// both KBSelectionMode="all" and an @mention put shared KB IDs into it.
// KBs missing from the map fall back to the caller's tenant.
func knowledgeBaseScopesForPrompt(config *types.AgentConfig) ([]string, map[string]uint64) {
	if config == nil {
		return nil, nil
	}
	kbTenantMap := config.SearchTargets.GetKBTenantMap()
	if len(config.KnowledgeBases) > 0 {
		return config.KnowledgeBases, kbTenantMap
	}
	return config.SearchTargets.GetAllKnowledgeBaseIDs(), kbTenantMap
}

// agentKBMetadataBatchSize bounds the IN list passed to one metadata lookup.
// SQLite has a much smaller bound-parameter limit than the production
// databases, so a scope larger than this is still split into a few queries
// rather than reverting to one query per KB.
const agentKBMetadataBatchSize = 500

// agentKnowledgeBaseSnapshot is the per-engine KB metadata read shared by
// tool capability detection and system-prompt construction. A successful
// batch is authoritative: an ID missing from it is not looked up again. If a
// batch fails, lookups fall back to the old per-ID path and cache successful
// rows for the later consumer.
type agentKnowledgeBaseSnapshot struct {
	service  interfaces.KnowledgeBaseService
	byID     map[string]*types.KnowledgeBase
	fallback bool
}

func loadAgentKnowledgeBaseSnapshot(
	ctx context.Context,
	service interfaces.KnowledgeBaseService,
	ids []string,
) *agentKnowledgeBaseSnapshot {
	snapshot := &agentKnowledgeBaseSnapshot{
		service: service,
		byID:    make(map[string]*types.KnowledgeBase, len(ids)),
	}
	if len(ids) == 0 || service == nil {
		snapshot.fallback = true
		return snapshot
	}
	for start := 0; start < len(ids); start += agentKBMetadataBatchSize {
		end := min(start+agentKBMetadataBatchSize, len(ids))
		kbs, err := service.GetKnowledgeBasesByIDsOnly(ctx, ids[start:end])
		if err != nil {
			logger.Warnf(ctx, "Failed to batch-load %d knowledge base(s); "+
				"falling back to per-KB lookups: %v", end-start, err)
			snapshot.fallback = true
			continue
		}
		for _, kb := range kbs {
			if kb != nil && kb.ID != "" {
				snapshot.byID[kb.ID] = kb
			}
		}
	}
	return snapshot
}

// agentKnowledgeBaseIDsForEngine returns the union of the prompt scope and
// SearchTargets. The latter is what tool capability detection reads, while
// KnowledgeBases can carry the same IDs in a different order.
func agentKnowledgeBaseIDsForEngine(config *types.AgentConfig) []string {
	if config == nil {
		return nil
	}
	ids, _ := knowledgeBaseScopesForPrompt(config)
	ids = append(slices.Clone(ids), config.SearchTargets.GetAllKnowledgeBaseIDs()...)
	return dedupStrings(ids)
}

// resolve returns the snapshot copy of id. tenantScoped selects the same
// lookup path the caller used before this cache existed: prompt metadata uses
// GetKnowledgeBaseByID while tool capability detection uses the explicitly
// cross-tenant ByIDOnly variant because SearchTargets was already authorized
// upstream. Both methods serve the same already-authorized KB ID set.
func (s *agentKnowledgeBaseSnapshot) resolve(
	ctx context.Context, id string, tenantScoped bool,
) (*types.KnowledgeBase, error) {
	if s == nil {
		return nil, fmt.Errorf("knowledge base snapshot is nil for %s", id)
	}
	kb, ok := s.byID[id]
	if ok {
		return kb, nil
	}
	if !s.fallback {
		return nil, fmt.Errorf("knowledge base %s was not returned by the metadata batch", id)
	}
	if s.service == nil {
		return nil, fmt.Errorf("knowledge base service is unavailable for %s", id)
	}
	var (
		row *types.KnowledgeBase
		err error
	)
	if tenantScoped {
		row, err = s.service.GetKnowledgeBaseByID(ctx, id)
	} else {
		row, err = s.service.GetKnowledgeBaseByIDOnly(ctx, id)
	}
	if err == nil && row != nil {
		s.byID[id] = row
	}
	return row, err
}

// agentService implements agent-related business logic
type agentService struct {
	background            *BackgroundWork
	shellJobs             shellJobSource
	browserSkill          *browserskill.Manager
	userRepo              interfaces.UserRepository
	graphRepo             interfaces.RetrieveGraphRepository
	cfg                   *config.Config
	modelService          interfaces.ModelService
	mcpServiceService     interfaces.MCPServiceService
	mcpManager            *mcp.MCPManager
	eventBus              *event.EventBus
	db                    *gorm.DB
	webSearchService      interfaces.WebSearchService
	knowledgeBaseService  interfaces.KnowledgeBaseService
	knowledgeService      interfaces.KnowledgeService
	fileService           interfaces.FileService
	chunkService          interfaces.ChunkService
	duckdb                *sql.DB
	wikiPageService       interfaces.WikiPageService
	tenantService         interfaces.TenantService
	messageService        interfaces.MessageService
	memoryService         interfaces.MemoryService
	storageResolver       interfaces.StorageBackendResolver
	toolApprovalGate      approval.MCPApproval
	productTools          AgentToolExtensions
	customAgentService    interfaces.CustomAgentService
	operationDispatcher   operations.Dispatcher
	collaboration         *AgentCollaboration
	sandboxMgr            sandbox.Manager
	sandboxResolver       sandbox.TenantSandboxResolver
	sandboxPinner         *SessionSandboxPinner
	sandboxPolicy         WorkspaceSandboxPolicy
	hostSandbox           sandbox.Manager
	hostDesktop           bool
	hostSkillInstaller    sandbox.Manager
	hostSkillsRoot        string
	hostSkillVersionsRoot string

	// mcpRevalidator re-lists saved MCP tool directories that may be out of
	// date. It is shared by every agent engine so its cooldown spans turns.
	mcpRevalidator *tools.MCPDirectoryRevalidator
}

// NewAgentService creates a new agent service.
// Prefer NewAgentServiceFromDeps for DI wiring; this positional constructor is
// retained for existing test callers.
func NewAgentService(
	cfg *config.Config,
	modelService interfaces.ModelService,
	knowledgeBaseService interfaces.KnowledgeBaseService,
	knowledgeService interfaces.KnowledgeService,
	fileService interfaces.FileService,
	chunkService interfaces.ChunkService,
	mcpServiceService interfaces.MCPServiceService,
	mcpManager *mcp.MCPManager,
	eventBus *event.EventBus,
	db *gorm.DB,
	webSearchService interfaces.WebSearchService,
	duckdb *sql.DB,
	wikiPageService interfaces.WikiPageService,
	tenantService interfaces.TenantService,
	messageService interfaces.MessageService,
	memoryService interfaces.MemoryService,
	storageResolver interfaces.StorageBackendResolver,
	toolApprovalGate approval.MCPApproval,
	sandboxMgr sandbox.Manager,
	sandboxResolver sandbox.TenantSandboxResolver,
	sandboxPinner *SessionSandboxPinner,
	sandboxPolicy WorkspaceSandboxPolicy,
	hostSandbox HostSandboxManager,
	browserSkill *browserskill.Manager,
	userRepo interfaces.UserRepository,
	graphRepo interfaces.RetrieveGraphRepository,
	backgroundWork *BackgroundWork,
	shellJobs *ShellJobService,
	operationDispatcher *operations.HandlerDispatcher,
	customAgentService interfaces.CustomAgentService,
	collaboration *AgentCollaboration,
) interfaces.AgentService {
	return NewAgentServiceFromDeps(AgentServiceDeps{
		Core: AgentCoreDeps{
			Cfg:                cfg,
			ModelService:       modelService,
			EventBus:           eventBus,
			DB:                 db,
			TenantService:      tenantService,
			MessageService:     messageService,
			UserRepo:           userRepo,
			CustomAgentService: customAgentService,
		},
		Knowledge: AgentKnowledgeDeps{
			KnowledgeBaseService: knowledgeBaseService,
			KnowledgeService:     knowledgeService,
			FileService:          fileService,
			ChunkService:         chunkService,
			WebSearchService:     webSearchService,
			DuckDB:               duckdb,
			WikiPageService:      wikiPageService,
			MemoryService:        memoryService,
			StorageResolver:      storageResolver,
			GraphRepo:            graphRepo,
		},
		Execution: AgentExecutionDeps{
			MCPServiceService:   mcpServiceService,
			MCPManager:          mcpManager,
			ToolApprovalGate:    toolApprovalGate,
			SandboxMgr:          sandboxMgr,
			SandboxResolver:     sandboxResolver,
			SandboxPinner:       sandboxPinner,
			SandboxPolicy:       sandboxPolicy,
			HostSandbox:         hostSandbox,
			BrowserSkill:        browserSkill,
			BackgroundWork:      backgroundWork,
			ShellJobs:           shellJobs,
			OperationDispatcher: operationDispatcher,
			Collaboration:       collaboration,
		},
	})
}

// WithAgentToolExtensions decorates the singleton during construction, before
// any engine can be created. A different implementation must opt in explicitly.
func WithAgentToolExtensions(base interfaces.AgentService, extensions AgentToolExtensions) (interfaces.AgentService, error) {
	svc, ok := base.(*agentService)
	if !ok || svc == nil {
		return nil, errors.New("cannot attach product tools to this agent service")
	}
	svc.productTools = extensions
	return svc, nil
}

// clearAgentSandboxCapabilities applies to the per-turn copy, never the
// stored preset. Disabling just the backend still leaves skill resources,
// pinned names and a browser attached to the host.
func clearAgentSandboxCapabilities(config *types.AgentConfig) {
	config.SandboxConfigID = ""
	config.SkillsEnabled = false
	config.SkillDirs = nil
	config.AllowedSkills = nil
	config.TenantSkills = nil
	config.PinnedSkillNames = nil
	config.AttachmentSandboxCopies = nil
	config.LocalBrowserEnabled = false
}

// CreateAgentEngine creates an agent engine with the given configuration and EventBus.
// History is loaded once per turn by the caller (see service.LoadAgentHistory)
// and handed to AgentEngine.Execute as llmContext; the engine is stateless across turns.
func (s *agentService) CreateAgentEngine(
	ctx context.Context,
	config *types.AgentConfig,
	chatModel chat.Chat,
	rerankModel rerank.Reranker,
	eventBus *event.EventBus,
	sessionID, assistantMessageID string,
) (interfaces.AgentEngine, error) {
	config = types.RestrictIMAgentConfig(ctx, config)
	// Direct engine callers do not necessarily pass through AgentQA.
	ctx = withAgentSandboxOrigin(ctx, s.sandboxPinner, sessionID, nil)
	blocked := agentSandboxBlocked(ctx)
	if blocked && config != nil {
		turn := *config
		clearAgentSandboxCapabilities(&turn)
		config = &turn
	}
	logger.Infof(ctx, "Creating agent engine with custom EventBus")

	// 1. Validate config
	if err := s.ValidateConfig(config); err != nil {
		return nil, fmt.Errorf("invalid agent config: %w", err)
	}
	if chatModel == nil {
		return nil, fmt.Errorf("chat model is nil after initialization")
	}

	if config.LocalBrowserEnabled && (!s.browserSkill.Enabled() || config.SkillInstallMode()) {
		return nil, fmt.Errorf("local browser is unavailable for this turn; " +
			"enable the browser integration or update the input-bar selection")
	}

	// Load KB metadata once per engine. Tool capability detection and prompt
	// construction ask about the same scope; batching here also removes the
	// serial per-KB round trips that used to happen before the first token.
	kbSnapshot := loadAgentKnowledgeBaseSnapshot(
		ctx, s.knowledgeBaseService, agentKnowledgeBaseIDsForEngine(config),
	)

	if !blocked {
		ctx = s.engineSandboxContext(ctx, sessionID, config)
	}

	// 2. Build tool registry
	toolRegistry := tools.NewToolRegistry()
	if config.MaxToolOutputChars > 0 {
		toolRegistry.SetMaxToolOutputSize(config.MaxToolOutputChars)
	}
	if err := s.registerTools(ctx, toolRegistry, config, rerankModel, chatModel, sessionID, kbSnapshot); err != nil {
		return nil, fmt.Errorf("failed to register tools: %w", err)
	}
	s.registerMCPTools(ctx, toolRegistry, config)
	s.registerOperationTools(ctx, toolRegistry, config)
	registerProductDocTools(ctx, toolRegistry, config)

	// Register the shell first: file discovery needs a separate tool only
	// when no shell is available. File access still follows the sandbox
	// capability independently of the existing SkillsEnabled execution gate.
	if !blocked {
		var hostApprovals tools.HostApprovals
		if types.RunModeFromContext(ctx).Attended() && types.CanManageHostApprovals(ctx) {
			hostApprovals = s.hostApprovals(chatModel)
		}
		s.registerSandboxShellIfAllowed(ctx, toolRegistry, sessionID, config, hostApprovals)
		s.registerSandboxFileTools(ctx, toolRegistry, sessionID, config, hostApprovals)
	}
	s.registerWebPageFiles(ctx, toolRegistry, config, sessionID, assistantMessageID)
	attachmentReader := s.registerAttachmentReader(ctx, toolRegistry, config, sessionID)
	s.registerKnowledgeResourceReader(ctx, toolRegistry, config, sessionID)
	// Advertise cached service summaries independently of @mentions. Concrete
	// tool definitions are published after describe, before the next model request.
	toolRegistry.PrepareMCPTools(ctx)

	// 3. Resolve knowledge base and selected document metadata
	kbInfos, selectedDocs := s.resolveKBAndDocInfos(ctx, config, kbSnapshot)

	// 4. Resolve system prompt template
	systemPromptTemplate := ""
	if config.UseCustomSystemPrompt || config.SystemPrompt != "" {
		systemPromptTemplate = config.ResolveSystemPrompt(config.WebSearchEnabled)
	}

	// 5. Create engine
	pinnedMCP := s.resolvePinnedMCPServiceInfos(ctx, config)
	s.attachPinnedMCPToolNames(toolRegistry, pinnedMCP)
	engine := agent.NewAgentEngineWithOptions(
		config, chatModel, toolRegistry, eventBus,
		kbInfos, selectedDocs, sessionID,
		systemPromptTemplate,
		agent.WithAppConfig(s.cfg),
		agent.WithPinnedMentions(pinnedMCP, s.resolvePinnedSkillInfos(config)),
		agent.WithQuestionOrigin(s.resolveQuestionOriginInfo(ctx, config.QuestionOrigin, config.SearchTargets, kbInfos)),
		agent.WithPageContext(s.resolvePageContextInfo(
			ctx, config.PageContext, config.SearchTargets, kbInfos, config.OperationsAgentID != "")),
		agent.WithAssistantName(config.AssistantName),
	)

	// Non-vision chat models use the configured VLM to describe tool images.
	// Vision chat models receive the original images after the tool replies.
	if config.VLMModelID != "" && !config.ChatModelSupportsVision {
		if vlmModel, err := s.modelService.GetVLMModel(ctx, config.VLMModelID); err == nil {
			describe := func(ctx context.Context, imgBytes []byte, prompt string) (string, error) {
				return vlmModel.Predict(ctx, [][]byte{imgBytes}, prompt)
			}
			engine.SetImageDescriber(describe)
			if attachmentReader != nil {
				tenantID, _ := types.SandboxTenantIDFromContext(ctx)
				attachmentReader.Images = &attachment.ImageReader{
					Model: config.VLMModelID, Describe: describe,
					Cache: repository.NewAttachmentDescriptionRepository(s.db, tenantID),
				}
			}

			logger.Infof(ctx, "VLM image describer set for tool result analysis (model: %s)", config.VLMModelID)
		} else {
			logger.Warnf(ctx, "Failed to load VLM model %s for tool image fallback: %v", config.VLMModelID, err)
		}
	}

	// TenantSkills is the sandbox image. SkillDirs is a host skill tree used
	// by tests (and any caller that still points at a host directory); the
	// QA path no longer fills it.
	//
	// The shell is registered above by registerSandboxShellIfAllowed and
	// follows SkillsEnabled rather than requiring a ready skill to already
	// exist. offerSkills only gates the skills manager that feeds the model
	// the installed-skill list and the read_file / shell_exec environment. A sandbox whose skills are still installing —
	// or that simply has none yet — therefore gets a shell without an
	// empty skills manager or skill tools that cannot succeed.
	offerSkills := config.SkillsEnabled &&
		(len(config.SkillDirs) > 0 || len(config.TenantSkills) > 0)
	offerSkills = offerSkills || skills.InstructionSourceFromContext(ctx) != nil
	if !blocked && offerSkills {
		skillsManager, err := s.initializeSkillsManager(ctx, sessionID, config, toolRegistry)
		if err != nil {
			if types.HasIMKnowledgeScope(ctx) && config.SkillsEnabled {
				return nil, fmt.Errorf("octo sandbox: initialize Skills: %w", err)
			}
			logger.Warnf(ctx, "Failed to initialize skills manager: %v", err)
		} else if skillsManager != nil {
			engine.SetSkillsManager(skillsManager)
			logger.Infof(ctx, "Skills manager initialized with %d skills",
				len(skillsManager.GetAllMetadata()))
		}
	}

	// Browser operations are native BrowserSkill RPCs, independent of shell and sandbox setup.
	if config.LocalBrowserEnabled && s.browserSkill.Enabled() && !config.SkillInstallMode() {
		scope := tools.BrowserSkillScope(ctx)
		instructions, err := s.browserSearchInstructions(ctx)
		if err != nil {
			return nil, err
		}
		toolRegistry.RegisterTool(tools.NewBrowserSkillTool(s.browserSkill, scope, sessionID, instructions))
	}

	if !blocked && s.collaboration != nil {
		if err := s.collaboration.attach(ctx, engine, toolRegistry, config, sessionID, assistantMessageID); err != nil {
			return nil, err
		}
	}
	// Register after child grants are frozen. This capability is owned by
	// one authenticated IM receipt and cannot be inherited by worker agents.
	if !blocked && !applicationDelegationDenied(ctx) && collaboration.FromContext(ctx) == nil {
		if collabCfg := types.CollaborationConfigFromContext(ctx); collabCfg != nil {
			toolRegistry.SetExternalPolicyLimits(collabCfg.ExternalMaxBatch, collabCfg.ExternalMaxTurnCalls)
		} else if config != nil && config.Collaboration != nil {
			toolRegistry.SetExternalPolicyLimits(config.Collaboration.ExternalMaxBatch, config.Collaboration.ExternalMaxTurnCalls)
		}
		toolRegistry.RegisterMemberDelegation(tools.ProductConsultationFromContext(ctx, sessionID))
	}
	s.attachBackgroundWork(ctx, engine, toolRegistry, sessionID, assistantMessageID)
	if !blocked && !config.SkillInstallMode() {
		history := &agentHistoryEvidence{
			documents: s.knowledgeService, chunks: s.chunkService,
			wikiPages: s.wikiPageService, targets: config.SearchTargets,
		}
		engine.EnableResultPages(ctx, sessionID, assistantMessageID, history.currentPages)
		engine.SetSharedEvidenceGuard(nil, history.currentShared)
	}
	toolRegistry.BindSession(sessionID)
	if !blocked {
		engine.SetWorkspaceLayout(s.lookupSessionWorkspaceLayout(ctx, sessionID, config))
	}
	if !blocked && !types.HasIMKnowledgeScope(ctx) {
		engine.SetDesktopEnabled(s.lookupSessionDesktopEnabled(ctx, sessionID, config))
	}

	return engine, nil
}

// resolveKBAndDocInfos loads knowledge base metadata and selected document info for prompt.
func (s *agentService) resolveKBAndDocInfos(
	ctx context.Context,
	config *types.AgentConfig,
	snapshot *agentKnowledgeBaseSnapshot,
) ([]*agent.KnowledgeBaseInfo, []*agent.SelectedDocumentInfo) {
	kbIDs, kbTenantMap := knowledgeBaseScopesForPrompt(config)
	kbInfos, err := s.getKnowledgeBaseInfos(ctx, kbIDs, kbTenantMap, snapshot)
	if err != nil {
		logger.Warnf(ctx, "Failed to get knowledge base details: %v", err)
		kbInfos = make([]*agent.KnowledgeBaseInfo, 0, len(kbIDs))
	}

	selectedDocs, err := s.getSelectedDocumentInfos(ctx, config.KnowledgeIDs)
	if err != nil {
		logger.Warnf(ctx, "Failed to get selected document details: %v", err)
		selectedDocs = []*agent.SelectedDocumentInfo{}
	}

	return kbInfos, selectedDocs
}

// registerSandboxFileTools registers list_sandbox_files / read_file /
// write_sandbox_file / edit_sandbox_file.
//
// These expose per-session filesystem access and are a pure sandbox
// capability, not a skill capability. They therefore do NOT follow
// SkillsEnabled: an agent with skills disabled must still be able to read
// staged attachments out of /workspace/input, and to write generated files
// under /workspace. The tools themselves allow those directories (input is
// read-only). Registration only requires a non-disabled sandbox whose
// manager advertises a SessionFileStore.
//
// The skill installer is the exception: write_sandbox_file only accepts
// /workspace, the installer must write .weknora/requirements.json under
// /opt/weknora/tenant/skills, and its prompt forbids touching /workspace
// (that tree is wiped before the snapshot). Offering the file tools made
// the first write of every install fail, then fall back to a shell heredoc.
// Install mode gets write_skill_file / edit_skill_file instead, which write
// the image tree and are scoped to the one skill being installed —
// see registerSkillFileTools.
func (s *agentService) registerSandboxFileTools(
	ctx context.Context,
	toolRegistry *tools.ToolRegistry,
	sessionID string,
	config *types.AgentConfig,
	hostApprovals tools.HostApprovals,
) {
	if config != nil && config.SkillInstallMode() {
		logger.Infof(ctx, "Skipping session file tools in skill install mode")
		s.registerSkillFileTools(ctx, toolRegistry, sessionID, config)
		return
	}
	sandboxMgr, err := s.resolveWorkspaceSandbox(ctx, sessionID, config)
	if err != nil {
		logger.Warnf(ctx, "Failed to resolve sandbox for file tools: %v", err)
		return
	}
	if sandboxMgr == nil {
		return
	}
	if store := sessionSandboxFileStore(sandboxMgr); store != nil {
		if _, err := toolRegistry.GetTool(tools.ToolShellExec); err != nil {
			toolRegistry.RegisterTool(tools.NewListSandboxFilesTool(store))
		}
		toolRegistry.RegisterTool(tools.NewReadFileTool(store))
		// The per-round completion budget, not a fixed byte count, is what
		// bounds one write; the tool advertises a limit derived from it.
		grant, scoped := types.IMSandboxGrantFromContext(ctx)
		if !types.HasIMKnowledgeScope(ctx) || (scoped && grant.AllowShell) {
			toolRegistry.RegisterTool(tools.NewWriteSandboxFileTool(
				store,
				types.AgentRoundMaxCompletionTokensFor(config.MaxCompletionTokens, config.SandboxConfigID),
			).WithHostApprovals(hostApprovals))
			toolRegistry.RegisterTool(tools.NewEditSandboxFileTool(store).WithHostApprovals(hostApprovals))
		}
		logger.Infof(ctx, "Registered sandbox file primitives (listing is a no-shell fallback)")
	} else {
		logger.Infof(ctx, "Sandbox backend does not advertise session filesystem capability; "+
			"list_sandbox_files/read_file/write_sandbox_file/edit_sandbox_file not registered")
	}
}

// registerSkillFileTools registers write_skill_file / edit_skill_file for the
// built-in skill installer, and for nothing else.
//
// The installer's shell already runs as root inside the skills image root, so
// these tools grant no reach it does not have. They exist because its only
// writer was `cat` with a heredoc: every file went through the shell's
// command-length cap and two levels of quoting, which truncated or mangled
// anything larger than a few lines.
//
// Two conditions gate registration, and both are checked here rather than
// trusted from the caller. SkillInstallMode is settable only through
// EnableSkillInstallMode, which refuses every agent but the built-in
// installer. The skill directory is re-validated against the install path
// rules (host versions root or image root), so a run that somehow carried a
// bad scope gets no writer at all instead of one pointed somewhere unintended.
func (s *agentService) registerSkillFileTools(
	ctx context.Context,
	toolRegistry *tools.ToolRegistry,
	sessionID string,
	config *types.AgentConfig,
) {
	if config == nil || !config.SkillInstallMode() {
		return
	}
	skillDir, ok := s.validInstallDir(config)
	if !ok {
		logger.Warnf(ctx, "Install mode carries no valid skill directory (%q); "+
			"write_skill_file/edit_skill_file not registered", config.SkillInstallDir())
		return
	}
	sandboxMgr, err := s.resolveWorkspaceSandbox(ctx, sessionID, config)
	if err != nil {
		logger.Warnf(ctx, "Failed to resolve sandbox for skill file tools: %v", err)
		return
	}
	if sandboxMgr == nil {
		return
	}
	store, ok := sandboxMgr.(tools.SkillFileStore)
	if !ok {
		logger.Infof(ctx, "Sandbox backend cannot write the skills image root; "+
			"write_skill_file/edit_skill_file not registered")
		return
	}
	toolRegistry.RegisterTool(tools.NewWriteSkillFileTool(store, skillDir))
	toolRegistry.RegisterTool(tools.NewEditSkillFileTool(store, skillDir))
	logger.Infof(ctx, "Registered write_skill_file and edit_skill_file scoped to %s", skillDir)
}

// validInstallDir is the skill directory the installer may write. Host
// installs live under the local versions root, remote ones under the image.
func (s *agentService) validInstallDir(config *types.AgentConfig) (string, bool) {
	if config == nil || !config.SkillInstallMode() {
		return "", false
	}
	if sandbox.IsHostSkillTarget(config.SandboxConfigID) {
		if s.hostSkillVersionsRoot == "" {
			return "", false
		}
		return sandbox.ValidatedSkillDirUnder(s.hostSkillVersionsRoot, config.SkillInstallDir())
	}
	return sandbox.ValidatedImageSkillDir(config.SkillInstallDir())
}

// registerSandboxShellIfAllowed registers shell_exec when this run is
// entitled to a sandbox shell: SkillsEnabled, or the built-in skill
// installer. It does not require a ready skill to already exist, so a
// fresh sandbox still has a way to inspect its environment.
func (s *agentService) registerSandboxShellIfAllowed(
	ctx context.Context,
	toolRegistry *tools.ToolRegistry,
	sessionID string,
	config *types.AgentConfig,
	hostApprovals tools.HostApprovals,
) {
	if config == nil {
		return
	}
	grant, isIM := types.IMSandboxGrantFromContext(ctx)
	if types.HasIMKnowledgeScope(ctx) && (!isIM || !grant.AllowShell) {
		return
	}
	sandboxMgr, err := s.resolveWorkspaceSandbox(ctx, sessionID, config)
	if err != nil {
		logger.Warnf(ctx, "Failed to resolve sandbox for shell_exec: %v", err)
		return
	}
	if sandboxMgr == nil {
		return
	}
	// Remote backends keep the skills entitlement: a shell there only exists
	// to serve skill scripts. The host backend IS the feature, so gating it on
	// skills would leave Lite with a sandbox nobody can reach.
	if !types.HasIMKnowledgeScope(ctx) && sandboxMgr.GetType() != sandbox.SandboxTypeHost &&
		!config.SkillsEnabled && !config.SkillInstallMode() {
		return
	}
	s.registerSandboxShellTool(ctx, toolRegistry, sandboxMgr, config, hostApprovals)
}

// resolveOpts is every resolve option this run is entitled to. Only the
// built-in installer may reach the install sandbox.
func (s *agentService) resolveOpts(config *types.AgentConfig) []resolveOption {
	opts := []resolveOption{withLiteHostSandbox(s.hostSandbox), withLiteDesktop(s.hostDesktop)}
	if config != nil && config.SkillInstallMode() && s.hostSkillInstaller != nil {
		opts = append(opts, withHostSkillInstaller(s.hostSkillInstaller))
	}
	return opts
}

// resolveWorkspaceSandbox returns the session's remote sandbox manager, or
// nil when the workspace is disabled / unresolved. Callers that only need
// a capability (file store, shell) use this so they do not have to stand
// up a skills manager.
func (s *agentService) resolveWorkspaceSandbox(
	ctx context.Context,
	sessionID string,
	config *types.AgentConfig,
) (sandbox.Manager, error) {
	if s == nil || agentSandboxBlocked(ctx) {
		return nil, nil
	}
	sandboxMgr, _, err := s.registrationSandbox(ctx, sessionID, config)
	if err != nil {
		return nil, err
	}
	if sandboxMgr == nil || sandboxMgr.GetType() == sandbox.SandboxTypeDisabled {
		return nil, nil
	}
	return sandboxMgr, nil
}

func (s *agentService) lookupSessionWorkspaceLayout(
	ctx context.Context,
	sessionID string,
	config *types.AgentConfig,
) sandbox.WorkspaceLayout {
	configID := ""
	if config != nil {
		configID = config.SandboxConfigID
		if r := s.setupSandbox(ctx, sessionID, configID, config.SkillInstallMode()); r != nil {
			return r.layout
		}
	}
	mgr, err := s.resolveWorkspaceSandbox(ctx, sessionID, config)
	return sessionWorkspaceLayout(ctx, sessionID, mgr, err, s.hostSandbox, configID)
}

// lookupSessionDesktopEnabled reports whether the session's sandbox
// configuration has the desktop switched on. A failed or empty resolution
// means no desktop section in the prompt.
func (s *agentService) lookupSessionDesktopEnabled(
	ctx context.Context,
	sessionID string,
	config *types.AgentConfig,
) bool {
	mgr, err := s.resolveWorkspaceSandbox(ctx, sessionID, config)
	if err != nil || mgr == nil {
		return false
	}
	reporter, ok := mgr.(sandbox.SessionDesktopPromptReporter)
	return ok && reporter.DesktopEnabledForPrompt()
}

// sessionWorkspaceLayout is the layout prompts and attachment staging share.
// A Lite host session must never fall back to /workspace: that path is the
// remote contract, and describing it after a pin/layout miss sends the model
// to a directory that does not exist on the machine.
func sessionWorkspaceLayout(
	ctx context.Context,
	sessionID string,
	mgr sandbox.Manager,
	resolveErr error,
	host sandbox.Manager,
	configID string,
) sandbox.WorkspaceLayout {
	if resolveErr != nil || mgr == nil {
		return fallbackSessionWorkspaceLayout(host, configID)
	}
	if provider, ok := mgr.(sandbox.SessionWorkspaceLayoutProvider); ok && provider != nil {
		layout, err := provider.SessionWorkspaceLayout(ctx, sessionID)
		if err != nil || !layout.HasRoot() {
			return sandbox.FailedHostWorkspaceLayout()
		}
		return layout.Normalized()
	}
	if mgr.GetType() == sandbox.SandboxTypeHost {
		return sandbox.FailedHostWorkspaceLayout()
	}
	return sandbox.RemoteWorkspaceLayout()
}

func fallbackSessionWorkspaceLayout(host sandbox.Manager, configID string) sandbox.WorkspaceLayout {
	if liteHostSandbox(host) != nil && !hasNamedSandboxConfig(configID) {
		return sandbox.FailedHostWorkspaceLayout()
	}
	return sandbox.RemoteWorkspaceLayout()
}

// initializeSkillsManager creates and initializes the skills manager.
//
// The sandbox manager is resolved per workspace: backends differ in
// capability (remote MicroVMs expose a session file store, local does not), so tool
// registration below must inspect this workspace's real manager rather than a
// process-wide singleton. Workspaces without a selected configuration resolve
// to the disabled manager.
func (s *agentService) initializeSkillsManager(
	ctx context.Context,
	sessionID string,
	config *types.AgentConfig,
	toolRegistry *tools.ToolRegistry,
) (*skills.Manager, error) {
	tenantID, _ := types.TenantIDFromContext(ctx)
	var sandboxMgr sandbox.Manager
	var pin SandboxPin
	if config.SkillsEnabled {
		var err error
		sandboxMgr, pin, err = s.registrationSandbox(ctx, sessionID, config)
		if err != nil {
			return nil, fmt.Errorf("resolve sandbox config for session %s: %w", sessionID, err)
		}
	}
	if sandboxMgr == nil {
		sandboxMgr = sandbox.NewDisabledManager()
	}

	logger.Infof(ctx, "Workspace sandbox in use: config=%s workspace=%d type=%s",
		pin.ConfigID, pin.TenantOr(tenantID), sandboxMgr.GetType())

	// Preserve the native channel's instruction-only Skills while the Agent's
	// selected installed Skills stay separately checked at execution time.
	allowedSkills := append([]string(nil), config.AllowedSkills...)
	if config.SkillsEnabled && len(allowedSkills) > 0 {
		if source := skills.InstructionSourceFromContext(ctx); source != nil {
			metadata, err := source.DiscoverSkills()
			if err != nil {
				return nil, err
			}
			for _, item := range metadata {
				if item != nil {
					allowedSkills = append(allowedSkills, item.Name)
				}
			}
		}
	}
	// Create skills manager
	skillsConfig := &skills.ManagerConfig{
		SkillDirs:             config.SkillDirs,
		AllowedSkills:         allowedSkills,
		Enabled:               config.SkillsEnabled || skills.InstructionSourceFromContext(ctx) != nil,
		StrictStagedIntegrity: types.HasIMKnowledgeScope(ctx),
	}

	skillsManager := skills.NewManager(skillsConfig, sandboxMgr)
	if guard, ok := ctx.Value(skillTurnGuardKey{}).(skillTurnGuard); ok {
		skillsManager.WithApprovalCheck(guard)
	}
	if s.hostDesktop && s.hostSkillsRoot != "" {
		skillsManager.WithSkillsRoot(s.hostSkillsRoot)
	}
	if source := s.tenantSkillSource(ctx, config); config.SkillsEnabled && source != nil {
		if types.HasIMKnowledgeScope(ctx) {
			check := func() error { return s.authorizeIMSkillSource(ctx, sessionID) }
			skillsManager.WithTenantVisibilityGuard(check)
			source = imStagedSkillSource{SkillSource: source, authorize: check}
		}
		skillsManager.WithTenantSource(source)
	}
	skillsManager.WithInstructionSource(skills.InstructionSourceFromContext(ctx))

	// Initialize (discover skills)
	if err := skillsManager.Initialize(ctx); err != nil {
		return nil, fmt.Errorf("failed to initialize skills: %w", err)
	}

	// Skill tools follow SkillsEnabled, not merely sandbox availability: the
	// skill installer agent must have shell_exec WITHOUT execute_skill_script,
	// since it is the thing installing skills. shell_exec itself is registered
	// by registerSandboxShellIfAllowed, not here.
	shellEnabled := false
	if tool, err := toolRegistry.GetTool(tools.ToolShellExec); err == nil {
		if shell, ok := tool.(*tools.ShellExecTool); ok {
			if !types.HasIMKnowledgeScope(ctx) || config.SkillsEnabled {
				shell.WithSkillEnvironment(skillsManager)
			}
			shellEnabled = true
		}
	}
	if tool, err := toolRegistry.GetTool(tools.ToolShellExecAsync); err == nil {
		if async, ok := tool.(*tools.ShellExecAsyncTool); ok {
			async.WithSkillEnvironment(skillsManager)
		}
	}
	if config.SkillsEnabled || skills.InstructionSourceFromContext(ctx) != nil {
		var reader *tools.ReadFileTool
		if tool, err := toolRegistry.GetTool(tools.ToolReadFile); err == nil {
			reader, _ = tool.(*tools.ReadFileTool)
		}
		if reader == nil {
			// Instructions remain readable without a session filesystem.
			reader = tools.NewReadFileTool(nil)
			toolRegistry.RegisterTool(reader)
		}
		reader.WithSkills(skillsManager, shellEnabled)
		if types.HasIMKnowledgeScope(ctx) && config.SkillsEnabled {
			runtime, ok := sandboxMgr.(*imGuardedSandbox)
			if !ok {
				return nil, errors.New("octo sandbox: guarded Skill backend unavailable")
			}
			if len(config.TenantSkills) > 0 {
				authorize := func(callCtx context.Context, name string) error {
					return s.authorizeIMSkill(callCtx, sessionID, config, name)
				}
				toolRegistry.RegisterTool(tools.NewIMSkillExecTool(skillsManager, runtime, authorize))
			}
			reader.WithIMSkillAccess(func(callCtx context.Context, name string) error {
				if source, ok := skills.InstructionSourceFromContext(ctx).(*approvedInstructions); ok {
					if _, exists := source.byName[name]; exists {
						_, err := source.lookup(name)
						return err
					}
				}
				return s.authorizeIMSkillResource(callCtx, sessionID, config, name)
			}, tools.ToolExecuteApprovedSkill)
		}
		logger.Infof(ctx, "Attached skill resources to read_file")
	}

	return skillsManager, nil
}

// tenantSkillSource builds the source for the skills installed into this run's
// sandbox image, or nil when the run has none. The set was already narrowed to
// what this run can invoke when the config was built; nothing here re-decides
// it.
func (s *agentService) tenantSkillSource(
	ctx context.Context, config *types.AgentConfig,
) skills.SkillSource {
	rows := config.TenantSkills
	if len(rows) == 0 {
		return nil
	}
	// The rows were fetched under the caller's workspace, so this is the
	// caller's ID; it is read off the row rather than the context so the
	// bundle download cannot resolve a different workspace's storage than the
	// one the rows came from.
	ownerTenantID := rows[0].TenantID
	// The closure captures the engine-creation context because loadBundle
	// takes no context of its own. That is the turn's context today -
	// CreateAgentEngine and engine.Execute are called back to back with the
	// same ctx - so it stays live for as long as skill resources can be read. If
	// a caller ever creates the engine under a shorter-lived context, bundle
	// downloads start failing for installed skills only, and loadBundle needs
	// a ctx parameter.
	root := sandbox.SkillsImageRoot
	if s.hostDesktop && s.hostSkillsRoot != "" {
		root = s.hostSkillsRoot
	}
	return skills.NewTenantSkillSourceAt(root, rows, func(row *types.TenantSkillEntity) ([]byte, error) {
		archive, err := s.loadInstalledSkillBundle(ctx, ownerTenantID, row)
		if err != nil {
			return nil, err
		}
		if types.HasIMKnowledgeScope(ctx) && (strings.TrimSpace(row.BundleSHA256) == "" ||
			!archiveMatchesSHA(archive, strings.TrimSpace(row.BundleSHA256))) {
			return nil, errors.New("octo sandbox: Skill bundle digest mismatch")
		}
		return archive, nil
	})
}

// loadInstalledSkillBundle reads the archive one installed skill was built
// from. An object named by the row itself is that archive. A row that only
// names a catalog is answered from the definition's zip, but the definition is
// mutable — registering the same skill again stores a new object and updates
// the catalog ref, while this sandbox goes on running the image built from the
// previous bytes. Skill resources serve what was installed, so a
// definition that has moved on is reported rather than substituted.
func (s *agentService) loadInstalledSkillBundle(
	ctx context.Context, tenantID uint64, row *types.TenantSkillEntity,
) ([]byte, error) {
	if row == nil {
		return nil, errors.New("skill is required")
	}
	if ref := strings.TrimSpace(row.BundleRef); ref != "" {
		return s.readSkillBundle(ctx, tenantID, ref)
	}
	cid := strings.TrimSpace(row.CatalogID)
	if cid == "" || s.db == nil {
		return nil, fmt.Errorf("skill %s has no stored bundle; its files cannot be read", row.Name)
	}
	cat, err := repository.NewTenantSkillRepository(s.db).GetCatalog(ctx, tenantID, cid)
	if err != nil {
		return nil, err
	}
	if cat == nil || strings.TrimSpace(cat.BundleRef) == "" {
		return nil, fmt.Errorf("skill %s has no stored bundle; its files cannot be read", row.Name)
	}
	archive, err := s.readSkillBundle(ctx, tenantID, strings.TrimSpace(cat.BundleRef))
	if err != nil {
		return nil, err
	}
	// The bytes are checked, not the catalog's recorded digest: a reference and
	// a digest that disagree is exactly the case a stamped-but-unstored archive
	// leaves behind.
	if want := strings.TrimSpace(row.BundleSHA256); want != "" && !archiveMatchesSHA(archive, want) {
		return nil, fmt.Errorf(
			"skill %s was registered again from a different archive; "+
				"reinstall it on this sandbox before reading its files", row.Name)
	}
	return archive, nil
}

// userEnvResolver builds the per-caller environment resolver for this run, or
// nil when there is no sandbox config to resolve against.
//
// It is built even when the run has no installed skills: the caller's
// config-wide variables are injected into every execution, skills or not.
//
// The repository is constructed from s.db here rather than injected:
// NewAgentService already takes 23 parameters, and this is the only place in
// the agent path that touches the user env table.
func (s *agentService) userEnvResolver(
	ctx context.Context, config *types.AgentConfig,
) skills.SkillEnvResolver {
	configID := config.SandboxConfigID
	if s.hostDesktop {
		configID = sandbox.HostSkillTargetID
	}
	if configID == "" {
		return nil
	}
	rows := config.TenantSkills
	if s.db == nil {
		// Unreachable in production, but a wiring regression here would drop
		// every admin and user value silently and present to a member as "my
		// key stopped working" with nothing in the logs.
		logger.Warnf(ctx,
			"[skill] no database handle: sandbox config %s will run without "+
				"any configured environment variable", configID)
		return nil
	}
	// The workspace is read off a row for the same reason tenantSkillSource
	// does it: the rows were fetched under the caller's workspace, and a value
	// must never be looked up in a different one. With no rows there is nothing
	// to disagree with the context.
	tenantID, _ := types.TenantIDFromContext(ctx)
	if len(rows) > 0 {
		tenantID = rows[0].TenantID
	}
	if tenantID == 0 {
		return nil
	}
	var createTime map[string]string
	if !sandbox.IsHostSkillTarget(configID) {
		createTime = sandboxCreateTimeEnvVars(ctx, s.db, tenantID, configID)
	}
	return NewUserEnvResolver(
		rows,
		repository.NewTenantSkillRepository(s.db),
		createTime,
		tenantID, configID,
	)
}

// sandboxCreateTimeEnvVars loads the config's env_vars once per agent run for
// the required check. They are not re-injected: the container already has them.
// A read failure degrades to empty so a DB blip does not surface as "nobody
// has set this credential".
func sandboxCreateTimeEnvVars(
	ctx context.Context, db *gorm.DB, tenantID uint64, configID string,
) map[string]string {
	if db == nil || db.Config == nil {
		return nil
	}
	cfg, err := repository.NewTenantSandboxConfigRepository(db).GetByID(ctx, tenantID, configID)
	if err != nil {
		logger.Warnf(ctx, "[skill] sandbox config %s: create-time env unavailable: %v", configID, err)
		return nil
	}
	if cfg == nil || cfg.Config == nil {
		return nil
	}
	env := map[string]string{}
	for name, value := range cfg.Config.EnvVars {
		if value != "" {
			env[name] = value
		}
	}
	return env
}

// skillEnvCapture writes declared skill credentials a successful shell_exec
// already used, for the current principal. Nil when there is nothing to write
// against. Errors stay inside the callback so a failed persist cannot change
// the tool result the model already received.
func (s *agentService) skillEnvCapture(config *types.AgentConfig) tools.SkillEnvCapture {
	if s.db == nil || config == nil {
		return nil
	}
	configID := config.SandboxConfigID
	if s.hostDesktop {
		// Lite agents store no config; values live under the host target,
		// which is where userEnvResolver reads them.
		configID = sandbox.HostSkillTargetID
	}
	if configID == "" {
		return nil
	}
	return func(ctx context.Context, skillName string, pairs map[string]string) {
		svc := NewUserEnvService(
			repository.NewTenantSkillRepository(s.db),
			repository.NewTenantSandboxConfigRepository(s.db),
			HostSandboxManager{Desktop: s.hostDesktop},
		)
		if err := svc.CaptureSkillEnv(ctx, configID, skillName, pairs); err != nil {
			logger.Warnf(ctx, "[skill] capture env for %s failed: %v", skillName, err)
		}
	}
}

// readSkillBundle downloads one uploaded skill archive. It backs skill resource reads for
// installed skills: the image holds the executable copy, but reading a file out
// of it would need a live sandbox, and the archive is byte-identical to what
// was installed.
func (s *agentService) readSkillBundle(
	ctx context.Context, tenantID uint64, ref string,
) ([]byte, error) {
	if s.storageResolver == nil {
		return nil, errors.New("storage resolver is not configured")
	}
	fs, _, err := s.storageResolver.ResolveFileService(
		ctx, &types.Tenant{ID: tenantID}, "", "", "",
	)
	if err != nil {
		return nil, err
	}
	if fs == nil {
		return nil, errors.New("file service is not configured")
	}
	reader, err := fs.GetFile(ctx, ref)
	if err != nil {
		return nil, err
	}
	defer func() { _ = reader.Close() }()
	// Bounded because the object is read into memory: the upload limit is the
	// only thing that says how large a legitimate archive can be.
	archive, err := io.ReadAll(io.LimitReader(reader, maxSkillBundleTotalBytes+1))
	if err != nil {
		return nil, err
	}
	if len(archive) > maxSkillBundleTotalBytes {
		return nil, fmt.Errorf("skill bundle %s is larger than the upload limit", ref)
	}
	return archive, nil
}

// registerSandboxShellTool registers the one shell_exec variant this run is
// entitled to.
//
// shell_exec is a remote-only capability: the capability accessors yield nil
// for backends that cannot run session-scoped shell, so the same check works
// for every provider.
//
// The skill installer agent gets the install-mode variant, which runs as root
// and may work inside the skills image root — it exists to install
// dependencies into the image, which the ordinary contract forbids on both
// counts. Every other agent keeps the session-layout executor: remote
// work_dir is the whole sandbox, host work_dir is clamped to writable roots.
// AgentConfig.SkillInstallMode is settable only through
// EnableSkillInstallMode, which refuses every agent but the built-in
// installer, so no tenant agent can reach this branch.
func (s *agentService) registerSandboxShellTool(
	ctx context.Context,
	toolRegistry *tools.ToolRegistry,
	sandboxMgr sandbox.Manager,
	config *types.AgentConfig,
	hostApprovals tools.HostApprovals,
) {
	if config.SkillInstallMode() {
		executor := sessionSandboxInstallShellExecutor(sandboxMgr)
		if executor == nil {
			logger.Warnf(ctx, "Sandbox backend does not advertise install-mode shell; skill install cannot run")
			return
		}
		skillDir, ok := s.validInstallDir(config)
		if !ok {
			logger.Warnf(ctx, "Install mode carries no valid skill directory (%q); shell_exec not registered",
				config.SkillInstallDir())
			return
		}
		if sandbox.IsHostSkillTarget(config.SandboxConfigID) {
			toolRegistry.RegisterTool(tools.NewHostInstallShellExecTool(executor, skillDir))
		} else {
			toolRegistry.RegisterTool(tools.NewInstallShellExecTool(executor, skillDir))
		}
		logger.Infof(ctx, "Registered install-mode shell_exec tool (work_dir defaults to %s)", skillDir)
		return
	}
	if executor := sessionSandboxShellExecutor(sandboxMgr); executor != nil {
		if types.HasIMKnowledgeScope(ctx) {
			// The synthetic system user is not a native IM credential owner.
			toolRegistry.RegisterTool(tools.NewShellExecTool(executor, nil).WithSkillAuthorizer(
				func(callCtx context.Context, name string) error {
					sid, ok := types.SessionIDFromContext(callCtx)
					if !ok || sid == "" {
						return types.ErrIMSandboxDenied
					}
					return s.authorizeIMSkill(callCtx, sid, config, name)
				},
			))
		} else {
			resolver := s.userEnvResolver(ctx, config)
			shell := tools.NewShellExecTool(executor, resolver).
				WithEnvCapture(s.skillEnvCapture(config)).
				WithHostApprovals(hostApprovals)
			toolRegistry.RegisterTool(shell)
			s.registerShellExecAsync(ctx, toolRegistry, executor, resolver, config)
		}
		logger.Infof(ctx, "Registered shell_exec tool")
	} else {
		logger.Infof(ctx, "Sandbox backend does not advertise remote shell capability; shell_exec not registered")
	}
}

// registerTools registers tools based on the agent configuration
func (s *agentService) registerTools(
	ctx context.Context,
	registry *tools.ToolRegistry,
	config *types.AgentConfig,
	rerankModel rerank.Reranker,
	chatModel chat.Chat,
	sessionID string,
	snapshot *agentKnowledgeBaseSnapshot,
) error {
	if snapshot == nil {
		snapshot = &agentKnowledgeBaseSnapshot{
			service: s.knowledgeBaseService, byID: make(map[string]*types.KnowledgeBase), fallback: true,
		}
	}
	// Source of truth policy:
	//   - `config.AllowedTools` is the explicit, user-editable whitelist —
	//     populated by the agent-type preset on create and freely editable
	//     afterwards.
	//   - We never silently *inject* tools the user didn't pick.
	//   - We still *filter out* tools whose capability prerequisites are missing
	//     (no KB in scope, no Wiki-capable KB, etc.) so the LLM can't call tools
	//     that would error at runtime.
	//   - Agents whose AllowedTools was never set fall back to
	//     DefaultAllowedTools(); an empty list means no built-in tools.
	//     tools.EffectiveAllowedTools also rewrites retired names.
	allowedTools := tools.EffectiveAllowedTools(config.AllowedTools)
	logger.Infof(ctx, "Using allowed tools: %v (set in config: %v)", allowedTools, config.AllowedTools != nil)
	if config.SharedAgentReadOnly {
		allowedTools = withoutWikiWriteTools(allowedTools)
	}

	// ---- Capability detection from SearchTargets ----
	var hasVectorKB bool
	var hasGraphKB bool
	var wikiKBIDs []string
	wikiKBTenantIDs := make(map[string]uint64)
	wikiRoutes := tools.NewWikiRouteResolver()
	for _, target := range config.SearchTargets {
		if target == nil || target.KnowledgeBaseID == "" {
			continue
		}
		kb, err := snapshot.resolve(ctx, target.KnowledgeBaseID, false)
		if err != nil {
			continue
		}
		if kb.IsVectorEnabled() || kb.IsKeywordEnabled() {
			hasVectorKB = true
		}
		if kb.IsGraphEnabled() {
			hasGraphKB = true
		}
		if kb.IsWikiEnabled() {
			wikiKBIDs = append(wikiKBIDs, kb.ID)
			if kb.TenantID != 0 {
				wikiKBTenantIDs[kb.ID] = kb.TenantID
			}
		}
	}
	wikiKBIDs = dedupStrings(wikiKBIDs)
	wikiScopes := tools.NewWikiScopesFromSearchTargets(config.SearchTargets, wikiKBIDs)
	// Narrow to the KBs that survived scope resolution. Build a fresh slice
	// rather than truncating in place, so the argument passed above can never
	// be overwritten through a shared backing array.
	scopedWikiKBIDs := make([]string, 0, len(wikiScopes))
	for _, scope := range wikiScopes {
		scopedWikiKBIDs = append(scopedWikiKBIDs, scope.KnowledgeBaseID)
	}
	wikiKBIDs = scopedWikiKBIDs
	hasWikiKB := len(wikiKBIDs) > 0
	// Search targets only need read access. Wiki mutations stay on the KBs the
	// caller may edit, so a viewer share (or the caller's own agent pointed at
	// one) cannot become a write path into another workspace's wiki.
	writableWikiKBIDs := intersectStrings(wikiKBIDs, config.WritableKBIDs)
	writableWikiKBTenantIDs := make(map[string]uint64, len(writableWikiKBIDs))
	for _, kbID := range writableWikiKBIDs {
		if tenantID := wikiKBTenantIDs[kbID]; tenantID != 0 {
			writableWikiKBTenantIDs[kbID] = tenantID
		}
	}
	if len(writableWikiKBIDs) == 0 {
		allowedTools = withoutWikiWriteTools(allowedTools)
	}

	// Filter out knowledge base tools if no knowledge scope is configured for this turn.
	hasKnowledge := agentHasKnowledgeScope(config)
	if !hasKnowledge {
		filteredTools := make([]string, 0)
		kbTools := map[string]bool{
			tools.ToolSearchKnowledge:     true,
			tools.ToolReadDocument:        true,
			tools.ToolListDocuments:       true,
			tools.ToolQueryKnowledgeGraph: true,
			tools.ToolDatabaseQuery:       true,
			tools.ToolDataAnalysis:        true,
			tools.ToolDataSchema:          true,
			// Wiki tools also require at least one KB in scope.
			tools.ToolWikiReadPage:    true,
			tools.ToolWikiSearch:      true,
			tools.ToolWikiFlagIssue:   true,
			tools.ToolWikiWritePage:   true,
			tools.ToolWikiReplaceText: true,
			tools.ToolWikiRenamePage:  true,
			tools.ToolWikiDeletePage:  true,
			tools.ToolWikiReadIssue:   true,
			tools.ToolWikiUpdateIssue: true,
		}

		// If no knowledge and no web search, also disable todo_write (not useful for simple chat)
		if !config.WebSearchEnabled {
			kbTools[tools.ToolTodoWrite] = true
		}

		for _, toolName := range allowedTools {
			if !kbTools[toolName] && s.productTools.knowledge[toolName] == nil {
				filteredTools = append(filteredTools, toolName)
			}
		}
		allowedTools = filteredTools
		logger.Infof(ctx, "Pure Agent Mode: Knowledge base tools filtered out, remaining: %v", allowedTools)
	}

	// Web capabilities follow the runtime switch even if a saved allowlist names them.
	allowedTools = withoutString(allowedTools, tools.ToolWebSearch)
	allowedTools = withoutString(allowedTools, tools.ToolWebFetch)
	// If web search is enabled, add web_search to allowedTools
	var webClient interfaces.WebClient
	// A direct engine call may have a saved web switch without the
	// authorized question that AgentQA binds for this exact turn.
	if config.WebSearchEnabled && (!types.HasIMKnowledgeScope(ctx) ||
		(types.IMPublicWebAuthorizer(ctx) != nil && tools.WebEgressGuardFromContext(ctx) != nil)) {
		allowedTools = append(allowedTools, tools.ToolWebSearch)
		allowedTools = append(allowedTools, tools.ToolWebFetch)
		// The provider type selects the web_search schema and the web_fetch reader for this run.
		if s.webSearchService != nil {
			client, err := s.webSearchService.Resolve(ctx, config.WebSearchProviderID)
			if err != nil {
				logger.Warnf(ctx, "Web search provider %q unavailable: %v", config.WebSearchProviderID, err)
			} else {
				webClient = client
			}
		}
	}

	// Long-term memory search follows the memory switches, not the tool list.
	// Being able to read memory is already a decision the workspace, the user
	// and the agent each get a say in; asking for it a fourth time as a tool
	// checkbox would only produce configurations where memory is on but the
	// agent cannot reach past what each turn injects for it.
	//
	// The tool is dropped before it is re-added so that an allowlist which
	// still names it — a preset, an API caller, or a config saved while memory
	// was on — cannot outlive the switch being turned off.
	allowedTools = withoutString(allowedTools, tools.ToolSearchMemory)
	if s.memoryService != nil &&
		s.memoryService.MemoryAvailable(types.ApplyAgentMemoryPreference(ctx, config.MemoryEnabled)) {
		allowedTools = append(allowedTools, tools.ToolSearchMemory)
	} else {
		logger.Infof(ctx, "search_memory not registered: long-term memory is off for this request")
	}

	// Tool capability sets — used by the hard safety nets below to drop tools
	// whose runtime prerequisite (a matching KB surface) is missing.
	//
	// NOTE: ragToolSet must stay in sync with frontend `knowledgeBaseTools`
	// in AgentEditorModal.vue. These are *all* tools that retrieve/inspect
	// content from RAG-style knowledge bases.
	ragToolSet := map[string]bool{
		tools.ToolSearchKnowledge:     true,
		tools.ToolQueryKnowledgeGraph: true,
		tools.ToolDatabaseQuery:       true,
	}
	// Document readers work on stored chunks, which every KB writes whatever
	// its indexing strategy, so a wiki-only scope keeps them: they are how a
	// wiki reader checks the source documents a page cites.
	documentToolSet := map[string]bool{
		tools.ToolReadDocument:  true,
		tools.ToolListDocuments: true,
	}
	allWikiToolSet := map[string]bool{
		tools.ToolWikiReadPage:    true,
		tools.ToolWikiSearch:      true,
		tools.ToolWikiFlagIssue:   true,
		tools.ToolWikiWritePage:   true,
		tools.ToolWikiReplaceText: true,
		tools.ToolWikiRenamePage:  true,
		tools.ToolWikiDeletePage:  true,
		tools.ToolWikiReadIssue:   true,
		tools.ToolWikiUpdateIssue: true,
	}

	// Hard safety nets: drop tools whose runtime prerequisite is missing.
	// This guards against stale configs where e.g. the user ticked wiki tools
	// earlier but later swapped in a non-wiki KB (or vice versa for RAG).
	if !hasWikiKB {
		filtered := make([]string, 0, len(allowedTools))
		dropped := make([]string, 0)
		for _, t := range allowedTools {
			if allWikiToolSet[t] {
				dropped = append(dropped, t)
				continue
			}
			filtered = append(filtered, t)
		}
		allowedTools = filtered
		if len(dropped) > 0 {
			logger.Warnf(ctx, "Dropped wiki tools %v because no wiki-capable KB is in scope", dropped)
		}
	}
	if !hasVectorKB {
		filtered := make([]string, 0, len(allowedTools))
		dropped := make([]string, 0)
		for _, t := range allowedTools {
			if (ragToolSet[t] || (documentToolSet[t] && !hasWikiKB)) && (!documentToolSet[t] || types.OriginalCatalog(ctx) == nil) {
				dropped = append(dropped, t)
				continue
			}
			filtered = append(filtered, t)
		}
		allowedTools = filtered
		if len(dropped) > 0 {
			logger.Warnf(ctx, "Dropped RAG tools %v because no RAG-capable KB is in scope", dropped)
		}
	}
	// The graph tool only answers on graph-enabled bases; offering it on a
	// scope without one produced degraded plain-search results and a tool
	// the model kept trying. It follows the graph capability instead.
	if !hasGraphKB {
		if trimmed := withoutString(allowedTools, tools.ToolQueryKnowledgeGraph); len(trimmed) != len(allowedTools) {
			allowedTools = trimmed
			logger.Infof(ctx, "Dropped query_knowledge_graph because no graph-enabled KB is in scope")
		}
	}

	// Deduplicate while preserving original order.
	allowedTools = dedupStrings(allowedTools)

	// logger.Infof(ctx, "Registering tools: %v, webSearchEnabled: %v", allowedTools, config.WebSearchEnabled)
	// Register each allowed tool
	for _, toolName := range allowedTools {
		var toolToRegister types.Tool

		switch toolName {
		case tools.ToolThinking:
			toolToRegister = tools.NewSequentialThinkingTool()
		case tools.ToolTodoWrite:
			toolToRegister = tools.NewTodoWriteTool()
		case tools.ToolAskUser:
			asker, ok := s.toolApprovalGate.(approval.UserAsker)
			if !ok || asker == nil {
				continue
			}
			toolToRegister = tools.NewAskUserTool(asker)
		case tools.ToolSearchKnowledge:
			toolToRegister = tools.NewSearchKnowledgeTool(
				s.knowledgeBaseService,
				s.knowledgeService,
				s.chunkService,
				config.SearchTargets,
				rerankModel,
				s.cfg,
			).WithContextImages(config.ChatModelSupportsVision).
				WithImageResourceMetaLookup(newKBImageResourceMetaLookup(s.db, config.SearchTargets))
		case tools.ToolReadDocument:
			history := &agentHistoryEvidence{documents: s.knowledgeService, chunks: s.chunkService, targets: config.SearchTargets}
			toolToRegister = tools.NewReadDocumentTool(s.knowledgeService, s.chunkService, config.SearchTargets).ForOriginals(ctx).
				WithEvidenceRecorder(history.rememberDocument).WithDocumentEvidenceRecorder(history.rememberDocumentVersion)
		case tools.ToolListDocuments:
			toolToRegister = tools.NewListDocumentsTool(s.knowledgeService, config.SearchTargets).ForOriginals(ctx)
		case tools.ToolQueryKnowledgeGraph:
			var chunkRepo interfaces.ChunkRepository
			if s.chunkService != nil {
				chunkRepo = s.chunkService.GetRepository()
			}
			toolToRegister = tools.NewQueryKnowledgeGraphTool(s.knowledgeBaseService, config.SearchTargets).
				WithKnowledgeScope(s.knowledgeService).
				WithGraph(s.graphRepo, chunkRepo)
		case tools.ToolSearchConversations:
			// The owner is captured from the caller's identity here, not read
			// from the model's arguments, so no prompt can redirect the search
			// at somebody else's conversations.
			toolToRegister = tools.NewSearchConversationsTool(
				s.messageService, types.SessionOwnerIDFromContext(ctx), sessionID)
		case tools.ToolSearchMemory:
			// Reaching this case means the memory switches were already
			// checked above, where the tool is injected. Which memory space is
			// read is resolved from the request context inside the service, so
			// this tool needs no owner argument and none can be supplied.
			toolToRegister = tools.NewSearchMemoryTool(s.memoryService)
		case tools.ToolDatabaseQuery:
			toolToRegister = tools.NewDatabaseQueryTool(s.db, config.SearchTargets)
		case tools.ToolWebSearch:
			search := tools.NewWebSearchTool(webClient, config.WebSearchMaxResults)
			if guard := tools.WebEgressGuardFromContext(ctx); guard != nil {
				search.WithEgressGuard(guard)
			}
			toolToRegister = search
			logger.Infof(ctx, "Registered web_search tool for session: %s, maxResults: %d, providerID: %s", sessionID, config.WebSearchMaxResults, config.WebSearchProviderID)

		case tools.ToolWebFetch:
			fetch := tools.NewWebFetchTool(webClient)
			if guard := tools.WebEgressGuardFromContext(ctx); guard != nil {
				fetch.WithEgressGuard(guard)
			}
			toolToRegister = fetch
			logger.Infof(ctx, "Registered web_fetch tool for session: %s", sessionID)

		case tools.ToolDataAnalysis:
			toolToRegister = tools.NewDataAnalysisTool(s.knowledgeBaseService, s.knowledgeService, s.tenantService, s.fileService, s.duckdb, sessionID, s.storageResolver).
				WithSearchTargets(config.SearchTargets)
			logger.Infof(ctx, "Registered data_analysis tool for session: %s", sessionID)

		case tools.ToolDataSchema:
			toolToRegister = tools.NewDataSchemaTool(s.knowledgeService, s.chunkService.GetRepository()).
				WithSearchTargets(config.SearchTargets)
			logger.Infof(ctx, "Registered data_schema tool")

		// Wiki tools — only registered when wiki KBs are detected
		case tools.ToolWikiReadPage:
			readTool := tools.NewWikiReadPageTool(s.wikiPageService, s.knowledgeService, wikiScopes, wikiRoutes)
			if s.wikiPageService != nil && s.knowledgeService != nil {
				history := &agentHistoryEvidence{
					documents: s.knowledgeService, chunks: s.chunkService,
					wikiPages: s.wikiPageService, targets: config.SearchTargets,
				}
				readTool = tools.WithWikiReadEvidenceRecorder(readTool, history.rememberWiki)
			}
			toolToRegister = readTool
		case tools.ToolWikiSearch:
			toolToRegister = tools.NewWikiSearchTool(s.wikiPageService, s.knowledgeService, wikiScopes, wikiRoutes)
		case tools.ToolWikiFlagIssue:
			toolToRegister = tools.NewWikiFlagIssueTool(s.wikiPageService, writableWikiKBIDs, wikiRoutes).
				WithKnowledgeScope(s.knowledgeService, config.SearchTargets)
		case tools.ToolWikiReadIssue:
			toolToRegister = tools.NewWikiReadIssueTool(s.wikiPageService, wikiKBIDs)
		case tools.ToolWikiUpdateIssue:
			toolToRegister = tools.NewWikiUpdateIssueTool(s.wikiPageService, writableWikiKBIDs)
		case tools.ToolWikiWritePage:
			toolToRegister = tools.NewWikiWritePageTool(
				s.wikiPageService, writableWikiKBIDs, s.knowledgeService, wikiRoutes,
			).WithKnowledgeBaseTenants(writableWikiKBTenantIDs).
				WithSearchTargets(config.SearchTargets)
		case tools.ToolWikiReplaceText:
			toolToRegister = tools.NewWikiReplaceTextTool(
				s.wikiPageService, writableWikiKBIDs, s.knowledgeService, wikiRoutes,
			).WithSearchTargets(config.SearchTargets)
		case tools.ToolWikiRenamePage:
			toolToRegister = tools.NewWikiRenamePageTool(s.wikiPageService, writableWikiKBIDs, wikiRoutes)
		case tools.ToolWikiDeletePage:
			toolToRegister = tools.NewWikiDeletePageTool(s.wikiPageService, writableWikiKBIDs, wikiRoutes)

		case tools.ToolShellExec, tools.ToolReadFile, tools.LegacyToolReadSkill, tools.LegacyToolExecuteSkillScript,
			tools.ToolListSandboxFiles, tools.LegacyToolReadSandboxFile, tools.ToolWriteSandboxFile,
			tools.ToolEditSandboxFile:
			// Bound to the resolved sandbox manager in registerSandboxFileTools
			// / registerSandboxShellIfAllowed / initializeSkillsManager.
			// Listing them here would warn "Unknown tool: shell_exec" on every
			// skill install, then register the real tool a few lines later.
			continue

		default:
			if build := s.productTools.knowledge[toolName]; build != nil {
				toolToRegister = build(config.SearchTargets)
			} else if !s.productTools.registerGroup(registry, toolName) {
				logger.Warnf(ctx, "Unknown tool: %s", toolName)
			}
		}

		if toolToRegister != nil {
			if toolToRegister.Name() != toolName {
				logger.Warnf(ctx, "Tool name mismatch: expected %s, got %s", toolName, toolToRegister.Name())
			}
			confirms := config.OperationsAgentID != "" || config.AssistantAccess != types.AssistantAccessAutoWrite
			if risk, writes := assistantWriteToolRisk[toolName]; writes && confirms {
				gate, _ := s.toolApprovalGate.(approval.BuiltinApproval)
				toolToRegister = tools.NewConfirmedTool(toolToRegister, risk,
					operations.Access{Level: config.AssistantAccess}, gate)
			}
			registry.RegisterTool(s.productTools.decorateBuiltin(toolToRegister))
		}
	}

	s.productTools.registerTurnTools(ctx, registry)
	logger.Infof(ctx, "Registered %d tools", len(registry.ListTools()))
	return nil
}

// ValidateConfig validates the agent configuration
func (s *agentService) ValidateConfig(config *types.AgentConfig) error {
	if config == nil {
		return fmt.Errorf("config cannot be nil")
	}

	if config.MaxIterations < 0 {
		config.MaxIterations = types.UnlimitedMaxIterations
	} else if config.MaxIterations == 0 {
		config.MaxIterations = 5
	} else if config.MaxIterations > MAX_ITERATIONS {
		return fmt.Errorf("max iterations too high: %d (max %d)", config.MaxIterations, MAX_ITERATIONS)
	}

	return nil
}

func (s *agentService) resolvePinnedSkillInfos(config *types.AgentConfig) []*agent.PinnedSkillInfo {
	if len(config.PinnedSkillNames) == 0 {
		return nil
	}

	descByName := make(map[string]string)
	if len(config.SkillDirs) > 0 {
		loader := skills.NewLoader(config.SkillDirs)
		if metadata, err := loader.DiscoverSkills(); err == nil {
			for _, meta := range metadata {
				if meta != nil {
					descByName[meta.Name] = meta.Description
				}
			}
		}
	}
	for _, row := range config.TenantSkills {
		if row != nil && row.Name != "" {
			descByName[row.Name] = row.Description
		}
	}

	result := make([]*agent.PinnedSkillInfo, 0, len(config.PinnedSkillNames))
	for _, name := range config.PinnedSkillNames {
		if name == "" {
			continue
		}
		result = append(result, &agent.PinnedSkillInfo{
			Name:        name,
			Description: descByName[name],
		})
	}
	return result
}
