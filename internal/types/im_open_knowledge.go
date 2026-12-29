package types

import (
	"context"
	"errors"
	"slices"
)

type (
	imOpenRevisionKey  struct{}
	imOriginalScopeKey struct{}
	imOriginalCheckKey struct{}
)

// WithIMOriginals records the approved release. Empty means text only.
func WithIMOriginals(ctx context.Context, revision string) context.Context {
	return context.WithValue(ctx, imOpenRevisionKey{}, revision)
}

// WithIMOriginalScope binds a native release to its agent-selected libraries.
// An explicitly empty selection grants no originals, even in a public query scope.
func WithIMOriginalScope(ctx context.Context, revision string, ids []string) context.Context {
	return context.WithValue(WithIMOriginals(ctx, revision), imOriginalScopeKey{}, slices.Clone(ids))
}

// IMOriginalScopeAllows narrows the query scope for native original access.
// Legacy readers without a native scope still require their own live authorization.
func IMOriginalScopeAllows(ctx context.Context, kbID string) bool {
	ids, scoped := ctx.Value(imOriginalScopeKey{}).([]string)
	return IMKnowledgeScopeAllows(ctx, kbID) && (!scoped || slices.Contains(ids, kbID))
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
	if check == nil || !IMOriginalScopeAllows(ctx, kbID) {
		return "", errors.New("original source authorization unavailable")
	}
	return check(ctx, kbID, docID, resID)
}
