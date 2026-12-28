package container

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
	"go.uber.org/dig"
	"gorm.io/gorm"

	"github.com/Tencent/WeKnora/internal/datasource"
	"github.com/Tencent/WeKnora/internal/datasource/connector/localfolder"
	"github.com/Tencent/WeKnora/internal/types"
)

func TestOctoConnectorsExtendBaseRegistry(t *testing.T) {
	base, err := initConnectorRegistry()
	require.NoError(t, err)
	require.Empty(t, base.List())

	registry, err := registerOctoConnectors(base, &localfolder.Registry{})
	require.NoError(t, err)
	require.Same(t, base, registry)
	require.ElementsMatch(t, []string{types.ConnectorTypeGitHub, localfolder.Type}, registry.List())

	github, err := registry.Get(types.ConnectorTypeGitHub)
	require.NoError(t, err)
	require.Implements(t, (*datasource.IncrementalSnapshotConnector)(nil), github)
	local, err := registry.Get(localfolder.Type)
	require.NoError(t, err)
	require.Implements(t, (*datasource.FullStreamingConnector)(nil), local)
	require.Implements(t, (*datasource.SnapshotConnector)(nil), local)
	folder, ok := local.(*localfolder.Connector)
	require.True(t, ok)
	// An absent workspace must be rejected by the injected grant registry
	// before any database or filesystem access.
	_, err = folder.Roots(context.Background(), 0)
	require.ErrorIs(t, err, localfolder.ErrRootInvalid)
}

func TestDataSourceExtensionsRequireValidGrants(t *testing.T) {
	t.Setenv("DATASOURCE_LOCAL_SPACES", "{")
	t.Setenv("DATASOURCE_LOCAL_ROOTS", "")
	c := dig.New()
	require.NoError(t, c.Provide(initConnectorRegistry))
	// Parsing the configuration fails before this placeholder database is used.
	require.NoError(t, c.Provide(func() *gorm.DB { return &gorm.DB{} }))
	registerDataSourceExtensions(c)
	err := c.Invoke(func(*datasource.ConnectorRegistry) {
		t.Fatal("invalid grants must prevent connector resolution")
	})
	require.ErrorContains(t, err, "DATASOURCE_LOCAL_SPACES is invalid")
}
