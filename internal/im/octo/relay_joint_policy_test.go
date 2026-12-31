package octo

import (
	"context"
	"net/http"
	"os"
	"sync"
	"testing"
	"time"

	oi "github.com/Tencent/WeKnora/internal/octointegration"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestRelayJointPolicyAndEvidence(t *testing.T) {
	t.Parallel()
	f := newRelayFlow(t)
	f.activate(t, "Example", "expert_bot")
	f.activate(t, "Sample", "second_bot")
	observe := observeExpert(t, f, false)
	const question = "Example 如何配置；Sample 如何使用"
	// Explicit external disable blocks even when authorized targets exist;
	// internal CollaborationModeOff alone permits external comparison.
	offFlow := newRelayFlow(t)
	offFlow.activate(t, "Example", "expert_bot")
	offFlow.activate(t, "Sample", "second_bot")
	offObserve := observeExpert(t, offFlow, false)
	require.NoError(t, offFlow.a.db.Create(&oi.ExpertPolicy{TenantID: 1, Kind: "agent", OwnerID: "agent", Mode: "disabled", TargetIDs: "[]", Strategy: "inherit", Revision: 1}).Error)
	explicitOff := offFlow.question(t, "45", "alice", question)
	explicitOff.AgentPolicy = &types.CollaborationConfig{Mode: types.CollaborationModeOff}
	handled, err := offFlow.run(t, explicitOff)
	require.NoError(t, err)
	require.False(t, handled)
	require.Empty(t, offObserve())

	require.NoError(t, offFlow.a.db.Where("tenant_id = 1 AND kind = 'agent' AND owner_id = 'agent'").Delete(&oi.ExpertPolicy{}).Error)
	internalOff := offFlow.question(t, "42", "alice", question)
	internalOff.AgentPolicy = &types.CollaborationConfig{Mode: types.CollaborationModeOff}
	handled, err = offFlow.run(t, internalOff)
	require.NoError(t, err)
	require.True(t, handled)
	require.Len(t, offObserve(), 3)

	refuse := f.question(t, "43", "alice", "/no-internal "+question)
	require.Equal(t, types.CollaborationModeOff, refuse.JointPolicy().Mode)
	_, _ = f.run(t, refuse)
	require.Empty(t, observe())
	nlNoBlock := f.question(t, "44", "alice", "不要使用多智能体，"+question)
	require.Equal(t, types.CollaborationModeAuto, nlNoBlock.JointPolicy().Mode)

	delayed := newRelayFlow(t)
	delayed.activate(t, "Example", "expert_bot")
	delayed.activate(t, "Sample", "second_bot")
	delayedObserve := observeExpert(t, delayed, false)
	lateIn := delayed.question(t, "42", "alice", question)
	lateIn.AgentPolicy = &types.CollaborationConfig{Mode: types.CollaborationModeAuto, MaxConcurrency: 1, TimeoutSeconds: 10}
	require.NoError(t, delayed.a.inboxQuery(t.Context(), lateIn.Message.MessageID).Model(&Inbox{}).Update("created_at", time.Now().Add(-12*time.Second)).Error)
	handled, err = delayed.run(t, lateIn)
	require.True(t, handled)
	require.NoError(t, err)
	require.NotEmpty(t, delayedObserve(), "the per-request wait starts after confirmation, not from receipt age")

	in := f.question(t, "42", "alice", question)
	in.AgentPolicy = &types.CollaborationConfig{Mode: types.CollaborationModeAuto, MaxConcurrency: 1, TimeoutSeconds: 10}
	require.Equal(t, 1, in.JointPolicy().MaxConcurrency)
	in.Local = func(context.Context) (string, error) { return "本地参考：仅适用于旧版本", nil }
	handled, err = f.run(t, in)
	require.NoError(t, err)
	require.True(t, handled)
	sent := observe()
	require.Len(t, sent, 3)
	for _, outbound := range sent[:2] {
		require.NotContains(t, outbound, "旧版本")
	}
	require.Contains(t, sent[2], "仅适用于旧版本")
	require.Contains(t, sent[2], "冲突")
	require.Contains(t, sent[2], "第二份资料")
	_, _ = f.run(t, in)
	require.Equal(t, sent, observe())
}

func setupLocalExpertFlow(t *testing.T) (*relayFlow, *oi.Store, string) {
	t.Helper()
	f := newRelayFlow(t)
	db := f.a.db
	for _, script := range []string{"000091_octo_internal_experts", "000092_octo_team_templates"} {
		raw, err := os.ReadFile("../../../migrations/sqlite/" + script + ".up.sql")
		require.NoError(t, err)
		require.NoError(t, db.Exec(string(raw)).Error)
	}
	require.NoError(t, db.AutoMigrate(&types.CustomAgent{}, &types.TenantMember{}, &types.Model{}, &types.TenantSkillEntity{}))
	require.NoError(t, db.Exec(`
		CREATE TABLE users (id TEXT PRIMARY KEY, is_active BOOLEAN, deleted_at DATETIME);
		INSERT INTO users VALUES ('maintainer', true, NULL);
	`).Error)
	require.NoError(t, db.Create(&types.TenantMember{UserID: "maintainer", TenantID: 1, Role: types.TenantRoleAdmin, Status: types.TenantMemberStatusActive}).Error)
	require.NoError(t, db.Create(&types.CustomAgent{ID: "agent-local", TenantID: 1, CreatedBy: "maintainer", Name: "口径专家", Config: types.CustomAgentConfig{
		AgentMode: types.AgentModeSmartReasoning, KBSelectionMode: "selected", KnowledgeBases: []string{"kb"},
	}}).Error)

	h := oi.NewHandler(db)
	f.admin.POST("/experts", h.CreateInternalExpert)
	f.admin.POST("/experts/:id/simulate", h.SimulateInternalExpert)
	f.admin.POST("/experts/:id/publish", h.PublishInternalExpert)
	f.admin.POST("/experts/:id/pause", h.PauseInternalExpert)

	created := f.adminRequest(t, "POST", "/experts", gin.H{"draft": gin.H{
		"agent_id": "agent-local", "name": "口径专家", "responsibility": "核对内部口径手册",
		"allow_delegation": true, "positive_examples": []string{"Example 如何配置"},
		"negative_examples": []string{"删除账户"}, "knowledge_base_ids": []string{"kb"},
		"im_grants": []gin.H{{"account_id": "origin", "scope_id": "scope", "user_id": "alice"}},
	}})
	expertID := created["id"].(string)
	sim := f.adminRequest(t, "POST", "/experts/"+expertID+"/simulate", gin.H{"revision": 1, "question": "Example 如何配置"})
	f.adminRequest(t, "POST", "/experts/"+expertID+"/publish", gin.H{"revision": 1, "simulation_token": sim["simulation_token"]})

	f.activate(t, "Example", "expert_bot")
	f.activate(t, "Sample", "second_bot")
	return f, oi.NewStore(db), expertID
}

func TestRelayJointLocalExpertCancelAndLateArrival(t *testing.T) {
	t.Parallel()
	const question = "Example 如何配置；Sample 如何使用"

	t.Run("joint_summary_and_replay", func(t *testing.T) {
		t.Parallel()
		f, store, expertID := setupLocalExpertFlow(t)
		observe := observeExpert(t, f, false)
		in := f.question(t, "42", "alice", question)
		in.AgentPolicy = &types.CollaborationConfig{Mode: types.CollaborationModeAuto, MaxConcurrency: 1, TimeoutSeconds: 15}
		in.Local = func(ctx context.Context) (string, error) {
			resolved, err := store.ResolveIMExpert(ctx, 1, "origin", "scope", "alice", expertID, 2)
			if err != nil {
				return "", err
			}
			return resolved.Name + "（v2）参考：仅适用于旧版本", nil
		}
		handled, err := f.run(t, in)
		require.NoError(t, err)
		require.True(t, handled)
		sent := observe()
		require.Len(t, sent, 3)
		for _, outbound := range sent[:2] {
			require.NotContains(t, outbound, "旧版本")
			require.NotContains(t, outbound, "口径专家")
		}
		require.Contains(t, sent[2], "口径专家")
		require.Contains(t, sent[2], "仅适用于旧版本")
		require.Contains(t, sent[2], "冲突")
		require.Contains(t, sent[2], "第二份资料")
		_, _ = f.run(t, in)
		require.Equal(t, sent, observe())
	})

	t.Run("midflight_local_expert_pause", func(t *testing.T) {
		t.Parallel()
		f, store, expertID := setupLocalExpertFlow(t)
		in := f.question(t, "42", "alice", question)
		in.AgentPolicy = &types.CollaborationConfig{Mode: types.CollaborationModeAuto, MaxConcurrency: 1, TimeoutSeconds: 15}
		baseRecheck := in.Recheck
		in.Recheck = func(ctx context.Context) error {
			if err := baseRecheck(ctx); err != nil {
				return err
			}
			_, err := store.ResolveIMExpert(ctx, 1, "origin", "scope", "alice", expertID, 2)
			return err
		}
		in.Progress = func() {
			f.adminRequest(t, "POST", "/experts/"+expertID+"/pause", gin.H{"revision": 2})
		}
		handled, err := f.run(t, in)
		require.True(t, handled)
		require.Error(t, err)
		require.Zero(t, f.replies.Load())
	})

	t.Run("midflight_cancel_and_late_arrival", func(t *testing.T) {
		t.Parallel()
		f, _, _ := setupLocalExpertFlow(t)
		pollEntered := make(chan struct{})
		releaseLate := make(chan struct{})
		basePlatform := f.platform(t)
		var gateOnce sync.Once
		lateSrv := newRelayTransportTest(t, func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/v1/bot/messages/sync" {
				gateOnce.Do(func() { close(pollEntered) })
				select {
				case <-releaseLate:
				case <-r.Context().Done():
					return
				}
			}
			basePlatform(w, r)
		})
		f.a.api.base = lateSrv.api.base
		lateIn := f.question(t, "42", "alice", "Example 如何配置")
		cancelCtx, cancel := context.WithCancel(t.Context())
		cancelCtx = types.WithChannelCollaboration(cancelCtx, &types.ChannelCollaboration{
			TenantID: 1, Platform: "octo", ChannelID: "channel", SenderID: "alice",
			SessionID: lateIn.SessionID, ScopeID: "scope", AccountID: "origin",
			Reauthorize: lateIn.Recheck, Progress: func(types.ChannelCollaborationStatus) {},
		})
		done := make(chan error, 1)
		go func() {
			_, runErr := f.a.DispatchAssignments(cancelCtx, lateIn.toDispatchRequest())
			done <- runErr
		}()
		select {
		case <-pollEntered:
		case <-time.After(5 * time.Second):
			t.Fatal("external poll did not start")
		}
		cancel()
		select {
		case runErr := <-done:
			require.Error(t, runErr)
		case <-time.After(5 * time.Second):
			t.Fatal("cancelled relay did not exit")
		}
		close(releaseLate)
		require.Zero(t, f.replies.Load())
	})
}
