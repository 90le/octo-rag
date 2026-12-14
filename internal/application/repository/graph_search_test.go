package repository

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

func TestGraphSearchLiveEvidenceSQL(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	require.NoError(t, err)
	sqlDB, err := db.DB()
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, sqlDB.Close()) })
	require.NoError(t, db.AutoMigrate(&types.Knowledge{}, &types.Chunk{}))
	for _, name := range []string{
		"live", "chunk-deleted", "doc-deleted", "chunk-disabled", "doc-disabled",
		"deleting", "wrong-tenant", "wrong-kb", "wrong-parent", "indexing", "long",
	} {
		doc := &types.Knowledge{
			ID: name, TenantID: 7, KnowledgeBaseID: "kb",
			EnableStatus: "enabled", ParseStatus: types.ParseStatusCompleted, Title: "标题",
		}
		chunk := &types.Chunk{
			ID: name, TenantID: 7, KnowledgeBaseID: "kb", KnowledgeID: name,
			Content: "内容", IsEnabled: true, IndexStatus: "ready",
		}
		switch name {
		case "chunk-deleted":
			chunk.DeletedAt = gorm.DeletedAt{Time: time.Now(), Valid: true}
		case "doc-deleted":
			doc.DeletedAt = gorm.DeletedAt{Time: time.Now(), Valid: true}
		case "chunk-disabled":
			// GORM's default:true would rewrite false at insert; disable below.
		case "doc-disabled":
			doc.EnableStatus = "disabled"
		case "deleting":
			doc.ParseStatus = types.ParseStatusDeleting
		case "wrong-tenant":
			chunk.TenantID, doc.TenantID = 8, 8
		case "wrong-kb":
			chunk.KnowledgeBaseID, doc.KnowledgeBaseID = "other", "other"
		case "wrong-parent":
			doc.KnowledgeBaseID = "other"
		case "indexing":
			chunk.IndexStatus = "processing"
		case "long":
			chunk.Content = strings.Repeat("中", 2100)
			doc.Title = strings.Repeat("题", 600)
		}
		require.NoError(t, db.Create(doc).Error)
		require.NoError(t, db.Create(chunk).Error)
	}
	require.NoError(t, db.Model(&types.Chunk{}).Where("id = ?", "chunk-disabled").
		UpdateColumn("is_enabled", false).Error)
	repo := NewGraphSearchEvidenceRepository(db)
	ids := []string{
		"live", "chunk-deleted", "doc-deleted", "chunk-disabled", "doc-disabled",
		"deleting", "wrong-tenant", "wrong-kb", "wrong-parent", "indexing", "missing", "long",
	}
	rows, err := repo.GetGraphSourceChunks(context.Background(), 7, "kb", ids)
	require.NoError(t, err)
	require.Len(t, rows, 2)
	require.Equal(t, "live", rows[0].ID)
	require.Equal(t, "内容", rows[0].Content)
	require.False(t, rows[0].ContentTruncated)
	require.Equal(t, "long", rows[1].ID)
	require.Equal(t, 2000, utf8.RuneCountInString(rows[1].Content))
	require.True(t, utf8.ValidString(rows[1].Content))
	require.True(t, rows[1].ContentTruncated)
	require.Equal(t, 512, utf8.RuneCountInString(rows[1].Title))
	require.True(t, rows[1].TitleTruncated)
	_, err = repo.GetGraphSourceChunks(context.Background(), 7, "kb", make([]string, 513))
	require.Error(t, err)
	_, err = repo.GetGraphSourceChunks(context.Background(), 0, "kb", []string{"live"})
	require.Error(t, err)
	require.NoError(t, db.Migrator().DropTable(&types.Chunk{}))
	rows, err = repo.GetGraphSourceChunks(context.Background(), 7, "kb", []string{"live"})
	require.Error(t, err)
	require.Nil(t, rows, "database failure is not an empty successful search")
}

func TestGraphSearchRequiresPublishedEvidence(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	require.NoError(t, err)
	sqlDB, err := db.DB()
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, sqlDB.Close()) })
	require.NoError(t, db.AutoMigrate(&types.Knowledge{}, &types.Chunk{}))
	var ids []string
	for _, doc := range []types.Knowledge{
		{ID: "draft", Type: types.KnowledgeTypeManual, Metadata: types.JSON(`{"status":"draft"}`)},
		{ID: "missing", Type: types.KnowledgeTypeManual},
		{ID: "published", Type: types.KnowledgeTypeManual, Metadata: types.JSON(`{"status":"publish"}`)},
		{ID: "github", Channel: types.ConnectorTypeGitHub, Metadata: types.JSON(`{"sync_target_external_id":"next"}`)},
		{ID: "folder", Channel: "local_folder", Metadata: types.JSON(`{"sync_target_external_id":"next"}`)},
		{ID: "synced", Channel: types.ConnectorTypeGitHub, Metadata: types.JSON(`{"path":"live.md"}`)},
	} {
		doc.TenantID, doc.KnowledgeBaseID = 7, "kb"
		doc.EnableStatus, doc.ParseStatus = "enabled", types.ParseStatusCompleted
		require.NoError(t, db.Create(&doc).Error)
		for _, prefix := range []string{"a-", "b-"} {
			id := prefix + doc.ID
			ids = append(ids, id)
			require.NoError(t, db.Create(&types.Chunk{
				ID: id, TenantID: 7, KnowledgeBaseID: "kb", KnowledgeID: doc.ID,
				Content: "text", IsEnabled: true, IndexStatus: "ready",
			}).Error)
		}
	}
	repo := NewGraphSearchEvidenceRepository(db)
	for _, read := range []func(context.Context, uint64, string, []string) ([]types.GraphSearchSourceChunk, error){
		repo.GetGraphSourceChunks, repo.GetGraphSourceMetadata,
	} {
		rows, err := read(context.Background(), 7, "kb", ids)
		require.NoError(t, err)
		var got []string
		for _, row := range rows {
			got = append(got, row.ID)
		}
		require.Equal(t, []string{"a-published", "a-synced", "b-published", "b-synced"}, got)
	}
}

func TestGraphAnswerLifecycleUsesLiveDocumentFingerprint(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	require.NoError(t, err)
	sqlDB, err := db.DB()
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, sqlDB.Close()) })
	require.NoError(t, db.AutoMigrate(&types.Knowledge{}, &types.Chunk{}))
	stamp := time.Now().UTC().Truncate(time.Second)
	doc := types.Knowledge{ID: "source", TenantID: 7, KnowledgeBaseID: "kb", EnableStatus: "enabled", FileHash: "hash", UpdatedAt: stamp}
	require.NoError(t, db.Create(&doc).Error)
	doc.OctoContentRevision = 4
	v := types.KnowledgeLifecycle{
		Revision: 1, State: "approved", Owner: "owner", Product: "sample", Version: "1", SourceRef: "manual",
		SubmittedBy: "author", ReviewedBy: "reviewer", ReviewedAt: stamp, ValidFrom: stamp, ValidUntil: stamp.Add(time.Hour), Fingerprint: types.KnowledgeFingerprint(&doc),
	}
	set := func() {
		raw, err := json.Marshal(v)
		require.NoError(t, err)
		require.NoError(t, db.Exec("UPDATE knowledges SET octo_content_revision = 4, octo_lifecycle = ? WHERE id = ?", string(raw), doc.ID).Error)
	}
	set()
	ids := []string{"a", "b"}
	for _, id := range ids {
		require.NoError(t, db.Create(&types.Chunk{ID: id, TenantID: 7, KnowledgeBaseID: "kb", KnowledgeID: doc.ID, Content: "secret", IsEnabled: true, IndexStatus: "ready"}).Error)
	}
	repo := NewGraphSearchEvidenceRepository(db)
	check := func(n int) {
		t.Helper()
		for _, read := range []func(context.Context, uint64, string, []string) ([]types.GraphSearchSourceChunk, error){repo.GetGraphSourceChunks, repo.GetGraphSourceMetadata} {
			rows, err := read(t.Context(), 7, "kb", ids)
			require.NoError(t, err)
			require.Len(t, rows, n)
		}
	}
	check(2)
	require.NoError(t, db.Exec("UPDATE knowledges SET octo_content_revision = 5 WHERE id = ?", doc.ID).Error)
	check(0)
	v.ValidUntil = stamp
	set()
	check(0)
}
