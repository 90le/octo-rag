package repository

import (
	"testing"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
)

func TestListIssuesByIDsUsesBothKnowledgeBaseAndIssueScope(t *testing.T) {
	db := setupWikiPagesTestDB(t)
	repo := &wikiPageRepository{db: db}
	for _, item := range []types.WikiPageIssue{
		{ID: "a", TenantID: 7, KnowledgeBaseID: "kb", Slug: "page", IssueType: "conflict", Status: "pending", Description: "not for the prompt"},
		{ID: "b", TenantID: 7, KnowledgeBaseID: "kb", Slug: "ignored"},
		{ID: "c", TenantID: 8, KnowledgeBaseID: "another", Slug: "private"},
	} {
		require.NoError(t, db.Create(&item).Error)
	}
	rows, err := repo.ListIssuesByIDs(t.Context(), "kb", []string{"a", "c"})
	require.NoError(t, err)
	require.Len(t, rows, 1)
	require.Equal(t, "a", rows[0].ID)
	require.Equal(t, "conflict", rows[0].IssueType)
	require.Empty(t, rows[0].Description)
	rows, err = repo.ListIssuesByIDs(t.Context(), "kb", nil)
	require.NoError(t, err)
	require.Empty(t, rows)
}
