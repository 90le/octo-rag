package types

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestIMAttachmentLimitContext(t *testing.T) {
	require.Equal(t, DefaultIMAttachmentBytes, EffectiveIMAttachmentBytes(context.Background()))
	require.Equal(t, DefaultIMAttachmentBatchBytes, EffectiveIMAttachmentBatchBytes(context.Background()))

	// Custom 50 MiB -> batch scales to 100 MiB.
	ctx := WithIMAttachmentLimit(context.Background(), 50<<20)
	require.Equal(t, int64(50)<<20, EffectiveIMAttachmentBytes(ctx))
	require.Equal(t, int64(100)<<20, EffectiveIMAttachmentBatchBytes(ctx))

	// Custom 10 MiB -> batch keeps 40 MiB floor.
	ctxLow := WithIMAttachmentLimit(context.Background(), 10<<20)
	require.Equal(t, int64(10)<<20, EffectiveIMAttachmentBytes(ctxLow))
	require.Equal(t, DefaultIMAttachmentBatchBytes, EffectiveIMAttachmentBatchBytes(ctxLow))

	// Out-of-range values normalize to 20 MiB default.
	require.Equal(t, DefaultIMAttachmentBytes, EffectiveIMAttachmentBytes(WithIMAttachmentLimit(context.Background(), 0)))
	require.Equal(t, DefaultIMAttachmentBytes, EffectiveIMAttachmentBytes(WithIMAttachmentLimit(context.Background(), 101<<20)))
}

func TestIMProjectLimitsContext(t *testing.T) {
	_, ok := IMProjectLimitsFromContext(context.Background())
	require.False(t, ok)

	ctx := WithIMProjectLimits(context.Background(), IMProjectLimits{
		MaxProjectBytes: 768 << 20,
		MaxFileBytes:    200 << 20,
	})
	got, ok := IMProjectLimitsFromContext(ctx)
	require.True(t, ok)
	require.Equal(t, int64(768)<<20, got.MaxProjectBytes)
	require.Equal(t, int64(200)<<20, got.MaxFileBytes)
}
