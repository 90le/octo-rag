package types

import (
	"context"
	"errors"
)

type (
	imOpenRevisionKey  struct{}
	imOriginalCheckKey struct{}
)

// WithIMOriginals records the approved release. Empty means text only.
func WithIMOriginals(ctx context.Context, revision string) context.Context {
	return context.WithValue(ctx, imOpenRevisionKey{}, revision)
}

// IMOriginalsFromContext distinguishes text-only from legacy authorization.
func IMOriginalsFromContext(ctx context.Context) (string, bool) {
	v, ok := ctx.Value(imOpenRevisionKey{}).(string)
	return v, ok
}

// WithIMOriginalCheck binds the live turn authority to this context.
func WithIMOriginalCheck(ctx context.Context, check func(context.Context, string, string, string) (string, error)) context.Context {
	return context.WithValue(ctx, imOriginalCheckKey{}, check)
}

// RecheckIMOriginal returns the current approved digest; a missing authorizer denies access.
func RecheckIMOriginal(ctx context.Context, kbID, docID, resID string) (string, error) {
	check, _ := ctx.Value(imOriginalCheckKey{}).(func(context.Context, string, string, string) (string, error))
	if check == nil {
		return "", errors.New("original source authorization unavailable")
	}
	return check(ctx, kbID, docID, resID)
}
