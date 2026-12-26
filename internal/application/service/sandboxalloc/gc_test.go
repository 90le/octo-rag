package sandboxalloc

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"

	"github.com/Tencent/WeKnora/internal/sandbox/allocation"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
)

// perConfigRetention answers each config's retention from a map.
type perConfigRetention map[string]int

func (p perConfigRetention) GetByID(
	_ context.Context, tenantID uint64, id string,
) (*types.TenantSandboxConfigEntity, error) {
	return &types.TenantSandboxConfigEntity{ID: id, TenantID: tenantID, Config: &types.TenantSandboxConfig{
		AllocationMode: "user", UserSandboxEmptyRetentionDays: p[id],
	}}, nil
}

type retentionConfigs struct{ days *int }

func (r retentionConfigs) GetByID(
	_ context.Context, tenantID uint64, id string,
) (*types.TenantSandboxConfigEntity, error) {
	days := 0
	if r.days != nil {
		days = *r.days
	}
	return &types.TenantSandboxConfigEntity{ID: id, TenantID: tenantID, Config: &types.TenantSandboxConfig{
		AllocationMode: "user", UserSandboxEmptyRetentionDays: days,
	}}, nil
}

// reclaimRecorder runs beforeCheck/afterCheck around the check the GC hands
// to the manager, standing in for things that happen while the lock is held.
type reclaimRecorder struct {
	fakeMachineOps
	beforeCheck, afterCheck func()
	reclaims                int
}

func (r *reclaimRecorder) ReclaimUserMachine(
	ctx context.Context, _ allocation.UserMachine, check func(context.Context) (bool, error),
) (bool, error) {
	if r.beforeCheck != nil {
		r.beforeCheck()
	}
	ok, err := check(ctx)
	if err != nil || !ok {
		return false, err
	}
	if r.afterCheck != nil {
		r.afterCheck()
	}
	r.reclaims++
	return true, nil
}

func releasedMachine(t *testing.T) (*testEnv, string) {
	t.Helper()
	enableUserMode(t)
	a := uuid.NewString()
	e := newEnv(t, fakeConfigs{"cfg-a": "user"}, webSession(a))
	e.place(t, a, "cfg-a")
	_, err := e.svc.Release(context.Background(), a)
	require.NoError(t, err)
	return e, a
}

func TestGCReclaimsOnlyAfterRetention(t *testing.T) {
	seven := 7
	e, _ := releasedMachine(t)
	ops := &reclaimRecorder{}
	gc := NewUserMachineGC(e.svc, NewWorkspaceCleaner(e.svc, fakeResolver{mgr: ops}),
		retentionConfigs{days: &seven}, nil)

	gc.now = func() time.Time { return time.Now().UTC().Add(6 * 24 * time.Hour) }
	report, err := gc.RunOnce(context.Background())
	require.NoError(t, err)
	require.Zero(t, report.Reclaimed)

	gc.now = func() time.Time { return time.Now().UTC().Add(8 * 24 * time.Hour) }
	report, err = gc.RunOnce(context.Background())
	require.NoError(t, err)
	require.Equal(t, 1, report.Reclaimed)
	rows, _ := e.svc.repo.ListEmptyUserMachines(context.Background(),
		time.Now().UTC().Add(30*24*time.Hour), interfaces.EmptyMachineCursor{}, 10)
	require.Empty(t, rows, "the registry row goes with the machine")
}

func TestGCRecomputesInsideTheLock(t *testing.T) {
	one := 1
	e, _ := releasedMachine(t)
	b := uuid.NewString()
	e.addSession(t, webSession(b))
	ops := &reclaimRecorder{beforeCheck: func() {
		// Joined and left between the scan and the lock: empty_since moved.
		e.svc.now = func() time.Time { return time.Now().UTC().Add(48 * time.Hour) }
		e.place(t, b, "cfg-a")
		_, err := e.svc.Release(context.Background(), b)
		require.NoError(t, err)
	}}
	gc := NewUserMachineGC(e.svc, NewWorkspaceCleaner(e.svc, fakeResolver{mgr: ops}), retentionConfigs{days: &one}, nil)
	gc.now = func() time.Time { return time.Now().UTC().Add(48 * time.Hour) }

	report, err := gc.RunOnce(context.Background())
	require.NoError(t, err)
	require.Zero(t, ops.reclaims)
	require.Equal(t, 1, report.Busy)
}

func TestGCKeepsTheRowWhenASessionJoinsBeforeTheLockedCheck(t *testing.T) {
	one := 1
	e, _ := releasedMachine(t)
	b := uuid.NewString()
	e.addSession(t, webSession(b))
	ops := &reclaimRecorder{beforeCheck: func() {
		// Joining clears empty_since. The locked check must see that and
		// not destroy the machine this session now owns.
		e.place(t, b, "cfg-a")
	}}
	gc := NewUserMachineGC(e.svc, NewWorkspaceCleaner(e.svc, fakeResolver{mgr: ops}), retentionConfigs{days: &one}, nil)
	gc.now = func() time.Time { return time.Now().UTC().Add(48 * time.Hour) }

	_, err := gc.RunOnce(context.Background())
	require.NoError(t, err)
	require.Zero(t, ops.reclaims, "a joined machine is not destroyed")
	m, err := e.svc.repo.GetUserMachine(context.Background(), e.digest(t, b))
	require.NoError(t, err)
	require.NotNil(t, m, "B lives on this owner+config; its registry row must survive")
	require.Nil(t, m.EmptySince)
}

func TestGCReadsRetentionFreshEachRun(t *testing.T) {
	days := 30
	e, _ := releasedMachine(t)
	ops := &reclaimRecorder{}
	gc := NewUserMachineGC(e.svc, NewWorkspaceCleaner(e.svc, fakeResolver{mgr: ops}),
		retentionConfigs{days: &days}, nil)
	gc.now = func() time.Time { return time.Now().UTC().Add(48 * time.Hour) }
	_, _ = gc.RunOnce(context.Background())
	require.Zero(t, ops.reclaims)

	days = 1 // admin shortened the window
	_, _ = gc.RunOnce(context.Background())
	require.Equal(t, 1, ops.reclaims)
}

func TestGCIsNotStarvedByOldCandidatesThatAreNotDue(t *testing.T) {
	enableUserMode(t)
	// Two old machines on a 30-day config, one newer machine on a 1-day config.
	thirty, one := uuid.NewString(), uuid.NewString()
	old1, old2, due := uuid.NewString(), uuid.NewString(), uuid.NewString()
	sess := func(id, owner string) *types.Session {
		s := webSession(id)
		s.UserID = owner
		return s
	}
	e := newEnv(t, fakeConfigs{thirty: "user", one: "user"}, sess(old1, "u-1"), sess(old2, "u-2"), sess(due, "u-3"))
	for _, id := range []string{old1, old2} {
		e.place(t, id, thirty)
	}
	e.place(t, due, one)
	for _, id := range []string{old1, old2, due} {
		_, err := e.svc.Release(context.Background(), id)
		require.NoError(t, err)
	}
	ops := &reclaimRecorder{}
	days := map[string]int{thirty: 30, one: 1}
	gc := NewUserMachineGC(e.svc, NewWorkspaceCleaner(e.svc, fakeResolver{mgr: ops}), perConfigRetention(days), nil)
	gc.batch = 1 // one candidate per page: the two not-due ones come first
	gc.now = func() time.Time { return time.Now().UTC().Add(48 * time.Hour) }

	report, err := gc.RunOnce(context.Background())
	require.NoError(t, err)
	require.Equal(t, 3, report.Scanned)
	require.Equal(t, 1, report.Reclaimed, "the due machine behind them is still reached")
}

func TestGCResumesFromItsCursorWhenARunIsCapped(t *testing.T) {
	enableUserMode(t)
	ids := []string{uuid.NewString(), uuid.NewString(), uuid.NewString()}
	var rows []*types.Session
	for i, id := range ids {
		s := webSession(id)
		s.UserID = fmt.Sprintf("u-%d", i)
		rows = append(rows, s)
	}
	e := newEnv(t, fakeConfigs{"cfg-a": "user"}, rows...)
	for _, id := range ids {
		e.place(t, id, "cfg-a")
		_, err := e.svc.Release(context.Background(), id)
		require.NoError(t, err)
	}
	ops := &reclaimRecorder{}
	thirty := 30
	gc := NewUserMachineGC(e.svc, NewWorkspaceCleaner(e.svc, fakeResolver{mgr: ops}),
		retentionConfigs{days: &thirty}, nil)
	gc.batch, gc.maxRun = 1, 2
	gc.now = func() time.Time { return time.Now().UTC().Add(48 * time.Hour) }

	first, err := gc.RunOnce(context.Background())
	require.NoError(t, err)
	require.Equal(t, 2, first.Scanned)
	second, err := gc.RunOnce(context.Background())
	require.NoError(t, err)
	require.Equal(t, 1, second.Scanned, "the second run continues where the first stopped")
	third, err := gc.RunOnce(context.Background())
	require.NoError(t, err)
	require.Equal(t, 2, third.Scanned, "after the end the scan starts over")
}

func TestGCRunsOnOneReplicaAtATime(t *testing.T) {
	mini := miniredis.RunT(t)
	client := redis.NewClient(&redis.Options{Addr: mini.Addr()})
	e := newEnv(t, fakeConfigs{})
	gc := NewUserMachineGC(e.svc, NewWorkspaceCleaner(e.svc, fakeResolver{}), retentionConfigs{}, client)
	require.NoError(t, mini.Set(UserMachineGCLockKey, "someone-else"))
	report, err := gc.RunOnce(context.Background())
	require.NoError(t, err)
	require.True(t, report.Skipped)
}

func TestGCReapsDeletedAndMissingSessionOrphans(t *testing.T) {
	enableUserMode(t)
	softDeletedID := uuid.NewString()
	activeChatID := uuid.NewString()
	e := newEnv(t, fakeConfigs{"cfg-a": "user"}, webSession(softDeletedID), webSession(activeChatID))
	e.place(t, softDeletedID, "cfg-a")
	e.place(t, activeChatID, "cfg-a")
	digest := e.digest(t, softDeletedID)

	// Make activeChatID idle for 30 days: must never be retired.
	require.NoError(t, e.db.Exec(
		"UPDATE sessions SET updated_at = ? WHERE id = ?",
		time.Now().UTC().Add(-30*24*time.Hour), activeChatID,
	).Error)

	// Soft-delete softDeletedID without retiring its assignment (simulates an
	// out-of-band delete or crash), and insert an orphaned assignment with no session row.
	require.NoError(t, e.db.Where("id = ?", softDeletedID).Delete(&types.Session{}).Error)
	missingID := uuid.NewString()
	require.NoError(t, e.db.Create(&types.SessionSandboxAssignment{
		SessionID: missingID, ConfigTenantID: 7, ConfigID: "cfg-a",
	}).Error)

	// Add a second user-mode deleted session on its own shared machine to verify empty_since.
	soleDeletedID := uuid.NewString()
	soleSess := webSession(soleDeletedID)
	soleSess.UserID = "u-sole"
	e.addSession(t, soleSess)
	e.place(t, soleDeletedID, "cfg-a")
	soleDigest := e.digest(t, soleDeletedID)
	require.NoError(t, e.db.Where("id = ?", soleDeletedID).Delete(&types.Session{}).Error)

	ops := &reclaimRecorder{}
	thirty := 30
	gc := NewUserMachineGC(e.svc, NewWorkspaceCleaner(e.svc, fakeResolver{mgr: ops}),
		retentionConfigs{days: &thirty}, nil)

	report, err := gc.RunOnce(context.Background())
	require.NoError(t, err)
	require.Equal(t, 3, report.OrphansRetired)
	require.Equal(t, 2, report.CleanupsDone, "both user-mode orphans had their workspace cleanups run immediately")

	for _, id := range []string{softDeletedID, soleDeletedID} {
		row, err := e.svc.repo.GetAssignment(context.Background(), id)
		require.NoError(t, err)
		require.NotNil(t, row.ReleasedAt)
		require.Nil(t, row.CleanupDueAt, "cleanup already completed in the same scan")
	}
	missingRow, err := e.svc.repo.GetAssignment(context.Background(), missingID)
	require.NoError(t, err)
	require.NotNil(t, missingRow.ReleasedAt)
	require.Nil(t, missingRow.CleanupDueAt)

	// Shared machine with activeChatID still has a live session -> empty_since stays nil.
	sharedMachine, err := e.svc.repo.GetUserMachine(context.Background(), digest)
	require.NoError(t, err)
	require.Nil(t, sharedMachine.EmptySince)

	// Shared machine whose sole session was deleted now has empty_since set.
	soleMachine, err := e.svc.repo.GetUserMachine(context.Background(), soleDigest)
	require.NoError(t, err)
	require.NotNil(t, soleMachine.EmptySince)

	// Active Web chat session must remain live.
	activeRow, err := e.svc.repo.GetAssignment(context.Background(), activeChatID)
	require.NoError(t, err)
	require.Nil(t, activeRow.ReleasedAt)
}

func TestGCReapsStaleMaintenanceRespectingActiveSkillInstall(t *testing.T) {
	enableUserMode(t)
	now := time.Now().UTC()
	staleMaint := uuid.NewString()
	activeInstallMaint := uuid.NewString()
	activeRemoveMaint := uuid.NewString()
	freshMaint := uuid.NewString()
	activeChat := uuid.NewString()

	mkMaint := func(id, op string) *types.Session {
		s := webSession(id)
		s.Description = types.SkillMaintenanceSessionMarker + op
		return s
	}
	e := newEnv(t, fakeConfigs{
		"cfg-stale": "session", "cfg-installing": "session",
		"cfg-removing": "session", "cfg-fresh": "session", "cfg-chat": "session",
	},
		mkMaint(staleMaint, "install"),
		mkMaint(activeInstallMaint, "install"),
		mkMaint(activeRemoveMaint, "remove"),
		mkMaint(freshMaint, "install"),
		webSession(activeChat),
	)
	require.NoError(t, e.db.AutoMigrate(&types.TenantSkillEntity{}))

	e.place(t, staleMaint, "cfg-stale")
	e.place(t, activeInstallMaint, "cfg-installing")
	e.place(t, activeRemoveMaint, "cfg-removing")
	e.place(t, freshMaint, "cfg-fresh")
	e.place(t, activeChat, "cfg-chat")

	oldUpdated := now.Add(-3 * time.Hour)
	for _, id := range []string{staleMaint, activeInstallMaint, activeRemoveMaint, activeChat} {
		require.NoError(t, e.db.Exec("UPDATE sessions SET updated_at = ? WHERE id = ?", oldUpdated, id).Error)
	}
	require.NoError(t, e.db.Exec("UPDATE sessions SET updated_at = ? WHERE id = ?", now.Add(-30*time.Minute), freshMaint).Error)

	freshHeartbeat := now.Add(-10 * time.Minute)
	require.NoError(t, e.db.Create(&types.TenantSkillEntity{
		ID: uuid.NewString(), TenantID: 7, SandboxConfigID: "cfg-installing",
		Name: "long-install", Status: types.SkillStatusInstalling, InstallingSince: &freshHeartbeat,
	}).Error)
	require.NoError(t, e.db.Create(&types.TenantSkillEntity{
		ID: uuid.NewString(), TenantID: 7, SandboxConfigID: "cfg-removing",
		Name: "long-remove", Status: types.SkillStatusRemoving, InstallingSince: &freshHeartbeat,
	}).Error)

	gc := NewUserMachineGC(e.svc, NewWorkspaceCleaner(e.svc, fakeResolver{}), retentionConfigs{}, nil)
	report, err := gc.RunOnce(context.Background())
	require.NoError(t, err)
	require.Equal(t, 1, report.OrphansRetired)

	staleRow, err := e.svc.repo.GetAssignment(context.Background(), staleMaint)
	require.NoError(t, err)
	require.NotNil(t, staleRow.ReleasedAt)

	for _, keepID := range []string{activeInstallMaint, activeRemoveMaint, freshMaint, activeChat} {
		row, err := e.svc.repo.GetAssignment(context.Background(), keepID)
		require.NoError(t, err)
		require.Nil(t, row.ReleasedAt, "session %s must stay live", keepID)
	}
}

func TestGCDrainsOrphansInBoundedBatchesWithoutStallingEmptyMachines(t *testing.T) {
	enableUserMode(t)
	dueID := uuid.NewString()
	e := newEnv(t, fakeConfigs{"cfg-a": "user"}, webSession(dueID))
	e.place(t, dueID, "cfg-a")
	_, err := e.svc.Release(context.Background(), dueID)
	require.NoError(t, err)

	// Seed > gcBatch (205) orphaned live assignments without session rows.
	const totalOrphans = gcBatch + 5
	for i := 0; i < totalOrphans; i++ {
		require.NoError(t, e.db.Create(&types.SessionSandboxAssignment{
			SessionID: fmt.Sprintf("orphan-%03d", i), ConfigTenantID: 7, ConfigID: "cfg-a",
		}).Error)
	}

	one := 1
	ops := &reclaimRecorder{}
	gc := NewUserMachineGC(e.svc, NewWorkspaceCleaner(e.svc, fakeResolver{mgr: ops}),
		retentionConfigs{days: &one}, nil)
	gc.now = func() time.Time { return time.Now().UTC().Add(48 * time.Hour) }

	report, err := gc.RunOnce(context.Background())
	require.NoError(t, err)
	require.Equal(t, totalOrphans, report.OrphansRetired)
	require.Equal(t, 1, report.Reclaimed, "due empty user machine must still be reclaimed after draining >gcBatch orphans")

	// Also verify the per-run cap (g.maxRun) bounds draining while still running ListEmptyUserMachines.
	dueID2 := uuid.NewString()
	s2 := webSession(dueID2)
	s2.UserID = "u-2"
	e.addSession(t, s2)
	e.place(t, dueID2, "cfg-a")
	_, err = e.svc.Release(context.Background(), dueID2)
	require.NoError(t, err)

	for i := 0; i < 5; i++ {
		require.NoError(t, e.db.Create(&types.SessionSandboxAssignment{
			SessionID: fmt.Sprintf("capped-orphan-%03d", i), ConfigTenantID: 7, ConfigID: "cfg-a",
		}).Error)
	}
	gc.batch = 2
	gc.maxRun = 3
	first, err := gc.RunOnce(context.Background())
	require.NoError(t, err)
	require.Equal(t, 3, first.OrphansRetired)
	require.Equal(t, 1, first.Reclaimed)

	second, err := gc.RunOnce(context.Background())
	require.NoError(t, err)
	require.Equal(t, 2, second.OrphansRetired)
}
