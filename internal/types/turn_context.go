package types

import (
	"context"
	"strings"
)

// TurnRequestContext consolidates per-turn execution metadata that would
// otherwise require separate context.WithValue allocations across request
// setup and detached execution. Explicit individual context keys still take
// precedence over fields stored here so narrow overrides (such as
// WithExecutionTenant or WithSandboxTenantID) remain intact.
type TurnRequestContext struct {
	SessionID       string
	TenantID        uint64
	SandboxTenantID uint64
	RunMode         RunMode
	AccessLevel     AssistantAccessLevel
	Language        string
}

// WithTurnRequestContext attaches turn metadata to ctx.
func WithTurnRequestContext(ctx context.Context, turn TurnRequestContext) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	return context.WithValue(ctx, TurnRequestContextKey, turn)
}

// TurnRequestContextFromContext extracts the consolidated turn metadata from ctx.
func TurnRequestContextFromContext(ctx context.Context) (TurnRequestContext, bool) {
	if ctx == nil {
		return TurnRequestContext{}, false
	}
	turn, ok := ctx.Value(TurnRequestContextKey).(TurnRequestContext)
	return turn, ok
}

// WithTenantScope applies tenant, tenant info, and language scope onto ctx
// using the standard individual context keys so direct ctx.Value readers stay
// compatible while eliminating multi-key boilerplate at call sites.
func WithTenantScope(ctx context.Context, tenantID uint64, tenantInfo *Tenant, language string) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	if tenantID != 0 {
		ctx = context.WithValue(ctx, TenantIDContextKey, tenantID)
	}
	if tenantInfo != nil {
		ctx = context.WithValue(ctx, TenantInfoContextKey, tenantInfo)
	}
	if lang := strings.TrimSpace(language); lang != "" {
		ctx = context.WithValue(ctx, LanguageContextKey, lang)
	}
	return ctx
}
