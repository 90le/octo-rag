package types

import "context"

// IMWorkspaceIdentity freezes channel facts supplied by native admission, not
// by the model. It is only meaningful alongside a live IMSandboxGrant.
type IMWorkspaceIdentity struct {
	TenantID                                                                       uint64
	SessionID, AgentID, Subject, ConnectionID, MappingID, AccountID, BotGeneration string
	ConversationID, ConversationKind, SubchannelID, ScopeID, Revision              string
	StableIdentity                                                                 string
	Delivery                                                                       bool
	Project                                                                        bool
}
type imWorkspaceIdentityKey struct{}

// WithIMWorkspaceIdentity binds one verified native turn to the original user.
func WithIMWorkspaceIdentity(ctx context.Context, identity IMWorkspaceIdentity) context.Context {
	return context.WithValue(ctx, imWorkspaceIdentityKey{}, identity)
}

// IMWorkspaceIdentityFromContext does not itself authorize access.
func IMWorkspaceIdentityFromContext(ctx context.Context) (IMWorkspaceIdentity, bool) {
	identity, ok := ctx.Value(imWorkspaceIdentityKey{}).(IMWorkspaceIdentity)
	return identity, ok
}
