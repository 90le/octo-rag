package types

import "context"

// IMMemberCoordinator binds a checked IM plan; this is never parsed from a request.
type IMMemberCoordinator struct {
	TenantID                                                        uint64
	SessionID, LeadID, Name, AgentID, ModelID, AgentVersion, TeamID string
	TeamRevision                                                    int64
	Prices                                                          map[string]*CollaborationPricing
	Plan                                                            *CollaborationConfig
}
type imCoordinatorKey struct{}

func cloneCoordinatorPrices(prices map[string]*CollaborationPricing) map[string]*CollaborationPricing {
	out := make(map[string]*CollaborationPricing, len(prices))
	for k, v := range prices {
		if v != nil {
			price := *v
			out[k] = &price
		}
	}
	return out
}

// WithIMMemberCoordinator pins a copy of the authorized roster and prices.
func WithIMMemberCoordinator(ctx context.Context, c IMMemberCoordinator) context.Context {
	c.Plan = c.Plan.Clone()
	c.Prices = cloneCoordinatorPrices(c.Prices)
	return context.WithValue(ctx, imCoordinatorKey{}, c)
}

// IMMemberCoordinatorFromContext returns an isolated plan for this execution.
func IMMemberCoordinatorFromContext(ctx context.Context) (IMMemberCoordinator, bool) {
	c, ok := ctx.Value(imCoordinatorKey{}).(IMMemberCoordinator)
	if ok {
		c.Plan = c.Plan.Clone()
		c.Prices = cloneCoordinatorPrices(c.Prices)
	}
	return c, ok
}
