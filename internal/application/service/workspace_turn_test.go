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

func workspaceRequest(base string, cap int64, load ...string) WorkspaceTurnRequest {
	return WorkspaceTurnRequest{OperationID: uuid.NewString(), LeaseID: uuid.NewString(), TurnID: uuid.NewString(), ReservedBytes: cap, ScratchBytes: 1024, LoadIDs: load, BaseRevision: base, ExpectedRevision: base, ExpiresAt: time.Now().Add(time.Hour)}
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
		require.NoError(t, db.Find(&rows).Error)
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
	cap := int64(20)
	limited := func(ctx context.Context, tx *gorm.DB, s WorkspaceScope, action string, m *WorkspaceManifest) (WorkspacePolicyInput, error) {
		in, err := admit(ctx, tx, s, action, m)
		in.HardLimits.UserBytes = &cap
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
	cap = 3
	_, err = hold.Save(ctx, []WorkspaceDelta{workspaceEdit("A", "1234")})
	require.Error(t, err)
	require.NoError(t, hold.Abort(ctx))
	cap = 20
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
