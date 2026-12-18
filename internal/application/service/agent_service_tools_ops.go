package service

import (
	"context"

	"github.com/Tencent/WeKnora/internal/agent/approval"
	"github.com/Tencent/WeKnora/internal/agent/hostreview"
	"github.com/Tencent/WeKnora/internal/agent/operations"
	"github.com/Tencent/WeKnora/internal/agent/tools"
	"github.com/Tencent/WeKnora/internal/application/access"
	"github.com/Tencent/WeKnora/internal/brand"
	"github.com/Tencent/WeKnora/internal/config"
	"github.com/Tencent/WeKnora/internal/logger"
	"github.com/Tencent/WeKnora/internal/models/chat"
	"github.com/Tencent/WeKnora/internal/productdocs"
	"github.com/Tencent/WeKnora/internal/types"
)

// hostApprovals is what Lite host tools use to ask about local actions: the
// gate for the user and a reviewer on this agent's own chat model for auto.
func (s *agentService) hostApprovals(chatModel chat.Chat) tools.HostApprovals {
	out := tools.HostApprovals{}
	if gate, ok := s.toolApprovalGate.(tools.HostApproval); ok {
		out.Gate = gate
	}
	if chatModel != nil && s.messageService != nil {
		out.Reviewer = hostreview.New(chatModel, s.messageService)
	}
	return out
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
// registerOperationTools grants the operation catalog to built-in management
// agents. Operations run as the signed-in user through the router, so they
// are withheld from any run that has no such user (API key, embed, IM) and
// from shared agents, whose runs must not mutate the source workspace.
func (s *agentService) registerOperationTools(
	ctx context.Context,
	toolRegistry *tools.ToolRegistry,
	config *types.AgentConfig,
) {
	if config == nil || config.OperationsAgentID == "" || config.SharedAgentReadOnly || s.operationDispatcher == nil {
		return
	}
	identity, ok := tools.OperationIdentityFromContext(ctx)
	if !ok {
		logger.Infof(ctx, "Operation tools withheld: the run has no signed-in web user")
		return
	}
	identity.Agent.AgentID = config.OperationsAgentID
	gate, _ := s.toolApprovalGate.(approval.BuiltinApproval)
	// The router authorizes every call anyway; checking the role up front
	// lets the model tell the user why instead of failing at the router.
	operationAccess := operations.Access{
		Role:        types.CallerFromContext(ctx).Role,
		SystemAdmin: types.IsSystemAdminFromContext(ctx),
		EnforceRole: s.cfg != nil && s.cfg.Tenant.IsRBACEnforced() && !access.IsCrossTenantSuperuser(ctx, s.cfg),
		Level:       config.AssistantAccess,
	}
	catalog := operations.Builtin()
	toolRegistry.RegisterTool(tools.NewFindOperationsTool(catalog, operationAccess))
	runtime := tools.OperationsRuntime{
		Catalog:    catalog,
		Dispatcher: s.operationDispatcher,
		Gate:       gate,
		Identity:   identity,
		Access:     operationAccess,
	}
	toolRegistry.RegisterTool(tools.NewRunOperationTool(runtime))
	// Opening a page changes nothing; the user saves any form themselves.
	toolRegistry.RegisterTool(tools.NewOpenPageTool(runtime))
	// Filling the page saves nothing either, but read-only runs only look.
	if actor, ok := s.toolApprovalGate.(approval.PageActor); ok && actor != nil {
		toolRegistry.RegisterTool(tools.NewViewPageTool(runtime, actor))
		toolRegistry.RegisterTool(tools.NewReadPageTool(actor))
		toolRegistry.RegisterTool(tools.NewSelectTabTool(actor))
		if operationAccess.Level != types.AssistantAccessReadOnly {
			toolRegistry.RegisterTool(tools.NewFillPageTool(actor))
		}
	}
}

// registerProductDocTools gives a granted run the documentation bundled with
// the server. Pages that fail to load are left out; only a library with no
// pages at all withholds the tools, and never the run.
func registerProductDocTools(ctx context.Context, toolRegistry *tools.ToolRegistry, config *types.AgentConfig) {
	if config == nil || !config.ProductDocs {
		return
	}
	lib, err := productdocs.Default()
	if lib == nil {
		logger.Warnf(ctx, brand.Name+" documentation tools withheld: %v", err)
		return
	}
	if err != nil {
		logger.Warnf(ctx, brand.Name+" documentation pages left out: %v", err)
	}
	toolRegistry.RegisterTool(tools.NewSearchWeKnoraDocsTool(lib))
	toolRegistry.RegisterTool(tools.NewReadWeKnoraDocTool(lib))
}

// assistantWriteToolRisk are the direct tools of the WeKnora assistant that
// change data outside the operation catalog. Its access level decides which
// of them ask the user first, as it does for catalog operations.
var assistantWriteToolRisk = map[string]operations.Risk{
	tools.ToolWikiWritePage:   operations.RiskWrite,
	tools.ToolWikiReplaceText: operations.RiskWrite,
	tools.ToolWikiRenamePage:  operations.RiskWrite,
	tools.ToolWikiFlagIssue:   operations.RiskWrite,
	tools.ToolWikiUpdateIssue: operations.RiskWrite,
	tools.ToolWikiDeletePage:  operations.RiskDestructive,
}

// withoutWikiWriteTools drops the tools that write Wiki state. They execute
// inside the agent engine and so bypass the HTTP KB permission middleware; they
// are removed for shared agents (read-only by contract) and whenever no
// writable wiki KB is in scope.
func withoutWikiWriteTools(allowed []string) []string {
	wikiWrites := map[string]bool{
		tools.ToolWikiFlagIssue:   true,
		tools.ToolWikiUpdateIssue: true,
		tools.ToolWikiWritePage:   true,
		tools.ToolWikiReplaceText: true,
		tools.ToolWikiRenamePage:  true,
		tools.ToolWikiDeletePage:  true,
	}
	filtered := make([]string, 0, len(allowed))
	for _, name := range allowed {
		if !wikiWrites[name] {
			filtered = append(filtered, name)
		}
	}
	return filtered
}
