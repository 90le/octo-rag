package types

import "strings"

// CapabilityChannel identifies the caller surface whose runtime policy narrows
// an agent's effective capabilities.
type CapabilityChannel string

// Supported caller surfaces for capability resolution.
const (
	CapabilityChannelWeb   CapabilityChannel = "web"
	CapabilityChannelIM    CapabilityChannel = "im"
	CapabilityChannelEmbed CapabilityChannel = "embed"
	CapabilityChannelAPI   CapabilityChannel = "api"
)

// ParseCapabilityChannel validates and normalizes a channel query parameter.
// Empty defaults to web.
func ParseCapabilityChannel(raw string) (CapabilityChannel, bool) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "", string(CapabilityChannelWeb):
		return CapabilityChannelWeb, true
	case string(CapabilityChannelIM):
		return CapabilityChannelIM, true
	case string(CapabilityChannelEmbed):
		return CapabilityChannelEmbed, true
	case string(CapabilityChannelAPI):
		return CapabilityChannelAPI, true
	default:
		return "", false
	}
}

// EffectiveCapabilityInput captures all layers that intersect to produce an
// agent's effective runtime capabilities.
type EffectiveCapabilityInput struct {
	Agent               *CustomAgent
	Channel             CapabilityChannel
	SharedAgentReadOnly bool

	// The IM preview defaults to the unbound Octo policy. A known adapter
	// without an Octo execution scope keeps its own configured MCP/search.
	UnscopedIM           bool
	IMAllowSandboxShell  bool
	IMAllowSandboxSkills bool
	IMAllowFileDelivery  bool
	IMAllowWebSearch     bool

	// Server facts, never copied from request parameters.
	ActivePromptSkill         bool
	SandboxScriptsDisabled    bool
	ManagedSandboxUnavailable bool
	WebCollaborationDenied    bool
}

// CapabilityRestriction explains why a configured or requested capability is
// unavailable or narrowed on the target channel.
type CapabilityRestriction struct {
	Capability string `json:"capability"`
	ReasonCode string `json:"reason_code"`
}

// EffectiveCapabilities describes a saved agent on the requested surface.
// Execution still verifies the current principal, grants, session and leases.
type EffectiveCapabilities struct {
	AgentID                 string                  `json:"agent_id"`
	AgentMode               string                  `json:"agent_mode"`
	Channel                 CapabilityChannel       `json:"channel"`
	CanActAsEntry           bool                    `json:"can_act_as_entry"`
	CanActAsSubagent        bool                    `json:"can_act_as_subagent"`
	CanActAsTeamLead        bool                    `json:"can_act_as_team_lead"`
	KnowledgeBaseMode       string                  `json:"knowledge_base_mode"`
	WebSearchEnabled        bool                    `json:"web_search_enabled"`
	MCPEnabled              bool                    `json:"mcp_enabled"`
	SkillsEnabled           bool                    `json:"skills_enabled"`
	SandboxEnabled          bool                    `json:"sandbox_enabled"`
	FileDeliveryEnabled     bool                    `json:"file_delivery_enabled"`
	CollaborationEnabled    bool                    `json:"collaboration_enabled"`
	OperationCatalogEnabled bool                    `json:"operation_catalog_enabled"`
	ProductDocsEnabled      bool                    `json:"product_docs_enabled"`
	Restrictions            []CapabilityRestriction `json:"restrictions"`
}

// AgentCanCoordinate is the common role prerequisite for an entry to lead
// collaboration. The concrete runtime still checks the caller and turn scope.
func AgentCanCoordinate(a *CustomAgent) bool {
	return a != nil && a.IsAgentMode() && a.Config.EntryEnabled() && a.Config.TeamLeadEnabled() && a.ID != BuiltinSkillInstallerID
}

// ResolveEffectiveCapabilities computes the intersection of static agent
// config, role switches, built-in profiles, shared read-only bounds, and
// channel-specific policies.
func ResolveEffectiveCapabilities(in EffectiveCapabilityInput) EffectiveCapabilities {
	channel := in.Channel
	if channel == "" {
		channel = CapabilityChannelWeb
	}
	res := EffectiveCapabilities{
		Channel:      channel,
		Restrictions: []CapabilityRestriction{},
	}
	if in.Agent == nil {
		return res
	}

	cfg := in.Agent.Config
	mode := cfg.AgentMode
	if mode == "" {
		mode = AgentModeQuickAnswer
	}
	isSmart := in.Agent.IsAgentMode()
	scopedIM := channel == CapabilityChannelIM && !in.UnscopedIM
	mcpMode := NormalizeMCPSelectionMode(cfg.MCPSelectionMode)

	res.AgentID = in.Agent.ID
	res.AgentMode = mode
	res.KnowledgeBaseMode = cfg.KBSelectionMode
	if res.KnowledgeBaseMode == "" {
		res.KnowledgeBaseMode = "none"
	}

	// Role switches narrow eligibility; nil keeps legacy default eligibility.
	res.CanActAsEntry = cfg.EntryEnabled()
	res.CanActAsSubagent = cfg.SubagentEnabled()
	res.CanActAsTeamLead = cfg.TeamLeadEnabled()
	if !res.CanActAsEntry {
		res.Restrictions = append(res.Restrictions, CapabilityRestriction{
			Capability: "entry",
			ReasonCode: "disabled_by_role_switch",
		})
	}

	// Built-in profiles (always verified via IsBuiltin).
	if profile, ok := LookupBuiltinProfile(in.Agent); ok {
		res.ProductDocsEnabled = profile.GrantsProductDocs
		if profile.GrantsOperationCatalog {
			if channel != CapabilityChannelWeb {
				res.Restrictions = append(res.Restrictions, CapabilityRestriction{
					Capability: "operation_catalog",
					ReasonCode: "disabled_by_channel_policy",
				})
			} else if in.SharedAgentReadOnly {
				res.Restrictions = append(res.Restrictions, CapabilityRestriction{
					Capability: "operation_catalog",
					ReasonCode: "read_only_shared_agent",
				})
			} else {
				res.OperationCatalogEnabled = true
			}
		}
	}

	// Web search.
	if cfg.WebSearchEnabled {
		if channel == CapabilityChannelEmbed {
			// Without a specific embedded channel neither its grant nor the
			// visitor's opt-in is known. Never infer them from the agent.
			res.Restrictions = append(res.Restrictions, CapabilityRestriction{Capability: "web_search", ReasonCode: "disabled_by_channel_policy"})
		} else if scopedIM && !in.IMAllowWebSearch {
			res.Restrictions = append(res.Restrictions, CapabilityRestriction{
				Capability: "web_search",
				ReasonCode: "disabled_by_im_policy",
			})
		} else {
			res.WebSearchEnabled = true
		}
	}

	if !isSmart {
		if mcpMode != "none" {
			res.Restrictions = append(res.Restrictions, CapabilityRestriction{
				Capability: "mcp",
				ReasonCode: "disabled_in_quick_answer_mode",
			})
		}
		if cfg.SandboxConfigID != "" || (cfg.SkillsSelectionMode != "" && cfg.SkillsSelectionMode != "none") {
			res.Restrictions = append(res.Restrictions, CapabilityRestriction{
				Capability: "sandbox_skills",
				ReasonCode: "disabled_in_quick_answer_mode",
			})
		}
		return res
	}

	// Only scoped Octo turns pass through RestrictIMAgentConfig. Other IM
	// adapters can resolve selected MCP services using their own identity.
	if mcpMode == "all" || (mcpMode == "selected" && len(cfg.MCPServices) > 0) {
		if scopedIM {
			res.Restrictions = append(res.Restrictions, CapabilityRestriction{Capability: "mcp", ReasonCode: "disabled_by_channel_policy"})
		} else {
			res.MCPEnabled = true
		}
	}

	sandboxID := strings.TrimSpace(cfg.SandboxConfigID)
	named := sandboxID != "" && sandboxID != SandboxConfigIDGlobalDefault && sandboxID != "host"
	skills := cfg.SkillsSelectionMode == "all" || (cfg.SkillsSelectionMode == "selected" && len(cfg.SelectedSkills) > 0)
	// Managed selection narrows the configured primary. It cannot authorize
	// execution on its own, nor can prompt grants enable a shell.
	switch {
	case channel == CapabilityChannelEmbed:
		if named || skills {
			res.Restrictions = append(res.Restrictions, CapabilityRestriction{Capability: "sandbox_skills", ReasonCode: "disabled_by_channel_policy"})
		}
	case scopedIM:
		res.SandboxEnabled = named && (in.IMAllowSandboxShell || in.IMAllowSandboxSkills)
		res.SkillsEnabled = skills && res.SandboxEnabled && in.IMAllowSandboxSkills
		res.FileDeliveryEnabled = in.IMAllowFileDelivery
		if named && !res.SandboxEnabled {
			res.Restrictions = append(res.Restrictions, CapabilityRestriction{Capability: "sandbox", ReasonCode: "disabled_by_im_policy"})
		}
		if skills && !res.SkillsEnabled {
			res.Restrictions = append(res.Restrictions, CapabilityRestriction{Capability: "skills", ReasonCode: "disabled_by_im_policy"})
		}
		if res.SandboxEnabled && !res.FileDeliveryEnabled {
			res.Restrictions = append(res.Restrictions, CapabilityRestriction{Capability: "file_delivery", ReasonCode: "disabled_by_im_policy"})
		}
	case in.SharedAgentReadOnly:
		if named || skills {
			res.Restrictions = append(res.Restrictions, CapabilityRestriction{Capability: "sandbox", ReasonCode: "read_only_shared_agent"})
		}
	default:
		res.SandboxEnabled = named && !in.SandboxScriptsDisabled && !in.ManagedSandboxUnavailable
		res.SkillsEnabled = skills && !in.ManagedSandboxUnavailable && (res.SandboxEnabled || in.ActivePromptSkill)
		res.FileDeliveryEnabled = channel != CapabilityChannelIM && res.SandboxEnabled
		if named && in.SandboxScriptsDisabled {
			res.Restrictions = append(res.Restrictions, CapabilityRestriction{Capability: "sandbox", ReasonCode: "disabled_by_channel_policy"})
		} else if !res.SandboxEnabled && (cfg.ManagedSandbox != nil || (skills && !res.SkillsEnabled)) {
			res.Restrictions = append(res.Restrictions, CapabilityRestriction{Capability: "sandbox_skills", ReasonCode: "missing_sandbox_config"})
		}
	}

	// An absent Web policy means automatic delegation for eligible entries.
	// Channel collaboration requires a separate live binding, absent here.
	if cfg.Collaboration == nil || cfg.Collaboration.Mode != CollaborationModeOff {
		switch {
		case !AgentCanCoordinate(in.Agent):
			if cfg.Collaboration != nil {
				res.Restrictions = append(res.Restrictions, CapabilityRestriction{Capability: "collaboration", ReasonCode: "disabled_by_role_switch"})
			}
		case in.SharedAgentReadOnly:
			res.Restrictions = append(res.Restrictions, CapabilityRestriction{Capability: "collaboration", ReasonCode: "read_only_shared_agent"})
		case channel != CapabilityChannelWeb || in.WebCollaborationDenied:
			if cfg.Collaboration != nil {
				res.Restrictions = append(res.Restrictions, CapabilityRestriction{Capability: "collaboration", ReasonCode: "disabled_by_channel_policy"})
			}
		default:
			res.CollaborationEnabled = true
		}
	}
	return res
}
