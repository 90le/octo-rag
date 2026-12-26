package octobusiness

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
)

func testSessionArtifactSink(t *testing.T, ctx context.Context) context.Context {
	t.Helper()
	return WithFileDeliverySink(
		ctx,
		func(context.Context, *ReportArtifact) error { return ErrDenied },
		func(context.Context) error { return nil },
	)
}

func TestSessionArtifactToolsGatedRegistration(t *testing.T) {
	noop := func(context.Context, string) (SessionArtifactResult, error) {
		return SessionArtifactResult{}, nil
	}

	t.Run("missing_original_turn", func(t *testing.T) {
		ctx := testSessionArtifactSink(t, WithPrincipal(t.Context(), Principal{AllowFileDelivery: true}))
		require.ErrorIs(t, ValidateSessionArtifactsAccess(ctx), ErrDenied)
		require.Empty(t, SessionArtifactTools(ctx))
		_, err := RunSessionArtifactTools(ctx)
		require.ErrorIs(t, err, ErrDenied)
	})

	t.Run("missing_or_mismatched_sink", func(t *testing.T) {
		noSinkCtx := WithPrincipal(t.Context(), Principal{AllowFileDelivery: true})
		noSinkCtx = WithSessionArtifactsTurn(noSinkCtx, noop, true)
		require.ErrorIs(t, ValidateSessionArtifactsAccess(noSinkCtx), ErrDenied)
		require.Empty(t, SessionArtifactTools(noSinkCtx))

		turnCtx := testSessionArtifactSink(t, WithPrincipal(t.Context(), Principal{AllowFileDelivery: true}))
		turnCtx = WithSessionArtifactsTurn(turnCtx, noop, true)
		require.NoError(t, ValidateSessionArtifactsAccess(turnCtx))

		// Re-binding a different sink must fail closed.
		swappedCtx := testSessionArtifactSink(t, turnCtx)
		require.ErrorIs(t, ValidateSessionArtifactsAccess(swappedCtx), ErrDenied)
		require.Empty(t, SessionArtifactTools(swappedCtx))

		// Closing the bound sink must fail closed.
		ClearDeliveredTextFiles(turnCtx)
		require.ErrorIs(t, ValidateSessionArtifactsAccess(turnCtx), ErrDenied)
		require.Empty(t, SessionArtifactTools(turnCtx))
	})

	t.Run("missing_principal", func(t *testing.T) {
		ctx := testSessionArtifactSink(t, t.Context())
		ctx = WithSessionArtifactsTurn(ctx, noop, true)
		require.ErrorIs(t, ValidateSessionArtifactsAccess(ctx), ErrDenied)
		require.Empty(t, SessionArtifactTools(ctx))
	})

	t.Run("can_list_false_without_knowledge_hides_both_tools", func(t *testing.T) {
		ctx := testSessionArtifactSink(t, WithPrincipal(t.Context(), Principal{AllowFileDelivery: true}))
		ctx = WithSessionArtifactsTurn(ctx, noop, false)
		require.ErrorIs(t, ValidateSessionArtifactsAccess(ctx), ErrDenied)
		require.Empty(t, SessionArtifactTools(ctx))

		// Even a manually attached turn with canList=false must not expose tools.
		sink, _ := ctx.Value(fileDeliverySinkKey{}).(*fileDeliverySink)
		manual := context.WithValue(ctx, originalTurnKey{}, &originalTurn{sink: sink, access: noop, canList: false})
		require.ErrorIs(t, ValidateSessionArtifactsAccess(manual), ErrDenied)
		require.Empty(t, SessionArtifactTools(manual))
	})

	t.Run("can_list_true_without_principal_file_delivery_hides_both_tools", func(t *testing.T) {
		ctx := testSessionArtifactSink(t, WithPrincipal(t.Context(), Principal{AllowFileDelivery: false}))
		ctx = WithSessionArtifactsTurn(ctx, noop, true)
		require.ErrorIs(t, ValidateSessionArtifactsAccess(ctx), ErrDenied)
		require.Empty(t, SessionArtifactTools(ctx))

		// If principal capability is dropped after turn attachment, tools stay hidden.
		authCtx := testSessionArtifactSink(t, WithPrincipal(t.Context(), Principal{AllowFileDelivery: true}))
		authCtx = WithSessionArtifactsTurn(authCtx, noop, true)
		downgraded := WithPrincipal(authCtx, Principal{AllowFileDelivery: false})
		require.ErrorIs(t, ValidateSessionArtifactsAccess(downgraded), ErrDenied)
		require.Empty(t, SessionArtifactTools(downgraded))
	})

	t.Run("can_list_true_exposes_list_and_deliver", func(t *testing.T) {
		calls := 0
		ctx := testSessionArtifactSink(t, WithPrincipal(t.Context(), Principal{AllowFileDelivery: true}))
		ctx = WithSessionArtifactsTurn(ctx, func(_ context.Context, selection string) (SessionArtifactResult, error) {
			calls++
			if selection == "" {
				return SessionArtifactResult{Selection: "sel-1", Files: []SessionArtifact{{Number: 1, Name: "a.txt", State: "saved"}}}, nil
			}
			require.Equal(t, "sel-1", selection)
			return SessionArtifactResult{Accepted: true, Message: "sent"}, nil
		}, true)
		require.NoError(t, ValidateSessionArtifactsAccess(ctx))
		tools := SessionArtifactTools(ctx)
		require.Len(t, tools, 2)
		require.Equal(t, "list_session_artifacts", tools[0].Name())
		require.Equal(t, "deliver_artifact", tools[1].Name())

		res, err := RunSessionArtifactTools(ctx)
		require.NoError(t, err)
		require.True(t, res.Accepted)
		require.Equal(t, 2, calls)
	})

	t.Run("knowledge_original_only_exposes_only_deliver_artifact", func(t *testing.T) {
		calls := 0
		ctx := WithPrincipal(t.Context(), Principal{AllowOriginalDelivery: true, AllowFileDelivery: false})
		ctx = types.WithIMOriginals(ctx, "policy")
		ctx = types.WithKnowledgeOriginals(ctx, testOriginalReader{})
		ctx = testSessionArtifactSink(t, ctx)
		ctx = WithSessionArtifacts(ctx, func(_ context.Context, selection string) (SessionArtifactResult, error) {
			calls++
			require.Equal(t, "original://doc-1", selection)
			return SessionArtifactResult{Accepted: true, Message: "delivered"}, nil
		})
		require.NoError(t, ValidateSessionArtifactsAccess(ctx))
		tools := SessionArtifactTools(ctx)
		require.Len(t, tools, 1)
		require.Equal(t, "deliver_artifact", tools[0].Name())

		// Empty selection (list) is still denied on original-only turns.
		_, err := accessSessionArtifacts(ctx, "")
		require.ErrorIs(t, err, ErrDenied)
		require.Zero(t, calls)

		out, err := tools[0].Execute(ctx, json.RawMessage(`{"selection":"original://doc-1"}`))
		require.NoError(t, err)
		require.True(t, out.Success)
		require.Equal(t, 1, calls)
	})

	t.Run("allow_file_delivery_with_can_list_false_and_knowledge_exposes_only_deliver_artifact", func(t *testing.T) {
		ctx := WithPrincipal(t.Context(), Principal{AllowOriginalDelivery: true, AllowFileDelivery: true})
		ctx = types.WithIMOriginals(ctx, "policy")
		ctx = types.WithKnowledgeOriginals(ctx, testOriginalReader{})
		ctx = testSessionArtifactSink(t, ctx)
		ctx = WithSessionArtifactsTurn(ctx, noop, false)
		require.NoError(t, ValidateSessionArtifactsAccess(ctx))
		tools := SessionArtifactTools(ctx)
		require.Len(t, tools, 1)
		require.Equal(t, "deliver_artifact", tools[0].Name())

		// Non-original selection is denied when canList is false.
		_, err := accessSessionArtifacts(ctx, "sel-1")
		require.ErrorIs(t, err, ErrDenied)
	})

	t.Run("cancelled_context_fails_closed", func(t *testing.T) {
		base, cancel := context.WithCancel(t.Context())
		ctx := testSessionArtifactSink(t, WithPrincipal(base, Principal{AllowFileDelivery: true}))
		ctx = WithSessionArtifactsTurn(ctx, noop, true)
		cancel()
		require.ErrorIs(t, ValidateSessionArtifactsAccess(ctx), ErrDenied)
		require.Empty(t, SessionArtifactTools(ctx))
	})
}
