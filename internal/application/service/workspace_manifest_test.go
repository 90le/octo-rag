package service

import (
	"bytes"
	"context"
	"io"
	"mime/multipart"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Tencent/WeKnora/internal/types/interfaces"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
	"gorm.io/driver/postgres"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"

	"github.com/Tencent/WeKnora/internal/application/repository"
	filesvc "github.com/Tencent/WeKnora/internal/application/service/file"
	"github.com/Tencent/WeKnora/internal/skills/skillruntime"
	"github.com/Tencent/WeKnora/internal/types"
)

type workspaceCountingStore struct {
	interfaces.FileService
	reads      atomic.Int64
	beforeRead func()
}

func (s *workspaceCountingStore) GetFile(ctx context.Context, path string) (io.ReadCloser, error) {
	s.reads.Add(1)
	if s.beforeRead != nil {
		s.beforeRead()
	}
	return s.FileService.GetFile(ctx, path)
}

func TestWorkspaceManifestSQLite(t *testing.T) {
	dsn := filepath.Join(t.TempDir(), "workspace.db") + "?_foreign_keys=on&_busy_timeout=5000&_journal_mode=WAL"
	testWorkspaceManifest(t, sqlite.Open(dsn), "sqlite/000101_workspace_manifest")
}

func TestWorkspaceManifestPostgres(t *testing.T) {
	dsn := os.Getenv("WEKNORA_REPOSITORY_TEST_POSTGRES_DSN")
	if dsn == "" {
		if os.Getenv("WEKNORA_REQUIRE_INTEGRATION") == "1" {
			t.Fatal("missing isolated PostgreSQL DSN")
		}
		t.Skip("disposable PostgreSQL DSN not configured")
	}
	admin, err := gorm.Open(postgres.Open(dsn))
	require.NoError(t, err)
	sqlDB, err := admin.DB()
	require.NoError(t, err)
	schema := "workspace_" + strings.ReplaceAll(uuid.NewString(), "-", "")
	require.NoError(t, admin.Exec("CREATE SCHEMA "+schema).Error)
	t.Cleanup(func() {
		require.NoError(t, admin.Exec("DROP SCHEMA "+schema+" CASCADE").Error)
		require.NoError(t, sqlDB.Close())
	})
	separator := " "
	if strings.Contains(dsn, "://") {
		separator = "?"
		if strings.Contains(dsn, "?") {
			separator = "&"
		}
	}
	testWorkspaceManifest(t, postgres.Open(dsn+separator+"search_path="+schema), "versioned/000185_workspace_manifest")
}

func testWorkspaceManifest(t *testing.T, dialect gorm.Dialector, migration string) {
	t.Helper()
	open := func() *gorm.DB {
		db, err := gorm.Open(dialect, &gorm.Config{Logger: logger.Default.LogMode(logger.Silent)})
		require.NoError(t, err)
		conn, err := db.DB()
		require.NoError(t, err)
		t.Cleanup(func() { require.NoError(t, conn.Close()) })
		return db
	}
	db := open()
	require.NoError(t, db.AutoMigrate(&types.StoredResource{}, &types.ResourceBinding{}, &types.MessageArtifactRecord{}))
	script, err := os.ReadFile(filepath.Join("../../../migrations", migration+".up.sql"))
	require.NoError(t, err)
	require.NoError(t, db.Exec(string(script)).Error)
	ctx := types.WithSessionID(context.WithValue(t.Context(), types.TenantIDContextKey, uint64(7)), "session")
	scope := WorkspaceScope{
		TenantID: 7, Subject: "owner", SessionID: "session", AgentID: "agent", Generation: "g1", ProjectID: "project",
		Channel: "im", ConnectionID: "connection", BotID: "bot", BotGeneration: "bot-v1", ConversationID: "group", ConversationKind: "subchannel", SubchannelID: "thread",
	}
	root := t.TempDir()
	fs := filesvc.NewLocalFileService(root, "")
	catalog := NewResourceCatalog(repository.NewResourceRepository(db))
	storage := &workspaceCountingStore{FileService: filesvc.NewResourceCatalogFileService(fs, catalog)}
	policy := WorkspaceDecision{OwnerTenant: 7, CanRead: true, CanWrite: true, CanCleanup: true, CanRestoreHistory: true, Remaining: 32 << 20, Limits: map[string]int64{"file_bytes": 10 << 20}}
	allow := func(_ context.Context, _ *gorm.DB, _ WorkspaceScope, _ string, _ *WorkspaceManifest) (WorkspaceDecision, error) {
		return policy, nil
	}
	store := NewWorkspaceManifestStore(db, storage, allow)
	makeFile := func(id, name string, data []byte) WorkspaceFile {
		var body bytes.Buffer
		writer := multipart.NewWriter(&body)
		part, err := writer.CreateFormFile("file", name)
		require.NoError(t, err)
		_, err = part.Write(data)
		require.NoError(t, err)
		require.NoError(t, writer.Close())
		form, err := multipart.NewReader(&body, writer.Boundary()).ReadForm(128 << 10)
		require.NoError(t, err)
		defer func() { require.NoError(t, form.RemoveAll()) }()
		physical, err := fs.SaveFile(ctx, form.File["file"][0], 7, WorkspaceObjectDirectory)
		require.NoError(t, err)
		ref, err := catalog.Register(ctx, 7, physical, interfaces.ResourceRegistration{OriginalName: name, Size: int64(len(data)), ContentHash: workspaceDigest(data)})
		require.NoError(t, err)
		f := WorkspaceFile{FileID: id, Path: name, Kind: "document", Resource: ref, SHA256: workspaceDigest(data), Size: int64(len(data))}
		f.VersionID = WorkspaceVersionID(f)
		return f
	}
	b1 := makeFile("B", "data.csv", []byte("value\n1"))
	a1 := makeFile("A", "report.md", []byte("chart 1"))
	a1.Dependencies = map[string]string{"B": b1.VersionID}
	a1.Sources = []types.KnowledgeOriginalRef{{TenantID: 7, KnowledgeBaseID: "kb", KnowledgeID: "published", PolicyRevision: "p1", ResourceID: "source", SourceRevision: "v1", Kind: "original", SHA256: b1.SHA256, SourceSHA256: b1.SHA256, Size: b1.Size}}
	a1.VersionID = WorkspaceVersionID(a1)
	env := skillruntime.Environment{Tenant: 7, Channel: "web", ConfigID: "cfg", Image: "snapshot", NetworkFingerprint: "closed", StagingPolicy: "web-v1", Verifier: "v1"}
	runtime := NewWorkspaceRuntime("author", workspaceDigest([]byte("skill")), "", env)
	first := WorkspaceCommit{OperationID: "save1", Creator: "owner", TurnID: "delivered", Files: []WorkspaceFile{a1, b1}, Runtime: &runtime}
	_, err = NewWorkspaceManifestStore(db, storage, nil).Commit(ctx, scope, first)
	require.ErrorIs(t, err, ErrWorkspaceUnavailable)
	p1, err := store.Commit(ctx, scope, first)
	require.NoError(t, err)
	require.EqualValues(t, 1, p1.Sequence)
	require.EqualValues(t, 2, storage.reads.Load())
	policy.CanWrite, policy.Remaining = false, 0
	again, err := store.Commit(ctx, scope, first)
	require.NoError(t, err)
	require.Equal(t, p1.RevisionID, again.RevisionID)
	require.Equal(t, first.Files, again.Files)
	require.Equal(t, first.Runtime, again.Runtime)
	require.EqualValues(t, 2, storage.reads.Load(), "read-only reconciliation must not fetch bytes")
	policy.CanRead = false
	_, err = store.Commit(ctx, scope, first)
	require.ErrorIs(t, err, ErrWorkspaceUnavailable)
	policy.CanRead, policy.CanWrite, policy.Remaining = true, true, 32<<20
	bad := first
	bad.TurnID = "other"
	_, err = store.Commit(ctx, scope, bad)
	require.ErrorIs(t, err, ErrWorkspaceConflict)
	for _, field := range []func(*WorkspaceScope){
		func(s *WorkspaceScope) { s.TenantID++ },
		func(s *WorkspaceScope) { s.SubchannelID = "other" },
		func(s *WorkspaceScope) { s.BotGeneration = "rotated" },
		func(s *WorkspaceScope) { s.Subject = "someone" },
		func(s *WorkspaceScope) { s.Generation = "new" },
		func(s *WorkspaceScope) { s.ProjectID = "fork" },
	} {
		other := scope
		field(&other)
		_, err = store.Read(ctx, other, p1.RevisionID)
		require.ErrorIs(t, err, ErrWorkspaceUnavailable)
	}
	require.Error(t, storage.DeleteFile(ctx, a1.Resource))
	require.Error(t, catalog.MarkDeleted(ctx, a1.Resource))
	require.NoError(t, db.Create(&types.MessageArtifactRecord{ID: uuid.NewString(), SessionID: scope.SessionID, MessageID: "delivered", Position: 0, ContentHash: a1.SHA256, URL: a1.Resource, FileSize: a1.Size}).Error)
	require.Error(t, store.BindDelivery(ctx, scope, p1.RevisionID, "delivered", 0, b1.SHA256))
	policy.CanWrite = false
	require.ErrorIs(t, store.BindDelivery(ctx, scope, p1.RevisionID, "delivered", 0, a1.SHA256), ErrWorkspaceUnavailable)
	policy.CanWrite = true
	require.NoError(t, store.BindDelivery(ctx, scope, p1.RevisionID, "delivered", 0, a1.SHA256))
	require.NoError(t, store.BindDelivery(ctx, scope, p1.RevisionID, "delivered", 0, a1.SHA256))
	b2 := makeFile("B", "data.csv", []byte("value\n2"))
	a2 := makeFile("A", "report.md", []byte("chart 2"))
	a2.Dependencies = map[string]string{"B": b2.VersionID}
	a2.Sources = a1.Sources
	a2.VersionID = WorkspaceVersionID(a2)
	second := WorkspaceCommit{OperationID: "save2", Creator: "owner", TurnID: "message2", ExpectedRevision: p1.RevisionID, BaseRevision: p1.RevisionID, Files: []WorkspaceFile{a2, b2}}
	invalid := second
	invalid.Files = []WorkspaceFile{a1, b2}
	_, err = store.Commit(ctx, scope, invalid)
	require.ErrorIs(t, err, ErrWorkspaceManifest)

	// Failure on the final fence occurs after the revision, claims and bindings
	// have been written. All three must roll back together.
	attempts := 0
	fenced := NewWorkspaceManifestStore(db, storage, func(_ context.Context, _ *gorm.DB, _ WorkspaceScope, action string, m *WorkspaceManifest) (WorkspaceDecision, error) {
		if action == "commit" && m != nil && m.RevisionID != "" {
			attempts++
			if attempts == 2 {
				return WorkspaceDecision{}, ErrWorkspaceUnavailable
			}
		}
		return policy, nil
	})
	_, err = fenced.Commit(ctx, scope, second)
	require.ErrorIs(t, err, ErrWorkspaceUnavailable)
	require.Equal(t, 2, attempts)
	var revisions, claims, bindings int64
	require.NoError(t, db.Model(&workspaceRevision{}).Count(&revisions).Error)
	require.NoError(t, db.Model(&workspaceClaim{}).Count(&claims).Error)
	require.NoError(t, db.Model(&types.ResourceBinding{}).Count(&bindings).Error)
	require.EqualValues(t, 1, revisions)
	require.EqualValues(t, 2, claims)
	require.EqualValues(t, 2, bindings)

	obj, err := catalog.Resolve(ctx, b2.Resource)
	require.NoError(t, err)
	filename := filepath.Join(root, strings.TrimPrefix(obj.PhysicalPath, "local://"))
	require.NoError(t, os.Remove(filename))
	_, err = store.Commit(ctx, scope, second)
	require.ErrorIs(t, err, ErrWorkspaceUnavailable)
	current, err := store.Read(ctx, scope, "")
	require.NoError(t, err)
	require.Equal(t, p1.RevisionID, current.RevisionID)
	require.NoError(t, os.WriteFile(filename, []byte("value\n2"), 0o600))
	p2, err := store.Commit(ctx, scope, second)
	require.NoError(t, err)
	require.EqualValues(t, 2, p2.Sequence)
	require.ErrorIs(t, store.BindDelivery(ctx, scope, p2.RevisionID, "delivered", 0, a1.SHA256), ErrWorkspaceConflict)
	// A new slot is not proof that a P1 file belongs to P2.
	require.NoError(t, db.Create(&types.MessageArtifactRecord{ID: uuid.NewString(), SessionID: scope.SessionID, MessageID: p2.TurnID, Position: 1, ContentHash: a1.SHA256, URL: a1.Resource, FileSize: a1.Size}).Error)
	require.ErrorIs(t, store.BindDelivery(ctx, scope, p2.RevisionID, p2.TurnID, 1, a1.SHA256), ErrWorkspaceConflict)
	otherFile := makeFile("other", "other.md", []byte("chart 2"))
	require.NoError(t, db.Create(&types.MessageArtifactRecord{ID: uuid.NewString(), SessionID: scope.SessionID, MessageID: p2.TurnID, Position: 2, ContentHash: otherFile.SHA256, URL: otherFile.Resource, FileSize: otherFile.Size}).Error)
	require.ErrorIs(t, store.BindDelivery(ctx, scope, p2.RevisionID, p2.TurnID, 2, otherFile.SHA256), ErrWorkspaceConflict)
	stale := second
	stale.OperationID = "lost-owner"
	_, err = store.Commit(ctx, scope, stale)
	require.ErrorIs(t, err, ErrWorkspaceConflict)
	require.NoError(t, os.WriteFile(filename, []byte("value\n3"), 0o600))
	recovered := NewWorkspaceManifestStore(open(), storage, allow)
	_, err = recovered.Read(ctx, scope, p2.RevisionID)
	require.ErrorIs(t, err, ErrWorkspaceUnavailable)
	require.NoError(t, os.WriteFile(filename, []byte("value\n2"), 0o600))
	restore := first
	restore.OperationID, restore.ExpectedRevision, restore.BaseRevision = "restore", p2.RevisionID, p1.RevisionID
	policy.CanRestoreHistory = false
	_, err = recovered.Commit(ctx, scope, restore)
	require.ErrorIs(t, err, ErrWorkspaceUnavailable)
	policy.CanRestoreHistory = true
	p3, err := recovered.Commit(ctx, scope, restore)
	require.NoError(t, err)
	require.EqualValues(t, 3, p3.Sequence)
	old, err := store.Read(ctx, scope, p2.RevisionID)
	require.NoError(t, err)
	require.Equal(t, second.Files, old.Files)
	require.ErrorIs(t, store.Retire(ctx, scope, p3.RevisionID), ErrWorkspaceConflict)
	policy.CanRead = false
	_, err = recovered.Read(ctx, scope, p3.RevisionID)
	require.ErrorIs(t, err, ErrWorkspaceUnavailable)
	policy.CanRead = true

	// Per-project usage counts unchanged logical versions once. A message
	// owner and a fork remain independently valid after history retirement.
	usageScope := scope
	usageScope.ProjectID = "usage"
	large := makeFile("large", "deck.pptx", bytes.Repeat([]byte{1}, 8<<20))
	extra := makeFile("image", "chart.png", bytes.Repeat([]byte{2}, 2<<20))
	changed := makeFile("large", "deck.pptx", bytes.Repeat([]byte{3}, 9<<20))
	write := WorkspaceCommit{OperationID: "old", Creator: "owner", TurnID: "turn", Files: []WorkspaceFile{large, extra}}
	prior, err := store.Commit(ctx, usageScope, write)
	require.NoError(t, err)
	fork := usageScope
	fork.ProjectID = "fork"
	_, err = store.Commit(ctx, fork, write)
	require.NoError(t, err)
	require.NoError(t, catalog.Bind(ctx, large.Resource, types.ResourceOwnerMessage, "favorite", types.ResourceRelationArtifact))
	newer := write
	newer.OperationID, newer.ExpectedRevision, newer.BaseRevision = "new", prior.RevisionID, prior.RevisionID
	newer.Files = []WorkspaceFile{changed, extra}
	storage.reads.Store(0)
	_, err = store.Commit(ctx, usageScope, newer)
	require.NoError(t, err)
	require.EqualValues(t, 1, storage.reads.Load(), "reuse the still protected image, read only the new deck")
	usage, err := store.Usage(ctx, usageScope)
	require.NoError(t, err)
	require.EqualValues(t, 19<<20, usage)
	require.NoError(t, recovered.Retire(ctx, usageScope, prior.RevisionID))
	require.NoError(t, store.Retire(ctx, usageScope, prior.RevisionID))
	usage, err = store.Usage(ctx, usageScope)
	require.NoError(t, err)
	require.EqualValues(t, 11<<20, usage)
	_, err = store.Commit(ctx, usageScope, write)
	require.ErrorIs(t, err, ErrWorkspaceUnavailable)
	remaining, err := catalog.Release(ctx, large.Resource, types.ResourceOwnerMessage, "favorite")
	require.NoError(t, err)
	require.EqualValues(t, 1, remaining)
	require.Error(t, storage.DeleteFile(ctx, large.Resource))
	_, err = store.Read(ctx, fork, "")
	require.NoError(t, err)

	// All location checks must finish before any provider request.
	original, err := catalog.Resolve(ctx, b1.Resource)
	require.NoError(t, err)
	goodPath := original.PhysicalPath
	for _, badPath := range []string{
		"local://8/workspace/x", "local://7/exports/x", "local://7/workspace/../x",
		"local://7/workspace/%2e%2e", "local://7/workspace/ x", "local://7/workspace/x?file",
		"storage://backend/storage://backend/local://7/workspace/x", "storage://foreign/local://7/workspace/x",
	} {
		require.NoError(t, db.Model(original).UpdateColumns(map[string]any{"physical_path": badPath, "location_hash": resourceLocationHash(badPath)}).Error)
		storage.reads.Store(0)
		_, err = store.Read(ctx, scope, p1.RevisionID)
		require.ErrorIs(t, err, ErrWorkspaceUnavailable, badPath)
		require.Zero(t, storage.reads.Load())
	}
	require.NoError(t, db.Model(original).UpdateColumns(map[string]any{"physical_path": goodPath, "location_hash": workspaceDigest(nil)}).Error)
	_, err = store.Read(ctx, scope, p1.RevisionID)
	require.ErrorIs(t, err, ErrWorkspaceUnavailable)
	require.Zero(t, storage.reads.Load())

	// Two independent connections publish different edits against one head.
	raceScope := scope
	raceScope.ProjectID = "race"
	seed := makeFile("draft", "note.md", []byte("one"))
	rootCommit := WorkspaceCommit{Creator: scope.Subject, OperationID: "seed", TurnID: "seed", Files: []WorkspaceFile{seed}}
	base, err := store.Commit(ctx, raceScope, rootCommit)
	require.NoError(t, err)
	results := make(chan error, 2)
	start := make(chan struct{})
	for i, service := range []*WorkspaceManifestStore{store, recovered} {
		update := rootCommit
		update.OperationID = []string{"left", "right"}[i]
		update.ExpectedRevision, update.BaseRevision = base.RevisionID, base.RevisionID
		update.Files = []WorkspaceFile{makeFile("draft", "draft.md", []byte(update.OperationID))}
		go func() { <-start; _, err := service.Commit(ctx, raceScope, update); results <- err }()
	}
	close(start)
	left, right := <-results, <-results
	require.True(t, (left == nil) != (right == nil), "exactly one head change: %v %v", left, right)
	winner, err := store.Read(ctx, raceScope, "")
	require.NoError(t, err)
	require.EqualValues(t, 2, winner.Sequence)

	// A competing delete can win before the attachment transaction. The
	// metadata must be rechecked even if the staged bytes previously existed.
	victim := makeFile("F", "pending.md", []byte("unpublished"))
	raceScope.ProjectID = "delete-race"
	rootCommit.Files = []WorkspaceFile{victim}
	entered, resume := make(chan struct{}), make(chan struct{})
	busy := &workspaceCountingStore{FileService: storage.FileService, beforeRead: func() { close(entered); <-resume }}
	pending := NewWorkspaceManifestStore(db, busy, allow)
	go func() { _, err := pending.Commit(ctx, raceScope, rootCommit); results <- err }()
	select {
	case <-entered:
	case err := <-results:
		t.Fatalf("unexpected early commit: %v", err)
	case <-time.After(10 * time.Second):
		close(resume)
		t.Fatal("provider read stalled")
	}
	deleteErr := storage.DeleteFile(ctx, victim.Resource)
	close(resume)
	require.NoError(t, deleteErr)
	require.ErrorIs(t, <-results, ErrWorkspaceUnavailable)
	_, err = store.Read(ctx, raceScope, "")
	require.ErrorIs(t, err, ErrWorkspaceUnavailable)
}

func TestWorkspaceManifestRejectsUnsafeNames(t *testing.T) {
	for _, name := range []string{"", "/etc/passwd", ".", "../a", "nested/../../a", "x\\y", "a\x00b", "d:/a", "NUL.txt", "folder/aux", ".git/config", "x//y", "name."} {
		require.False(t, safeWorkspacePath(name), name)
	}
	require.True(t, safeWorkspacePath("源文件/图表.xlsx"))
}
