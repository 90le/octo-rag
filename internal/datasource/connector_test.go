package datasource

import (
	"testing"

	"github.com/Tencent/WeKnora/internal/types"
)

func TestFeishuMetadataDoesNotAdvertiseWebhook(t *testing.T) {
	meta := ConnectorMetadataRegistry[types.ConnectorTypeFeishu]

	for _, capability := range meta.Capabilities {
		if capability == "webhook" {
			t.Fatalf("Feishu connector should not advertise webhook until webhook sync is implemented")
		}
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
	for _, id := range []string{types.ConnectorTypeLark, types.ConnectorTypeFeishu, "unknown"} {
		if err := registry.Register(catalogConnector{id: id}); err != nil {
			t.Fatal(err)
		}
	}
	got := registry.AvailableConnectors()
	if len(got) != 2 || got[0].Type != types.ConnectorTypeFeishu || got[1].Type != types.ConnectorTypeLark {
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
