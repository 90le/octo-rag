package handler

import (
	"testing"

	"github.com/stretchr/testify/require"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

func TestSystemGraphDatabaseEngine(t *testing.T) {
	for _, tc := range []struct {
		name, engine, legacy, db string
		want                     string
	}{
		{"default", "", "", "", "PostgreSQL"},
		{"sqlite", "", "", "sqlite", "SQLite"},
		{"explicit SQL", "postgres", "true", "postgres", "PostgreSQL"},
		{"lite", "postgres", "", "sqlite", "SQLite"},
		{"legacy", "", "false", "", "Not Enabled"},
		{"explicit overrides legacy", "postgres", "false", "", "PostgreSQL"},
		{"unavailable", "neo4j", "true", "", "Not Enabled"},
		{"disabled", "disabled", "true", "", "Not Enabled"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("GRAPH_ENGINE", tc.engine)
			t.Setenv("NEO4J_ENABLE", tc.legacy)
			t.Setenv("DB_DRIVER", tc.db)
			h := &SystemHandler{}
			require.Equal(t, tc.want, h.getGraphDatabaseEngine())
		})
	}
	t.Setenv("GRAPH_ENGINE", "postgres")
	t.Setenv("DB_DRIVER", "postgres")
	h := &SystemHandler{runtimeDB: &gorm.DB{Config: &gorm.Config{Dialector: sqlite.Open(":memory:")}}}
	require.Equal(t, "SQLite", h.getGraphDatabaseEngine())
}
