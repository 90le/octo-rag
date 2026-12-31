package octo

import (
	"context"
	"testing"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
)

func TestEffectiveMaxGeneratedFileBytes(t *testing.T) {
	require.Equal(t, int64(maxGeneratedFileBytes), effectiveMaxGeneratedFileBytes(context.Background()))

	ctx50 := types.WithIMAttachmentLimit(context.Background(), 50<<20)
	require.Equal(t, int64(50)<<20, effectiveMaxGeneratedFileBytes(ctx50))

	ctx5 := types.WithIMAttachmentLimit(context.Background(), 5<<20)
	require.Equal(t, int64(5)<<20, effectiveMaxGeneratedFileBytes(ctx5))
}

func TestZipGeneratedFileWithLimit(t *testing.T) {
	data := []byte("hello octo configurable attachment limit")
	name, zipped, err := zipGeneratedFileWithLimit("report.txt", data, 1<<20)
	require.NoError(t, err)
	require.Equal(t, "report.txt.zip", name)
	require.NotEmpty(t, zipped)

	// Tight limit smaller than the ZIP output is rejected.
	_, _, err = zipGeneratedFileWithLimit("report.txt", data, 10)
	require.Error(t, err)
}
