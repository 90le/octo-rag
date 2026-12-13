package sandbox

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"testing"
	"time"

	"github.com/moby/moby/api/types/container"
	"github.com/stretchr/testify/require"

	"github.com/Tencent/WeKnora/internal/types"
)

func TestIMBindingRejectsUnprovenOwnershipWithoutMutation(t *testing.T) {
	for _, fault := range []string{
		dockerManagedLabel, remoteMetadataSessionID, remoteMetadataTenantID, remoteMetadataConfigID,
		remoteMetadataProvider, remoteMetadataBindingVersion, remoteMetadataAllocation, remoteMetadataMachineDigest,
		remoteMetadataOwnerTenantID, remoteMetadataIMPolicy, "empty_policy", "spoofed_policy", "binding_config",
		"ordinary_on_reserved_key", "unreachable", "different_container",
	} {
		t.Run(fault, func(t *testing.T) {
			f := newIMBindingFixture(t)
			key := f.key
			if fault == "ordinary_on_reserved_key" {
				key = imPhysicalKey(key)
			}
			binding := f.bindOrdinary(t, key)
			labels := f.engine.inspect["web"].Config.Labels
			switch fault {
			case "unreachable":
				f.engine.inspectErr = errors.New("inspect unavailable")
			case "different_container":
				item := f.engine.inspect["web"]
				item.ID = "someone-else"
				f.engine.inspect["web"] = item
			case "empty_policy":
				labels[remoteMetadataIMPolicy] = ""
			case "spoofed_policy":
				labels[remoteMetadataIMPolicy] = types.IMSandboxPolicyFromContext(f.ctx)
			case "binding_config":
				changed, err := f.mgr.bindings.DeleteIfMatch(f.ctx, key, SandboxTypeDocker, "web")
				require.NoError(t, err)
				require.True(t, changed)
				binding.ConfigID = "other"
				changed, err = f.mgr.bindings.Create(f.ctx, key, binding)
				require.NoError(t, err)
				require.True(t, changed)
			case "ordinary_on_reserved_key":
			default:
				labels[fault] = "invalid"
			}
			sid := f.key.SessionID
			_, err := f.mgr.PrepareIMBinding(f.ctx, sid, true)
			require.Error(t, err)
			_, err = f.mgr.QuiesceIMSession(f.ctx, sid, func(context.Context) error { return nil })
			require.Error(t, err)
			require.NotErrorIs(t, err, ErrIMSandboxNotFound)
			_, err = f.mgr.EnsureIMSession(f.ctx, sid, true)
			require.Error(t, err)
			require.Error(t, f.mgr.StopIMSession(WithIMExpectedSandbox(f.ctx, sid, "web"), sid, "web"))
			after, err := f.mgr.bindings.Get(f.ctx, key)
			require.NoError(t, err)
			require.Equal(t, &binding, after)
			require.True(t, f.engine.inspect["web"].State.Running)
			require.Empty(t, f.engine.stopped)
			require.Empty(t, f.engine.executed)
			require.Empty(t, f.engine.created)
			require.Empty(t, f.engine.started)
			require.Empty(t, f.engine.removed)
		})
	}
}

func TestIMBindingRejectsTwoIMWorkspaces(t *testing.T) {
	f := newIMBindingFixture(t)
	sid := f.key.SessionID
	id, err := f.mgr.EnsureIMSession(f.ctx, sid, true)
	require.NoError(t, err)
	legacy, err := f.mgr.lifecycle.createAndBind(f.ctx, f.key)
	require.NoError(t, err)
	require.NotEqual(t, legacy.ID(), id)
	_, err = f.mgr.PrepareIMBinding(f.ctx, sid, true)
	require.ErrorIs(t, err, types.ErrIMSandboxDenied)
	_, err = f.mgr.QuiesceIMSession(f.ctx, sid, nil)
	require.ErrorIs(t, err, types.ErrIMSandboxDenied)
	_, err = f.mgr.EnsureIMSession(f.ctx, sid, true)
	require.ErrorIs(t, err, types.ErrIMSandboxDenied)
	require.Empty(t, f.engine.stopped)
	require.Empty(t, f.engine.removed)
	require.Len(t, f.engine.created, 2)
}

func TestIMBindingFixedRouteDoesNotProbeWebWhenChildDisappears(t *testing.T) {
	f := newIMBindingFixture(t)
	sid := f.key.SessionID
	web := f.bindOrdinary(t, f.key)
	ctx, err := f.mgr.PrepareIMBinding(f.ctx, sid, true)
	require.NoError(t, err)
	id, err := f.mgr.EnsureIMSession(ctx, sid, true)
	require.NoError(t, err)
	safe := WithIMExpectedSandbox(ctx, sid, id)
	changed, err := f.mgr.bindings.DeleteIfMatch(ctx, imPhysicalKey(f.key), SandboxTypeDocker, id)
	require.NoError(t, err)
	require.True(t, changed)
	var inspected []string
	f.engine.inspectHook = func(id string) (container.InspectResponse, error) {
		inspected = append(inspected, id)
		return f.engine.inspect[id], nil
	}
	_, err = f.mgr.ReadSessionFileBounded(safe, sid, "/workspace/output/report.txt", 1024)
	require.Error(t, err)
	require.Error(t, f.mgr.StopIMSession(safe, sid, id))
	_, err = f.mgr.ExecIMShell(safe, sid, id, "echo ok", SessionWorkspaceRoot, time.Second, nil)
	require.Error(t, err)
	_, err = f.mgr.EnsureIMSession(safe, sid, true)
	require.Error(t, err)
	require.Empty(t, inspected)
	require.Empty(t, f.engine.stopped)
	require.Empty(t, f.engine.executed)
	require.Empty(t, f.engine.removed)
	require.Len(t, f.engine.created, 1)
	original, err := f.mgr.bindings.Get(f.ctx, f.key)
	require.NoError(t, err)
	require.Equal(t, &web, original)
}

func TestIMBindingCASLostDoesNotConnectWinner(t *testing.T) {
	for _, valid := range []bool{true, false} {
		t.Run(fmt.Sprintf("valid=%t", valid), func(t *testing.T) {
			f := newIMBindingFixture(t)
			key := imPhysicalKey(f.key)
			faults := &bindingStoreFaults{base: f.mgr.bindings}
			f.mgr.lifecycle.bindings = faults
			faults.beforeCreate = func() {
				winner := f.engine.inspect["im-1"]
				winner.ID = "winner"
				winner.State = &container.State{Status: "created"}
				if !valid {
					cfg := *winner.Config
					cfg.Labels = maps.Clone(cfg.Labels)
					delete(cfg.Labels, remoteMetadataIMPolicy)
					winner.Config = &cfg
				}
				f.engine.inspect["winner"] = winner
				binding := f.mgr.lifecycle.newBinding(key, "winner", f.engine.imageID, "", time.Now())
				created, err := f.mgr.bindings.Create(f.ctx, key, binding)
				require.NoError(t, err)
				require.True(t, created)
			}
			id, err := f.mgr.EnsureIMSession(f.ctx, f.key.SessionID, true)
			if valid {
				require.NoError(t, err)
				require.Equal(t, "winner", id)
			} else {
				require.Error(t, err)
			}
			require.Equal(t, []string{"im-1"}, f.engine.removed)
			require.Equal(t, []string{"im-1"}, f.engine.started)
			require.Empty(t, f.engine.executed)
			bound, err := f.mgr.bindings.Get(f.ctx, key)
			require.NoError(t, err)
			require.Equal(t, "winner", bound.SandboxID)
		})
	}
}

func TestIMBindingAdmissionAndSweepingAreSeparate(t *testing.T) {
	f := newIMBindingFixture(t)
	settings := f.mgr.dockerClient.settings
	settings.IdleTTL = time.Minute
	im := newDockerRemoteClientWithAPI(f.engine, settings)
	web := newDockerRemoteClientWithAPI(f.engine, settings)
	queue := dockerQueueFor(t.Name())
	im.admission = queue
	im.restrictToIM()
	require.Same(t, queue, im.admission)
	require.Nil(t, im.sweeper)
	require.NotNil(t, web.sweeper)
	now := time.Now().UTC()
	var items []container.Summary
	for id, labels := range map[string]map[string]string{
		"web":      {},
		"old_im":   {remoteMetadataIMPolicy: ""},
		"reserved": {remoteMetadataSessionID: imPhysicalKey(f.key).SessionID},
	} {
		labels[dockerManagedLabel] = "true"
		items = append(items, container.Summary{ID: id, State: "running", Created: now.Add(-time.Hour).Unix(), Labels: labels})
	}
	s, engine := newSweeperFixture(t, time.Minute, now, items)
	n, err := s.sweep(t.Context())
	require.NoError(t, err)
	require.Equal(t, 1, n)
	require.Equal(t, []string{"web"}, engine.stopped)
	require.Empty(t, engine.removed)
}

func TestIMBindingOrphanReaperProtectsReservedMetadataEvenWithoutGrace(t *testing.T) {
	key := imPhysicalKey(SessionSandboxKey{TenantID: 7, SessionID: "session"})
	client := &fakeReaperClient{summaries: []RemoteSandboxSummary{
		{ID: "legacy", Metadata: map[string]string{remoteMetadataIMPolicy: fmt.Sprintf("%064x", 1)}},
		{ID: "damaged", Metadata: map[string]string{remoteMetadataIMPolicy: ""}},
		{ID: "isolated", Metadata: map[string]string{remoteMetadataSessionID: key.SessionID}},
		{ID: "ordinary", Metadata: map[string]string{remoteMetadataSessionID: "session"}},
	}}
	deleted, err := ReapOrphanSandboxes(t.Context(), OrphanReaperDeps{Client: client, TenantID: 7})
	require.NoError(t, err)
	require.Equal(t, 1, deleted)
	require.Equal(t, []string{"ordinary"}, client.deleted)
}

func TestIMBindingLegacyWebLifecycleCannotRetireIM(t *testing.T) {
	for _, op := range []string{"resolve", "stale", "destroy", "owner_missing", "lost_binding", "wrong_provider", "wrong_provider_destroy", "unavailable", "damaged_policy"} {
		t.Run(op, func(t *testing.T) {
			f := newIMBindingFixture(t)
			legacy, err := f.mgr.lifecycle.createAndBind(f.ctx, f.key)
			require.NoError(t, err)
			web := f.resolve(t, false)
			webCtx := context.WithValue(t.Context(), types.TenantIDContextKey, f.key.TenantID)
			if op == "stale" {
				marked, err := web.bindings.InvalidateByConfig(webCtx, f.key.TenantID, "cfg")
				require.NoError(t, err)
				require.Equal(t, 1, marked)
			}
			before, err := web.bindings.Get(webCtx, f.key)
			require.NoError(t, err)
			switch op {
			case "owner_missing":
				web.lifecycle.sessionChecker = &fakeSessionExistenceChecker{exists: false}
			case "wrong_provider", "wrong_provider_destroy":
				web.lifecycle.client = newFakeRemoteClient(SandboxTypeE2B)
			case "unavailable":
				f.engine.inspectErr = errors.New("cannot inspect")
			case "damaged_policy":
				f.engine.inspect[legacy.ID()].Config.Labels[remoteMetadataIMPolicy] = ""
			}
			switch op {
			case "destroy", "unavailable", "damaged_policy", "wrong_provider_destroy":
				err = web.DestroySession(webCtx, f.key.SessionID)
			case "lost_binding":
				err = web.dropBoundSandbox(webCtx, f.key, legacy.ID())
			default:
				_, err = web.resolveSession(webCtx, f.key.SessionID)
			}
			require.Error(t, err)
			after, getErr := web.bindings.Get(webCtx, f.key)
			require.NoError(t, getErr)
			require.Equal(t, before, after)
			require.Empty(t, f.engine.removed)
			require.Empty(t, f.engine.stopped)
			require.Len(t, f.engine.created, 1)
			require.Equal(t, []string{legacy.ID()}, f.engine.started)
		})
	}
}

func TestIMBindingWebCanStillRetireOrdinaryDocker(t *testing.T) {
	for _, legacy := range []bool{true, false} {
		t.Run(fmt.Sprintf("without_config_id=%t", legacy), func(t *testing.T) {
			f := newIMBindingFixture(t)
			if legacy {
				f.mgr.lifecycle.sandboxConfigID = ""
			}
			f.bindOrdinary(t, f.key)
			if legacy {
				delete(f.engine.inspect["web"].Config.Labels, remoteMetadataConfigID)
				f.mgr.lifecycle.sandboxConfigID = "cfg"
				_, err := f.mgr.PrepareIMBinding(f.ctx, f.key.SessionID, true)
				require.ErrorIs(t, err, types.ErrIMSandboxDenied)
			}
			web := f.resolve(t, false)
			webCtx := context.WithValue(t.Context(), types.TenantIDContextKey, f.key.TenantID)
			require.NoError(t, web.DestroySession(webCtx, f.key.SessionID))
			require.Equal(t, []string{"web"}, f.engine.removed)
			after, err := web.bindings.Get(webCtx, f.key)
			require.NoError(t, err)
			require.Nil(t, after)
		})
	}
}

func TestIMBindingEnforcesScopeAndRejectsAlternateEntrypoints(t *testing.T) {
	f := newIMBindingFixture(t)
	sid := f.key.SessionID
	grant, ok := types.IMSandboxGrantFromContext(f.ctx)
	require.True(t, ok)
	grant.TenantID++
	crossTenant := context.WithValue(types.WithIMSandboxGrant(f.ctx, grant), types.TenantIDContextKey, grant.TenantID)
	grant.TenantID = f.key.TenantID
	grant.ConfigID = "wrong"
	wrongConfig := types.WithIMSandboxGrant(f.ctx, grant)
	for _, ctx := range []context.Context{crossTenant, wrongConfig, types.WithoutIMSandboxExecution(f.ctx)} {
		_, err := f.mgr.PrepareIMBinding(ctx, sid, true)
		require.ErrorIs(t, err, types.ErrIMSandboxDenied)
	}
	web := f.resolve(t, false)
	webCtx := context.WithValue(t.Context(), types.TenantIDContextKey, f.key.TenantID)
	_, err := web.resolveSession(webCtx, imPhysicalKey(f.key).SessionID)
	require.ErrorIs(t, err, types.ErrIMSandboxDenied)
	_, err = web.resolveSession(types.WithIMSandboxGrant(webCtx, grant), sid)
	require.ErrorIs(t, err, types.ErrIMSandboxDenied)
	require.Empty(t, f.engine.created)
	ctx, err := f.mgr.PrepareIMBinding(f.ctx, sid, true)
	require.NoError(t, err)
	id, err := f.mgr.EnsureIMSession(ctx, sid, true)
	require.NoError(t, err)
	safe := WithIMExpectedSandbox(ctx, sid, id)
	_, err = f.mgr.OpenSessionTerminal(safe, sid, RemoteTerminalOptions{AllowResume: true})
	require.ErrorIs(t, err, types.ErrIMSandboxDenied)
	_, err = f.mgr.CreateForkSnapshot(safe, sid, "copy")
	require.ErrorIs(t, err, types.ErrIMSandboxDenied)
	_, err = f.mgr.Execute(safe, &ExecuteConfig{SkipValidation: true})
	require.ErrorIs(t, err, types.ErrIMSandboxDenied)
	grant.ConfigID = "cfg"
	grant.Revalidate = func(context.Context) error { return types.ErrIMSandboxDenied }
	revoked := types.WithIMSandboxGrant(safe, grant)
	_, err = f.mgr.EnsureIMSession(revoked, sid, true)
	require.ErrorIs(t, err, types.ErrIMSandboxDenied)
	require.NoError(t, f.mgr.StopIMSession(revoked, sid, id))
	require.Equal(t, []string{id}, f.engine.stopped)
	require.Len(t, f.engine.created, 1)
	require.Empty(t, f.engine.executed)
}

func TestIMBindingRotationKeepsWebAndResetsOnlyVerifiedIMIdentity(t *testing.T) {
	f := newIMBindingFixture(t)
	web := f.bindOrdinary(t, f.key)
	sid := f.key.SessionID
	original, err := f.mgr.PrepareIMBinding(f.ctx, sid, true)
	require.NoError(t, err)
	oldID, err := f.mgr.EnsureIMSession(original, sid, true)
	require.NoError(t, err)
	next := f.resolve(t, true)
	fingerprint := fmt.Sprintf("%064x", 42)
	next.lifecycle.createRequest.Metadata[remoteMetadataIMPolicy] = fingerprint
	_, err = next.EnsureIMSession(types.WithIMSandboxPolicy(original, fingerprint), sid, false)
	require.ErrorIs(t, err, types.ErrIMSandboxDenied)
	ctx, err := next.PrepareIMBinding(types.WithIMSandboxPolicy(f.ctx, fingerprint), sid, true)
	require.NoError(t, err)
	_, err = next.QuiesceIMSession(ctx, sid, func(context.Context) error { return nil })
	require.NoError(t, err)
	require.Equal(t, []string{oldID}, f.engine.stopped)
	require.Equal(t, []string{oldID}, f.engine.removed)
	_, err = next.EnsureIMSession(ctx, sid, false)
	require.ErrorIs(t, err, ErrIMSandboxNotFound)
	id, err := next.EnsureIMSession(ctx, sid, true)
	require.NoError(t, err)
	require.NotEqual(t, oldID, id)
	_, err = f.mgr.EnsureIMSession(original, sid, false)
	require.ErrorIs(t, err, ErrBoundSandboxChanged)
	after, err := f.mgr.bindings.Get(f.ctx, f.key)
	require.NoError(t, err)
	require.Equal(t, &web, after)
}

func TestIMBindingLateArrivalDuringQuiesceIsRemembered(t *testing.T) {
	f := newIMBindingFixture(t)
	sid := f.key.SessionID
	prepared, err := f.mgr.PrepareIMBinding(f.ctx, sid, true)
	require.NoError(t, err)
	id, err := f.mgr.EnsureIMSession(f.ctx, sid, true)
	require.NoError(t, err)
	_, err = f.mgr.QuiesceIMSession(prepared, sid, nil)
	require.NoError(t, err)
	deleted, err := f.mgr.bindings.DeleteIfMatch(f.ctx, imPhysicalKey(f.key), SandboxTypeDocker, id)
	require.NoError(t, err)
	require.True(t, deleted)
	_, err = f.mgr.EnsureIMSession(prepared, sid, true)
	require.ErrorIs(t, err, ErrBoundSandboxChanged)
	require.Len(t, f.engine.created, 1)
}

func TestIMBindingWebRecoverySkipsLegacyDuplicate(t *testing.T) {
	f := newIMBindingFixture(t)
	old, err := f.mgr.lifecycle.createAndBind(f.ctx, f.key)
	require.NoError(t, err)
	for _, id := range []string{old.ID(), "web"} {
		if id == "web" {
			f.bindOrdinary(t, f.key)
		}
		deleted, err := f.mgr.bindings.DeleteIfMatch(f.ctx, f.key, SandboxTypeDocker, id)
		require.NoError(t, err)
		require.True(t, deleted)
		f.engine.list = append(f.engine.list, container.Summary{ID: id, State: "running", Labels: f.engine.inspect[id].Config.Labels})
	}
	web := f.resolve(t, false)
	webCtx := context.WithValue(t.Context(), types.TenantIDContextKey, f.key.TenantID)
	h, err := web.resolveSession(webCtx, f.key.SessionID)
	require.NoError(t, err)
	require.Equal(t, "web", h.ID())
	require.Empty(t, f.engine.removed)
	require.Len(t, f.engine.created, 1)
}

func TestIMBindingCASUnknownWinnerDoesNotDelete(t *testing.T) {
	f := newIMBindingFixture(t)
	faults := &bindingStoreFaults{base: f.mgr.bindings, createErr: errors.New("commit outcome unknown")}
	f.mgr.lifecycle.bindings = faults
	faults.beforeCreate = func() { faults.getErr = errors.New("read unavailable") }
	_, err := f.mgr.EnsureIMSession(f.ctx, f.key.SessionID, true)
	require.ErrorIs(t, err, faults.createErr)
	require.ErrorIs(t, err, faults.getErr)
	require.Empty(t, f.engine.removed)
}

func TestIMBindingConnectRechecksLastInspection(t *testing.T) {
	f := newIMBindingFixture(t)
	sid := f.key.SessionID
	id, err := f.mgr.EnsureIMSession(f.ctx, sid, true)
	require.NoError(t, err)
	safe := WithIMExpectedSandbox(f.ctx, sid, id)
	require.NoError(t, f.mgr.StopIMSession(safe, sid, id))
	count := 0
	f.engine.inspectHook = func(id string) (container.InspectResponse, error) {
		count++
		result := f.engine.inspect[id]
		if count > 1 {
			cfg := *result.Config
			cfg.Labels = maps.Clone(cfg.Labels)
			delete(cfg.Labels, remoteMetadataIMPolicy)
			result.Config = &cfg
		}
		return result, nil
	}
	_, err = f.mgr.ReadSessionFileBounded(safe, sid, "/workspace/output/report.txt", 1024)
	require.ErrorIs(t, err, types.ErrIMSandboxDenied)
	require.Len(t, f.engine.started, 1)
	require.Empty(t, f.engine.executed)
}
