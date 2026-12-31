package service

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/Tencent/WeKnora/internal/application/repository"
	filesvc "github.com/Tencent/WeKnora/internal/application/service/file"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

type workspaceOutput struct{ bytes.Buffer }

func (*workspaceOutput) Close() error { return nil }

func workspaceEdit(id, body string, deps ...string) WorkspaceDelta {
	return WorkspaceDelta{FileID: id, Path: "project/" + id + ".txt", Kind: "document", Size: int64(len(body)), SHA256: workspaceDigest([]byte(body)), DependsOn: deps, Open: func() (io.ReadCloser, error) { return io.NopCloser(bytes.NewBufferString(body)), nil }}
}

func workspaceRequest(base string, byteLimit int64, load ...string) WorkspaceTurnRequest {
	return WorkspaceTurnRequest{OperationID: uuid.NewString(), LeaseID: uuid.NewString(), TurnID: uuid.NewString(), ReservedBytes: byteLimit, ScratchBytes: 1024, LoadIDs: load, BaseRevision: base, ExpectedRevision: base, ExpiresAt: time.Now().Add(time.Hour)}
}

func workingFence(ctx context.Context) error { return ctx.Err() }

func TestWorkspaceTurnRestoreAndReconcile(t *testing.T) {
	db, ctx, _, admit := workspaceAccessFixture(t)
	root := t.TempDir()
	open := func() (*WorkspaceManifestStore, WorkspaceScope) {
		files := filesvc.NewResourceCatalogFileService(filesvc.NewLocalFileService(root, ""), NewResourceCatalog(repository.NewResourceRepository(db)))
		s, sc, err := OpenWorkspaceProject(ctx, db, files, "project", nil, admit)
		require.NoError(t, err)
		return s, sc
	}
	store, scope := open()
	req := workspaceRequest("", 100)
	turn, err := store.BeginTurn(ctx, scope, req, workingFence, nil)
	require.NoError(t, err)
	files := []WorkspaceDelta{workspaceEdit("A", "report", "B"), workspaceEdit("B", "data"), workspaceEdit("C", "unchanged")}
	p1, err := turn.Save(ctx, files)
	require.NoError(t, err)
	require.EqualValues(t, 1, p1.Sequence)
	store, scope = open()
	req.LeaseID = uuid.NewString()
	again, err := store.BeginTurn(ctx, scope, req, workingFence, nil)
	require.NoError(t, err)
	for i := range files {
		files[i].Open = func() (io.ReadCloser, error) { t.Fatal("replay reopened a file"); return nil, nil }
	}
	got, err := again.Save(ctx, files)
	require.NoError(t, err)
	require.Equal(t, p1.RevisionID, got.RevisionID)
	_, err = again.Save(ctx, []WorkspaceDelta{workspaceEdit("A", "replacement")})
	require.ErrorIs(t, err, ErrWorkspaceConflict)
	req = workspaceRequest(p1.RevisionID, 100, "A")
	turn, err = store.BeginTurn(ctx, scope, req, workingFence, nil)
	require.NoError(t, err)
	restored := map[string]*workspaceOutput{}
	require.NoError(t, turn.Restore(ctx, func(f WorkspaceFile) (io.WriteCloser, error) {
		require.Empty(t, f.Resource)
		restored[f.FileID] = &workspaceOutput{}
		return restored[f.FileID], nil
	}))
	require.Len(t, restored, 2)
	require.Equal(t, "report", restored["A"].String())
	require.Equal(t, "data", restored["B"].String())
	p2, err := turn.Save(ctx, []WorkspaceDelta{workspaceEdit("A", "new", "B"), workspaceEdit("B", "table")})
	require.NoError(t, err)
	require.Equal(t, p1.Files[2], p2.Files[2])
	require.Equal(t, p2.Files[1].VersionID, p2.Files[0].Dependencies["B"])
	require.NotEqual(t, p1.Files[1].VersionID, p2.Files[1].VersionID)
	usage := func(want int64) {
		n, err := store.Usage(ctx, scope)
		require.NoError(t, err)
		require.Equal(t, want, n)
		var rows []workspaceUsage
		require.NoError(t, db.Where("tenant_id=7").Find(&rows).Error)
		require.Len(t, rows, 3)
		for _, row := range rows {
			require.Equal(t, want, row.UsedBytes)
		}
	}
	usage(27)
	require.NoError(t, store.Retire(ctx, scope, p1.RevisionID))
	require.NoError(t, store.Retire(ctx, scope, p1.RevisionID))
	usage(17)
	// Simulate an old installation with claims and no counters.
	require.NoError(t, db.Exec("DELETE FROM octo_workspace_usage").Error)
	next, err := store.BeginTurn(ctx, scope, workspaceRequest(p2.RevisionID, 20), workingFence, nil)
	require.NoError(t, err)
	usage(17)
	require.NoError(t, next.Abort(ctx))
}

func TestWorkspaceTurnReplaysCommittedOperationAfterLostReply(t *testing.T) {
	db, ctx, _, admit := workspaceAccessFixture(t)
	files := filesvc.NewResourceCatalogFileService(
		filesvc.NewLocalFileService(t.TempDir(), ""), NewResourceCatalog(repository.NewResourceRepository(db)),
	)
	store, scope, err := OpenWorkspaceProject(ctx, db, files, "replay", nil, admit)
	require.NoError(t, err)
	_, executed, err := store.CommittedTurn(ctx, scope, "missing-operation", "missing-turn")
	require.NoError(t, err)
	require.False(t, executed)
	req := workspaceRequest("", 32)
	req.TurnID = "assistant-replay"
	turn, err := store.BeginTurn(ctx, scope, req, workingFence, nil)
	require.NoError(t, err)
	first, err := turn.Save(ctx, []WorkspaceDelta{workspaceEdit("A", "one")})
	require.NoError(t, err)

	receipt, executed, err := store.CommittedTurn(ctx, scope, req.OperationID, req.TurnID)
	require.NoError(t, err)
	require.True(t, executed)
	require.Equal(t, first.RevisionID, receipt.RevisionID)
	_, _, err = store.CommittedTurn(ctx, scope, req.OperationID, "different-turn")
	require.ErrorIs(t, err, ErrWorkspaceConflict)
	_, executed, err = store.CommittedTurn(ctx, scope, "missing-operation", req.TurnID)
	require.NoError(t, err)
	require.False(t, executed)

	// The commit reply was lost after the head advanced. Replaying the exact
	// same request under a fresh lease returns the original receipt.
	retry := req
	retry.LeaseID = uuid.NewString()
	retry.ExpiresAt = time.Now().Add(2 * time.Hour)
	again, err := store.BeginTurn(ctx, scope, retry, workingFence, nil)
	require.NoError(t, err)
	require.NotNil(t, again.receipt)
	replayed, err := again.Save(ctx, []WorkspaceDelta{workspaceEdit("A", "one")})
	require.NoError(t, err)
	require.Equal(t, first.RevisionID, replayed.RevisionID)
	_, err = again.Save(ctx, []WorkspaceDelta{workspaceEdit("A", "different")})
	require.ErrorIs(t, err, ErrWorkspaceConflict)

	// Reusing the operation identity with different server-owned parameters
	// must remain a conflict; the explicit committed-receipt lookup above is
	// the only reconciliation path after a lost reply.
	different := retry
	different.BaseRevision, different.ExpectedRevision = first.RevisionID, first.RevisionID
	_, err = store.BeginTurn(ctx, scope, different, workingFence, nil)
	require.ErrorIs(t, err, ErrWorkspaceConflict)
	head, err := store.Read(ctx, scope, "")
	require.NoError(t, err)
	require.Equal(t, first.RevisionID, head.RevisionID)
}

func TestWorkspaceAuditedReadSerializesWithLeaseRenew(t *testing.T) {
	db, ctx, _, admit := workspaceAccessFixture(t)
	files := filesvc.NewResourceCatalogFileService(
		filesvc.NewLocalFileService(t.TempDir(), ""), NewResourceCatalog(repository.NewResourceRepository(db)),
	)
	store, scope, err := OpenWorkspaceProject(ctx, db, files, "serialize", nil, admit)
	require.NoError(t, err)
	seed, err := store.BeginTurn(ctx, scope, workspaceRequest("", 32), workingFence, nil)
	require.NoError(t, err)
	base, err := seed.Save(ctx, []WorkspaceDelta{workspaceEdit("A", "one")})
	require.NoError(t, err)
	req := workspaceRequest(base.RevisionID, 0, base.Files[0].FileID)
	req.ReserveActualBytes = true
	turn, err := store.BeginTurn(ctx, scope, req, workingFence, nil)
	require.NoError(t, err)
	t.Cleanup(func() { _ = turn.Abort(ctx) })

	inside := make(chan struct{})
	release := make(chan struct{})
	readDone := make(chan error, 1)
	go func() {
		readDone <- store.within(ctx, scope, "read", func(*gorm.DB, workspaceHead) error {
			close(inside)
			<-release
			return nil
		})
	}()
	<-inside
	renewDone := make(chan error, 1)
	go func() { renewDone <- turn.Renew(ctx, time.Hour) }()
	select {
	case err := <-renewDone:
		t.Fatalf("renew completed while an audited SQLite read transaction was open: %v", err)
	case <-time.After(200 * time.Millisecond):
	}
	close(release)
	require.NoError(t, <-readDone)
	select {
	case err := <-renewDone:
		require.NoError(t, err)
	case <-time.After(6 * time.Second):
		t.Fatal("lease renewal did not complete after the audited read committed")
	}
}

func TestWorkspaceTurnFencesAndCleanup(t *testing.T) {
	db, ctx, _, admit := workspaceAccessFixture(t)
	root := t.TempDir()
	files := filesvc.NewResourceCatalogFileService(filesvc.NewLocalFileService(root, ""), NewResourceCatalog(repository.NewResourceRepository(db)))
	s, scope, err := OpenWorkspaceProject(ctx, db, files, "project", nil, admit)
	require.NoError(t, err)
	first, err := s.BeginTurn(ctx, scope, workspaceRequest("", 20), workingFence, nil)
	require.NoError(t, err)
	p1, err := first.Save(ctx, []WorkspaceDelta{workspaceEdit("one", "old1"), workspaceEdit("two", "old2")})
	require.NoError(t, err)
	for _, failure := range []string{"corrupt", "stop", "lease", "expired", "binding", "latelease", "malformed", "scratch", "runtime"} {
		t.Run(failure, func(t *testing.T) {
			stopped, cancel := context.WithCancel(ctx)
			defer cancel()
			current := true
			req := workspaceRequest(p1.RevisionID, 16, "one")
			if failure == "scratch" {
				req.ScratchBytes = 2
			}
			if failure == "runtime" {
				req.Runtime = &WorkspaceRuntime{SkillID: "office", BundleSHA256: workspaceDigest([]byte("pkg")), EnvironmentFingerprint: workspaceDigest([]byte("old"))}
			}
			turn, err := s.BeginTurn(ctx, scope, req, func(context.Context) error {
				if !current {
					return errors.New("lost")
				}
				return nil
			}, nil)
			if failure == "runtime" {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)
			changes := []WorkspaceDelta{workspaceEdit("one", "new1"), workspaceEdit("two", "new2")}
			read := changes[1].Open
			changes[1].Open = func() (io.ReadCloser, error) {
				switch failure {
				case "corrupt":
					return io.NopCloser(bytes.NewBufferString("damaged")), nil
				case "stop":
					cancel()
				case "lease":
					current = false
				case "expired":
					require.NoError(t, turn.write.query(db).UpdateColumn("expires_at", time.Now().Add(-time.Hour)).Error)
				}
				return read()
			}
			switch failure {
			case "latelease":
				// Simulate takeover after the claim and binding writes, before the head CAS.
				require.NoError(t, db.Exec("CREATE TRIGGER revoke_lease AFTER INSERT ON resource_bindings BEGIN UPDATE octo_workspace_writes SET lease_id='new-owner' WHERE state='active'; END").Error)
				defer func() { require.NoError(t, db.Exec("DROP TRIGGER revoke_lease").Error) }()
			case "binding":
				require.NoError(t, db.Exec("CREATE TRIGGER fail_link BEFORE INSERT ON resource_bindings BEGIN SELECT RAISE(ABORT,'lost'); END").Error)
				defer func() { require.NoError(t, db.Exec("DROP TRIGGER fail_link").Error) }()
			case "malformed":
				changes[1].Path = "../escape"
			case "scratch":
				err = turn.Restore(ctx, func(WorkspaceFile) (io.WriteCloser, error) { t.Fatal("scratch preflight missed"); return nil, nil })
				require.Error(t, err)
			}
			if failure != "scratch" {
				_, err = turn.Save(stopped, changes)
				require.Error(t, err)
			}
			require.NoError(t, turn.Abort(stopped))
			require.NoError(t, turn.Abort(stopped))
			head, err := s.Read(ctx, scope, "")
			require.NoError(t, err)
			require.Equal(t, p1.RevisionID, head.RevisionID)
			objects, err := os.ReadDir(filepath.Join(root, "7", "workspace"))
			require.NoError(t, err)
			require.Len(t, objects, 2)
			usage, err := s.Usage(ctx, scope)
			require.NoError(t, err)
			require.EqualValues(t, 8, usage)
		})
	}
	// A process died between provider writes and the publication transaction.
	orphan, err := s.BeginTurn(ctx, scope, workspaceRequest(p1.RevisionID, 50), workingFence, nil)
	require.NoError(t, err)
	change := workspaceEdit("three", "orphan")
	c := WorkspaceCommit{Creator: scope.Subject, OperationID: orphan.request.OperationID, TurnID: orphan.request.TurnID, BaseRevision: p1.RevisionID, ExpectedRevision: p1.RevisionID}
	staged, err := orphan.plan(ctx, &c, []WorkspaceDelta{change}, "dead")
	require.NoError(t, err)
	require.NoError(t, orphan.upload(ctx, change, staged["three"]))
	require.NoError(t, orphan.write.query(db).UpdateColumn("expires_at", time.Now().UTC().Add(-time.Hour)).Error)
	require.NoError(t, s.ReconcileWrites(ctx, scope))
	require.NoError(t, s.ReconcileWrites(ctx, scope))
	objects, err := os.ReadDir(filepath.Join(root, "7", "workspace"))
	require.NoError(t, err)
	require.Len(t, objects, 2)
	var n int64
	require.NoError(t, db.Model(&types.StoredResource{}).Count(&n).Error)
	require.EqualValues(t, 2, n)
	// A regular replacement with identical bytes must not authorize a link.
	if runtime.GOOS != "windows" {
		dir := filepath.Join(root, "7", "workspace")
		key := filepath.Join(dir, objects[0].Name())
		moved := filepath.Join(dir, "moved")
		require.NoError(t, os.Rename(key, moved))
		require.NoError(t, os.Symlink("moved", key))
		_, err = s.Read(ctx, scope, "")
		require.Error(t, err)
	}
}

func TestWorkspaceTurnQuotaAndStaleWriter(t *testing.T) {
	db, ctx, files, admit := workspaceAccessFixture(t)
	byteLimit := int64(20)
	limited := func(ctx context.Context, tx *gorm.DB, s WorkspaceScope, action string, m *WorkspaceManifest) (WorkspacePolicyInput, error) {
		in, err := admit(ctx, tx, s, action, m)
		in.HardLimits.UserBytes = &byteLimit
		return in, err
	}
	a, sc, err := OpenWorkspaceProject(ctx, db, files, "a", nil, limited)
	require.NoError(t, err)
	b, other, err := OpenWorkspaceProject(ctx, db.Session(&gorm.Session{NewDB: true}), files, "b", nil, limited)
	require.NoError(t, err)
	hold, err := a.BeginTurn(ctx, sc, workspaceRequest("", 16), workingFence, nil)
	require.NoError(t, err)
	_, err = b.BeginTurn(ctx, other, workspaceRequest("", 5), workingFence, nil)
	require.Error(t, err)
	byteLimit = 3
	_, err = hold.Save(ctx, []WorkspaceDelta{workspaceEdit("A", "1234")})
	require.Error(t, err)
	require.NoError(t, hold.Abort(ctx))
	byteLimit = 20
	old, err := a.BeginTurn(ctx, sc, workspaceRequest("", 10), workingFence, nil)
	require.NoError(t, err)
	winner, err := a.BeginTurn(ctx, sc, workspaceRequest("", 10), workingFence, nil)
	require.NoError(t, err)
	saved, err := winner.Save(ctx, []WorkspaceDelta{workspaceEdit("A", "1234")})
	require.NoError(t, err)
	_, err = old.Save(ctx, []WorkspaceDelta{workspaceEdit("A", "old")})
	require.Error(t, err)
	require.NoError(t, old.Abort(ctx))
	head, err := a.Read(ctx, sc, "")
	require.NoError(t, err)
	require.Equal(t, saved.RevisionID, head.RevisionID)
	_, err = b.BeginTurn(ctx, other, workspaceRequest("", 17), workingFence, nil)
	require.Error(t, err)
	last, err := b.BeginTurn(ctx, other, workspaceRequest("", 16), workingFence, nil)
	require.NoError(t, err)
	require.NoError(t, last.Abort(ctx))
	// Independent reservations racing for the same user's remaining 16
	// bytes cannot both reserve 12. No overcommit even across project heads.
	ready := make(chan struct{})
	done := make(chan *WorkspaceTurn, 2)
	reserve := func(store *WorkspaceManifestStore, scope WorkspaceScope, base string) {
		<-ready
		turn, _ := store.BeginTurn(ctx, scope, workspaceRequest(base, 12), workingFence, nil)
		done <- turn
	}
	go reserve(a, sc, saved.RevisionID)
	go reserve(b, other, "")
	close(ready)
	first, second := <-done, <-done
	require.NotEqual(t, first == nil, second == nil)
	if first == nil {
		first = second
	}
	require.NoError(t, first.Abort(ctx))
}

func TestWorkspaceTurnReservesActualChangedBytesAtSave(t *testing.T) {
	db, ctx, files, admit := workspaceAccessFixture(t)
	byteLimit := int64(16)
	limited := func(ctx context.Context, tx *gorm.DB, scope WorkspaceScope, action string, m *WorkspaceManifest) (WorkspacePolicyInput, error) {
		in, err := admit(ctx, tx, scope, action, m)
		in.HardLimits.UserBytes = &byteLimit
		return in, err
	}
	store, scope, err := OpenWorkspaceProject(ctx, db, files, "growth", nil, limited)
	require.NoError(t, err)
	seed, err := store.BeginTurn(ctx, scope, workspaceRequest("", 4), workingFence, nil)
	require.NoError(t, err)
	base, err := seed.Save(ctx, []WorkspaceDelta{workspaceEdit("A", "seed")})
	require.NoError(t, err)

	// Planning restore bytes must not reserve new-storage capacity. The
	// commit grows its fenced reservation by the exact changed bytes.
	req := workspaceRequest(base.RevisionID, 0, "A")
	req.ReserveActualBytes = true
	turn, err := store.BeginTurn(ctx, scope, req, workingFence, nil)
	require.NoError(t, err)
	next, err := turn.Save(ctx, []WorkspaceDelta{workspaceEdit("A", "0123456789")})
	require.NoError(t, err)
	require.Equal(t, int64(10), next.Files[0].Size)
	used, err := store.Usage(ctx, scope)
	require.NoError(t, err)
	require.Equal(t, int64(14), used)

	// A later change that exceeds the remaining quota is rejected without
	// consuming the last committed revision.
	tooBigReq := workspaceRequest(next.RevisionID, 0, "A")
	tooBigReq.ReserveActualBytes = true
	tooBig, err := store.BeginTurn(ctx, scope, tooBigReq, workingFence, nil)
	require.NoError(t, err)
	_, err = tooBig.Save(ctx, []WorkspaceDelta{workspaceEdit("A", "012345678901")})
	require.ErrorIs(t, err, ErrWorkspaceUnavailable)
	require.NoError(t, tooBig.Abort(ctx))
	head, err := store.Read(ctx, scope, "")
	require.NoError(t, err)
	require.Equal(t, next.RevisionID, head.RevisionID)
}

func TestWorkspaceTurnConcurrentRenewSaveAndAbort(t *testing.T) {
	for _, finish := range []string{"save", "abort"} {
		t.Run(finish, func(t *testing.T) {
			db, ctx, _, admit := workspaceAccessFixture(t)
			files := filesvc.NewResourceCatalogFileService(
				filesvc.NewLocalFileService(t.TempDir(), ""), NewResourceCatalog(repository.NewResourceRepository(db)),
			)
			store, scope, err := OpenWorkspaceProject(ctx, db, files, "concurrent", nil, admit)
			require.NoError(t, err)
			turn, err := store.BeginTurn(ctx, scope, workspaceRequest("", 100), workingFence, nil)
			require.NoError(t, err)
			first, done := make(chan error, 1), make(chan error, 1)
			go func() {
				first <- turn.Renew(ctx, time.Hour)
				for range 8 {
					if err := turn.Renew(ctx, time.Hour); err != nil {
						done <- err
						return
					}
				}
				done <- nil
			}()
			require.NoError(t, <-first)
			if finish == "save" {
				_, err = turn.Save(ctx, []WorkspaceDelta{workspaceEdit("A", "report")})
			} else {
				err = turn.Abort(ctx)
			}
			renewErr := <-done
			require.NoError(t, err)
			if finish == "save" || renewErr == nil {
				require.NoError(t, renewErr)
			} else {
				require.ErrorIs(t, renewErr, ErrWorkspaceConflict)
			}
		})
	}
}

func TestWorkspaceTurnRenewExtendsCleanupLeaseAndFences(t *testing.T) {
	db, ctx, _, admit := workspaceAccessFixture(t)
	files := filesvc.NewResourceCatalogFileService(
		filesvc.NewLocalFileService(t.TempDir(), ""), NewResourceCatalog(repository.NewResourceRepository(db)),
	)
	store, scope, err := OpenWorkspaceProject(ctx, db, files, "renew", nil, admit)
	require.NoError(t, err)
	req := workspaceRequest("", 0)
	req.ExpiresAt = time.Now().UTC().Add(time.Minute)
	turn, err := store.BeginTurn(ctx, scope, req, workingFence, nil)
	require.NoError(t, err)
	original := turn.ExpiresAt()

	// Renewal extends only the internal abandoned-reservation lease. It lets
	// an active task run indefinitely without turning that lease into a task
	// deadline.
	require.NoError(t, turn.Renew(ctx, 2*time.Hour))
	extended := turn.ExpiresAt()
	require.True(t, turn.write.ExpiresAt.Equal(original))
	require.True(t, extended.After(original.Add(time.Hour)))

	// A lost live fence cannot extend the abandoned reservation.
	turn.fence = func(context.Context) error { return errors.New("lease lost") }
	require.ErrorIs(t, turn.Renew(ctx, 2*time.Hour), ErrWorkspaceConflict)
	require.True(t, turn.ExpiresAt().Equal(extended))

	// An uncommitted turn releases its reservation explicitly on abort; an
	// abandoned process is reclaimed by the existing expired-write reconciler.
	require.NoError(t, turn.Abort(ctx))
	var row workspaceWrite
	require.NoError(t, db.Where("operation_id=?", req.OperationID).Take(&row).Error)
	require.Equal(t, "aborted", row.State)
	require.Zero(t, row.ReservedBytes)
	require.Zero(t, row.LandedBytes)
}

// This test shares an actual local driver and one database between tenants.
func TestWorkspaceTurnSharedStorage(t *testing.T) {
	db, ctx, files, admit := workspaceAccessFixture(t)
	free := int64(12)
	limited := func(c context.Context, tx *gorm.DB, s WorkspaceScope, a string, m *WorkspaceManifest) (WorkspacePolicyInput, error) {
		in, err := admit(c, tx, s, a, m)
		in.StorageRemaining = free
		return in, err
	}
	first, scope, err := OpenWorkspaceProject(ctx, db, files, "first", nil, limited)
	require.NoError(t, err)
	other := scope
	other.TenantID = 8
	other.SessionID = "session-8"
	secondCtx := types.WithSessionID(workspacePolicyCtx(8, types.TenantRoleAdmin), other.SessionID)
	second := newWorkspaceManifestStore(db, files, func(context.Context, *gorm.DB, WorkspaceScope, string, *WorkspaceManifest) (WorkspaceDecision, error) {
		return WorkspaceDecision{OwnerTenant: 8, CanRead: true, CanWrite: true, Remaining: free, storageRemaining: free, Limits: map[string]int64{"user_bytes": 100, "session_bytes": 100, "tenant_bytes": 100, "file_bytes": 100}}, nil
	})
	hold, err := first.BeginTurn(ctx, scope, workspaceRequest("", 8), workingFence, nil)
	require.NoError(t, err)
	_, err = second.BeginTurn(secondCtx, other, workspaceRequest("", 5), workingFence, nil)
	require.ErrorIs(t, err, ErrWorkspaceUnavailable)
	// A synced file is already reflected by free disk. It must not be counted
	// a second time when a second tenant requests the remaining space.
	data := workspaceEdit("A", "12345678")
	c := WorkspaceCommit{Creator: scope.Subject, OperationID: hold.request.OperationID, TurnID: hold.request.TurnID}
	staged, err := hold.plan(ctx, &c, []WorkspaceDelta{data}, "staged")
	require.NoError(t, err)
	require.NoError(t, hold.upload(ctx, data, staged["A"]))
	free = 4
	remaining, err := second.BeginTurn(secondCtx, other, workspaceRequest("", 4), workingFence, nil)
	require.NoError(t, err)
	require.NoError(t, remaining.Abort(secondCtx))
	require.NoError(t, hold.Abort(ctx))

	// The last bytes of the volume can be settled even if the live backend
	// reports zero free space immediately after upload.
	free = 8
	final, err := first.BeginTurn(ctx, scope, workspaceRequest("", 8), workingFence, nil)
	require.NoError(t, err)
	source := data.Open
	data.Open = func() (io.ReadCloser, error) { free = 0; return source() }
	receipt, err := final.Save(ctx, []WorkspaceDelta{data})
	require.NoError(t, err)
	free = 100
	foreign, different, err := OpenWorkspaceProject(ctx, db, files, "other-project", nil, limited)
	require.NoError(t, err)
	stolen := receipt.WorkspaceCommit
	stolen.OperationID = "adopt"
	_, err = foreign.Commit(ctx, different, stolen)
	require.ErrorIs(t, err, ErrWorkspaceUnavailable)
	seeded, err := foreign.BeginTurn(ctx, different, workspaceRequest("", 4), workingFence, nil)
	require.NoError(t, err)
	own, err := seeded.Save(ctx, []WorkspaceDelta{workspaceEdit("own", "mine")})
	require.NoError(t, err)
	stolen.BaseRevision, stolen.ExpectedRevision = own.RevisionID, own.RevisionID
	_, err = foreign.Commit(ctx, different, stolen)
	require.ErrorIs(t, err, ErrWorkspaceUnavailable)
}

func TestWorkspaceTurnDetachedMaintenance(t *testing.T) {
	db, ctx, _, admit := workspaceAccessFixture(t)
	base := t.TempDir()
	mount := filepath.Join(base, "mounted")
	require.NoError(t, os.Mkdir(mount, 0o700))
	files := filesvc.NewLocalFileService(mount, "")
	store, scope, err := OpenWorkspaceProject(ctx, db, files, "cleanup", nil, admit)
	require.NoError(t, err)
	var interrupted []workspaceWrite
	var handles []string
	for i := 0; i < 3; i++ {
		turn, err := store.BeginTurn(ctx, scope, workspaceRequest("", 10), workingFence, nil)
		require.NoError(t, err)
		change := workspaceEdit("doc", "unfinished")
		c := WorkspaceCommit{Creator: scope.Subject, OperationID: turn.request.OperationID, TurnID: turn.request.TurnID}
		staged, err := turn.plan(ctx, &c, []WorkspaceDelta{change}, "unfinished")
		require.NoError(t, err)
		require.NoError(t, turn.upload(ctx, change, staged["doc"]))
		if i < 2 {
			require.NoError(t, turn.write.query(db).UpdateColumn("expires_at", time.Now().UTC().Add(-time.Hour+time.Duration(i)*time.Minute)).Error)
		}
		interrupted = append(interrupted, turn.write)
		handle, ok := types.ParseResourcePath(staged["doc"].Ref)
		require.True(t, ok)
		handles = append(handles, handle)
	}
	var pinned types.StoredResource
	require.NoError(t, db.Where("handle=?", handles[0]).Take(&pinned).Error)
	binding := types.ResourceBinding{TenantID: scope.TenantID, ResourceID: pinned.ID, OwnerID: "external", OwnerType: types.ResourceOwnerKnowledge, Relation: types.ResourceRelationSourceFile}
	require.NoError(t, db.Create(&binding).Error)
	require.NoError(t, db.Where("id=?", scope.SessionID).Delete(&types.Session{}).Error)
	require.NoError(t, db.Exec("DELETE FROM workspace_policies").Error)
	require.Error(t, store.ReconcileWrites(ctx, scope))
	other := filesvc.NewLocalFileService(t.TempDir(), "")
	require.NotEmpty(t, other.(workspaceDriver).WorkspaceStoreKey(true))
	require.NoError(t, ReconcileWorkspaceWrites(t.Context(), db, other))
	t.Run("same_path_different_volume", func(t *testing.T) {
		const marker = ".octo-workspace-volume"
		driver := files.(workspaceDriver)
		original := driver.WorkspaceStoreKey(false)
		require.Equal(t, interrupted[1].StoreKey, original)
		_, err := files.GetFile(t.Context(), "local://"+marker)
		require.Error(t, err)
		require.Error(t, files.DeleteFile(t.Context(), "local://"+marker))
		require.NoError(t, os.Rename(mount, filepath.Join(base, "original")))
		require.NoError(t, os.Mkdir(mount, 0o700))
		require.Error(t, ReconcileWorkspaceWrites(t.Context(), db, files))
		entries, err := os.ReadDir(mount)
		require.NoError(t, err)
		require.Empty(t, entries, "maintenance must never initialize a missing mount")
		replacement := driver.WorkspaceStoreKey(true)
		require.NotEmpty(t, replacement)
		require.NotEqual(t, original, replacement)
		require.NoError(t, ReconcileWorkspaceWrites(t.Context(), db, files))
		// Even a volume swap after the queue scan must fail at the physical removal boundary.
		key := workspaceAllocationKey(interrupted[1], 0)
		out, err := driver.CreateWorkspaceObject(t.Context(), 7, replacement, key)
		require.NoError(t, err)
		require.NoError(t, out.Close())
		require.Error(t, driver.RemoveWorkspaceObject(t.Context(), 7, original, key))
		require.FileExists(t, filepath.Join(mount, "7", "workspace", key))
		var pending workspaceWrite
		require.NoError(t, interrupted[1].query(db).Take(&pending).Error)
		require.Equal(t, "active", pending.State)
		require.NotEmpty(t, pending.StagedJSON)
		require.NoError(t, os.Rename(mount, filepath.Join(base, "replacement")))
		require.NoError(t, os.Rename(filepath.Join(base, "original"), mount))
		require.Equal(t, original, driver.WorkspaceStoreKey(false))
		require.FileExists(t, filepath.Join(mount, "7", "workspace", key))
	})
	count := func(n int64) {
		var got int64
		require.NoError(t, db.Model(&types.StoredResource{}).Count(&got).Error)
		require.Equal(t, n, got)
	}
	count(3)
	// A foreign reference keeps the first row pinned but cannot starve the
	// next expired row. The third lease is live and must remain untouched.
	require.Error(t, ReconcileWorkspaceWrites(t.Context(), db, files))
	count(2)
	require.NoError(t, db.Where("resource_id=?", pinned.ID).Delete(&types.ResourceBinding{}).Error)
	require.NoError(t, interrupted[0].query(db).UpdateColumn("expires_at", time.Now().UTC().Add(-time.Second)).Error)
	require.NoError(t, ReconcileWorkspaceWrites(t.Context(), db, files))
	require.NoError(t, ReconcileWorkspaceWrites(t.Context(), db, files))
	count(1)
	var active workspaceWrite
	require.NoError(t, interrupted[2].query(db).Take(&active).Error)
	require.Equal(t, "active", active.State)
	require.EqualValues(t, 10, active.LandedBytes)
}
