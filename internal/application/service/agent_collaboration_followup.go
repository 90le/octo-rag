package service

import (
	"context"
	"encoding/json"
	"maps"
	"slices"

	"github.com/Tencent/WeKnora/internal/agent/collaboration"
	"github.com/Tencent/WeKnora/internal/agent/tools"
	"github.com/Tencent/WeKnora/internal/types"
)

func inheritedIdle(m *collaboration.Member) bool {
	return m != nil && m.Inherited && len(m.Runs) == 1 && m.Runs[0] != nil && m.Runs[0].Inherited
}

// An unconfigured Web conversation may continue an idle worker. Its old
// transcript and tools must still fit the current turn. Reauthorize outside
// the retried store callback and remove only untouched inherited copies.
func filterInheritedMembers(
	ctx context.Context, b *collaboration.Binding, g *collaboration.Group,
	resolve func(context.Context, types.CollaborationMember) (string, error),
) error {
	stale := make(map[string]bool)
	for _, m := range g.Members {
		if !inheritedIdle(m) {
			continue
		}
		if resolve == nil {
			return collaboration.ErrScope
		}
		var prev delegatedConfig
		lightweight := json.Unmarshal([]byte(m.ConfigJSON), &prev) == nil && prev.Limits != nil && prev.Limits.Lightweight
		raw, err := resolve(ctx, types.CollaborationMember{Name: m.Name, AgentID: m.AgentID, Lightweight: lightweight})
		if err != nil || !canContinueDelegation(m.ConfigJSON, raw) {
			stale[m.ID] = true
		}
	}
	if len(stale) == 0 {
		return nil
	}
	return b.Runtime.Store.Change(b.Context(ctx), b.Scope, func(current *collaboration.Group) error {
		if current.Status != "active" || current.LocalOwner != "" {
			return collaboration.ErrScope
		}
		current.Members = slices.DeleteFunc(current.Members, func(m *collaboration.Member) bool {
			return inheritedIdle(m) && stale[m.ID]
		})
		return nil
	})
}

func canContinueDelegation(previous, next string) bool {
	var old, fresh delegatedConfig
	if json.Unmarshal([]byte(previous), &old) != nil || json.Unmarshal([]byte(next), &fresh) != nil ||
		old.Agent.ID != fresh.Agent.ID || old.Agent.TenantID != fresh.Agent.TenantID ||
		old.ActingVia != fresh.ActingVia || old.runMode() != fresh.runMode() ||
		old.Access != fresh.Access || old.AssistantParent != fresh.AssistantParent ||
		old.modelID() != fresh.modelID() {
		return false
	}
	oldLightweight := old.Limits != nil && old.Limits.Lightweight
	freshLightweight := fresh.Limits != nil && fresh.Limits.Lightweight
	if oldLightweight != freshLightweight {
		return false
	}
	if a, b := old.Inherited, fresh.Inherited; a != nil && b != nil {
		return a.SandboxConfigID == b.SandboxConfigID && a.OperationsAgentID == b.OperationsAgentID &&
			(!a.Config.WebSearchEnabled || (b.Config.WebSearchEnabled &&
				a.Config.WebSearchProviderID == b.Config.WebSearchProviderID)) &&
			memberSubset(a.Config.MCPServices, b.Config.MCPServices) && memberSubset(a.SkillNames, b.SkillNames) &&
			memberSubset(a.WritableKBIDs, b.WritableKBIDs) && memberTargetsCovered(a.SearchTargets, b.SearchTargets) &&
			memberSubset(a.ToolNames, append(slices.Clone(b.ToolNames), tools.CollaborationToolNames...))
	}
	// Historical template records without an approved parent tool set cannot
	// provide evidence of the old scope. Keep the transcript, start a new task.
	a, b := old.Limits, fresh.Limits
	if old.Inherited != nil || fresh.Inherited != nil || a == nil || b == nil {
		return false
	}
	from, to := old.Agent.Config, fresh.Agent.Config
	return a.ParentAgentID == b.ParentAgentID && maps.Equal(a.SkillRefs, b.SkillRefs) && from.SandboxConfigID == to.SandboxConfigID &&
		(!from.WebSearchEnabled || (to.WebSearchEnabled && from.WebSearchProviderID == to.WebSearchProviderID)) &&
		memberSubset(from.MCPServices, to.MCPServices) && memberSubset(from.SelectedSkills, to.SelectedSkills) &&
		memberSubset(a.ToolNames, b.ToolNames) && memberSubset(a.WritableKBIDs, b.WritableKBIDs) &&
		memberTargetsCovered(a.SearchTargets, b.SearchTargets)
}

func memberSubset(old, current []string) bool {
	return len(old) == len(intersectPreservingRequestOrder(old, current))
}

func memberTargetsCovered(previous, current types.SearchTargets) bool {
	for _, old := range previous {
		covered := slices.ContainsFunc(current, func(t *types.SearchTarget) bool {
			if old == nil || t == nil || t.TenantID != old.TenantID || t.KnowledgeBaseID != old.KnowledgeBaseID {
				return false
			}
			if t.Type == types.SearchTargetTypeKnowledgeBase && len(t.TagIDs) == 0 && len(t.ScopeTagIDs) == 0 {
				return true
			}
			return old.Type == t.Type && slices.Equal(old.TagIDs, t.TagIDs) &&
				slices.Equal(old.ScopeTagIDs, t.ScopeTagIDs) && memberSubset(old.KnowledgeIDs, t.KnowledgeIDs)
		})
		if !covered {
			return false
		}
	}
	return true
}
