package service

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Tencent/WeKnora/internal/sandbox"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
)

type imProjectBackend struct {
	*imTestBackend
	stops          atomic.Int32
	starts         atomic.Int32
	projectCalls   atomic.Int32
	ensureDirCalls atomic.Int32
	restoreFn      func(context.Context, string, string, string, string, int64, io.Reader) error
	inspectFn      func(context.Context, string, string) (sandbox.IMProjectSnapshot, error)
	readFn         func(context.Context, string, string, string, string, int64, int64) ([]byte, error)
	startFn        func(context.Context, string, string) error
	stopFn         func(context.Context, string, string) error
}

func (b *imProjectBackend) StopIMSession(ctx context.Context, sid, id string) error {
	b.stops.Add(1)
	if b.stopFn != nil {
		return b.stopFn(ctx, sid, id)
	}
	return b.imTestBackend.StopIMSession(ctx, sid, id)
}

func (b *imProjectBackend) StartIMSession(ctx context.Context, sid, id string) error {
	b.starts.Add(1)
	if b.startFn != nil {
		return b.startFn(ctx, sid, id)
	}
	return nil
}

func (b *imProjectBackend) EnsureSessionDir(context.Context, string, string) error {
	b.ensureDirCalls.Add(1)
	return nil
}

func (b *imProjectBackend) RestoreIMProjectFile(
	ctx context.Context,
	sessionID, sandboxID, relativePath, digest string,
	size int64,
	input io.Reader,
) error {
	b.projectCalls.Add(1)
	if b.restoreFn != nil {
		return b.restoreFn(ctx, sessionID, sandboxID, relativePath, digest, size, input)
	}
	_, err := io.Copy(io.Discard, input)
	return err
}

func (b *imProjectBackend) InspectIMProject(
	ctx context.Context, sessionID, sandboxID string,
) (sandbox.IMProjectSnapshot, error) {
	b.projectCalls.Add(1)
	if b.inspectFn != nil {
		return b.inspectFn(ctx, sessionID, sandboxID)
	}
	return sandbox.IMProjectSnapshot{
		Present: true, TotalBytes: 4, Digest: strings.Repeat("a", 64),
		Files: []sandbox.IMProjectFile{{Path: "deck.txt", Size: 4, SHA256: digestOf("data")}},
	}, nil
}

func (b *imProjectBackend) ReadIMProjectFile(
	ctx context.Context,
	sessionID, sandboxID, relativePath, digest string,
	size, maxBytes int64,
) ([]byte, error) {
	b.projectCalls.Add(1)
	if b.readFn != nil {
		return b.readFn(ctx, sessionID, sandboxID, relativePath, digest, size, maxBytes)
	}
	return []byte("data"), nil
}

func digestOf(value string) string {
	sum := sha256.Sum256([]byte(value))
	return hex.EncodeToString(sum[:])
}

func newIMProjectGuardFixture(t *testing.T) (
	context.Context, *imGuardedSandbox, *imProjectBackend, *atomic.Bool,
) {
	t.Helper()
	db := newPinTestDB(t)
	require.NoError(t, db.AutoMigrate(&types.TenantSandboxConfigEntity{}))
	require.NoError(t, db.Create(&types.TenantSandboxConfigEntity{
		ID: "cfg", TenantID: 7, Name: "project",
		SandboxType: "docker",
		Config:      &types.TenantSandboxConfig{SandboxType: "docker"},
	}).Error)
	pinner := NewSessionSandboxPinner(db)
	_, err := pinner.Pin(context.Background(), "s-1", SandboxPin{ConfigID: "cfg", TenantID: 7})
	require.NoError(t, err)
	var revoked atomic.Bool
	grant := types.IMSandboxGrant{
		SessionID: "s-1", TenantID: 7, ConfigID: "cfg",
		AllowProject: true,
		Revalidate: func(context.Context) error {
			if revoked.Load() {
				return types.ErrIMSandboxDenied
			}
			return nil
		},
	}
	ctx := context.WithValue(context.Background(), types.TenantIDContextKey, uint64(7))
	ctx = types.WithSessionID(ctx, "s-1")
	ctx = types.WithPrincipal(ctx, types.Principal{Type: types.PrincipalIMUser, ID: "native"})
	ctx = types.WithIMKnowledgeScope(ctx, []string{"kb"})
	ctx = types.WithIMSandboxGrant(ctx, grant)
	ctx = types.WithIMSandboxPolicy(ctx, "policy")
	ctx = context.WithValue(ctx, imSandboxFreshTurnKey{}, true)
	validated, err := validateIMSandboxPin(ctx, pinner, "s-1", false)
	require.NoError(t, err)
	fingerprint, err := validated.fingerprint()
	require.NoError(t, err)
	backend := &imProjectBackend{imTestBackend: &imTestBackend{}}
	guard := &imGuardedSandbox{backend: backend, pinner: pinner, configFingerprint: fingerprint}
	return ctx, guard, backend, &revoked
}

func TestIMProjectGuardRequiresQuiescenceAndWrapsAuth(t *testing.T) {
	ctx, guard, backend, _ := newIMProjectGuardFixture(t)
	data := []byte("data")
	digest := digestOf("data")
	require.NoError(t, guard.RestoreIMProjectFile(
		ctx, "s-1", "deck.txt", digest, int64(len(data)), bytes.NewReader(data),
	))
	grant, ok := types.IMSandboxGrantFromContext(ctx)
	require.True(t, ok)
	require.False(t, grant.AllowShell, "project transfer must not reuse Shell permission")
	require.False(t, grant.AllowSkills, "project transfer must not reuse Skill permission")

	require.Error(t, func() error {
		_, err := guard.InspectIMProject(ctx, "s-1")
		return err
	}(), "final project reads are unavailable before writes are quiesced")

	require.NoError(t, grant.TurnBarrier.SealProjectWrites(ctx))
	snapshot, err := guard.InspectIMProject(ctx, "s-1")
	require.NoError(t, err)
	require.True(t, snapshot.Present)
	read, err := guard.ReadIMProjectFile(ctx, "s-1", "deck.txt", digest, int64(len(data)), 1024)
	require.NoError(t, err)
	require.Equal(t, data, read)
	require.Error(t, guard.RestoreIMProjectFile(
		ctx, "s-1", "late.txt", digest, int64(len(data)), bytes.NewReader(data),
	))
	require.NoError(t, types.SealIMSandboxTurn(ctx))
	require.Equal(t, int32(1), backend.stops.Load())
	require.Error(t, guard.RestoreIMProjectFile(
		ctx, "s-1", "after-stop.txt", digest, int64(len(data)), bytes.NewReader(data),
	))
}

func TestIMProjectRequiresExplicitProjectCapability(t *testing.T) {
	ctx, guard, backend, _ := newIMProjectGuardFixture(t)
	grant, ok := types.IMSandboxGrantFromContext(ctx)
	require.True(t, ok)
	grant.AllowShell, grant.AllowSkills, grant.AllowProject = true, true, false
	noProject := types.WithIMSandboxGrant(ctx, grant)
	data := []byte("data")
	digest := digestOf("data")
	require.ErrorIs(t, guard.RestoreIMProjectFile(
		noProject, "s-1", "deck.txt", digest, int64(len(data)), bytes.NewReader(data),
	), types.ErrIMSandboxDenied)
	_, err := guard.InspectIMProject(noProject, "s-1")
	require.ErrorIs(t, err, types.ErrIMSandboxDenied)
	_, err = guard.ReadIMProjectFile(noProject, "s-1", "deck.txt", digest, int64(len(data)), 1024)
	require.ErrorIs(t, err, types.ErrIMSandboxDenied)
	require.Zero(t, backend.projectCalls.Load(), "Shell/Skill flags must not authorize project access")

	require.NoError(t, guard.RestoreIMProjectFile(
		ctx, "s-1", "deck.txt", digest, int64(len(data)), bytes.NewReader(data),
	))
	_, err = guard.ExecShellCommand(ctx, "s-1", "true", "/workspace", time.Second, nil)
	require.ErrorIs(t, err, types.ErrIMSandboxDenied)
	_, err = guard.ExecApprovedSkill(ctx, "s-1", "true", "/workspace", time.Second, nil)
	require.ErrorIs(t, err, types.ErrIMSandboxDenied)
	require.ErrorIs(t, guard.StageIMSkillBatch(ctx, "s-1", "/workspace/.skills/a/"+strings.Repeat("a", 32), nil, true), types.ErrIMSandboxDenied)
	require.ErrorIs(t, guard.WriteSessionWorkspaceFile(
		ctx, "s-1", "/workspace/project/deck.txt", data,
	), types.ErrIMSandboxDenied)
	require.ErrorIs(t, guard.EnsureSessionDir(ctx, "s-1", "/workspace/other"), types.ErrIMSandboxDenied)
	_, err = guard.ListSessionFiles(ctx, "s-1", "/workspace")
	require.ErrorIs(t, err, types.ErrIMSandboxDenied)
	_, err = guard.StatSessionFile(ctx, "s-1", "/workspace/output/a")
	require.ErrorIs(t, err, types.ErrIMSandboxDenied)
	_, err = guard.ReadSessionFile(ctx, "s-1", "/workspace/output/a")
	require.ErrorIs(t, err, types.ErrIMSandboxDenied)
	require.ErrorIs(t, guard.WriteSessionInputFile(ctx, "s-1", "/workspace/input/a", data), types.ErrIMSandboxDenied)
	require.Zero(t, backend.ensureDirCalls.Load())
	require.Equal(t, int32(1), backend.projectCalls.Load())
}

func TestIMProjectOnlyGrantPreparesSandboxContext(t *testing.T) {
	db := newPinTestDB(t)
	require.NoError(t, db.AutoMigrate(&types.TenantSandboxConfigEntity{}))
	require.NoError(t, db.Create(&types.TenantSandboxConfigEntity{
		ID: "cfg", TenantID: 7, Name: "project",
		SandboxType: "docker",
		Config:      &types.TenantSandboxConfig{SandboxType: "docker"},
	}).Error)
	pinner := NewSessionSandboxPinner(db)
	_, err := pinner.Pin(context.Background(), "s-1", SandboxPin{ConfigID: "cfg", TenantID: 7})
	require.NoError(t, err)
	ctx := context.WithValue(context.Background(), types.TenantIDContextKey, uint64(7))
	ctx = types.WithSessionID(ctx, "s-1")
	ctx = types.WithPrincipal(ctx, types.Principal{Type: types.PrincipalIMUser, ID: "native"})
	ctx = types.WithIMKnowledgeScope(ctx, []string{"kb"})
	ctx = types.WithIMSandboxGrant(ctx, types.IMSandboxGrant{
		SessionID: "s-1", TenantID: 7, ConfigID: "cfg", AgentSandboxDigest: "agent",
		AllowProject: true,
		Revalidate:   func(context.Context) error { return nil },
	})
	prepared, err := (&sessionService{sandboxPinner: pinner}).PrepareIMSandboxContext(ctx, true)
	require.NoError(t, err)
	preparedGrant, ok := types.IMSandboxGrantFromContext(prepared)
	require.True(t, ok)
	require.True(t, preparedGrant.AllowProject)
	require.False(t, preparedGrant.AllowShell)
	require.False(t, preparedGrant.AllowSkills)
	require.NotEmpty(t, types.IMSandboxPolicyFromContext(prepared))
}

func TestIMProjectFinalReadWaitsForInFlightWrite(t *testing.T) {
	ctx, guard, backend, _ := newIMProjectGuardFixture(t)
	started := make(chan struct{})
	release := make(chan struct{})
	backend.restoreFn = func(ctx context.Context, _, _, _, _ string, _ int64, _ io.Reader) error {
		close(started)
		select {
		case <-release:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	data := []byte("data")
	digest := digestOf("data")
	writeDone := make(chan error, 1)
	go func() {
		writeDone <- guard.RestoreIMProjectFile(
			ctx, "s-1", "deck.txt", digest, int64(len(data)), bytes.NewReader(data),
		)
	}()
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("project write did not start")
	}
	grant, _ := types.IMSandboxGrantFromContext(ctx)
	quiesceDone := make(chan error, 1)
	go func() { quiesceDone <- grant.TurnBarrier.SealProjectWrites(ctx) }()
	require.Eventually(t, func() bool {
		_, done, err := grant.TurnBarrier.BeginProjectWrite()
		if err == nil {
			done()
			return false
		}
		return true
	}, 5*time.Second, 10*time.Millisecond)
	_, err := guard.InspectIMProject(ctx, "s-1")
	require.Error(t, err, "commit read must wait until the in-flight write is quiescent")
	require.Error(t, guard.RestoreIMProjectFile(
		ctx, "s-1", "new.txt", digest, int64(len(data)), bytes.NewReader(data),
	), "new project writes must be rejected once quiescence begins")
	select {
	case err = <-quiesceDone:
		t.Fatalf("quiescence returned before the write finished: %v", err)
	default:
	}
	close(release)
	require.NoError(t, <-writeDone)
	require.NoError(t, <-quiesceDone)
	snapshot, err := guard.InspectIMProject(ctx, "s-1")
	require.NoError(t, err)
	require.True(t, snapshot.Present)
	read, err := guard.ReadIMProjectFile(ctx, "s-1", "deck.txt", digest, int64(len(data)), 1024)
	require.NoError(t, err)
	require.Equal(t, data, read)
	require.Zero(t, backend.stops.Load(), "container stays alive through final reads")
	require.NoError(t, types.SealIMSandboxTurn(ctx))
	require.Equal(t, int32(1), backend.stops.Load(), "container stops last")
}

func TestIMProjectFinalReadRejectsStoppedOrReplacedContainer(t *testing.T) {
	ctx, guard, backend, _ := newIMProjectGuardFixture(t)
	require.NoError(t, guard.RestoreIMProjectFile(
		ctx, "s-1", "deck.txt", digestOf("data"), 4, bytes.NewReader([]byte("data")),
	))
	grant, _ := types.IMSandboxGrantFromContext(ctx)
	require.NoError(t, grant.TurnBarrier.SealProjectWrites(ctx))

	backend.ensureFn = func(_ context.Context, _ string, create bool) (string, error) {
		require.False(t, create, "final project read must never create or restart a container")
		return "", sandbox.ErrIMSandboxNotFound
	}
	snapshot, err := guard.InspectIMProject(ctx, "s-1")
	require.Error(t, err)
	require.False(t, snapshot.Present)
	_, err = guard.ReadIMProjectFile(ctx, "s-1", "deck.txt", digestOf("data"), 4, 1024)
	require.Error(t, err)

	backend.ensureFn = func(_ context.Context, _ string, create bool) (string, error) {
		require.False(t, create)
		return "replacement", nil
	}
	_, err = guard.InspectIMProject(ctx, "s-1")
	require.ErrorIs(t, err, types.ErrIMSandboxProjectBinding)
}

func TestIMProjectWriteAfterBindRejectsStoppedOrReplacedContainer(t *testing.T) {
	ctx, guard, backend, _ := newIMProjectGuardFixture(t)
	data := []byte("data")
	digest := digestOf("data")
	require.NoError(t, guard.RestoreIMProjectFile(
		ctx, "s-1", "deck.txt", digest, int64(len(data)), bytes.NewReader(data),
	))
	backend.ensureFn = func(_ context.Context, _ string, create bool) (string, error) {
		require.False(t, create, "bound project writes must never create or restart a replacement")
		return "", sandbox.ErrIMSandboxNotFound
	}
	require.Error(t, guard.RestoreIMProjectFile(
		ctx, "s-1", "late.txt", digest, int64(len(data)), bytes.NewReader(data),
	))
	backend.ensureFn = func(_ context.Context, _ string, create bool) (string, error) {
		require.False(t, create)
		return "replacement", nil
	}
	require.ErrorIs(t, guard.RestoreIMProjectFile(
		ctx, "s-1", "late.txt", digest, int64(len(data)), bytes.NewReader(data),
	), types.ErrIMSandboxProjectBinding)
	require.Equal(t, int32(1), backend.projectCalls.Load())
}

func TestIMProjectFirstWriteStartsPreparedContainerBeforeBinding(t *testing.T) {
	ctx, guard, backend, _ := newIMProjectGuardFixture(t)
	data := []byte("data")
	digest := digestOf("data")
	var stopped atomic.Bool
	var ensures, restores atomic.Int32
	backend.ensureFn = func(checkCtx context.Context, _ string, create bool) (string, error) {
		if ensures.Add(1) == 1 {
			require.True(t, create)
			require.False(t, sandbox.IMRequireRunning(checkCtx), "the first project operation may resume a prepared stopped container")
		} else {
			require.False(t, create)
			require.True(t, sandbox.IMRequireRunning(checkCtx), "a bound project operation must require the running container")
			if stopped.Load() {
				return "", sandbox.ErrBoundSandboxChanged
			}
		}
		return "container", nil
	}
	backend.restoreFn = func(call context.Context, _ string, _ string, _ string, _ string, _ int64, _ io.Reader) error {
		restores.Add(1)
		require.True(t, sandbox.IMRequireRunning(call), "helper execution must never restart a stopped container")
		return nil
	}
	require.NoError(t, guard.RestoreIMProjectFile(
		ctx, "s-1", "deck.txt", digest, int64(len(data)), bytes.NewReader(data),
	))
	require.Equal(t, int32(1), backend.starts.Load(), "turn preparation must start the stopped container once before helper execution")
	stopped.Store(true)
	err := guard.RestoreIMProjectFile(
		ctx, "s-1", "late.txt", digest, int64(len(data)), bytes.NewReader(data),
	)
	require.ErrorIs(t, err, sandbox.ErrBoundSandboxChanged)
	require.Equal(t, int32(1), backend.starts.Load(), "a bound container must not be restarted after it stops")
	require.Equal(t, int32(1), restores.Load(), "a stopped bound container must not be resumed or rewritten")
}

func TestIMProjectConcurrentFirstWriteCannotResumeAfterAnotherWrite(t *testing.T) {
	ctx, guard, backend, _ := newIMProjectGuardFixture(t)
	data := []byte("data")
	digest := digestOf("data")
	started := make(chan struct{})
	release := make(chan struct{})
	backend.startFn = func(context.Context, string, string) error {
		close(started)
		<-release
		return nil
	}
	firstDone := make(chan error, 1)
	go func() {
		firstDone <- guard.RestoreIMProjectFile(
			ctx, "s-1", "first.txt", digest, int64(len(data)), bytes.NewReader(data),
		)
	}()
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("first project write did not start preparing its container")
	}
	secondDone := make(chan error, 1)
	go func() {
		secondDone <- guard.RestoreIMProjectFile(
			ctx, "s-1", "second.txt", digest, int64(len(data)), bytes.NewReader(data),
		)
	}()
	select {
	case err := <-secondDone:
		require.Error(t, err, "a concurrent first write must not start while the unique starter is preparing")
	case <-time.After(5 * time.Second):
		t.Fatal("concurrent first project write was not rejected")
	}
	require.Zero(t, backend.projectCalls.Load(), "the concurrent write must not reach the project backend")
	close(release)
	require.NoError(t, <-firstDone)
	require.Equal(t, int32(1), backend.starts.Load())
	require.Equal(t, int32(1), backend.projectCalls.Load())

	backend.ensureFn = func(checkCtx context.Context, _ string, create bool) (string, error) {
		require.False(t, create)
		require.True(t, sandbox.IMRequireRunning(checkCtx), "after any write, project operations must require the running container")
		return "", sandbox.ErrBoundSandboxChanged
	}
	require.ErrorIs(t, guard.RestoreIMProjectFile(
		ctx, "s-1", "late.txt", digest, int64(len(data)), bytes.NewReader(data),
	), sandbox.ErrBoundSandboxChanged)
	require.Equal(t, int32(1), backend.starts.Load(), "an already written bound container must not be restarted")
}

func TestIMProjectGuardChecksBoundLeaseFence(t *testing.T) {
	ctx, guard, backend, _ := newIMProjectGuardFixture(t)
	grant, ok := types.IMSandboxGrantFromContext(ctx)
	require.True(t, ok)
	leaseErr := errors.New("lease lost")
	require.NoError(t, grant.TurnBarrier.BindLeaseCheck(func(context.Context) error { return leaseErr }))
	data := []byte("data")
	require.ErrorIs(t, guard.RestoreIMProjectFile(
		ctx, "s-1", "deck.txt", digestOf("data"), int64(len(data)), bytes.NewReader(data),
	), leaseErr)
	require.Zero(t, backend.projectCalls.Load())
}

func TestIMProjectFirstWriteWithoutFreshTurnRequiresRunning(t *testing.T) {
	ctx, guard, backend, _ := newIMProjectGuardFixture(t)
	ctx = context.WithValue(ctx, imSandboxFreshTurnKey{}, false)
	backend.restoreFn = func(call context.Context, _ string, _ string, _ string, _ string, _ int64, _ io.Reader) error {
		require.True(t, sandbox.IMRequireRunning(call), "without turn preparation a stopped container must not be resumed")
		return nil
	}
	data := []byte("data")
	require.NoError(t, guard.RestoreIMProjectFile(
		ctx, "s-1", "deck.txt", digestOf("data"), int64(len(data)), bytes.NewReader(data),
	))
	require.Zero(t, backend.starts.Load(), "without turn preparation the first write must not start a stopped container")
}

func TestIMProjectSealRejectsStoppedContainerBeforeCommit(t *testing.T) {
	ctx, guard, backend, _ := newIMProjectGuardFixture(t)
	require.NoError(t, guard.RestoreIMProjectFile(
		ctx, "s-1", "deck.txt", digestOf("data"), 4, bytes.NewReader([]byte("data")),
	))
	grant, _ := types.IMSandboxGrantFromContext(ctx)
	backend.ensureFn = func(context.Context, string, bool) (string, error) {
		return "", sandbox.ErrIMSandboxNotFound
	}
	var commits atomic.Int32
	err := grant.TurnBarrier.SealProject(ctx, func(context.Context) error {
		commits.Add(1)
		return nil
	})
	require.Error(t, err)
	require.Zero(t, commits.Load())
}

func TestIMProjectOrdinaryDirectoryCreationRejectsProjectRoot(t *testing.T) {
	ctx, guard, backend, _ := newIMProjectGuardFixture(t)
	for _, path := range []string{
		"/workspace/project", "/workspace/project/nested", "project/sub",
	} {
		require.ErrorIs(t, guard.EnsureSessionDir(ctx, "s-1", path), types.ErrIMSandboxDenied, path)
	}
	require.Zero(t, backend.ensureDirCalls.Load())
}

func TestIMProjectRevocationAndCancellationStopContainer(t *testing.T) {
	for _, mode := range []string{"revocation", "cancellation"} {
		t.Run(mode, func(t *testing.T) {
			ctx, guard, backend, revoked := newIMProjectGuardFixture(t)
			started := make(chan struct{})
			backend.restoreFn = func(ctx context.Context, _, _, _, _ string, _ int64, _ io.Reader) error {
				close(started)
				<-ctx.Done()
				return ctx.Err()
			}
			runCtx := ctx
			var cancel context.CancelFunc
			if mode == "cancellation" {
				runCtx, cancel = context.WithCancel(ctx)
				defer cancel()
			}
			done := make(chan error, 1)
			data := []byte("data")
			go func() {
				done <- guard.RestoreIMProjectFile(
					runCtx, "s-1", "deck.txt", digestOf("data"), int64(len(data)), bytes.NewReader(data),
				)
			}()
			select {
			case <-started:
			case <-time.After(5 * time.Second):
				t.Fatal("project write did not start")
			}
			if mode == "revocation" {
				revoked.Store(true)
			} else {
				cancel()
			}
			select {
			case err := <-done:
				require.Error(t, err)
			case <-time.After(5 * time.Second):
				t.Fatal("interrupted project write did not stop")
			}
			require.GreaterOrEqual(t, backend.stops.Load(), int32(1),
				"revocation or cancellation must stop the bound container")
		})
	}
}

func TestIMProjectRetainStopRetryKeepsBarrierSealedUntilConfirmed(t *testing.T) {
	barrier := types.NewIMSandboxTurnBarrier()
	ctx := types.WithIMSandboxGrant(context.Background(), types.IMSandboxGrant{
		SessionID: "s-1", TenantID: 7, ConfigID: "cfg",
		Revalidate: func(context.Context) error { return nil }, TurnBarrier: barrier,
	})
	var calls atomic.Int32
	retainIMStopRetry(ctx, "s-1", func(context.Context) error {
		if calls.Add(1) == 1 {
			return sandbox.ErrIMStopUnconfirmed
		}
		return nil
	})
	require.ErrorIs(t, types.SealIMSandboxTurn(ctx), sandbox.ErrIMStopUnconfirmed)
	_, _, err := barrier.BeginProjectWrite()
	require.Error(t, err, "failed stop must leave the barrier sealed")
	require.NoError(t, types.SealIMSandboxTurn(ctx))
	require.Equal(t, int32(2), calls.Load())
}
