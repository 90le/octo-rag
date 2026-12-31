package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Tencent/WeKnora/internal/application/access"
	"github.com/Tencent/WeKnora/internal/application/repository"
	lite "github.com/Tencent/WeKnora/internal/application/repository/retriever/sqlite"
	"github.com/Tencent/WeKnora/internal/application/service/retriever"
	werrors "github.com/Tencent/WeKnora/internal/errors"
	"github.com/Tencent/WeKnora/internal/infrastructure/docparser"
	"github.com/Tencent/WeKnora/internal/models/embedding"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	secutils "github.com/Tencent/WeKnora/internal/utils"
	"github.com/Tencent/WeKnora/migrations"
	sqlitevec "github.com/asg017/sqlite-vec-go-bindings/cgo"
	"github.com/hibiken/asynq"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

type generationEmbedder struct{ parentChildEmbedder }

func (generationEmbedder) GetDimensions() int { return 2 }
func (generationEmbedder) BatchEmbedWithPool(_ context.Context, _ embedding.Embedder, inputs []string) ([][]float32, error) {
	vectors := make([][]float32, len(inputs))
	for i := range vectors {
		vectors[i] = []float32{1, 0}
	}
	return vectors, nil
}

type generationGraph struct {
	parentChildGraphRepo
	deletes atomic.Int32
}

func (g *generationGraph) DelGraph(context.Context, []types.NameSpace) error {
	g.deletes.Add(1)
	return nil
}

// Inject faults after a real BatchSave, so a partial write must actually be undone.
type generationIndex struct {
	interfaces.RetrieveEngineService
	after   func() error
	deletes atomic.Int32
}

func (i *generationIndex) BatchIndex(ctx context.Context, m embedding.Embedder, rows []*types.IndexInfo, modes []types.RetrieverType) error {
	if err := i.RetrieveEngineService.BatchIndex(ctx, m, rows, modes); err != nil {
		return err
	}
	if i.after != nil {
		return i.after()
	}
	return nil
}

type generationPublisher struct {
	interfaces.KnowledgeRepository
	before func()
	after  func(error)
}

func (p generationPublisher) PublishKnowledgeGeneration(ctx context.Context, args interfaces.KnowledgeGenerationPublishParams) (interfaces.KnowledgeGenerationPublishResult, error) {
	if p.before != nil {
		p.before()
	}
	res, err := p.KnowledgeRepository.(interfaces.KnowledgeGenerationPublisher).PublishKnowledgeGeneration(ctx, args)
	if p.after != nil {
		p.after(err)
	}
	return res, err
}

type generationFixture struct {
	db     *gorm.DB
	svc    *knowledgeService
	kb     *types.KnowledgeBase
	k      *types.Knowledge
	tenant *types.Tenant
	ctx    context.Context
	index  interfaces.RetrieveEngineRepository
	engine *generationIndex
	graph  *generationGraph
	files  *inlineImageStorageState
	fts    bool
}

var registerGenerationVec sync.Once

const (
	initialUsed = int64(73)
	oldBody     = "originaltoken long document body"
)

func newGenerationFixture(t *testing.T) *generationFixture {
	t.Helper()
	registerGenerationVec.Do(sqlitevec.Auto)
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	require.NoError(t, err)
	sqlDB, err := db.DB()
	require.NoError(t, err)
	sqlDB.SetMaxOpenConns(1)
	t.Cleanup(func() { require.NoError(t, sqlDB.Close()) })
	require.NoError(t, db.AutoMigrate(&types.Knowledge{}, &types.Chunk{}, &types.ChunkRevision{}, &types.Tenant{}))
	index := lite.NewSQLiteRetrieveEngineRepository(db)
	engine := &generationIndex{RetrieveEngineService: retriever.NewKVHybridRetrieveEngine(index, types.SQLiteRetrieverEngineType)}
	tenant := &types.Tenant{ID: 1, StorageUsed: initialUsed, StorageQuota: 1000000, RetrieverEngines: types.RetrieverEngines{Engines: []types.RetrieverEngineParams{
		{RetrieverType: types.VectorRetrieverType, RetrieverEngineType: types.SQLiteRetrieverEngineType},
	}}}
	require.NoError(t, db.Create(tenant).Error)
	ctx := context.WithValue(t.Context(), types.TenantInfoContextKey, tenant)
	kb := &types.KnowledgeBase{ID: "kb", TenantID: 1, EmbeddingModelID: "model1", IndexingStrategy: types.IndexingStrategy{VectorEnabled: true}}
	k := &types.Knowledge{ID: "doc", KnowledgeBaseID: "kb", TenantID: 1, Type: "file", FilePath: "source.png", ParseStatus: types.ParseStatusProcessing, EmbeddingModelID: "model1"}
	graph := &generationGraph{}
	files := &inlineImageStorageState{}
	svc := &knowledgeService{
		repo: repository.NewKnowledgeRepository(db), chunkRepo: repository.NewChunkRepository(db), tenantRepo: repository.NewTenantRepository(db),
		modelService: parentChildModelService{embedder: generationEmbedder{}}, retrieveEngine: parentChildRetrieveRegistry{engine: engine}, task: parentChildTaskEnqueuer{}, graphEngine: graph, fileSvc: inlineImageFileService{state: files},
	}
	require.NoError(t, svc.repo.CreateKnowledge(ctx, k))
	f := &generationFixture{db: db, svc: svc, kb: kb, k: k, tenant: tenant, ctx: ctx, index: index, engine: engine, graph: graph, files: files, fts: db.Migrator().HasTable("lite_embeddings_fts")}
	require.NoError(t, svc.processChunks(ctx, kb, k, []types.ParsedChunk{{Content: oldBody}}))
	f.checkLive(t, 1, oldBody)
	require.EqualValues(t, initialUsed+k.StorageSize, tenant.StorageUsed)
	k.Description = "published summary"
	require.NoError(t, svc.repo.UpdateKnowledge(ctx, k))
	require.NoError(t, db.Model(&types.Chunk{}).Where("knowledge_id = ?", "doc").Update("image_info",
		`[{"url":"obsolete.png"},{"url":"retained.png"},{"url":"source.png"},{"url":"stored.png"},{"url":"parent.png"}]`).Error)
	kb.EmbeddingModelID = "model2"
	graph.deletes.Store(0)
	return f
}

func (f *generationFixture) checkLive(t *testing.T, gen int64, body string) *types.Knowledge {
	t.Helper()
	ctx := t.Context()
	doc, err := f.svc.repo.GetKnowledgeByID(ctx, 1, "doc")
	require.NoError(t, err)
	require.Equal(t, gen, doc.ActiveParseGeneration)
	require.Equal(t, "enabled", doc.EnableStatus)
	require.True(t, isPublishedSearchKnowledge(doc))
	require.EqualValues(t, len(body)+200, doc.StorageSize)
	var used int64
	require.NoError(t, f.db.Raw("SELECT storage_used FROM tenants WHERE id=1").Scan(&used).Error)
	require.Equal(t, initialUsed+doc.StorageSize, used)
	repo := f.svc.chunkRepo
	rows, err := repo.ListChunksByKnowledgeID(ctx, 1, "doc")
	require.NoError(t, err)
	require.Len(t, rows, 1)
	c := rows[0]
	require.Equal(t, body, c.Content)
	require.True(t, c.IsEnabled)
	require.Equal(t, gen, c.ParseGeneration)
	require.Equal(t, int(types.ChunkStatusIndexed), c.Status)
	kinds := []types.ChunkType{types.ChunkTypeText}
	rows, err = repo.ListChunksByKnowledgeIDAndTypes(ctx, 1, "doc", kinds)
	require.NoError(t, err)
	require.Len(t, rows, 1)
	require.Equal(t, c.ID, rows[0].ID)
	rows, count, err := repo.ListPagedChunksByKnowledgeID(ctx, 1, "doc", &types.Pagination{Page: 1, PageSize: 10}, kinds, nil, "", "", "", "file", nil)
	require.NoError(t, err)
	require.EqualValues(t, 1, count)
	require.Len(t, rows, 1)
	require.Equal(t, c.ID, rows[0].ID)
	for _, mode := range []types.RetrieverType{types.VectorRetrieverType, types.KeywordsRetrieverType} {
		if mode == types.KeywordsRetrieverType && !f.fts {
			continue
		}
		found, err := f.index.Retrieve(ctx, types.RetrieveParams{RetrieverType: mode, Query: strings.Fields(body)[0], Embedding: []float32{1, 0}, TopK: 10})
		require.NoError(t, err)
		require.Len(t, found, 1)
		require.Len(t, found[0].Results, 1)
		require.Equal(t, c.ID, found[0].Results[0].ChunkID)
	}
	return doc
}

func (f *generationFixture) checkNoResidue(t *testing.T) {
	t.Helper()
	for _, table := range []string{"lite_embeddings", "vec_embeddings_2", "lite_embeddings_fts"} {
		if table == "lite_embeddings_fts" && !f.fts {
			continue
		}
		var n int64
		require.NoError(t, f.db.Table(table).Count(&n).Error)
		require.EqualValues(t, 1, n, table)
	}
	var n int64
	require.NoError(t, f.db.Unscoped().Model(&types.Chunk{}).Where("is_enabled = ?", false).Count(&n).Error)
	require.Zero(t, n)
}

func TestPublishGenerationPreservesLiveDocumentOnFault(t *testing.T) {
	for _, fault := range []string{"insert", "quota", "second window", "commit", "retry commit", "cancel context", "cancel row", "replace source", "superseded"} {
		t.Run(fault, func(t *testing.T) {
			f := newGenerationFixture(t)
			before := *f.k
			rows := []types.ParsedChunk{{Content: "replacementtoken"}}
			ctx, cancel := context.WithCancel(f.ctx)
			defer cancel()
			switch fault {
			case "insert":
				require.NoError(t, f.db.Exec("CREATE TRIGGER refuse BEFORE INSERT ON chunks BEGIN SELECT RAISE(ABORT,'insert failed'); END").Error)
			case "quota":
				require.NoError(t, f.db.Exec("UPDATE tenants SET storage_quota=80").Error)
			case "second window":
				for i := 1; i < 201; i++ {
					rows = append(rows, types.ParsedChunk{Seq: i, Content: fmt.Sprint("replacement", i)})
				}
				var calls atomic.Int32
				f.engine.after = func() error {
					if calls.Add(1) == 2 {
						return errors.New("second window fault")
					}
					return nil
				}
			case "commit", "retry commit":
				// Last write of publication. All previous updates must roll back.
				require.NoError(t, f.db.Exec("CREATE TRIGGER refuse BEFORE UPDATE ON tenants BEGIN SELECT RAISE(ABORT,'commit failed'); END").Error)
				if fault == "retry commit" {
					ctx = types.WithTaskRetryMetadata(ctx, 0, 1)
				}
			case "cancel context":
				f.engine.after = func() error { cancel(); return context.Canceled }
			case "cancel row":
				f.engine.after = func() error { return f.db.Exec("UPDATE knowledges SET parse_status='cancelled'").Error }
			case "replace source":
				f.engine.after = func() error { return f.db.Exec("UPDATE knowledges SET file_path='other'").Error }
			case "superseded":
				ctx = withAttempt(ctx, 1)
				f.svc.spanTracker = newAttemptTracker(1, 1, 1, 2)
			}
			err := f.svc.processChunks(ctx, f.kb, f.k, rows)
			switch fault {
			case "cancel context":
				require.ErrorIs(t, err, context.Canceled)
			case "retry commit":
				require.ErrorContains(t, err, "commit failed")
			default:
				require.NoError(t, err)
			}
			doc := f.checkLive(t, 1, oldBody)
			switch fault {
			case "cancel row":
				require.Equal(t, types.ParseStatusCancelled, doc.ParseStatus)
			case "replace source":
				require.Equal(t, "other", doc.FilePath)
			case "cancel context", "superseded", "retry commit":
				require.Equal(t, types.ParseStatusProcessing, doc.ParseStatus)
			default:
				require.Equal(t, types.ParseStatusFailed, doc.ParseStatus)
				require.NotEmpty(t, doc.ErrorMessage)
				if fault == "second window" {
					require.Contains(t, doc.ErrorMessage, "second window fault")
				}
			}
			require.Equal(t, before.Description, doc.Description)
			require.Equal(t, before.EmbeddingModelID, doc.EmbeddingModelID)
			require.True(t, before.ProcessedAt.Equal(*doc.ProcessedAt))
			require.Equal(t, initialUsed+before.StorageSize, f.tenant.StorageUsed)
			require.Empty(t, f.files.deleted)
			require.Zero(t, f.graph.deletes.Load())
			f.checkNoResidue(t)
		})
	}
}

func TestPublishGenerationSwitchAndEnqueue(t *testing.T) {
	for _, body := range []string{"short retained.png", "replacementtoken much longer than original document retained.png"} {
		t.Run(body, func(t *testing.T) {
			f := newGenerationFixture(t)
			oldSize := f.k.StorageSize
			var staged bool
			f.svc.repo = generationPublisher{KnowledgeRepository: f.svc.repo, before: func() {
				staged = true
				f.checkLive(t, 1, oldBody)
				all, err := f.svc.chunkRepo.ListAllChunksByKnowledgeID(f.ctx, 1, "doc")
				require.NoError(t, err)
				require.Len(t, all, 3)
				for _, c := range all {
					if c.ParseGeneration == 2 {
						require.False(t, c.IsEnabled)
						require.Equal(t, int(types.ChunkStatusStored), c.Status)
					}
				}
				var count int64
				require.NoError(t, f.db.Table("lite_embeddings").Where("is_enabled = ?", false).Count(&count).Error)
				require.EqualValues(t, 1, count)
				if f.fts {
					got, err := f.index.Retrieve(f.ctx, types.RetrieveParams{Query: strings.Fields(body)[0], RetrieverType: types.KeywordsRetrieverType, TopK: 10})
					require.NoError(t, err)
					for _, set := range got {
						require.Empty(t, set.Results)
					}
				}
				require.Empty(t, f.files.deleted)
				require.Zero(t, f.graph.deletes.Load())
			}}
			queueErr := errors.New("queue offline")
			if len(body) < len(oldBody) {
				f.svc.task = &failingEnqueuer{err: queueErr}
			}
			err := f.svc.processChunks(f.ctx, f.kb, f.k, []types.ParsedChunk{{Content: body}}, ProcessChunksOptions{ParentChunks: []types.ParsedParentChunk{{Content: "parent.png"}}, StoredImages: []docparser.StoredImage{{ServingURL: "stored.png"}}})
			if len(body) < len(oldBody) {
				require.ErrorIs(t, err, queueErr)
				require.Less(t, f.k.StorageSize, oldSize)
			} else {
				require.NoError(t, err)
				require.Greater(t, f.k.StorageSize, oldSize)
			}
			require.True(t, staged)
			doc := f.checkLive(t, 2, body)
			require.Equal(t, types.ParseStatusProcessing, doc.ParseStatus)
			require.Empty(t, doc.Description)
			require.Equal(t, "model2", doc.EmbeddingModelID)
			require.Equal(t, initialUsed+doc.StorageSize, f.tenant.StorageUsed)
			require.Equal(t, []string{"obsolete.png"}, f.files.deleted)
			require.EqualValues(t, 1, f.graph.deletes.Load())
			f.checkNoResidue(t)
		})
	}
}

func TestPublishGenerationConcurrentCAS(t *testing.T) {
	f := newGenerationFixture(t)
	// Both attempts reach the transaction boundary. Release the loser only
	// after the winner committed, without sleeps or sharing mutable snapshots.
	ready := make(chan struct{})
	release := make(chan struct{})
	done := make(chan error, 1)
	conflict := make(chan error, 1)
	loserK, loserTenant := *f.k, *f.tenant
	loserCtx := context.WithValue(f.ctx, types.TenantInfoContextKey, &loserTenant)
	loser := &knowledgeService{
		repo: generationPublisher{
			KnowledgeRepository: f.svc.repo,
			before:              func() { close(ready); <-release }, after: func(err error) { conflict <- err },
		},
		chunkRepo: f.svc.chunkRepo, tenantRepo: f.svc.tenantRepo, modelService: f.svc.modelService, retrieveEngine: f.svc.retrieveEngine,
		task: parentChildTaskEnqueuer{}, graphEngine: f.graph,
	}
	go func() {
		done <- loser.processChunks(loserCtx, f.kb, &loserK, []types.ParsedChunk{{Content: "losertoken"}})
	}()
	select {
	case <-ready:
	case err := <-done:
		t.Fatalf("loser did not reach commit: %v", err)
	case <-time.After(10 * time.Second):
		t.Fatal("staging timeout")
	}
	err := f.svc.processChunks(f.ctx, f.kb, f.k, []types.ParsedChunk{{Content: "winnertoken"}})
	close(release)
	require.NoError(t, err)
	require.NoError(t, <-done)
	require.ErrorIs(t, <-conflict, repository.ErrKnowledgeGenerationConflict)
	doc := f.checkLive(t, 2, "winnertoken")
	require.Equal(t, types.ParseStatusProcessing, doc.ParseStatus)
	require.Empty(t, doc.ErrorMessage)
	require.EqualValues(t, 1, f.graph.deletes.Load())
	require.Equal(t, initialUsed+doc.StorageSize, f.tenant.StorageUsed)
	f.checkNoResidue(t)
}

func TestPublishGenerationPreservesReviewOnlyDuringStaging(t *testing.T) {
	f := newGenerationFixture(t)
	require.NoError(t, f.db.Exec(spanTrackerTestDDL).Error)
	f.svc.spanTracker = NewSpanTracker(repository.NewKnowledgeSpanRepository(f.db), f.db)
	f.svc.kbService = &reparseFailureKBService{kb: f.kb}
	f.ctx = context.WithValue(f.ctx, types.TenantIDContextKey, uint64(1))
	var err error
	f.ctx, err = access.WithKBTaskWrite(f.ctx, f.kb, 1)
	require.NoError(t, err)
	f.k.Type = types.KnowledgeTypeManual
	require.NoError(t, f.k.SetManualMetadata(types.NewManualKnowledgeMetadata(oldBody, types.ManualKnowledgeStatusPublish, 1)))
	require.NoError(t, f.svc.repo.UpdateKnowledge(f.ctx, f.k))
	migration, err := migrations.SQLiteFS.ReadFile("sqlite/000086_octo_knowledge_lifecycle.up.sql")
	require.NoError(t, err)
	_, triggers, ok := strings.Cut(string(migration), "CREATE TRIGGER")
	require.True(t, ok)
	require.NoError(t, f.db.Exec("CREATE TRIGGER"+triggers).Error)
	now := time.Now().UTC()
	life := types.KnowledgeLifecycle{Revision: 1, State: "approved", Owner: "owner", Product: "product", Version: "1", SourceRef: "source", SubmittedBy: "writer", ReviewedBy: "reviewer", ReviewedAt: now, ValidFrom: now, ValidUntil: now.Add(time.Hour), Fingerprint: types.KnowledgeFingerprint(f.k)}
	raw, err := json.Marshal(life)
	require.NoError(t, err)
	require.NoError(t, f.db.Exec("UPDATE knowledges SET octo_lifecycle=? WHERE id='doc'", string(raw)).Error)
	check := func() bool {
		doc, err := f.svc.repo.GetKnowledgeByID(f.ctx, 1, "doc")
		return err == nil && types.IsPublishedKnowledgeForAnswer(doc) && types.IsCurrentReferenceDocument(doc)
	}
	require.True(t, check())
	f.svc.task = failingReparseTaskEnqueuer{err: errors.New("queue failed")}
	failed, err := f.svc.ReparseKnowledge(f.ctx, "doc", &types.KnowledgeProcessOverrides{SummaryEnabled: processConfigBoolPtr(false)})
	require.Error(t, err)
	require.NotNil(t, failed)
	require.Equal(t, types.ParseStatusFailed, failed.ParseStatus)
	require.True(t, check(), "enqueue failure must preserve approval")
	start := func() {
		t.Helper()
		f.svc.task = &replaceFileEnqueuer{events: &[]string{}}
		f.k, err = f.svc.ReparseKnowledge(f.ctx, "doc", nil)
		require.NoError(t, err)
		attempt := f.svc.tracker().LatestAttempt(f.ctx, "doc")
		require.Positive(t, attempt)
		f.ctx = withAttempt(f.ctx, attempt)
		require.NoError(t, f.svc.startGenerationProcessing(f.ctx, f.k))
		require.True(t, check())
	}
	start()
	var visible atomic.Bool
	f.engine.after = func() error { visible.Store(check()); return errors.New("write failed") }
	require.NoError(t, f.svc.processChunks(f.ctx, f.kb, f.k, []types.ParsedChunk{{Content: "replacement"}}))
	require.True(t, visible.Load(), "staging must preserve the approved fingerprint")
	require.True(t, check(), "discarding disabled, unpublished rows must preserve approval")
	var stages int64
	require.NoError(t, f.db.Table("knowledge_processing_spans").Where("attempt=? AND status IN ?", attemptFromCtx(f.ctx), []string{types.SpanStatusFailed, types.SpanStatusDone}).Count(&stages).Error)
	require.GreaterOrEqual(t, stages, int64(2))
	f.engine.after = nil
	start()
	require.NoError(t, f.svc.processChunks(f.ctx, f.kb, f.k, []types.ParsedChunk{{Content: "replacement"}}))
	require.False(t, check(), "the previous approval must not authorize changed content")
}

func TestPublishGenerationDisablesIndexAndReclaimsPreviousDimension(t *testing.T) {
	f := newGenerationFixture(t)
	f.kb.IndexingStrategy = types.IndexingStrategy{}
	f.kb.EmbeddingModelID = ""
	require.NoError(t, f.svc.processChunks(f.ctx, f.kb, f.k, []types.ParsedChunk{{Content: "no vector"}}))
	doc, err := f.svc.repo.GetKnowledgeByID(f.ctx, 1, "doc")
	require.NoError(t, err)
	require.EqualValues(t, 2, doc.ActiveParseGeneration)
	require.Zero(t, doc.StorageSize)
	require.Equal(t, "enabled", doc.EnableStatus)
	rows, err := f.svc.chunkRepo.ListChunksByKnowledgeID(f.ctx, 1, "doc")
	require.NoError(t, err)
	require.Len(t, rows, 1)
	require.EqualValues(t, 2, rows[0].ParseGeneration)
	require.True(t, rows[0].IsEnabled)
	require.EqualValues(t, types.ChunkStatusDefault, rows[0].Status)
	for _, table := range []string{"lite_embeddings", "vec_embeddings_2"} {
		var count int64
		require.NoError(t, f.db.Table(table).Count(&count).Error)
		require.Zero(t, count)
	}
	require.Equal(t, initialUsed, f.tenant.StorageUsed)
}

func TestPublishGenerationRejectsManualEditWhileIndexing(t *testing.T) {
	for _, status := range []string{types.ManualKnowledgeStatusDraft, types.ManualKnowledgeStatusPublish} {
		t.Run(status, func(t *testing.T) {
			f := newGenerationFixture(t)
			f.k.Type = types.KnowledgeTypeManual
			require.NoError(t, f.k.SetManualMetadata(types.NewManualKnowledgeMetadata(oldBody, types.ManualKnowledgeStatusPublish, 1)))
			require.NoError(t, f.svc.repo.UpdateKnowledge(f.ctx, f.k))
			updated := *f.k
			require.NoError(t, updated.SetManualMetadata(types.NewManualKnowledgeMetadata("v2", status, 2)))
			updated.ParseStatus = types.ParseStatusPending
			updated.EnableStatus = "disabled"
			updated.ProcessedAt = nil
			updated.Description = ""
			if status == types.ManualKnowledgeStatusDraft {
				updated.ParseStatus = status
			}
			original := f.svc.repo
			var conflict error
			f.svc.repo = generationPublisher{KnowledgeRepository: original, before: func() {
				require.NoError(t, original.UpdateKnowledge(f.ctx, &updated))
			}, after: func(err error) { conflict = err }}
			require.NoError(t, f.svc.processChunks(f.ctx, f.kb, f.k, []types.ParsedChunk{{Content: oldBody}}))
			require.ErrorIs(t, conflict, repository.ErrKnowledgeGenerationConflict)
			require.ErrorIs(t, original.(generationAttemptStarter).BeginGenerationAttempt(f.ctx, f.k, 0, nil), repository.ErrKnowledgeGenerationConflict)
			require.ErrorIs(t, original.(generationFailureRecorder).RecordGenerationFailure(f.ctx, f.k, "stale", 0), repository.ErrKnowledgeGenerationConflict)
			current, err := original.GetKnowledgeByID(f.ctx, 1, "doc")
			require.NoError(t, err)
			require.Equal(t, updated.ParseStatus, current.ParseStatus)
			require.Equal(t, updated.EnableStatus, current.EnableStatus)
			require.JSONEq(t, string(updated.Metadata), string(current.Metadata))
			require.EqualValues(t, 1, current.ActiveParseGeneration)
			if status == types.ManualKnowledgeStatusDraft {
				require.False(t, isPublishedSearchKnowledge(current))
			}
			f.checkNoResidue(t)
			require.Zero(t, f.graph.deletes.Load())
		})
	}
}

func TestPublishGenerationMergesLockedMetadata(t *testing.T) {
	f := newGenerationFixture(t)
	f.svc.repo = generationPublisher{KnowledgeRepository: f.svc.repo, before: func() {
		require.NoError(t, f.db.Exec(`UPDATE knowledges SET metadata='{"extra":"current"}'`).Error)
	}}
	require.NoError(t, f.svc.processChunks(f.ctx, f.kb, f.k, []types.ParsedChunk{{Content: "new body"}}))
	current, err := f.svc.repo.GetKnowledgeByID(f.ctx, 1, "doc")
	require.NoError(t, err)
	require.Equal(t, "current", current.GetMetadata()["extra"])
	require.JSONEq(t, string(current.Metadata), string(f.k.Metadata))
	_, present, err := current.ContentUpdatedAt()
	require.NoError(t, err)
	require.True(t, present)
}

func TestProcessSearchResultsRejectsMismatchedGeneration(t *testing.T) {
	svc, db := newKnowledgeSharedAccessService(t, nil)
	require.NoError(t, db.AutoMigrate(&types.Chunk{}))
	search := &knowledgeBaseService{kgRepo: svc.repo, chunkRepo: repository.NewChunkRepository(db)}
	seedKnowledge(t, db, &types.Knowledge{ID: "doc", TenantID: 1, KnowledgeBaseID: "kb", Type: "file", ActiveParseGeneration: 2, ParseStatus: types.ParseStatusCompleted})
	var hits []*types.IndexWithScore
	for _, gen := range []int64{1, 3, 2} {
		id := fmt.Sprint(gen)
		row := &types.Chunk{ID: id, KnowledgeID: "doc", KnowledgeBaseID: "kb", TenantID: 1, ChunkType: types.ChunkTypeText, IsEnabled: true, Content: id, ParseGeneration: gen}
		if gen == 2 {
			row.PreChunkID = "1"
			row.NextChunkID = "3"
		}
		require.NoError(t, db.Create(row).Error)
		hits = append(hits, &types.IndexWithScore{KnowledgeID: "doc", ChunkID: id})
	}
	// Simulate a legacy child left by an earlier worker. This enrichment
	// runs separately from the candidate and neighbor hydration above.
	stale := &types.Chunk{
		ID: "old-image", ParentChunkID: "2", KnowledgeID: "doc", TenantID: 1, KnowledgeBaseID: "kb", ChunkType: types.ChunkTypeImageOCR,
		IsEnabled: true, ParseGeneration: 1, ImageInfo: `[{"url":"obsolete.png","ocr_text":"old"}]`,
	}
	require.NoError(t, db.Create(stale).Error)
	for _, skip := range []bool{true, false} {
		results, err := search.processSearchResults(newSharedAccessContext(), hits, 1, skip)
		require.NoError(t, err)
		require.Len(t, results, 1)
		require.Equal(t, "2", results[0].ID)
		require.Empty(t, results[0].ImageInfo)
	}
}

type generationGraphCleaner struct {
	*generationGraph
	ids    []string
	legacy bool
}

func (c *generationGraphCleaner) DelGraphByChunkIDs(_ context.Context, _ types.NameSpace, ids []string, legacy bool) error {
	c.ids = ids
	c.legacy = legacy
	return nil
}

func TestDelayedPublishGenerationSkipsWholeGraphCleanup(t *testing.T) {
	f := newGenerationFixture(t)
	g := &stagedGeneration{knowledge: f.k, generation: 1}
	cleaner := &generationGraphCleaner{generationGraph: f.graph}
	f.svc.graphEngine = cleaner
	f.svc.cleanupRetiredGeneration(f.ctx, f.kb, g, []string{"zero"}, "", nil)
	require.True(t, cleaner.legacy)
	require.NoError(t, f.db.Exec("UPDATE knowledges SET active_parse_generation=2").Error)
	f.svc.cleanupRetiredGeneration(f.ctx, f.kb, g, []string{"retired"}, "", nil)
	require.False(t, cleaner.legacy)
	require.Equal(t, []string{"retired"}, cleaner.ids)
	f.svc.graphEngine = f.graph
	f.svc.cleanupRetiredGeneration(f.ctx, f.kb, g, []string{"retired"}, "", nil)
	require.Zero(t, f.graph.deletes.Load())
}

func (i *generationIndex) DeleteByChunkIDList(ctx context.Context, ids []string, dim int, kind string) error {
	i.deletes.Add(1)
	return i.RetrieveEngineService.DeleteByChunkIDList(ctx, ids, dim, kind)
}

type generationCommitFault struct {
	interfaces.KnowledgeRepository
	commit bool
	cause  error
}

func (p generationCommitFault) PublishKnowledgeGeneration(ctx context.Context, params interfaces.KnowledgeGenerationPublishParams) (interfaces.KnowledgeGenerationPublishResult, error) {
	if p.commit {
		if _, err := p.KnowledgeRepository.(interfaces.KnowledgeGenerationPublisher).PublishKnowledgeGeneration(ctx, params); err != nil {
			return interfaces.KnowledgeGenerationPublishResult{}, err
		}
	}
	return interfaces.KnowledgeGenerationPublishResult{}, p.cause
}

type generationCleanupHook struct {
	interfaces.ChunkRepository
	beforePurge func()
	unreadable  bool
}

func (h *generationCleanupHook) PurgeSupersededChunksByKnowledgeID(ctx context.Context, tenant uint64, kid string) (int64, error) {
	if hook := h.beforePurge; hook != nil {
		h.beforePurge = nil
		hook()
	}
	return h.ChunkRepository.(supersededChunkPurger).PurgeSupersededChunksByKnowledgeID(ctx, tenant, kid)
}

func (h *generationCleanupHook) ListChunksByID(ctx context.Context, tenant uint64, ids []string) ([]*types.Chunk, error) {
	if h.unreadable {
		return nil, errors.New("verification read unavailable")
	}
	return h.ChunkRepository.ListChunksByID(ctx, tenant, ids)
}

func (h *generationCleanupHook) ListAllChunksByKnowledgeID(ctx context.Context, tenant uint64, kid string) ([]*types.Chunk, error) {
	if h.unreadable {
		return nil, errors.New("image references unavailable")
	}
	return h.ChunkRepository.ListAllChunksByKnowledgeID(ctx, tenant, kid)
}

func (h *generationCleanupHook) DeleteStagedChunks(ctx context.Context, tenant uint64, kid string, gen int64, ids []string) error {
	return h.ChunkRepository.(interfaces.ChunkGenerationStore).DeleteStagedChunks(ctx, tenant, kid, gen, ids)
}

func (h *generationCleanupHook) ListRetiredChunkIDs(ctx context.Context, tenant uint64, kid string, beforeGen int64) ([]string, error) {
	if h.unreadable {
		return nil, errors.New("retired lookup unavailable")
	}
	return h.ChunkRepository.(interfaces.ChunkGenerationStore).ListRetiredChunkIDs(ctx, tenant, kid, beforeGen)
}

func TestPublishGenerationUncertainCommit(t *testing.T) {
	for _, tc := range []struct {
		name          string
		commit, empty bool
	}{
		{"lost ack", true, false}, {"unreadable", false, false}, {"empty lost ack", true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newGenerationFixture(t)
			queue := &multimodalGenerationEnqueuer{}
			f.svc.task = queue
			cause := errors.New("connection reset after commit")
			f.svc.repo = generationCommitFault{KnowledgeRepository: f.svc.repo, commit: tc.commit, cause: cause}
			f.svc.chunkRepo = &generationCleanupHook{ChunkRepository: f.svc.chunkRepo, unreadable: !tc.commit}
			rows := []types.ParsedChunk{{Content: "committedtoken"}}
			if tc.empty {
				rows = nil
			}
			err := f.svc.processChunks(f.ctx, f.kb, f.k, rows)
			if tc.empty {
				require.NoError(t, err)
				doc, readErr := f.svc.repo.GetKnowledgeByID(f.ctx, 1, "doc")
				require.NoError(t, readErr)
				require.EqualValues(t, 2, doc.ActiveParseGeneration)
				require.Equal(t, types.ParseStatusCompleted, doc.ParseStatus)
				// Retired gen-1 artifacts must be reclaimed and post-process enqueued even when the COMMIT ack was lost.
				require.EqualValues(t, 1, f.engine.deletes.Load())
				require.EqualValues(t, 1, f.graph.deletes.Load())
				require.Len(t, queue.tasks, 1)
				require.Equal(t, types.TypeKnowledgePostProcess, queue.tasks[0].Type())
				return
			}
			if tc.commit {
				require.NoError(t, err)
				doc := f.checkLive(t, 2, "committedtoken")
				require.Equal(t, types.ParseStatusProcessing, doc.ParseStatus)
				require.Empty(t, doc.ErrorMessage)
				// Confirmed lost-ack commit recovers retired gen-1 cleanup and continues downstream scheduling.
				require.EqualValues(t, 1, f.engine.deletes.Load())
				require.EqualValues(t, 1, f.graph.deletes.Load())
				require.Len(t, queue.tasks, 1)
				require.Equal(t, types.TypeKnowledgePostProcess, queue.tasks[0].Type())
				f.checkNoResidue(t)
				return
			}
			require.ErrorIs(t, err, cause)
			require.Zero(t, f.engine.deletes.Load())
			require.Empty(t, f.files.deleted)
			require.Zero(t, f.graph.deletes.Load())
			require.Empty(t, queue.tasks)
			require.ErrorContains(t, err, "outcome uncertain")
			doc := f.checkLive(t, 1, oldBody)
			require.Equal(t, types.ParseStatusProcessing, doc.ParseStatus)
			var staged int64
			require.NoError(t, f.db.Model(&types.Chunk{}).Where("parse_generation=2 AND is_enabled=false").Count(&staged).Error)
			require.EqualValues(t, 1, staged)
			// Neither the active nor the uncertain rows may be physically removed.
			for _, table := range []string{"lite_embeddings", "vec_embeddings_2", "lite_embeddings_fts"} {
				if table == "lite_embeddings_fts" && !f.fts {
					continue
				}
				var count int64
				require.NoError(t, f.db.Table(table).Count(&count).Error)
				require.EqualValues(t, 2, count, table)
			}
		})
	}
}

type generationClaimHook struct {
	interfaces.KnowledgeRepository
	beforeClaim func(int)
	calls       int
}

func (h *generationClaimHook) BeginGenerationAttempt(ctx context.Context, k *types.Knowledge, attempt int, o *types.KnowledgeProcessOverrides) error {
	h.calls++
	if h.calls == 1 {
		h.beforeClaim(attempt)
	}
	return h.KnowledgeRepository.(generationAttemptStarter).BeginGenerationAttempt(ctx, k, attempt, o)
}

func (h *generationClaimHook) ClaimGenerationAttempt(ctx context.Context, k *types.Knowledge, traceID string, o *types.KnowledgeProcessOverrides, expectedMaxAttempt int) (int, error) {
	h.calls++
	if h.calls == 1 {
		h.beforeClaim(expectedMaxAttempt)
	}
	return h.KnowledgeRepository.(generationAttemptClaimer).ClaimGenerationAttempt(ctx, k, traceID, o, expectedMaxAttempt)
}

func (f *generationFixture) manualReparse(t *testing.T, status string) *multimodalGenerationEnqueuer {
	t.Helper()
	f.k.Type = types.KnowledgeTypeManual
	f.k.ParseStatus = status
	require.NoError(t, f.k.SetManualMetadata(types.NewManualKnowledgeMetadata(oldBody, types.ManualKnowledgeStatusPublish, 1)))
	require.NoError(t, f.svc.repo.UpdateKnowledge(f.ctx, f.k))
	require.NoError(t, f.db.Exec(spanTrackerTestDDL).Error)
	f.svc.spanTracker = NewSpanTracker(repository.NewKnowledgeSpanRepository(f.db), f.db)
	f.svc.kbService = &reparseFailureKBService{kb: f.kb}
	f.ctx = context.WithValue(f.ctx, types.TenantIDContextKey, uint64(1))
	var err error
	f.ctx, err = access.WithKBTaskWrite(f.ctx, f.kb, 1)
	require.NoError(t, err)
	queue := &multimodalGenerationEnqueuer{}
	f.svc.task = queue
	return queue
}

func TestReparseKnowledgeRetriesGenerationClaim(t *testing.T) {
	f := newGenerationFixture(t)
	queue := f.manualReparse(t, types.ParseStatusProcessing)
	original := f.svc.repo
	hook := &generationClaimHook{KnowledgeRepository: original, beforeClaim: func(baseline int) {
		require.Equal(t, 0, baseline)
		// The other worker already passed its attempt check before this reparse claims.
		row := &types.Chunk{ID: "published", TenantID: 1, KnowledgeBaseID: "kb", KnowledgeID: "doc", Content: oldBody, ParseGeneration: 2, Status: int(types.ChunkStatusStored)}
		require.NoError(t, f.svc.chunkRepo.CreateChunks(f.ctx, []*types.Chunk{row}))
		params, err := repository.GenerationExpectations(f.k, 0)
		require.NoError(t, err)
		params.NextGeneration = 2
		params.StagedChunkIDs = []string{row.ID}
		params.ParseStatus = types.ParseStatusProcessing
		params.EnableStatus = "enabled"
		params.NewStorageSize = 45
		params.ProcessedAt = f.k.ProcessedAt
		_, err = original.(interfaces.KnowledgeGenerationPublisher).PublishKnowledgeGeneration(f.ctx, params)
		require.NoError(t, err)
	}}
	f.svc.repo = hook
	got, err := f.svc.ReparseKnowledge(f.ctx, "doc", &types.KnowledgeProcessOverrides{SummaryEnabled: processConfigBoolPtr(false)})
	require.NoError(t, err)
	require.Equal(t, 2, hook.calls)
	require.EqualValues(t, 2, got.ActiveParseGeneration)
	require.Equal(t, 1, f.svc.tracker().LatestAttempt(f.ctx, "doc"))
	require.Len(t, queue.tasks, 1)
	var payload types.ManualProcessPayload
	require.NoError(t, json.Unmarshal(queue.tasks[0].Payload(), &payload))
	require.Equal(t, oldBody, payload.Content)
	require.Equal(t, 1, payload.Attempt)
	stored, err := original.GetKnowledgeByID(f.ctx, 1, "doc")
	require.NoError(t, err)
	require.Equal(t, types.ParseStatusPending, stored.ParseStatus)
	require.Equal(t, "enabled", stored.EnableStatus)
	require.EqualValues(t, 45, stored.StorageSize)
	require.EqualValues(t, 2, stored.ActiveParseGeneration)
	overrides, err := stored.ProcessOverrides()
	require.NoError(t, err)
	require.NotNil(t, overrides)
	require.Equal(t, processConfigBoolPtr(false), overrides.SummaryEnabled)
}

func TestReparseKnowledgeRejectsDraftBeforeAttempt(t *testing.T) {
	for _, tc := range []struct{ status, metadata string }{
		{types.ManualKnowledgeStatusDraft, types.ManualKnowledgeStatusDraft},
		{types.ManualKnowledgeStatusDraft, types.ManualKnowledgeStatusPublish},
		{types.ParseStatusProcessing, types.ManualKnowledgeStatusDraft},
	} {
		t.Run(tc.status+"-"+tc.metadata, func(t *testing.T) {
			status := tc.status
			f := newGenerationFixture(t)
			queue := f.manualReparse(t, status)
			draft := &types.Knowledge{TenantID: 1, KnowledgeBaseID: "kb", ID: "draft", Type: types.KnowledgeTypeManual, ParseStatus: status, EnableStatus: "disabled"}
			require.NoError(t, draft.SetManualMetadata(types.NewManualKnowledgeMetadata("private", tc.metadata, 1)))
			require.NoError(t, f.svc.repo.CreateKnowledge(f.ctx, draft))
			_, err := f.svc.ReparseKnowledge(f.ctx, draft.ID, &types.KnowledgeProcessOverrides{SummaryEnabled: processConfigBoolPtr(false)})
			var appErr *werrors.AppError
			require.ErrorAs(t, err, &appErr)
			require.Equal(t, werrors.ErrBadRequest, appErr.Code)
			require.Contains(t, appErr.Message, "草稿")
			require.Zero(t, f.svc.tracker().LatestAttempt(f.ctx, draft.ID))
			require.Empty(t, queue.tasks)
			fresh, err := f.svc.repo.GetKnowledgeByID(f.ctx, 1, draft.ID)
			require.NoError(t, err)
			require.Equal(t, status, fresh.ParseStatus)
			require.Equal(t, "disabled", fresh.EnableStatus)
			require.JSONEq(t, string(draft.Metadata), string(fresh.Metadata))
		})
	}
}

func TestPublishGenerationDelayedCleanup(t *testing.T) {
	for _, images := range []bool{false, true} {
		t.Run(fmt.Sprint(images), func(t *testing.T) {
			f := newGenerationFixture(t)
			useLiteCounter(t, f.k.ID)
			queue := &multimodalGenerationEnqueuer{}
			f.svc.task = queue
			opts := ProcessChunksOptions{EnableMultimodel: true, StoredImages: []docparser.StoredImage{{ServingURL: "obsolete.png"}, {ServingURL: "fresh.png"}}}
			f.svc.chunkRepo = &generationCleanupHook{ChunkRepository: f.svc.chunkRepo, beforePurge: func() {
				fresh, err := f.svc.repo.GetKnowledgeByID(f.ctx, 1, "doc")
				require.NoError(t, err)
				require.EqualValues(t, 2, fresh.ActiveParseGeneration)
				require.NoError(t, f.svc.processChunks(f.ctx, f.kb, fresh, []types.ParsedChunk{{Content: "thirdtoken obsolete.png fresh.png"}}, opts))
			}}
			var second ProcessChunksOptions
			if images {
				second = ProcessChunksOptions{EnableMultimodel: true, StoredImages: []docparser.StoredImage{{ServingURL: "second.png"}}}
			}
			require.NoError(t, f.svc.processChunks(f.ctx, f.kb, f.k, []types.ParsedChunk{{Content: "secondtoken second.png"}}, second))
			f.checkLive(t, 3, "thirdtoken obsolete.png fresh.png")
			require.Len(t, queue.tasks, 2)
			for _, task := range queue.tasks {
				require.Equal(t, types.TypeImageMultimodal, task.Type())
				var img types.ImageMultimodalPayload
				require.NoError(t, json.Unmarshal(task.Payload(), &img))
				require.NotEqual(t, "second.png", img.ImageURL)
			}
			n, ok := liteCounter("doc")
			require.True(t, ok)
			require.EqualValues(t, 2, n)
			require.Empty(t, f.files.deleted)
		})
	}
}

func TestPublishGenerationRechecksImageReferences(t *testing.T) {
	for _, unreadable := range []bool{false, true} {
		t.Run(fmt.Sprint(unreadable), func(t *testing.T) {
			f := newGenerationFixture(t)
			f.svc.chunkRepo = &generationCleanupHook{ChunkRepository: f.svc.chunkRepo, unreadable: unreadable, beforePurge: func() {
				staged := &types.Chunk{
					ID: "third", TenantID: 1, KnowledgeBaseID: "kb", KnowledgeID: "doc", ParseGeneration: 3,
					Status: int(types.ChunkStatusStored), Content: "![kept](retained.png)", ImageInfo: `[{"url":"stored.png"}]`,
				}
				require.NoError(t, f.svc.chunkRepo.CreateChunks(f.ctx, []*types.Chunk{staged}))
			}}
			require.NoError(t, f.svc.processChunks(f.ctx, f.kb, f.k, []types.ParsedChunk{{Content: "secondtoken"}}))
			if unreadable {
				require.Empty(t, f.files.deleted)
			} else {
				require.ElementsMatch(t, []string{"obsolete.png", "parent.png"}, f.files.deleted)
			}
		})
	}
}

func TestMultimodalGenerationSeedRejectsLatePublisher(t *testing.T) {
	for _, mode := range []string{"lite", "redis"} {
		t.Run(mode, func(t *testing.T) {
			var client *redis.Client
			if mode == "redis" {
				_, client = newSlotReleaseRedis(t)
			}
			k, kb, images, chunks := slotReleaseFixture(2)
			k.ID = t.Name()
			key := useLiteCounter(t, k.ID)
			ctx := t.Context()
			seeded, err := seedMultimodalCounterForGeneration(ctx, client, key, "winner", 4, 3)
			require.NoError(t, err)
			require.True(t, seeded)
			reject := func() {
				t.Helper()
				seeded, err := seedMultimodalCounterForGeneration(ctx, client, key, "older", 1, 2)
				require.NoError(t, err)
				require.False(t, seeded)
				queue := &multimodalGenerationEnqueuer{}
				svc := &knowledgeService{task: queue, redisClient: client}
				k.ActiveParseGeneration = 2
				require.NoError(t, svc.enqueueImageMultimodalTasks(ctx, k, kb, images, chunks, nil))
				require.Empty(t, queue.tasks)
			}
			reject()
			n, owned, err := decrementMultimodalCounter(ctx, client, key, "winner", 1)
			require.NoError(t, err)
			require.True(t, owned)
			require.EqualValues(t, 3, n)
			deleteMultimodalCounter(ctx, client, key, "winner")
			reject()
			if client != nil {
				require.Zero(t, client.Exists(ctx, key, key+":batch").Val())
				require.Positive(t, client.TTL(ctx, key+":gen").Val())
			} else {
				_, exists := liteCounter(k.ID)
				require.False(t, exists)
			}
			seeded, err = seedMultimodalCounterForGeneration(ctx, client, key, "newer", 2, 4)
			require.NoError(t, err)
			require.True(t, seeded)
		})
	}
}

func TestReparseKnowledgeGenerationClaimStopsOnRealConflict(t *testing.T) {
	for _, reason := range []string{"replacement", "deleting", "new attempt", "draft", "manual version"} {
		t.Run(reason, func(t *testing.T) {
			f := newGenerationFixture(t)
			queue := f.manualReparse(t, types.ParseStatusProcessing)
			hook := &generationClaimHook{KnowledgeRepository: f.svc.repo, beforeClaim: func(_ int) {
				changes := map[string]any{"active_parse_generation": 2}
				switch reason {
				case "replacement":
					changes["file_path"] = "new-source"
				case "deleting":
					changes["parse_status"] = types.ParseStatusDeleting
				case "new attempt":
					_, _, err := f.svc.tracker().OpenAttempt(f.ctx, f.k.ID, "")
					require.NoError(t, err)
				case "draft":
					changes["parse_status"] = types.ManualKnowledgeStatusDraft
					changes["enable_status"] = "disabled"
				case "manual version":
					// Another user saved v2 and its worker already opened attempt 1.
					v2 := *f.k
					require.NoError(t, v2.SetManualMetadata(types.NewManualKnowledgeMetadata("v2 body", types.ManualKnowledgeStatusPublish, 2)))
					changes["metadata"] = v2.Metadata
					_, _, err := f.svc.tracker().OpenAttempt(f.ctx, f.k.ID, "")
					require.NoError(t, err)
				}
				require.NoError(t, f.db.Model(&types.Knowledge{}).Where("id=?", f.k.ID).UpdateColumns(changes).Error)
			}}
			f.svc.repo = hook
			_, err := f.svc.ReparseKnowledge(f.ctx, f.k.ID, nil)
			require.Error(t, err)
			require.Equal(t, 1, hook.calls)
			require.Empty(t, queue.tasks)
			if reason == "new attempt" || reason == "manual version" {
				// Failed claim MUST NOT open attempt 2 or cancel attempt 1.
				require.Equal(t, 1, f.svc.tracker().LatestAttempt(f.ctx, f.k.ID))
				spans, spanErr := repository.NewKnowledgeSpanRepository(f.db).ListByAttempt(f.ctx, f.k.ID, 1)
				require.NoError(t, spanErr)
				require.Len(t, spans, 1)
				require.Equal(t, types.SpanStatusRunning, spans[0].Status)
			}
		})
	}
}

func TestPublishGenerationRechecksManualAndSourceImages(t *testing.T) {
	f := newGenerationFixture(t)
	queue := f.manualReparse(t, types.ParseStatusProcessing)
	f.svc.chunkRepo = &generationCleanupHook{ChunkRepository: f.svc.chunkRepo, beforePurge: func() {
		fresh, err := f.svc.repo.GetKnowledgeByID(f.ctx, 1, "doc")
		require.NoError(t, err)
		fresh.FilePath = "retained.png"
		require.NoError(t, fresh.SetManualMetadata(types.NewManualKnowledgeMetadata("![image](stored.png)", types.ManualKnowledgeStatusPublish, 2)))
		require.NoError(t, f.svc.repo.UpdateKnowledge(f.ctx, fresh))
	}}
	require.NoError(t, f.svc.processChunks(f.ctx, f.kb, f.k, []types.ParsedChunk{{Content: "secondtoken"}}))
	require.ElementsMatch(t, []string{"obsolete.png", "parent.png"}, f.files.deleted)
	require.Empty(t, queue.tasks)
}

type transientReadKnowledgeRepo struct {
	interfaces.KnowledgeRepository
	err error
}

func (r transientReadKnowledgeRepo) GetKnowledgeByID(context.Context, uint64, string) (*types.Knowledge, error) {
	return nil, r.err
}

func TestOwnsCommittedGenerationRetriesTransientReadFailure(t *testing.T) {
	f := newGenerationFixture(t)
	readErr := errors.New("temporary db outage")
	svc := &knowledgeService{repo: transientReadKnowledgeRepo{KnowledgeRepository: f.svc.repo, err: readErr}}
	g := &stagedGeneration{knowledge: f.k, generation: 1}
	owned, err := svc.ownsCommittedGeneration(f.ctx, g)
	require.False(t, owned)
	require.ErrorIs(t, err, readErr)

	cancelled, cancel := context.WithCancel(f.ctx)
	cancel()
	owned, err = svc.ownsCommittedGeneration(cancelled, g)
	require.False(t, owned)
	require.ErrorIs(t, err, context.Canceled)

	notFoundSvc := &knowledgeService{repo: transientReadKnowledgeRepo{KnowledgeRepository: f.svc.repo, err: repository.ErrKnowledgeNotFound}}
	owned, err = notFoundSvc.ownsCommittedGeneration(f.ctx, g)
	require.False(t, owned)
	require.NoError(t, err)
}

func TestLiteMultimodalGenerationEntryPrunesAfterTTL(t *testing.T) {
	expiredKey := useLiteCounter(t, "expired-doc")
	liveKey := useLiteCounter(t, "live-doc")
	liteMultimodalPending.Lock()
	liteMultimodalPending.generations[expiredKey] = liteMultimodalGenerationEntry{
		generation: 99,
		expiresAt:  time.Now().Add(-time.Second),
	}
	liteMultimodalPending.Unlock()

	seeded, err := seedMultimodalCounterForGeneration(t.Context(), nil, liveKey, "b1", 1, 1)
	require.NoError(t, err)
	require.True(t, seeded)

	liteMultimodalPending.Lock()
	_, expiredStillPresent := liteMultimodalPending.generations[expiredKey]
	liteMultimodalPending.Unlock()
	require.False(t, expiredStillPresent)
}

func TestConvertBusinessErrorPreservesApprovedReviewFingerprint(t *testing.T) {
	secutils.SetSSRFWhitelistFromRaw("example.invalid")
	t.Cleanup(func() { secutils.SetSSRFWhitelistFromRaw("") })
	f := newGenerationFixture(t)
	require.NoError(t, f.db.Exec("UPDATE knowledges SET type='url', file_path='' WHERE id='doc'").Error)
	var err error
	f.k, err = f.svc.repo.GetKnowledgeByID(f.ctx, 1, "doc")
	require.NoError(t, err)
	now := time.Now().UTC().Truncate(time.Microsecond)
	life := types.KnowledgeLifecycle{
		Revision: 1, State: "approved", Owner: "owner", Product: "product", Version: "1",
		SourceRef: "source", SubmittedBy: "writer", ReviewedBy: "reviewer",
		ReviewedAt: now, ValidFrom: now, ValidUntil: now.Add(time.Hour),
		Fingerprint: types.KnowledgeFingerprint(f.k),
	}
	raw, err := json.Marshal(life)
	require.NoError(t, err)
	require.NoError(t, f.db.Exec("UPDATE knowledges SET octo_lifecycle=? WHERE id='doc'", string(raw)).Error)
	f.k, err = f.svc.repo.GetKnowledgeByID(f.ctx, 1, "doc")
	require.NoError(t, err)
	require.True(t, types.IsPublishedKnowledgeForAnswer(f.k))

	f.svc.documentReader = &spanRetryDocReader{result: &types.ReadResult{Error: "encrypted pdf"}}
	res, err := f.svc.convert(f.ctx, types.DocumentProcessPayload{URL: "https://example.invalid/doc.pdf"}, f.kb, f.k, types.EffectiveProcessConfig{}, true)
	require.Nil(t, res)
	require.NoError(t, err)

	fresh, err := f.svc.repo.GetKnowledgeByID(f.ctx, 1, "doc")
	require.NoError(t, err)
	require.Equal(t, types.ParseStatusFailed, fresh.ParseStatus)
	require.Equal(t, "encrypted pdf", fresh.ErrorMessage)
	require.True(t, types.IsPublishedKnowledgeForAnswer(fresh), "parser business error must preserve approved review fingerprint")
}

type staleManualReadRepo struct {
	interfaces.KnowledgeRepository
	stale  *types.Knowledge
	onRead func()
	reads  int
}

func (r *staleManualReadRepo) GetKnowledgeByID(ctx context.Context, tenantID uint64, id string) (*types.Knowledge, error) {
	r.reads++
	if r.reads == 1 {
		if r.onRead != nil {
			r.onRead()
		}
		cp := *r.stale
		return &cp, nil
	}
	return r.KnowledgeRepository.GetKnowledgeByID(ctx, tenantID, id)
}

func (r *staleManualReadRepo) ClaimGenerationAttempt(ctx context.Context, k *types.Knowledge, traceID string, o *types.KnowledgeProcessOverrides, expectedMaxAttempt int) (int, error) {
	return r.KnowledgeRepository.(generationAttemptClaimer).ClaimGenerationAttempt(ctx, k, traceID, o, expectedMaxAttempt)
}

func TestProcessManualUpdateStaleTaskDoesNotSupersedeNewerVersion(t *testing.T) {
	f := newGenerationFixture(t)
	f.manualReparse(t, types.ParseStatusPending)

	staleSnapshot := *f.k
	staleSnapshot.ParseStatus = types.ParseStatusPending
	require.NoError(t, staleSnapshot.SetManualMetadata(types.NewManualKnowledgeMetadata(oldBody, types.ManualKnowledgeStatusPublish, 1)))

	// Simulate the race: stale v1 task reads v1, pauses while v2 persists to DB
	// and opens attempt 1, then stale v1 resumes into claimGenerationProcessing.
	repo := &staleManualReadRepo{
		KnowledgeRepository: f.svc.repo,
		stale:               &staleSnapshot,
		onRead: func() {
			newer := staleSnapshot
			require.NoError(t, newer.SetManualMetadata(types.NewManualKnowledgeMetadata("newer manual v2", types.ManualKnowledgeStatusPublish, 2)))
			newer.ParseStatus = types.ParseStatusProcessing
			require.NoError(t, f.svc.repo.UpdateKnowledge(f.ctx, &newer))
			_, n, err := f.svc.spanTracker.OpenAttempt(f.ctx, newer.ID, "trace-v2")
			require.NoError(t, err)
			require.Equal(t, 1, n)
		},
	}
	f.svc.repo = repo

	payload, err := json.Marshal(types.ManualProcessPayload{
		TenantID:        1,
		KnowledgeID:     "doc",
		KnowledgeBaseID: "kb",
		Content:         oldBody,
		Version:         1,
	})
	require.NoError(t, err)
	require.NoError(t, f.svc.ProcessManualUpdate(f.ctx, asynq.NewTask(types.TypeManualProcess, payload)))

	// Newer v2 attempt 1 MUST still be the latest attempt and still running.
	require.Equal(t, 1, f.svc.spanTracker.LatestAttempt(f.ctx, "doc"))
	spans, err := repository.NewKnowledgeSpanRepository(f.db).ListByAttempt(f.ctx, "doc", 1)
	require.NoError(t, err)
	require.Len(t, spans, 1)
	require.Equal(t, types.SpanStatusRunning, spans[0].Status)
}

func TestPublishGenerationEnqueuesDataTableSummaryAfterCommit(t *testing.T) {
	f := newGenerationFixture(t)
	f.k.FileName = "sales.xlsx"
	f.k.FileType = "xlsx"
	f.k.FilePath = "local://sales.xlsx"
	require.NoError(t, f.db.Model(&types.Knowledge{}).Where("id = ?", "doc").Updates(map[string]any{
		"file_name": f.k.FileName, "file_type": f.k.FileType, "file_path": f.k.FilePath,
	}).Error)

	// Add gen-1 table_summary and table_column chunks alongside gen-1 text chunk.
	gen1Summary := &types.Chunk{
		ID: "tbl-sum-1", TenantID: 1, KnowledgeBaseID: "kb", KnowledgeID: "doc",
		Content: "old table summary", ChunkType: types.ChunkTypeTableSummary,
		IsEnabled: true, ParseGeneration: 1, Status: int(types.ChunkStatusIndexed),
	}
	gen1Col := &types.Chunk{
		ID: "tbl-col-1", TenantID: 1, KnowledgeBaseID: "kb", KnowledgeID: "doc",
		Content: "old column desc", ChunkType: types.ChunkTypeTableColumn, ParentChunkID: gen1Summary.ID,
		IsEnabled: true, ParseGeneration: 1, Status: int(types.ChunkStatusIndexed),
	}
	require.NoError(t, f.svc.chunkRepo.CreateChunks(f.ctx, []*types.Chunk{gen1Summary, gen1Col}))

	// 1. Reparse must NOT enqueue TypeDataTableSummary prematurely before gen-2 commits.
	queue := &multimodalGenerationEnqueuer{}
	f.svc.task = queue
	f.svc.documentReader = &spanRetryDocReader{}
	f.svc.kbService = &reparseFailureKBService{kb: f.kb}
	f.ctx = context.WithValue(f.ctx, types.TenantIDContextKey, uint64(1))
	var err error
	f.ctx, err = access.WithKBTaskWrite(f.ctx, f.kb, 1)
	require.NoError(t, err)
	_, err = f.svc.ReparseKnowledge(f.ctx, f.k.ID, nil)
	require.NoError(t, err)
	require.Len(t, queue.tasks, 1)
	require.Equal(t, types.TypeDocumentProcess, queue.tasks[0].Type())

	// 2. After processChunks commits gen-2, old table chunks are retired and a
	// generation-pinned TypeDataTableSummary task is enqueued post-commit.
	queue.tasks = nil
	f.k, err = f.svc.repo.GetKnowledgeByID(f.ctx, 1, "doc")
	require.NoError(t, err)
	require.NoError(t, f.svc.processChunks(f.ctx, f.kb, f.k, []types.ParsedChunk{{Content: "newtabletext"}}))

	var tableTasks []DataTableSummaryPayload
	for _, task := range queue.tasks {
		if task.Type() == types.TypeDataTableSummary {
			var p DataTableSummaryPayload
			require.NoError(t, json.Unmarshal(task.Payload(), &p))
			tableTasks = append(tableTasks, p)
		}
	}
	require.Len(t, tableTasks, 1)
	require.EqualValues(t, 2, tableTasks[0].ParseGeneration)

	// Gen-1 table summary chunks were retired cleanly during switch.
	live, err := f.svc.chunkRepo.ListChunksByKnowledgeID(f.ctx, 1, "doc")
	require.NoError(t, err)
	for _, c := range live {
		require.EqualValues(t, 2, c.ParseGeneration)
	}

	// 3. Stale DataTableSummary tasks (both pre-upgrade gen 0 and prior gen 1) skip
	// cleanly without failing or corrupting the live generation-2 document.
	tableSvc := &DataTableSummaryService{knowledgeService: f.svc}
	for _, staleGen := range []int64{0, 1} {
		stalePayload, err := json.Marshal(DataTableSummaryPayload{
			TenantID: 1, KnowledgeID: "doc", ParseGeneration: staleGen,
		})
		require.NoError(t, err)
		require.NoError(t, tableSvc.Handle(f.ctx, asynq.NewTask(types.TypeDataTableSummary, stalePayload)))
	}
	doc, err := f.svc.repo.GetKnowledgeByID(f.ctx, 1, "doc")
	require.NoError(t, err)
	require.EqualValues(t, 2, doc.ActiveParseGeneration)
}

type cancelConcurrentEditRepo struct {
	interfaces.KnowledgeRepository
	beforeUpdate func()
}

func (r *cancelConcurrentEditRepo) UpdateKnowledgeColumns(ctx context.Context, id string, values map[string]interface{}) error {
	if r.beforeUpdate != nil {
		r.beforeUpdate()
	}
	return r.KnowledgeRepository.UpdateKnowledgeColumns(ctx, id, values)
}

func TestCancelKnowledgeParsePreservesConcurrentUpdatedAt(t *testing.T) {
	f := newGenerationFixture(t)
	now := time.Now().UTC().Truncate(time.Microsecond)
	life := types.KnowledgeLifecycle{
		Revision: 1, State: "approved", Owner: "owner", Product: "product", Version: "1",
		SourceRef: "source", SubmittedBy: "writer", ReviewedBy: "reviewer",
		ReviewedAt: now, ValidFrom: now, ValidUntil: now.Add(time.Hour),
		Fingerprint: types.KnowledgeFingerprint(f.k),
	}
	raw, err := json.Marshal(life)
	require.NoError(t, err)
	require.NoError(t, f.db.Exec("UPDATE knowledges SET octo_lifecycle=?, parse_status=? WHERE id='doc'", string(raw), types.ParseStatusProcessing).Error)

	// Simulate an unreviewed title edit bumping updated_at to T2 after
	// CancelKnowledgeParse loaded the snapshot at T1.
	t2 := f.k.UpdatedAt.Add(5 * time.Minute).UTC().Truncate(time.Microsecond)
	f.svc.repo = &cancelConcurrentEditRepo{
		KnowledgeRepository: f.svc.repo,
		beforeUpdate: func() {
			require.NoError(t, f.db.Model(&types.Knowledge{}).Where("id = ?", "doc").Updates(map[string]any{
				"title":      "Unreviewed Title Edit",
				"updated_at": t2,
			}).Error)
		},
	}

	ctx := context.WithValue(f.ctx, types.TenantIDContextKey, uint64(1))
	_, err = f.svc.CancelKnowledgeParse(ctx, "doc")
	require.NoError(t, err)

	fresh, err := repository.NewKnowledgeRepository(f.db).GetKnowledgeByID(f.ctx, 1, "doc")
	require.NoError(t, err)
	require.Equal(t, types.ParseStatusCancelled, fresh.ParseStatus)
	require.Equal(t, t2, fresh.UpdatedAt.UTC().Truncate(time.Microsecond), "CancelKnowledgeParse must not roll back concurrent updated_at")
	require.False(t, types.IsPublishedKnowledgeForAnswer(fresh), "unreviewed title edit must remain invalidated after cancel")
}

func TestVerifyStagedUncommittedRecognizesUserDisabledCommittedChunk(t *testing.T) {
	f := newGenerationFixture(t)
	queue := &multimodalGenerationEnqueuer{}
	f.svc.task = queue

	// Commit succeeds, then user disables the committed chunk BEFORE
	// verifyStagedUncommitted runs after a lost COMMIT ack.
	cause := errors.New("connection reset after commit")
	baseRepo := f.svc.repo
	disabledOnce := false
	f.svc.repo = &postCommitUserDisableRepo{
		KnowledgeRepository: baseRepo,
		cause:               cause,
		afterCommit: func() {
			if !disabledOnce {
				disabledOnce = true
				require.NoError(t, f.db.Model(&types.Chunk{}).Where("parse_generation = 2").UpdateColumn("is_enabled", false).Error)
			}
		},
	}

	require.NoError(t, f.svc.processChunks(f.ctx, f.kb, f.k, []types.ParsedChunk{{Content: "singlechunk"}}))

	// The committed gen-2 chunk (disabled by user, Status=Indexed) MUST NOT be
	// physically deleted by DeleteStagedChunks!
	var gen2Count int64
	require.NoError(t, f.db.Unscoped().Model(&types.Chunk{}).Where("parse_generation = 2 AND deleted_at IS NULL").Count(&gen2Count).Error)
	require.EqualValues(t, 1, gen2Count)
	require.Len(t, queue.tasks, 1)
}

type postCommitUserDisableRepo struct {
	interfaces.KnowledgeRepository
	cause       error
	afterCommit func()
}

func (r *postCommitUserDisableRepo) PublishKnowledgeGeneration(ctx context.Context, p interfaces.KnowledgeGenerationPublishParams) (interfaces.KnowledgeGenerationPublishResult, error) {
	_, err := r.KnowledgeRepository.(interfaces.KnowledgeGenerationPublisher).PublishKnowledgeGeneration(ctx, p)
	if err != nil {
		return interfaces.KnowledgeGenerationPublishResult{}, err
	}
	if r.afterCommit != nil {
		r.afterCommit()
	}
	return interfaces.KnowledgeGenerationPublishResult{}, r.cause
}

func TestImageMultimodalDropsPreUpgradeGenZeroTaskAfterReparse(t *testing.T) {
	f := newGenerationFixture(t) // doc is at ActiveParseGeneration=1
	svc := &ImageMultimodalService{knowledgeRepo: f.svc.repo}

	dropped, err := svc.shouldDropOrphanedMultimodal(f.ctx, &types.ImageMultimodalPayload{
		TenantID: 1, KnowledgeID: "doc", KnowledgeBaseID: "kb", ParseGeneration: 0,
	})
	require.NoError(t, err)
	require.True(t, dropped, "pre-upgrade gen-0 image task must be dropped once doc reparsed to gen 1")

	dropped, err = svc.shouldDropOrphanedMultimodal(f.ctx, &types.ImageMultimodalPayload{
		TenantID: 1, KnowledgeID: "doc", KnowledgeBaseID: "kb", ParseGeneration: 1,
	})
	require.NoError(t, err)
	require.False(t, dropped, "matching gen-1 image task must proceed")
}

type failingDeleteIndex struct {
	interfaces.RetrieveEngineService
	failNext   bool
	deletedIDs []string
}

func (f *failingDeleteIndex) DeleteByChunkIDList(ctx context.Context, ids []string, dim int, kt string) error {
	if f.failNext {
		return errors.New("vector index delete timeout")
	}
	f.deletedIDs = append(f.deletedIDs, ids...)
	return f.RetrieveEngineService.DeleteByChunkIDList(ctx, ids, dim, kt)
}

func TestPublishGenerationRollsBackWhenStagedEmbeddingsMissing(t *testing.T) {
	for _, bound := range []bool{false, true} {
		t.Run(fmt.Sprintf("bound=%v", bound), func(t *testing.T) {
			f := newGenerationFixture(t)
			if bound {
				storeID := "bound-local-store"
				f.kb.VectorStoreID = &storeID
				f.svc.ownership = generationBoundOwnership{}
				f.svc.retrieveEngine = generationBoundRegistry{RetrieveEngineRegistry: f.svc.retrieveEngine, engine: f.engine}
			}
			f.svc.repo = generationPublisher{
				KnowledgeRepository: f.svc.repo,
				before: func() {
					// Simulate concurrent cleanup wiping staged gen-2 embeddings before commit.
					require.NoError(t, f.db.Exec("DELETE FROM lite_embeddings WHERE is_enabled = 0").Error)
				},
			}
			require.NoError(t, f.svc.processChunks(f.ctx, f.kb, f.k, []types.ParsedChunk{{Content: "missingembed"}}))
			// Old generation-1 remains 100% live and searchable; staged gen-2 chunks were discarded.
			doc := f.checkLive(t, 1, oldBody)
			require.Equal(t, types.ParseStatusFailed, doc.ParseStatus)
			require.Contains(t, doc.ErrorMessage, "staged knowledge embeddings incomplete")
			var stagedCount int64
			require.NoError(t, f.db.Unscoped().Model(&types.Chunk{}).Where("parse_generation = 2").Count(&stagedCount).Error)
			require.Zero(t, stagedCount)
		})
	}
}

type generationBoundOwnership struct{}

func (generationBoundOwnership) StoreOwnedBy(context.Context, string, uint64) (bool, error) {
	return true, nil
}

type generationBoundRegistry struct {
	interfaces.RetrieveEngineRegistry
	engine interfaces.RetrieveEngineService
}

func (r generationBoundRegistry) GetOrLoadByStoreID(context.Context, uint64, string) (interfaces.RetrieveEngineService, error) {
	return r.engine, nil
}

func TestCleanupRetiredGenerationPreservesUnpurgedIDsOnDeleteFailure(t *testing.T) {
	f := newGenerationFixture(t)
	delHook := &failingDeleteIndex{RetrieveEngineService: f.engine.RetrieveEngineService, failNext: true}
	f.engine.RetrieveEngineService = delHook

	var gen1ChunkID string
	live1, err := f.svc.chunkRepo.ListChunksByKnowledgeID(f.ctx, 1, "doc")
	require.NoError(t, err)
	require.Len(t, live1, 1)
	gen1ChunkID = live1[0].ID

	// Gen-2 publishes while DeleteByChunkIDList fails: gen-1 chunk MUST remain
	// soft-deleted (not physically purged) so its ID is recoverable.
	require.NoError(t, f.svc.processChunks(f.ctx, f.kb, f.k, []types.ParsedChunk{{Content: "gen2body"}}))
	var gen1Rows int64
	require.NoError(t, f.db.Unscoped().Model(&types.Chunk{}).Where("id = ? AND deleted_at IS NOT NULL", gen1ChunkID).Count(&gen1Rows).Error)
	require.EqualValues(t, 1, gen1Rows, "soft-deleted retired chunk must stay recoverable when index delete failed")

	// Gen-3 publishes with DeleteByChunkIDList healthy: retries gen-1 AND cleans gen-2,
	// then physically purges superseded rows.
	delHook.failNext = false
	f.k, err = f.svc.repo.GetKnowledgeByID(f.ctx, 1, "doc")
	require.NoError(t, err)
	require.NoError(t, f.svc.processChunks(f.ctx, f.kb, f.k, []types.ParsedChunk{{Content: "gen3body"}}))
	require.Contains(t, delHook.deletedIDs, gen1ChunkID)
	require.NoError(t, f.db.Unscoped().Model(&types.Chunk{}).Where("id = ?", gen1ChunkID).Count(&gen1Rows).Error)
	require.Zero(t, gen1Rows, "gen-1 chunk should be purged once index deletion succeeded")
}

type attemptScopedInspectorStub struct {
	interfaces.TaskInspector
	unscopedCalls int
	scopedCalls   []int
	scopedVers    []int
	onScoped      func(beforeAttempt, maxManualVersion int)
}

func (s *attemptScopedInspectorStub) CancelTasksForKnowledge(context.Context, string) (int, int, error) {
	s.unscopedCalls++
	return 0, 0, nil
}

func (s *attemptScopedInspectorStub) CancelTasksForKnowledgeBeforeAttempt(_ context.Context, _ string, beforeAttempt, maxManualVersion int) (int, int, error) {
	s.scopedCalls = append(s.scopedCalls, beforeAttempt)
	s.scopedVers = append(s.scopedVers, maxManualVersion)
	if s.onScoped != nil {
		s.onScoped(beforeAttempt, maxManualVersion)
	}
	return 0, 0, nil
}

func TestReparseConcurrentDequeuePreservesNewerAttemptTask(t *testing.T) {
	f := newGenerationFixture(t)
	queue := f.manualReparse(t, types.ParseStatusProcessing)

	// Request A claims attempt 1, then before/during dequeue Request B opens
	// attempt 2. Request A must use attempt+version-scoped cancel (1, 1) and
	// exit without enqueueing stale attempt-1 work.
	inspector := &attemptScopedInspectorStub{
		onScoped: func(beforeAttempt, maxManualVersion int) {
			require.Equal(t, 1, beforeAttempt)
			require.Equal(t, 1, maxManualVersion)
			_, n, err := f.svc.tracker().OpenAttempt(f.ctx, f.k.ID, "")
			require.NoError(t, err)
			require.Equal(t, 2, n)
		},
	}
	f.svc.taskInspector = inspector

	_, err := f.svc.ReparseKnowledge(f.ctx, f.k.ID, nil)
	require.NoError(t, err)
	require.Zero(t, inspector.unscopedCalls)
	require.Equal(t, []int{1}, inspector.scopedCalls)
	require.Equal(t, []int{1}, inspector.scopedVers)
	require.Empty(t, queue.tasks, "superseded attempt-1 reparse must not enqueue after attempt 2 opened")
}

func TestCleanupStagedGenerationRetainsChunksWhenEmbeddingDeleteFails(t *testing.T) {
	f := newGenerationFixture(t)
	delHook := &failingDeleteIndex{RetrieveEngineService: f.engine.RetrieveEngineService, failNext: true}
	f.engine.RetrieveEngineService = delHook
	f.engine.after = func() error { return errors.New("partial batch failure") }

	require.NoError(t, f.svc.processChunks(f.ctx, f.kb, f.k, []types.ParsedChunk{{Content: "failedstage"}}))
	// Old gen-1 stays live; staged gen-2 chunk was kept disabled (not dropped)
	// because DeleteByChunkIDList failed, so its UUID remains recoverable.
	f.checkLive(t, 1, oldBody)
	var leftoverIDs []string
	require.NoError(t, f.db.Unscoped().Model(&types.Chunk{}).Where("parse_generation = 2 AND is_enabled = false AND deleted_at IS NULL").Pluck("id", &leftoverIDs).Error)
	require.Len(t, leftoverIDs, 1)

	// Next successful publish collects the leftover staged chunk in RetiredChunkIDs,
	// deletes its embedding, and purges it cleanly.
	f.engine.after = nil
	delHook.failNext = false
	var err error
	f.k, err = f.svc.repo.GetKnowledgeByID(f.ctx, 1, "doc")
	require.NoError(t, err)
	require.NoError(t, f.svc.processChunks(f.ctx, f.kb, f.k, []types.ParsedChunk{{Content: "recoveredgen2"}}))
	require.Contains(t, delHook.deletedIDs, leftoverIDs[0])
	var remaining int64
	require.NoError(t, f.db.Unscoped().Model(&types.Chunk{}).Where("id = ?", leftoverIDs[0]).Count(&remaining).Error)
	require.Zero(t, remaining)
}

func TestPurgeRetiredChunksScopedOnlyToConfirmedIDs(t *testing.T) {
	f := newGenerationFixture(t)
	purger := f.svc.chunkRepo.(retiredChunkPurger)

	// Simulate gen-1 (cleaned) and gen-2 (embedding delete failed, kept for retry)
	// both soft-deleted while gen-3 is live at chunk_index 0.
	delHook := &failingDeleteIndex{RetrieveEngineService: f.engine.RetrieveEngineService, failNext: true}
	f.engine.RetrieveEngineService = delHook
	live1, err := f.svc.chunkRepo.ListChunksByKnowledgeID(f.ctx, 1, "doc")
	require.NoError(t, err)
	gen1ID := live1[0].ID

	require.NoError(t, f.svc.processChunks(f.ctx, f.kb, f.k, []types.ParsedChunk{{Content: "gen2token"}}))
	live2, err := f.svc.chunkRepo.ListChunksByKnowledgeID(f.ctx, 1, "doc")
	require.NoError(t, err)
	gen2ID := live2[0].ID

	f.k, err = f.svc.repo.GetKnowledgeByID(f.ctx, 1, "doc")
	require.NoError(t, err)
	require.NoError(t, f.svc.processChunks(f.ctx, f.kb, f.k, []types.ParsedChunk{{Content: "gen3token"}}))

	// A delayed gen-2 cleanup pass purging ONLY gen1ID must NOT remove gen2ID.
	purged, err := purger.PurgeRetiredChunks(f.ctx, 1, "doc", []string{gen1ID})
	require.NoError(t, err)
	require.EqualValues(t, 1, purged)

	var gen1Count, gen2Count int64
	require.NoError(t, f.db.Unscoped().Model(&types.Chunk{}).Where("id = ?", gen1ID).Count(&gen1Count).Error)
	require.NoError(t, f.db.Unscoped().Model(&types.Chunk{}).Where("id = ?", gen2ID).Count(&gen2Count).Error)
	require.Zero(t, gen1Count)
	require.EqualValues(t, 1, gen2Count, "gen-2 soft-deleted chunk must survive gen-1 scoped purge")
}
