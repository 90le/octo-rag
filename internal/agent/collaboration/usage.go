package collaboration

import (
	"math"

	"github.com/Tencent/WeKnora/internal/types"
)

// Usage contains provider token counts and an optional estimate, never a bill.
// Estimates are derived on demand from the frozen member quote.
type Usage struct {
	PromptTokens     int      `json:"prompt_tokens"`
	CompletionTokens int      `json:"completion_tokens"`
	TotalTokens      int      `json:"total_tokens"`
	EstimatedCost    *float64 `json:"estimated_cost,omitempty"`
	Currency         string   `json:"currency,omitempty"`
}

func (g *Group) profile(name string) types.CollaborationMember {
	if g.Config != nil {
		for _, profile := range g.Config.Members {
			if profile.Name == name {
				return profile
			}
		}
	}
	return types.CollaborationMember{}
}

func (u *Usage) counts() *Usage {
	if u == nil || u.PromptTokens < 0 || u.CompletionTokens < 0 || u.TotalTokens < 0 ||
		u.PromptTokens > math.MaxInt-u.CompletionTokens {
		return nil
	}
	return &Usage{
		PromptTokens: u.PromptTokens, CompletionTokens: u.CompletionTokens,
		TotalTokens: max(u.TotalTokens, u.PromptTokens+u.CompletionTokens),
	}
}

// The latest result for a run is cumulative over any prompt continuations.
// Distinct turns (including explicit retries) count once; inherited runs do not.
func taskUsage(m *Member, profile types.CollaborationMember) *Usage {
	var sum Usage
	price := profile.Pricing
	found := false
	for _, run := range m.Runs {
		if run.Inherited || run.Result.Usage == nil {
			continue
		}
		u := run.Result.Usage.counts()
		if u == nil || u.TotalTokens > math.MaxInt-sum.TotalTokens {
			return nil
		}
		found = true
		sum.PromptTokens += u.PromptTokens
		sum.CompletionTokens += u.CompletionTokens
		sum.TotalTokens += u.TotalTokens
		if u.TotalTokens != u.PromptTokens+u.CompletionTokens ||
			(profile.ModelID != "" && run.Result.ModelID != profile.ModelID) {
			price = nil
		}
	}
	if !found {
		return nil
	}
	if price != nil {
		cost := (float64(sum.PromptTokens)*price.InputPerMillion +
			float64(sum.CompletionTokens)*price.OutputPerMillion) / 1_000_000
		sum.EstimatedCost, sum.Currency = &cost, price.Currency
	}
	return &sum
}
