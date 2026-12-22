package types

import (
	"context"
	"errors"
)

// IMOriginal pins a source object to its approved bytes.
type IMOriginal struct {
	ResourceID string
	SHA256     string
}
type (
	// IMOriginals is keyed by knowledge ID. An empty map means text only.
	IMOriginals    map[string]IMOriginal
	imOriginalsKey struct{}
)

// WithIMOriginals attaches the open scope to the current turn.
func WithIMOriginals(ctx context.Context, allowed IMOriginals) context.Context {
	return context.WithValue(ctx, imOriginalsKey{}, allowed)
}

type imOriginalCheckKey struct{}

// WithIMOriginalCheck binds the live turn authority to this context.
func WithIMOriginalCheck(ctx context.Context, check func(context.Context) error) context.Context {
	return context.WithValue(ctx, imOriginalCheckKey{}, check)
}

// RecheckIMOriginal requires a fresh membership and permission decision.
func RecheckIMOriginal(ctx context.Context) error {
	check, _ := ctx.Value(imOriginalCheckKey{}).(func(context.Context) error)
	if check == nil {
		return errors.New("original source authorization unavailable")
	}
	return check(ctx)
}

// IMOriginalsFromContext distinguishes a text-only scope from a legacy turn.
func IMOriginalsFromContext(ctx context.Context) (IMOriginals, bool) {
	v, ok := ctx.Value(imOriginalsKey{}).(IMOriginals)
	return v, ok
}
