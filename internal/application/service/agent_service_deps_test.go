package service

import (
	"database/sql"
	"testing"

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

func TestNewAgentServiceFromDeps_DigResolution(t *testing.T) {
	c := dig.New()

	providers := []any{
		func() *config.Config { return &config.Config{} },
		func() interfaces.ModelService { return nil },
		func() *event.EventBus { return event.NewEventBus() },
		func() *gorm.DB { return nil },
		func() interfaces.TenantService { return nil },
		func() interfaces.MessageService { return nil },
		func() interfaces.UserRepository { return nil },
		func() interfaces.CustomAgentService { return nil },
		func() interfaces.KnowledgeBaseService { return nil },
		func() interfaces.KnowledgeService { return nil },
		func() interfaces.FileService { return nil },
		func() interfaces.ChunkService { return nil },
		func() interfaces.WebSearchService { return nil },
		func() *sql.DB { return nil },
		func() interfaces.WikiPageService { return nil },
		func() interfaces.MemoryService { return nil },
		func() interfaces.StorageBackendResolver { return nil },
		func() interfaces.RetrieveGraphRepository { return nil },
		func() interfaces.MCPServiceService { return nil },
		func() *mcp.MCPManager { return nil },
		func() approval.MCPApproval { return nil },
		func() sandbox.Manager { return nil },
		func() sandbox.TenantSandboxResolver { return nil },
		func() *SessionSandboxPinner { return nil },
		func() WorkspaceSandboxPolicy { return WorkspaceSandboxPolicy{} },
		func() HostSandboxManager { return HostSandboxManager{} },
		func() *browserskill.Manager { return nil },
		func() *BackgroundWork { return nil },
		func() *ShellJobService { return nil },
		func() *operations.HandlerDispatcher { return nil },
		func() *AgentCollaboration { return &AgentCollaboration{} },
		NewAgentServiceFromDeps,
	}
	for _, p := range providers {
		if err := c.Provide(p); err != nil {
			t.Fatalf("dig.Provide failed: %v", err)
		}
	}

	var resolved interfaces.AgentService
	if err := c.Invoke(func(svc interfaces.AgentService) {
		resolved = svc
	}); err != nil {
		t.Fatalf("dig.Invoke(NewAgentServiceFromDeps) failed: %v", err)
	}
	if resolved == nil {
		t.Fatal("expected non-nil AgentService from dig container")
	}
	impl, ok := resolved.(*agentService)
	if !ok {
		t.Fatalf("expected *agentService, got %T", resolved)
	}
	if impl.collaboration == nil || impl.collaboration.artifactFiles == nil {
		t.Fatal("expected collaboration artifactFiles callback to be bound")
	}
}
