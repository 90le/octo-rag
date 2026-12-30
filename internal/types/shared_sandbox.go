package types

import "context"

type sharedSandboxSessionKey struct{}

// WithSharedSandboxSessionID is server-only routing for delegated workspace
// operations. It grants no access and never changes conversation identity.
func WithSharedSandboxSessionID(ctx context.Context, id string) context.Context {
	return context.WithValue(ctx, sharedSandboxSessionKey{}, id)
}

// SharedSandboxSessionIDFromContext returns the server-selected parent or an empty string.
func SharedSandboxSessionIDFromContext(ctx context.Context) string {
	id, _ := ctx.Value(sharedSandboxSessionKey{}).(string)
	return id
}

// WithSharedSandboxCaller preserves the member's narrowed knowledge scope
// and its admission check, without letting its deadline stop the parent VM.
func WithSharedSandboxCaller(ioCtx, caller context.Context) context.Context {
	ids := imTurnAuthorityFromContext(caller).knowledgeBaseIDs
	ioCtx = WithIMKnowledgeScope(ioCtx, ids)
	return context.WithValue(ioCtx, sharedSandboxCallerKey{}, caller.Err)
}

type sharedSandboxCallerKey struct{}

// CheckSharedSandboxCaller rejects new I/O after either worker or parent cancellation.
func CheckSharedSandboxCaller(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if check, ok := ctx.Value(sharedSandboxCallerKey{}).(func() error); ok {
		return check()
	}
	return nil
}
