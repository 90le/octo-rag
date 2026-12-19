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

	// Independent IM channel boolean grants (Invariant #9). Only consulted when
	// Channel == CapabilityChannelIM. IMAllowMCP is retained for caller
	// compatibility and ignored on IM because RestrictIMAgentConfig always
	// disables MCP for IM turns.
	IMAllowSandboxShell  bool
	IMAllowSandboxSkills bool
	IMAllowFileDelivery  bool
	IMAllowWebSearch     bool
	IMAllowMCP           bool
}

// CapabilityRestriction explains why a configured or requested capability is
// unavailable or narrowed on the target channel.
type CapabilityRestriction struct {
	Capability string `json:"capability"`
	ReasonCode string `json:"reason_code"`
}

// EffectiveCapabilities is the single server-resolved capability snapshot
// shared by runtime entrypoints and frontend configuration previews.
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
	isSmart := mode == AgentModeSmartReasoning

	res.AgentID = in.Agent.ID
	res.AgentMode = mode
	res.KnowledgeBaseMode = cfg.KBSelectionMode
	if res.KnowledgeBaseMode == "" {
		res.KnowledgeBaseMode = "none"
	}

	// Role switches narrow eligibility; nil keeps legacy default eligibility.
	res.CanActAsEntry = cfg.AllowAsEntry == nil || *cfg.AllowAsEntry
	res.CanActAsSubagent = cfg.AllowAsSubagent == nil || *cfg.AllowAsSubagent
	res.CanActAsTeamLead = cfg.AllowAsTeamLead == nil || *cfg.AllowAsTeamLead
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
		if channel == CapabilityChannelIM && !in.IMAllowWebSearch {
			res.Restrictions = append(res.Restrictions, CapabilityRestriction{
				Capability: "web_search",
				ReasonCode: "disabled_by_im_policy",
			})
		} else {
			res.WebSearchEnabled = true
		}
	}

	if !isSmart {
		if cfg.MCPSelectionMode != "" && cfg.MCPSelectionMode != "none" {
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

	// Smart-reasoning capabilities: MCP.
	// RestrictIMAgentConfig always disables MCP on IM turns regardless of
	// channel grants, so report disabled_by_channel_policy unconditionally.
	mcpConfigured := cfg.MCPSelectionMode == "all" || (cfg.MCPSelectionMode == "selected" && len(cfg.MCPServices) > 0)
	if mcpConfigured {
		if channel == CapabilityChannelIM {
			res.Restrictions = append(res.Restrictions, CapabilityRestriction{
				Capability: "mcp",
				ReasonCode: "disabled_by_channel_policy",
			})
		} else {
			res.MCPEnabled = true
		}
	}

	// Smart-reasoning capabilities: Sandbox & Skills.
	// RestrictIMAgentConfig sets SharedAgentReadOnly=true on every IM turn to
	// guard workspace writes while authorizing IM sandbox strictly via explicit
	// IM sandbox grants; only block sandbox on SharedAgentReadOnly for non-IM.
	hasSandbox := strings.TrimSpace(cfg.SandboxConfigID) != ""
	skillsConfigured := cfg.SkillsSelectionMode == "all" || (cfg.SkillsSelectionMode == "selected" && len(cfg.SelectedSkills) > 0)
	if hasSandbox {
		if channel != CapabilityChannelIM && in.SharedAgentReadOnly {
			res.Restrictions = append(res.Restrictions, CapabilityRestriction{
				Capability: "sandbox",
				ReasonCode: "read_only_shared_agent",
			})
		} else if channel == CapabilityChannelIM && !in.IMAllowSandboxShell && !in.IMAllowSandboxSkills {
			res.Restrictions = append(res.Restrictions, CapabilityRestriction{
				Capability: "sandbox",
				ReasonCode: "disabled_by_im_policy",
			})
		} else {
			res.SandboxEnabled = true
		}
	} else if skillsConfigured {
		res.Restrictions = append(res.Restrictions, CapabilityRestriction{
			Capability: "skills",
			ReasonCode: "missing_sandbox_config",
		})
	}

	if skillsConfigured && res.SandboxEnabled {
		if channel == CapabilityChannelIM && !in.IMAllowSandboxSkills {
			res.Restrictions = append(res.Restrictions, CapabilityRestriction{
				Capability: "skills",
				ReasonCode: "disabled_by_im_policy",
			})
		} else {
			res.SkillsEnabled = true
		}
	}

	// File delivery is an independent grant on IM channels.
	if channel == CapabilityChannelIM {
		res.FileDeliveryEnabled = in.IMAllowFileDelivery
		if !in.IMAllowFileDelivery && res.SandboxEnabled {
			res.Restrictions = append(res.Restrictions, CapabilityRestriction{
				Capability: "file_delivery",
				ReasonCode: "disabled_by_im_policy",
			})
		}
	} else if res.SandboxEnabled {
		res.FileDeliveryEnabled = true
	}

	// Multi-agent collaboration.
	if cfg.Collaboration != nil && cfg.Collaboration.Mode != "" && cfg.Collaboration.Mode != "off" {
		if !res.CanActAsEntry || !res.CanActAsTeamLead {
			res.Restrictions = append(res.Restrictions, CapabilityRestriction{
				Capability: "collaboration",
				ReasonCode: "disabled_by_role_switch",
			})
		} else if channel == CapabilityChannelEmbed {
			res.Restrictions = append(res.Restrictions, CapabilityRestriction{
				Capability: "collaboration",
				ReasonCode: "disabled_by_channel_policy",
			})
		} else {
			res.CollaborationEnabled = true
		}
	}

	return res
}
