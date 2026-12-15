package service

import (
	"context"
	"encoding/json"
	"slices"

	"github.com/google/uuid"

	"github.com/Tencent/WeKnora/internal/agent/collaboration"
	"github.com/Tencent/WeKnora/internal/agent/tools"
	"github.com/Tencent/WeKnora/internal/types"
)

// Only the random ticket enters Member.ConfigJSON. The actual read scope and
// resolved system prompt stay in memory until Binding.End releases the turn.
type channelWorkerGrant struct {
	ticket, agentID, snapshot string
	tools                     []string
	specialist                *memberInstructionGrant
	revision                  *channelRevision
}

func (t *channelCollaborationTurn) worker(name, agentID string) (channelWorkerGrant, bool) {
	g, ok := t.workers[name]
	if !ok {
		// An empty roster allows anonymous inherited workers. It never permits
		// an arbitrary model-supplied template ID.
		g, ok = t.workers[""]
	}
	return g, ok && g.agentID == agentID
}

func channelWorkerGrants(
	ctx context.Context, cfg *types.AgentConfig, registered []string,
) (map[string]channelWorkerGrant, error) {
	source, ok := ctx.Value(childSourceKey{}).(childSource)
	tenant, _ := types.TenantIDFromContext(ctx)
	if !ok || source.Agent == nil || source.Agent.TenantID != tenant || source.ModelID == "" ||
		!source.Agent.IsAgentMode() || !types.HasIMKnowledgeScope(ctx) || cfg.SkillInstallMode() ||
		source.Agent.ID == types.BuiltinSkillInstallerID || source.Agent.ID == types.BuiltinWikiFixerID {
		return nil, collaboration.ErrScope
	}
	if err := cfg.Collaboration.Validate(); err != nil {
		return nil, err
	}
	if policy := source.Agent.Config.Collaboration; policy != nil && policy.Mode == types.CollaborationModeOff {
		return nil, collaboration.ErrScope
	}
	var members []types.CollaborationMember
	if cfg.Collaboration != nil {
		members = cfg.Collaboration.Members
	}
	if len(members) == 0 {
		members = []types.CollaborationMember{{}}
	}
	grants := make(map[string]channelWorkerGrant, len(members))
	for _, member := range members {
		grant, err := channelMemberGrant(ctx, cfg, source, registered, member)
		if err != nil {
			return nil, err
		}
		grants[member.Name] = grant
	}
	if revision := revisionFrom(ctx); revision != nil {
		g, exists := grants[revision.Member]
		channel := types.ChannelCollaborationFromContext(ctx)
		if !exists || g.specialist == nil || channel == nil || revision.collector == nil || revision.TenantID != tenant || revision.SessionID != channel.SessionID || revision.AgentID != g.agentID || revision.RevisionInput == nil || len(revision.InputHash) != 64 {
			return nil, collaboration.ErrScope
		}
		g.revision = revision
		grants[revision.Member] = g
	}
	return grants, nil
}

// A named model exception must already be part of the authenticated agent's
// saved roster. AgentQA validates the chosen model against the tenant again.
func channelModelAllowed(source childSource, member types.CollaborationMember) bool {
	if member.ModelID == "" || member.ModelID == source.ModelID {
		return true
	}
	if policy := source.Agent.Config.Collaboration; policy != nil {
		for _, approved := range policy.Members {
			if approved.Name == member.Name && approved.AgentID == member.AgentID && approved.ModelID == member.ModelID {
				return true
			}
		}
	}
	return false
}

func channelMemberGrant(
	ctx context.Context, cfg *types.AgentConfig, source childSource,
	registered []string, member types.CollaborationMember,
) (channelWorkerGrant, error) {
	var specialist *memberInstructionGrant
	if len(member.SkillNames) > 0 {
		g, ok := types.IMMemberSkillGrantFor(ctx, source.Agent.ID, member)
		if !ok || agentSandboxBlocked(ctx) {
			return channelWorkerGrant{}, collaboration.ErrScope
		}
		specialist = &memberInstructionGrant{scope: g}
	}
	coord, has := types.IMMemberCoordinatorFromContext(ctx)
	planner := has && coord.Name == member.Name
	if planner {
		if coord.AgentID != member.AgentID || member.ModelID != coord.ModelID || member.AgentID == source.Agent.ID || specialist != nil || member.KnowledgeBaseIDs == nil || len(member.KnowledgeBaseIDs) > 0 {
			return channelWorkerGrant{}, collaboration.ErrScope
		}
		registered = nil
	} else if (specialist == nil && member.AgentID != "" && member.AgentID != source.Agent.ID) ||
		!channelModelAllowed(source, member) {
		return channelWorkerGrant{}, collaboration.ErrScope
	}
	modelID := source.ModelID
	if member.ModelID != "" {
		modelID = member.ModelID
	}
	var targets types.SearchTargets
	for _, target := range cfg.SearchTargets {
		if target == nil || target.TenantID == 0 || !types.IMKnowledgeScopeAllows(ctx, target.KnowledgeBaseID) {
			return channelWorkerGrant{}, collaboration.ErrScope
		}
		if member.KnowledgeBaseIDs == nil || slices.Contains(member.KnowledgeBaseIDs, target.KnowledgeBaseID) {
			// Retain the resolved document and tag filters. Never reconstruct a
			// whole-KB search from a requested KB ID.
			targets = append(targets, target)
		}
	}
	ids := targets.GetAllKnowledgeBaseIDs()
	for _, requested := range member.KnowledgeBaseIDs {
		if !slices.Contains(ids, requested) {
			return channelWorkerGrant{}, collaboration.ErrScope
		}
	}
	allowed := make([]string, 0, len(registered))
	for _, name := range registered {
		switch name {
		case tools.ToolThinking, tools.ToolTodoWrite:
			allowed = append(allowed, name)
		case tools.ToolSearchKnowledge, tools.ToolReadDocument, tools.ToolListDocuments,
			tools.ToolWikiSearch, tools.ToolWikiReadPage, tools.ToolQueryKnowledgeGraph:
			if len(targets) != 0 {
				allowed = append(allowed, name)
			}
		}
	}
	kbMode := "selected"
	if len(ids) == 0 {
		kbMode = "none"
	}
	off := false
	// Build an allowlisted view rather than copying sandbox pins, MCP
	// integrations, delivery handles, attachments, memory or operation grants.
	child := types.AgentConfig{
		AllowedTools: allowed, KnowledgeBases: ids, MCPSelectionMode: "none", MemoryEnabled: &off,
		MaxIterations: cfg.MaxIterations, Temperature: cfg.Temperature, SystemPrompt: cfg.SystemPrompt,
		UseCustomSystemPrompt: cfg.UseCustomSystemPrompt, Thinking: cfg.Thinking, ReasoningEffort: cfg.ReasoningEffort,
		CitationEnabled: cfg.CitationEnabled, RetrieveKBOnlyWhenMentioned: cfg.RetrieveKBOnlyWhenMentioned,
		LLMCallTimeout: cfg.LLMCallTimeout, MaxCompletionTokens: cfg.MaxCompletionTokens,
		MaxToolOutputChars: cfg.MaxToolOutputChars, MaxContextTokens: cfg.MaxContextTokens,
		CompactionKeepRecentTokens: cfg.CompactionKeepRecentTokens, ParallelToolCalls: cfg.ParallelToolCalls,
	}
	saved := delegatedConfig{
		Agent: types.CustomAgent{
			ID: source.Agent.ID, TenantID: source.Agent.TenantID,
			Config: types.CustomAgentConfig{
				AgentMode: types.AgentModeSmartReasoning, ModelID: modelID, RerankModelID: source.Agent.Config.RerankModelID,
				AccessLevel: types.AssistantAccessReadOnly, KBSelectionMode: kbMode, KnowledgeBases: ids,
				AllowedTools: allowed, MemoryEnabled: &off, CitationEnabled: cfg.CitationEnabled,
			},
		},
		Mode: types.RunModeUnattended, Access: types.AssistantAccessReadOnly,
		Limits: &delegatedLimits{ModelID: modelID, KnowledgeBaseIDs: ids, SkillNames: []string{}},
		Inherited: &inheritedAgentConfig{
			Config: child, ToolNames: allowed, ModelID: modelID, SearchTargets: targets,
		},
	}
	if planner {
		saved.Agent.ID = member.AgentID
		saved.Inherited.Config.SystemPrompt = plannerNote
		saved.Inherited.Config.UseCustomSystemPrompt = true
		saved.Inherited.Config.MaxIterations = 1
	}
	data, err := json.Marshal(saved)
	if err != nil {
		return channelWorkerGrant{}, err
	}
	return channelWorkerGrant{
		specialist: specialist, ticket: uuid.NewString(), agentID: member.AgentID, snapshot: string(data), tools: allowed,
	}, nil
}
