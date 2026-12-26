package types

import "context"

// RunMode says whether anyone can answer the prompts an agent run raises.
type RunMode string

const (
	// RunModeAttended is a run whose client renders prompt cards and answers
	// them, including web and embedded chat with an interactive session.
	// This says nothing about permission to approve host operations.
	RunModeAttended RunMode = "attended"
	// RunModeDeferred is a run nobody watches now whose owner can answer
	// later: a prompt suspends the run until it is answered.
	RunModeDeferred RunMode = "deferred"
	// RunModeUnattended refuses prompts immediately. API-key chat, MCP ask
	// and IM requests use this mode unless a caller explicitly supports prompts.
	RunModeUnattended RunMode = "unattended"
)

// Normalize returns m, treating anything unknown, including empty, as
// unattended: a run is only answerable when its caller says so.
func (m RunMode) Normalize() RunMode {
	switch m {
	case RunModeAttended, RunModeDeferred:
		return m
	default:
		return RunModeUnattended
	}
}

// Attended reports whether a client can answer prompts now.
func (m RunMode) Attended() bool { return m.Normalize() == RunModeAttended }

// WithRunMode attaches the run's mode to ctx.
func WithRunMode(ctx context.Context, m RunMode) context.Context {
	return context.WithValue(ctx, RunModeContextKey, m.Normalize())
}

// RunModeFromContext returns the mode attached to ctx, unattended when none.
func RunModeFromContext(ctx context.Context) RunMode {
	if ctx == nil {
		return RunModeUnattended
	}
	if m, ok := ctx.Value(RunModeContextKey).(RunMode); ok {
		return m.Normalize()
	}
	if turn, ok := TurnRequestContextFromContext(ctx); ok && turn.RunMode != "" {
		return turn.RunMode.Normalize()
	}
	return RunModeUnattended
}

// WithAccessLevel records the run's effective access level.
func WithAccessLevel(ctx context.Context, level AssistantAccessLevel) context.Context {
	return context.WithValue(ctx, AccessLevelContextKey, level)
}

// AccessLevelFromContext is the run's access level. A context that never
// set one gets AssistantAccessAutoWrite, the level of an agent with no
// configured ceiling.
func AccessLevelFromContext(ctx context.Context) AssistantAccessLevel {
	if ctx == nil {
		return AssistantAccessAutoWrite
	}
	if level, ok := ctx.Value(AccessLevelContextKey).(AssistantAccessLevel); ok && level.Valid() {
		return level
	}
	if turn, ok := TurnRequestContextFromContext(ctx); ok && turn.AccessLevel.Valid() {
		return turn.AccessLevel
	}
	return AssistantAccessAutoWrite
}

// CanManageHostApprovals requires the explicit, signed-in user from the web
// authentication middleware. A storage owner or a delegated identity alone
// never authorizes local machine access.
func CanManageHostApprovals(ctx context.Context) bool {
	return HasDirectWebPrincipal(ctx)
}

// HasDirectWebPrincipal requires interactive web authentication. In particular,
// PrincipalFromContext's legacy user-ID fallback cannot authorize controls.
func HasDirectWebPrincipal(ctx context.Context) bool {
	if ctx == nil || HasIMKnowledgeScope(ctx) {
		return false
	}
	_, api := TenantAPIKeyScopeFromContext(ctx)
	p, ok := ctx.Value(PrincipalContextKey).(Principal)
	_, dispatched := AuditAgentActionFromContext(ctx)
	return !api && !dispatched && ok && p.Valid() && p.Type == PrincipalWebUser && p.ActingVia == ""
}
