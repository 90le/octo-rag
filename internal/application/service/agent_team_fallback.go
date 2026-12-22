package service

import (
	"context"
	"math"
	"strings"

	"github.com/Tencent/WeKnora/internal/agent"
	"github.com/Tencent/WeKnora/internal/agent/collaboration"
	"github.com/Tencent/WeKnora/internal/models/chat"
	"github.com/Tencent/WeKnora/internal/types"
)

// Use only server-declared provider limits. Estimated prompt token counts,
// agent preferences and guessed context windows are not safe reservations.
func teamTokenBound(m *types.Model) int64 {
	if m == nil || m.Parameters.ContextWindow <= 0 || m.Parameters.MaxOutputTokens <= 0 {
		return 0
	}
	input, output := int64(m.Parameters.ContextWindow), int64(m.Parameters.MaxOutputTokens)
	if input > math.MaxInt64-output {
		return 0
	}
	return input + output
}

type (
	fallbackClient      = chat.Chat
	boundedTeamFallback struct {
		fallbackClient
		bound int64
	}
)

func (m boundedTeamFallback) TeamTokenBound() int64 { return m.bound }

// Only explicit workspace approvals, on the same gateway and with a declared
// equivalent tool contract. No discovery or fallback to an arbitrary default.
func equivalentTeamModel(tenant uint64, primary, alt *types.Model) bool {
	if tenant == 0 || primary == nil || alt == nil || primary.ID == alt.ID || primary.Source != alt.Source {
		return false
	}
	for _, m := range []*types.Model{primary, alt} {
		if m.IsBuiltin || m.TenantID != tenant || m.Type != types.ModelTypeKnowledgeQA || m.Status != types.ModelStatusActive || m.UpdatedAt.IsZero() {
			return false
		}
	}
	a, b := primary.Parameters, alt.Parameters
	return a.BaseURL != "" && a.BaseURL == b.BaseURL && a.Provider != "" && a.Provider == b.Provider && a.InterfaceType == b.InterfaceType &&
		len(a.CustomHeaders) == 0 && len(b.CustomHeaders) == 0 && a.ContextWindow > 0 && b.ContextWindow >= a.ContextWindow &&
		a.MaxOutputTokens > 0 && b.MaxOutputTokens >= a.MaxOutputTokens && (!a.SupportsVision || b.SupportsVision) &&
		a.ExtraConfig["team_tool_contract"] != "" && a.ExtraConfig["team_tool_contract"] == b.ExtraConfig["team_tool_contract"]
}

func teamFallbacks(ctx context.Context, s *sessionService, id string, check func(context.Context) error) []agent.TeamFallback {
	provider, ok := s.modelService.(interface {
		chatModelWithInfo(context.Context, string) (chat.Chat, *types.Model, error)
	})
	if !ok || check == nil {
		return nil
	}
	tenant, _ := types.TenantIDFromContext(ctx)
	base, err := s.modelService.GetModelByID(ctx, id)
	if err != nil || base == nil || base.ID != id || base.TenantID != tenant || base.IsBuiltin {
		return nil
	}
	ids := strings.Split(base.Parameters.ExtraConfig["team_fallback_ids"], ",")
	if len(ids) > 2 {
		return nil
	}
	seen := map[string]bool{id: true}
	var result []agent.TeamFallback
	for _, v := range ids {
		next := strings.TrimSpace(v)
		if next == "" || seen[next] {
			return nil
		}
		seen[next] = true
		alt, err := s.modelService.GetModelByID(ctx, next)
		if err != nil || !equivalentTeamModel(tenant, base, alt) || alt.ID != next {
			continue
		}
		a, b := base.UpdatedAt, alt.UpdatedAt
		result = append(result, func(ctx context.Context) (chat.Chat, error) {
			if check(ctx) != nil {
				return nil, collaboration.ErrScope
			}
			current, err := s.modelService.GetModelByID(ctx, id)
			if err != nil || current == nil || current.ID != id || !a.Equal(current.UpdatedAt) || current.Parameters.ExtraConfig["team_fallback_ids"] != base.Parameters.ExtraConfig["team_fallback_ids"] {
				return nil, collaboration.ErrScope
			}
			client, info, err := provider.chatModelWithInfo(ctx, next)
			if err != nil || client == nil || client.GetModelID() != next || !equivalentTeamModel(tenant, current, info) || info.ID != next || !b.Equal(info.UpdatedAt) || check(ctx) != nil {
				return nil, collaboration.ErrScope
			}
			return boundedTeamFallback{fallbackClient: client, bound: teamTokenBound(info)}, nil
		})
	}
	return result
}
