package octointegration

import (
	"context"
)

// ExpertComparison previously split comparison queries with a fixed grammar
// regex; semantic multi-target comparison is now delegated by the Lead LLM.
func ExpertComparison(string) []RelayProductQuestion {
	return nil
}

func (s *RelayStore) comparisonParts(ctx context.Context, tenant uint64, in RelayRouteInput, parts []RelayProductQuestion) ([]RelayProductQuestion, error) {
	seen := map[string]bool{}
	for i, part := range parts {
		sub := in
		sub.Product, sub.Question = part.Product, part.Question
		d, err := s.Route(ctx, tenant, sub)
		if err != nil || seen[d.TargetID] || !d.allowsProductPart() {
			return nil, ErrRelayDenied
		}
		view, err := s.readRule(ctx, tenant, d.TargetID)
		if err != nil || !view.Enabled || view.Revision != d.Revision || view.Rule == nil || !relayProductMatches(view.Rule, part.Product) {
			return nil, ErrRelayDenied
		}
		parts[i].Product = view.Rule.Name
		seen[d.TargetID] = true
	}
	return parts, nil
}
