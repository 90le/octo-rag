package service

import (
	"context"
	"testing"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
)

func TestVectorStoreMilvusProbeRejectedEvenWhenWhitelisted(t *testing.T) {
	withSSRFWhitelist(t, "vectors.example")
	svc := &vectorStoreService{}
	config := types.ConnectionConfig{Addr: "vectors.example", Password: "sensitive"}
	for _, probe := range []func(context.Context, types.RetrieverEngineType, types.ConnectionConfig) (string, error){svc.TestConnection, svc.TestRawConnection} {
		version, err := probe(t.Context(), types.MilvusRetrieverEngineType, config)
		require.Empty(t, version)
		require.ErrorContains(t, err, "not supported")
		require.NotContains(t, err.Error(), config.Password)
	}
}
