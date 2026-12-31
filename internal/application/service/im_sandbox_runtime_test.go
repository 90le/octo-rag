package service

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Tencent/WeKnora/internal/agent/skills"
	"github.com/Tencent/WeKnora/internal/agent/tools"
	"github.com/Tencent/WeKnora/internal/application/repository"
	"github.com/Tencent/WeKnora/internal/sandbox"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

type imTestBackend struct {
	sandbox.SessionFileStore
	calls    atomic.Int64
	writes   atomic.Int64
	invalid  atomic.Bool
	ensureFn func(context.Context, string, bool) (string, error)
}

type pinningIMBackend struct {
	*projectTurnTestContainer
	pins atomic.Int32
}

// PinIMContainer counts active pins without hiding duplicate releases.
func (b *pinningIMBackend) PinIMContainer(string) func() {
	b.pins.Add(1)
	return func() { b.pins.Add(-1) }
}

type imCommandBackend struct {
	*projectTurnTestContainer
	run    func(context.Context) (*sandbox.ExecuteResult, error)
	output []byte
}

// WriteSessionWorkspaceFile stages the output separately from the persistent tree.
func (b *imCommandBackend) WriteSessionWorkspaceFile(_ context.Context, _, file string, data []byte) error {
	if file != sandbox.SessionOutputRoot+"/report.txt" {
		return sandbox.ErrIMProjectInvalid
	}
	b.output = data
	return nil
}

func (b *imCommandBackend) ExecIMShell(ctx context.Context, _, id, _, workDir string, _ time.Duration, _ map[string]string) (*sandbox.ExecuteResult, error) {
	if !sandbox.IMRequireRunning(ctx) || id != "container-1" {
		return nil, types.ErrIMSandboxDenied
	}
	if workDir == "relative" {
		return nil, errors.New("sandbox: work dir \"relative\" must be absolute")
	}
	return b.run(ctx)
}

func (b *imCommandBackend) ReadSessionFileBounded(_ context.Context, _, _ string, _ int64) ([]byte, error) {
	if b.output != nil {
		return b.output, nil
	}
	return []byte(b.body), nil
}

func TestIMProjectCommandRecoveryCommitsOutput(t *testing.T) {
	f := newIMWorkspaceTestFixture(t)
	a := f.addActor(t, imWorkspaceActorSpec{ProjectOnly: true})
	g, _ := types.IMSandboxGrantFromContext(a.ctx)
	g.AllowShell = true
	ctx, turn, b, _ := openContinuityTurn(withIMSandboxFreshTurn(types.WithIMSandboxGrant(a.ctx, g), true), t, f, 1, "report.txt")
	defer func() { _ = turn.Abort(ctx) }()
	backend := &imCommandBackend{projectTurnTestContainer: b}
	turn.guard.backend = backend
	const output = "/workspace/output/report.txt"
	require.NoError(t, turn.guard.WriteSessionWorkspaceFile(ctx, a.session, output, []byte("ready")))
	for _, noisy := range []bool{false, true} {
		call, status := sandbox.WithIMCommandStatus(ctx)
		backend.run = func(context.Context) (*sandbox.ExecuteResult, error) {
			// The Docker backend supplies these flags via the per-command carrier.
			status.WorkspaceIntact = true
			status.Truncated = noisy
			if noisy {
				return &sandbox.ExecuteResult{Stdout: "head\n[output truncated]\ntail"}, nil
			}
			return &sandbox.ExecuteResult{Killed: true, ExitCode: 124}, nil
		}
		res, err := turn.guard.ExecShellCommand(call, a.session, "job", sandbox.SessionWorkspaceRoot, time.Second, nil)
		require.NoError(t, err)
		require.Equal(t, !noisy, res.Killed)
		require.Equal(t, noisy, status.Truncated)
		require.True(t, status.WorkspaceIntact)
		require.False(t, turn.direct.failed.Load())
		require.Nil(t, turn.direct.failureCause())
	}
	data, err := turn.guard.ReadSessionFile(ctx, a.session, output)
	require.NoError(t, err)
	require.Equal(t, "ready", string(data))
	require.NoError(t, turn.MirrorOutput(ctx, "report.txt", data))
	m, changed, err := turn.Finish(ctx)
	require.NoError(t, err)
	require.True(t, changed)
	require.Len(t, m.Files, 1)
	require.Equal(t, "report.txt", m.Files[0].Path)
	require.Equal(t, digestOf("ready"), m.Files[0].SHA256)
	require.Equal(t, int32(1), b.starts.Load())
}

func TestIMGuardedCommandLifecycle(t *testing.T) {
	for _, scenario := range []string{"timeout", "noisy", "canceled", "revoked", "snapshot", "missing", "unconfirmed", "overflow", "bad_workdir"} {
		t.Run(scenario, func(t *testing.T) {
			f := newIMWorkspaceTestFixture(t)
			a := f.addActor(t, imWorkspaceActorSpec{ProjectOnly: true})
			g, _ := types.IMSandboxGrantFromContext(a.ctx)
			g.AllowShell = true
			ctx, turn, b, _ := openContinuityTurn(withIMSandboxFreshTurn(types.WithIMSandboxGrant(a.ctx, g), true), t, f, 1, "note.md")
			defer func() { _ = types.SealIMSandboxTurn(ctx) }()
			defer func() { _ = turn.Abort(ctx) }()
			backend := &imCommandBackend{projectTurnTestContainer: b}
			turn.guard.backend = backend
			var revoked atomic.Bool
			call, cancel := context.WithCancel(WithIMProjectSourceCheck(ctx, func(context.Context) error {
				if revoked.Load() {
					return types.ErrIMSandboxDenied
				}
				return nil
			}))
			defer cancel()
			backend.run = func(context.Context) (*sandbox.ExecuteResult, error) {
				b.body = "ready"
				switch scenario {
				case "missing":
					return nil, sandbox.ErrIMSandboxNotFound
				case "unconfirmed":
					return nil, sandbox.ErrIMStopUnconfirmed
				case "overflow":
					return nil, errors.Join(types.ErrIMWorkspaceContainerLost, errors.New("stream overflow"))
				case "canceled":
					cancel()
				case "revoked":
					revoked.Store(true)
				case "timeout":
					return &sandbox.ExecuteResult{ExitCode: 124, Killed: true, Stdout: "partial"}, nil
				case "noisy":
					return &sandbox.ExecuteResult{Stdout: "head\n[output truncated]\ntail"}, nil
				}
				return &sandbox.ExecuteResult{}, nil
			}
			run := func() (*sandbox.ExecuteResult, error) {
				return turn.guard.ExecShellCommand(call, a.session, "job", sandbox.SessionWorkspaceRoot, time.Second, nil)
			}
			if scenario == "bad_workdir" {
				res, err := turn.guard.ExecShellCommand(call, a.session, "job", "relative", time.Second, nil)
				require.ErrorContains(t, err, "must be absolute")
				require.NotErrorIs(t, err, types.ErrIMWorkspaceContainerLost)
				require.Nil(t, res)
				require.False(t, turn.direct.failed.Load())
				require.Nil(t, turn.direct.failureCause())
				require.Zero(t, b.stops.Load())
			}
			res, err := run()
			if scenario == "missing" || scenario == "unconfirmed" || scenario == "overflow" {
				require.ErrorIs(t, err, types.ErrIMWorkspaceContainerLost)
				require.ErrorIs(t, err, types.ErrIMSandboxDenied)
				require.True(t, turn.direct.failed.Load())
				turn.direct.markFailedWith(errIMLeaseLost)
				_, err = turn.guard.ListSessionFiles(ctx, a.session, sandbox.SessionOutputRoot)
				require.ErrorIs(t, err, types.ErrIMWorkspaceContainerLost)
				require.NotErrorIs(t, err, types.ErrIMWorkspaceLeaseLost)
				_, changed, err := turn.Finish(ctx)
				require.False(t, changed)
				require.ErrorIs(t, err, types.ErrIMWorkspaceContainerLost)
				require.ErrorIs(t, err, ErrWorkspaceUnavailable)
				return
			}
			if scenario == "revoked" || scenario == "canceled" {
				require.Error(t, err)
				require.NotErrorIs(t, err, types.ErrIMWorkspaceContainerLost)
				require.Nil(t, turn.direct.failureCause())
				require.Nil(t, res)
				require.Positive(t, b.stops.Load())
				return
			}
			require.NoError(t, err)
			require.Equal(t, scenario == "timeout", res.Killed)
			if scenario == "noisy" {
				require.Contains(t, res.Stdout, "truncated")
			}
			if scenario == "snapshot" {
				ensure := b.ensureFn
				b.ensureFn = func(ctx context.Context, _ string, create bool) (string, error) {
					require.False(t, create)
					<-ctx.Done()
					return "", ctx.Err()
				}
				probe, done := sandbox.WithIMOutputSnapshotTimeout(call, 50*time.Millisecond)
				_, err = turn.guard.ListSessionFiles(probe, a.session, sandbox.SessionOutputRoot)
				done()
				require.Error(t, err)
				b.ensureFn = ensure
			}
			require.False(t, turn.direct.failed.Load())
			require.Zero(t, b.stops.Load())
			data, err := turn.guard.ReadSessionFile(call, a.session, sandbox.SessionOutputRoot+"/note.md")
			require.NoError(t, err)
			require.Equal(t, "ready", string(data))
			backend.run = func(context.Context) (*sandbox.ExecuteResult, error) { return &sandbox.ExecuteResult{}, nil }
			next, err := run()
			require.NoError(t, err)
			require.True(t, next.IsSuccess())
			require.Equal(t, int32(1), b.starts.Load())
			require.Zero(t, b.stops.Load())
		})
	}
}

func TestIMSandboxTurnPins(t *testing.T) {
	f := newIMWorkspaceTestFixture(t)
	a := f.addActor(t, imWorkspaceActorSpec{ProjectOnly: true})
	g, _ := types.IMSandboxGrantFromContext(a.ctx)
	g.AllowShell = true
	ctx, turn, b, _ := openContinuityTurn(withIMSandboxFreshTurn(types.WithIMSandboxGrant(a.ctx, g), true), t, f, 1, "note.md")
	defer func() { _ = turn.Abort(ctx) }()
	backend := &pinningIMBackend{projectTurnTestContainer: b}
	turn.guard.backend = backend
	for range 3 {
		_, err := turn.guard.ListSessionFiles(ctx, a.session, sandbox.SessionInputRoot)
		require.NoError(t, err)
		require.Equal(t, int32(1), backend.pins.Load())
	}
	require.NoError(t, turn.grant.TurnBarrier.SealProjectWrites(ctx))
	reader := *turn.guard
	_, err := reader.InspectIMProject(ctx, a.session)
	require.NoError(t, err)
	require.Equal(t, int32(1), backend.pins.Load())
	b.stopFn = func(context.Context, string, string) error {
		require.Equal(t, int32(1), backend.pins.Load())
		return sandbox.ErrIMStopUnconfirmed
	}
	require.ErrorIs(t, types.SealIMSandboxTurn(ctx), sandbox.ErrIMStopUnconfirmed)
	require.Zero(t, backend.pins.Load())
	b.stopFn = nil
	require.NoError(t, types.SealIMSandboxTurn(ctx))
	require.Zero(t, backend.pins.Load())
}

func TestIMProjectBoundReadProbeAfterWrite(t *testing.T) {
	for _, write := range []bool{false, true} {
		f := newIMWorkspaceTestFixture(t)
		a := f.addActor(t, imWorkspaceActorSpec{ProjectOnly: true})
		g, _ := types.IMSandboxGrantFromContext(a.ctx)
		g.AllowShell = true
		parent := withIMSandboxFreshTurn(types.WithIMSandboxGrant(a.ctx, g), true)
		ctx, turn, b, _ := openContinuityTurn(parent, t, f, 1, "note.md")
		backend := &pinningIMBackend{projectTurnTestContainer: b}
		turn.guard.backend = backend
		_, err := turn.guard.ListSessionFiles(ctx, a.session, sandbox.SessionInputRoot)
		require.NoError(t, err)
		if write {
			b.SessionFileStore = newFakeInputStore()
			require.NoError(t, turn.guard.WriteSessionInputFile(ctx, a.session, sandbox.SessionInputRoot+"/note.md", []byte("data")))
		}
		ensure := b.ensureFn
		b.ensureFn = func(context.Context, string, bool) (string, error) { return "", ErrWorkspaceUnavailable }
		_, err = turn.guard.ListSessionFiles(ctx, a.session, sandbox.SessionOutputRoot)
		require.ErrorIs(t, err, ErrWorkspaceUnavailable)
		require.Equal(t, write, turn.direct.failed.Load())
		require.Equal(t, write, errors.Is(err, types.ErrIMWorkspaceContainerLost))
		b.ensureFn = ensure
		if write {
			_, changed, err := turn.Finish(ctx)
			require.Error(t, err)
			require.False(t, changed)
		} else {
			require.NoError(t, turn.Abort(ctx))
		}
		require.NoError(t, types.SealIMSandboxTurn(ctx))
		require.Zero(t, backend.pins.Load())
		assertNoProjectRevision(t, f)
	}
}

func TestIMProjectReadProbeBeforeBinding(t *testing.T) {
	f := newIMWorkspaceTestFixture(t)
	a := f.addActor(t, imWorkspaceActorSpec{ProjectOnly: true})
	g, _ := types.IMSandboxGrantFromContext(a.ctx)
	g.AllowShell = true
	ctx, turn, b, _ := openContinuityTurn(withIMSandboxFreshTurn(types.WithIMSandboxGrant(a.ctx, g), true), t, f, 1, "note.md")
	require.NotNil(t, turn.direct)
	attempts := 0
	b.ensureFn = func(_ context.Context, _ string, create bool) (string, error) {
		require.True(t, create)
		attempts++
		return "", ErrWorkspaceUnavailable // Creation may have succeeded before readback failed.
	}
	_, err := turn.guard.ListSessionFiles(ctx, a.session, sandbox.SessionOutputRoot)
	require.ErrorIs(t, err, ErrWorkspaceUnavailable)
	require.True(t, turn.direct.failed.Load())
	require.NotErrorIs(t, err, types.ErrIMWorkspaceContainerLost)
	_, done, starter, err := turn.grant.TurnBarrier.BeginGuardedProjectStart(ctx, true)
	require.NoError(t, err)
	done()
	require.False(t, starter, "the one-shot creation ticket must stay consumed")
	_, err = turn.guard.ListSessionFiles(ctx, a.session, sandbox.SessionOutputRoot)
	require.Error(t, err)
	require.Equal(t, 1, attempts)
	_, changed, err := turn.Finish(ctx)
	require.ErrorIs(t, err, ErrWorkspaceUnavailable)
	require.False(t, changed)
	assertNoProjectRevision(t, f)
}

func TestIMProjectReadProbeAfterStagedHydration(t *testing.T) {
	f := newIMWorkspaceTestFixture(t)
	a := f.addActor(t, imWorkspaceActorSpec{ProjectOnly: true})
	g, _ := types.IMSandboxGrantFromContext(a.ctx)
	g.AllowShell = true
	parent := withIMSandboxFreshTurn(types.WithIMSandboxGrant(a.ctx, g), true)
	ctx, turn, b, restores := openContinuityTurn(parent, t, f, 1, "note.md")
	backend := &pinningIMBackend{projectTurnTestContainer: b}
	turn.guard.backend = backend
	defer func() { _ = types.SealIMSandboxTurn(ctx) }()
	defer func() { _ = turn.Abort(ctx) }()

	require.NoError(t, turn.guard.WriteWorkingProjectFile(ctx, a.session, projectRoot+"/note.md", []byte("staged"), ""))
	require.Zero(t, b.starts.Load())
	_, err := turn.guard.ListSessionFiles(ctx, a.session, sandbox.SessionInputRoot)
	require.NoError(t, err)
	require.Equal(t, 1, *restores)
	require.Equal(t, "staged", b.body)
	require.Equal(t, int32(1), backend.pins.Load())

	ensure := b.ensureFn
	b.ensureFn = func(call context.Context, _ string, create bool) (string, error) {
		require.False(t, create)
		require.True(t, sandbox.IMRequireRunning(call))
		return "", ErrWorkspaceUnavailable
	}
	_, err = turn.guard.ListSessionFiles(ctx, a.session, sandbox.SessionOutputRoot)
	require.ErrorIs(t, err, ErrWorkspaceUnavailable)
	require.True(t, turn.direct.failed.Load())
	// A later successful lookup must not make the lost working copy committable.
	b.ensureFn = ensure
	_, changed, err := turn.Finish(ctx)
	require.ErrorIs(t, err, ErrWorkspaceUnavailable)
	require.False(t, changed)
	assertNoProjectRevision(t, f)
}

func TestSandboxPreparationErrorPreservesCauseAndStage(t *testing.T) {
	err := sandboxPreparationError("reconcile", context.DeadlineExceeded)
	require.ErrorIs(t, err, context.DeadlineExceeded)
	var stage interface{ SandboxPreparationStage() string }
	require.ErrorAs(t, err, &stage)
	require.Equal(t, "reconcile", stage.SandboxPreparationStage())
	require.NotContains(t, err.Error(), context.DeadlineExceeded.Error())
}

func (b *imTestBackend) EnsureIMSession(ctx context.Context, sid string, create bool) (string, error) {
	return b.ensureWithCreate(ctx, sid, create)
}

func (b *imTestBackend) ensureWithCreate(ctx context.Context, sid string, create bool) (string, error) {
	if b.ensureFn != nil {
		return b.ensureFn(ctx, sid, create)
	}
	if sid != "s-1" {
		return "", errors.New("bad binding")
	}
	p, ok := types.PrincipalFromContext(ctx)
	if !ok || p.ID != "native" || types.IMSandboxPolicyFromContext(ctx) != "policy" {
		b.invalid.Store(true)
	}
	return "container", nil
}
func (b *imTestBackend) StopIMSession(context.Context, string, string) error { return nil }
func (b *imTestBackend) ExecIMShell(
	_ context.Context, sid, id string, _, _ string, _ time.Duration, _ map[string]string,
) (*sandbox.ExecuteResult, error) {
	if sid != "s-1" || id != "container" {
		return nil, errors.New("cross-session")
	}
	b.calls.Add(1)
	return &sandbox.ExecuteResult{ExitCode: 0, Stdout: "backend executed"}, nil
}

func (b *imTestBackend) WriteSessionWorkspaceFiles(
	_ context.Context,
	sid string,
	files []sandbox.SessionWorkspaceFile,
) error {
	if sid != "s-1" || len(files) == 0 {
		return errors.New("invalid staging")
	}
	for _, file := range files {
		if !strings.HasPrefix(file.Path, "/workspace/.skills/alpha/") {
			return errors.New("unapproved staging path")
		}
	}
	b.writes.Add(1)
	return nil
}

func (b *imTestBackend) StageIMSkillBatch(ctx context.Context, sid, id, dir string, files []sandbox.SessionWorkspaceFile, first bool) error {
	if id != "container" || !sandbox.IsIMSkillStaging(ctx) || !first || dir == "" {
		return types.ErrIMSandboxDenied
	}
	return b.WriteSessionWorkspaceFiles(ctx, sid, files)
}

func (b *imTestBackend) VerifyIMSkill(ctx context.Context, sid, id, dir, digest string) (bool, error) {
	if id != "container" || !sandbox.IsIMSkillStaging(ctx) || sid != "s-1" || dir == "" || len(digest) != 64 {
		return false, types.ErrIMSandboxDenied
	}
	return true, nil
}

func (*imTestBackend) ListIMSessionFiles(context.Context, string, string) ([]sandbox.RemoteDirEntry, error) {
	return nil, nil
}

func TestIMActualShellToolRevalidatesPinAndContext(t *testing.T) {
	db := newPinTestDB(t)
	require.NoError(t, db.AutoMigrate(&types.TenantSandboxConfigEntity{}))
	require.NoError(
		t,
		db.Create(
			&types.TenantSandboxConfigEntity{
				ID:          "cfg",
				TenantID:    7,
				Name:        "test",
				SandboxType: "docker",
				Config:      &types.TenantSandboxConfig{SandboxType: "docker"},
			},
		).Error,
	)
	pinner := NewSessionSandboxPinner(db)
	_, err := pinner.Pin(context.Background(), "s-1", SandboxPin{ConfigID: "cfg", TenantID: 7})
	require.NoError(t, err)
	var revoked atomic.Bool
	grant := types.IMSandboxGrant{
		SessionID:          "s-1",
		TenantID:           7,
		ConfigID:           "cfg",
		AllowShell:         true,
		AgentSandboxDigest: "agent",
		Revalidate: func(ctx context.Context) error {
			if revoked.Load() {
				return types.ErrIMSandboxDenied
			}
			p, ok := types.PrincipalFromContext(ctx)
			if !ok || p.ID != "native" {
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
	validated, err := validateIMSandboxPin(ctx, pinner, grant.SessionID, false)
	require.NoError(t, err)
	hash, err := validated.fingerprint()
	require.NoError(t, err)
	backend := &imTestBackend{}
	guard := &imGuardedSandbox{backend: backend, pinner: pinner, configFingerprint: hash}
	var reads atomic.Int64
	require.NoError(t, db.Callback().Query().Before("gorm:query").Register("test:config_reads", func(tx *gorm.DB) {
		if tx.Statement.Table == "tenant_sandbox_configs" {
			reads.Add(1)
		}
	}))
	require.NoError(t, guard.revalidate(ctx, "s-1"))
	require.Equal(t, int64(1), reads.Load(), "validation, workspace kill switch and fingerprint should share one snapshot")
	require.NoError(t, guard.revalidate(ctx, "s-1"))
	require.Equal(t, int64(2), reads.Load(), "never reuse the previous authorization")
	shell := tools.NewShellExecTool(guard, nil)
	run := func(call context.Context, sid string) *types.ToolResult {
		call = tools.WithToolExecContext(call, &tools.ToolExecContext{SessionID: sid})
		r, e := shell.Execute(call, json.RawMessage(`{"command":"printf hello"}`))
		require.NoError(t, e)
		return r
	}
	result := run(ctx, "s-1")
	require.True(t, result.Success, result.Error)
	require.Equal(t, int64(1), backend.calls.Load())
	require.False(t, backend.invalid.Load())
	// Agent engine adds per-call child contexts in parallel. They must preserve
	// the originating native identity and grant rather than system-user secrets.
	var wg sync.WaitGroup
	results := make(chan bool, 2)
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			child, cancel := context.WithTimeout(ctx, time.Second*10)
			defer cancel()
			child = tools.WithToolExecContext(child, &tools.ToolExecContext{SessionID: "s-1"})
			r, e := shell.Execute(child, json.RawMessage(`{"command":"printf hello"}`))
			results <- e == nil && r.Success
		}()
	}
	wg.Wait()
	close(results)
	for ok := range results {
		require.True(t, ok)
	}
	require.Equal(t, int64(3), backend.calls.Load())
	require.False(t, backend.invalid.Load())
	revoked.Store(true)
	require.False(t, run(ctx, "s-1").Success)
	revoked.Store(false)
	require.False(t, run(ctx, "other").Success)
	disabled := grant
	disabled.AllowShell = false
	require.False(t, run(types.WithIMSandboxGrant(ctx, disabled), "s-1").Success)
	require.NoError(t, db.Model(&types.Session{}).Where("id = ?", "s-1").Update("sandbox_config_id", "different").Error)
	require.False(t, run(ctx, "s-1").Success)
	require.Equal(t, int64(3), backend.calls.Load())
}

func TestIMPolicyFingerprintChangesWithSkillsAndAgent(t *testing.T) {
	grant := types.IMSandboxGrant{
		SessionID:          "s",
		TenantID:           7,
		ConfigID:           "cfg",
		AgentSandboxDigest: "agent",
		AllowShell:         true,
		Revalidate:         func(context.Context) error { return nil },
	}
	ctx := types.WithIMSandboxGrant(context.Background(), grant)
	ctx = withIMSandboxConfigBaselineValue(ctx, [32]byte{1})
	a, err := withIMSandboxPolicy(ctx)
	require.NoError(t, err)
	grant.AgentSandboxDigest = "changed"
	b, err := withIMSandboxPolicy(types.WithIMSandboxGrant(ctx, grant))
	require.NoError(t, err)
	require.NotEqual(t, types.IMSandboxPolicyFromContext(a), types.IMSandboxPolicyFromContext(b))
	grant.AllowSkills = true
	_, err = withIMSandboxPolicy(types.WithIMSandboxGrant(ctx, grant))
	require.Error(t, err)
	c := withIMSkillFingerprint(types.WithIMSandboxGrant(ctx, grant), [32]byte{2})
	c, err = withIMSandboxPolicy(c)
	require.NoError(t, err)
	d := withIMSkillFingerprint(types.WithIMSandboxGrant(ctx, grant), [32]byte{3})
	d, err = withIMSandboxPolicy(d)
	require.NoError(t, err)
	require.NotEqual(t, types.IMSandboxPolicyFromContext(c), types.IMSandboxPolicyFromContext(d))
	projectGrant := types.IMSandboxGrant{
		SessionID: "s", TenantID: 7, ConfigID: "cfg", AgentSandboxDigest: "agent",
		Revalidate: func(context.Context) error { return nil },
	}
	projectCtx := func(g types.IMSandboxGrant) context.Context {
		return withIMSandboxConfigBaselineValue(
			types.WithIMSandboxGrant(context.Background(), g),
			[32]byte{1},
		)
	}
	withoutProject, err := withIMSandboxPolicy(projectCtx(projectGrant))
	require.NoError(t, err)
	projectGrant.AllowProject = true
	withProject, err := withIMSandboxPolicy(projectCtx(projectGrant))
	require.NoError(t, err)
	require.NotEqual(t, types.IMSandboxPolicyFromContext(withoutProject), types.IMSandboxPolicyFromContext(withProject))
}

type imSkillRepoFixture struct {
	repository.TenantSkillRepository
	rows []*types.TenantSkillEntity
}

func (r *imSkillRepoFixture) ListSkillsByConfig(
	_ context.Context,
	tenant uint64,
	cfg string,
) ([]*types.TenantSkillEntity, error) {
	if tenant != 7 || cfg != "cfg" {
		return nil, errors.New("wrong config")
	}
	return r.rows, nil
}

type imConfigRepoFixture struct {
	repository.TenantSandboxConfigRepository
	cfg *types.TenantSandboxConfigEntity
}

func (r *imConfigRepoFixture) GetByID(
	_ context.Context,
	tenant uint64,
	cfg string,
) (*types.TenantSandboxConfigEntity, error) {
	if tenant != 7 || cfg != "cfg" {
		return nil, errors.New("wrong config")
	}
	return r.cfg, nil
}

func TestIMSkillSelectionAndCredentialIsolation(t *testing.T) {
	cfg := &types.TenantSandboxConfig{SandboxType: "docker", Docker: &types.DockerSandboxConfig{Image: "base"}}
	cfg.SkillImage = &types.SkillImageConfig{
		SnapshotID:       "installed",
		OwnerFingerprint: sandbox.SkillOwnerFingerprint(cfg),
	}
	rows := []*types.TenantSkillEntity{
		{
			ID:              "a",
			TenantID:        7,
			SandboxConfigID: "cfg",
			Name:            "alpha",
			Enabled:         true,
			Status:          types.SkillStatusReady,
			BundleSHA256:    strings.Repeat("a", 64),
			Envs:            types.SkillEnvVars{{Name: "TOKEN", Value: "system secret"}},
		},
		{
			ID:              "b",
			TenantID:        7,
			SandboxConfigID: "cfg",
			Name:            "beta",
			Enabled:         true,
			Status:          types.SkillStatusReady,
			BundleSHA256:    strings.Repeat("b", 64),
		},
		{
			ID:              "c",
			TenantID:        7,
			SandboxConfigID: "cfg",
			Name:            "off",
			Enabled:         false,
			Status:          types.SkillStatusReady,
			BundleSHA256:    strings.Repeat("c", 64),
		},
	}
	repo := &imSkillRepoFixture{rows: rows}
	svc := &sessionService{
		tenantSkillRepo: repo,
		sandboxConfigRepo: &imConfigRepoFixture{
			cfg: &types.TenantSandboxConfigEntity{ID: "cfg", TenantID: 7, Config: cfg},
		},
	}
	grant := types.IMSandboxGrant{
		SessionID:   "s-1",
		TenantID:    7,
		ConfigID:    "cfg",
		AllowSkills: true,
		Revalidate:  func(context.Context) error { return nil },
	}
	selected, err := svc.approvedIMSkills(context.Background(), grant, "selected", []string{"alpha"})
	require.NoError(t, err)
	require.Len(t, selected, 1)
	require.Equal(t, "alpha", selected[0].Name)
	require.Empty(t, selected[0].Envs)
	require.NotEmpty(t, rows[0].Envs)
	grant.SkillsSelectionMode = "selected"
	grant.SelectedSkillNames = []string{"alpha"}
	runtimeConfig := &types.AgentConfig{SkillsEnabled: true}
	liveCtx, err := svc.withIMSkillsCheck(types.WithIMSandboxGrant(context.Background(), grant), runtimeConfig)
	require.NoError(t, err)
	require.Equal(t, []string{"alpha"}, runtimeConfig.AllowedSkills)
	checker, _ := imSkillRevalidatorFromContext(liveCtx)
	pin := validatedIMPin{grant: grant, config: cfg}
	require.NoError(t, checker(liveCtx, pin))
	other := pin
	other.grant.TenantID++
	require.ErrorIs(t, checker(liveCtx, other), types.ErrIMSandboxDenied)
	repo.rows[0].Enabled = false
	require.Error(t, checker(liveCtx, pin))
	repo.rows[0].Enabled = true
	all, err := svc.approvedIMSkills(context.Background(), grant, "all", nil)
	require.NoError(t, err)
	require.Len(t, all, 2)
	repo.rows[0].BundleSHA256 = ""
	_, err = svc.approvedIMSkills(context.Background(), grant, "selected", []string{"alpha"})
	require.ErrorContains(t, err, "digest")
}

func TestIMEnabledSkillCapabilityWithNoInstalledSkills(t *testing.T) {
	cfg := &types.TenantSandboxConfig{SandboxType: "docker", Docker: &types.DockerSandboxConfig{Image: "base"}}
	svc := &sessionService{
		tenantSkillRepo: &imSkillRepoFixture{},
		sandboxConfigRepo: &imConfigRepoFixture{
			cfg: &types.TenantSandboxConfigEntity{ID: "cfg", TenantID: 7, Config: cfg},
		},
	}
	grant := types.IMSandboxGrant{
		SessionID:           "s-1",
		TenantID:            7,
		ConfigID:            "cfg",
		AllowSkills:         true,
		SkillsSelectionMode: "all",
		Revalidate:          func(context.Context) error { return nil },
	}
	runtimeConfig := &types.AgentConfig{SkillsEnabled: true}
	ctx, err := svc.withIMSkillsCheck(types.WithIMSandboxGrant(context.Background(), grant), runtimeConfig)
	require.NoError(t, err)
	require.False(t, runtimeConfig.SkillsEnabled)
	require.Empty(t, runtimeConfig.TenantSkills)
	checker, _ := imSkillRevalidatorFromContext(ctx)
	require.NoError(t, checker(ctx, validatedIMPin{grant: grant, config: cfg}))
}

func TestIMSkillArchiveRechecksAccessAfterIndexing(t *testing.T) {
	archive := zipBundle(t, map[string]string{"SKILL.md": validSkillMD, "notes.txt": "notes"})
	rows := []*types.TenantSkillEntity{{
		ID: "sk-1", Name: "pdf-tools", TenantID: 7, Enabled: true, Status: types.SkillStatusReady,
		BundleSHA256: skillArchiveSHA256(archive),
	}}
	var accessErr error
	downloads := 0
	source := imStagedSkillSource{
		SkillSource: skills.NewTenantSkillSource(rows, func(*types.TenantSkillEntity) ([]byte, error) {
			downloads++
			return archive, nil
		}),
		authorize: func() error { return accessErr },
	}
	_, err := source.ListSkillFiles("pdf-tools")
	require.NoError(t, err)
	file, err := source.LoadSkillFile("pdf-tools", "notes.txt")
	require.NoError(t, err)
	require.Equal(t, "notes", file.Content)
	require.Empty(t, file.Path)

	accessErr = types.ErrIMSandboxDenied
	_, err = source.ListSkillFiles("pdf-tools")
	require.ErrorIs(t, err, types.ErrIMSandboxDenied)
	file, err = source.LoadSkillFile("pdf-tools", "notes.txt")
	require.ErrorIs(t, err, types.ErrIMSandboxDenied)
	require.Nil(t, file)
	require.Equal(t, 1, downloads)
}

func TestIMApprovedSkillToolStagesAndExecutesOnlySelected(t *testing.T) {
	db := newPinTestDB(t)
	require.NoError(t, db.AutoMigrate(&types.TenantSandboxConfigEntity{}))
	require.NoError(
		t,
		db.Create(
			&types.TenantSandboxConfigEntity{
				ID:          "cfg",
				TenantID:    7,
				Name:        "test",
				SandboxType: "docker",
				Config:      &types.TenantSandboxConfig{SandboxType: "docker"},
			},
		).Error,
	)
	pinner := NewSessionSandboxPinner(db)
	_, err := pinner.Pin(context.Background(), "s-1", SandboxPin{ConfigID: "cfg", TenantID: 7})
	require.NoError(t, err)
	var revoked atomic.Bool
	grant := types.IMSandboxGrant{
		SessionID:   "s-1",
		TenantID:    7,
		ConfigID:    "cfg",
		AllowSkills: true,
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
	ctx = withIMSkillRevalidator(ctx, func(context.Context, validatedIMPin) error {
		if revoked.Load() {
			return errors.New("revoked")
		}
		return nil
	})
	validated, err := validateIMSandboxPin(ctx, pinner, grant.SessionID, false)
	require.NoError(t, err)
	hash, err := validated.fingerprint()
	require.NoError(t, err)
	backend := &imTestBackend{}
	guard := &imGuardedSandbox{backend: backend, pinner: pinner, configFingerprint: hash}
	archive := zipBundle(t, map[string]string{"SKILL.md": validSkillMD, "run.py": "print('ok')", "assets/image.bin": strings.Repeat("x", 1<<20)})
	svc := &agentService{sandboxPinner: pinner}
	config := &types.AgentConfig{TenantSkills: []*types.TenantSkillEntity{{
		ID: "installed", Name: "alpha", TenantID: 7, Enabled: true, Status: types.SkillStatusReady, BundleSHA256: skillArchiveSHA256(archive),
	}}}
	installed := skills.NewTenantSkillSource(config.TenantSkills, func(*types.TenantSkillEntity) ([]byte, error) { return archive, nil })
	require.ErrorIs(t, guard.StageIMSkillBatch(ctx, "s-1", "dir", nil, true), types.ErrIMSandboxDenied)
	check := func() error { return svc.authorizeIMSkillSource(ctx, "s-1") }
	require.ErrorIs(
		t,
		guard.WriteSessionWorkspaceFile(ctx, "s-1", "/workspace/.skills/alpha/run.py", []byte("modified")),
		types.ErrIMSandboxDenied,
	)
	require.ErrorIs(
		t,
		guard.WriteSessionWorkspaceFiles(
			ctx,
			"s-1",
			[]sandbox.SessionWorkspaceFile{{Path: "/workspace/.skills/alpha/run.py"}},
		),
		types.ErrIMSandboxDenied,
	)
	manager := skills.NewManager(
		&skills.ManagerConfig{Enabled: true, AllowedSkills: []string{"alpha"}, StrictStagedIntegrity: true}, guard,
	).
		WithTenantSource(imStagedSkillSource{SkillSource: installed, authorize: check}).
		WithTenantVisibilityGuard(check)
	require.NoError(t, manager.Initialize(ctx))
	require.Len(t, manager.GetAllMetadata(), 1)
	tool := tools.NewIMSkillExecTool(
		manager,
		guard,
		func(call context.Context, name string) error { return svc.authorizeIMSkill(call, "s-1", config, name) },
	)
	result, err := tool.Execute(ctx, json.RawMessage(`{"skill_name":"alpha","script":"run.py","args":["hello"]}`))
	require.NoError(t, err)
	require.True(t, result.Success, result.Error)
	require.Equal(t, int64(1), backend.writes.Load())
	require.Equal(t, int64(1), backend.calls.Load())
	result, err = tool.Execute(ctx, json.RawMessage(`{"skill_name":"beta","script":"run.py"}`))
	require.NoError(t, err)
	require.False(t, result.Success)
	result, err = tool.Execute(ctx, json.RawMessage(`{"skill_name":"alpha","script":"../run.py"}`))
	require.NoError(t, err)
	require.False(t, result.Success)
	revoked.Store(true)
	require.Empty(t, manager.GetAllMetadata())
	result, err = tool.Execute(ctx, json.RawMessage(`{"skill_name":"alpha","script":"run.py"}`))
	require.NoError(t, err)
	require.False(t, result.Success)
	require.Equal(t, int64(1), backend.calls.Load())
}

type imBlockingBackend struct {
	*imTestBackend
	started   chan struct{}
	cancelled chan struct{}
	failStop  bool
}

func (b *imBlockingBackend) ExecIMShell(
	ctx context.Context, _, _, _, _ string, _ time.Duration, _ map[string]string,
) (*sandbox.ExecuteResult, error) {
	close(b.started)
	<-ctx.Done()
	close(b.cancelled)
	if b.failStop {
		return nil, errors.Join(ctx.Err(), sandbox.ErrIMStopUnconfirmed, errors.New("must-not-escape-stderr"))
	}
	return nil, ctx.Err()
}

type imRevokingReadBackend struct {
	*imTestBackend
	revoked *atomic.Bool
	stops   atomic.Int32
}

func (b *imRevokingReadBackend) StopIMSession(_ context.Context, sid, id string) error {
	if sid != "s-1" || id != "container" {
		return errors.New("unexpected target")
	}
	b.stops.Add(1)
	return nil
}

func (b *imRevokingReadBackend) ReadSessionFileBounded(context.Context, string, string, int64) ([]byte, error) {
	b.revoked.Store(true)
	return []byte("must not escape"), nil
}

func TestIMRevocationDuringExecutionCancelsAndSuppressesOutput(t *testing.T) {
	db := newPinTestDB(t)
	require.NoError(t, db.AutoMigrate(&types.TenantSandboxConfigEntity{}))
	require.NoError(
		t,
		db.Create(
			&types.TenantSandboxConfigEntity{
				ID:          "cfg",
				TenantID:    7,
				Name:        "test",
				SandboxType: "docker",
				Config:      &types.TenantSandboxConfig{SandboxType: "docker"},
			},
		).Error,
	)
	pinner := NewSessionSandboxPinner(db)
	_, err := pinner.Pin(context.Background(), "s-1", SandboxPin{ConfigID: "cfg", TenantID: 7})
	require.NoError(t, err)
	var revoked atomic.Bool
	grant := types.IMSandboxGrant{
		SessionID:  "s-1",
		TenantID:   7,
		ConfigID:   "cfg",
		AllowShell: true,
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
	ctx = types.WithIMKnowledgeScope(ctx, nil)
	ctx = types.WithIMSandboxGrant(ctx, grant)
	ctx = types.WithIMSandboxPolicy(ctx, "policy")
	validated, err := validateIMSandboxPin(ctx, pinner, grant.SessionID, false)
	require.NoError(t, err)
	hash, err := validated.fingerprint()
	require.NoError(t, err)
	backend := &imBlockingBackend{
		imTestBackend: &imTestBackend{},
		started:       make(chan struct{}),
		cancelled:     make(chan struct{}),
		failStop:      true,
	}
	guard := &imGuardedSandbox{backend: backend, pinner: pinner, configFingerprint: hash}
	type outcome struct {
		result *sandbox.ExecuteResult
		err    error
	}
	done := make(chan outcome, 1)
	go func() {
		result, err := guard.ExecShellCommand(ctx, "s-1", "long command", "/workspace", time.Minute, nil)
		done <- outcome{result, err}
	}()
	select {
	case <-backend.started:
	case <-time.After(5 * time.Second):
		t.Fatal("backend did not start")
	}
	revoked.Store(true)
	select {
	case result := <-done:
		require.ErrorIs(t, result.err, sandbox.ErrIMStopUnconfirmed)
		require.NotContains(t, result.err.Error(), "must-not-escape-stderr")
		require.Nil(t, result.result)
	case <-time.After(5 * time.Second):
		t.Fatal("revocation did not cancel the running command")
	}
	select {
	case <-backend.cancelled:
	default:
		t.Fatal("backend was not cancelled")
	}
	revoked.Store(false)
	reader := &imRevokingReadBackend{imTestBackend: &imTestBackend{}, revoked: &revoked}
	guard.backend = reader
	data, err := guard.ReadSessionFile(ctx, "s-1", "/workspace/output/file.txt")
	require.Error(t, err)
	require.Nil(t, data, "file data read across revocation must not be returned")
	require.Equal(t, int32(1), reader.stops.Load(), "revocation at the return boundary also stops the bound container")
}

func TestIMSkillRevalidationMonotonicNextTurnEffect(t *testing.T) {
	retentionBefore := 7
	retentionAfter := 14
	cfg := &types.TenantSandboxConfig{
		SandboxType:                   "docker",
		DefaultTimeoutSec:             300,
		TerminalIdleDisconnectSec:     900,
		SkillRollout:                  "next_turn",
		AllocationMode:                "session",
		UserSandboxEmptyRetentionDays: &retentionBefore,
		Docker: &types.DockerSandboxConfig{
			Image:          "office:latest",
			Host:           "unix:///var/run/docker.sock",
			NetworkMode:    "none",
			IdleTTLSeconds: 600,
		},
	}
	cfg.SkillImage = &types.SkillImageConfig{
		SnapshotID:       "snap-1",
		OwnerFingerprint: sandbox.SkillOwnerFingerprint(cfg),
	}
	rows := []*types.TenantSkillEntity{
		{
			ID:                  "sk-ppt",
			TenantID:            7,
			SandboxConfigID:     "cfg",
			CatalogID:           "cat-ppt",
			Name:                "deck-ppt",
			Version:             "1.10.0",
			Enabled:             true,
			Status:              types.SkillStatusReady,
			BundleSHA256:        strings.Repeat("a", 64),
			InstalledSnapshotID: "snap-1",
			Instructions:        "original instructions v1",
		},
	}
	repo := &imSkillRepoFixture{rows: rows}
	svc := &sessionService{
		tenantSkillRepo: repo,
		sandboxConfigRepo: &imConfigRepoFixture{
			cfg: &types.TenantSandboxConfigEntity{ID: "cfg", TenantID: 7, Config: cfg},
		},
	}
	grant := types.IMSandboxGrant{
		SessionID:           "s-1",
		TenantID:            7,
		ConfigID:            "cfg",
		AgentID:             "agent-1",
		AllowSkills:         true,
		SkillsSelectionMode: "all",
		Revalidate:          func(context.Context) error { return nil },
	}
	runtimeConfig := &types.AgentConfig{SkillsEnabled: true}
	liveCtx, err := svc.withIMSkillsCheck(types.WithIMSandboxGrant(context.Background(), grant), runtimeConfig)
	require.NoError(t, err)
	require.True(t, runtimeConfig.SkillsEnabled)
	require.Len(t, runtimeConfig.TenantSkills, 1)
	require.Equal(t, "deck-ppt", runtimeConfig.TenantSkills[0].Name)
	checker, ok := imSkillRevalidatorFromContext(liveCtx)
	require.True(t, ok)

	// 1. Operational sandbox knobs do not change the security fingerprint.
	fpBefore, err := (validatedIMPin{grant: grant, config: cfg}).fingerprint()
	require.NoError(t, err)
	tuned := *cfg
	tuned.DefaultTimeoutSec = 600
	tuned.TerminalIdleDisconnectSec = 1800
	tuned.SkillRollout = "new_session"
	tuned.AllocationMode = ""
	tuned.UserSandboxEmptyRetentionDays = &retentionAfter
	tunedDocker := *cfg.Docker
	tunedDocker.IdleTTLSeconds = 1200
	tuned.Docker = &tunedDocker
	fpAfter, err := (validatedIMPin{grant: grant, config: &tuned}).fingerprint()
	require.NoError(t, err)
	require.Equal(t, fpBefore, fpAfter)

	// Security-relevant sandbox changes still alter the fingerprint.
	unsafe := tuned
	unsafeDocker := *tuned.Docker
	unsafeDocker.NetworkMode = "bridge"
	unsafe.Docker = &unsafeDocker
	fpUnsafe, err := (validatedIMPin{grant: grant, config: &unsafe}).fingerprint()
	require.NoError(t, err)
	require.NotEqual(t, fpBefore, fpUnsafe)

	// 2. Editing an admitted Skill's instructions must NOT abort an in-flight turn.
	repo.rows[0].Instructions = "updated instructions v2 — batch edit rules"
	require.NoError(t, checker(liveCtx, validatedIMPin{grant: grant, config: &tuned}))

	// 3. Enabling another unrelated Skill (widening) must NOT abort an in-flight turn,
	// and re-entering withIMSkillsCheck must NOT leak the newly added Skill into cfg.
	repo.rows = append(repo.rows, &types.TenantSkillEntity{
		ID:                  "sk-excel",
		TenantID:            7,
		SandboxConfigID:     "cfg",
		CatalogID:           "cat-excel",
		Name:                "excel-pro",
		Version:             "1.0.0",
		Enabled:             true,
		Status:              types.SkillStatusReady,
		BundleSHA256:        strings.Repeat("b", 64),
		InstalledSnapshotID: "snap-1",
		Instructions:        "excel instructions",
	})
	require.NoError(t, checker(liveCtx, validatedIMPin{grant: grant, config: &tuned}))
	secondCfg := &types.AgentConfig{SkillsEnabled: true}
	_, err = svc.withIMSkillsCheck(liveCtx, secondCfg)
	require.NoError(t, err)
	require.True(t, secondCfg.SkillsEnabled)
	require.Len(t, secondCfg.TenantSkills, 1)
	require.Equal(t, "deck-ppt", secondCfg.TenantSkills[0].Name)

	// Empty admitted set must also stay frozen when a Skill is later enabled mid-turn.
	emptyRepo := &imSkillRepoFixture{}
	emptySvc := &sessionService{
		tenantSkillRepo:   emptyRepo,
		sandboxConfigRepo: svc.sandboxConfigRepo,
	}
	emptyCfgFirst := &types.AgentConfig{SkillsEnabled: true}
	emptyCtx, err := emptySvc.withIMSkillsCheck(types.WithIMSandboxGrant(context.Background(), grant), emptyCfgFirst)
	require.NoError(t, err)
	require.False(t, emptyCfgFirst.SkillsEnabled)
	require.Empty(t, emptyCfgFirst.TenantSkills)
	emptyRepo.rows = append(emptyRepo.rows, repo.rows[1])
	emptyCfgSecond := &types.AgentConfig{SkillsEnabled: true}
	_, err = emptySvc.withIMSkillsCheck(emptyCtx, emptyCfgSecond)
	require.NoError(t, err)
	require.False(t, emptyCfgSecond.SkillsEnabled)
	require.Empty(t, emptyCfgSecond.TenantSkills)

	// 4. Security revocations on an admitted Skill MUST immediately fail closed with ErrIMSandboxDenied.
	repo.rows[0].Enabled = false
	err = checker(liveCtx, validatedIMPin{grant: grant, config: &tuned})
	require.ErrorIs(t, err, types.ErrIMSandboxDenied)
	repo.rows[0].Enabled = true

	repo.rows[0].BundleSHA256 = strings.Repeat("f", 64)
	err = checker(liveCtx, validatedIMPin{grant: grant, config: &tuned})
	require.ErrorIs(t, err, types.ErrIMSandboxDenied)
	repo.rows[0].BundleSHA256 = strings.Repeat("a", 64)

	repo.rows[0].InstalledSnapshotID = "snap-2"
	err = checker(liveCtx, validatedIMPin{grant: grant, config: &tuned})
	require.ErrorIs(t, err, types.ErrIMSandboxDenied)
	repo.rows[0].InstalledSnapshotID = "snap-1"
	require.NoError(t, checker(liveCtx, validatedIMPin{grant: grant, config: &tuned}))
}
