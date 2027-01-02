package service

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"slices"
	"strings"

	"github.com/Tencent/WeKnora/internal/agent"
	"github.com/Tencent/WeKnora/internal/agent/tools"
	"github.com/Tencent/WeKnora/internal/types"
)

const (
	lightweightWorkerMaxIterations      = 8
	delegatedWorkerMaxLLMStallTimeout   = 180
	lightweightWorkerMaxLLMStallTimeout = 90
)

func capDelegatedLLMStallTimeout(timeout, ceiling int) int {
	if ceiling <= 0 {
		return timeout
	}
	if timeout <= 0 || timeout > ceiling {
		return ceiling
	}
	return timeout
}

// lightweightWorkerAllowedTools defines the strict read-only research allowlist
// for lightweight Map-Reduce workers. It excludes shell/sandbox-container, write,
// wiki-edit, skill, MCP, and management tools so lightweight fan-out remains
// zero-Docker and strictly monotonic under parent permissions.
var lightweightWorkerAllowedTools = []string{
	tools.ToolSearchKnowledge,
	tools.ToolReadDocument,
	tools.ToolListDocuments,
	tools.ToolSourceBrowse,
	tools.ToolGitHubReleaseLookup,
	tools.ToolQueryKnowledgeGraph,
	tools.ToolSearchConversations,
	tools.ToolSearchMemory,
	tools.ToolDatabaseQuery,
	tools.ToolDataAnalysis,
	tools.ToolDataSchema,
	tools.ToolWebSearch,
	tools.ToolWebFetch,
	tools.ToolWikiReadPage,
	tools.ToolWikiSearch,
	tools.ToolWikiReadIssue,
}

// delegatedLimits stores only the requested overrides and (for an independent
// template) the parent's effective resource ceiling. Inherited workers already
// have the latter in inheritedAgentConfig. In particular no model credentials,
// skill bodies, prices or sibling definitions belong in a worker's snapshot.
type delegatedLimits struct {
	ParentAgentID    string                       `json:"parent_agent_id,omitempty"`
	MemberName       string                       `json:"member_name,omitempty"`
	ModelID          string                       `json:"model_id,omitempty"`
	Lightweight      bool                         `json:"lightweight,omitempty"`
	SkillNames       []string                     `json:"skill_names"`
	SkillRefs        map[string]delegatedSkillRef `json:"skill_refs,omitempty"`
	KnowledgeBaseIDs []string                     `json:"knowledge_base_ids"`
	ToolNames        []string                     `json:"tool_names,omitempty"`
	SearchTargets    types.SearchTargets          `json:"search_targets,omitempty"`
	WritableKBIDs    []string                     `json:"writable_kb_ids,omitempty"`
}

func (s *sessionService) authorizeMemberModel(ctx context.Context, id string) error {
	return validateCollaborationModel(ctx, id, s.modelService)
}

func (s *AgentCollaboration) authorizeMemberModel(ctx context.Context, id string) error {
	executor, ok := s.sessions.(interface {
		authorizeMemberModel(context.Context, string) error
	})
	if !ok {
		return errors.New("collaboration model authorization unavailable")
	}
	return executor.authorizeMemberModel(ctx, id)
}

// Reject fallback from a selected or inherited model before allowing the
// child engine to run. An independent template may still select its own model.
func pinChildModel(ctx context.Context, saved *delegatedConfig) error {
	source, _ := childSourceFromContext(ctx)
	if expected := saved.modelID(); saved.Limits != nil && expected != "" && source.ModelID != expected {
		return errors.New("the selected collaboration model is no longer available")
	}
	return nil
}

func effectiveMemberSkills(cfg *types.AgentConfig) []string {
	if !cfg.SkillsEnabled {
		return nil
	}
	var names []string
	for _, skill := range cfg.TenantSkills {
		if skill != nil && skill.Name != "" &&
			(len(cfg.AllowedSkills) == 0 || slices.Contains(cfg.AllowedSkills, skill.Name)) {
			names = append(names, skill.Name)
		}
	}
	return names
}

func memberSelection(requested, allowed []string) ([]string, error) {
	if requested == nil {
		return allowed, nil
	}
	if len(intersectPreservingRequestOrder(requested, allowed)) != len(requested) {
		return nil, errors.New("selected resource is outside the delegated scope or no longer available")
	}
	return requested, nil
}

func templateSelection(allowed []string, mode string, selected []string) []string {
	switch mode {
	case "all":
		return allowed
	case "selected":
		return intersectPreservingRequestOrder(allowed, selected)
	default:
		return nil
	}
}

func templateKnowledgeBases(available []string, cfg *types.CustomAgentConfig, mentioned bool) []string {
	if cfg.RetrieveKBOnlyWhenMentioned && !mentioned {
		return nil
	}
	mode := cfg.KBSelectionMode
	if mode == "" {
		mode = "selected" // legacy templates use their saved IDs
	}
	return templateSelection(available, mode, cfg.KnowledgeBases)
}

// A saved template's original settings are a ceiling, not a permanent grant.
// Check revocations on each worker start, follow-up and approval continuation.
func (d *delegatedConfig) reauthorizeTemplate(live *types.CustomAgent) error {
	if live == nil || !live.Config.SubagentEnabled() || d.Agent.ID != live.ID || d.Agent.TenantID != live.TenantID {
		return errors.New("delegated template identity changed")
	}
	d.Access = types.CapAccessLevel(d.Access, live.Config.AccessLevel)
	if d.Limits == nil {
		return nil // snapshots predating the parent resource ceiling
	}
	c, current := &d.Agent.Config, &live.Config
	kbs := templateKnowledgeBases(c.KnowledgeBases, current, d.Limits.KnowledgeBaseIDs != nil)
	skills := templateSelection(c.SelectedSkills, current.SkillsSelectionMode, current.SelectedSkills)
	services := templateSelection(c.MCPServices, current.MCPSelectionMode, current.MCPServices)
	if len(kbs) != len(c.KnowledgeBases) || len(skills) != len(c.SelectedSkills) ||
		len(services) != len(c.MCPServices) ||
		(current.SandboxConfigID != "" && current.SandboxConfigID != c.SandboxConfigID) {
		return errors.New("delegated template permissions changed; start a newly authorized turn")
	}
	c.AllowedTools = intersectPreservingRequestOrder(
		tools.EffectiveAllowedTools(c.AllowedTools), tools.EffectiveAllowedTools(current.AllowedTools),
	)
	c.WebSearchEnabled = c.WebSearchEnabled && current.WebSearchEnabled &&
		(current.WebSearchProviderID == "" || current.WebSearchProviderID == c.WebSearchProviderID)
	if current.MemoryEnabled != nil && !*current.MemoryEnabled {
		c.MemoryEnabled = current.MemoryEnabled
	}
	return nil
}

func memberTargets(targets types.SearchTargets, kbIDs []string) types.SearchTargets {
	var out types.SearchTargets
	for _, t := range targets {
		if t != nil && slices.Contains(kbIDs, t.KnowledgeBaseID) {
			out = append(out, t)
		}
	}
	return out
}

// Keep the original targets, including document, tag and owner restrictions.
// Reconstituting these from KB IDs alone enables unrelated documents.
func applyMemberTargets(cfg *types.AgentConfig, targets types.SearchTargets, writable []string) {
	cfg.SearchTargets = targets
	cfg.KnowledgeBases, cfg.KnowledgeIDs = nil, nil
	for _, t := range targets {
		if t.Type == types.SearchTargetTypeKnowledgeBase && len(t.TagIDs) == 0 && len(t.ScopeTagIDs) == 0 {
			cfg.KnowledgeBases = append(cfg.KnowledgeBases, t.KnowledgeBaseID)
		} else if t.Type == types.SearchTargetTypeKnowledge {
			cfg.KnowledgeIDs = append(cfg.KnowledgeIDs, t.KnowledgeIDs...)
		}
	}
	// KB-wide mutation tools cannot enforce a document or tag constraint.
	cfg.WritableKBIDs = intersectPreservingRequestOrder(writable, cfg.KnowledgeBases)
}

func applyMemberSkills(cfg *types.AgentConfig, names []string) {
	cfg.AllowedSkills = names
	cfg.PinnedSkillNames = intersectPreservingRequestOrder(cfg.PinnedSkillNames, names)
	cfg.SkillDirs = nil
	// An empty AllowedSkills list alone would mean allow all.
	cfg.SkillsEnabled = len(names) != 0
	var installed []*types.TenantSkillEntity
	for _, skill := range cfg.TenantSkills {
		if skill != nil && slices.Contains(names, skill.Name) {
			installed = append(installed, skill)
		}
	}
	cfg.TenantSkills = installed
}

// snapshotMember resolves the selected template on the live parent, before
// publishing any work. The tool passes only a name and a template ID.
func (s *AgentCollaboration) snapshotMember(
	ctx context.Context, cfg *types.AgentConfig, toolNames []string, member types.CollaborationMember,
) (string, error) {
	if cfg.SharedAgentReadOnly || cfg.SkillInstallMode() || types.IsIMSandboxTurn(ctx) || agentSandboxBlocked(ctx) {
		return "", errors.New("current execution cannot delegate a Web worker")
	}
	if member.Lightweight && member.AgentID != "" {
		return "", errors.New("lightweight worker cannot specify an independent agent template")
	}
	if member.ModelID != "" {
		if err := s.authorizeMemberModel(ctx, member.ModelID); err != nil {
			return "", err
		}
	}
	limits := &delegatedLimits{
		ModelID: member.ModelID, Lightweight: member.Lightweight, SkillNames: member.SkillNames, KnowledgeBaseIDs: member.KnowledgeBaseIDs,
	}
	if source, ok := childSourceFromContext(ctx); ok && source.Agent != nil {
		if !source.Agent.Config.EntryEnabled() || !source.Agent.Config.TeamLeadEnabled() {
			return "", errors.New("team lead unavailable")
		}
		limits.ParentAgentID = source.Agent.ID
		limits.MemberName = member.Name
	}
	kbs, skills := cfg.SearchTargets.GetAllKnowledgeBaseIDs(), effectiveMemberSkills(cfg)
	session, _ := s.sessions.(*sessionService)
	tenant, _ := types.TenantIDFromContext(ctx)
	sandboxDenied := member.Lightweight || delegationVeto(ctx, prohibitDelegatedSandbox) ||
		(session != nil && workspaceScriptsDisabled(ctx, session.sandboxPolicy, tenant))
	if sandboxDenied {
		toolNames = withoutDelegatedSandboxTools(toolNames)
	}
	if sandboxDenied || delegatedSkillsProhibited(ctx) {
		// An explicit empty selection survives serialization and also narrows
		// inherited workers. A nonempty request must fail, not silently degrade.
		skills = nil
		if member.SkillNames == nil {
			member.SkillNames = []string{}
			limits.SkillNames = member.SkillNames
		}
	}
	var saved *delegatedConfig
	if member.AgentID == "" {
		inherited, err := inheritedChildConfig(ctx, cfg, toolNames)
		if err != nil {
			return "", err
		}
		if inherited.Inherited != nil && inherited.Inherited.Config.MaxIterations == 0 {
			inherited.Inherited.Config.MaxIterations = agent.DefaultAgentMaxIterations
		}
		saved = inherited
	} else {
		a, err := s.delegatedAgent(ctx, member.AgentID)
		if err != nil {
			return "", err
		}
		saved = &delegatedConfig{Agent: *a, Access: cfg.AssistantAccess, AssistantParent: cfg.OperationsAgentID != ""}
		saved.captureExecution(ctx)
		c := &saved.Agent.Config
		if c.MaxIterations == 0 {
			c.MaxIterations = agent.DefaultAgentMaxIterations
		}
		c.Collaboration = nil
		parentSandbox := cfg.SandboxConfigID
		if source, ok := childSourceFromContext(ctx); ok && source.SandboxConfigID != "" {
			parentSandbox = source.SandboxConfigID
		}
		if c.SandboxConfigID != "" && c.SandboxConfigID != parentSandbox {
			return "", errors.New("a delegated template cannot switch the parent's sandbox configuration")
		}
		if session != nil && !delegatedSkillsProhibited(ctx) && (member.SkillNames == nil || len(member.SkillNames) > 0) &&
			parentHasNoSkillSelection(ctx, cfg) && (c.SkillsSelectionMode == "selected" || c.SkillsSelectionMode == "all") {
			source, _ := childSourceFromContext(ctx)
			allowSandbox := !sandboxDenied && parentSandbox != "" && cfg.SandboxConfigID == parentSandbox &&
				source.Agent.Config.SandboxConfigID == parentSandbox && c.SandboxConfigID == parentSandbox
			limits.SkillRefs, err = session.memberSkillRefs(ctx, a, allowSandbox)
			if err != nil {
				return "", err
			}
			approved := authorizedMemberSkills(source.Agent, member.Name, a.ID)
			maps.DeleteFunc(limits.SkillRefs, func(name string, _ delegatedSkillRef) bool { return !slices.Contains(approved, name) })
			skills = slices.Sorted(maps.Keys(limits.SkillRefs))
		}
		c.SandboxConfigID = parentSandbox
		// Automatic failover must not select a different image for a child.
		c.ManagedSandbox = nil
		c.WebSearchEnabled = c.WebSearchEnabled && cfg.WebSearchEnabled &&
			(c.WebSearchProviderID == "" || c.WebSearchProviderID == cfg.WebSearchProviderID)
		c.WebSearchProviderID = cfg.WebSearchProviderID
		if cfg.MemoryEnabled != nil && !*cfg.MemoryEnabled {
			c.MemoryEnabled = cfg.MemoryEnabled
		}
		c.MCPServices = templateSelection(cfg.MCPServices, c.MCPSelectionMode, c.MCPServices)
		c.MCPSelectionMode = "selected"
		kbs = templateKnowledgeBases(kbs, c, member.KnowledgeBaseIDs != nil)
		skills = templateSelection(skills, c.SkillsSelectionMode, c.SelectedSkills)
		limits.ToolNames = toolNames
	}
	kbs, err := memberSelection(member.KnowledgeBaseIDs, kbs)
	if err != nil {
		return "", err
	}
	skills, err = memberSelection(member.SkillNames, skills)
	if err != nil {
		return "", err
	}
	maps.DeleteFunc(limits.SkillRefs, func(name string, _ delegatedSkillRef) bool {
		return !slices.Contains(skills, name)
	})
	targets := memberTargets(cfg.SearchTargets, kbs)
	writable := intersectPreservingRequestOrder(cfg.WritableKBIDs, kbs)
	c := &saved.Agent.Config
	if saved.Inherited == nil || member.KnowledgeBaseIDs != nil {
		c.KnowledgeBases, c.KBSelectionMode = kbs, "selected"
		c.RetrieveKBOnlyWhenMentioned = false
		if len(kbs) == 0 {
			c.KBSelectionMode = "none"
		}
	}
	if saved.Inherited == nil || member.SkillNames != nil {
		c.SelectedSkills, c.SkillsSelectionMode = skills, "selected"
		if len(skills) == 0 {
			c.SkillsSelectionMode = "none"
		}
	}
	if inherited := saved.Inherited; inherited != nil {
		inherited.Config.LLMCallTimeout = capDelegatedLLMStallTimeout(
			inherited.Config.LLMCallTimeout, delegatedWorkerMaxLLMStallTimeout,
		)
		if sandboxDenied {
			clearAgentSandboxCapabilities(&inherited.Config)
			inherited.SandboxConfigID = ""
		}
		if member.KnowledgeBaseIDs != nil {
			inherited.SearchTargets = targets
			applyMemberTargets(&inherited.Config, targets, writable)
			inherited.WritableKBIDs = inherited.Config.WritableKBIDs
		}
		if member.SkillNames != nil {
			inherited.SkillNames = skills
			applyMemberSkills(&inherited.Config, skills)
			inherited.PinnedSkillNames = inherited.Config.PinnedSkillNames
		}
		if member.SkillNames != nil || member.KnowledgeBaseIDs != nil {
			// General management commands can address unrelated resources.
			inherited.OperationsAgentID = ""
		}
	} else {
		limits.SearchTargets, limits.WritableKBIDs = targets, writable
	}
	saved.Limits = limits
	if sandboxDenied {
		saved.SharedSandbox = false
	}
	if member.Lightweight && saved.Inherited != nil {
		s.applyLightweightWorkerProfile(ctx, saved, limits, member, tenant)
	}
	data, err := json.Marshal(saved)
	return string(data), err
}

// applyLightweightWorkerProfile strictly attenuates an inherited worker into a
// fast read-only Map-Reduce profile: read-only research tools only, zero-Docker
// (no sandbox/skills/MCP), capped iterations, low/off reasoning effort, and
// optional routing to the workspace's authorized utility model when no explicit
// member model was specified. Document-level SearchTargets remain intact.
func (s *AgentCollaboration) applyLightweightWorkerProfile(
	ctx context.Context,
	saved *delegatedConfig,
	limits *delegatedLimits,
	member types.CollaborationMember,
	tenantID uint64,
) {
	inherited := saved.Inherited
	if inherited == nil {
		return
	}
	inherited.ToolNames = intersectPreservingRequestOrder(inherited.ToolNames, lightweightWorkerAllowedTools)
	saved.Access = types.AssistantAccessReadOnly
	saved.SharedSandbox = false
	saved.AssistantParent = false

	clearAgentSandboxCapabilities(&inherited.Config)
	inherited.SandboxConfigID = ""
	inherited.WritableKBIDs = nil
	inherited.Config.WritableKBIDs = nil
	inherited.OperationsAgentID = ""
	inherited.Config.OperationsAgentID = ""
	inherited.SkillNames = nil
	inherited.PinnedSkillNames = nil
	inherited.Config.MCPSelectionMode = "none"
	inherited.Config.MCPServices = nil
	inherited.PinnedMCPServiceIDs = nil

	saved.Agent.Config.SandboxConfigID = ""
	saved.Agent.Config.SkillsSelectionMode = "none"
	saved.Agent.Config.SelectedSkills = nil
	saved.Agent.Config.MCPSelectionMode = "none"
	saved.Agent.Config.MCPServices = nil

	if inherited.Config.MaxIterations <= 0 || inherited.Config.MaxIterations > lightweightWorkerMaxIterations {
		inherited.Config.MaxIterations = lightweightWorkerMaxIterations
	}
	inherited.Config.LLMCallTimeout = capDelegatedLLMStallTimeout(
		inherited.Config.LLMCallTimeout, lightweightWorkerMaxLLMStallTimeout,
	)
	saved.Agent.Config.LLMCallTimeout = inherited.Config.LLMCallTimeout
	effort := capLightweightReasoningEffort(inherited.Config.ReasoningEffort, inherited.Config.Thinking)
	inherited.Config.ReasoningEffort = effort
	saved.Agent.Config.ReasoningEffort = effort
	if effort == "off" {
		disabled := false
		inherited.Config.Thinking = &disabled
		saved.Agent.Config.Thinking = &disabled
	}

	if member.ModelID == "" {
		if utilityID := s.resolveLightweightUtilityModel(ctx, tenantID, inherited.ModelID); utilityID != "" {
			limits.ModelID = utilityID
			inherited.ModelID = utilityID
			saved.Agent.Config.ModelID = utilityID
		}
	}
}

func capLightweightReasoningEffort(level string, thinking *bool) string {
	switch strings.ToLower(strings.TrimSpace(level)) {
	case "off", "none", "disabled":
		return "off"
	case "minimal", "low":
		return strings.ToLower(strings.TrimSpace(level))
	case "":
		if thinking != nil && !*thinking {
			return "off"
		}
		return "low"
	default:
		return "low"
	}
}

func (s *AgentCollaboration) resolveLightweightUtilityModel(ctx context.Context, tenantID uint64, currentModelID string) string {
	tenant, _ := ctx.Value(types.TenantInfoContextKey).(*types.Tenant)
	if tenant == nil && s.tenants != nil && tenantID != 0 {
		loaded, err := s.tenants.GetTenantByID(ctx, tenantID)
		if err == nil {
			tenant = loaded
		}
	}
	if tenant == nil || tenant.DefaultSettings == nil {
		return ""
	}
	utilityID := strings.TrimSpace(tenant.DefaultSettings.UtilityModelID)
	if utilityID == "" || utilityID == currentModelID {
		return ""
	}
	if err := s.authorizeMemberModel(ctx, utilityID); err != nil {
		return ""
	}
	return utilityID
}

// applyDelegatedLimits runs after AgentQA has rebuilt live permissions, but
// before the engine registers tools, loads model context or opens a sandbox.
func (s *sessionService) applyDelegatedLimits(
	ctx context.Context, saved *delegatedConfig, cfg *types.AgentConfig,
) error {
	limits := saved.Limits
	if limits == nil {
		return nil // older snapshots or an independently authorized channel
	}
	if limits.ModelID != "" {
		if err := s.authorizeMemberModel(ctx, limits.ModelID); err != nil {
			return err
		}
	}
	if saved.Inherited == nil {
		// Template targets are resolved from KB IDs by buildAgentConfig. An
		// unavailable base or a changed owner cannot authorize a pinned target.
		if err := s.authorizeDelegatedTargets(ctx, limits.SearchTargets); err != nil {
			return err
		}
		for _, t := range limits.SearchTargets {
			if cfg.SearchTargets.GetTenantIDForKB(t.KnowledgeBaseID) != t.TenantID {
				return errors.New("the delegated template's knowledge scope changed")
			}
		}
		writable := intersectPreservingRequestOrder(cfg.WritableKBIDs, limits.WritableKBIDs)
		applyMemberTargets(cfg, limits.SearchTargets, writable)
	}
	if _, err := memberSelection(limits.KnowledgeBaseIDs, cfg.SearchTargets.GetAllKnowledgeBaseIDs()); err != nil {
		return err
	}
	if saved.Inherited == nil || limits.SkillNames != nil {
		available := effectiveMemberSkills(cfg)
		if len(limits.SkillRefs) != 0 {
			for name, ref := range limits.SkillRefs {
				if ref.Prompt {
					available = append(available, name)
				} else if cfg.SandboxConfigID != saved.Agent.Config.SandboxConfigID || !slices.Contains(available, name) {
					return errDelegatedSkill
				}
			}
			if err := s.checkMemberSkills(ctx, saved, &saved.Agent); err != nil {
				return err
			}
			for _, row := range cfg.TenantSkills {
				if row == nil {
					continue
				}
				if ref, ok := limits.SkillRefs[row.Name]; ok && !ref.Prompt && (row.TenantID != saved.Agent.TenantID ||
					row.SandboxConfigID != cfg.SandboxConfigID || row.CatalogID != ref.CatalogID || row.BundleSHA256 != ref.Digest) {
					return errDelegatedSkill
				}
			}
		}
		skills, err := memberSelection(limits.SkillNames, available)
		if err != nil {
			return err
		}
		if saved.Inherited == nil {
			skills = intersectPreservingRequestOrder(skills, saved.Agent.Config.SelectedSkills)
			if len(skills) < len(limits.SkillRefs) {
				return errDelegatedSkill
			}
		}
		// Prompt-only grants must never open a shell, including when an
		// unrelated executable package in the active image has the same name.
		applyMemberSkills(cfg, slices.DeleteFunc(slices.Clone(skills), func(name string) bool { return limits.SkillRefs[name].Prompt }))
	}
	return nil
}
