package octobusiness

import "context"

// WithReportAuthority fixes the authorization used while querying a report.
// The sink must compare it again after upload and before the message is sent.
func WithReportAuthority(ctx context.Context, p Principal) context.Context {
	return withTurnCarrier(ctx, func(c *TurnCarrier) {
		c.reportAuthority = reportAuthority(p)
		c.hasReportAuthority = true
	})
}

func ValidateReportAuthority(ctx context.Context) error {
	c, ok := turnCarrierFromContext(ctx)
	if !ok || !c.hasReportAuthority {
		return nil
	} // Non-report artifacts keep their ordinary authorization.
	current, err := currentPrincipal(ctx)
	if err != nil || reportAuthority(current) != c.reportAuthority {
		return ErrDenied
	}
	return nil
}
