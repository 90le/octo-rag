package service

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
	"gorm.io/gorm"

	"github.com/Tencent/WeKnora/internal/application/repository"
	"github.com/Tencent/WeKnora/internal/application/service/sandboxalloc"
	apperrors "github.com/Tencent/WeKnora/internal/errors"

	"github.com/Tencent/WeKnora/internal/sandbox"
	"github.com/Tencent/WeKnora/internal/types"
)

func TestSandboxOriginWebMustNotClaimOctoSession(t *testing.T) {
	for _, retired := range []bool{false, true} {
		scenario := "active"
		if retired {
			scenario = "retired"
		}
		t.Run(scenario, func(t *testing.T) {
			ctx := context.WithValue(t.Context(), types.TenantIDContextKey, uint64(7))
			db := newPinTestDB(t)
			require.NoError(t, db.Exec("INSERT INTO im_channel_sessions (session_id,tenant_id,platform) VALUES ('s-1',7,'octo')").Error)
			if retired {
				require.NoError(t, db.Exec("UPDATE im_channel_sessions SET deleted_at=CURRENT_TIMESTAMP WHERE session_id='s-1'").Error)
			}
			pinner := NewSessionSandboxPinner(db)
			resolver := &tenantRecordingResolver{mgr: &pinTestManager{typ: sandbox.SandboxTypeDocker}}
			mgr, pin, err := resolveSandboxForExecution(ctx, resolver, sandbox.NewDisabledManager(), pinner, 7, "s-1", "shared-config", nil)
			require.NoError(t, err)
			require.Empty(t, resolver.lastConfig, "Web reached a provider before checking the real channel origin")
			require.Equal(t, sandbox.SandboxTypeDisabled, mgr.GetType())
			require.True(t, pin.IsZero())
			dbPin, err := pinner.Read(ctx, "s-1")
			require.NoError(t, err)
			require.True(t, dbPin.IsZero())
		})
	}
}

func createSandboxOriginTable(t *testing.T, db *gorm.DB) {
	t.Helper()
	require.NoError(t, db.Exec("CREATE TABLE IF NOT EXISTS im_channel_sessions (session_id TEXT, tenant_id INTEGER, platform TEXT, deleted_at DATETIME)").Error)
}

func TestSandboxOriginBoundWebPathsLeaveOtherSessionsAndFilesAlone(t *testing.T) {
	db := newPinTestDB(t)
	ctx := testSessionScopeContext(7, "operator")
	require.NoError(t, db.Exec("UPDATE sessions SET user_id='operator',sandbox_config_id='web-old',sandbox_config_tenant_id=7 WHERE id='s-1'").Error)
	require.NoError(t, db.Exec("INSERT INTO im_channel_sessions (session_id,tenant_id,platform) VALUES ('s-1',7,'octo')").Error)
	for _, item := range []struct {
		id, owner string
		tenant    uint64
	}{{"other", "another", 7}, {"foreign", "operator", 8}, {"web", "operator", 7}} {
		require.NoError(t, db.Model(&types.Session{}).Create(map[string]any{"id": item.id, "tenant_id": item.tenant, "user_id": item.owner, "title": "original", "sandbox_config_id": "web-" + item.id}).Error)
	}
	require.NoError(t, db.AutoMigrate(&types.Message{}))
	files := map[string][]byte{}
	for _, id := range []string{"s-1", "other", "foreign", "web"} {
		f := filepath.Join(t.TempDir(), id+".txt")
		files[f] = []byte("original file " + id)
		require.NoError(t, db.Create(&types.Message{SessionID: id, Role: "user", Content: "intact-" + id, Attachments: types.MessageAttachments{{FileName: filepath.Base(f), Content: string(files[f])}}}).Error)
		require.NoError(t, os.WriteFile(f, files[f], 0o600))
	}
	dir := t.TempDir()
	original := filepath.Join(dir, "prior-report.txt")
	files[original] = []byte("old Web sandbox")
	require.NoError(t, os.WriteFile(original, files[original], 0o600))
	remote := &destroyingSandboxManager{typ: sandbox.SandboxTypeDocker, workspace: dir}
	host := &releasingHostManager{destroyingSandboxManager: destroyingSandboxManager{typ: sandbox.SandboxTypeHost}}
	resolver := &tenantRecordingResolver{mgr: remote}
	placer := &recordingPlacer{}
	pinner := NewSessionSandboxPinner(db).WithPlacer(placer)
	svc := &sessionService{sessionRepo: repository.NewSessionRepository(db), sandboxPinner: pinner, sandboxResolver: resolver, hostSandbox: host}
	for _, id := range []string{"s-1", "other", "foreign"} {
		_, err := OwnedWebSandboxSession(ctx, svc, id)
		require.ErrorIs(t, err, apperrors.ErrSessionNotFound, id)
	}
	_, err := OwnedWebSandboxSession(ctx, svc, "web")
	require.NoError(t, err)
	term := NewSandboxTerminalService(pinner, resolver, nil, nil, HostSandboxManager{})
	_, err = term.OpenSessionTerminal(ctx, "s-1", sandbox.RemoteTerminalOptions{})
	require.ErrorIs(t, err, ErrTerminalAuthDenied)
	_, err = term.EnsureSessionTerminal(ctx, "s-1", SandboxPin{ConfigID: "web-new"}, sandbox.RemoteTerminalOptions{})
	require.ErrorIs(t, err, ErrTerminalAuthDenied)
	_, err = NewSandboxDesktopService(term).resolveRunningManager(ctx, "s-1", SandboxPin{ConfigID: "web-new"})
	require.ErrorIs(t, err, ErrTerminalAuthDenied)
	require.Nil(t, NewPinnedSessionSandbox(pinner, resolver, nil, nil).manager(ctx, "s-1"))
	require.Nil(t, NewHostSessionResolver(pinner, host, true).HostManagerFor(ctx, "s-1"))
	require.Nil(t, (&ArtifactCollector{resolver: resolver, pinner: pinner, source: &fakeSandboxSource{}}).sessionSource(ctx, "s-1"))
	mgr, pin, err := resolveSandboxForExecution(ctx, resolver, host, pinner, 7, "s-1", "web-new", nil, withLiteHostSandbox(host), withLiteDesktop(true))
	require.NoError(t, err)
	require.Equal(t, sandbox.SandboxTypeDisabled, mgr.GetType())
	require.True(t, pin.IsZero())
	svc.destroyBoundSandbox(ctx, "s-1")
	require.ErrorIs(t, pinner.Clear(ctx, "s-1"), types.ErrIMSandboxDenied)
	_, err = pinner.Pin(ctx, "s-1", SandboxPin{ConfigID: "new"})
	require.ErrorIs(t, err, types.ErrIMSandboxDenied)
	require.Empty(t, host.released)
	require.Empty(t, remote.destroyed)
	require.Empty(t, resolver.lastConfig)
	require.Empty(t, placer.calls)
	for id, config := range map[string]string{"s-1": "web-old", "other": "web-other", "foreign": "web-foreign", "web": "web-web"} {
		saved, err := pinner.Read(ctx, id)
		require.NoError(t, err)
		require.Equal(t, config, saved.ConfigID, id)
		var history []types.Message
		require.NoError(t, db.Where("session_id = ?", id).Find(&history).Error)
		require.Len(t, history, 1)
		require.Equal(t, "intact-"+id, history[0].Content)
		require.Len(t, history[0].Attachments, 1)
		require.Equal(t, "original file "+id, history[0].Attachments[0].Content)
	}
	for f, want := range files {
		got, err := os.ReadFile(f)
		require.NoError(t, err)
		require.Equal(t, want, got)
	}
	require.Nil(t, NewPinnedSessionSandbox(pinner, resolver, nil, nil).manager(ctx, "foreign"))
	require.Empty(t, resolver.lastConfig)
	require.Same(t, remote, NewPinnedSessionSandbox(pinner, resolver, nil, nil).manager(ctx, "web"))
	require.Equal(t, "web-web", resolver.lastConfig)
}

func TestSandboxOriginUnknownOriginFailsClosedForProvidersOnly(t *testing.T) {
	db := newPinTestDB(t)
	ctx := testSessionScopeContext(7, "operator")
	pinner := NewSessionSandboxPinner(db)
	svc := &sessionService{sessionRepo: repository.NewSessionRepository(db), sandboxPinner: pinner}
	require.NoError(t, db.Exec("DROP TABLE im_channel_sessions").Error)
	_, err := OwnedWebSandboxSession(ctx, svc, "s-1")
	require.Error(t, err)
	resolver := &tenantRecordingResolver{mgr: &pinTestManager{typ: sandbox.SandboxTypeDocker}}
	_, _, err = resolveSandboxForExecution(ctx, resolver, nil, pinner, 7, "s-1", "web", nil)
	require.Error(t, err)
	require.Empty(t, resolver.lastConfig)
	session, err := svc.GetSession(ctx, "s-1")
	require.NoError(t, err)
	require.NotNil(t, session.WebSandboxAllowed)
	require.False(t, *session.WebSandboxAllowed)
}

func TestSandboxOriginSurvivesMissingMappingAndRebinding(t *testing.T) {
	db := newPinTestDB(t)
	ctx := testSessionScopeContext(7, "operator")
	repo := repository.NewSessionRepository(db)
	svc := &sessionService{sessionRepo: repo, sandboxPinner: NewSessionSandboxPinner(db)}
	row, err := svc.CreateSession(types.WithOctoSessionCreation(ctx), &types.Session{TenantID: 7, Title: "native"})
	require.NoError(t, err)
	require.Equal(t, types.AuthSourceIM, row.OwnerAuthSource)
	_, err = repo.SetOwnerID(ctx, 7, row.ID, "operator")
	require.NoError(t, err)
	_, err = OwnedWebSandboxSession(ctx, svc, row.ID)
	require.ErrorIs(t, err, apperrors.ErrSessionNotFound)
	allowed, err := svc.sandboxPinner.webSandboxAllowed(ctx, row.ID)
	require.NoError(t, err)
	require.False(t, allowed)
	ordinary, err := svc.CreateSession(ctx, &types.Session{TenantID: 7, OwnerAuthSource: types.AuthSourceIM})
	require.NoError(t, err)
	require.NotEqual(t, types.AuthSourceIM, ordinary.OwnerAuthSource)
}

func TestSandboxOriginPreservesAssignedWorkspaces(t *testing.T) {
	f := newUserDeleteFixture(t, "user", nil)
	ctx := testSessionScopeContext(7, "u-1")
	const (
		original   = userDeleteSessionID
		sameOwner  = "8a83f742-3ed8-456e-8f33-c313bdca81d4"
		otherOwner = "2a17c827-0231-455d-9cda-a470b9c2b110"
	)
	f.place(t, original)
	f.place(t, sameOwner)
	require.NoError(t, f.db.Session(&gorm.Session{SkipHooks: true}).Create(&types.Session{
		ID: otherOwner, TenantID: 7, UserID: "u-2", Title: "untouched", OwnerAuthSource: types.AuthSourceWeb,
	}).Error)
	_, err := f.alloc.Place(ctx, sandboxalloc.PlaceRequest{
		SessionTenantID: 7, SessionID: otherOwner, ConfigTenantID: 7, ConfigID: "cfg-a",
	})
	require.NoError(t, err)
	before := map[string]*types.SessionSandboxAssignment{}
	for _, id := range []string{original, sameOwner, otherOwner} {
		before[id] = f.assignment(t, id)
		require.NotEmpty(t, before[id].MachineDigest)
	}
	require.Equal(t, before[original].MachineDigest, before[sameOwner].MachineDigest)
	require.NotEqual(t, before[original].MachineDigest, before[otherOwner].MachineDigest)
	require.NoError(t, f.db.Exec(
		"INSERT INTO im_channel_sessions (session_id,tenant_id,platform,deleted_at) VALUES (?,7,'octo',CURRENT_TIMESTAMP)", original,
	).Error)
	pinner := f.svc.sandboxPinner.WithPlacer(f.alloc)
	_, err = OwnedWebSandboxSession(ctx, f.svc, original)
	require.ErrorIs(t, err, apperrors.ErrSessionNotFound)
	_, err = OwnedWebSandboxSession(ctx, f.svc, otherOwner)
	require.ErrorIs(t, err, apperrors.ErrSessionNotFound)
	_, err = OwnedWebSandboxSession(ctx, f.svc, sameOwner)
	require.NoError(t, err)
	mgr, pin, err := resolveSandboxForExecution(ctx, f.svc.sandboxResolver, nil, pinner, 7, original, "cfg-b", nil)
	require.NoError(t, err)
	require.Equal(t, sandbox.SandboxTypeDisabled, mgr.GetType())
	require.True(t, pin.IsZero())
	f.svc.destroyBoundSandbox(ctx, original)
	for id, want := range before {
		got := f.assignment(t, id)
		require.Equal(t, want, got)
		require.Nil(t, got.ReleasedAt)
		require.Nil(t, got.CleanupDueAt)
	}
	require.Empty(t, f.ops.workspaceDeletes())
	require.Empty(t, f.ops.destroyedIDs())
}
