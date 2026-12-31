package types

import (
	"context"
	"errors"
	"slices"
)

// IMOriginalsLiveMode selects the currently published document instead of a release snapshot.
const IMOriginalsLiveMode = "live"

// IsIMOriginalsLiveMode reports whether revision uses live published-document verification.
func IsIMOriginalsLiveMode(revision string) bool { return revision == IMOriginalsLiveMode }

// WithIMOriginals records the approved release. Empty means text only.
func WithIMOriginals(ctx context.Context, revision string) context.Context {
	return withIMTurnAuthority(ctx, func(a *imTurnAuthority) { a.hasOpenOriginals = true; a.openOriginalsRevision = revision })
}

// WithIMOriginalScope binds a native release to its agent-selected libraries.
// An explicitly empty selection grants no originals, even in a public query scope.
func WithIMOriginalScope(ctx context.Context, revision string, ids []string) context.Context {
	return withIMTurnAuthority(ctx, func(a *imTurnAuthority) {
		a.hasOpenOriginals = true
		a.openOriginalsRevision = revision
		a.hasOriginalScope = true
		a.originalScopeIDs = slices.Clone(ids)
	})
}

// IMOriginalScopeAllows narrows the query scope for native original access.
// Legacy readers without a native scope still require their own live authorization.
func IMOriginalScopeAllows(ctx context.Context, kbID string) bool {
	a := imTurnAuthorityFromContext(ctx)
	return IMKnowledgeScopeAllows(ctx, kbID) && (!a.hasOriginalScope || slices.Contains(a.originalScopeIDs, kbID))
}

// IMOriginalsFromContext distinguishes text-only from legacy authorization.
func IMOriginalsFromContext(ctx context.Context) (string, bool) {
	a := imTurnAuthorityFromContext(ctx)
	return a.openOriginalsRevision, a.hasOpenOriginals
}

// WithIMOriginalCheck binds the live turn authority to this context.
func WithIMOriginalCheck(ctx context.Context, check func(context.Context, string, string, string) (string, error)) context.Context {
	return withIMTurnAuthority(ctx, func(a *imTurnAuthority) { a.originalCheck = check })
}

// RecheckIMOriginal returns the current approved digest; a missing authorizer denies access.
func RecheckIMOriginal(ctx context.Context, kbID, docID, resID string) (string, error) {
	check := imTurnAuthorityFromContext(ctx).originalCheck
	if check == nil || !IMOriginalScopeAllows(ctx, kbID) {
		return "", errors.New("original source authorization unavailable")
	}
	return check(ctx, kbID, docID, resID)
}
