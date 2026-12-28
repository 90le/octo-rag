package file

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestStorageClientsRejectUnsafeEndpointAtConstruction(t *testing.T) {
	const endpoint = "http://169.254.169.254/latest/meta-data"
	for _, forcePathStyle := range []bool{true, false} {
		_, err := newS3Client(endpoint, "ak", "sk", "bucket", "region", "", forcePathStyle)
		require.Error(t, err)
	}
}

func TestLocalBackendDoesNotRequireRemoteEndpoint(t *testing.T) {
	svc, provider, err := NewFileServiceFromStorageConfig("local", nil, t.TempDir())
	require.NoError(t, err)
	require.Equal(t, "local", provider)
	require.NoError(t, svc.CheckConnectivity(t.Context()))
}
