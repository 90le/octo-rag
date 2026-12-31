package service

import (
	"testing"

	"github.com/Tencent/WeKnora/internal/sandbox"
	"github.com/stretchr/testify/require"
)

func TestDeriveIMProjectLimits(t *testing.T) {
	// Default 512 MiB tmpfs + default 1 GiB session / 100 MiB file -> 384 MiB / 100 MiB.
	got := DeriveIMProjectLimits(0, 1<<30, 100<<20)
	require.Equal(t, int64(sandbox.IMMaxProjectBytes), got.MaxProjectBytes)
	require.Equal(t, int64(sandbox.IMMaxProjectFileBytes), got.MaxFileBytes)

	// 1024 MiB tmpfs gives 768 MiB headroom; 200 MiB file policy applies cleanly.
	got = DeriveIMProjectLimits(1024<<20, 1<<30, 200<<20)
	require.Equal(t, int64(768)<<20, got.MaxProjectBytes)
	require.Equal(t, int64(200)<<20, got.MaxFileBytes)

	// Policy session quota tighter than tmpfs headroom wins, and caps single file.
	got = DeriveIMProjectLimits(1024<<20, 200<<20, 250<<20)
	require.Equal(t, int64(200)<<20, got.MaxProjectBytes)
	require.Equal(t, int64(200)<<20, got.MaxFileBytes)

	// Tight 256 MiB tmpfs gives 192 MiB headroom and caps file limit.
	got = DeriveIMProjectLimits(256<<20, 1<<30, 250<<20)
	require.Equal(t, int64(192)<<20, got.MaxProjectBytes)
	require.Equal(t, int64(192)<<20, got.MaxFileBytes)
}

func TestIMArtifactSnapshot_DynamicDeliveryBudget(t *testing.T) {
	snap := &IMArtifactSnapshot{
		maxFileBytes:  50 << 20,
		maxTotalBytes: 100 << 20,
	}
	files, bytes := snap.RemainingDeliveryBudget()
	require.Equal(t, maxIMArtifactFiles, files)
	require.Equal(t, int64(100)<<20, bytes)

	used := snap.WithDeliveryUsage(2, 60<<20)
	files, bytes = used.RemainingDeliveryBudget()
	require.Equal(t, maxIMArtifactFiles-2, files)
	require.Equal(t, int64(40)<<20, bytes)

	// Zero-value snapshot retains backward-compatible 20 MiB / 40 MiB defaults.
	legacy := &IMArtifactSnapshot{}
	require.Equal(t, int64(sandbox.IMMaxAttachmentBytes), legacy.effectiveMaxFileBytes())
	require.Equal(t, int64(IMArtifactBatchBytes), legacy.effectiveMaxTotalBytes())
}
