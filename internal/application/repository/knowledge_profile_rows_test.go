package repository

import (
	"testing"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

func TestListKnowledgeProfileRowsLeavesTagsForAggregation(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	require.NoError(t, err)
	sqlDB, err := db.DB()
	require.NoError(t, err)
	sqlDB.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = sqlDB.Close() })
	require.NoError(t, db.AutoMigrate(&types.Knowledge{}))
	repo := NewKnowledgeRepository(db)
	doc := &types.Knowledge{
		TenantID: 1, KnowledgeBaseID: "kb", Type: "file", Title: "guide",
		ParseStatus: types.ParseStatusCompleted, EnableStatus: "enabled",
		Profile: &types.KnowledgeProfile{Gist: "How to search"},
	}
	require.NoError(t, repo.CreateKnowledge(t.Context(), doc))
	rows, err := repo.ListKnowledgeProfileRows(t.Context(), 1, "kb")
	require.NoError(t, err)
	require.Len(t, rows, 1)
	require.Equal(t, doc.ID, rows[0].ID)
	require.Equal(t, doc.Profile, rows[0].Profile)
	require.Nil(t, rows[0].Tags)

	// Scan can return rows even when parsing the destination schema fails.
	stmt := &gorm.Statement{DB: db}
	require.NoError(t, stmt.Parse(&types.KnowledgeProfileRow{}))
	require.Nil(t, stmt.Schema.LookUpField("tags"))
}
