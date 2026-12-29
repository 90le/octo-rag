package service

import (
	"io"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/Tencent/WeKnora/internal/application/repository"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

func namedProjectFixture(t *testing.T) (*imWorkspaceTestFixture, IMProjectCapabilityInput, *StorageBackendService) {
	t.Helper()
	f, in := imProjectCapabilityFixture(t)
	t.Setenv("LOCAL_STORAGE_BASE_DIR", f.root)
	require.NoError(t, f.db.AutoMigrate(&types.Tenant{}, &types.StorageBackend{}))
	require.NoError(t, f.db.Create(&types.Tenant{ID: 7, Name: "workspace"}).Error)
	for _, backend := range []types.StorageBackend{
		{ID: "backend-a", TenantID: 7, Provider: "local"},
		{ID: "backend-b", TenantID: 7, Provider: "local"},
		{ID: "disabled", TenantID: 7, Provider: "local", Status: types.StorageBackendStatusDisabled},
		{ID: "other-tenant", TenantID: 8, Provider: "local"},
		// An incomplete S3 configuration exercises resolution failure without bucket I/O.
		{ID: "named-s3", TenantID: 7, Provider: "s3"},
	} {
		backend.Name = backend.ID
		require.NoError(t, f.db.Create(&backend).Error)
	}
	setProjectDefault(t, f, "backend-a")
	resolver := NewStorageBackendServiceWithResources(repository.NewStorageBackendRepository(f.db), f.db,
		NewResourceCatalog(repository.NewResourceRepository(f.db)))
	in.StorageResolver = resolver
	return f, in, resolver
}

func setProjectDefault(t *testing.T, f *imWorkspaceTestFixture, id string) {
	t.Helper()
	require.NoError(t, f.db.Model(&types.Tenant{}).Where("id = ?", 7).Update("default_storage_backend_id", id).Error)
}

func namedProjectFiles(t *testing.T, resolver *StorageBackendService, id string) interfaces.FileService {
	t.Helper()
	files, provider, err := resolver.ResolveFileService(t.Context(), &types.Tenant{ID: 7}, id, "", "")
	require.NoError(t, err)
	require.Equal(t, "local", provider)
	return files
}

func namedProjectResource(t *testing.T, f *imWorkspaceTestFixture, ref string) types.StoredResource {
	t.Helper()
	handle, ok := types.ParseResourcePath(ref)
	require.True(t, ok)
	var obj types.StoredResource
	require.NoError(t, f.db.Unscoped().Where("tenant_id=? AND handle=?", 7, handle).Take(&obj).Error)
	return obj
}

func TestIMProjectNamedLocalPersistenceAndResend(t *testing.T) {
	f, in, resolver := namedProjectFixture(t)
	ctx := f.addActor(t, imWorkspaceActorSpec{ProjectOnly: true, ConnectionID: in.ChannelID}).ctx
	require.True(t, ResolveIMProjectCapability(ctx, f.db, f.policy, in))
	files := namedProjectFiles(t, resolver, "")
	store, scope, err := EnsureIMWorkspaceProject(ctx, f.db, files, nil, f.admission())
	require.NoError(t, err)
	v1 := seedIMWorkspace(ctx, t, store, scope, "doc", "first")
	obj := namedProjectResource(t, f, v1.Files[0].Resource)
	require.Equal(t, "backend-a", obj.StorageBackendID)
	require.Regexp(t, "^storage://backend-a/local://7/workspace/[0-9a-f-]{36}$", obj.PhysicalPath)
	store, scope, err = EnsureIMWorkspaceProject(ctx, f.db, namedProjectFiles(t, resolver, ""), nil, f.admission())
	require.NoError(t, err)
	turn, err := store.BeginTurn(ctx, scope, workspaceRequest(v1.RevisionID, 100, "doc"), workingFence, nil)
	require.NoError(t, err)
	var restored workspaceOutput
	require.NoError(t, turn.Restore(ctx, func(file WorkspaceFile) (io.WriteCloser, error) {
		require.Equal(t, "doc.txt", file.Path)
		return &restored, nil
	}))
	require.Equal(t, "first", restored.String())
	change := workspaceEdit("doc", "second")
	change.Path = "doc.txt"
	v2, err := turn.Save(ctx, []WorkspaceDelta{change})
	require.NoError(t, err)
	require.EqualValues(t, 2, v2.Sequence)
	require.NotEqual(t, v1.RevisionID, v2.RevisionID)
	require.Equal(t, "backend-a", namedProjectResource(t, f, v2.Files[0].Resource).StorageBackendID)

	manager := &IMProjectTurnManager{db: f.db, storageResolver: resolver, files: f.files}
	checkResend := func(allowed bool) {
		t.Helper()
		for _, err := range []error{
			manager.VerifyRevision(ctx, v1.RevisionID),
			manager.VerifyOutputRevision(ctx, v1.RevisionID, v1.TurnID, true, false),
		} {
			if allowed {
				require.NoError(t, err)
			} else {
				require.ErrorIs(t, err, ErrWorkspaceUnavailable)
			}
		}
	}
	checkResend(true)
	require.NoError(t, f.db.Model(&types.StorageBackend{}).Where("id=?", "backend-a").Update("status", types.StorageBackendStatusDisabled).Error)
	require.False(t, ResolveIMProjectCapability(ctx, f.db, f.policy, in))
	checkResend(false)
	_, err = store.Read(ctx, scope, v1.RevisionID)
	require.ErrorIs(t, err, ErrWorkspaceUnavailable)
	require.NoError(t, f.db.Model(&types.StorageBackend{}).Where("id=?", "backend-a").Update("status", types.StorageBackendStatusActive).Error)
	setProjectDefault(t, f, "backend-b")
	checkResend(false)
	b := namedProjectFiles(t, resolver, "")
	_, _, err = EnsureIMWorkspaceProject(ctx, f.db, b, nil, f.admission())
	require.ErrorIs(t, err, ErrWorkspaceUnavailable)
	_, err = b.GetFile(withWorkspaceObjectRead(ctx, obj.PhysicalPath), obj.PhysicalPath)
	require.ErrorContains(t, err, "storage backend mismatch")
	// Exercise the manifest guard independently of the earlier project binding check.
	for _, wrong := range []interfaces.FileService{b, f.files} {
		counter := &workspaceCountingStore{FileService: wrong}
		wrongStore := *store
		wrongStore.files = struct {
			*workspaceCountingStore
			workspaceDriver
		}{counter, wrong.(workspaceDriver)}
		_, err = wrongStore.Read(ctx, scope, v1.RevisionID)
		require.ErrorIs(t, err, ErrWorkspaceUnavailable)
		require.Zero(t, counter.reads.Load())
	}
	setProjectDefault(t, f, "backend-a")
	checkResend(true)
}

func stageNamedProject(t *testing.T, f *imWorkspaceTestFixture, files interfaces.FileService, conversation string) (*WorkspaceTurn, workspaceStage) {
	t.Helper()
	ctx := f.addActor(t, imWorkspaceActorSpec{ProjectOnly: true, ConversationID: conversation}).ctx
	store, scope, err := EnsureIMWorkspaceProject(ctx, f.db, files, nil, f.admission())
	require.NoError(t, err)
	turn, err := store.BeginTurn(ctx, scope, workspaceRequest("", 100), workingFence, nil)
	require.NoError(t, err)
	change := workspaceEdit("doc", "unfinished")
	change.Path = "doc.txt"
	c := WorkspaceCommit{Creator: scope.Subject, OperationID: turn.request.OperationID, TurnID: turn.request.TurnID}
	staged, err := turn.plan(ctx, &c, []WorkspaceDelta{change}, "unfinished")
	require.NoError(t, err)
	require.NoError(t, turn.upload(ctx, change, staged["doc"]))
	return turn, staged["doc"]
}

func assertNamedStage(t *testing.T, f *imWorkspaceTestFixture, stage workspaceStage, deleted bool) {
	t.Helper()
	obj := namedProjectResource(t, f, stage.Ref)
	path := filepath.Join(f.root, "7", "workspace", stage.Key)
	if deleted {
		require.Equal(t, types.ResourceStateDeleted, obj.State)
		require.True(t, obj.DeletedAt.Valid)
		require.NoFileExists(t, path)
	} else {
		require.Equal(t, types.ResourceStateActive, obj.State)
		data, err := os.ReadFile(path)
		require.NoError(t, err)
		require.Equal(t, "unfinished", string(data))
	}
}

func TestIMProjectNamedLocalReconcile(t *testing.T) {
	f, _, resolver := namedProjectFixture(t)
	a, b := namedProjectFiles(t, resolver, "backend-a"), namedProjectFiles(t, resolver, "backend-b")
	turn, stage := stageNamedProject(t, f, a, "first")
	other, otherStage := stageNamedProject(t, f, b, "second")
	for _, pending := range []*WorkspaceTurn{turn, other} {
		require.NoError(t, pending.write.query(f.db).UpdateColumn("expires_at", time.Now().UTC().Add(-time.Hour)).Error)
	}
	ctx := t.Context()
	require.ErrorIs(t, other.store.abortWrite(ctx, turn.write, true), ErrWorkspaceUnavailable)
	// Even a supplied B volume must not authorize discarding an A catalog entry.
	forged := turn.write
	forged.StoreKey = other.write.StoreKey
	require.ErrorIs(t, other.store.discard(ctx, f.db, forged, stage), ErrWorkspaceUnavailable)
	assertNamedStage(t, f, stage, false)
	require.NoError(t, ReconcileWorkspaceWrites(ctx, f.db, a))
	assertNamedStage(t, f, stage, true)
	assertNamedStage(t, f, otherStage, false)
	require.NoError(t, ReconcileWorkspaceWrites(ctx, f.db, b))
	assertNamedStage(t, f, otherStage, true)
}

func TestIMProjectNamedLocalMidTurnSwitch(t *testing.T) {
	f, _, resolver := namedProjectFixture(t)
	actor := f.addActor(t, imWorkspaceActorSpec{ProjectOnly: true})
	identity := actor.identity
	identity.Delivery = true
	ctx := types.WithIMWorkspaceIdentity(actor.ctx, identity)
	grant, ok := types.IMSandboxGrantFromContext(ctx)
	require.True(t, ok)
	grant.TurnBarrier = types.NewIMSandboxTurnBarrier()
	ctx = types.WithIMSandboxGrant(ctx, grant)
	manager := &IMProjectTurnManager{db: f.db, storageResolver: resolver}
	files := namedProjectFiles(t, resolver, "")
	admit := manager.admission(files, SandboxPin{TenantID: 7, ConfigID: grant.ConfigID})
	store, scope, err := EnsureIMWorkspaceProject(ctx, f.db, files, nil, admit)
	require.NoError(t, err)
	base := seedIMWorkspace(ctx, t, store, scope, "doc", "first")
	member := base.Files[0]
	require.NoError(t, f.db.AutoMigrate(&types.MessageArtifactRecord{}))
	require.NoError(t, f.db.Create(&types.MessageArtifactRecord{
		ID: "artifact", SessionID: scope.SessionID, MessageID: base.TurnID,
		ContentHash: member.SHA256, URL: member.Resource, FileSize: member.Size,
	}).Error)
	saved := &IMProjectTurn{store: store, scope: scope, committed: base, grant: grant}
	require.NoError(t, saved.VerifyDelivery(ctx, base.RevisionID))
	turn, err := store.BeginTurn(ctx, scope, workspaceRequest(base.RevisionID, 100, "doc"), workingFence, nil)
	require.NoError(t, err)
	active := &IMProjectTurn{store: store, scope: scope, base: base, turn: turn, grant: grant}
	require.NoError(t, active.VerifyDelivery(ctx, base.RevisionID))

	// The same backend ID can also be repointed to another volume.
	t.Setenv("LOCAL_STORAGE_BASE_DIR", t.TempDir())
	require.NotEmpty(t, namedProjectFiles(t, resolver, "").(workspaceDriver).WorkspaceStoreKey(true))
	require.ErrorIs(t, saved.VerifyDelivery(ctx, base.RevisionID), ErrWorkspaceUnavailable)
	t.Setenv("LOCAL_STORAGE_BASE_DIR", f.root)
	require.NoError(t, saved.VerifyDelivery(ctx, base.RevisionID))

	setProjectDefault(t, f, "backend-b")
	require.ErrorIs(t, active.VerifyDelivery(ctx, base.RevisionID), ErrWorkspaceUnavailable)
	require.ErrorIs(t, saved.VerifyDelivery(ctx, base.RevisionID), ErrWorkspaceUnavailable)
	require.ErrorIs(t, saved.BindDelivery(ctx, base.RevisionID, base.TurnID, 0, member.SHA256), ErrWorkspaceUnavailable)
	change := workspaceEdit("doc", "second")
	change.Path = member.Path
	_, err = turn.Save(ctx, []WorkspaceDelta{change})
	require.ErrorIs(t, err, ErrWorkspaceUnavailable)

	setProjectDefault(t, f, "backend-a")
	head, err := store.Head(ctx, scope)
	require.NoError(t, err)
	require.Equal(t, base.RevisionID, head.RevisionID)
	require.NoError(t, saved.VerifyDelivery(ctx, base.RevisionID))
	require.NoError(t, saved.BindDelivery(ctx, base.RevisionID, base.TurnID, 0, member.SHA256))
}

func TestIMProjectDeliveryPinsOriginalVolume(t *testing.T) {
	for _, kind := range []string{"named", "env"} {
		t.Run(kind, func(t *testing.T) {
			f, _, resolver := namedProjectFixture(t)
			manager := &IMProjectTurnManager{db: f.db, files: f.files}
			if kind == "named" {
				manager.storageResolver = resolver
			}
			actor := f.addActor(t, imWorkspaceActorSpec{ProjectOnly: true})
			identity := actor.identity
			identity.Delivery = true
			ctx := types.WithIMWorkspaceIdentity(actor.ctx, identity)
			grant, ok := types.IMSandboxGrantFromContext(ctx)
			require.True(t, ok)
			grant.TurnBarrier = types.NewIMSandboxTurnBarrier()
			ctx = types.WithIMSandboxGrant(ctx, grant)
			start := IMProjectTurnStart{TurnID: "volume-test", Fence: workingFence}
			pin := SandboxPin{TenantID: 7, ConfigID: grant.ConfigID}
			session, err := manager.beginGuarded(ctx, start, nil, grant, pin)
			require.NoError(t, err)
			turn := session.(*IMProjectTurn)
			defer turn.stopRenew()
			edit := workspaceEdit("doc", "first")
			edit.Path = "doc.txt"
			turn.committed, err = turn.turn.Save(ctx, []WorkspaceDelta{edit})
			require.NoError(t, err)
			turn.stopRenew()
			revision := turn.committed.RevisionID
			member := turn.committed.Files[0]
			require.NoError(t, f.db.AutoMigrate(&types.MessageArtifactRecord{}))
			require.NoError(t, f.db.Create(&types.MessageArtifactRecord{
				ID: "artifact", SessionID: actor.session, MessageID: start.TurnID,
				ContentHash: member.SHA256, URL: member.Resource, FileSize: member.Size,
			}).Error)
			require.NoError(t, turn.VerifyDelivery(ctx, revision))
			checkDenied := func() {
				t.Helper()
				require.ErrorIs(t, turn.VerifyDelivery(ctx, revision), ErrWorkspaceUnavailable)
				require.ErrorIs(t, turn.BindDelivery(ctx, revision, start.TurnID, 0, member.SHA256), ErrWorkspaceUnavailable)
			}
			marker := filepath.Join(f.root, ".octo-workspace-volume")
			original, err := os.ReadFile(marker)
			require.NoError(t, err)
			require.NoError(t, os.Remove(marker))
			checkDenied()
			require.NoFileExists(t, marker)
			require.NoError(t, os.WriteFile(marker, []byte(uuid.NewString()), 0o600))
			checkDenied()
			require.NoError(t, os.WriteFile(marker, original, 0o600))
			require.NoError(t, turn.VerifyDelivery(ctx, revision))
			require.NoError(t, turn.BindDelivery(ctx, revision, start.TurnID, 0, member.SHA256))
		})
	}
}
