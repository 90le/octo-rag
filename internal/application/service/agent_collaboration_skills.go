package service

import (
	"context"
	"errors"
	"regexp"
	"slices"
	"strings"

	"github.com/Tencent/WeKnora/internal/agent/skills"
	"github.com/Tencent/WeKnora/internal/agent/tools"
	"github.com/Tencent/WeKnora/internal/types"
)

// Keep references only. An installation with the same name but different
// approved bytes cannot resume a queued task or consume its approvals.
type delegatedSkillRef struct {
	CatalogID string `json:"catalog_id"`
	Digest    string `json:"bundle_sha256"`
	Prompt    bool   `json:"prompt,omitempty"`
	Approved  int64  `json:"approved_at"`
}

var errDelegatedSkill = errors.New("delegated skill authorization changed; start a newly authorized turn")

// Only the original user query may narrow the task. This is a denial hint,
// never evidence of permission or a replacement for the sandbox policy.
const delegationDenial = `(?i)(?:(?:禁止|不允许|不得|不要|禁用|勿)\s*(?:使用|调用|运行|执行|启用)?\s*(?:任何|所有)?\s*|\b(?:no|disable|never use|do not use|don't use)\s+(?:any |the )?)`

var (
	prohibitDelegatedSkills  = regexp.MustCompile(delegationDenial + `(?:技能|skills?\b)`)
	prohibitDelegatedSandbox = regexp.MustCompile(delegationDenial + `(?:沙箱|sandbox\b)`)
)

// Examples and quoted code do not express an instruction to change
// execution. This filter can only narrow the independently checked grant.
var (
	delegationExamples = regexp.MustCompile(`(?m)^\s*>[^\n]*|\x60[^\x60]*\x60|“[^”]*”|「[^」]*」|『[^』]*』|"[^"\n]*"`)
	delegationQuestion = regexp.MustCompile(`(?i)(?:如何|怎么|怎样|为什么|是否|解释|翻译|举例|示例|how (?:to|can i)|why|explain|translate)\s*$`)
)

func delegationVeto(ctx context.Context, pattern *regexp.Regexp) bool {
	text := delegationExamples.ReplaceAllString(types.CollaborationQueryFromContext(ctx), " ")
	for _, pos := range pattern.FindAllStringIndex(text, -1) {
		if !delegationQuestion.MatchString(strings.TrimSpace(text[:pos[0]])) {
			return true
		}
	}
	return false
}

func delegatedSkillsProhibited(ctx context.Context) bool {
	return agentSandboxBlocked(ctx) || types.IsIMSandboxTurn(ctx) ||
		delegationVeto(ctx, prohibitDelegatedSkills) ||
		delegationVeto(ctx, prohibitDelegatedSandbox)
}

func withoutDelegatedSandboxTools(names []string) []string {
	return slices.DeleteFunc(slices.Clone(names), func(name string) bool {
		switch tools.SuccessorToolName(name) {
		case tools.ToolShellExec, tools.ToolShellExecAsync, tools.ToolExecuteApprovedSkill,
			tools.ToolListSandboxFiles, tools.ToolReadFile, tools.ToolWriteSandboxFile, tools.ToolEditSandboxFile:
			return true
		}
		return false
	})
}

// The runtime list has already been filtered for the parent identity. Only
// an unselected picker permits an independent lookup. Never reinterpret a
// missing grant, a narrowed whitelist or an unknown legacy mode as consent.
func parentHasNoSkillSelection(ctx context.Context, cfg *types.AgentConfig) bool {
	source, ok := childSourceFromContext(ctx)
	tenant, _ := types.TenantIDFromContext(ctx)
	if !ok || source.Agent == nil || source.Agent.TenantID != tenant || !source.Agent.IsAgentMode() ||
		cfg.SkillsEnabled || len(cfg.AllowedSkills) != 0 || len(cfg.PinnedSkillNames) != 0 || !source.Agent.Config.TeamLeadEnabled() {
		return false
	}
	c := source.Agent.Config
	return c.SkillsSelectionMode == "none" || (c.SkillsSelectionMode == "selected" && len(c.SelectedSkills) == 0)
}

// Only an explicit member opt-in can introduce a skill absent on the parent.
// Legacy image installs still work through the existing intersection path,
// but do not independently authorize a specialist.
func (s *sessionService) memberSkillRefs(ctx context.Context, a *types.CustomAgent, sandbox bool) (map[string]delegatedSkillRef, error) {
	tenant, _ := types.TenantIDFromContext(ctx)
	if a == nil || a.TenantID != tenant || tenant == 0 || a.ID == "" ||
		!a.Config.ExplicitSubagentEnabled() || !a.IsAgentMode() {
		return nil, nil
	}
	db := skillCenterDB(ctx, s.tenantSkillRepo)
	if db == nil {
		return nil, nil
	}
	var grants []skillGrant
	if err := db.Table("octo_skill_grants g").Select("g.*").
		Joins("JOIN octo_skill_versions v ON v.tenant_id=g.tenant_id AND v.catalog_id=g.catalog_id AND v.bundle_sha256=g.bundle_sha256 AND v.execution=g.execution").
		Joins("JOIN tenant_skill_catalog c ON c.tenant_id=g.tenant_id AND c.id=g.catalog_id AND c.deleted_at IS NULL").
		Where("g.tenant_id=? AND g.agent_id=?", tenant, a.ID).Find(&grants).Error; err != nil {
		return nil, err
	}
	var rows []*types.TenantSkillEntity
	if sandbox && a.Config.SandboxConfigID != "" && !s.hostDesktop && !workspaceScriptsDisabled(ctx, s.sandboxPolicy, tenant) {
		rows = effectiveTenantSkills(ctx, s.sandboxConfigRepo, s.tenantSkillRepo, tenant, a.Config.SandboxConfigID)
	}
	refs := make(map[string]delegatedSkillRef)
	for _, g := range grants {
		if !selectedSkill(a.Config, g.Name) {
			continue
		}
		if g.Execution != "prompt" && !(g.Execution == "sandbox" && slices.ContainsFunc(rows, func(row *types.TenantSkillEntity) bool {
			return row != nil && row.TenantID == tenant && row.SandboxConfigID == a.Config.SandboxConfigID &&
				row.Name == g.Name && row.CatalogID == g.CatalogID && row.BundleSHA256 == g.BundleSHA256
		})) {
			continue
		}
		if _, duplicate := refs[g.Name]; duplicate || g.CatalogID == "" || g.Name == "" || g.BundleSHA256 == "" {
			return nil, errDelegatedSkill
		}
		refs[g.Name] = delegatedSkillRef{CatalogID: g.CatalogID, Digest: g.BundleSHA256, Prompt: g.Execution == "prompt", Approved: g.UpdatedAt.UnixNano()}
	}
	return refs, nil
}

func (s *sessionService) checkMemberSkills(ctx context.Context, saved *delegatedConfig, live *types.CustomAgent) error {
	if live == nil || live.ID != saved.Agent.ID || live.TenantID != saved.Agent.TenantID {
		return errDelegatedSkill
	}
	refs, err := s.memberSkillRefs(ctx, live, !types.HasIMKnowledgeScope(ctx) && !delegatedSkillsProhibited(ctx))
	if err != nil {
		return err
	}
	for name, ref := range saved.Limits.SkillRefs {
		if current, ok := refs[name]; !ok || current != ref || !slices.Contains(saved.Agent.Config.SelectedSkills, name) ||
			(!ref.Prompt && live.Config.SandboxConfigID != saved.Agent.Config.SandboxConfigID) {
			return errDelegatedSkill
		}
	}
	return nil
}

// Reuse the version and revocation checks of the instruction-only skill
// manager. Do not inherit the parent's skill source, files, shell or tokens.
func (s *sessionService) memberInstructions(ctx context.Context, tenant uint64, agentID string, refs map[string]delegatedSkillRef) (context.Context, error) {
	source := &approvedInstructions{db: skillCenterDB(ctx, s.tenantSkillRepo), tenant: tenant, agent: agentID, byName: map[string]skillGrant{}}
	for name, ref := range refs {
		if !ref.Prompt {
			continue
		}
		if source.db == nil {
			return nil, errDelegatedSkill
		}
		source.byName[name] = skillGrant{Name: name, CatalogID: ref.CatalogID, BundleSHA256: ref.Digest, Execution: "prompt"}
		if _, err := source.lookup(name); err != nil {
			return nil, errDelegatedSkill
		}
	}
	if len(source.byName) == 0 {
		return ctx, nil
	}
	return skills.WithInstructionSource(ctx, source), nil
}

// An agent ID from a tool call is not a capability. Only a saved roster
// explicitly naming this assignment and skill authorizes independent use.
func authorizedMemberSkills(lead *types.CustomAgent, name, id string) []string {
	if lead.Config.Collaboration == nil || lead.Config.Collaboration.Mode == types.CollaborationModeOff ||
		name == "" || id == "" || id == lead.ID {
		return nil
	}
	for _, m := range lead.Config.Collaboration.Members {
		if m.Name == name && m.AgentID == id {
			return m.SkillNames
		}
	}
	return nil
}

func (s *AgentCollaboration) checkDelegatingAgent(ctx context.Context, saved *delegatedConfig) error {
	if saved.delegatingParentAgentID() == "" {
		return nil
	}
	id := saved.delegatingParentAgentID()
	live, err := s.agents.GetAgentByID(ctx, id)
	if err != nil || live == nil || live.ID != id || live.TenantID != saved.Agent.TenantID || !live.IsAgentMode() ||
		!live.Config.EntryEnabled() || !live.Config.TeamLeadEnabled() ||
		(live.Config.Collaboration != nil && live.Config.Collaboration.Mode == types.CollaborationModeOff) {
		return errors.New("delegating agent permission changed")
	}
	if saved.Limits == nil {
		return nil
	}
	approved := authorizedMemberSkills(live, saved.Limits.MemberName, saved.Agent.ID)
	for name := range saved.Limits.SkillRefs {
		if !slices.Contains(approved, name) {
			return errDelegatedSkill
		}
	}
	return nil
}

func (s *AgentCollaboration) recheckMember(ctx context.Context, saved *delegatedConfig) error {
	if err := s.checkDelegatingAgent(ctx, saved); err != nil {
		return err
	}
	if saved.Inherited != nil {
		return nil
	}
	live, err := s.delegatedAgent(ctx, saved.Agent.ID)
	if err != nil {
		return err
	}
	checked := *saved
	if err := checked.reauthorizeTemplate(live); err != nil {
		return err
	}
	before, after := saved.Agent.Config, checked.Agent.Config
	// This registry is already built. If the live template would narrow
	// its effective permissions, do not use the old tools even once.
	if !slices.Equal(tools.EffectiveAllowedTools(before.AllowedTools), tools.EffectiveAllowedTools(after.AllowedTools)) ||
		before.WebSearchEnabled != after.WebSearchEnabled ||
		(before.MemoryEnabled == nil || *before.MemoryEnabled) && after.MemoryEnabled != nil && !*after.MemoryEnabled ||
		types.CapAccessLevel(saved.Access, before.AccessLevel) != types.CapAccessLevel(checked.Access, after.AccessLevel) {
		return errors.New("delegated member permission changed")
	}
	if saved.Limits == nil || len(saved.Limits.SkillRefs) == 0 {
		return nil
	}
	session, ok := s.sessions.(*sessionService)
	if !ok {
		return errDelegatedSkill
	}
	return session.checkMemberSkills(ctx, saved, live)
}

// Keep the existing IM read-only worker isolated. Only an exact published
// team selection can supply names. No image, browser or external tool is
// inherited by the member. Missing policy fails the assignment closed.
func (s *AgentCollaboration) bindChannelInstructions(ctx context.Context, c *types.ChannelCollaboration, workers map[string]channelWorkerGrant) error {
	if c.MemberPrompts == nil {
		return nil
	}
	for name, w := range workers {
		id, names := c.MemberPrompts(name)
		if len(names) == 0 && id == "" {
			continue
		}
		if name == "" || id == "" || len(names) == 0 || delegationVeto(ctx, prohibitDelegatedSkills) {
			return errDelegatedSkill
		}
		approved, err := s.channelInstructions(ctx, id)
		if err != nil {
			return err
		}
		w.specialist = id
		w.prompts = make(map[string]delegatedSkillRef, len(names))
		for _, skill := range names {
			ref, ok := approved[skill]
			if !ok || !ref.Prompt {
				return errDelegatedSkill
			}
			w.prompts[skill] = ref
		}
		workers[name] = w
	}
	return nil
}

func (s *AgentCollaboration) channelInstructions(ctx context.Context, id string) (map[string]delegatedSkillRef, error) {
	session, ok := s.sessions.(*sessionService)
	if !ok || !types.HasIMKnowledgeScope(ctx) || types.PrincipalAuthSourceFromContext(ctx) != types.AuthSourceIM {
		return nil, errDelegatedSkill
	}
	a, err := s.delegatedAgent(ctx, id)
	if err != nil {
		return nil, errDelegatedSkill
	}
	return session.memberSkillRefs(ctx, a, false)
}

func (s *AgentCollaboration) checkChannelInstructions(ctx context.Context, w channelWorkerGrant) error {
	if len(w.prompts) == 0 {
		return nil
	}
	live, err := s.channelInstructions(ctx, w.specialist)
	if err != nil {
		return err
	}
	for name, ref := range w.prompts {
		if !ref.Prompt || live[name] != ref {
			return errDelegatedSkill
		}
	}
	return nil
}
