package container

import (
	"testing"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
)

func TestRetiredVectorStoreCannotBeEnabledByWhitelist(t *testing.T) {
	for _, mode := range []string{"true", "false"} {
		t.Setenv("SSRF_DNS_WHITELIST_ONLY", mode)
		t.Setenv("SSRF_WHITELIST", "vectors.example")
		t.Setenv("RETRIEVE_DRIVER", "milvus")
		registry, err := initRetrieveEngineRegistry(nil, nil, nil)
		require.Nil(t, registry)
		require.ErrorContains(t, err, "milvus")
		require.Empty(t, types.BuildEnvVectorStores("milvus", nil))
	}
}
