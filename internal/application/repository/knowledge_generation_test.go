package repository

import (
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/Tencent/WeKnora/migrations"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"github.com/stretchr/testify/require"
)

func TestChunkGenerationInheritanceAndScopedDiscard(t *testing.T) {
	db := setupChunkTestDB(t)
	ctx := t.Context()
	repo := NewChunkRepository(db)
	store := repo.(interfaces.ChunkGenerationStore)
	old := makeChunk("kb", "doc", "text")
	old.ParseGeneration = 1
	staged := makeChunk("kb", "doc", "text")
	staged.IsEnabled = false
	staged.Status = int(types.ChunkStatusStored)
	staged.ParseGeneration = 2
	require.NoError(t, repo.CreateChunks(ctx, []*types.Chunk{old, staged}))
	visible, err := repo.ListChunksByKnowledgeID(ctx, 1, "doc")
	require.NoError(t, err)
	require.Len(t, visible, 1)
	require.Equal(t, old.ID, visible[0].ID)
	require.NoError(t, repo.DeleteChunk(ctx, 1, old.ID))
	require.NoError(t, db.AutoMigrate(&types.Knowledge{}))
	require.NoError(t, db.Create(&types.Knowledge{ID: "doc", TenantID: 1, ActiveParseGeneration: 2}).Error)
	parent := makeChunk("kb", "doc", types.ChunkTypeText)
	require.NoError(t, repo.CreateChunks(ctx, []*types.Chunk{parent}))
	require.EqualValues(t, 2, parent.ParseGeneration)
	assertRejected := func() {
		t.Helper()
		for _, kind := range []string{types.ChunkTypeImageOCR, types.ChunkTypeImageCaption, types.ChunkTypeImageVector} {
			late := makeChunk("kb", "doc", kind)
			late.ParentChunkID = old.ID
			require.ErrorIs(t, repo.CreateChunks(ctx, []*types.Chunk{late}), ErrKnowledgeGenerationConflict)
			var count int64
			require.NoError(t, db.Unscoped().Model(&types.Chunk{}).Where("id=?", late.ID).Count(&count).Error)
			require.Zero(t, count)
		}
	}
	assertRejected()
	require.NoError(t, db.Unscoped().Delete(old).Error)
	assertRejected()
	child := makeChunk("kb", "doc", types.ChunkTypeImageCaption)
	child.ParentChunkID = parent.ID
	faq := makeChunk("kb", "doc", types.ChunkTypeFAQ)
	sibling := makeChunk("kb", "doc", "text")
	sibling.ParseGeneration = 2
	sibling.IsEnabled = false
	sibling.Status = int(types.ChunkStatusStored)
	require.NoError(t, repo.CreateChunks(ctx, []*types.Chunk{child, faq, sibling}))

	require.EqualValues(t, 2, child.ParseGeneration)
	require.Zero(t, faq.ParseGeneration)
	for _, tc := range []struct {
		tenant uint64
		doc    string
		gen    int64
	}{{2, "doc", 2}, {1, "other", 2}, {1, "doc", 1}} {
		require.NoError(t, store.DeleteStagedChunks(ctx, tc.tenant, tc.doc, tc.gen, []string{staged.ID}))
		_, err = repo.GetChunkByID(ctx, 1, staged.ID)
		require.NoError(t, err)
	}
	require.NoError(t, store.DeleteStagedChunks(ctx, 1, "doc", 2, []string{staged.ID, parent.ID}))
	var ids []string
	require.NoError(t, db.Unscoped().Model(&types.Chunk{}).Pluck("id", &ids).Error)
	require.ElementsMatch(t, []string{parent.ID, child.ID, faq.ID, sibling.ID}, ids)
	visible, err = repo.ListChunksByKnowledgeIDAndTypes(ctx, 1, "doc", []types.ChunkType{types.ChunkTypeImageOCR, types.ChunkTypeImageCaption})
	require.NoError(t, err)
	require.Len(t, visible, 1)
	require.Equal(t, child.ID, visible[0].ID)
}

func TestPublishKnowledgeGenerationCASBatchesAndQuotaRollback(t *testing.T) {
	db := setupChunkTestDB(t)
	require.NoError(t, db.AutoMigrate(&types.Knowledge{}))
	require.NoError(t, db.Exec("CREATE TABLE tenants (id INTEGER PRIMARY KEY, storage_used INTEGER)").Error)
	ctx := t.Context()
	kr := NewKnowledgeRepository(db)
	pub := kr.(interfaces.KnowledgeGenerationPublisher)
	cr := NewChunkRepository(db)
	k := &types.Knowledge{TenantID: 1, ID: "doc", KnowledgeBaseID: "kb", FilePath: "source", StorageSize: 20, EnableStatus: "enabled", ParseStatus: types.ParseStatusProcessing}
	require.NoError(t, kr.CreateKnowledge(ctx, k))
	p := interfaces.KnowledgeGenerationPublishParams{TenantID: 1, KnowledgeBaseID: "kb", KnowledgeID: "doc", ExpectedFilePath: k.FilePath, NextGeneration: 1, NewStorageSize: 10, Indexed: true, UpdatedAt: time.Now().UTC().Truncate(time.Microsecond), ParseStatus: types.ParseStatusProcessing, EnableStatus: "enabled"}
	var rows []*types.Chunk
	for i := range 502 {
		old := makeChunk("kb", "doc", "text")
		old.ID = fmt.Sprint("old", i)
		c := makeChunk("kb", "doc", "text")
		c.IsEnabled = false
		c.Status = int(types.ChunkStatusStored)
		c.ParseGeneration = 1
		if i == 0 {
			c.ChunkType = types.ChunkTypeParentText
		} else {
			p.StagedTextChunkIDs = append(p.StagedTextChunkIDs, c.ID)
		}
		p.StagedChunkIDs = append(p.StagedChunkIDs, c.ID)
		rows = append(rows, old, c)
	}
	require.NoError(t, cr.CreateChunks(ctx, rows))
	for _, change := range []func(*interfaces.KnowledgeGenerationPublishParams){
		func(q *interfaces.KnowledgeGenerationPublishParams) { q.ExpectedFilePath = "stale" },
		func(q *interfaces.KnowledgeGenerationPublishParams) {
			q.StagedChunkIDs = append(q.StagedChunkIDs, "missing")
		},
		func(q *interfaces.KnowledgeGenerationPublishParams) { q.StagedTextChunkIDs = []string{"old1"} },
	} {
		q := p
		change(&q)
		_, err := pub.PublishKnowledgeGeneration(ctx, q)
		require.ErrorIs(t, err, ErrKnowledgeGenerationConflict)
	}
	_, err := pub.PublishKnowledgeGeneration(ctx, p)
	require.ErrorContains(t, err, "tenant missing")
	live, err := cr.ListChunksByKnowledgeID(ctx, 1, k.ID)
	require.NoError(t, err)
	require.Len(t, live, 502)
	require.NoError(t, db.Exec("INSERT INTO tenants VALUES(1,5)").Error)
	res, err := pub.PublishKnowledgeGeneration(ctx, p)
	require.NoError(t, err)
	require.False(t, res.EmbeddingsSwitchedInTx)
	require.EqualValues(t, -10, res.StorageDelta)
	require.Len(t, res.RetiredChunkIDs, 502)
	require.True(t, p.UpdatedAt.Equal(res.UpdatedAt))
	var used int64
	require.NoError(t, db.Raw("SELECT storage_used FROM tenants").Scan(&used).Error)
	require.Zero(t, used)
	parent, err := cr.GetChunkByID(ctx, 1, p.StagedChunkIDs[0])
	require.NoError(t, err)
	require.True(t, parent.IsEnabled)
	require.Equal(t, int(types.ChunkStatusDefault), parent.Status)
	live, err = cr.ListChunksByKnowledgeID(ctx, 1, k.ID)
	require.NoError(t, err)
	require.Len(t, live, 501)
	for _, c := range live {
		require.True(t, c.IsEnabled)
		require.Equal(t, int(types.ChunkStatusIndexed), c.Status)
	}
	_, err = pub.PublishKnowledgeGeneration(ctx, p)
	require.ErrorIs(t, err, ErrKnowledgeGenerationConflict)
	require.ErrorIs(t, kr.(*knowledgeRepository).RecordGenerationFailure(ctx, k, "late", 0), ErrKnowledgeGenerationConflict)
	current, err := kr.GetKnowledgeByID(ctx, 1, k.ID)
	require.NoError(t, err)
	current.ActiveParseGeneration = 0
	require.NoError(t, kr.UpdateKnowledge(ctx, current))
	current, err = kr.GetKnowledgeByID(ctx, 1, k.ID)
	require.NoError(t, err)
	require.EqualValues(t, 1, current.ActiveParseGeneration)
}

// Keep this test independent of pgvector and ParadeDB. The publisher touches
// only the relational columns of embeddings. All fixtures are session-local.
func TestPublishKnowledgeGenerationPostgres(t *testing.T) {
	dsn := os.Getenv("WEKNORA_RETRIEVER_TEST_POSTGRES_DSN")
	if dsn == "" {
		t.Skip("disposable PostgreSQL DSN not configured")
	}
	db, err := gorm.Open(postgres.Open(dsn), &gorm.Config{})
	require.NoError(t, err)
	pool, err := db.DB()
	require.NoError(t, err)
	pool.SetMaxOpenConns(1)
	t.Cleanup(func() { require.NoError(t, pool.Close()) })
	require.NoError(t, db.Exec(`CREATE TEMP TABLE knowledges (id text PRIMARY KEY,tenant_id bigint,knowledge_base_id text,storage_size bigint,type text,metadata jsonb,
 parse_status text,summary_status text,enable_status text,processed_at timestamptz,updated_at timestamptz,deleted_at timestamptz);
 CREATE TEMP TABLE chunks(id text PRIMARY KEY,tenant_id bigint,knowledge_id text,status integer,is_enabled bool,updated_at timestamptz,deleted_at timestamptz);
 CREATE TEMP TABLE tenants(id bigint PRIMARY KEY, storage_used bigint);
 CREATE TEMP TABLE embeddings(chunk_id text PRIMARY KEY,knowledge_id text,is_enabled bool);
 INSERT INTO knowledges(id,tenant_id,knowledge_base_id,storage_size,parse_status) VALUES('doc',1,'kb',10,'processing');
 INSERT INTO chunks(id,tenant_id,knowledge_id,is_enabled) VALUES('old',1,'doc',true);
 INSERT INTO tenants VALUES(1,13);
 INSERT INTO embeddings VALUES('old','doc',NULL),('new','doc',false);`).Error)
	// Restrict unqualified migration DDL to the disposable schema.
	require.NoError(t, db.Exec("SET search_path TO pg_temp").Error)
	apply := func(direction string) {
		sql, err := migrations.VersionedFS.ReadFile("versioned/000195_knowledge_parse_generation." + direction + ".sql")
		require.NoError(t, err)
		require.NoError(t, db.Exec(string(sql)).Error)
	}
	apply("up")
	apply("up")
	var defaults bool
	require.NoError(t, db.Raw(`SELECT active_parse_generation=0 AND parse_generation=0 AND to_regclass('idx_chunks_tenant_knowledge_parse_generation') IS NOT NULL FROM knowledges,chunks`).Scan(&defaults).Error)
	require.True(t, defaults)
	require.NoError(t, db.Exec("INSERT INTO chunks(id,tenant_id,knowledge_id,is_enabled,parse_generation) VALUES('new',1,'doc',false,1)").Error)
	pub := NewKnowledgeRepository(db).(interfaces.KnowledgeGenerationPublisher)
	params := interfaces.KnowledgeGenerationPublishParams{TenantID: 1, KnowledgeBaseID: "kb", KnowledgeID: "doc", NextGeneration: 1, StagedChunkIDs: []string{"new"}, StagedTextChunkIDs: []string{"new"}, Indexed: true, NewStorageSize: 17, ParseStatus: "processing", EnableStatus: "enabled"}
	// Exercise the PG catalog probe with and without the optional spans table.
	params.ExpectedAttempt = 1
	result, err := pub.PublishKnowledgeGeneration(t.Context(), params)
	require.NoError(t, err)
	require.True(t, result.EmbeddingsSwitchedInTx)
	require.EqualValues(t, 1, result.EmbeddingsEnabledCount)
	require.Equal(t, []string{"old"}, result.RetiredChunkIDs)
	require.EqualValues(t, 7, result.StorageDelta)
	_, err = pub.PublishKnowledgeGeneration(t.Context(), params)
	require.ErrorIs(t, err, ErrKnowledgeGenerationConflict)
	require.NoError(t, db.Exec("CREATE TEMP TABLE knowledge_processing_spans(knowledge_id text, attempt integer); INSERT INTO knowledge_processing_spans VALUES ('doc',2)").Error)
	params.ExpectedActiveGeneration, params.NextGeneration = 1, 2
	params.StagedChunkIDs, params.StagedTextChunkIDs = nil, nil
	_, err = pub.PublishKnowledgeGeneration(t.Context(), params)
	require.ErrorIs(t, err, ErrKnowledgeGenerationConflict)
	var switched bool
	require.NoError(t, db.Raw(`SELECT active_parse_generation=1 AND storage_used=20
 AND (SELECT is_enabled FROM embeddings WHERE chunk_id='new') AND (SELECT NOT is_enabled FROM embeddings WHERE chunk_id='old')
 AND (SELECT deleted_at IS NOT NULL FROM chunks WHERE id='old') FROM knowledges,tenants`).Scan(&switched).Error)
	require.True(t, switched)
	apply("down")
	var preserved bool
	require.NoError(t, db.Raw(`SELECT count(*)=2 AND to_regclass('idx_chunks_tenant_knowledge_parse_generation') IS NULL FROM chunks`).Scan(&preserved).Error)
	require.True(t, preserved)
}

func TestChunkGenerationStoredTablePair(t *testing.T) {
	db := setupChunkTestDB(t)
	require.NoError(t, db.AutoMigrate(&types.Knowledge{}))
	require.NoError(t, db.Create(&types.Knowledge{ID: "doc", TenantID: 1, ActiveParseGeneration: 2}).Error)
	repo := NewChunkRepository(db)
	ctx := t.Context()

	// Pre-upgrade gen-0 table summary chunks must NOT attach to gen-2.
	staleSummary := makeChunk("kb", "doc", types.ChunkTypeTableSummary)
	staleSummary.ParseGeneration = 0
	require.ErrorIs(t, repo.CreateChunks(ctx, []*types.Chunk{staleSummary}), ErrKnowledgeGenerationConflict)

	summary := makeChunk("kb", "doc", types.ChunkTypeTableSummary)
	column := makeChunk("kb", "doc", types.ChunkTypeTableColumn)
	summary.ParseGeneration = 2
	summary.Status = int(types.ChunkStatusStored)
	column.Status = summary.Status
	column.ParentChunkID = summary.ID
	require.NoError(t, repo.CreateChunks(ctx, []*types.Chunk{column, summary}))
	require.EqualValues(t, 2, summary.ParseGeneration)
	require.EqualValues(t, 2, column.ParseGeneration)
	require.NoError(t, db.Model(&types.Chunk{}).Where("knowledge_id=?", "doc").Update("status", types.ChunkStatusIndexed).Error)
	kinds := []types.ChunkType{summary.ChunkType, column.ChunkType}
	visible, err := repo.ListChunksByKnowledgeIDAndTypes(ctx, 1, "doc", kinds)
	require.NoError(t, err)
	require.Len(t, visible, 2)
	page, total, err := repo.ListPagedChunksByKnowledgeID(ctx, 1, "doc", &types.Pagination{Page: 1, PageSize: 10}, kinds, nil, "", "", "", "file", nil)
	require.NoError(t, err)
	require.EqualValues(t, 2, total)
	require.Len(t, page, 2)
}

func TestGenerationRejectsLiveParentOutsideActiveGeneration(t *testing.T) {
	db := setupChunkTestDB(t)
	require.NoError(t, db.AutoMigrate(&types.Knowledge{}))
	require.NoError(t, db.Create(&types.Knowledge{ID: "doc", TenantID: 1, ActiveParseGeneration: 2}).Error)
	repo := NewChunkRepository(db)
	parent := makeChunk("kb", "doc", types.ChunkTypeText)
	parent.ParseGeneration = 1
	require.NoError(t, db.Create(parent).Error)
	for _, gen := range []int64{0, 1} {
		child := makeChunk("kb", "doc", types.ChunkTypeImageCaption)
		child.ParseGeneration = gen
		child.ParentChunkID = parent.ID
		require.ErrorIs(t, repo.CreateChunks(t.Context(), []*types.Chunk{child}), ErrKnowledgeGenerationConflict)
	}
}

func TestKnowledgeGenerationOwnershipAfterNewAttemptOpens(t *testing.T) {
	db := setupChunkTestDB(t)
	require.NoError(t, db.AutoMigrate(&types.Knowledge{}))
	require.NoError(t, db.Exec(spansTestDDL).Error)
	ctx := t.Context()
	kr := NewKnowledgeRepository(db).(*knowledgeRepository)
	cr := NewChunkRepository(db)
	k := &types.Knowledge{ID: "doc", TenantID: 1, KnowledgeBaseID: "kb", ActiveParseGeneration: 1, ParseStatus: types.ParseStatusProcessing, EnableStatus: "enabled", StorageSize: 10}
	require.NoError(t, kr.CreateKnowledge(ctx, k))
	live := makeChunk("kb", "doc", "text")
	require.NoError(t, cr.CreateChunks(ctx, []*types.Chunk{live}))
	stage := func(attempt int) interfaces.KnowledgeGenerationPublishParams {
		require.NoError(t, db.Exec("INSERT INTO knowledge_processing_spans(knowledge_id,attempt,span_id,name,kind,status) VALUES('doc',?,'root','parse','root','running')", attempt).Error)
		c := makeChunk("kb", "doc", "text")
		c.ParseGeneration = 2
		c.IsEnabled = false
		c.Status = int(types.ChunkStatusStored)
		require.NoError(t, cr.CreateChunks(ctx, []*types.Chunk{c}))
		return interfaces.KnowledgeGenerationPublishParams{TenantID: 1, KnowledgeID: "doc", KnowledgeBaseID: "kb", ExpectedActiveGeneration: 1, ExpectedAttempt: attempt, NextGeneration: 2, StagedChunkIDs: []string{c.ID}, NewStorageSize: 10, EnableStatus: "enabled", ParseStatus: types.ParseStatusProcessing}
	}
	first, second := stage(1), stage(2)
	_, err := kr.PublishKnowledgeGeneration(ctx, first)
	require.ErrorIs(t, err, ErrKnowledgeGenerationConflict)
	require.ErrorIs(t, kr.RecordGenerationFailure(ctx, k, "stale", 1), ErrKnowledgeGenerationConflict)
	require.ErrorIs(t, kr.BeginGenerationAttempt(ctx, k, 1, nil), ErrKnowledgeGenerationConflict)
	before, err := kr.GetKnowledgeByID(ctx, 1, k.ID)
	require.NoError(t, err)
	require.Equal(t, k.ParseStatus, before.ParseStatus)
	require.Empty(t, before.ErrorMessage)
	require.EqualValues(t, 1, before.ActiveParseGeneration)
	all, err := cr.ListAllChunksByKnowledgeID(ctx, 1, "doc")
	require.NoError(t, err)
	require.Len(t, all, 3)
	for _, c := range all {
		require.Equal(t, c.ID == live.ID, c.IsEnabled)
	}
	_, err = kr.PublishKnowledgeGeneration(ctx, second)
	require.NoError(t, err)
	rows, err := cr.ListChunksByKnowledgeID(ctx, 1, "doc")
	require.NoError(t, err)
	require.Len(t, rows, 1)
	require.Equal(t, second.StagedChunkIDs[0], rows[0].ID)

	// Parentless stale image chunks and explicit stale summary chunks must be
	// rejected at generation 2, while matching generation 2 writes succeed.
	staleParentlessImg := makeChunk("kb", "doc", types.ChunkTypeImageOCR)
	staleParentlessImg.ParseGeneration = 1
	require.ErrorIs(t, cr.CreateChunks(ctx, []*types.Chunk{staleParentlessImg}), ErrKnowledgeGenerationConflict)

	staleSummary := makeChunk("kb", "doc", types.ChunkTypeSummary)
	staleSummary.ParseGeneration = 1
	require.ErrorIs(t, cr.CreateChunks(ctx, []*types.Chunk{staleSummary}), ErrKnowledgeGenerationConflict)

	liveParentlessImg := makeChunk("kb", "doc", types.ChunkTypeImageOCR)
	liveParentlessImg.ParseGeneration = 2
	require.NoError(t, cr.CreateChunks(ctx, []*types.Chunk{liveParentlessImg}))

	liveSummary := makeChunk("kb", "doc", types.ChunkTypeSummary)
	liveSummary.ParseGeneration = 2
	liveSummary.ParentChunkID = second.StagedChunkIDs[0]
	require.NoError(t, cr.CreateChunks(ctx, []*types.Chunk{liveSummary}))

	retiredIDs, err := cr.(interfaces.ChunkGenerationStore).ListRetiredChunkIDs(ctx, 1, "doc", 2)
	require.NoError(t, err)
	require.Contains(t, retiredIDs, live.ID)
	require.NotContains(t, retiredIDs, second.StagedChunkIDs[0])
}

func TestWriteUnpublishedChunksGuardsStaleStageAndPreservesApprovedRevision(t *testing.T) {
	db := setupChunkTestDB(t)
	require.NoError(t, db.AutoMigrate(&types.Knowledge{}))
	require.NoError(t, db.Exec(`
		CREATE TRIGGER chunks_rev_ins AFTER INSERT ON chunks BEGIN
			UPDATE knowledges SET octo_content_revision = octo_content_revision + 1
			WHERE id = NEW.knowledge_id AND tenant_id = NEW.tenant_id;
		END;
		CREATE TRIGGER chunks_rev_del AFTER DELETE ON chunks BEGIN
			UPDATE knowledges SET octo_content_revision = octo_content_revision + 1
			WHERE id = OLD.knowledge_id AND tenant_id = OLD.tenant_id;
		END;
	`).Error)
	ctx := t.Context()
	cr := NewChunkRepository(db)
	store := cr.(interfaces.ChunkGenerationStore)

	// Start at generation 1 with an approved lifecycle and content revision 5.
	// octo_lifecycle and octo_content_revision are read-only in GORM tags, so set via SQL.
	life := `{"state":"approved"}`
	require.NoError(t, db.Create(&types.Knowledge{
		ID: "doc", TenantID: 1, KnowledgeBaseID: "kb", ActiveParseGeneration: 1,
	}).Error)
	require.NoError(t, db.Exec("UPDATE knowledges SET octo_lifecycle = ?, octo_content_revision = 5 WHERE id = ?", life, "doc").Error)

	// A loser stages a disabled gen-2 chunk while doc is still at gen-1;
	// trigger increment is neutralized.
	loser := makeChunk("kb", "doc", types.ChunkTypeText)
	loser.IsEnabled = false
	loser.Status = int(types.ChunkStatusStored)
	loser.ParseGeneration = 2
	require.NoError(t, cr.CreateChunks(ctx, []*types.Chunk{loser}))

	var rev int64
	require.NoError(t, db.Table("knowledges").Select("octo_content_revision").Where("id = ?", "doc").Scan(&rev).Error)
	require.EqualValues(t, 5, rev)

	// Winner publishes gen-2 and document is re-approved at revision 7.
	require.NoError(t, db.Table("knowledges").Where("id = ?", "doc").Updates(map[string]any{
		"active_parse_generation": 2,
		"octo_content_revision":   7,
	}).Error)

	// Stale staged insert for gen-2 (no longer future) MUST fail before inserting
	// and MUST leave octo_content_revision untouched.
	stale := makeChunk("kb", "doc", types.ChunkTypeText)
	stale.IsEnabled = false
	stale.Status = int(types.ChunkStatusStored)
	stale.ParseGeneration = 2
	require.ErrorIs(t, cr.CreateChunks(ctx, []*types.Chunk{stale}), ErrKnowledgeGenerationConflict)
	var staleCount int64
	require.NoError(t, db.Unscoped().Model(&types.Chunk{}).Where("id = ?", stale.ID).Count(&staleCount).Error)
	require.Zero(t, staleCount)
	require.NoError(t, db.Table("knowledges").Select("octo_content_revision").Where("id = ?", "doc").Scan(&rev).Error)
	require.EqualValues(t, 7, rev)

	// Staged insert for a non-existent document MUST also fail.
	orphan := makeChunk("kb", "missing", types.ChunkTypeText)
	orphan.IsEnabled = false
	orphan.Status = int(types.ChunkStatusStored)
	orphan.ParseGeneration = 1
	require.ErrorIs(t, cr.CreateChunks(ctx, []*types.Chunk{orphan}), ErrKnowledgeGenerationConflict)

	// Loser's post-conflict DeleteStagedChunks MUST remove loser's disabled gen-2 row
	// while still neutralizing the trigger increment on the re-approved gen-2 doc.
	require.NoError(t, store.DeleteStagedChunks(ctx, 1, "doc", 2, []string{loser.ID}))
	var loserCount int64
	require.NoError(t, db.Unscoped().Model(&types.Chunk{}).Where("id = ?", loser.ID).Count(&loserCount).Error)
	require.Zero(t, loserCount)
	require.NoError(t, db.Table("knowledges").Select("octo_content_revision").Where("id = ?", "doc").Scan(&rev).Error)
	require.EqualValues(t, 7, rev)

	// DeleteStagedChunks MUST NEVER remove a published chunk that a user later
	// disabled (Status != ChunkStatusStored).
	userDisabled := makeChunk("kb", "doc", types.ChunkTypeText)
	userDisabled.ParseGeneration = 2
	userDisabled.IsEnabled = false
	userDisabled.Status = int(types.ChunkStatusIndexed)
	require.NoError(t, db.Create(userDisabled).Error)
	require.NoError(t, store.DeleteStagedChunks(ctx, 1, "doc", 2, []string{userDisabled.ID}))
	var disabledCount int64
	require.NoError(t, db.Unscoped().Model(&types.Chunk{}).Where("id = ?", userDisabled.ID).Count(&disabledCount).Error)
	require.EqualValues(t, 1, disabledCount)

	// Pre-upgrade parentless image chunk (ParseGeneration == 0) MUST NOT inherit
	// active_parse_generation=2 after a reparse.
	legacyImg := makeChunk("kb", "doc", types.ChunkTypeImageOCR)
	legacyImg.ParseGeneration = 0
	require.ErrorIs(t, cr.CreateChunks(ctx, []*types.Chunk{legacyImg}), ErrKnowledgeGenerationConflict)
}

func TestPurgeSupersededChunksIgnoresUnpublishedStagedRows(t *testing.T) {
	db := setupChunkTestDB(t)
	require.NoError(t, db.AutoMigrate(&types.Knowledge{}))
	ctx := t.Context()
	repo := NewChunkRepository(db).(*chunkRepository)

	require.NoError(t, db.Create(&types.Knowledge{
		ID: "doc", TenantID: 1, KnowledgeBaseID: "kb", ActiveParseGeneration: 2,
	}).Error)

	deletedAt := time.Now().UTC().Add(-time.Minute)
	replacedOld := &types.Chunk{
		ID: "old-0", TenantID: 1, KnowledgeID: "doc", KnowledgeBaseID: "kb",
		ChunkIndex: 0, ChunkType: types.ChunkTypeText, Content: "old-0",
		ParseGeneration: 1, IsEnabled: false,
		CreatedAt: deletedAt.Add(-time.Minute), DeletedAt: gorm.DeletedAt{Time: deletedAt, Valid: true},
	}
	unreplacedOld := &types.Chunk{
		ID: "old-1", TenantID: 1, KnowledgeID: "doc", KnowledgeBaseID: "kb",
		ChunkIndex: 1, ChunkType: types.ChunkTypeText, Content: "old-1",
		ParseGeneration: 1, IsEnabled: false,
		CreatedAt: deletedAt.Add(-time.Minute), DeletedAt: gorm.DeletedAt{Time: deletedAt, Valid: true},
	}
	liveReplacement := &types.Chunk{
		ID: "live-0", TenantID: 1, KnowledgeID: "doc", KnowledgeBaseID: "kb",
		ChunkIndex: 0, ChunkType: types.ChunkTypeText, Content: "live-0",
		ParseGeneration: 2, IsEnabled: true, Status: int(types.ChunkStatusIndexed),
		CreatedAt: deletedAt.Add(time.Second),
	}
	// Staged future generation row at chunk_index=1 is NOT published and must
	// not authorize purging unreplacedOld.
	stagedFuture := &types.Chunk{
		ID: "staged-1", TenantID: 1, KnowledgeID: "doc", KnowledgeBaseID: "kb",
		ChunkIndex: 1, ChunkType: types.ChunkTypeText, Content: "staged-1",
		ParseGeneration: 3, IsEnabled: false, Status: int(types.ChunkStatusStored),
		CreatedAt: deletedAt.Add(2 * time.Second),
	}
	require.NoError(t, db.Unscoped().Create([]*types.Chunk{replacedOld, unreplacedOld, liveReplacement}).Error)
	require.NoError(t, repo.CreateChunks(ctx, []*types.Chunk{stagedFuture}))
	require.NoError(t, db.Create(&types.ChunkRevision{
		ID: "rev-0", TenantID: 1, KnowledgeID: "doc", KnowledgeBaseID: "kb",
		ChunkID: replacedOld.ID, Revision: 1, Content: "old-0", EditedAt: deletedAt,
	}).Error)
	require.NoError(t, db.Create(&types.ChunkRevision{
		ID: "rev-1", TenantID: 1, KnowledgeID: "doc", KnowledgeBaseID: "kb",
		ChunkID: unreplacedOld.ID, Revision: 1, Content: "old-1", EditedAt: deletedAt,
	}).Error)

	purged, err := repo.PurgeSupersededChunksByKnowledgeID(ctx, 1, "doc")
	require.NoError(t, err)
	require.EqualValues(t, 1, purged)

	var old0Count, old1Count, rev1Count int64
	require.NoError(t, db.Unscoped().Model(&types.Chunk{}).Where("id = ?", replacedOld.ID).Count(&old0Count).Error)
	require.NoError(t, db.Unscoped().Model(&types.Chunk{}).Where("id = ?", unreplacedOld.ID).Count(&old1Count).Error)
	require.NoError(t, db.Model(&types.ChunkRevision{}).Where("chunk_id = ?", unreplacedOld.ID).Count(&rev1Count).Error)
	require.Zero(t, old0Count)
	require.EqualValues(t, 1, old1Count, "staged gen-3 chunk must not trigger purge of unreplaced gen-1 chunk")
	require.EqualValues(t, 1, rev1Count)
}

func TestClaimGenerationAttemptRejectsStaleManualVersionWithoutOpeningSpan(t *testing.T) {
	db := setupChunkTestDB(t)
	require.NoError(t, db.AutoMigrate(&types.Knowledge{}))
	require.NoError(t, db.Exec(spansTestDDL).Error)
	ctx := t.Context()
	kr := NewKnowledgeRepository(db).(*knowledgeRepository)

	stale := &types.Knowledge{
		ID: "doc", TenantID: 1, KnowledgeBaseID: "kb",
		Type: types.KnowledgeTypeManual, ParseStatus: types.ParseStatusProcessing,
		ActiveParseGeneration: 1,
	}
	require.NoError(t, stale.SetManualMetadata(types.NewManualKnowledgeMetadata("v1", types.ManualKnowledgeStatusPublish, 1)))

	current := *stale
	require.NoError(t, current.SetManualMetadata(types.NewManualKnowledgeMetadata("v2", types.ManualKnowledgeStatusPublish, 2)))
	require.NoError(t, kr.CreateKnowledge(ctx, &current))
	require.NoError(t, db.Exec("INSERT INTO knowledge_processing_spans(knowledge_id,attempt,span_id,name,kind,status) VALUES('doc',1,'r1','knowledge_processing','root','running')").Error)

	// Stale v1 task must fail with conflict WITHOUT opening attempt 2 or cancelling attempt 1.
	opened, err := kr.ClaimGenerationAttempt(ctx, stale, "trace-stale", nil, 1)
	require.ErrorIs(t, err, ErrKnowledgeGenerationConflict)
	require.Zero(t, opened)

	// Stale baseline (0 < maxAttempt=1) must also fail without opening attempt 2.
	opened, err = kr.ClaimGenerationAttempt(ctx, &current, "trace-stale-baseline", nil, 0)
	require.ErrorIs(t, err, ErrKnowledgeGenerationConflict)
	require.Zero(t, opened)

	var latest int
	require.NoError(t, db.Raw("SELECT COALESCE(MAX(attempt),0) FROM knowledge_processing_spans WHERE knowledge_id='doc'").Scan(&latest).Error)
	require.Equal(t, 1, latest)
	var status string
	require.NoError(t, db.Raw("SELECT status FROM knowledge_processing_spans WHERE knowledge_id='doc' AND attempt=1").Scan(&status).Error)
	require.Equal(t, types.SpanStatusRunning, status)

	// Current v2 task with current baseline atomically claims attempt 2 and cancels attempt 1.
	opened, err = kr.ClaimGenerationAttempt(ctx, &current, "trace-v2", nil, 1)
	require.NoError(t, err)
	require.Equal(t, 2, opened)
	require.NoError(t, db.Raw("SELECT status FROM knowledge_processing_spans WHERE knowledge_id='doc' AND attempt=1").Scan(&status).Error)
	require.Equal(t, types.SpanStatusCancelled, status)
}

func TestPublishKnowledgeGenerationRejectsIncompleteLocalEmbeddings(t *testing.T) {
	db := setupChunkTestDB(t)
	require.NoError(t, db.AutoMigrate(&types.Knowledge{}, &types.Tenant{}))
	require.NoError(t, db.Exec(`CREATE TABLE lite_embeddings (id INTEGER PRIMARY KEY AUTOINCREMENT, chunk_id TEXT, knowledge_id TEXT, is_enabled BOOLEAN)`).Error)
	ctx := t.Context()
	kr := NewKnowledgeRepository(db).(*knowledgeRepository)
	cr := NewChunkRepository(db)

	require.NoError(t, db.Create(&types.Tenant{ID: 1, StorageUsed: 10}).Error)
	k := &types.Knowledge{
		ID: "doc", TenantID: 1, KnowledgeBaseID: "kb",
		ActiveParseGeneration: 1, ParseStatus: types.ParseStatusProcessing, EnableStatus: "enabled", StorageSize: 10,
	}
	require.NoError(t, kr.CreateKnowledge(ctx, k))
	oldChunk := makeChunk("kb", "doc", types.ChunkTypeText)
	oldChunk.ParseGeneration = 1
	oldChunk.IsEnabled = true
	require.NoError(t, cr.CreateChunks(ctx, []*types.Chunk{oldChunk}))
	require.NoError(t, db.Exec(`INSERT INTO lite_embeddings(chunk_id, knowledge_id, is_enabled) VALUES (?, 'doc', 1)`, oldChunk.ID).Error)

	// Stage 2 text chunks for gen-2, but only write 1 embedding row.
	c1 := makeChunk("kb", "doc", types.ChunkTypeText)
	c2 := makeChunk("kb", "doc", types.ChunkTypeText)
	for _, c := range []*types.Chunk{c1, c2} {
		c.ParseGeneration = 2
		c.IsEnabled = false
		c.Status = int(types.ChunkStatusStored)
	}
	require.NoError(t, cr.CreateChunks(ctx, []*types.Chunk{c1, c2}))
	require.NoError(t, db.Exec(`INSERT INTO lite_embeddings(chunk_id, knowledge_id, is_enabled) VALUES (?, 'doc', 0)`, c1.ID).Error)

	params, err := GenerationExpectations(k, 0)
	require.NoError(t, err)
	params.NextGeneration = 2
	params.StagedChunkIDs = []string{c1.ID, c2.ID}
	params.StagedTextChunkIDs = []string{c1.ID, c2.ID}
	params.Indexed = true
	params.ExpectLocalEmbeddings = true
	params.NewStorageSize = 25
	params.ParseStatus = types.ParseStatusProcessing
	params.EnableStatus = "enabled"

	_, err = kr.PublishKnowledgeGeneration(ctx, params)
	require.ErrorIs(t, err, ErrStagedEmbeddingsIncomplete)

	// Transaction rolled back: gen-1 remains active and its embedding remains enabled.
	got, err := kr.GetKnowledgeByID(ctx, 1, "doc")
	require.NoError(t, err)
	require.EqualValues(t, 1, got.ActiveParseGeneration)
	var oldEnabled bool
	require.NoError(t, db.Raw(`SELECT is_enabled FROM lite_embeddings WHERE chunk_id = ?`, oldChunk.ID).Scan(&oldEnabled).Error)
	require.True(t, oldEnabled)
	var c1Enabled bool
	require.NoError(t, db.Raw(`SELECT is_enabled FROM lite_embeddings WHERE chunk_id = ?`, c1.ID).Scan(&c1Enabled).Error)
	require.False(t, c1Enabled)
}

func TestPromoteTableSummaryForGenerationRejectsStaleGeneration(t *testing.T) {
	db := setupChunkTestDB(t)
	require.NoError(t, db.AutoMigrate(&types.Knowledge{}))
	ctx := t.Context()
	kr := NewKnowledgeRepository(db).(*knowledgeRepository)

	require.NoError(t, kr.CreateKnowledge(ctx, &types.Knowledge{
		ID: "doc", TenantID: 1, KnowledgeBaseID: "kb",
		ActiveParseGeneration: 2, ParseStatus: types.ParseStatusCompleted, SummaryStatus: types.SummaryStatusPending,
	}))

	updated, err := kr.PromoteTableSummaryForGeneration(ctx, 1, "doc", 1, "stale gen-1 summary")
	require.NoError(t, err)
	require.False(t, updated)
	got, err := kr.GetKnowledgeByID(ctx, 1, "doc")
	require.NoError(t, err)
	require.Empty(t, got.Description)
	require.Equal(t, types.SummaryStatusPending, got.SummaryStatus)

	updated, err = kr.PromoteTableSummaryForGeneration(ctx, 1, "doc", 2, "fresh gen-2 summary")
	require.NoError(t, err)
	require.True(t, updated)
	got, err = kr.GetKnowledgeByID(ctx, 1, "doc")
	require.NoError(t, err)
	require.Equal(t, "fresh gen-2 summary", got.Description)
	require.Equal(t, types.SummaryStatusCompleted, got.SummaryStatus)
}
