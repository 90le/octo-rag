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
		{"", "false", "legacy", graphPostgres},
		{"", "true", "", graphPostgres},
		{"", "true", "legacy", graphNeo4j},
		{"postgres", "true", "legacy", graphPostgres},
		{"neo4j", "false", "legacy", graphNeo4j},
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
			require.Equal(t, got != graphDisabled, os.Getenv("NEO4J_ENABLE") == "true")
			w, r := selectGraphRepositories(got, &gorm.DB{}, nil)
			if got == graphDisabled {
				require.Nil(t, w)
				require.Nil(t, r)
				w, r = graphRepositories(got, nil, nil)
				require.NoError(t, w.DelGraph(t.Context(), nil))
				result, err := r.SearchGraph(t.Context(), types.NameSpace{}, "a")
				require.NoError(t, err)
				require.Nil(t, result)
			}
			if got == graphPostgres {
				require.IsType(t, &pggraph.Repository{}, w)
				require.Same(t, w, r)
			}
			if got != graphNeo4j {
				d, err := initNeo4jClient(got)
				require.NoError(t, err)
				require.Nil(t, d)
			} else {
				require.NotNil(t, w)
				require.NotNil(t, r)
			}
		})
	}
	t.Setenv("GRAPH_ENGINE", "typo")
	_, err := resolveGraphEngine()
	require.Error(t, err)
	t.Setenv("NEO4J_URI", "")
	_, err = initNeo4jClient(graphNeo4j)
	require.Error(t, err)
}

func TestSQLGraphEngineUsesApplicationDialect(t *testing.T) {
	for _, driver := range []string{"sqlite", "postgres"} {
		t.Run(driver, func(t *testing.T) {
			t.Setenv("DB_DRIVER", driver)
			t.Setenv("GRAPH_ENGINE", "")
			t.Setenv("NEO4J_ENABLE", "false")
			engine, err := configureGraphEngine()
			require.NoError(t, err)
			require.Equal(t, graphPostgres, engine)
			require.Equal(t, "postgres", os.Getenv("GRAPH_ENGINE"))
			require.Equal(t, driver, os.Getenv("DB_DRIVER"))
			write, read := graphRepositories(engine, &gorm.DB{}, nil)
			require.IsType(t, &pggraph.Repository{}, write)
			require.Same(t, write, read)
		})
	}
}
