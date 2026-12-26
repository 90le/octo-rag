package im

import (
	"fmt"
	"slices"
	"strings"

	"github.com/Tencent/WeKnora/internal/types"
)

func octoAgentPolicy(channel *IMChannel, limits ...*types.CollaborationConfig) OctoTeamPolicy {
	policy, _ := resolveOctoAgentPolicy(channel, limits...)
	return policy
}

func resolveOctoAgentPolicy(
	channel *IMChannel, limits ...*types.CollaborationConfig,
) (OctoTeamPolicy, types.CollaborationPolicyResolution) {
	channelPolicy := OctoTeamPolicyFor(channel)
	policy := channelPolicy
	in := types.CollaborationPolicyInput{
		Surface: "im",
		Channel: channelPolicy.CollaborationConfig(),
	}
	for _, cfg := range limits {
		if cfg == nil {
			continue
		}
		if in.Agent == nil {
			in.Agent = cfg
		} else {
			in.ExtraLayers = append(in.ExtraLayers, types.CollaborationPolicyLayer{
				Source: types.PolicySourceAgent,
				Config: cfg,
			})
		}
	}
	resolution, err := types.ResolveCollaborationPolicy(in)
	if err != nil {
		policy.Mode = types.CollaborationModeOff
		offAgent := &types.CollaborationConfig{Mode: types.CollaborationModeOff}
		for _, cfg := range limits {
			if cfg == nil || cfg.Validate() != nil {
				continue
			}
			if cfg.ExternalMaxBatch > 0 && (offAgent.ExternalMaxBatch == 0 || cfg.ExternalMaxBatch < offAgent.ExternalMaxBatch) {
				offAgent.ExternalMaxBatch = cfg.ExternalMaxBatch
			}
			if cfg.ExternalMaxTurnCalls > 0 && (offAgent.ExternalMaxTurnCalls == 0 || cfg.ExternalMaxTurnCalls < offAgent.ExternalMaxTurnCalls) {
				offAgent.ExternalMaxTurnCalls = cfg.ExternalMaxTurnCalls
			}
		}
		fallback, _ := types.ResolveCollaborationPolicy(types.CollaborationPolicyInput{
			Surface: "im",
			Channel: channelPolicy.CollaborationConfig(),
			Agent:   offAgent,
		})
		if fallback.Config != nil {
			policy.ExternalMaxBatch = fallback.Config.ExternalMaxBatch
			policy.ExternalMaxTurnCalls = fallback.Config.ExternalMaxTurnCalls
		}
		return policy, fallback
	}
	policy.Mode = resolution.View.Mode.Mode
	policy.MaxConcurrency = int(resolution.View.MaxConcurrency.Value)
	policy.TimeoutSeconds = int(resolution.View.TimeoutSeconds.Value)
	policy.ExternalMaxBatch = int(resolution.View.ExternalMaxBatch.Value)
	policy.ExternalMaxTurnCalls = int(resolution.View.ExternalMaxTurnCalls.Value)
	policy.PolicySources = map[string]string{
		types.CollaborationFieldMode:                 resolution.View.Mode.Source,
		types.CollaborationFieldMaxConcurrency:       resolution.View.MaxConcurrency.Source,
		types.CollaborationFieldTimeoutSeconds:       resolution.View.TimeoutSeconds.Source,
		types.CollaborationFieldExternalMaxBatch:     resolution.View.ExternalMaxBatch.Source,
		types.CollaborationFieldExternalMaxTurnCalls: resolution.View.ExternalMaxTurnCalls.Source,
	}
	return policy, resolution
}

// octoCollaborationPlan is called after transport authentication, membership
// checks and @-mention routing. It assembles collaboration purely from policy,
// configuration, explicit slash restrictions, and authorized inline attachments,
// never pre-filtering or pre-splitting team members by regex matching on text.
func octoCollaborationPlan(channel *IMChannel, msg *IncomingMessage, agent *types.CustomAgent,
	kbIDs []string, attachments ...types.MessageAttachment,
) (*types.CollaborationConfig, string) {
	if msg == nil || msg.Platform != platformOcto || channel == nil || agent == nil ||
		!agent.IsAgentMode() || agent.TenantID != channel.TenantID || len(kbIDs) == 0 ||
		(channel.AgentID != "" && channel.AgentID != agent.ID) {
		return nil, ""
	}
	policy, resolution := resolveOctoAgentPolicy(channel, agent.Config.Collaboration)
	if resolution.Config == nil || policy.Mode == types.CollaborationModeOff {
		return nil, ""
	}
	preset := agent.Config.Collaboration
	// Ignore synthetic prompts for file-only messages and quoted attachments.
	if q, addressed := types.OctoAddressedQuestion(msg.Extra); addressed && strings.TrimSpace(q) == "" {
		return nil, ""
	}
	query := strings.TrimSpace(imQuestionText(msg))
	if query == "" || ((msg.FileKey != "" || msg.FileName != "") && query == fileOnlyQAContent(msg.FileName)) ||
		(msg.Quote != nil && msg.Quote.FileKey != "" && query == quotedFileOnlyQAContent(msg.Quote.FileName)) {
		return nil, ""
	}
	if turnRestrictions(query).noInternal {
		return nil, ""
	}

	var unavailable string
	if policy.Mode == types.CollaborationModeRequired {
		unavailable = "当前会话无法使用所选团队配置，本次由主智能体单独回答。"
	}
	if preset.Validate() != nil {
		return nil, unavailable
	}

	hasFileInput := len(attachments) != 0 || msg.FileKey != "" || (msg.Quote != nil && msg.Quote.FileKey != "")
	var reports types.MessageAttachments
	if hasFileInput {
		if msg.MessageType != MessageTypeImage && (msg.Quote == nil || msg.Quote.NonTextType != "image") {
			reports = octoTeamInlineReports(attachments)
		}
		if len(reports) < 2 {
			if policy.Mode == types.CollaborationModeRequired {
				return nil, "本轮没有可供团队分别完整读取的多份附件，本次由主智能体单独回答。"
			}
			return nil, ""
		}
	}

	effective := resolution.Config.Clone()
	sources := clonePolicySources(policy.PolicySources)
	if sources == nil {
		sources = map[string]string{}
	}
	cfg := &types.CollaborationConfig{
		Mode: policy.Mode, MaxConcurrency: policy.MaxConcurrency,
		TimeoutSeconds:   policy.TimeoutSeconds,
		ExternalMaxBatch: policy.ExternalMaxBatch, ExternalMaxTurnCalls: policy.ExternalMaxTurnCalls,
		PolicySources:  sources,
		ModelCallLimit: effective.ModelCallLimit, TokenLimit: effective.TokenLimit,
		CostLimitMicros: effective.CostLimitMicros, CostCurrency: effective.CostCurrency,
		PolicyVersion: effective.PolicyVersion, PolicyExplicit: effective.PolicyExplicit,
		PolicyOrigin: effective.PolicyOrigin,
	}
	for field, source := range effective.PolicySources {
		cfg.PolicySources[field] = source
	}

	switch {
	case len(reports) >= 2:
		if preset != nil && len(preset.Members) > 0 {
			// Inline files are only shared with inherited report workers.
			return nil, unavailable
		}
		cfg.Mode = types.CollaborationModeRequired
		workerCount := min(len(reports), 4)
		cfg.Members = make([]types.CollaborationMember, workerCount)
		for i := range cfg.Members {
			cfg.Members[i] = types.CollaborationMember{
				Name: fmt.Sprintf("report_%d", i+1),
				Role: fmt.Sprintf("负责原材料中从第 %d 份起、每 %d 份取一份的分组。收到已分配的附件时，逐份分析全部附件，提取可比较的指标、结论和出处。", i+1, workerCount),
			}
		}
		if cfg.Validate() != nil || octoTeamReportBatches(cfg, reports) == nil {
			return nil, "附件超出本次协作的读取范围，本次由主智能体单独回答。"
		}
		return cfg, ""
	case preset != nil && len(preset.Members) > 0:
		cfg.Members = preset.Clone().Members
		for _, member := range cfg.Members {
			// An IM worker cannot borrow another agent's identity or a sandbox
			// skill binding. The runtime independently verifies these limits.
			if (member.AgentID != "" && member.AgentID != agent.ID) || len(member.SkillNames) != 0 {
				return nil, unavailable
			}
			for _, kb := range member.KnowledgeBaseIDs {
				if !slices.Contains(kbIDs, kb) {
					return nil, unavailable
				}
			}
		}
	case policy.Mode == types.CollaborationModeAuto:
		if strings.HasSuffix(msg.UserID, "_bot") {
			return nil, ""
		}
		// An automatic team with no saved roles lets the Lead choose
		// authorized members or temporary tasks under the original grant.
		cfg.Mode = types.CollaborationModeAuto
		cfg.Members = nil
	default:
		// policy.Mode == types.CollaborationModeRequired without a saved roster
		// pre-admits a bounded default analyst pair without text-regex splitting.
		cfg.Mode = types.CollaborationModeRequired
		cfg.Members = defaultRequiredAnalysts()
	}

	if cfg.Validate() != nil {
		return nil, unavailable
	}
	return cfg, ""
}

func defaultRequiredAnalysts() []types.CollaborationMember {
	roles := [...]string{
		"梳理事实、需求和主要证据。",
		"独立核对事实、反例和风险。",
	}
	out := make([]types.CollaborationMember, len(roles))
	for i, role := range roles {
		out[i] = types.CollaborationMember{
			Name: fmt.Sprintf("analyst_%d", i+1),
			Role: role,
		}
	}
	return out
}

func clonePolicySources(source map[string]string) map[string]string {
	if len(source) == 0 {
		return nil
	}
	out := make(map[string]string, len(source))
	for key, value := range source {
		out[key] = value
	}
	return out
}
