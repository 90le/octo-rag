package container

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/Tencent/WeKnora/internal/datasource"
	"github.com/Tencent/WeKnora/internal/datasource/connector/localfolder"
	"github.com/Tencent/WeKnora/internal/types"
)

func TestConnectorRegistryExcludesRetiredSources(t *testing.T) {
	registry, err := initConnectorRegistry()
	require.NoError(t, err)
	require.Empty(t, registry.List())
	registry, err = registerOctoConnectors(registry, &localfolder.Registry{})
	require.NoError(t, err)
	var available []string
	for _, meta := range registry.AvailableConnectors() {
		available = append(available, meta.Type)
	}
	require.ElementsMatch(t, []string{types.ConnectorTypeGitHub, localfolder.Type}, available)
	require.ElementsMatch(t, available, registry.List())
	for _, id := range []string{
		"dingtalk", "seafile", "nextcloud", "feishu", "feishu_drive", "lark", "lark_drive",
		"confluence", "ima", "yuque", "rss", "notion", "gitlab",
	} {
		t.Run(id, func(t *testing.T) {
			_, err := registry.Get(id)
			require.ErrorIs(t, err, datasource.ErrConnectorNotFound)
		})
	}
}
