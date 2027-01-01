package service

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/Tencent/WeKnora/internal/agent"
	"github.com/Tencent/WeKnora/internal/agent/collaboration"
	"github.com/Tencent/WeKnora/internal/agent/tools"
	"github.com/Tencent/WeKnora/internal/answerevidence"
	"github.com/Tencent/WeKnora/internal/types"
)

// configureCollaboration runs after an authenticated adapter acquires the
// parent. The adapter owns identity and snapshotting. Queueing, recovery and
// scheduling are shared so a required team runs even when the model never
// calls a delegation tool.
func configureCollaboration(
	ctx context.Context, b *collaboration.Binding, cfg *types.AgentConfig, query string, localOnly bool,
	resolve func(context.Context, types.CollaborationMember) (string, error),
) error {
	if b.Child != nil || (!localOnly && cfg.SharedAgentReadOnly) || cfg.SkillInstallMode() ||
		(cfg.Collaboration != nil && cfg.Collaboration.Mode == types.CollaborationModeOff) {
		return collaboration.ErrScope
	}
	policy := cfg.Collaboration.Clone()
	if !b.RequireSelection && policy != nil && policy.Mode == types.CollaborationModeRequired && len(policy.Members) == 0 {
		policy.Members = []types.CollaborationMember{
			{Name: "analysis", Role: "分析用户的问题，提出有依据的解决方案。仅汇报分析结果，不执行变更或对外发送。"},
			{Name: "review", Role: "独立核对需求、证据与风险，指出遗漏和验证方法。仅汇报核对结果，不执行变更或对外发送。"},
		}
	}
	configure := b.Runtime.Configure
	if localOnly {
		configure = b.Runtime.ConfigureLocal
	}
	if err := configure(ctx, b.Scope, b.ParentOwner, policy); err != nil {
		return err
	}
	group, err := b.Runtime.Store.Read(ctx, b.Scope)
	if err != nil {
		return err
	}
	// Resumes and approval continuations must keep the first turn's roster.
	// Do not revive removed team grants or swap identities under old messages.
	if !compatibleRoster(group.Config, policy) {
		return errors.New("collaboration permissions changed; start a newly authorized turn")
	}
	cfg.Collaboration = group.Config.Clone()
	b.Deadline = group.Deadline
	if group.Config == nil || group.Config.Mode != types.CollaborationModeRequired {
		if !localOnly {
			return filterInheritedMembers(ctx, b, group, resolve)
		}
		return nil
	}
	if group.RootQuery != "" {
		query = group.RootQuery
	}
	var pending []collaboration.SpawnRequest
	for _, member := range group.Config.Members {
		key := "required:" + member.Name
		if group.Requests[key] != "" {
			continue
		}
		if resolve == nil || strings.TrimSpace(query) == "" || (b.Recovered && group.RootQuery == "") {
			return errors.New("required collaboration has no authorized assignment")
		}
		snapshot, err := resolve(ctx, member)
		if err != nil {
			return fmt.Errorf("cannot delegate to %q: %w", member.Name, err)
		}
		pending = append(pending, collaboration.SpawnRequest{
			Key: key, Name: member.Name, AgentID: member.AgentID,
			Config: snapshot, Query: tools.CollaborationAssignment(member, query),
			Role: member.Role, ExplicitPlan: true,
		})
	}
	if len(pending) == 0 {
		return nil
	}
	// An invalid last member must not leave earlier members running.
	_, err = b.Runtime.SpawnBatch(b.Context(ctx), b.Scope, pending)
	return err
}

func compatibleRoster(frozen, current *types.CollaborationConfig) bool {
	if frozen == nil || len(frozen.Members) == 0 {
		return current == nil || len(current.Members) == 0
	}
	if current == nil {
		return false
	}
	for _, saved := range frozen.Members {
		allowed := false
		for _, m := range current.Members {
			if m.Name == saved.Name && m.AgentID == saved.AgentID && m.ModelID == saved.ModelID &&
				m.Lightweight == saved.Lightweight &&
				coversMemberResources(m.KnowledgeBaseIDs, saved.KnowledgeBaseIDs) &&
				coversMemberResources(m.SkillNames, saved.SkillNames) {
				allowed = true
				break
			}
		}
		if !allowed {
			return false
		}
	}
	return true
}

func coversMemberResources(current, frozen []string) bool {
	if current == nil {
		return true
	}
	return frozen != nil && len(intersectPreservingRequestOrder(frozen, current)) == len(frozen)
}

func (s *AgentCollaboration) attachWebTeam(
	ctx context.Context, b *collaboration.Binding, cfg *types.AgentConfig, registry *tools.ToolRegistry,
) error {
	if b.Child != nil {
		for _, tool := range tools.NewCollaborationTools(b, nil) {
			registry.RegisterTool(tool)
		}
		return nil
	}
	// Capture native tools before registration. Do not let child tasks acquire
	// management commands, integrations or future tools by inheriting names.
	turn := answerevidence.WithContract(ctx, types.CollaborationQueryFromContext(ctx))
	toolNames := agent.TurnTools(turn, registry).ListTools()
	resolve := func(ctx context.Context, m types.CollaborationMember) (string, error) {
		return s.snapshotMember(ctx, cfg, toolNames, m)
	}
	if err := configureCollaboration(ctx, b, cfg, types.CollaborationQueryFromContext(ctx), false, resolve); err != nil {
		return err
	}
	var members []types.CollaborationMember
	if cfg.Collaboration != nil {
		if cfg.Collaboration.Mode == types.CollaborationModeOff {
			return errors.New("collaboration is disabled for this turn")
		}
		members = cfg.Collaboration.Members
	}
	resolveNamed := func(ctx context.Context, name, id string) (string, error) {
		for _, member := range members {
			if member.Name == name && member.AgentID == id {
				return resolve(ctx, member)
			}
		}
		if len(members) != 0 {
			return "", collaboration.ErrScope
		}
		return resolve(ctx, types.CollaborationMember{
			Name:        name,
			AgentID:     id,
			Lightweight: tools.IsLightweightWorkerRequest(ctx),
		})
	}
	for _, tool := range tools.NewTeamCollaborationTools(b, resolveNamed, members...) {
		registry.RegisterTool(tool)
	}
	return nil
}
