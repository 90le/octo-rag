package octobusiness

import (
	"context"
	"encoding/json"
	"io"
	"testing"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
)

type testOriginalReader struct{}

func (testOriginalReader) CanShowCandidates() bool          { return true }
func (testOriginalReader) Revalidate(context.Context) error { return nil }
func (testOriginalReader) Read(context.Context, *types.Knowledge, int, io.Writer) (types.KnowledgeOriginalRef, error) {
	return types.KnowledgeOriginalRef{}, ErrDenied
}

func TestKnowledgeOriginalDeliveryTool(t *testing.T) {
	calls := 0
	principal := Principal{
		TenantID:              7,
		ChannelID:             "verified",
		UserID:                "employee",
		AllowFileDelivery:     true,
		AllowOriginalDelivery: true,
	}
	ctx := WithPrincipal(t.Context(), principal)
	ctx = types.WithIMOriginals(ctx, "policy")
	ctx = types.WithKnowledgeOriginals(ctx, testOriginalReader{})
	ctx = WithFileDeliverySink(ctx, func(context.Context, *ReportArtifact) error { return ErrDenied }, func(context.Context) error { return nil })
	ctx = WithSessionArtifactsTurn(ctx, func(_ context.Context, selection string) (SessionArtifactResult, error) {
		calls++
		require.Equal(t, "original://selected", selection)
		return SessionArtifactResult{Accepted: true, Message: "accepted"}, nil
	}, true)
	tools := SessionArtifactTools(ctx)
	require.Len(t, tools, 2)
	tool := tools[1]
	require.Equal(t, "deliver_artifact", tool.Name())
	for _, args := range []string{`{"selection":"original://selected","recipient":"peer"}`, `{"path":"local://forbidden"}`} {
		denied, err := tool.Execute(ctx, json.RawMessage(args))
		require.NoError(t, err)
		require.False(t, denied.Success)
	}
	require.Zero(t, calls)
	args := json.RawMessage(`{"selection":"original://selected"}`)
	denied, err := tool.Execute(t.Context(), args)
	require.NoError(t, err)
	require.False(t, denied.Success)
	result, err := tool.Execute(ctx, args)
	require.NoError(t, err)
	require.True(t, result.Success)
	require.Equal(t, 1, calls)
	ClearDeliveredTextFiles(ctx)
	denied, err = tool.Execute(ctx, args)
	require.NoError(t, err)
	require.False(t, denied.Success)
	require.Equal(t, 1, calls)
}

func TestOpenOriginalAuthorityDoesNotGrantGeneratedFiles(t *testing.T) {
	principal := Principal{TenantID: 7, ChannelID: "verified", UserID: "employee", AllowOriginalDelivery: true}
	principal.Validate = func(context.Context) (Principal, error) { return principal, nil }
	base := WithPrincipal(t.Context(), principal)
	base = WithFileDeliverySink(base, func(context.Context, *ReportArtifact) error { return ErrDenied }, func(context.Context) error { return nil })
	require.Empty(t, SessionArtifactTools(WithSessionArtifacts(base, func(context.Context, string) (SessionArtifactResult, error) {
		return SessionArtifactResult{}, ErrDenied
	})))

	ctx := types.WithIMOriginals(base, "policy")
	ctx = types.WithKnowledgeOriginals(ctx, testOriginalReader{})
	ctx = WithSessionArtifacts(ctx, func(context.Context, string) (SessionArtifactResult, error) {
		return SessionArtifactResult{}, ErrDenied
	})
	tools := SessionArtifactTools(ctx)
	require.Len(t, tools, 1)
	require.Equal(t, "deliver_artifact", tools[0].Name())
	for _, general := range []bool{false, true} {
		_, err := WithCurrentFileDeliveryAuthority(ctx, general)
		require.ErrorIs(t, err, ErrDenied)
	}
	bound, err := WithKnowledgeOriginalAuthority(ctx)
	require.NoError(t, err)
	principal.AllowOriginalDelivery = false
	require.ErrorIs(t, ValidateFileDeliveryAuthority(bound), ErrDenied)
}

func TestOriginalBatchProhibition(t *testing.T) {
	for _, text := range []string{"请把 batch 目录的所有原件按类别打包发到本群", "请把 batch 目录的所有原件按类别逐件发到本群，允许部分交付"} {
		if ExplicitlyProhibitsFileDelivery(text) {
			t.Errorf("category is not a negation: %q", text)
		}
	}
	for _, text := range []string{"别发到本群", "按类别打包但别发送", "请别按类别逐件发到群里", "原件按类别逐件整理，禁止外发", "不要发送任何附件"} {
		if !ExplicitlyProhibitsFileDelivery(text) {
			t.Errorf("explicit prohibition ignored: %q", text)
		}
	}
}
