package octo

import "context"

type octoTurnStateKey struct{}

// octoTurnState consolidates private per-turn Octo adapter context state
// behind a single copy-on-write carrier.
type octoTurnState struct {
	fileDeliveryOwner string
	frozenOriginal    string
	hasFrozenOriginal bool
	originalDelivery  *originalDeliveryPlan
	batchObject       string
	replyRetryProof   *replyRetryProof
	relayReceipt      *string
	relayWindow       *relayWindow
}

func (s *octoTurnState) clone() *octoTurnState {
	if s == nil {
		return &octoTurnState{}
	}
	copied := *s
	return &copied
}

func octoTurnStateFromContext(ctx context.Context) *octoTurnState {
	if ctx == nil {
		return nil
	}
	state, _ := ctx.Value(octoTurnStateKey{}).(*octoTurnState)
	return state
}

// withOctoTurnState shallow-copies the parent *octoTurnState before invoking
// mutate so derived or sibling contexts never mutate parent state in-place.
func withOctoTurnState(ctx context.Context, mutate func(*octoTurnState)) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	next := octoTurnStateFromContext(ctx).clone()
	if mutate != nil {
		mutate(next)
	}
	return context.WithValue(ctx, octoTurnStateKey{}, next)
}
