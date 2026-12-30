package datasource

import (
	"testing"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
)

func TestConnectorMetadataRegistryOnlyAdvertisesActiveTypes(t *testing.T) {
	require.Len(t, ConnectorMetadataRegistry, 2)
	for _, tc := range []struct {
		id           string
		priority     int
		auth         string
		capabilities []string
	}{
		{types.ConnectorTypeGitHub, 4, "token", []string{"incremental", "deletion_sync", "hierarchical", "snapshot"}},
		{"local_folder", 5, "none", []string{"incremental", "snapshot", "hierarchical"}},
	} {
		meta := ConnectorMetadataRegistry[tc.id]
		require.Equal(t, tc.id, meta.Type)
		require.Equal(t, tc.priority, meta.Priority)
		require.Equal(t, tc.auth, meta.AuthType)
		require.Equal(t, tc.capabilities, meta.Capabilities)
		require.NotContains(t, meta.Capabilities, "webhook")
	}
	for _, id := range []string{
		types.ConnectorTypeFeishu, types.ConnectorTypeLark, types.ConnectorTypeFeishuDrive,
		types.ConnectorTypeLarkDrive, types.ConnectorTypeNotion, types.ConnectorTypeConfluence,
		types.ConnectorTypeYuque, types.ConnectorTypeIMA, types.ConnectorTypeGoogleDrive,
		types.ConnectorTypeOneDrive, types.ConnectorTypeDingTalk, types.ConnectorTypeWebCrawler,
		types.ConnectorTypeSlack, types.ConnectorTypeIMAP, types.ConnectorTypeRSS,
		types.ConnectorTypeGitLab, types.ConnectorTypeSeafile, types.ConnectorTypeNextcloud,
	} {
		require.NotContains(t, ConnectorMetadataRegistry, id)
	}
}

type catalogConnector struct {
	Connector
	id string
}

func (c catalogConnector) Type() string { return c.id }

func TestConnectorCatalogFollowsRegistry(t *testing.T) {
	registry := NewConnectorRegistry()
	if got := registry.AvailableConnectors(); got == nil || len(got) != 0 {
		t.Fatalf("empty registry advertised %v", got)
	}
	for _, id := range []string{"local_folder", types.ConnectorTypeGitHub, types.ConnectorTypeFeishu, "unknown"} {
		if err := registry.Register(catalogConnector{id: id}); err != nil {
			t.Fatal(err)
		}
	}
	got := registry.AvailableConnectors()
	if len(got) != 2 || got[0].Type != types.ConnectorTypeGitHub || got[1].Type != "local_folder" {
		t.Fatalf("unexpected catalog %v", got)
	}
	got[0].Capabilities[0] = "changed"
	if registry.AvailableConnectors()[0].Capabilities[0] == "changed" {
		t.Fatal("caller mutated shared connector metadata")
	}
	if _, err := registry.Get("not-installed"); err != ErrConnectorNotFound {
		t.Fatalf("absent connector: %v", err)
	}
}
