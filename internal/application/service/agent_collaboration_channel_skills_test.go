package service

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/Tencent/WeKnora/internal/agent/collaboration"
	"github.com/Tencent/WeKnora/internal/event"
	"github.com/Tencent/WeKnora/internal/types"
)

func newSpecialistTurn(t *testing.T) (*channelTestTurn, types.IMMemberSkillGrant) {
	t.Helper()
	f := newChannelTestTurn(t)
	db := f.service.db
	require.NoError(t, db.AutoMigrate(&types.TenantSandboxConfigEntity{}, &types.TenantSkillEntity{}))
	require.NoError(t, db.Create(&types.TenantSandboxConfigEntity{ID: "member-box", TenantID: 7, Name: "test"}).Error)
	skill := &types.TenantSkillEntity{ID: "install", TenantID: 7, SandboxConfigID: "member-box", Name: "report", Enabled: true, Status: types.SkillStatusReady, Instructions: "private guidance", BundleRef: "private object"}
	require.NoError(t, db.Create(skill).Error)
	f.cfg.SkillsEnabled = false
	f.cfg.TenantSkills = nil
	f.cfg.Collaboration.Members[0].AgentID = "specialist"
	f.cfg.Collaboration.Members[0].SkillNames = []string{"report"}
	g := types.IMMemberSkillGrant{TenantID: 7, Name: "research", AgentID: "specialist", LeadAgentID: "a", SessionID: "parent", SandboxConfigID: "member-box", ExpertID: "expert", Revision: 2, SkillNames: []string{"report"}}
	_, g.SkillDigest = types.IMMemberSkillSnapshot(db, g.TenantID, g.SandboxConfigID, g.SkillNames)
	require.NotEmpty(t, g.SkillDigest)
	f.ctx = types.WithIMSandboxRequests(f.ctx, false, true)
	f.ctx = types.WithIMMemberSkillGrants(f.ctx, []types.IMMemberSkillGrant{g})
	return f, g
}

func TestChannelCollaborationSpecialist(t *testing.T) {
	f, g := newSpecialistTurn(t)
	g.SkillNames[0] = "changed"
	workers := make(chan channelWorkerObservation, 2)
	f.service.Bind(&collaborationSessions{run: func(ctx context.Context, req *types.QARequest, bus *event.EventBus) error {
		observation := f.observe(ctx, req)
		workers <- observation
		if observation.err != nil {
			return observation.err
		}
		return bus.Emit(ctx, event.Event{Type: event.EventAgentComplete, Data: event.AgentCompleteData{FinalAnswer: "done"}})
	}})
	turn := f.attach(t)
	require.Nil(t, turn.workers["review"].specialist)
	specialist := turn.workers["research"]
	require.NotNil(t, specialist.specialist)
	require.Contains(t, specialist.specialist.note, "private guidance")
	require.NotContains(t, specialist.specialist.note, "private object")
	require.NotContains(t, specialist.snapshot, "private guidance")
	require.NotContains(t, specialist.snapshot, "member-box")
	require.False(t, f.cfg.SkillsEnabled)
	f.service.Runtime.Tick(f.ctx)
	for range 2 {
		got := receiveChannelWorker(t, workers)
		require.NoError(t, got.err)
		require.NotContains(t, got.registry.ListTools(), "shell_exec")
		require.NotContains(t, got.registry.ListTools(), "read_file")
	}
	require.Eventually(t, func() bool {
		group, err := f.service.Runtime.Store.Read(f.ctx, f.scope)
		return err == nil && len(group.Events) == 2
	}, 5*time.Second, 10*time.Millisecond)
	data, err := json.Marshal(f.group(t))
	require.NoError(t, err)
	require.NotContains(t, string(data), "private guidance")
	require.NotContains(t, string(data), "private object")
}

func TestChannelCollaborationSpecialistChangedBeforeFirstPin(t *testing.T) {
	f, _ := newSpecialistTurn(t)
	workers, err := channelWorkerGrants(f.ctx, f.cfg, nil)
	require.NoError(t, err)
	require.NoError(t, f.service.db.Exec("UPDATE tenant_skills SET instructions='changed' WHERE id='install'").Error)
	require.False(t, f.service.checkMemberInstructions(f.ctx, workers, true))
}

func TestChannelCollaborationSpecialistDenied(t *testing.T) {
	f, g := newSpecialistTurn(t)
	for _, ctx := range []context.Context{
		types.WithIMSandboxRequests(f.ctx, true, false),
		types.WithoutIMSandboxExecution(f.ctx),
		types.WithIMMemberSkillGrants(f.ctx, nil),
		types.WithIMMemberSkillGrants(f.ctx, []types.IMMemberSkillGrant{g, g}),
		context.WithValue(f.ctx, agentSandboxBlockedKey{}, true),
	} {
		_, err := channelWorkerGrants(ctx, f.cfg, nil)
		require.ErrorIs(t, err, collaboration.ErrScope)
	}
	for _, change := range []func(*types.IMMemberSkillGrant){
		func(g *types.IMMemberSkillGrant) { g.TenantID++ },
		func(g *types.IMMemberSkillGrant) { g.AgentID = "wrong" },
		func(g *types.IMMemberSkillGrant) { g.SessionID = "wrong" },
		func(g *types.IMMemberSkillGrant) { g.LeadAgentID = "wrong" },
		func(g *types.IMMemberSkillGrant) { g.SkillNames = []string{"other"} },
	} {
		stale := g
		change(&stale)
		_, err := channelWorkerGrants(types.WithIMMemberSkillGrants(f.ctx, []types.IMMemberSkillGrant{stale}), f.cfg, nil)
		require.ErrorIs(t, err, collaboration.ErrScope)
	}
}

func TestChannelCollaborationSpecialistRevocation(t *testing.T) {
	for _, column := range []string{"enabled", "instructions", "sandbox_config_id", "tenant_id", "status"} {
		t.Run(column, func(t *testing.T) {
			f, _ := newSpecialistTurn(t)
			turn := f.attach(t)
			require.NoError(t, f.service.authorizeChannel(f.ctx, turn))
			var value any = "changed"
			if column == "enabled" {
				value = false
			}
			if column == "tenant_id" {
				value = 8
			}
			require.NoError(t, f.service.db.Model(&types.TenantSkillEntity{}).Where("id=?", "install").UpdateColumn(column, value).Error)
			require.ErrorIs(t, f.service.authorizeChannel(f.ctx, turn), collaboration.ErrScope)
			require.Error(t, turn.live.Err())
		})
	}
}
