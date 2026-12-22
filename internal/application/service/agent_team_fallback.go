package service

import (
	"context"
	"math"
	"strconv"
	"strings"

	"github.com/Tencent/WeKnora/internal/agent"
	"github.com/Tencent/WeKnora/internal/agent/collaboration"
	"github.com/Tencent/WeKnora/internal/models/chat"
	"github.com/Tencent/WeKnora/internal/types"
)

// resolvedAgentWindow is evaluated on every new or resumed turn, after
// selecting its own model. A restored preference cannot enlarge a window.
func resolvedAgentWindow(configured, provider int) int {
	if provider > 0 && configured > provider {
		return provider
	}
	return types.AgentMaxContextTokens(configured, provider)
}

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

func teamModelRate(m *types.Model) types.ModelRate {
	if m == nil {
		return types.ModelRate{}
	}
	cfg := m.Parameters.ExtraConfig
	input, inErr := strconv.ParseInt(cfg["team_input_nanos_per_token"], 10, 64)
	output, outErr := strconv.ParseInt(cfg["team_output_nanos_per_token"], 10, 64)
	if inErr != nil || outErr != nil {
		return types.ModelRate{}
	}
	return types.ModelRate{Currency: cfg["team_cost_currency"], InputNanos: input, OutputNanos: output}
}

type (
	fallbackClient      = chat.Chat
	boundedTeamFallback struct {
		fallbackClient
		bound          int64
		window, output int
		rate           types.ModelRate
	}
)

// TeamWindow reports the alternative's live, reauthorized provider limits.
func (m boundedTeamFallback) TeamWindow() (int, int) { return m.window, m.output }

// TeamModelRate carries the reauthorized alternate model's unit rates.
func (m boundedTeamFallback) TeamModelRate() types.ModelRate { return m.rate }

// TeamTokenBound supplies the reauthorized alternate model's own bound.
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
			return boundedTeamFallback{fallbackClient: client, bound: teamTokenBound(info), rate: teamModelRate(info), window: info.Parameters.ContextWindow, output: info.Parameters.MaxOutputTokens}, nil
		})
	}
	return result
}
