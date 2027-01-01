package service

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/Tencent/WeKnora/internal/sandbox"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
)

func TestIMProjectTurnTransientRenewalFailure(t *testing.T) {
	turn := &IMProjectTurn{turn: &WorkspaceTurn{}, direct: &SessionWorkspaceFileStore{}}
	turn.turn.expiresAt.Store(time.Now().Add(time.Minute).UnixNano())
	require.False(t, turn.recordRenewFailure(ErrWorkspaceUnavailable, 1))
	require.False(t, turn.direct.failed.Load())
	turn.turn.expiresAt.Store(time.Now().Add(-time.Second).UnixNano())
	require.True(t, turn.recordRenewFailure(ErrWorkspaceUnavailable, 2))
	require.ErrorIs(t, turn.direct.failureCause(), types.ErrIMWorkspaceLeaseLost)
	require.ErrorIs(t, turn.direct.failureCause(), ErrWorkspaceConflict)
}

func TestIMProjectTurnAbortDoesNotPoisonLeaseLost(t *testing.T) {
	f := newIMWorkspaceTestFixture(t)
	a := f.addActor(t, imWorkspaceActorSpec{ProjectOnly: true})
	parent := withIMSandboxFreshTurn(a.ctx, true)
	firstCtx, first, _, _ := openContinuityTurn(parent, t, f, 1, "report.txt")
	require.NoError(t, first.Abort(firstCtx))
	g := first.grant
	g.TurnBarrier = types.NewIMSandboxTurnBarrier()
	parent = types.WithIMSandboxGrant(first.renewCtx, g)
	pin, err := first.manager.pinner.Read(parent, a.session)
	require.NoError(t, err)
	start := IMProjectTurnStart{TurnID: "abort-race", Fence: workingFence, ReservationTTL: 150 * time.Millisecond}
	session, err := first.manager.beginGuarded(parent, start, first.guard, g, pin)
	require.NoError(t, err)
	turn := session.(*IMProjectTurn)
	// Hold finishMu to keep Abort blocked before stopRenew while abortCh is closed.
	turn.finishMu.Lock()
	abortDone := make(chan error, 1)
	go func() { abortDone <- turn.Abort(context.WithoutCancel(parent)) }()
	<-turn.abortCh
	time.Sleep(250 * time.Millisecond)
	turn.finishMu.Unlock()
	require.NoError(t, <-abortDone)
	require.False(t, turn.leaseLost.Load())
	require.False(t, turn.direct.failed.Load())
	require.Nil(t, turn.direct.failureCause())
}

func TestIMProjectTurnRenewLeaseLost(t *testing.T) {
	f := newIMWorkspaceTestFixture(t)
	a := f.addActor(t, imWorkspaceActorSpec{ProjectOnly: true})
	parent := withIMSandboxFreshTurn(a.ctx, true)
	firstCtx, first, _, _ := openContinuityTurn(parent, t, f, 1, "report.txt")
	require.NoError(t, first.Abort(firstCtx))
	g := first.grant
	g.TurnBarrier = types.NewIMSandboxTurnBarrier()
	parent = types.WithIMSandboxGrant(first.renewCtx, g)
	pin, err := first.manager.pinner.Read(parent, a.session)
	require.NoError(t, err)
	start := IMProjectTurnStart{TurnID: "renew-loss", Fence: workingFence, ReservationTTL: 600 * time.Millisecond}
	session, err := first.manager.beginGuarded(parent, start, first.guard, g, pin)
	require.NoError(t, err)
	turn := session.(*IMProjectTurn)
	ctx := turn.Apply(parent)
	defer func() { _ = turn.Abort(ctx) }()
	// Simulate an external writer fencing the reservation without cancelling the IM turn.
	require.NoError(t, turn.turn.Abort(ctx))
	require.Eventually(t, turn.direct.failed.Load, 3*time.Second, 10*time.Millisecond)
	require.ErrorIs(t, turn.direct.failureCause(), types.ErrIMWorkspaceLeaseLost)
	_, err = turn.guard.ReadWorkingProjectFile(ctx, a.session, "/workspace/report.txt", 100)
	require.ErrorIs(t, err, types.ErrIMWorkspaceLeaseLost)
	require.ErrorIs(t, err, types.ErrIMSandboxDenied)
	_, changed, err := turn.Finish(ctx)
	require.False(t, changed)
	require.ErrorIs(t, err, types.ErrIMWorkspaceLeaseLost)
	require.ErrorIs(t, err, ErrWorkspaceConflict)
}

func TestIMProjectTurnKeepsCommittedRevisionWhenStopIsUnconfirmed(t *testing.T) {
	f := newIMWorkspaceTestFixture(t)
	actor := f.addActor(t, imWorkspaceActorSpec{
		Subject: "alice", ConversationID: "group-project", SessionID: "s-1",
	})
	ctx := actor.ctx
	grant, ok := types.IMSandboxGrantFromContext(ctx)
	require.True(t, ok)
	grant.AllowShell, grant.AllowProject = true, true
	ctx = types.WithIMSandboxGrant(ctx, grant)
	identity, ok := types.IMWorkspaceIdentityFromContext(ctx)
	require.True(t, ok)
	identity.Project = true
	ctx = types.WithIMWorkspaceIdentity(ctx, identity)
	pinner := NewSessionSandboxPinner(f.db)
	_, err := pinner.Pin(ctx, actor.session, SandboxPin{ConfigID: "cfg-7", TenantID: 7})
	require.NoError(t, err)
	validated, err := validateIMSandboxPin(ctx, pinner, actor.session, false)
	require.NoError(t, err)
	ctx, err = validated.withBaseline(ctx)
	require.NoError(t, err)
	fingerprint, err := validated.fingerprint()
	require.NoError(t, err)

	backend := &imProjectBackend{imTestBackend: &imTestBackend{}}
	backend.ensureFn = func(context.Context, string, bool) (string, error) { return "container", nil }
	stopCalls := 0
	backend.stopFn = func(context.Context, string, string) error {
		stopCalls++
		if stopCalls == 1 {
			return errors.New("docker stop unconfirmed")
		}
		return nil
	}
	backend.inspectFn = func(context.Context, string, string) (sandbox.IMProjectSnapshot, error) {
		return sandbox.IMProjectSnapshot{
			Present: true, TotalBytes: 4, Digest: strings.Repeat("a", 64),
			Files: []sandbox.IMProjectFile{{Path: "deck.txt", Size: 4, SHA256: digestOf("data")}},
		}, nil
	}
	guard := &imGuardedSandbox{backend: backend, pinner: pinner, configFingerprint: fingerprint}
	store, scope, err := EnsureIMWorkspaceProject(ctx, f.db, f.files, nil, f.admission())
	require.NoError(t, err)
	seed, err := store.BeginTurn(ctx, scope, workspaceRequest("", 16), workingFence, nil)
	require.NoError(t, err)
	baseEdit := workspaceEdit("A", "old")
	baseEdit.Path = "deck.txt"
	base, err := seed.Save(ctx, []WorkspaceDelta{baseEdit})
	require.NoError(t, err)

	barrier := types.NewIMSandboxTurnBarrier()
	grant.TurnBarrier = barrier
	ctx = types.WithIMSandboxGrant(ctx, grant)
	track, done, err := barrier.BeginProjectWrite()
	require.NoError(t, err)
	track("container", func(stopCtx context.Context) error {
		return backend.StopIMSession(stopCtx, actor.session, "container")
	})
	done()
	require.NoError(t, barrier.BindProjectSandbox("container", func(context.Context) error { return nil }))

	req := workspaceRequest(base.RevisionID, 0)
	req.ReserveActualBytes = true
	turn, err := store.BeginTurn(ctx, scope, req, workingFence, nil)
	require.NoError(t, err)
	projectTurn := &IMProjectTurn{
		manager: nil, store: store, scope: scope, base: base, turn: turn,
		guard: guard, grant: grant, reservationTTL: time.Minute,
		renewCtx: context.WithoutCancel(ctx), renewStop: make(chan struct{}),
	}
	result, changed, finishErr := projectTurn.Finish(ctx)
	require.ErrorContains(t, finishErr, "docker stop unconfirmed")
	require.True(t, changed)
	require.NotNil(t, result, "commit receipt must survive a stop failure")
	require.Equal(t, 1, stopCalls)

	// Retrying Finish must only retry the stop. The commit callback already ran
	// and the durable receipt remains authoritative.
	retryResult, retryChanged, retryErr := projectTurn.Finish(ctx)
	require.NoError(t, retryErr)
	require.True(t, retryChanged)
	require.Equal(t, result.RevisionID, retryResult.RevisionID)
	require.Equal(t, 2, stopCalls)

	head, err := store.Read(ctx, scope, "")
	require.NoError(t, err)
	require.Equal(t, result.RevisionID, head.RevisionID)

	// Rebuilding the turn from the advanced head with different request
	// parameters must conflict. Reconciliation uses the explicit read-only
	// committed-receipt lookup instead.
	conflicting := workspaceRequest(result.RevisionID, 0)
	conflicting.OperationID, conflicting.TurnID = turn.request.OperationID, turn.request.TurnID
	_, err = store.BeginTurn(ctx, scope, conflicting, workingFence, nil)
	require.ErrorIs(t, err, ErrWorkspaceConflict)
	receipt, executed, err := store.CommittedTurn(ctx, scope, turn.request.OperationID, turn.request.TurnID)
	require.NoError(t, err)
	require.True(t, executed)
	require.Equal(t, result.RevisionID, receipt.RevisionID)
	reopenedBarrier := types.NewIMSandboxTurnBarrier()
	reopenGrant := grant
	reopenGrant.TurnBarrier = reopenedBarrier
	reopened := &IMProjectTurn{
		store: store, scope: scope, turn: turn, grant: reopenGrant,
		replayed: receipt, reservationTTL: time.Minute,
		renewCtx: context.WithoutCancel(ctx), renewStop: make(chan struct{}),
	}
	require.True(t, reopened.AlreadyExecuted())
	reopenResult, reopenChanged, reopenErr := reopened.Finish(ctx)
	require.NoError(t, reopenErr)
	require.True(t, reopenChanged)
	require.Equal(t, result.RevisionID, reopenResult.RevisionID)

	var revisionCount int64
	require.NoError(t, f.db.Model(&workspaceRevision{}).Where("operation_id=?", turn.request.OperationID).Count(&revisionCount).Error)
	require.EqualValues(t, 1, revisionCount)

	head, err = store.Read(ctx, scope, "")
	require.NoError(t, err)
	require.Equal(t, result.RevisionID, head.RevisionID)
}

func TestIMProjectTurnUnchangedContentCreatesNoRevision(t *testing.T) {
	f := newIMWorkspaceTestFixture(t)
	actor := f.addActor(t, imWorkspaceActorSpec{
		Subject: "alice", ConversationID: "group-project", SessionID: "s-unchanged",
		ProjectOnly: true,
	})
	ctx := actor.ctx
	grant, ok := types.IMSandboxGrantFromContext(ctx)
	require.True(t, ok)
	require.True(t, grant.AllowProject)
	require.False(t, grant.AllowShell)
	require.False(t, grant.AllowSkills)
	pinner := NewSessionSandboxPinner(f.db)
	_, err := pinner.Pin(ctx, actor.session, SandboxPin{ConfigID: "cfg-7", TenantID: 7})
	require.NoError(t, err)
	validated, err := validateIMSandboxPin(ctx, pinner, actor.session, false)
	require.NoError(t, err)
	ctx, err = validated.withBaseline(ctx)
	require.NoError(t, err)
	fingerprint, err := validated.fingerprint()
	require.NoError(t, err)

	readCalls := 0
	backend := &imProjectBackend{imTestBackend: &imTestBackend{}}
	backend.ensureFn = func(context.Context, string, bool) (string, error) { return "container", nil }
	backend.inspectFn = func(context.Context, string, string) (sandbox.IMProjectSnapshot, error) {
		// The bounded inspector exposes content identity, never mtime. A
		// touch-only change therefore has the same size and digest here.
		return sandbox.IMProjectSnapshot{
			Present: true, TotalBytes: 4, Digest: strings.Repeat("b", 64),
			Files: []sandbox.IMProjectFile{{Path: "deck.txt", Size: 4, SHA256: digestOf("data")}},
		}, nil
	}
	backend.readFn = func(context.Context, string, string, string, string, int64, int64) ([]byte, error) {
		readCalls++
		return []byte("data"), nil
	}
	guard := &imGuardedSandbox{backend: backend, pinner: pinner, configFingerprint: fingerprint}
	store, scope, err := EnsureIMWorkspaceProject(ctx, f.db, f.files, nil, f.admission())
	require.NoError(t, err)
	seed, err := store.BeginTurn(ctx, scope, workspaceRequest("", 16), workingFence, nil)
	require.NoError(t, err)
	baseEdit := workspaceEdit("A", "data")
	baseEdit.Path = "deck.txt"
	base, err := seed.Save(ctx, []WorkspaceDelta{baseEdit})
	require.NoError(t, err)

	barrier := types.NewIMSandboxTurnBarrier()
	grant.TurnBarrier = barrier
	ctx = types.WithIMSandboxGrant(ctx, grant)
	track, done, err := barrier.BeginProjectWrite()
	require.NoError(t, err)
	track("container", func(stopCtx context.Context) error {
		return backend.StopIMSession(stopCtx, actor.session, "container")
	})
	done()
	require.NoError(t, barrier.BindProjectSandbox("container", func(context.Context) error { return nil }))

	req := workspaceRequest(base.RevisionID, 0, base.Files[0].FileID)
	req.ReserveActualBytes = true
	turn, err := store.BeginTurn(ctx, scope, req, workingFence, nil)
	require.NoError(t, err)
	projectTurn := &IMProjectTurn{
		store: store, scope: scope, base: base, turn: turn, guard: guard, grant: grant,
		reservationTTL: time.Minute, renewCtx: context.WithoutCancel(ctx), renewStop: make(chan struct{}),
	}
	result, changed, finishErr := projectTurn.Finish(ctx)
	require.NoError(t, finishErr)
	require.False(t, changed)
	require.Nil(t, result)
	require.Zero(t, readCalls, "unchanged digests must not be read or uploaded again")
	require.Equal(t, int32(1), backend.stops.Load())

	head, err := store.Read(ctx, scope, "")
	require.NoError(t, err)
	require.Equal(t, base.RevisionID, head.RevisionID)
	var revisionCount int64
	require.NoError(t, f.db.Model(&workspaceRevision{}).Where("operation_id=?", req.OperationID).Count(&revisionCount).Error)
	require.Zero(t, revisionCount)

	// A no-change turn keeps the previous head. Derived outputs from the new
	// assistant message may disclose only after rechecking that head and lease;
	// exact-member ownership still requires a newly committed TurnID.
	require.Equal(t, base.RevisionID, projectTurn.HeadRevision())
	require.NoError(t, projectTurn.VerifyDelivery(ctx, base.RevisionID))
	manager := &IMProjectTurnManager{db: f.db, files: f.files}
	require.NoError(t, manager.VerifyOutputRevision(
		ctx, base.RevisionID, "assistant-next", true, true,
	))
	require.NoError(t, manager.VerifyOutputRevision(
		ctx, base.RevisionID, "assistant-next", true, false,
	), "a legacy no-change pointer may verify against the current head")
	require.ErrorIs(t, projectTurn.BindDelivery(
		ctx, base.RevisionID, "assistant-next", 0, base.Files[0].SHA256,
	), ErrWorkspaceConflict, "a no-change turn never owns an exact revision member")

	// Once another revision becomes the head, an unflagged legacy pointer no
	// longer proves its source revision, while a server-marked head-only
	// pointer remains bound to the revision it was verified against.
	next, err := store.BeginTurn(ctx, scope, workspaceRequest(base.RevisionID, 16), workingFence, nil)
	require.NoError(t, err)
	edit := workspaceEdit("A", "changed")
	edit.Path = "deck.txt"
	advanced, err := next.Save(ctx, []WorkspaceDelta{edit})
	require.NoError(t, err)
	require.NotEqual(t, base.RevisionID, advanced.RevisionID)
	require.ErrorIs(t, manager.VerifyOutputRevision(
		ctx, base.RevisionID, "assistant-next", true, false,
	), ErrWorkspaceUnavailable)
	require.NoError(t, manager.VerifyOutputRevision(
		ctx, base.RevisionID, "assistant-next", true, true,
	))

	f.live = false
	require.Error(t, projectTurn.VerifyDelivery(ctx, base.RevisionID))
	require.Error(t, manager.VerifyOutputRevision(
		ctx, base.RevisionID, "assistant-next", true, true,
	))
	f.live = true
}

func TestIMProjectTurnMirrorOutputIdempotentSameContentAndConflictOnDiff(t *testing.T) {
	f := newIMWorkspaceTestFixture(t)
	a := f.addActor(t, imWorkspaceActorSpec{ProjectOnly: true})
	parent := withIMSandboxFreshTurn(a.ctx, true)
	ctx, turn, _, _ := openContinuityTurn(parent, t, f, 1, "report.txt")
	defer func() { _ = turn.Abort(ctx) }()

	payload := []byte("# Executive Summary\nQ4 highlights.\n")
	// 1. First write into working project workspace (simulating agent writing /workspace/summary.md).
	require.NoError(t, turn.MirrorOutput(ctx, "summary.md", payload))

	// 2. Second MirrorOutput with identical name, size, and SHA-256 succeeds idempotently
	//    (eliminating false "项目副本未确认保存" when deliver_text_file/sandbox mirrors an existing file).
	require.NoError(t, turn.MirrorOutput(ctx, "summary.md", payload))

	// 3. Differing content with the same filename still preserves conflict protection.
	err := turn.MirrorOutput(ctx, "summary.md", []byte("# Different Content\n"))
	require.ErrorIs(t, err, ErrWorkspaceConflict)
}

func TestIMProjectTurnStageOutputDelivery(t *testing.T) {
	f := newIMWorkspaceTestFixture(t)
	a := f.addActor(t, imWorkspaceActorSpec{ProjectOnly: true})
	grant, ok := types.IMSandboxGrantFromContext(a.ctx)
	require.True(t, ok)
	grant.AllowShell = true
	parent := withIMSandboxFreshTurn(types.WithIMSandboxGrant(a.ctx, grant), true)
	ctx, turn, container, _ := openContinuityTurn(parent, t, f, 1, "deck.html")
	defer func() { _ = turn.Abort(ctx) }()

	deck := []byte("<html><body><h1>Deck</h1></body></html>")
	container.outputFiles = map[string][]byte{
		"/workspace/output/deck.html":     deck,
		"/workspace/output/sub/deck.html": deck,
		"/workspace/output/empty.html":    {},
		"/workspace/output/input":         []byte("reserved"),
	}

	// 1. Valid /workspace/output/deck.html reads via bounded reader and mirrors into workspace root.
	rel, data, err := turn.StageOutputDelivery(ctx, "deck.html")
	require.NoError(t, err)
	require.Equal(t, "deck.html", rel)
	require.Equal(t, deck, data)

	// 2. Idempotent re-stage with identical bytes succeeds.
	rel, data, err = turn.StageOutputDelivery(ctx, "sub/deck.html")
	require.NoError(t, err)
	require.Equal(t, "deck.html", rel)
	require.Equal(t, deck, data)

	// 3. Modified content under the same basename conflicts instead of silently overwriting.
	container.outputFiles["/workspace/output/deck.html"] = []byte("<html><body>v2</body></html>")
	_, _, err = turn.StageOutputDelivery(ctx, "deck.html")
	require.ErrorIs(t, err, ErrWorkspaceConflict)

	// 4. Rejects traversal, output/tmp, reserved workspace basenames, and empty files.
	for _, bad := range []string{"../secret.txt", "tmp/draft.html", "input", "empty.html"} {
		_, _, err = turn.StageOutputDelivery(ctx, bad)
		require.ErrorIs(t, err, ErrWorkspaceManifest, bad)
	}

	// 5. Rejects shared sandbox, revoked delivery, and failed grant revalidation.
	_, _, err = turn.StageOutputDelivery(types.WithSharedSandboxSessionID(ctx, a.session), "deck.html")
	require.ErrorIs(t, err, ErrWorkspaceUnavailable)
	liveGrant, ok := types.IMSandboxGrantFromContext(ctx)
	require.True(t, ok)
	revokedGrant := liveGrant
	revokedGrant.Revalidate = func(context.Context) error { return types.ErrIMSandboxDenied }
	_, _, err = turn.StageOutputDelivery(types.WithIMSandboxGrant(ctx, revokedGrant), "deck.html")
	require.ErrorIs(t, err, ErrWorkspaceUnavailable)
	noDeliveryGrant := liveGrant
	noDeliveryGrant.AllowFileDelivery = false
	_, _, err = turn.StageOutputDelivery(types.WithIMSandboxGrant(ctx, noDeliveryGrant), "deck.html")
	require.ErrorIs(t, err, ErrWorkspaceUnavailable)
}
