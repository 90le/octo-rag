package handler

import (
	"testing"

	"github.com/neo4j/neo4j-go-driver/v6/neo4j"
	"github.com/stretchr/testify/require"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

type graphTestDriver struct{ neo4j.Driver }

func TestSystemGraphDatabaseEngine(t *testing.T) {
	for _, tc := range []struct {
		name, engine, legacy, db string
		driver                   bool
		want                     string
	}{
		{"default", "", "", "", false, "PostgreSQL"},
		{"sqlite", "", "false", "sqlite", false, "SQLite"},
		{"explicit SQL", "postgres", "true", "postgres", true, "PostgreSQL"},
		{"lite", "postgres", "", "sqlite", false, "SQLite"},
		{"legacy", "", "true", "", true, "Neo4j"},
		{"explicit neo4j", "neo4j", "false", "", true, "Neo4j"},
		{"unavailable", "neo4j", "true", "", false, "Not Enabled"},
		{"disabled", "disabled", "true", "", true, "Not Enabled"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("GRAPH_ENGINE", tc.engine)
			t.Setenv("NEO4J_ENABLE", tc.legacy)
			t.Setenv("DB_DRIVER", tc.db)
			h := &SystemHandler{}
			if tc.driver {
				h.neo4jDriver = graphTestDriver{}
			}
			require.Equal(t, tc.want, h.getGraphDatabaseEngine())
		})
	}
	t.Setenv("GRAPH_ENGINE", "postgres")
	t.Setenv("DB_DRIVER", "postgres")
	h := &SystemHandler{runtimeDB: &gorm.DB{Config: &gorm.Config{Dialector: sqlite.Open(":memory:")}}}
	require.Equal(t, "SQLite", h.getGraphDatabaseEngine())
}
