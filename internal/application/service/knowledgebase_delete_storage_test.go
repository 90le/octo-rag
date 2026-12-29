package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"os"
	"sync"
	"testing"

	filesvc "github.com/Tencent/WeKnora/internal/application/service/file"
	"github.com/Tencent/WeKnora/internal/application/service/retriever"
	apperrors "github.com/Tencent/WeKnora/internal/errors"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"github.com/hibiken/asynq"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type multiBackendResolverStub struct {
	backends   map[string]interfaces.FileService
	providers  map[string]string
	resolveErr map[string]error
	calls      []string
}

func (r *multiBackendResolverStub) ResolveBackend(
	_ context.Context, tenant *types.Tenant, backendID, provider string,
) (*types.StorageBackend, error) {
	if err := r.resolveErr[backendID]; err != nil {
		return nil, err
	}
	p := r.providers[backendID]
	if p == "" {
		p = provider
	}
	return &types.StorageBackend{
		ID:       backendID,
		TenantID: tenant.ID,
		Provider: p,
		Status:   types.StorageBackendStatusActive,
	}, nil
}

func (r *multiBackendResolverStub) ResolveFileService(
	_ context.Context, tenant *types.Tenant, backendID, provider, _ string,
) (interfaces.FileService, string, error) {
	r.calls = append(r.calls, fmt.Sprintf("%d|%s|%s", tenant.ID, backendID, provider))
	if err := r.resolveErr[backendID]; err != nil {
		return nil, "", err
	}
	if svc, ok := r.backends[backendID]; ok {
		p := r.providers[backendID]
		if p == "" {
			p = provider
		}
		return svc, p, nil
	}
	return nil, "", fmt.Errorf("storage backend %q not registered", backendID)
}

type failingDeleteWrapper struct {
	interfaces.FileService
	mu        sync.Mutex
	failPaths map[string]error
	deleted   []string
}

func (w *failingDeleteWrapper) DeleteFile(ctx context.Context, filePath string) error {
	w.mu.Lock()
	err := w.failPaths[filePath]
	w.mu.Unlock()
	if err != nil {
		return err
	}
	if delErr := w.FileService.DeleteFile(ctx, filePath); delErr != nil {
		return delErr
	}
	w.mu.Lock()
	w.deleted = append(w.deleted, filePath)
	w.mu.Unlock()
	return nil
}

type panicOnDeleteFileService struct{}

func (panicOnDeleteFileService) CheckConnectivity(context.Context) error { return nil }

func (panicOnDeleteFileService) SaveFile(context.Context, *multipart.FileHeader, uint64, string) (string, error) {
	return "", nil
}

func (panicOnDeleteFileService) SaveBytes(context.Context, []byte, uint64, string, bool) (string, error) {
	return "", nil
}

func (panicOnDeleteFileService) GetFile(context.Context, string) (io.ReadCloser, error) {
	return nil, os.ErrNotExist
}

func (panicOnDeleteFileService) GetFileURL(context.Context, string) (string, error) { return "", nil }

func (panicOnDeleteFileService) DeleteFile(_ context.Context, p string) error {
	return fmt.Errorf("unexpected global DeleteFile(%q)", p)
}

func (panicOnDeleteFileService) CopyFile(context.Context, string, uint64, string) (string, error) {
	return "", nil
}

type kbDeleteTenantRepoStub struct {
	interfaces.TenantRepository
	tenants     map[uint64]*types.Tenant
	adjustCalls []int64
	getErrByID  map[uint64]error
}

func (r *kbDeleteTenantRepoStub) GetTenantByID(_ context.Context, id uint64) (*types.Tenant, error) {
	if err := r.getErrByID[id]; err != nil {
		return nil, err
	}
	return r.tenants[id], nil
}

func (r *kbDeleteTenantRepoStub) AdjustStorageUsed(_ context.Context, _ uint64, delta int64) error {
	r.adjustCalls = append(r.adjustCalls, delta)
	return nil
}

type kbDeleteStatefulChunkRepo struct {
	interfaces.ChunkRepository
	imageInfos  []interfaces.ChunkImageInfo
	deleteCalls int
}

func (r *kbDeleteStatefulChunkRepo) ListImageInfoByKnowledgeIDs(
	context.Context, uint64, []string,
) ([]interfaces.ChunkImageInfo, error) {
	return r.imageInfos, nil
}

func (r *kbDeleteStatefulChunkRepo) DeleteChunksByKnowledgeID(context.Context, uint64, string) error {
	r.deleteCalls++
	return nil
}

type kbDeletePayloadEnqueuer struct {
	interfaces.TaskEnqueuer
	tasks []*asynq.Task
}

func (e *kbDeletePayloadEnqueuer) Enqueue(task *asynq.Task, _ ...asynq.Option) (*asynq.TaskInfo, error) {
	e.tasks = append(e.tasks, task)
	return &asynq.TaskInfo{ID: "task-kb-del"}, nil
}

type kbDeleteSingleKBRepo struct {
	interfaces.KnowledgeBaseRepository
	kb      *types.KnowledgeBase
	deleted []string
}

func (r *kbDeleteSingleKBRepo) GetKnowledgeBaseByID(context.Context, string) (*types.KnowledgeBase, error) {
	return r.kb, nil
}

func (r *kbDeleteSingleKBRepo) DeleteKnowledgeBase(_ context.Context, id string) error {
	r.deleted = append(r.deleted, id)
	return nil
}

func TestDeleteKnowledgeBaseSnapshotsStorageBindingIntoPayload(t *testing.T) {
	backendID := "backend-s3-dedicated"
	kb := &types.KnowledgeBase{
		ID:                    "kb-s3",
		TenantID:              7,
		Name:                  "S3 KB",
		StorageBackendID:      &backendID,
		StorageProviderConfig: &types.StorageProviderConfig{Provider: "s3"},
	}
	enqueuer := &kbDeletePayloadEnqueuer{}
	svc := &knowledgeBaseService{
		repo:        &kbDeleteSingleKBRepo{kb: kb},
		asynqClient: enqueuer,
	}

	ctx := context.WithValue(context.Background(), types.TenantIDContextKey, uint64(7))
	ctx = context.WithValue(ctx, types.TenantInfoContextKey, &types.Tenant{ID: 7})
	require.NoError(t, svc.DeleteKnowledgeBase(ctx, kb.ID))
	require.Len(t, enqueuer.tasks, 1)

	var payload types.KBDeletePayload
	require.NoError(t, json.Unmarshal(enqueuer.tasks[0].Payload(), &payload))
	require.NotNil(t, payload.StorageBackendID)
	assert.Equal(t, backendID, *payload.StorageBackendID)
	assert.Equal(t, "s3", payload.StorageProvider)
}

func TestProcessKBDeleteUsesBoundStorageBackendAndPerResourceBackend(t *testing.T) {
	const (
		tenantID = uint64(7)
		kbID     = "kb-bound-a"
		backendA = "backend-a"
		backendB = "backend-b"
	)
	ctx := context.Background()
	catalog, _ := newResourceCatalogForTest(t)

	localA := filesvc.NewLocalFileService(t.TempDir(), "")
	scopedA := filesvc.NewBackendScopedFileService(backendA, localA)
	svcA := filesvc.NewResourceCatalogFileService(scopedA, catalog)

	localB := filesvc.NewLocalFileService(t.TempDir(), "")
	scopedB := filesvc.NewBackendScopedFileService(backendB, localB)
	svcB := filesvc.NewResourceCatalogFileService(scopedB, catalog)

	// 1. Source document file stored on KB's bound backend A (via catalog).
	sourceRef, err := svcA.SaveBytes(ctx, []byte("pdf-bytes-中文"), tenantID, "doc.pdf", false)
	require.NoError(t, err)
	require.NoError(t, catalog.Bind(
		ctx, sourceRef, types.ResourceOwnerKnowledge, "kn-1", types.ResourceRelationSourceFile,
	))

	// 2. Extracted image stored on KB's bound backend A.
	imgARef, err := svcA.SaveBytes(ctx, []byte("\x89PNG\r\n\x1a\nimg-a"), tenantID, "a.png", false)
	require.NoError(t, err)
	require.NoError(t, catalog.Bind(
		ctx, imgARef, types.ResourceOwnerKnowledge, "kn-1", types.ResourceRelationExtractedImage,
	))

	// 3. Markdown-only attachment stored on backend B (exclusively owned by kn-1).
	imgBOnlyRef, err := svcB.SaveBytes(ctx, []byte("\x89PNG\r\n\x1a\nimg-b-only"), tenantID, "b1.png", false)
	require.NoError(t, err)
	require.NoError(t, catalog.Bind(
		ctx, imgBOnlyRef, types.ResourceOwnerKnowledge, "kn-1", types.ResourceRelationAttachment,
	))

	// 4. Shared resource on backend B ALSO claimed by another KB's document — must survive!
	imgBSharedRef, err := svcB.SaveBytes(ctx, []byte("\x89PNG\r\n\x1a\nimg-b-shared"), tenantID, "b2.png", false)
	require.NoError(t, err)
	require.NoError(t, catalog.Bind(
		ctx, imgBSharedRef, types.ResourceOwnerKnowledge, "kn-1", types.ResourceRelationAttachment,
	))
	require.NoError(t, catalog.Bind(
		ctx, imgBSharedRef, types.ResourceOwnerKnowledge, "other-kn", types.ResourceRelationAttachment,
	))

	// 5. Legacy backend-scoped path without catalog handle on backend A.
	legacyPath, err := scopedA.SaveBytes(ctx, []byte("legacy-doc"), tenantID, "legacy.txt", false)
	require.NoError(t, err)

	resolver := &multiBackendResolverStub{
		backends:  map[string]interfaces.FileService{backendA: svcA, backendB: svcB},
		providers: map[string]string{backendA: "local", backendB: "local"},
	}
	tenantRepo := &kbDeleteTenantRepoStub{
		tenants: map[uint64]*types.Tenant{tenantID: {ID: tenantID}},
	}
	kgRepo := &kbDeleteTrackingKnowledgeRepo{
		populatedKBKnowledgeRepo: populatedKBKnowledgeRepo{
			items: []*types.Knowledge{
				{ID: "kn-1", KnowledgeBaseID: kbID, EmbeddingModelID: "m1", FilePath: sourceRef, StorageSize: 100},
				{ID: "kn-2", KnowledgeBaseID: kbID, EmbeddingModelID: "m1", FilePath: legacyPath, StorageSize: 50},
			},
		},
	}
	chunkRepo := &kbDeleteStatefulChunkRepo{
		imageInfos: []interfaces.ChunkImageInfo{
			{KnowledgeID: "kn-1", ImageInfo: mustImageInfoJSON(t, []types.ImageInfo{{URL: imgARef}})},
		},
	}

	svc := &knowledgeBaseService{
		kgRepo:          kgRepo,
		chunkRepo:       chunkRepo,
		modelService:    kbCleanupModelService{},
		tenantRepo:      tenantRepo,
		fileSvc:         panicOnDeleteFileService{}, // global default MUST NOT be touched
		storageResolver: resolver,
		resourceCatalog: catalog,
	}

	backendPtr := backendA
	rawPayload, err := json.Marshal(types.KBDeletePayload{
		TenantID:         tenantID,
		KnowledgeBaseID:  kbID,
		StorageBackendID: &backendPtr,
		StorageProvider:  "local",
	})
	require.NoError(t, err)

	require.NoError(t, svc.ProcessKBDelete(ctx, asynq.NewTask(types.TypeKBDelete, rawPayload)))

	// Exclusive objects on both backend A and backend B must be physically deleted.
	_, err = svcA.GetFile(ctx, sourceRef)
	assert.Error(t, err, "source file on backend A must be removed")
	_, err = svcA.GetFile(ctx, imgARef)
	assert.Error(t, err, "extracted image on backend A must be removed")
	_, err = scopedA.GetFile(ctx, legacyPath)
	assert.Error(t, err, "legacy backend-scoped file on backend A must be removed")
	_, err = svcB.GetFile(ctx, imgBOnlyRef)
	assert.Error(t, err, "exclusive resource on backend B must be removed")

	// Shared object claimed by another KB must remain readable.
	rc, err := svcB.GetFile(ctx, imgBSharedRef)
	require.NoError(t, err, "shared resource still claimed by other-kn must survive")
	_ = rc.Close()

	assert.Equal(t, 1, kgRepo.deleteCalls)
	assert.Equal(t, 2, chunkRepo.deleteCalls)
	assert.Equal(t, []int64{-150}, tenantRepo.adjustCalls)
}

func TestProcessKBDeleteRetriesOnStorageErrorWithoutLeakingOrDoubleQuota(t *testing.T) {
	const (
		tenantID = uint64(9)
		kbID     = "kb-retry"
		backendA = "backend-retry"
	)
	ctx := context.Background()
	catalog, _ := newResourceCatalogForTest(t)

	localA := filesvc.NewLocalFileService(t.TempDir(), "")
	scopedA := filesvc.NewBackendScopedFileService(backendA, localA)
	baseSvcA := filesvc.NewResourceCatalogFileService(scopedA, catalog)

	file1, err := baseSvcA.SaveBytes(ctx, []byte("file-1"), tenantID, "f1.pdf", false)
	require.NoError(t, err)
	require.NoError(t, catalog.Bind(ctx, file1, types.ResourceOwnerKnowledge, "kn-1", types.ResourceRelationSourceFile))

	file2, err := baseSvcA.SaveBytes(ctx, []byte("file-2"), tenantID, "f2.pdf", false)
	require.NoError(t, err)
	require.NoError(t, catalog.Bind(ctx, file2, types.ResourceOwnerKnowledge, "kn-2", types.ResourceRelationSourceFile))

	mdImg, err := baseSvcA.SaveBytes(ctx, []byte("\x89PNG\r\n\x1a\nmd-only"), tenantID, "md.png", false)
	require.NoError(t, err)
	require.NoError(t, catalog.Bind(ctx, mdImg, types.ResourceOwnerKnowledge, "kn-1", types.ResourceRelationAttachment))

	transientErr := errors.New("s3 503 service unavailable")
	flakySvcA := &failingDeleteWrapper{
		FileService: baseSvcA,
		failPaths: map[string]error{
			file2: transientErr,
			mdImg: transientErr,
		},
	}

	resolver := &multiBackendResolverStub{
		backends:  map[string]interfaces.FileService{backendA: flakySvcA},
		providers: map[string]string{backendA: "local"},
	}
	tenantRepo := &kbDeleteTenantRepoStub{
		tenants: map[uint64]*types.Tenant{tenantID: {ID: tenantID}},
	}
	kgRepo := &kbDeleteTrackingKnowledgeRepo{
		populatedKBKnowledgeRepo: populatedKBKnowledgeRepo{
			items: []*types.Knowledge{
				{ID: "kn-1", KnowledgeBaseID: kbID, EmbeddingModelID: "m1", FilePath: file1, StorageSize: 200},
				{ID: "kn-2", KnowledgeBaseID: kbID, EmbeddingModelID: "m1", FilePath: file2, StorageSize: 300},
			},
		},
	}
	chunkRepo := &kbDeleteStatefulChunkRepo{}

	svc := &knowledgeBaseService{
		kgRepo:          kgRepo,
		chunkRepo:       chunkRepo,
		modelService:    kbCleanupModelService{},
		tenantRepo:      tenantRepo,
		fileSvc:         panicOnDeleteFileService{},
		storageResolver: resolver,
		resourceCatalog: catalog,
	}

	backendPtr := backendA
	rawPayload, err := json.Marshal(types.KBDeletePayload{
		TenantID:         tenantID,
		KnowledgeBaseID:  kbID,
		StorageBackendID: &backendPtr,
		StorageProvider:  "local",
	})
	require.NoError(t, err)
	task := asynq.NewTask(types.TypeKBDelete, rawPayload)

	// Attempt 1: file2 and mdImg fail transiently -> task must fail for retry,
	// leaving DB rows, chunks, and tenant StorageUsed untouched.
	err = svc.ProcessKBDelete(ctx, task)
	require.ErrorIs(t, err, transientErr)
	assert.Equal(t, 0, kgRepo.deleteCalls, "knowledge rows must survive until storage cleanup succeeds")
	assert.Equal(t, 0, chunkRepo.deleteCalls, "chunks must survive until storage cleanup succeeds")
	assert.Empty(t, tenantRepo.adjustCalls, "tenant storage quota must not be decremented on failed attempt")

	// file1 was already deleted on attempt 1; mdImg binding must have been
	// restored so attempt 2 still rediscovers it via ListReferencesByOwner.
	_, err = baseSvcA.GetFile(ctx, file1)
	assert.Error(t, err)
	refs, err := catalog.ListReferencesByOwner(ctx, types.ResourceOwnerKnowledge, "kn-1")
	require.NoError(t, err)
	assert.Contains(t, refs, mdImg)

	// Attempt 2: storage recovers -> file1 skipped idempotently, file2 & mdImg
	// deleted cleanly, DB rows removed, and StorageUsed decremented exactly once.
	flakySvcA.mu.Lock()
	flakySvcA.failPaths = map[string]error{}
	flakySvcA.mu.Unlock()

	require.NoError(t, svc.ProcessKBDelete(ctx, task))
	_, err = baseSvcA.GetFile(ctx, file2)
	assert.Error(t, err, "file2 must be deleted on retry")
	_, err = baseSvcA.GetFile(ctx, mdImg)
	assert.Error(t, err, "markdown-only attachment must be deleted on retry")
	assert.Equal(t, 1, kgRepo.deleteCalls)
	assert.Equal(t, 2, chunkRepo.deleteCalls)
	assert.Equal(t, []int64{-500}, tenantRepo.adjustCalls)
}

func TestProcessKBDeleteFailsRetryablyWhenBoundBackendUnavailable(t *testing.T) {
	const (
		tenantID = uint64(11)
		kbID     = "kb-down"
		backendA = "backend-down"
	)
	backendErr := errors.New("storage backend is not active")
	resolver := &multiBackendResolverStub{
		resolveErr: map[string]error{backendA: backendErr},
	}
	tenantRepo := &kbDeleteTenantRepoStub{
		tenants: map[uint64]*types.Tenant{tenantID: {ID: tenantID}},
	}
	kgRepo := &kbDeleteTrackingKnowledgeRepo{
		populatedKBKnowledgeRepo: populatedKBKnowledgeRepo{
			items: []*types.Knowledge{
				{ID: "kn-1", KnowledgeBaseID: kbID, EmbeddingModelID: "m1", FilePath: "s3://bucket/11/kn-1/a.pdf"},
			},
		},
	}
	svc := &knowledgeBaseService{
		kgRepo:          kgRepo,
		chunkRepo:       &kbDeleteStatefulChunkRepo{},
		modelService:    kbCleanupModelService{},
		tenantRepo:      tenantRepo,
		fileSvc:         panicOnDeleteFileService{},
		storageResolver: resolver,
	}

	backendPtr := backendA
	rawPayload, err := json.Marshal(types.KBDeletePayload{
		TenantID:         tenantID,
		KnowledgeBaseID:  kbID,
		StorageBackendID: &backendPtr,
		StorageProvider:  "s3",
	})
	require.NoError(t, err)

	err = svc.ProcessKBDelete(context.Background(), asynq.NewTask(types.TypeKBDelete, rawPayload))
	require.ErrorIs(t, err, backendErr)
	assert.Equal(t, 0, kgRepo.deleteCalls, "must not fall back to global fileSvc or delete DB rows")
}

func TestProcessKBDeletePreservesSharedSourceFile(t *testing.T) {
	const (
		tenantID = uint64(12)
		kbID     = "kb-shared-src"
		backendA = "backend-shared"
	)
	ctx := context.Background()
	catalog, _ := newResourceCatalogForTest(t)
	localA := filesvc.NewLocalFileService(t.TempDir(), "")
	svcA := filesvc.NewResourceCatalogFileService(filesvc.NewBackendScopedFileService(backendA, localA), catalog)

	sharedSource, err := svcA.SaveBytes(ctx, []byte("\x89PNG\r\n\x1a\nshared-src"), tenantID, "photo.png", false)
	require.NoError(t, err)
	require.NoError(t, catalog.Bind(
		ctx, sharedSource, types.ResourceOwnerKnowledge, "kn-1", types.ResourceRelationSourceFile,
	))
	require.NoError(t, catalog.Bind(
		ctx, sharedSource, types.ResourceOwnerKnowledge, "other-kn", types.ResourceRelationSourceFile,
	))

	resolver := &multiBackendResolverStub{
		backends:  map[string]interfaces.FileService{backendA: svcA},
		providers: map[string]string{backendA: "local"},
	}
	svc := &knowledgeBaseService{
		kgRepo: &kbDeleteTrackingKnowledgeRepo{
			populatedKBKnowledgeRepo: populatedKBKnowledgeRepo{
				items: []*types.Knowledge{
					{ID: "kn-1", KnowledgeBaseID: kbID, EmbeddingModelID: "m1", FilePath: sharedSource},
				},
			},
		},
		chunkRepo:       &kbDeleteStatefulChunkRepo{},
		modelService:    kbCleanupModelService{},
		tenantRepo:      &kbDeleteTenantRepoStub{tenants: map[uint64]*types.Tenant{tenantID: {ID: tenantID}}},
		fileSvc:         panicOnDeleteFileService{},
		storageResolver: resolver,
		resourceCatalog: catalog,
	}

	backendPtr := backendA
	rawPayload, err := json.Marshal(types.KBDeletePayload{
		TenantID:         tenantID,
		KnowledgeBaseID:  kbID,
		StorageBackendID: &backendPtr,
		StorageProvider:  "local",
	})
	require.NoError(t, err)
	require.NoError(t, svc.ProcessKBDelete(ctx, asynq.NewTask(types.TypeKBDelete, rawPayload)))

	rc, err := svcA.GetFile(ctx, sharedSource)
	require.NoError(t, err, "source file still claimed by other-kn must remain readable")
	_ = rc.Close()
}

func TestProcessKBDeleteSkipsExternalHTTPImageURLs(t *testing.T) {
	const (
		tenantID = uint64(13)
		kbID     = "kb-ext-img"
		backendA = "backend-cloud"
	)
	strictCloud := &failingDeleteWrapper{
		FileService: panicOnDeleteFileService{},
		failPaths: map[string]error{
			"https://cdn.example.com/chart.png": errors.New("invalid s3 file path"),
		},
	}
	resolver := &multiBackendResolverStub{
		backends:  map[string]interfaces.FileService{backendA: strictCloud},
		providers: map[string]string{backendA: "s3"},
	}
	kgRepo := &kbDeleteTrackingKnowledgeRepo{
		populatedKBKnowledgeRepo: populatedKBKnowledgeRepo{
			items: []*types.Knowledge{{ID: "kn-1", KnowledgeBaseID: kbID, EmbeddingModelID: "m1"}},
		},
	}
	chunkRepo := &kbDeleteStatefulChunkRepo{
		imageInfos: []interfaces.ChunkImageInfo{
			{
				KnowledgeID: "kn-1",
				ImageInfo: mustImageInfoJSON(t, []types.ImageInfo{
					{URL: "https://cdn.example.com/chart.png"},
				}),
			},
		},
	}
	svc := &knowledgeBaseService{
		kgRepo:          kgRepo,
		chunkRepo:       chunkRepo,
		modelService:    kbCleanupModelService{},
		tenantRepo:      &kbDeleteTenantRepoStub{tenants: map[uint64]*types.Tenant{tenantID: {ID: tenantID}}},
		storageResolver: resolver,
	}
	backendPtr := backendA
	rawPayload, err := json.Marshal(types.KBDeletePayload{
		TenantID:         tenantID,
		KnowledgeBaseID:  kbID,
		StorageBackendID: &backendPtr,
		StorageProvider:  "s3",
	})
	require.NoError(t, err)
	require.NoError(t, svc.ProcessKBDelete(context.Background(), asynq.NewTask(types.TypeKBDelete, rawPayload)))
	assert.Equal(t, 1, kgRepo.deleteCalls)
}

func TestProcessKBDeleteRetriesWhenImageDiscoveryFails(t *testing.T) {
	listErr := errors.New("db connection reset")
	chunkRepo := &kbDeleteFailingChunkRepo{listErr: listErr}
	kgRepo := &kbDeleteTrackingKnowledgeRepo{
		populatedKBKnowledgeRepo: populatedKBKnowledgeRepo{
			items: []*types.Knowledge{{ID: "kn-1", KnowledgeBaseID: "kb-img-err", EmbeddingModelID: "m1"}},
		},
	}
	svc := &knowledgeBaseService{
		kgRepo:       kgRepo,
		chunkRepo:    chunkRepo,
		modelService: kbCleanupModelService{},
	}
	err := svc.ProcessKBDelete(context.Background(), kbDeletePayload(t, "kb-img-err", 1))
	require.ErrorIs(t, err, listErr)
	assert.Equal(t, 0, kgRepo.deleteCalls, "must not delete knowledge rows when image discovery failed")
}

type kbDeleteFailingChunkRepo struct {
	interfaces.ChunkRepository
	listErr error
}

func (r *kbDeleteFailingChunkRepo) ListImageInfoByKnowledgeIDs(
	context.Context, uint64, []string,
) ([]interfaces.ChunkImageInfo, error) {
	return nil, r.listErr
}

func TestDeleteKnowledgePreservesSharedSourceFile(t *testing.T) {
	f := newDocumentWriteFixture(t)
	catalog, _ := newResourceCatalogForTest(t)
	physical := filesvc.NewLocalFileService(t.TempDir(), "")
	f.svc.resourceCatalog = catalog
	f.svc.fileSvc = filesvc.NewResourceCatalogFileService(physical, catalog)

	sharedSource, err := f.svc.fileSvc.SaveBytes(f.ctx, []byte("\x89PNG\r\n\x1a\nshared-doc"), 7, "doc.png", false)
	require.NoError(t, err)
	require.NoError(t, catalog.Bind(
		f.ctx, sharedSource, types.ResourceOwnerKnowledge, "doc", types.ResourceRelationSourceFile,
	))
	require.NoError(t, catalog.Bind(
		f.ctx, sharedSource, types.ResourceOwnerKnowledge, "other-doc", types.ResourceRelationSourceFile,
	))
	require.NoError(t, f.db.Model(&types.Knowledge{}).Where("id = ?", "doc").Update("file_path", sharedSource).Error)

	require.NoError(t, f.svc.DeleteKnowledge(f.ctx, "doc"))
	rc, err := f.svc.fileSvc.GetFile(f.ctx, sharedSource)
	require.NoError(t, err, "shared source file still claimed by other-doc must survive DeleteKnowledge")
	_ = rc.Close()
}

type deletionIndex struct {
	interfaces.RetrieveEngineService
	kind    types.RetrieverEngineType
	deleted []string
}

// EngineType reports the backend being cleaned.
func (d *deletionIndex) EngineType() types.RetrieverEngineType { return d.kind }

// Support reports the capabilities used by the bound composite.
func (d *deletionIndex) Support() []types.RetrieverType {
	return []types.RetrieverType{types.VectorRetrieverType}
}

// DeleteByKnowledgeIDList records index cleanup for the bound store.
func (d *deletionIndex) DeleteByKnowledgeIDList(_ context.Context, ids []string, _ int, _ string) error {
	d.deleted = append(d.deleted, ids...)
	return nil
}

func TestDeleteKnowledgeBaseChecksBindingsBeforeSoftDelete(t *testing.T) {
	for _, tc := range []struct {
		name, provider, backendProvider string
		engine                          types.RetrieverEngineType
		backendErr                      error
		blocked                         bool
	}{
		{name: "legacy COS", provider: "cos", blocked: true},
		{name: "legacy OSS", provider: "oss", blocked: true},
		{name: "retired instance", backendProvider: "minio", blocked: true},
		{name: "resolver rejected", backendErr: fmt.Errorf("%w: oss", errUnsupportedStorageProvider), blocked: true},
		{name: "retired vector store", provider: "local", engine: types.QdrantRetrieverEngineType, blocked: true},
		{name: "local postgres", provider: "local", backendProvider: "local", engine: types.PostgresRetrieverEngineType},
		{name: "s3 milvus", provider: "s3", backendProvider: "s3", engine: types.MilvusRetrieverEngineType, blocked: true},
		{name: "s3 postgres", provider: "s3", backendProvider: "s3", engine: types.PostgresRetrieverEngineType},
	} {
		t.Run(tc.name, func(t *testing.T) {
			kb := &types.KnowledgeBase{ID: "kb", TenantID: 7}
			kb.SetStorageProvider(tc.provider)
			instances := &multiBackendResolverStub{}
			if tc.backendProvider != "" || tc.backendErr != nil {
				id := "storage"
				kb.StorageBackendID = &id
				instances.providers = map[string]string{id: tc.backendProvider}
				instances.resolveErr = map[string]error{id: tc.backendErr}
			}
			stores := &mockVectorStoreRepo{}
			if tc.engine != "" {
				id := "vector"
				kb.VectorStoreID = &id
				stores.stores = []*types.VectorStore{{ID: id, TenantID: 7, EngineType: tc.engine}}
			}
			repo := &kbDeleteSingleKBRepo{kb: kb}
			queue := &kbDeletePayloadEnqueuer{}
			files := &kbFilesStub{}
			instances.backends = map[string]interfaces.FileService{"storage": files}
			index := &deletionIndex{kind: tc.engine}
			chunks := &kbDeleteStatefulChunkRepo{}
			tenants := &kbDeleteTenantRepoStub{tenants: map[uint64]*types.Tenant{7: {ID: 7}}}
			path := types.BuildStorageBackendPath("storage", tc.provider+"://bucket/7/doc.txt")
			docs := &kbDeleteTrackingKnowledgeRepo{populatedKBKnowledgeRepo: populatedKBKnowledgeRepo{
				items: []*types.Knowledge{{ID: "doc", KnowledgeBaseID: kb.ID, TenantID: 7, EmbeddingModelID: "m1", StorageSize: 42, FilePath: path}},
			}}
			svc := &knowledgeBaseService{
				repo: repo, asynqClient: queue, storageResolver: instances, vectorStoreRepo: stores,
				ownership:      retriever.NewVectorStoreRepoOwnership(stores),
				retrieveEngine: &fakeFanoutRegistry{byStore: map[string]interfaces.RetrieveEngineService{"vector": index}},
				kgRepo:         docs, chunkRepo: chunks, tenantRepo: tenants, modelService: kbCleanupModelService{}, fileSvc: panicOnDeleteFileService{},
			}
			err := svc.DeleteKnowledgeBase(ctxWithTenantStorage(7, "local"), kb.ID)
			if tc.blocked {
				var appErr *apperrors.AppError
				require.ErrorAs(t, err, &appErr)
				require.Equal(t, 400, appErr.HTTPCode)
				require.ErrorContains(t, err, "migrate or clear")
				require.Empty(t, repo.deleted)
				require.Empty(t, queue.tasks)
				return
			}
			require.NoError(t, err)
			require.Equal(t, []string{kb.ID}, repo.deleted)
			require.Len(t, queue.tasks, 1)
			var payload types.KBDeletePayload
			require.NoError(t, json.Unmarshal(queue.tasks[0].Payload(), &payload))
			require.Equal(t, kb.VectorStoreID, payload.VectorStoreID)
			require.Equal(t, kb.StorageBackendID, payload.StorageBackendID)
			require.Equal(t, tc.provider, payload.StorageProvider)
			require.NoError(t, svc.ProcessKBDelete(t.Context(), queue.tasks[0]))
			require.Equal(t, []string{"doc"}, index.deleted)
			require.Equal(t, []string{path}, files.calls)
			require.Equal(t, 1, chunks.deleteCalls)
			require.Equal(t, 1, docs.deleteCalls)
			require.Equal(t, []int64{-42}, tenants.adjustCalls)
		})
	}
}

type unboundDeleteDocuments struct {
	emptyKBKnowledgeRepo
	count int64
	err   error
}

// CountAllKnowledgeByKnowledgeBaseID includes documents already being deleted.
func (r unboundDeleteDocuments) CountAllKnowledgeByKnowledgeBaseID(_ context.Context, tenantID uint64, id string) (int64, error) {
	if tenantID != 7 || id != "kb" {
		return 0, errors.New("wrong knowledge base scope")
	}
	return r.count, r.err
}

func TestDeleteKnowledgeBaseUnboundWithoutEngines(t *testing.T) {
	t.Setenv("RETRIEVE_DRIVER", "")
	emptyID := ""
	countErr := errors.New("count unavailable")
	for _, tc := range []struct {
		name     string
		vectorID *string
		count    int64
		err      error
	}{
		{"documents", nil, 1, nil},
		{"empty string binding with documents", &emptyID, 1, nil},
		{"cannot establish emptiness", nil, 0, countErr},
		{"empty", nil, 0, nil},
		{"empty string binding without documents", &emptyID, 0, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			repo := &kbDeleteSingleKBRepo{kb: &types.KnowledgeBase{ID: "kb", TenantID: 7, VectorStoreID: tc.vectorID}}
			queue := &kbDeletePayloadEnqueuer{}
			svc := &knowledgeBaseService{repo: repo, kgRepo: unboundDeleteDocuments{count: tc.count, err: tc.err}, retrieveEngine: &fakeFanoutRegistry{}, asynqClient: queue}
			ctx := ctxWithTenant(7)
			if tc.vectorID != nil {
				ctx = ctxWithTenantStorage(7, "local")
			}
			err := svc.DeleteKnowledgeBase(ctx, "kb")
			if tc.count > 0 || tc.err != nil {
				if tc.err != nil {
					require.ErrorIs(t, err, tc.err)
				} else {
					var appErr *apperrors.AppError
					require.ErrorAs(t, err, &appErr)
					require.Equal(t, 400, appErr.HTTPCode)
					require.ErrorContains(t, err, "retrieval engine")
				}
				require.Empty(t, repo.deleted)
				require.Empty(t, queue.tasks)
				return
			}
			require.NoError(t, err)
			require.Equal(t, []string{"kb"}, repo.deleted)
			require.Len(t, queue.tasks, 1)
			var payload types.KBDeletePayload
			require.NoError(t, json.Unmarshal(queue.tasks[0].Payload(), &payload))
			require.Empty(t, payload.EffectiveEngines)
			finalizer := &kbFinalizerStub{plan: &interfaces.KBDeletionPlan{}}
			svc.repo = finalizer
			require.NoError(t, svc.ProcessKBDelete(t.Context(), queue.tasks[0]))
			require.Equal(t, 1, finalizer.finalized)
		})
	}
}

func TestDeleteKnowledgeBaseUnboundRetiredTenantEngines(t *testing.T) {
	t.Setenv("RETRIEVE_DRIVER", "postgres")
	emptyID := ""
	milvus := types.RetrieverEngineParams{RetrieverType: types.VectorRetrieverType, RetrieverEngineType: types.MilvusRetrieverEngineType}
	postgres := types.RetrieverEngineParams{RetrieverType: types.KeywordsRetrieverType, RetrieverEngineType: types.PostgresRetrieverEngineType}
	for _, tc := range []struct {
		name     string
		vectorID *string
		count    int64
		engines  []types.RetrieverEngineParams
	}{
		{"retired only", nil, 1, []types.RetrieverEngineParams{milvus}},
		{"mixed with empty binding", &emptyID, 1, []types.RetrieverEngineParams{postgres, milvus}},
		{"no documents", nil, 0, []types.RetrieverEngineParams{milvus}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.WithValue(ctxWithTenant(7), types.TenantInfoContextKey, &types.Tenant{
				ID: 7, RetrieverEngines: types.RetrieverEngines{Engines: tc.engines},
			})
			repo := &kbDeleteSingleKBRepo{kb: &types.KnowledgeBase{ID: "kb", TenantID: 7, VectorStoreID: tc.vectorID}}
			queue := &kbDeletePayloadEnqueuer{}
			svc := &knowledgeBaseService{
				repo: repo, kgRepo: unboundDeleteDocuments{count: tc.count},
				retrieveEngine: &fakeFanoutRegistry{}, asynqClient: queue,
			}
			err := svc.DeleteKnowledgeBase(ctx, "kb")
			if tc.count == 0 {
				require.NoError(t, err)
				require.Equal(t, []string{"kb"}, repo.deleted)
				require.Len(t, queue.tasks, 1)
				return
			}
			var appErr *apperrors.AppError
			require.ErrorAs(t, err, &appErr)
			require.Equal(t, 400, appErr.HTTPCode)
			require.ErrorContains(t, err, "migrate or clear")
			require.Empty(t, repo.deleted)
			require.Empty(t, queue.tasks)
		})
	}
}

func TestDeleteKnowledgeBaseSnapshotsEffectiveEngines(t *testing.T) {
	for _, tenantOverride := range []bool{false, true} {
		t.Setenv("RETRIEVE_DRIVER", "postgres")
		ctx := ctxWithTenant(7)
		want := types.GetDefaultRetrieverEngines()
		require.Len(t, want, 2)
		if tenantOverride {
			want = []types.RetrieverEngineParams{{
				RetrieverType:       types.KeywordsRetrieverType,
				RetrieverEngineType: types.PostgresRetrieverEngineType,
			}}
			ctx = context.WithValue(ctx, types.TenantInfoContextKey, &types.Tenant{ID: 7, RetrieverEngines: types.RetrieverEngines{Engines: want}})
		}
		queue := &kbDeletePayloadEnqueuer{}
		repo := &kbDeleteSingleKBRepo{kb: &types.KnowledgeBase{ID: "kb", TenantID: 7}}
		svc := &knowledgeBaseService{repo: repo, kgRepo: unboundDeleteDocuments{count: 1}, retrieveEngine: &fakeFanoutRegistry{}, asynqClient: queue}
		require.NoError(t, svc.DeleteKnowledgeBase(ctx, "kb"))
		require.Len(t, queue.tasks, 1)
		var payload types.KBDeletePayload
		require.NoError(t, json.Unmarshal(queue.tasks[0].Payload(), &payload))
		require.NotEmpty(t, want)
		require.Equal(t, want, payload.EffectiveEngines)
	}
}

func TestCreateKnowledgeBaseInheritedEngines(t *testing.T) {
	t.Setenv("RETRIEVE_DRIVER", "postgres")
	for _, tc := range []struct {
		name           string
		engine         types.RetrieverEngineType
		strategy       types.IndexingStrategy
		bound, blocked bool
	}{
		{"default retired", types.MilvusRetrieverEngineType, types.IndexingStrategy{}, false, true},
		{"keyword retired", types.MilvusRetrieverEngineType, types.IndexingStrategy{KeywordEnabled: true}, false, true},
		{"active", types.PostgresRetrieverEngineType, types.IndexingStrategy{VectorEnabled: true}, false, false},
		{"explicit store", types.MilvusRetrieverEngineType, types.IndexingStrategy{}, true, false},
		{"wiki only", types.MilvusRetrieverEngineType, types.IndexingStrategy{WikiEnabled: true}, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			repo := newFakeKBRepo()
			id := validKBStoreUUID
			svc := newPR3KBService(repo, &fakeRegistry{registered: map[string]struct{}{id: {}}},
				&fakeOwnership{owned: map[string]uint64{id: 1}})
			ctx := types.WithTenantScope(t.Context(), 1, &types.Tenant{
				ID: 1, RetrieverEngines: types.RetrieverEngines{Engines: []types.RetrieverEngineParams{
					{RetrieverEngineType: tc.engine, RetrieverType: types.VectorRetrieverType},
				}},
			}, "")
			kb := &types.KnowledgeBase{Name: "test", IndexingStrategy: tc.strategy}
			if tc.bound {
				kb.VectorStoreID = &id
			}
			created, err := svc.CreateKnowledgeBase(ctx, kb)
			if tc.blocked {
				requireRetiredBindingError(t, err)
				require.Nil(t, created)
				require.Empty(t, repo.rows)
				return
			}
			require.NoError(t, err)
			require.Len(t, repo.rows, 1)
		})
	}
}

func TestCopyKnowledgeBaseRejectsRetiredBindings(t *testing.T) {
	checkRetiredCopyBindings(t, false)
}

func TestDuplicateKnowledgeBaseRejectsRetiredBindings(t *testing.T) {
	checkRetiredCopyBindings(t, true)
}

func TestCopyKnowledgeBasePreservesWikiOnlyStrategy(t *testing.T) {
	repo := newFakeKBRepo()
	strategy := types.IndexingStrategy{WikiEnabled: true}
	repo.rows["src"] = &types.KnowledgeBase{ID: "src", TenantID: 1, Name: "Wiki", IndexingStrategy: strategy}
	svc := newPR3KBService(repo, &fakeRegistry{}, &fakeOwnership{})
	ctx := types.WithTenantScope(copyTaskTestContext(t, repo, ""), 1, &types.Tenant{
		ID: 1, RetrieverEngines: types.RetrieverEngines{Engines: []types.RetrieverEngineParams{
			{RetrieverEngineType: types.MilvusRetrieverEngineType, RetrieverType: types.VectorRetrieverType},
		}},
	}, "")
	_, target, err := svc.CopyKnowledgeBase(ctx, "src", "")
	require.NoError(t, err)
	require.Len(t, repo.rows, 2)
	require.Equal(t, strategy, repo.rows[target.ID].IndexingStrategy)
	require.False(t, target.NeedsEmbeddingModel())
}

func TestUpdateKnowledgeBaseRejectsEnablingRetiredTenantIndex(t *testing.T) {
	ctx := types.WithTenantScope(t.Context(), 1, &types.Tenant{
		ID: 1, RetrieverEngines: types.RetrieverEngines{Engines: []types.RetrieverEngineParams{
			{RetrieverEngineType: types.MilvusRetrieverEngineType, RetrieverType: types.VectorRetrieverType},
		}},
	}, "")
	repo := &storageUpdateKBRepo{kb: types.KnowledgeBase{
		ID: "kb", TenantID: 1, Name: "Wiki", IndexingStrategy: types.IndexingStrategy{WikiEnabled: true},
	}}
	svc := &knowledgeBaseService{repo: repo}
	_, err := svc.UpdateKnowledgeBase(ctx, "kb", "renamed", "description", nil, nil)
	require.NoError(t, err)
	require.Equal(t, "renamed", repo.kb.Name)
	require.Equal(t, "description", repo.kb.Description)
	for _, strategy := range []types.IndexingStrategy{{VectorEnabled: true}, {KeywordEnabled: true}} {
		_, err := svc.UpdateKnowledgeBase(ctx, "kb", "changed", "", &types.KnowledgeBaseConfig{IndexingStrategy: &strategy}, nil)
		requireRetiredBindingError(t, err)
		require.Equal(t, 1, repo.saves)
		require.Equal(t, "renamed", repo.kb.Name)
		require.False(t, repo.kb.NeedsEmbeddingModel())
	}
}

func TestDuplicateKnowledgeBaseWikiOnlyWithRetiredTenantEngine(t *testing.T) {
	ctx := types.WithTenantScope(t.Context(), 1, &types.Tenant{
		ID: 1, RetrieverEngines: types.RetrieverEngines{Engines: []types.RetrieverEngineParams{
			{RetrieverEngineType: types.MilvusRetrieverEngineType, RetrieverType: types.VectorRetrieverType},
		}},
	}, "")
	repo := newFakeKBRepo()
	svc := newPR3KBService(repo, &fakeRegistry{}, &fakeOwnership{})
	src := &types.KnowledgeBase{ID: "src", TenantID: 1, Name: "Wiki", IndexingStrategy: types.IndexingStrategy{WikiEnabled: true}}
	repo.rows[src.ID] = src
	dup, err := svc.DuplicateKnowledgeBase(ctx, src.ID)
	require.NoError(t, err)
	require.True(t, dup.IsWikiEnabled())
	require.False(t, dup.NeedsEmbeddingModel())
	require.Len(t, repo.rows, 2)

	src.IndexingStrategy.VectorEnabled = true
	_, err = svc.DuplicateKnowledgeBase(ctx, src.ID)
	requireRetiredBindingError(t, err)
	require.Len(t, repo.rows, 2)
}

func TestCopyKnowledgeBaseRejectsRetiredTenantEngines(t *testing.T) {
	t.Setenv("RETRIEVE_DRIVER", "postgres")
	for _, operation := range []string{"copy", "duplicate", "existing target", "load owner from repository"} {
		t.Run(operation, func(t *testing.T) {
			repo := newFakeKBRepo()
			repo.rows["src"] = &types.KnowledgeBase{ID: "src", TenantID: 1, Name: "Source", EmbeddingModelID: "embed"}
			svc := newPR3KBService(repo, &fakeRegistry{}, &fakeOwnership{})
			tenant := &types.Tenant{ID: 1, RetrieverEngines: types.RetrieverEngines{Engines: []types.RetrieverEngineParams{
				{RetrieverEngineType: types.PostgresRetrieverEngineType, RetrieverType: types.KeywordsRetrieverType},
				{RetrieverEngineType: types.MilvusRetrieverEngineType, RetrieverType: types.VectorRetrieverType},
			}}}
			ctx := ctxWithTenant(1)
			dst := ""
			if operation == "existing target" {
				dst = "dst"
				id := validKBStoreUUID
				repo.rows["src"].VectorStoreID = &id
				svc.vectorStoreRepo = &mockVectorStoreRepo{stores: []*types.VectorStore{{
					ID: id, TenantID: 1, EngineType: types.PostgresRetrieverEngineType,
				}}}
				repo.rows[dst] = &types.KnowledgeBase{ID: dst, TenantID: 1, EmbeddingModelID: "embed"}
			}
			if operation != "duplicate" {
				ctx = copyTaskTestContext(t, repo, dst)
			}
			if operation == "load owner from repository" {
				svc.tenantRepo = &kbDeleteTenantRepoStub{tenants: map[uint64]*types.Tenant{1: tenant}}
			} else {
				ctx = types.WithTenantScope(ctx, 1, tenant, "")
			}
			before := len(repo.rows)
			var err error
			if operation == "duplicate" {
				_, err = svc.DuplicateKnowledgeBase(ctx, "src")
			} else {
				_, _, err = svc.CopyKnowledgeBase(ctx, "src", dst)
			}
			requireRetiredBindingError(t, err)
			require.Len(t, repo.rows, before)
		})
	}
}

func TestCopyKnowledgeBaseRejectsRetiredExistingBindings(t *testing.T) {
	for _, binding := range []string{"milvus", "qdrant", "source storage", "target storage"} {
		t.Run(binding, func(t *testing.T) {
			repo := newFakeKBRepo()
			svc := newPR3KBService(repo, &fakeRegistry{}, &fakeOwnership{})
			src := &types.KnowledgeBase{ID: "src", TenantID: 1, EmbeddingModelID: "embed"}
			dst := &types.KnowledgeBase{ID: "dst", TenantID: 1, EmbeddingModelID: "embed", KnowledgeCount: 3}
			switch binding {
			case "source storage":
				src.SetStorageProvider("cos")
			case "target storage":
				dst.SetStorageProvider("oss")
			default:
				id := validKBStoreUUID
				src.VectorStoreID, dst.VectorStoreID = &id, &id
				svc.vectorStoreRepo = &mockVectorStoreRepo{stores: []*types.VectorStore{{
					ID: id, TenantID: 1, EngineType: types.RetrieverEngineType(binding),
				}}}
			}
			repo.rows[src.ID], repo.rows[dst.ID] = src, dst
			before := *dst
			_, target, err := svc.CopyKnowledgeBase(copyTaskTestContext(t, repo, dst.ID), src.ID, dst.ID)
			requireRetiredBindingError(t, err)
			require.Nil(t, target)
			require.Equal(t, before, *repo.rows[dst.ID])
		})
	}
}

func requireRetiredBindingError(t *testing.T, err error) {
	t.Helper()
	var appErr *apperrors.AppError
	require.ErrorAs(t, err, &appErr)
	require.Equal(t, 400, appErr.HTTPCode)
	require.ErrorContains(t, err, "migrate or clear")
}

func checkRetiredCopyBindings(t *testing.T, duplicate bool) {
	t.Helper()
	for _, binding := range []string{"cos", "oss", "qdrant", "milvus", "retired instance", "unsupported instance error"} {
		t.Run(binding, func(t *testing.T) {
			repo := newFakeKBRepo()
			repo.createErr = errors.New("unexpected target creation")
			src := &types.KnowledgeBase{ID: "src", Name: "Source", TenantID: 1, EmbeddingModelID: "embed-1"}
			repo.rows[src.ID] = src
			svc := newPR3KBService(repo, &fakeRegistry{}, &fakeOwnership{})
			switch binding {
			case "qdrant", "milvus":
				id := validKBStoreUUID
				src.VectorStoreID = &id
				svc.vectorStoreRepo = &mockVectorStoreRepo{stores: []*types.VectorStore{{
					ID: id, TenantID: 1, EngineType: types.RetrieverEngineType(binding),
				}}}
			case "retired instance", "unsupported instance error":
				id := "instance"
				src.StorageBackendID = &id
				resolver := &multiBackendResolverStub{providers: map[string]string{id: "minio"}}
				if binding == "unsupported instance error" {
					resolver.resolveErr = map[string]error{id: fmt.Errorf("%w: oss", errUnsupportedStorageProvider)}
				}
				svc.storageResolver = resolver
			default:
				src.SetStorageProvider(binding)
			}
			var err error
			if duplicate {
				_, err = svc.DuplicateKnowledgeBase(ctxWithTenant(1), src.ID)
			} else {
				_, _, err = svc.CopyKnowledgeBase(copyTaskTestContext(t, repo, ""), src.ID, "")
			}
			requireRetiredBindingError(t, err)
			require.Len(t, repo.rows, 1)
		})
	}
}
