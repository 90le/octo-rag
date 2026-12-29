package container

import (
	"os"
	"testing"

	"github.com/stretchr/testify/require"
	"gorm.io/gorm"

	"github.com/Tencent/WeKnora/internal/application/repository/retriever/pggraph"
	"github.com/Tencent/WeKnora/internal/types"
)

func TestGraphEngineSelection(t *testing.T) {
	for _, tc := range []struct {
		engine, enabled, uri string
		want                 graphEngine
	}{
		{"", "", "", graphPostgres},
		{"", "false", "legacy", graphDisabled},
		{"", "true", "", graphPostgres},
		{"", "true", "legacy", graphPostgres},
		{"postgres", "true", "legacy", graphPostgres},
		{"postgres", "false", "legacy", graphPostgres},
		{"disabled", "true", "legacy", graphDisabled},
	} {
		t.Run(tc.engine+"-"+tc.enabled+"-"+tc.uri, func(t *testing.T) {
			t.Setenv("GRAPH_ENGINE", tc.engine)
			t.Setenv("NEO4J_ENABLE", tc.enabled)
			t.Setenv("NEO4J_URI", tc.uri)
			got, err := configureGraphEngine()
			require.NoError(t, err)
			require.Equal(t, tc.want, got)
			require.Equal(t, string(tc.want), os.Getenv("GRAPH_ENGINE"))
			require.Equal(t, got != graphDisabled, types.IsGraphEnabled())
			w, r := graphRepositories(got, &gorm.DB{})
			if got == graphDisabled {
				require.NoError(t, w.AddGraph(t.Context(), types.NameSpace{}, nil))
				nodes, err := w.SearchNode(t.Context(), types.NameSpace{}, nil)
				require.NoError(t, err)
				require.Nil(t, nodes)
				browse, err := r.BrowseGraph(t.Context(), types.NameSpace{}, types.GraphSearchRequest{})
				require.NoError(t, err)
				require.Nil(t, browse)
				require.NoError(t, w.DelGraph(t.Context(), nil))
				result, err := r.SearchGraph(t.Context(), types.NameSpace{}, "a")
				require.NoError(t, err)
				require.Nil(t, result)
			}
			if got == graphPostgres {
				require.IsType(t, &pggraph.Repository{}, w)
				require.Same(t, w, r)
			}
		})
	}
	t.Setenv("GRAPH_ENGINE", "typo")
	_, err := resolveGraphEngine()
	require.Error(t, err)
	t.Setenv("GRAPH_ENGINE", " Neo4j ")
	_, err = resolveGraphEngine()
	require.ErrorContains(t, err, "decommissioned")
	require.ErrorContains(t, err, "postgres or disabled")
}

func TestSQLGraphEngineUsesApplicationDialect(t *testing.T) {
	for _, driver := range []string{"sqlite", "postgres"} {
		t.Run(driver, func(t *testing.T) {
			t.Setenv("DB_DRIVER", driver)
			t.Setenv("GRAPH_ENGINE", "")
			t.Setenv("NEO4J_ENABLE", "")
			engine, err := configureGraphEngine()
			require.NoError(t, err)
			require.Equal(t, graphPostgres, engine)
			require.Equal(t, "postgres", os.Getenv("GRAPH_ENGINE"))
			require.Equal(t, driver, os.Getenv("DB_DRIVER"))
			write, read := graphRepositories(engine, &gorm.DB{})
			require.IsType(t, &pggraph.Repository{}, write)
			require.Same(t, write, read)
		})
	}
}
