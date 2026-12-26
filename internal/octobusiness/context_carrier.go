package octobusiness

import "context"

type turnCarrierKey struct{}

// TurnCarrier consolidates turn-local octobusiness context state under a single
// context key. Every derivation clones the carrier (copy-on-write) so child
// turns and nested authority checks never mutate a parent context's bindings.
type TurnCarrier struct {
	principal              *Principal
	fileDeliverySink       *fileDeliverySink
	fileDeliveryAuthority  *fileDeliveryAuthority
	fileDeliveryExtraCheck func(context.Context) error
	legacyMarkdownCall     bool
	originalTurn           *originalTurn
	reportAuthority        string
	hasReportAuthority     bool
	reportSink             ReportSink
	retrievalTrace         *RetrievalTrace
}

func turnCarrierFromContext(ctx context.Context) (*TurnCarrier, bool) {
	if ctx == nil {
		return nil, false
	}
	c, ok := ctx.Value(turnCarrierKey{}).(*TurnCarrier)
	return c, ok && c != nil
}

func withTurnCarrier(ctx context.Context, fn func(*TurnCarrier)) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	var next TurnCarrier
	if cur, ok := turnCarrierFromContext(ctx); ok {
		next = *cur
	}
	if fn != nil {
		fn(&next)
	}
	return context.WithValue(ctx, turnCarrierKey{}, &next)
}

func retrievalTraceFromContext(ctx context.Context) (*RetrievalTrace, bool) {
	c, ok := turnCarrierFromContext(ctx)
	if !ok || c.retrievalTrace == nil {
		return nil, false
	}
	return c.retrievalTrace, true
}
