package service

import (
	"context"
	"crypto/md5"
	"encoding/json"
	"errors"
	"fmt"
	"mime/multipart"
	"testing"
	"time"

	"github.com/Tencent/WeKnora/internal/application/access"
	"github.com/Tencent/WeKnora/internal/application/repository"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"github.com/Tencent/WeKnora/internal/utils"
	"github.com/hibiken/asynq"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

// replaceFileRepo is a single-row knowledge store. UpdateKnowledgeColumns can
// fail on a chosen call, either before applying the write or after it (a write
// that committed but reported an error).
type replaceFileRepo struct {
	interfaces.KnowledgeRepository
	row             types.Knowledge
	metadataWrites  int
	columnsCalls    int
	failColumnsCall int
	commitThenFail  bool
}

func (r *replaceFileRepo) GetKnowledgeByID(context.Context, uint64, string) (*types.Knowledge, error) {
	row := r.row
	return &row, nil
}

func (r *replaceFileRepo) UpdateKnowledge(_ context.Context, knowledge *types.Knowledge) error {
	r.row = *knowledge
	return nil
}

func (r *replaceFileRepo) UpdateKnowledgeColumn(_ context.Context, _ string, column string, value interface{}) error {
	if column == "metadata" {
		r.metadataWrites++
	}
	r.apply(map[string]interface{}{column: value})
	return nil
}

func (r *replaceFileRepo) UpdateKnowledgeColumns(_ context.Context, _ string, values map[string]interface{}) error {
	r.columnsCalls++
	if r.columnsCalls != r.failColumnsCall {
		r.apply(values)
		return nil
	}
	if r.commitThenFail {
		r.apply(values)
	}
	return errors.New("database unavailable")
}

func (r *replaceFileRepo) apply(values map[string]interface{}) {
	for column, value := range values {
		switch column {
		case "title":
			r.row.Title = value.(string)
		case "file_name":
			r.row.FileName = value.(string)
		case "folder_path":
			r.row.FolderPath = value.(string)
		case "file_type":
			r.row.FileType = value.(string)
		case "file_size":
			r.row.FileSize = value.(int64)
		case "file_hash":
			r.row.FileHash = value.(string)
		case "file_path":
			r.row.FilePath = value.(string)
		case "metadata":
			r.row.Metadata = value.(types.JSON)
		case "parse_status":
			r.row.ParseStatus = value.(string)
		case "enable_status":
			r.row.EnableStatus = value.(string)
		case "error_message":
			r.row.ErrorMessage = value.(string)
		}
	}
}

type replaceFileStore struct {
	interfaces.FileService
	saveErr error
	saved   int
	deleted []string
	events  *[]string
}

func (f *replaceFileStore) SaveFile(context.Context, *multipart.FileHeader, uint64, string) (string, error) {
	if f.saveErr != nil {
		return "", f.saveErr
	}
	f.saved++
	*f.events = append(*f.events, "save")
	return "new/file.md", nil
}

func (f *replaceFileStore) DeleteFile(_ context.Context, filePath string) error {
	f.deleted = append(f.deleted, filePath)
	*f.events = append(*f.events, "delete:"+filePath)
	return nil
}

type replaceFileEnqueuer struct {
	err      error
	payloads []types.DocumentProcessPayload
	events   *[]string
}

func (e *replaceFileEnqueuer) Enqueue(task *asynq.Task, _ ...asynq.Option) (*asynq.TaskInfo, error) {
	if e.err != nil {
		return nil, e.err
	}
	var payload types.DocumentProcessPayload
	if err := json.Unmarshal(task.Payload(), &payload); err != nil {
		return nil, err
	}
	e.payloads = append(e.payloads, payload)
	*e.events = append(*e.events, "enqueue")
	return &asynq.TaskInfo{ID: "task-1", Queue: types.QueueDefault}, nil
}

type replaceFileChunks struct{ interfaces.ChunkRepository }

func (replaceFileChunks) ListImageInfoByKnowledgeIDs(
	context.Context, uint64, []string,
) ([]interfaces.ChunkImageInfo, error) {
	return nil, nil
}

func (replaceFileChunks) DeleteChunksByKnowledgeID(context.Context, uint64, string) error { return nil }

type replaceFileChunkService struct{ interfaces.ChunkService }

func (replaceFileChunkService) GetRepository() interfaces.ChunkRepository { return replaceFileChunks{} }

type replaceFileGraph struct {
	interfaces.RetrieveGraphRepository
}

func (replaceFileGraph) DelGraph(context.Context, []types.NameSpace) error { return nil }

type replaceFileInspector struct {
	fakeTaskInspector
	events *[]string
}

func (i *replaceFileInspector) CancelTasksForKnowledge(_ context.Context, knowledgeID string) (int, int, error) {
	*i.events = append(*i.events, "dequeue:"+knowledgeID)
	return 1, 0, nil
}

type replaceFileHarness struct {
	svc      *knowledgeService
	repo     *replaceFileRepo
	store    *replaceFileStore
	tasks    *replaceFileEnqueuer
	events   []string
	original types.Knowledge
	ctx      context.Context
}

const replaceFileOldContent = "old"

func newReplaceFileHarness(t *testing.T) *replaceFileHarness {
	t.Helper()
	kb := &types.KnowledgeBase{ID: "kb-1", TenantID: 7}
	h := &replaceFileHarness{}
	h.original = types.Knowledge{
		ID:              "knowledge-1",
		TenantID:        7,
		KnowledgeBaseID: "kb-1",
		Type:            "file",
		Title:           "a.md",
		FileName:        "a.md",
		FolderPath:      "notes",
		FileType:        "md",
		FileSize:        int64(len(replaceFileOldContent)),
		FileHash:        md5Hex(replaceFileOldContent),
		FilePath:        "old/file.md",
		ParseStatus:     types.ParseStatusCompleted,
		EnableStatus:    "enabled",
		Metadata:        types.JSON(`{"external_id":"notes/a.md","extra":{"nested":true}}`),
	}
	h.repo = &replaceFileRepo{row: h.original}
	h.store = &replaceFileStore{events: &h.events}
	h.tasks = &replaceFileEnqueuer{events: &h.events}
	h.svc = &knowledgeService{
		repo:          h.repo,
		kbService:     &reparseFailureKBService{kb: kb},
		fileSvc:       h.store,
		task:          h.tasks,
		taskInspector: &replaceFileInspector{events: &h.events},
		chunkService:  replaceFileChunkService{},
		chunkRepo:     replaceFileChunks{},
		graphEngine:   replaceFileGraph{},
	}
	ctx := context.WithValue(context.Background(), types.TenantIDContextKey, uint64(7))
	ctx = context.WithValue(ctx, types.TenantInfoContextKey, &types.Tenant{ID: 7})
	ctx, err := access.WithKBTaskWrite(ctx, kb, 7)
	require.NoError(t, err)
	h.ctx = ctx
	return h
}

func (h *replaceFileHarness) replace(
	t *testing.T, content, customFileName string, metadata map[string]string,
) (*types.Knowledge, error) {
	t.Helper()
	return h.replaceNamed(t, content, "upload.md", customFileName, metadata)
}

func (h *replaceFileHarness) replaceNamed(
	t *testing.T, content, filename, customFileName string, metadata map[string]string,
) (*types.Knowledge, error) {
	t.Helper()
	fh, err := bytesToFileHeader([]byte(content), filename)
	require.NoError(t, err)
	return h.svc.ReplaceKnowledgeFile(h.ctx, h.original.ID, fh, customFileName, metadata)
}

func md5Hex(content string) string {
	return fmt.Sprintf("%x", md5.Sum([]byte(content)))
}

func TestReplaceKnowledgeFilePreservesIDAndReparsesNewContent(t *testing.T) {
	h := newReplaceFileHarness(t)
	content := "# new body"

	got, err := h.replace(t, content, "notes/sub/b.md",
		map[string]string{"source_updated_at": "2026-09-14T00:00:00Z"})

	require.NoError(t, err)
	require.Equal(t, h.original.ID, got.ID)
	row := h.repo.row
	assert.Equal(t, "new/file.md", row.FilePath)
	assert.Equal(t, md5Hex(content), row.FileHash)
	assert.Equal(t, int64(len(content)), row.FileSize)
	assert.Equal(t, "b.md", row.FileName)
	assert.Equal(t, "b.md", row.Title, "a title that mirrored the file name follows the rename")
	assert.Equal(t, "notes/sub", row.FolderPath)
	assert.Equal(t, types.ParseStatusPending, row.ParseStatus)

	metadata, err := row.Metadata.Map()
	require.NoError(t, err)
	assert.Equal(t, "notes/a.md", metadata["external_id"])
	assert.Equal(t, "2026-09-14T00:00:00Z", metadata["source_updated_at"])
	assert.Equal(t, map[string]interface{}{"nested": true}, metadata["extra"], "unmanaged entries survive")

	require.Len(t, h.tasks.payloads, 1)
	assert.Equal(t, h.original.ID, h.tasks.payloads[0].KnowledgeID)
	assert.Equal(t, "new/file.md", h.tasks.payloads[0].FilePath)
	assert.Equal(t, []string{"save", "dequeue:knowledge-1", "enqueue", "delete:old/file.md"}, h.events,
		"queued parse tasks are dropped before reparse; the old file is deleted only after enqueue")
}

func TestReplaceKnowledgeFileUnchangedContentSkipsReparse(t *testing.T) {
	h := newReplaceFileHarness(t)

	got, err := h.replace(t, replaceFileOldContent, "notes/a.md", map[string]string{"source_updated_at": "later"})

	var dupErr *types.DuplicateKnowledgeError
	require.ErrorAs(t, err, &dupErr)
	require.Equal(t, h.original.ID, got.ID)
	assert.Equal(t, h.original.ID, dupErr.Knowledge.ID)
	assert.Zero(t, h.store.saved)
	assert.Empty(t, h.tasks.payloads)
	assert.Empty(t, h.store.deleted)
	assert.Equal(t, h.original.FilePath, h.repo.row.FilePath)
	assert.Equal(t, "later", h.repo.row.GetMetadata()["source_updated_at"], "changed metadata is still persisted")
}

func TestReplaceKnowledgeFileSaveFailureLeavesKnowledgeUntouched(t *testing.T) {
	h := newReplaceFileHarness(t)
	h.store.saveErr = errors.New("storage unavailable")

	_, err := h.replace(t, "# new body", "notes/a.md", nil)

	require.ErrorIs(t, err, h.store.saveErr)
	assert.Equal(t, h.original, h.repo.row)
	assert.Empty(t, h.store.deleted)
	assert.Empty(t, h.tasks.payloads)
}

func TestReplaceKnowledgeFileSourceUpdateFailureDiscardsNewFile(t *testing.T) {
	h := newReplaceFileHarness(t)
	h.repo.failColumnsCall = 1

	_, err := h.replace(t, "# new body", "notes/a.md", nil)

	require.Error(t, err)
	assert.Equal(t, h.original, h.repo.row)
	assert.Equal(t, []string{"new/file.md"}, h.store.deleted, "the old file must never be deleted")
	assert.Empty(t, h.tasks.payloads)
}

func TestReplaceKnowledgeFileCommittedUpdateReportedAsFailedContinuesReparse(t *testing.T) {
	h := newReplaceFileHarness(t)
	h.repo.failColumnsCall = 1
	h.repo.commitThenFail = true

	got, err := h.replace(t, "# new body", "notes/a.md", nil)

	require.NoError(t, err)
	require.Equal(t, h.original.ID, got.ID)
	assert.Equal(t, "new/file.md", h.repo.row.FilePath)
	assert.Equal(t, types.ParseStatusPending, h.repo.row.ParseStatus)
	assert.Equal(t, []string{"old/file.md"}, h.store.deleted)
	require.Len(t, h.tasks.payloads, 1)
}

func TestReplaceKnowledgeFileReparseFailureRestoresPreviousSource(t *testing.T) {
	h := newReplaceFileHarness(t)
	require.NoError(t, h.original.SetContentUpdatedAt(time.Now().Add(-time.Hour)))
	h.repo.row = h.original
	h.tasks.err = errors.New("queue unavailable")

	_, err := h.replace(t, "# new body", "notes/sub/b.md", map[string]string{"source_updated_at": "later"})

	require.Error(t, err)
	row := h.repo.row
	assert.Equal(t, h.original.ID, row.ID)
	assert.Equal(t, h.original.FilePath, row.FilePath)
	assert.Equal(t, h.original.FileHash, row.FileHash)
	assert.Equal(t, h.original.FileSize, row.FileSize)
	assert.Equal(t, h.original.FileName, row.FileName)
	assert.Equal(t, h.original.Title, row.Title)
	assert.Equal(t, h.original.FolderPath, row.FolderPath)
	assert.JSONEq(t, string(h.original.Metadata), string(row.Metadata))
	assert.Equal(t, types.ParseStatusFailed, row.ParseStatus, "the old index may already be cleaned up")
	assert.Equal(t, []string{"new/file.md"}, h.store.deleted)
}

func TestReplaceKnowledgeFileRestoreFailureKeepsBothFiles(t *testing.T) {
	h := newReplaceFileHarness(t)
	h.tasks.err = errors.New("queue unavailable")
	h.repo.failColumnsCall = 2 // the restore write

	_, err := h.replace(t, "# new body", "notes/a.md", nil)

	require.Error(t, err)
	assert.Equal(t, "new/file.md", h.repo.row.FilePath)
	assert.Empty(t, h.store.deleted)
}

func TestReplaceKnowledgeFileRejectsNonFileKnowledge(t *testing.T) {
	h := newReplaceFileHarness(t)
	h.repo.row.Type = types.KnowledgeTypeManual

	_, err := h.replace(t, "# new body", "notes/a.md", nil)

	require.Error(t, err)
	assert.Zero(t, h.store.saved)
}

func TestReplaceKnowledgeFileRejectsUnsupportedFileType(t *testing.T) {
	h := newReplaceFileHarness(t)

	_, err := h.replace(t, "MZ", "notes/tool.exe", nil)

	require.Error(t, err)
	assert.Zero(t, h.store.saved)
	assert.Equal(t, h.original, h.repo.row)
}

func TestReplaceKnowledgeFileEmptyCustomNameKeepsFolder(t *testing.T) {
	h := newReplaceFileHarness(t)

	_, err := h.replaceNamed(t, "# new body", "a.md", "", nil)

	require.NoError(t, err)
	assert.Equal(t, "notes", h.repo.row.FolderPath)
	assert.Equal(t, "a.md", h.repo.row.FileName)
}

func TestReplaceKnowledgeFileBareCustomNameKeepsFolder(t *testing.T) {
	h := newReplaceFileHarness(t)

	_, err := h.replace(t, "# new body", "b.md", nil)

	require.NoError(t, err)
	assert.Equal(t, "notes", h.repo.row.FolderPath, "a basename must not move the document to the KB root")
	assert.Equal(t, "b.md", h.repo.row.FileName)
}

func TestReplaceKnowledgeFileIgnoresStorageQuota(t *testing.T) {
	h := newReplaceFileHarness(t)
	h.ctx = context.WithValue(h.ctx, types.TenantInfoContextKey, &types.Tenant{
		ID: 7, StorageQuota: 1, StorageUsed: 1,
	})

	got, err := h.replace(t, "# new body", "notes/a.md", nil)

	require.NoError(t, err)
	require.Equal(t, h.original.ID, got.ID)
	assert.Equal(t, types.ParseStatusPending, h.repo.row.ParseStatus)
}

func TestReplaceKnowledgeFileDequeuesInProgressParse(t *testing.T) {
	h := newReplaceFileHarness(t)
	h.repo.row.ParseStatus = types.ParseStatusProcessing

	got, err := h.replace(t, "# new body", "notes/a.md", nil)

	require.NoError(t, err)
	require.Equal(t, h.original.ID, got.ID)
	assert.Contains(t, h.events, "dequeue:knowledge-1")
	assert.Equal(t, types.ParseStatusPending, h.repo.row.ParseStatus)
	assert.Equal(t, "disabled", h.repo.row.EnableStatus)
}

func TestReplaceKnowledgeFileRejectsFAQKnowledgeBase(t *testing.T) {
	h := newReplaceFileHarness(t)
	h.svc.kbService = &reparseFailureKBService{kb: &types.KnowledgeBase{
		ID: "kb-1", TenantID: 7, Type: types.KnowledgeBaseTypeFAQ,
	}}

	_, err := h.replace(t, "# new body", "notes/a.md", nil)

	require.Error(t, err)
	assert.Zero(t, h.store.saved)
}

func TestIsKnowledgeSourceReplaced(t *testing.T) {
	h := newReplaceFileHarness(t)
	loaded := h.original
	assert.False(t, h.svc.isKnowledgeSourceReplaced(h.ctx, &loaded))

	h.repo.row.FilePath = "new/file.md"
	assert.True(t, h.svc.isKnowledgeSourceReplaced(h.ctx, &loaded))
}

func TestUpdateKnowledgeUnlessSourceReplacedSkipsStaleSave(t *testing.T) {
	h := newReplaceFileHarness(t)
	stale := h.original
	stale.ParseStatus = types.ParseStatusFailed
	h.repo.row.FilePath = "new/file.md"

	require.NoError(t, h.svc.updateKnowledgeUnlessSourceReplaced(h.ctx, &stale))
	assert.Equal(t, "new/file.md", h.repo.row.FilePath)
	assert.NotEqual(t, types.ParseStatusFailed, h.repo.row.ParseStatus)
}

func TestReplaceKnowledgeFileReservedMetadata(t *testing.T) {
	h := newReplaceFileHarness(t)
	const body = "updated body"
	forged := map[string]string{
		"_KNOWLEDGE_TRANSFER":              "alias",
		"_octo_content_updated_aT":         "2000-01-01T00:00:00Z",
		types.KnowledgeTransferMetadataKey: "forged",
		types.KnowledgeContentUpdatedAtKey: "2000-01-01T00:00:00Z",
	}
	before := time.Now().UTC().Truncate(time.Microsecond)
	_, err := h.replace(t, body, "notes/a.md", forged)
	require.NoError(t, err)
	stamp, ok, err := h.repo.row.ContentUpdatedAt()
	require.NoError(t, err)
	require.True(t, ok)
	require.False(t, stamp.Before(before))
	require.False(t, stamp.After(time.Now()))
	require.NotContains(t, h.repo.row.GetMetadata(), types.KnowledgeTransferMetadataKey)

	var duplicate *types.DuplicateKnowledgeError
	writes := h.repo.metadataWrites
	_, err = h.replace(t, body, "notes/a.md", forged)
	require.ErrorAs(t, err, &duplicate)
	require.Equal(t, writes, h.repo.metadataWrites)
	forged["external_id"] = "changed"
	forged[types.KnowledgeContentUpdatedAtKey] = ""
	_, err = h.replace(t, body, "notes/a.md", forged)
	require.ErrorAs(t, err, &duplicate)
	fields := h.repo.row.GetMetadata()
	require.Equal(t, "changed", fields["external_id"])
	require.NotContains(t, fields, "_octo_content_updated_aT")
	require.NotContains(t, fields, "_KNOWLEDGE_TRANSFER")
	require.Equal(t, stamp.Format(time.RFC3339Nano), fields[types.KnowledgeContentUpdatedAtKey])
	require.NotContains(t, fields, types.KnowledgeTransferMetadataKey)
}

func TestReplaceKnowledgeFileWikiWorkspaceFreshness(t *testing.T) {
	h := newReplaceFileHarness(t)
	db, err := gorm.Open(sqlite.Open(":memory:"))
	require.NoError(t, err)
	pool, err := db.DB()
	require.NoError(t, err)
	pool.SetMaxOpenConns(1)
	t.Cleanup(func() { require.NoError(t, pool.Close()) })
	require.NoError(t, db.AutoMigrate(&types.Knowledge{}, &types.WikiPage{}))
	require.NoError(t, db.Exec(`CREATE TABLE knowledge_bases (id TEXT PRIMARY KEY, tenant_id INTEGER,
		deleted_at DATETIME, indexing_strategy TEXT)`).Error)
	doc := h.original
	require.NoError(t, db.Exec(`INSERT INTO knowledge_bases VALUES (?, ?, NULL, '{"wiki_enabled":true}')`,
		doc.KnowledgeBaseID, doc.TenantID).Error)
	require.NoError(t, db.Create(&doc).Error)
	h.svc.repo = repository.NewKnowledgeRepository(db)
	page := types.WikiPage{
		ID: "wiki", Slug: "guide", TenantID: doc.TenantID, KnowledgeBaseID: doc.KnowledgeBaseID,
		Status: types.WikiPageStatusPublished, Content: "guide", Version: 1,
		SourceRefs: types.StringArray{doc.ID}, UpdatedAt: time.Now().UTC().Add(-time.Hour),
	}
	require.NoError(t, db.Create(&page).Error)
	scope := WorkspaceScope{
		TenantID: doc.TenantID, ProjectID: "project", SessionID: "session",
		Subject: "reader", AgentID: "agent", Generation: "generation", Channel: "web",
	}
	ref := types.WorkspaceSourceRef{
		Kind: types.WorkspaceSourceWiki, TenantID: doc.TenantID,
		KnowledgeBaseID: doc.KnowledgeBaseID, WikiSlug: page.Slug, WikiVersion: page.Version,
		Digest: types.WikiContentDigest(page.Content),
	}
	check := func(wantFresh bool) {
		t.Helper()
		require.Equal(t, wantFresh, types.WikiSourceDocsCurrent(h.ctx, db, doc.TenantID, &page))
		// Workspace file provenance checks KB/document visibility (published Wiki +
		// active non-deleted/non-draft contributing doc) rather than invalidating
		// workspace files on in-place content refresh.
		require.NoError(t, VerifyWorkspaceSource(h.ctx, db, scope, ref))
	}
	check(true)
	replaced, err := h.replace(t, "replacement", "notes/a.md", nil)
	require.NoError(t, err)
	require.Equal(t, doc.ID, replaced.ID)
	stamp, ok, err := replaced.ContentUpdatedAt()
	require.NoError(t, err)
	require.True(t, ok)
	finalizeIndexedKnowledgeState(replaced, 1, 1, false, stamp.Add(time.Second))
	require.NoError(t, h.svc.repo.UpdateKnowledge(h.ctx, replaced))
	check(false)

	page.UpdatedAt = stamp.Add(2 * time.Second)
	require.NoError(t, db.Model(&page).UpdateColumn("updated_at", page.UpdatedAt).Error)
	check(true)
	later := page.UpdatedAt.Add(time.Minute)
	require.NoError(t, db.Model(&doc).UpdateColumns(map[string]any{
		"updated_at": later, "processed_at": later, "parse_status": types.ParseStatusCompleted,
	}).Error)
	check(true)

	// Disabling a historical contributing document does not invalidate a still-published
	// Wiki ref, while disabling the document ref itself or drafting the Wiki page fails closed.
	docRef := workspaceDocumentRef(&doc)
	require.NoError(t, db.Model(&types.Knowledge{}).Where("id = ?", doc.ID).UpdateColumn("enable_status", "disabled").Error)
	require.NoError(t, VerifyWorkspaceSource(h.ctx, db, scope, ref))
	require.ErrorIs(t, VerifyWorkspaceSource(h.ctx, db, scope, docRef), ErrWorkspaceUnavailable)
	require.NoError(t, db.Model(&types.Knowledge{}).Where("id = ?", doc.ID).UpdateColumn("enable_status", "enabled").Error)
	require.NoError(t, VerifyWorkspaceSource(h.ctx, db, scope, ref))
	require.NoError(t, VerifyWorkspaceSource(h.ctx, db, scope, docRef))
	require.NoError(t, db.Model(&page).UpdateColumn("status", types.WikiPageStatusDraft).Error)
	require.ErrorIs(t, VerifyWorkspaceSource(h.ctx, db, scope, ref), ErrWorkspaceUnavailable)
}

func TestUpdateManualKnowledgeWikiFreshness(t *testing.T) {
	h := newReplaceFileHarness(t)
	doc := &h.repo.row
	doc.Type = types.KnowledgeTypeManual
	require.NoError(t, doc.SetManualMetadata(types.NewManualKnowledgeMetadata("old", types.ManualKnowledgeStatusPublish, 1)))
	page := &types.WikiPage{UpdatedAt: time.Now().UTC().Add(-time.Hour)}
	require.True(t, types.WikiSourceDocCurrent(page, doc))
	_, err := h.svc.UpdateManualKnowledge(h.ctx, doc.ID, &types.ManualKnowledgePayload{
		Title: "Guide", Content: "updated", Status: types.ManualKnowledgeStatusPublish,
	})
	require.NoError(t, err)
	stamp, ok, err := doc.ContentUpdatedAt()
	require.NoError(t, err)
	require.True(t, ok)
	require.Equal(t, stamp, doc.UpdatedAt)
	finalizeIndexedKnowledgeState(doc, 1, 1, false, stamp.Add(time.Second))
	require.False(t, types.WikiSourceDocCurrent(page, doc))
	page.UpdatedAt = stamp
	require.True(t, types.WikiSourceDocCurrent(page, doc))
}

func TestProcessChunksWikiSourceFreshness(t *testing.T) {
	for _, tc := range []struct {
		name                string
		previous, failIndex bool
	}{
		{"first ingest", false, false},
		{"URL reparse", true, false},
		{"failed index", true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, svc, kb, doc, chunks, engine, _ := chunkIndexWindowFixture(types.WithTaskRetryMetadata(t.Context(), 0, 3), 1)
			doc.Type = "url"
			page := &types.WikiPage{UpdatedAt: time.Now().UTC().Add(-time.Hour)}
			if tc.previous {
				doc.EnableStatus = "enabled"
				doc.ProcessedAt = &page.UpdatedAt
				require.True(t, types.WikiSourceDocCurrent(page, doc))
			}
			repo := &indexRetryKnowledgeRepo{parentChildKnowledgeRepo: parentChildKnowledgeRepo{knowledge: doc}}
			svc.repo = repo
			if tc.failIndex {
				engine.failAt = 1
			}
			err := svc.processChunks(ctx, kb, doc, chunks)
			if tc.failIndex {
				require.ErrorContains(t, err, "index write failed")
				require.NotContains(t, doc.GetMetadata(), types.KnowledgeContentUpdatedAtKey)
				return
			}
			require.NoError(t, err)
			require.Len(t, engine.indexed, 1)
			require.NotEmpty(t, repo.updates)
			saved := &repo.updates[len(repo.updates)-1]
			stamp, present, err := saved.ContentUpdatedAt()
			require.NoError(t, err)
			require.Equal(t, tc.previous, present)
			require.Equal(t, !tc.previous, types.WikiSourceDocCurrent(page, saved))
			if tc.previous {
				require.Equal(t, saved.UpdatedAt, stamp)
				page.UpdatedAt = stamp
				require.True(t, types.WikiSourceDocCurrent(page, saved))
			}
		})
	}
}

func TestProcessChunksURLReadFailureKeepsWikiSource(t *testing.T) {
	// The stub returns an error before processChunks can replace the index.
	utils.SetSSRFWhitelistFromRaw("docs.example.invalid")
	t.Cleanup(func() { utils.SetSSRFWhitelistFromRaw("") })
	ctx, svc, kb, doc, _, engine, _ := chunkIndexWindowFixture(t.Context(), 1)
	doc.Type, doc.EnableStatus = "url", "enabled"
	page := &types.WikiPage{UpdatedAt: time.Now().UTC().Add(-time.Hour)}
	require.NoError(t, doc.SetContentUpdatedAt(page.UpdatedAt.Add(-time.Minute)))
	previous := string(doc.Metadata)
	svc.documentReader = &spanRetryDocReader{err: errors.New("URL fetch failed")}
	result, err := svc.convert(ctx, types.DocumentProcessPayload{URL: "https://docs.example.invalid/guide"},
		kb, doc, types.EffectiveProcessConfig{}, true)
	require.Nil(t, result)
	require.Error(t, err)
	require.Equal(t, types.ParseStatusFailed, doc.ParseStatus)
	require.Equal(t, previous, string(doc.Metadata))
	require.Zero(t, engine.indexDeletes)
	require.True(t, types.WikiSourceDocCurrent(page, doc))
}
