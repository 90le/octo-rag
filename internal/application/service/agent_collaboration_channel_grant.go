package service

import (
	"context"
	"encoding/json"
	"slices"
	"sync"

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
	sandboxKBs                []string
	specialist                string
	prompts                   map[string]delegatedSkillRef
}

func (t *channelCollaborationTurn) workerForConfig(name, agentID, configJSON string) (channelWorkerGrant, bool) {
	if t.lightweightWorker != nil && agentID == "" && configJSON != "" &&
		(configJSON == t.lightweightWorker.ticket || configJSON == t.lightweightWorker.snapshot) {
		if _, preset := t.workers[name]; !preset || name == "" {
			return *t.lightweightWorker, true
		}
	}
	return t.worker(name, agentID)
}

func (t *channelCollaborationTurn) worker(name, agentID string) (channelWorkerGrant, bool) {
	if t.experts != nil {
		v, ok := t.experts.grants.Load(name)
		if !ok || agentID != "" {
			return channelWorkerGrant{}, false
		}
		return v.(channelWorkerGrant), true
	}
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
	source, ok := childSourceFromContext(ctx)
	tenant, _ := types.TenantIDFromContext(ctx)
	if !ok || source.Agent == nil || source.Agent.TenantID != tenant || source.ModelID == "" ||
		!source.Agent.IsAgentMode() || !source.Agent.Config.EntryEnabled() || !source.Agent.Config.TeamLeadEnabled() || !types.HasIMKnowledgeScope(ctx) || cfg.SkillInstallMode() ||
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
	return channelMemberGrantWithUtility(ctx, cfg, source, registered, member, "")
}

func channelMemberGrantWithUtility(
	ctx context.Context, cfg *types.AgentConfig, source childSource,
	registered []string, member types.CollaborationMember, utilityModelID string,
) (channelWorkerGrant, error) {
	if (member.AgentID != "" && member.AgentID != source.Agent.ID) ||
		len(member.SkillNames) != 0 || !channelModelAllowed(source, member) {
		return channelWorkerGrant{}, collaboration.ErrScope
	}
	modelID := source.ModelID
	if member.ModelID != "" {
		modelID = member.ModelID
	} else if member.Lightweight && utilityModelID != "" {
		modelID = utilityModelID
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
	shared, _ := ctx.Value(workerSandboxKey{}).(*types.IMSandboxGrant)
	if member.Lightweight {
		shared = nil
	}
	narrowedKB := len(targets) < len(cfg.SearchTargets)
	if narrowedKB && shared != nil {
		_, originals := types.IMOriginalsFromContext(ctx)
		inputs, err := types.RegisteredOriginalInputs(ctx)
		if hasWorkerProject(ctx, shared) || originals || types.OriginalCatalog(ctx) != nil || err != nil || len(inputs) > 0 {
			shared = nil
		}
	}
	allowed := make([]string, 0, len(registered))
	configID := ""
	for _, name := range registered {
		switch name {
		case tools.ToolReadFile, tools.ToolListSandboxFiles, tools.ToolWriteSandboxFile, tools.ToolEditSandboxFile:
			if shared == nil {
				continue
			}

			if (name == tools.ToolWriteSandboxFile || name == tools.ToolEditSandboxFile) && !shared.AllowShell && !shared.AllowProject {
				continue
			}
			configID = shared.ConfigID
			allowed = append(allowed, name)
		case tools.ToolThinking, tools.ToolTodoWrite:
			allowed = append(allowed, name)
		case tools.ToolSearchKnowledge, tools.ToolReadDocument, tools.ToolListDocuments,
			tools.ToolWikiSearch, tools.ToolWikiReadPage, tools.ToolQueryKnowledgeGraph:
			if len(targets) != 0 {
				allowed = append(allowed, name)
			}
		}
	}
	// The Lead's shell replaces listing in its registry. Members have no
	// shell, so derive the bounded listing capability from workspace access.
	if shared != nil && !slices.Contains(allowed, tools.ToolListSandboxFiles) &&
		(slices.ContainsFunc(registered, delegatedSandboxName) || slices.Contains(registered, tools.ToolShellExec)) {
		allowed = append(allowed, tools.ToolListSandboxFiles)
		configID = shared.ConfigID
	}
	if member.Lightweight {
		allowed = intersectPreservingRequestOrder(allowed, lightweightWorkerAllowedTools)
		configID = ""
	}
	kbMode := "selected"
	if len(ids) == 0 {
		kbMode = "none"
	}
	off := false
	maxIter := cfg.MaxIterations
	reasoningEffort := cfg.ReasoningEffort
	thinking := cfg.Thinking
	llmCallTimeout := capDelegatedLLMStallTimeout(cfg.LLMCallTimeout, delegatedWorkerMaxLLMStallTimeout)
	if member.Lightweight {
		if maxIter <= 0 || maxIter > lightweightWorkerMaxIterations {
			maxIter = lightweightWorkerMaxIterations
		}
		reasoningEffort = capLightweightReasoningEffort(reasoningEffort, thinking)
		if reasoningEffort == "off" {
			disabled := false
			thinking = &disabled
		}
		llmCallTimeout = capDelegatedLLMStallTimeout(cfg.LLMCallTimeout, lightweightWorkerMaxLLMStallTimeout)
	}
	// Build an allowlisted view with only the admitted sandbox pin. Exclude MCP
	// integrations, delivery handles, attachments, memory or operation grants.
	child := types.AgentConfig{
		SandboxConfigID: configID, AllowedTools: allowed, KnowledgeBases: ids, MCPSelectionMode: "none", MemoryEnabled: &off,
		MaxIterations: maxIter, Temperature: cfg.Temperature, SystemPrompt: cfg.SystemPrompt,
		UseCustomSystemPrompt: cfg.UseCustomSystemPrompt, Thinking: thinking, ReasoningEffort: reasoningEffort,
		CitationEnabled: cfg.CitationEnabled, RetrieveKBOnlyWhenMentioned: cfg.RetrieveKBOnlyWhenMentioned,
		LLMCallTimeout: llmCallTimeout, MaxCompletionTokens: cfg.MaxCompletionTokens,
		// Each worker resolves its own model window, not the parent's
		// already resolved (possibly much smaller) context window.
		MaxToolOutputChars:         cfg.MaxToolOutputChars,
		CompactionKeepRecentTokens: cfg.CompactionKeepRecentTokens, ParallelToolCalls: cfg.ParallelToolCalls,
	}
	saved := delegatedConfig{
		Agent: types.CustomAgent{
			ID: source.Agent.ID, TenantID: source.Agent.TenantID,
			Config: types.CustomAgentConfig{
				AgentMode: types.AgentModeSmartReasoning, ModelID: modelID, RerankModelID: source.Agent.Config.RerankModelID,
				AccessLevel: types.AssistantAccessReadOnly, KBSelectionMode: kbMode, KnowledgeBases: ids,
				AllowedTools: allowed, MemoryEnabled: &off, CitationEnabled: cfg.CitationEnabled,
				Thinking: thinking, ReasoningEffort: reasoningEffort, LLMCallTimeout: llmCallTimeout,
			},
		},
		Mode: types.RunModeUnattended, Access: types.AssistantAccessReadOnly,
		Limits: &delegatedLimits{ModelID: modelID, Lightweight: member.Lightweight, KnowledgeBaseIDs: ids, SkillNames: []string{}},
		Inherited: &inheritedAgentConfig{
			Config: child, SandboxConfigID: configID, ToolNames: allowed, ModelID: modelID, SearchTargets: targets,
		},
	}
	data, err := json.Marshal(saved)
	if err != nil {
		return channelWorkerGrant{}, err
	}
	return channelWorkerGrant{
		ticket: uuid.NewString(), agentID: member.AgentID, snapshot: string(data), tools: allowed, sandboxKBs: slices.Clone(ids),
	}, nil
}

// Candidate descriptions are not runnable capabilities. A model selection
// must resolve an exact published revision and intersect the parent's live
// targets before a ticket can be issued. Only selected grants are materialized.
type channelExpertWorkers struct {
	offers  map[string]types.CollaborationMember
	grants  sync.Map
	resolve func(context.Context, types.CollaborationMember) (channelWorkerGrant, error)
}

func newChannelExpertWorkers(ctx context.Context, c *types.ChannelCollaboration, cfg *types.AgentConfig, base channelWorkerGrant) (*channelExpertWorkers, []types.CollaborationMember, error) {
	if c.ExpertRoster == nil && c.SelectExpert == nil {
		return nil, nil, nil
	}
	// Derive new grants only from the already admitted, detached snapshot.
	// Later changes to cfg or its document/tag filters cannot widen access.
	var saved delegatedConfig
	if json.Unmarshal([]byte(base.snapshot), &saved) != nil || saved.Inherited == nil || c.ExpertRoster == nil || c.SelectExpert == nil ||
		cfg.Collaboration == nil || (cfg.Collaboration.Mode != types.CollaborationModeAuto && cfg.Collaboration.Mode != types.CollaborationModeRequired) || len(cfg.Collaboration.Members) != 0 ||
		c.MemberPrompts != nil || c.ReportAttachments != nil || collaboration.FixedTeamFromContext(ctx) != nil {
		return nil, nil, collaboration.ErrScope
	}
	source := childSource{Agent: &saved.Agent, ModelID: saved.modelID()}
	frozen := saved.Inherited.Config
	frozen.SearchTargets = saved.Inherited.SearchTargets
	roster := c.ExpertRoster()
	if len(roster) == 0 {
		return nil, nil, collaboration.ErrScope
	}
	d := &channelExpertWorkers{offers: make(map[string]types.CollaborationMember, len(roster))}
	for i, m := range roster {
		one := types.CollaborationConfig{Members: roster[i : i+1]}
		if one.Validate() != nil || m.KnowledgeBaseIDs == nil || m.AgentID != "" || m.ModelID != "" || len(m.SkillNames) != 0 || d.offers[m.Name].Name != "" {
			return nil, nil, collaboration.ErrScope
		}
		d.offers[m.Name] = m
	}
	d.resolve = func(check context.Context, m types.CollaborationMember) (channelWorkerGrant, error) {
		if ctx.Err() != nil || c.SelectExpert(check, m.Name) != nil {
			return channelWorkerGrant{}, collaboration.ErrScope
		}
		return channelMemberGrant(ctx, &frozen, source, saved.Inherited.ToolNames, m)
	}
	return d, roster, nil
}

func (d *channelExpertWorkers) selectMember(ctx context.Context, name, id string) error {
	m, ok := d.offers[name]
	if !ok || id != "" || ctx.Err() != nil {
		return collaboration.ErrScope
	}
	grant, err := d.resolve(ctx, m)
	if err != nil {
		return err
	}
	d.grants.LoadOrStore(name, grant)
	return nil
}

// A resumed turn may only rebind the existing members. Never expose new
// directory entries or a different revision under an old task.
func (d *channelExpertWorkers) restore(ctx context.Context, b *collaboration.Binding) ([]types.CollaborationMember, error) {
	g, err := b.Runtime.Store.Read(ctx, b.Scope)
	if err != nil {
		return nil, err
	}
	var roster []types.CollaborationMember
	for _, m := range g.Members {
		if m == nil || d.selectMember(ctx, m.Name, m.AgentID) != nil {
			return nil, collaboration.ErrScope
		}
		roster = append(roster, d.offers[m.Name])
	}
	return roster, nil
}

// Restored files may contain sources from any of the parent's targets.
func hasWorkerProject(ctx context.Context, grant *types.IMSandboxGrant) bool {
	identity, ok := types.IMWorkspaceIdentityFromContext(ctx)
	return (grant != nil && grant.AllowProject) || (ok && identity.Project) || ctx.Value(activeIMProjectKey{}) != nil
}
