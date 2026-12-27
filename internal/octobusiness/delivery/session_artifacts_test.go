package delivery

import (
	"context"
	"encoding/json"
	"io"
	"testing"

	"github.com/Tencent/WeKnora/internal/octobusiness/shared"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
)

type testSessionOriginalReader struct{}

func (testSessionOriginalReader) CanShowCandidates() bool          { return true }
func (testSessionOriginalReader) Revalidate(context.Context) error { return nil }
func (testSessionOriginalReader) Read(context.Context, *types.Knowledge, int, io.Writer) (types.KnowledgeOriginalRef, error) {
	return types.KnowledgeOriginalRef{}, shared.ErrDenied
}

func testSessionArtifactSink(ctx context.Context, t *testing.T) context.Context {
	t.Helper()
	return WithFileDeliverySink(
		ctx,
		func(context.Context, *shared.ReportArtifact) error { return shared.ErrDenied },
		func(context.Context) error { return nil },
	)
}

func TestSessionArtifactToolsGatedRegistration(t *testing.T) {
	noop := func(context.Context, string) (shared.SessionArtifactResult, error) {
		return shared.SessionArtifactResult{}, nil
	}

	t.Run("missing_original_turn", func(t *testing.T) {
		ctx := testSessionArtifactSink(shared.WithPrincipal(t.Context(), shared.Principal{AllowFileDelivery: true}), t)
		require.ErrorIs(t, ValidateSessionArtifactsAccess(ctx), shared.ErrDenied)
		require.Empty(t, SessionArtifactTools(ctx))
		_, err := RunSessionArtifactTools(ctx)
		require.ErrorIs(t, err, shared.ErrDenied)
	})

	t.Run("missing_or_mismatched_sink", func(t *testing.T) {
		noSinkCtx := shared.WithPrincipal(t.Context(), shared.Principal{AllowFileDelivery: true})
		noSinkCtx = WithSessionArtifactsTurn(noSinkCtx, noop, true)
		require.ErrorIs(t, ValidateSessionArtifactsAccess(noSinkCtx), shared.ErrDenied)
		require.Empty(t, SessionArtifactTools(noSinkCtx))

		turnCtx := testSessionArtifactSink(shared.WithPrincipal(t.Context(), shared.Principal{AllowFileDelivery: true}), t)
		turnCtx = WithSessionArtifactsTurn(turnCtx, noop, true)
		require.NoError(t, ValidateSessionArtifactsAccess(turnCtx))

		// Re-binding a different sink must fail closed.
		swappedCtx := testSessionArtifactSink(turnCtx, t)
		require.ErrorIs(t, ValidateSessionArtifactsAccess(swappedCtx), shared.ErrDenied)
		require.Empty(t, SessionArtifactTools(swappedCtx))

		// Closing the bound sink must fail closed.
		ClearDeliveredTextFiles(turnCtx)
		require.ErrorIs(t, ValidateSessionArtifactsAccess(turnCtx), shared.ErrDenied)
		require.Empty(t, SessionArtifactTools(turnCtx))
	})

	t.Run("missing_principal", func(t *testing.T) {
		ctx := testSessionArtifactSink(t.Context(), t)
		ctx = WithSessionArtifactsTurn(ctx, noop, true)
		require.ErrorIs(t, ValidateSessionArtifactsAccess(ctx), shared.ErrDenied)
		require.Empty(t, SessionArtifactTools(ctx))
	})

	t.Run("can_list_false_without_knowledge_hides_both_tools", func(t *testing.T) {
		ctx := testSessionArtifactSink(shared.WithPrincipal(t.Context(), shared.Principal{AllowFileDelivery: true}), t)
		ctx = WithSessionArtifactsTurn(ctx, noop, false)
		require.ErrorIs(t, ValidateSessionArtifactsAccess(ctx), shared.ErrDenied)
		require.Empty(t, SessionArtifactTools(ctx))

		// Even a manually attached turn with canList=false must not expose tools.
		carrier, ok := shared.TurnCarrierFromContext(ctx)
		require.True(t, ok)
		sink := carrier.FileDeliverySink.(*fileDeliverySink)
		manual := shared.WithTurnCarrier(ctx, func(c *shared.TurnCarrier) {
			c.OriginalTurn = &originalTurn{sink: sink, access: noop, canList: false}
		})
		require.ErrorIs(t, ValidateSessionArtifactsAccess(manual), shared.ErrDenied)
		require.Empty(t, SessionArtifactTools(manual))
	})

	t.Run("can_list_true_without_principal_file_delivery_hides_both_tools", func(t *testing.T) {
		ctx := testSessionArtifactSink(shared.WithPrincipal(t.Context(), shared.Principal{AllowFileDelivery: true}), t)
		ctx = WithSessionArtifactsTurn(ctx, noop, true)
		require.NoError(t, ValidateSessionArtifactsAccess(ctx))
		require.Len(t, SessionArtifactTools(ctx), 2)

		// If principal capability is dropped after turn attachment, tools stay hidden.
		downgraded := shared.WithPrincipal(ctx, shared.Principal{AllowFileDelivery: false})
		require.ErrorIs(t, ValidateSessionArtifactsAccess(downgraded), shared.ErrDenied)
		require.Empty(t, SessionArtifactTools(downgraded))
	})

	t.Run("can_list_true_exposes_list_and_deliver", func(t *testing.T) {
		calls := 0
		ctx := testSessionArtifactSink(shared.WithPrincipal(t.Context(), shared.Principal{AllowFileDelivery: true}), t)
		ctx = WithSessionArtifactsTurn(ctx, func(_ context.Context, selection string) (shared.SessionArtifactResult, error) {
			calls++
			if selection == "" {
				return shared.SessionArtifactResult{Selection: "sel-1", Files: []shared.SessionArtifact{{Number: 1, Name: "a.txt", State: "saved"}}}, nil
			}
			require.Equal(t, "sel-1", selection)
			return shared.SessionArtifactResult{Accepted: true, Message: "sent"}, nil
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
		ctx := shared.WithPrincipal(t.Context(), shared.Principal{AllowOriginalDelivery: true, AllowFileDelivery: false})
		ctx = types.WithIMOriginals(ctx, "policy")
		ctx = types.WithKnowledgeOriginals(ctx, testSessionOriginalReader{})
		ctx = testSessionArtifactSink(ctx, t)
		ctx = WithSessionArtifacts(ctx, func(_ context.Context, selection string) (shared.SessionArtifactResult, error) {
			calls++
			require.Equal(t, "original://doc-1", selection)
			return shared.SessionArtifactResult{Accepted: true, Message: "delivered"}, nil
		})
		require.NoError(t, ValidateSessionArtifactsAccess(ctx))
		tools := SessionArtifactTools(ctx)
		require.Len(t, tools, 1)
		require.Equal(t, "deliver_artifact", tools[0].Name())

		// Empty selection (list) is still denied on original-only turns.
		_, err := accessSessionArtifacts(ctx, "")
		require.ErrorIs(t, err, shared.ErrDenied)
		require.Zero(t, calls)

		out, err := tools[0].Execute(ctx, json.RawMessage(`{"selection":"original://doc-1"}`))
		require.NoError(t, err)
		require.True(t, out.Success)
		require.Equal(t, 1, calls)
	})

	t.Run("allow_file_delivery_with_can_list_false_and_knowledge_exposes_only_deliver_artifact", func(t *testing.T) {
		ctx := shared.WithPrincipal(t.Context(), shared.Principal{AllowOriginalDelivery: true, AllowFileDelivery: true})
		ctx = types.WithIMOriginals(ctx, "policy")
		ctx = types.WithKnowledgeOriginals(ctx, testSessionOriginalReader{})
		ctx = testSessionArtifactSink(ctx, t)
		ctx = WithSessionArtifactsTurn(ctx, noop, false)
		require.NoError(t, ValidateSessionArtifactsAccess(ctx))
		tools := SessionArtifactTools(ctx)
		require.Len(t, tools, 1)
		require.Equal(t, "deliver_artifact", tools[0].Name())

		// Non-original selection is denied when canList is false.
		_, err := accessSessionArtifacts(ctx, "sel-1")
		require.ErrorIs(t, err, shared.ErrDenied)
	})

	t.Run("cancelled_context_fails_closed", func(t *testing.T) {
		base, cancel := context.WithCancel(t.Context())
		ctx := testSessionArtifactSink(shared.WithPrincipal(base, shared.Principal{AllowFileDelivery: true}), t)
		ctx = WithSessionArtifactsTurn(ctx, noop, true)
		cancel()
		require.ErrorIs(t, ValidateSessionArtifactsAccess(ctx), shared.ErrDenied)
		require.Empty(t, SessionArtifactTools(ctx))
	})
}

func TestTurnCarrierCopyOnWriteIsolation(t *testing.T) {
	noop := func(context.Context, string) (shared.SessionArtifactResult, error) {
		return shared.SessionArtifactResult{}, nil
	}
	basePrincipal := shared.Principal{
		TenantID:          1,
		ChannelID:         "ch-1",
		UserID:            "user-1",
		AllowFileDelivery: true,
		Console:           true,
	}
	parent := shared.WithPrincipal(t.Context(), basePrincipal)
	parent = shared.WithRetrievalTrace(parent)
	parent = testSessionArtifactSink(parent, t)
	parent = WithSessionArtifactsTurn(parent, noop, true)
	parent = shared.WithReportAuthority(parent, basePrincipal)

	childPrincipal := basePrincipal
	childPrincipal.UserID = "user-2"
	child := shared.WithPrincipal(parent, childPrincipal)
	child = shared.WithRetrievalTrace(child)
	child = shared.WithReportAuthority(child, childPrincipal)
	child = testSessionArtifactSink(child, t)

	gotParent, ok := shared.PrincipalFromContext(parent)
	require.True(t, ok)
	require.Equal(t, "user-1", gotParent.UserID)

	gotChild, ok := shared.PrincipalFromContext(child)
	require.True(t, ok)
	require.Equal(t, "user-2", gotChild.UserID)

	// Parent trace remains independent from child trace.
	parentTrace, ok := shared.RetrievalTraceFromContext(parent)
	require.True(t, ok)
	childTrace, ok := shared.RetrievalTraceFromContext(child)
	require.True(t, ok)
	require.NotSame(t, parentTrace, childTrace)

	// Parent report authority and session artifacts remain valid even after child overrides.
	require.NoError(t, shared.ValidateReportAuthority(parent))
	require.NoError(t, ValidateSessionArtifactsAccess(parent))
	// Child replaced the sink without re-attaching originalTurn, so it fails closed.
	require.ErrorIs(t, ValidateSessionArtifactsAccess(child), shared.ErrDenied)
}
