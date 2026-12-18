package service

import (
	"database/sql"

	"github.com/Tencent/WeKnora/internal/agent/approval"
	"github.com/Tencent/WeKnora/internal/agent/operations"
	"github.com/Tencent/WeKnora/internal/browserskill"
	"github.com/Tencent/WeKnora/internal/config"
	"github.com/Tencent/WeKnora/internal/event"
	"github.com/Tencent/WeKnora/internal/mcp"
	"github.com/Tencent/WeKnora/internal/sandbox"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"go.uber.org/dig"
	"gorm.io/gorm"
)

// AgentCoreDeps groups core application and identity dependencies of AgentService.
type AgentCoreDeps struct {
	dig.In

	Cfg                *config.Config
	ModelService       interfaces.ModelService
	EventBus           *event.EventBus
	DB                 *gorm.DB
	TenantService      interfaces.TenantService
	MessageService     interfaces.MessageService
	UserRepo           interfaces.UserRepository
	CustomAgentService interfaces.CustomAgentService
}

// AgentKnowledgeDeps groups retrieval, storage, wiki, graph, and memory dependencies of AgentService.
type AgentKnowledgeDeps struct {
	dig.In

	KnowledgeBaseService interfaces.KnowledgeBaseService
	KnowledgeService     interfaces.KnowledgeService
	FileService          interfaces.FileService
	ChunkService         interfaces.ChunkService
	WebSearchService     interfaces.WebSearchService
	DuckDB               *sql.DB
	WikiPageService      interfaces.WikiPageService
	MemoryService        interfaces.MemoryService
	StorageResolver      interfaces.StorageBackendResolver
	GraphRepo            interfaces.RetrieveGraphRepository
}

// AgentExecutionDeps groups MCP, sandbox, browser, background, operation, and collaboration dependencies.
type AgentExecutionDeps struct {
	dig.In

	MCPServiceService   interfaces.MCPServiceService
	MCPManager          *mcp.MCPManager
	ToolApprovalGate    approval.MCPApproval
	SandboxMgr          sandbox.Manager
	SandboxResolver     sandbox.TenantSandboxResolver
	SandboxPinner       *SessionSandboxPinner
	SandboxPolicy       WorkspaceSandboxPolicy
	HostSandbox         HostSandboxManager
	BrowserSkill        *browserskill.Manager
	BackgroundWork      *BackgroundWork
	ShellJobs           *ShellJobService
	OperationDispatcher *operations.HandlerDispatcher
	Collaboration       *AgentCollaboration
}

// AgentServiceDeps aggregates all domain dependency groups for dig DI construction.
type AgentServiceDeps struct {
	dig.In

	Core      AgentCoreDeps
	Knowledge AgentKnowledgeDeps
	Execution AgentExecutionDeps
}

// NewAgentServiceFromDeps creates an AgentService from grouped dig.In dependencies.
func NewAgentServiceFromDeps(deps AgentServiceDeps) interfaces.AgentService {
	svc := &agentService{
		customAgentService:   deps.Core.CustomAgentService,
		operationDispatcher:  deps.Execution.OperationDispatcher,
		background:           deps.Execution.BackgroundWork,
		shellJobs:            deps.Execution.ShellJobs,
		browserSkill:         deps.Execution.BrowserSkill,
		userRepo:             deps.Core.UserRepo,
		graphRepo:            deps.Knowledge.GraphRepo,
		cfg:                  deps.Core.Cfg,
		mcpRevalidator:       newMCPDirectoryRevalidator(deps.Core.Cfg),
		modelService:         deps.Core.ModelService,
		knowledgeBaseService: deps.Knowledge.KnowledgeBaseService,
		knowledgeService:     deps.Knowledge.KnowledgeService,
		fileService:          deps.Knowledge.FileService,
		chunkService:         deps.Knowledge.ChunkService,
		mcpServiceService:    deps.Execution.MCPServiceService,
		mcpManager:           deps.Execution.MCPManager,
		eventBus:             deps.Core.EventBus,
		db:                   deps.Core.DB,
		webSearchService:     deps.Knowledge.WebSearchService,
		duckdb:               deps.Knowledge.DuckDB,
		wikiPageService:      deps.Knowledge.WikiPageService,
		tenantService:        deps.Core.TenantService,
		messageService:       deps.Core.MessageService,
		memoryService:        deps.Knowledge.MemoryService,
		storageResolver:      deps.Knowledge.StorageResolver,
		toolApprovalGate:     deps.Execution.ToolApprovalGate,
		sandboxMgr:           deps.Execution.SandboxMgr,
		sandboxResolver:      deps.Execution.SandboxResolver,
		sandboxPinner:        deps.Execution.SandboxPinner,
		sandboxPolicy:        deps.Execution.SandboxPolicy,
		hostSandbox:          deps.Execution.HostSandbox.Manager,
		hostDesktop:          deps.Execution.HostSandbox.Desktop,
	}
	if deps.Execution.HostSandbox.SkillsAvailable() {
		svc.hostSkillInstaller = deps.Execution.HostSandbox.SkillInstaller
		svc.hostSkillsRoot = deps.Execution.HostSandbox.SkillTree.Root()
		svc.hostSkillVersionsRoot = deps.Execution.HostSandbox.SkillTree.VersionsRoot()
	}
	svc.collaboration = deps.Execution.Collaboration
	if deps.Execution.Collaboration != nil {
		deps.Execution.Collaboration.artifactFiles = svc.collaborationArtifactFiles
		deps.Execution.Collaboration.sandboxPinner = deps.Execution.SandboxPinner
	}
	return svc
}
