package types

import (
	"context"
	"slices"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestTurnRequestContextRoundtripAndFallbackGetters(t *testing.T) {
	t.Parallel()

	var nilCtx context.Context
	_, ok := TurnRequestContextFromContext(nilCtx)
	require.False(t, ok)
	_, ok = TurnRequestContextFromContext(context.Background())
	require.False(t, ok)

	want := TurnRequestContext{
		SessionID:       "sess-123",
		TenantID:        42,
		SandboxTenantID: 7,
		RunMode:         RunModeAttended,
		AccessLevel:     AssistantAccessConfirm,
		Language:        "en-US",
	}
	ctx := WithTurnRequestContext(nilCtx, want)

	got, ok := TurnRequestContextFromContext(ctx)
	require.True(t, ok)
	require.Equal(t, want, got)

	tenantID, ok := TenantIDFromContext(ctx)
	require.True(t, ok)
	require.Equal(t, uint64(42), tenantID)

	sessionTenantID, ok := SessionTenantIDFromContext(ctx)
	require.True(t, ok)
	require.Equal(t, uint64(42), sessionTenantID)

	sandboxTenantID, ok := SandboxTenantIDFromContext(ctx)
	require.True(t, ok)
	require.Equal(t, uint64(7), sandboxTenantID)

	sessionID, ok := SessionIDFromContext(ctx)
	require.True(t, ok)
	require.Equal(t, "sess-123", sessionID)

	lang, ok := LanguageFromContext(ctx)
	require.True(t, ok)
	require.Equal(t, "en-US", lang)

	require.Equal(t, RunModeAttended, RunModeFromContext(ctx))
	require.Equal(t, AssistantAccessConfirm, AccessLevelFromContext(ctx))
	require.False(t, IsMCPOAuthNonInteractive(ctx))

	// Zero SandboxTenantID in TurnRequestContext falls back to TenantID.
	noSandboxCtx := WithTurnRequestContext(context.Background(), TurnRequestContext{
		TenantID: 55,
		RunMode:  RunModeDeferred,
	})
	sbID, ok := SandboxTenantIDFromContext(noSandboxCtx)
	require.True(t, ok)
	require.Equal(t, uint64(55), sbID)
	require.Equal(t, RunModeDeferred, RunModeFromContext(noSandboxCtx))
	require.True(t, IsMCPOAuthNonInteractive(noSandboxCtx))
	require.Equal(t, AssistantAccessAutoWrite, AccessLevelFromContext(noSandboxCtx))
}

func TestTurnRequestContextExplicitKeysTakePrecedence(t *testing.T) {
	t.Parallel()

	base := WithTurnRequestContext(context.Background(), TurnRequestContext{
		SessionID:       "sess-turn",
		TenantID:        10,
		SandboxTenantID: 20,
		RunMode:         RunModeAttended,
		AccessLevel:     AssistantAccessReadOnly,
		Language:        "zh-CN",
	})

	ctx := WithExecutionTenant(base, 99)
	ctx = WithSandboxTenantID(ctx, 88)
	ctx = WithSessionID(ctx, "sess-explicit")
	ctx = context.WithValue(ctx, LanguageContextKey, "ja-JP")
	ctx = WithRunMode(ctx, RunModeUnattended)
	ctx = WithAccessLevel(ctx, AssistantAccessConfirm)

	tenantID, ok := TenantIDFromContext(ctx)
	require.True(t, ok)
	require.Equal(t, uint64(99), tenantID)

	sandboxTenantID, ok := SandboxTenantIDFromContext(ctx)
	require.True(t, ok)
	require.Equal(t, uint64(88), sandboxTenantID)

	sessionID, ok := SessionIDFromContext(ctx)
	require.True(t, ok)
	require.Equal(t, "sess-explicit", sessionID)

	lang, ok := LanguageFromContext(ctx)
	require.True(t, ok)
	require.Equal(t, "ja-JP", lang)

	require.Equal(t, RunModeUnattended, RunModeFromContext(ctx))
	require.True(t, IsMCPOAuthNonInteractive(ctx))
	require.Equal(t, AssistantAccessConfirm, AccessLevelFromContext(ctx))

	// Original base context remains isolated.
	baseTenant, _ := TenantIDFromContext(base)
	require.Equal(t, uint64(10), baseTenant)
	require.Equal(t, RunModeAttended, RunModeFromContext(base))
	require.False(t, IsMCPOAuthNonInteractive(base))
}

func TestWithTenantScopeCompatibilityAndZeroSkipping(t *testing.T) {
	t.Parallel()

	var nilCtx context.Context
	tenant := &Tenant{ID: 77, Name: "acme"}
	ctx := WithTenantScope(nilCtx, 77, tenant, "  en-US  ")

	require.Equal(t, uint64(77), ctx.Value(TenantIDContextKey))
	require.Same(t, tenant, ctx.Value(TenantInfoContextKey))
	require.Equal(t, "en-US", ctx.Value(LanguageContextKey))

	tid, ok := TenantIDFromContext(ctx)
	require.True(t, ok)
	require.Equal(t, uint64(77), tid)
	info, ok := TenantInfoFromContext(ctx)
	require.True(t, ok)
	require.Same(t, tenant, info)
	lang, ok := LanguageFromContext(ctx)
	require.True(t, ok)
	require.Equal(t, "en-US", lang)

	// Zero / nil / blank values do not overwrite existing context keys.
	derived := WithTenantScope(ctx, 0, nil, "   ")
	require.Equal(t, uint64(77), derived.Value(TenantIDContextKey))
	require.Same(t, tenant, derived.Value(TenantInfoContextKey))
	require.Equal(t, "en-US", derived.Value(LanguageContextKey))
}

func TestTurnRequestContextCloneDecision(t *testing.T) {
	t.Parallel()

	clone, declared := ContextCloneDecision(TurnRequestContextKey)
	require.True(t, declared)
	require.True(t, clone)
	require.True(t, slices.Contains(ContextKeysClonedAcrossDetach(), TurnRequestContextKey))
}
