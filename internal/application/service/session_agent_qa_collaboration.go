package service

import (
	"context"
	"errors"

	"github.com/Tencent/WeKnora/internal/agent/tools"
	"github.com/Tencent/WeKnora/internal/types"
)

type collaborationModelLookup interface {
	GetModelByID(context.Context, string) (*types.Model, error)
}

type collaborationAgentLookup interface {
	GetAgentByID(context.Context, string) (*types.CustomAgent, error)
}

// CanEditCollaboration limits access to member instructions, model choices
// and quotations. A copy made by a different contributor must not expose them.
func CanEditCollaboration(ctx context.Context, agent *types.CustomAgent) bool {
	identity, ok := tools.OperationIdentityFromContext(ctx)
	tenant, _ := types.TenantIDFromContext(ctx)
	_, viaAgent := types.AuditAgentActionFromContext(ctx)
	if !ok || tenant != identity.TenantID || viaAgent || types.ActingViaFromContext(ctx) != "" {
		return false
	}
	role := types.CallerFromContext(ctx).Role
	if agent == nil {
		return role.HasPermission(types.TenantRoleContributor)
	}
	if agent.TenantID != tenant {
		return false
	}
	return role.HasPermission(types.TenantRoleAdmin) ||
		(role.HasPermission(types.TenantRoleContributor) && !agent.IsBuiltin && agent.CreatedBy == identity.UserID)
}

// AgentCollaborationView retains the limits used by the input bar but keeps
// the team private. Do not modify the template cached or executed by the service.
func AgentCollaborationView(ctx context.Context, agent *types.CustomAgent) *types.CustomAgent {
	if agent == nil || agent.Config.Collaboration == nil {
		return agent
	}
	editable := CanEditCollaboration(ctx, agent)
	if editable && agent.Config.Collaboration.PolicyVersion >= types.CollaborationPolicyVersion {
		return agent
	}
	view := *agent
	policy := *agent.Config.Collaboration
	if policy.PolicyVersion < types.CollaborationPolicyVersion &&
		policy.TimeoutSeconds == 0 && policy.Mode != types.CollaborationModeOff {
		// Do not show a legacy omitted timeout as unlimited in an editor:
		// v1.3 executed it with the 600-second default.
		policy.TimeoutSeconds = types.CollaborationLegacyTimeoutSeconds
	}
	if policy.PolicyVersion < types.CollaborationPolicyVersion &&
		policy.MaxConcurrency == 0 && policy.Mode != types.CollaborationModeOff {
		// Pre-v1.4 Web groups kept at most three children. Materialize that
		// effective value so an editor confirming an unrelated mode change
		// cannot silently widen the saved policy to four.
		policy.MaxConcurrency = types.CollaborationWebLegacyConcurrency
	}
	if !editable {
		policy.Members = nil
	}
	view.Config.Collaboration = &policy
	return &view
}

// WebCollaborationAllowed mirrors the runtime's Web identity gate. Switching
// the execution workspace never grants a caller access to its team or models.
func WebCollaborationAllowed(ctx context.Context, agent *types.CustomAgent) bool {
	identity, ok := tools.OperationIdentityFromContext(ctx)
	tenant, _ := types.TenantIDFromContext(ctx)
	return ok && !types.HasIMKnowledgeScope(ctx) && tenant == identity.TenantID &&
		types.AgentCanCoordinate(agent) && agent.TenantID == tenant
}

func validateCollaborationModel(ctx context.Context, id string, models collaborationModelLookup) error {
	_, err := collaborationModelForRun(ctx, id, models)
	return err
}

func collaborationModelForRun(ctx context.Context, id string, models collaborationModelLookup) (*types.Model, error) {
	tenant, _ := types.TenantIDFromContext(ctx)
	unavailable := errors.New("collaboration requires an active chat model available in this workspace")
	if tenant == 0 || id == "" || models == nil {
		return nil, unavailable
	}
	model, err := models.GetModelByID(ctx, id)
	if err != nil || model == nil || model.ID != id || (!model.IsBuiltin && model.TenantID != tenant) ||
		model.Type != types.ModelTypeKnowledgeQA || model.Status != types.ModelStatusActive {
		return nil, unavailable
	}
	return model, nil
}

// Only local reasoning agents without administrative actions may be selected
// as members, both when editing the team and when authorizing a dispatch.
func collaborationMemberAllowed(tenant uint64, id string, a *types.CustomAgent) bool {
	return tenant != 0 && id != "" && id != types.BuiltinWikiFixerID && id != types.BuiltinSkillInstallerID &&
		a != nil && a.ID == id && a.TenantID == tenant && a.IsAgentMode() && a.Config.SubagentEnabled() && !types.GrantsOperationCatalog(a)
}

// ValidateCollaborationSelection checks an explicit choice before saving or
// opening a stream. Worker admission checks current grants again at dispatch.
func ValidateCollaborationSelection(
	ctx context.Context, cfg *types.CollaborationConfig, models collaborationModelLookup, agents collaborationAgentLookup,
) error {
	if err := cfg.Validate(); err != nil || cfg == nil || cfg.Mode == types.CollaborationModeOff {
		return err
	}
	tenant, _ := types.TenantIDFromContext(ctx)
	seenModels, seenAgents := map[string]bool{}, map[string]bool{}
	for _, member := range cfg.Members {
		if id := member.ModelID; id != "" && !seenModels[id] {
			if err := validateCollaborationModel(ctx, id, models); err != nil {
				return err
			}
			seenModels[id] = true
		}
		if id := member.AgentID; id != "" && !seenAgents[id] {
			unavailable := errors.New("collaboration requires a reasoning agent without management privileges in this workspace")
			if tenant == 0 || agents == nil {
				return unavailable
			}
			a, err := agents.GetAgentByID(ctx, id)
			if err != nil || !collaborationMemberAllowed(tenant, id, a) {
				return unavailable
			}
			seenAgents[id] = true
		}
	}
	return nil
}

// CollaborationNeedsEditor allows viewers to narrow a turn, never to
// require delegation, replace members or exceed the stored resource ceilings.
func CollaborationNeedsEditor(stored, turn *types.CollaborationConfig) bool {
	if turn == nil {
		return false
	}
	if stored == nil {
		stored = &types.CollaborationConfig{}
	}
	timeout := stored.TimeoutSeconds
	concurrency := stored.MaxConcurrency
	if concurrency == 0 {
		concurrency = types.MaxCollaborationConcurrency
		if stored.PolicyVersion < types.CollaborationPolicyVersion {
			// Legacy Web groups kept at most three children.
			concurrency = types.CollaborationWebLegacyConcurrency
		}
	}
	if timeout == 0 && stored.PolicyVersion < types.CollaborationPolicyVersion &&
		stored.Mode != types.CollaborationModeOff {
		// A pre-v1.4 stored row that omitted the timeout ran with 600s. A
		// viewer cannot widen it to an unlimited override.
		timeout = types.CollaborationLegacyTimeoutSeconds
	}
	timeoutExpanded := timeout > 0 && turn.TimeoutSeconds > timeout
	if timeout > 0 && turn.PolicyVersion >= types.CollaborationPolicyVersion &&
		turn.HasExplicit(types.CollaborationFieldTimeoutSeconds) && turn.TimeoutSeconds == 0 {
		timeoutExpanded = true
	}
	quotaWidened := func(field string, storedValue, turnValue int64) bool {
		if storedValue <= 0 {
			return false
		}
		if turnValue > storedValue {
			return true
		}
		return turn.PolicyVersion >= types.CollaborationPolicyVersion &&
			turn.HasExplicit(field) && turnValue == 0
	}
	return turn.Members != nil ||
		(turn.Mode == types.CollaborationModeRequired && stored.Mode != types.CollaborationModeRequired) ||
		(turn.Mode == types.CollaborationModeAuto && stored.Mode == types.CollaborationModeOff) ||
		timeoutExpanded || turn.MaxConcurrency > concurrency ||
		quotaWidened(types.CollaborationFieldModelCallLimit, int64(stored.ModelCallLimit), int64(turn.ModelCallLimit)) ||
		quotaWidened(types.CollaborationFieldTokenLimit, stored.TokenLimit, turn.TokenLimit) ||
		(stored.CostLimitMicros > 0 && turn.CostLimitMicros > 0 &&
			(stored.CostCurrency != turn.CostCurrency || turn.CostLimitMicros > stored.CostLimitMicros)) ||
		quotaWidened(types.CollaborationFieldCostLimit, stored.CostLimitMicros, turn.CostLimitMicros)
}

// resolveTurnCollaboration never trusts a request body as proof of a channel
// identity. The bridge pins a policy only after authenticating the live turn.
func resolveTurnCollaboration(ctx context.Context, req *types.QARequest) (*types.CollaborationConfig, error) {
	return resolveTurnCollaborationWithLimit(ctx, req, 0)
}

// resolveTurnCollaborationWithLimit is the production entry point. The Web
// deployment cap is included in the same resolver used by settings preview.
func resolveTurnCollaborationWithLimit(
	ctx context.Context, req *types.QARequest, deploymentModelCallLimit int,
) (*types.CollaborationConfig, error) {
	off := &types.CollaborationConfig{Mode: types.CollaborationModeOff}
	agent := req.CustomAgent
	if !types.AgentCanCoordinate(agent) {
		return off, nil
	}
	turn := req.Collaboration
	if types.HasIMKnowledgeScope(ctx) {
		channel := types.ChannelCollaborationFromContext(ctx)
		turn = types.CollaborationConfigFromContext(ctx)
		tenant, _ := types.TenantIDFromContext(ctx)
		if channel == nil || turn == nil || tenant == 0 || channel.TenantID != tenant || agent.TenantID != tenant ||
			req.Session == nil || channel.SessionID == "" || channel.SessionID != req.Session.ID {
			return off, nil
		}
	} else {
		if req.SharedAgentReadOnly || (req.Session != nil && req.Session.IMPlatform != "") ||
			!WebCollaborationAllowed(ctx, agent) {
			return off, nil
		}
		// Scheduled runs already support delegation. Keep their automatic
		// policy and never turn a Web team's required mode into background work.
		if types.ActingViaFromContext(ctx) != "" || req.Mode == types.RunModeDeferred ||
			(req.Session != nil && req.Session.Kind == types.SessionKindAutomation) {
			return automationCollaboration(agent.Config.Collaboration, turn, deploymentModelCallLimit)
		}
		if CollaborationNeedsEditor(agent.Config.Collaboration, turn) && !CanEditCollaboration(ctx, agent) {
			return nil, errors.New("only an agent editor can expand collaboration or override members")
		}
	}
	if types.HasIMKnowledgeScope(ctx) {
		return mergeTurnCollaborationFor("im", agent.Config.Collaboration, turn, 0)
	}
	return mergeTurnCollaborationFor("web", agent.Config.Collaboration, turn, deploymentModelCallLimit)
}

func automationCollaboration(
	stored, turn *types.CollaborationConfig, deploymentModelCallLimit ...int,
) (*types.CollaborationConfig, error) {
	limit := 0
	if len(deploymentModelCallLimit) > 0 {
		limit = deploymentModelCallLimit[0]
	}
	policy, err := mergeTurnCollaborationFor("web", stored, turn, limit)
	if err != nil || policy == nil || policy.Mode == types.CollaborationModeOff {
		return policy, err
	}
	if policy.TimeoutSeconds == 0 && policy.MaxConcurrency == 0 && policy.TokenLimit == 0 && policy.ModelCallLimit == 0 && policy.CostLimitMicros == 0 {
		return nil, nil
	}
	return &types.CollaborationConfig{
		Mode: types.CollaborationModeAuto, MaxConcurrency: policy.MaxConcurrency, TimeoutSeconds: policy.TimeoutSeconds,
		CostLimitMicros: policy.CostLimitMicros, CostCurrency: policy.CostCurrency, ModelCallLimit: policy.ModelCallLimit, TokenLimit: policy.TokenLimit, PolicyOrigin: policy.PolicyOrigin,
	}, nil
}

// Preserve the original resource ceilings on suspension. Keep inherited member
// definitions on the agent so a resume must load the current authorised team.
func resumableCollaboration(ctx context.Context, requested *types.CollaborationConfig) *types.CollaborationConfig {
	effective := types.CollaborationConfigFromContext(ctx)
	if effective == nil {
		return requested.Clone()
	}
	if requested == nil || requested.Members == nil {
		effective.Members = nil
	}
	return effective
}

// A per-turn preference can narrow explicit resource ceilings. A missing
// member list inherits the team; an editor may deliberately send [] to clear it.
func mergeTurnCollaboration(stored, turn *types.CollaborationConfig) (*types.CollaborationConfig, error) {
	return mergeTurnCollaborationFor("web", stored, turn, 0)
}

func mergeTurnCollaborationFor(
	surface string, stored, turn *types.CollaborationConfig, deploymentModelCallLimit int,
) (*types.CollaborationConfig, error) {
	resolution, err := types.ResolveCollaborationPolicy(types.CollaborationPolicyInput{
		Surface:                  surface,
		Agent:                    stored,
		Turn:                     turn,
		DeploymentModelCallLimit: deploymentModelCallLimit,
	})
	if err != nil {
		return nil, err
	}
	return resolution.Config, nil
}
