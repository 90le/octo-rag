package octointegration

import (
	"context"
	"encoding/json"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/utils"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestResolveExternalAccessCoversAllBlockersAndProtectsNames(t *testing.T) {
	t.Setenv("SYSTEM_AES_KEY", strings.Repeat("x", 32))
	s, _, target, scope, r := relayAdminSetup(t)
	store := NewStore(s.db)
	relaySourceFixture(t, store, scope)
	require.NoError(t, s.db.AutoMigrate(&types.CustomAgent{}))
	agent := types.CustomAgent{
		TenantID: 1,
		ID:       "agent",
		Name:     "configured",
		Config:   types.CustomAgentConfig{ModelID: "entry-model", AgentMode: types.AgentModeSmartReasoning},
	}
	require.NoError(t, s.db.Create(&agent).Error)

	rule := sampleRelayRule(scope.ID)
	rule.Name = "SecretRestrictedAssistant"
	rule.Aliases = []string{"SecretAlias"}
	target = publishPlannerRule(t, s, target, rule)
	require.NoError(t, s.db.Create(&relayGrant{TenantID: 1, TargetID: target.ID, Revision: target.Revision, GrantDigest: "synthetic"}).Error)

	channelOn := true
	mode, err := utils.EncryptAESGCM("auto", utils.GetAESKey())
	require.NoError(t, err)
	require.NoError(t, s.db.Exec("UPDATE im_channels SET credentials=json_set(credentials,'$.collaboration',json_object('mode',?,'timeout_seconds',600,'max_concurrency',3))", mode).Error)
	policyCheck := func(cfg map[string]any) bool {
		fields, _ := cfg["collaboration"].(map[string]any)
		return channelOn && fields["mode"] == "auto"
	}
	h := NewHandler(s.db).WithEmployeeExperts(nil, previewModels{model: &previewChat{}}).WithRelayChannelPolicy(policyCheck)
	r.Use(func(c *gin.Context) {
		ctx := context.WithValue(c.Request.Context(), types.TenantIDContextKey, uint64(1))
		c.Request = c.Request.WithContext(ctx)
	})
	r.POST("/simulate/:target_id", h.PreviewRelayRule)
	r.GET("/availability", h.RelayAvailability)

	baseReq := func() ExternalAccessRequest {
		return ExternalAccessRequest{
			TenantID:           1,
			AgentID:            agent.ID,
			ScopeID:            scope.ID,
			Role:               "member",
			Question:           "请查询指标",
			ChannelPolicyCheck: policyCheck,
		}
	}

	// Happy path (admin vs non-admin projection).
	okAdmin, err := store.ResolveExternalAccess(t.Context(), func() ExternalAccessRequest {
		req := baseReq()
		req.IncludeAdminTargets = true
		return req
	}())
	require.NoError(t, err)
	require.True(t, okAdmin.Enabled)
	require.Equal(t, AccessBlockerNone, okAdmin.PrimaryBlocker)
	require.Len(t, okAdmin.AllowedTargets, 1)
	require.Empty(t, okAdmin.BlockedTargets)

	okUser, err := store.ResolveExternalAccess(t.Context(), baseReq())
	require.NoError(t, err)
	require.True(t, okUser.Enabled)
	require.Nil(t, okUser.AllowedTargets)
	require.Nil(t, okUser.BlockedTargets)

	// Static request-shape blockers.
	for _, tc := range []struct {
		name   string
		mutate func(*ExternalAccessRequest)
		want   string
	}{
		{"dm", func(q *ExternalAccessRequest) { q.DM = true }, AccessBlockerDMNotSupported},
		{"attachment", func(q *ExternalAccessRequest) { q.HasAttachment = true }, AccessBlockerAttachmentTurn},
		{"local_only", func(q *ExternalAccessRequest) { q.LocalOnly = true }, AccessBlockerLocalOnly},
		{"channel_off_flag", func(q *ExternalAccessRequest) { q.ChannelOff = true }, AccessBlockerChannelOff},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := baseReq()
			tc.mutate(&req)
			d, err := store.ResolveExternalAccess(t.Context(), req)
			require.NoError(t, err)
			require.False(t, d.Enabled)
			require.Equal(t, tc.want, d.PrimaryBlocker)
			require.NotEmpty(t, d.FixPath)
			require.NotContains(t, d.FixPath, rule.Name)
		})
	}

	// channel_off shared parity across ResolveExternalAccess, availability, and preview.
	channelOn = false
	dOff, err := store.ResolveExternalAccess(t.Context(), baseReq())
	require.NoError(t, err)
	require.Equal(t, AccessBlockerChannelOff, dOff.PrimaryBlocker)
	availBody := relayRequest(t, r, "GET", "/availability?agent_id=agent&scope_id="+scope.ID+"&role=member", nil, false, 200)
	require.Contains(t, availBody, `"reason":"channel"`)
	simBody := relayRequest(t, r, "POST", "/simulate/"+target.ID, gin.H{"scope_id": scope.ID, "role": "member", "question": "Demo 如何同步", "agent_id": "agent"}, false, 200)
	var simResp map[string]any
	require.NoError(t, json.Unmarshal([]byte(simBody), &simResp))
	simData := simResp["data"].(map[string]any)
	require.Equal(t, AccessBlockerChannelOff, simData["primary_blocker"])
	require.Equal(t, dOff.FixPath, simData["fix_path"])
	channelOn = true

	// Internal CollaborationModeOff no longer implicitly blocks external consultation
	// when the entry agent is enabled and an authorized target exists.
	agentOff := agent
	agentOff.Config.Collaboration = &types.CollaborationConfig{Mode: types.CollaborationModeOff}
	reqOff := baseReq()
	reqOff.Agent = &agentOff
	dAgentOff, err := store.ResolveExternalAccess(t.Context(), reqOff)
	require.NoError(t, err)
	require.True(t, dAgentOff.Enabled)
	require.Equal(t, AccessBlockerNone, dAgentOff.PrimaryBlocker)
	require.Empty(t, dAgentOff.FixPath)

	// Explicit agent local_only policy blocks even when authorized target exists.
	require.NoError(t, s.db.Create(&ExpertPolicy{TenantID: 1, Kind: "agent", OwnerID: agent.ID, Mode: "inherit", TargetIDs: "[]", Strategy: "local_only", Revision: 1}).Error)
	dAgentLocal, err := store.ResolveExternalAccess(t.Context(), reqOff)
	require.NoError(t, err)
	require.False(t, dAgentLocal.Enabled)
	require.Equal(t, AccessBlockerLocalOnly, dAgentLocal.PrimaryBlocker)
	require.NotEmpty(t, dAgentLocal.FixPath)
	require.NoError(t, s.db.Where("kind='agent' AND owner_id=?", agent.ID).Delete(&ExpertPolicy{}).Error)

	// agent_policy_disabled.
	require.NoError(t, s.db.Create(&ExpertPolicy{TenantID: 1, Kind: "agent", OwnerID: agent.ID, Mode: "disabled", TargetIDs: "[]", Strategy: "inherit", Revision: 1}).Error)
	dAgentPol, err := store.ResolveExternalAccess(t.Context(), baseReq())
	require.NoError(t, err)
	require.Equal(t, AccessBlockerAgentPolicyDisabled, dAgentPol.PrimaryBlocker)
	require.NoError(t, s.db.Where("kind='agent' AND owner_id=?", agent.ID).Delete(&ExpertPolicy{}).Error)

	// scope_policy_disabled.
	require.NoError(t, s.db.Create(&ExpertPolicy{TenantID: 1, Kind: "scope", OwnerID: scope.ID, Mode: "disabled", TargetIDs: "[]", Strategy: "inherit", Revision: 1}).Error)
	dScopePol, err := store.ResolveExternalAccess(t.Context(), baseReq())
	require.NoError(t, err)
	require.Equal(t, AccessBlockerScopePolicyDisabled, dScopePol.PrimaryBlocker)
	require.NoError(t, s.db.Where("kind='scope' AND owner_id=?", scope.ID).Delete(&ExpertPolicy{}).Error)

	// target_restricted_mention must NOT leak restricted target name/id when IncludeAdminTargets=false.
	reqMention := baseReq()
	reqMention.Role = "admin"
	reqMention.Question = "请问 SecretRestrictedAssistant 的口径是什么？"
	dMention, err := store.ResolveExternalAccess(t.Context(), reqMention)
	require.NoError(t, err)
	require.Equal(t, AccessBlockerTargetRestrictedMention, dMention.PrimaryBlocker)
	require.Nil(t, dMention.AllowedTargets)
	require.Nil(t, dMention.BlockedTargets)
	require.NotContains(t, dMention.FixPath, rule.Name)
	require.NotContains(t, dMention.FixPath, target.ID)

	// no_targets when role has no authorized targets and question does not mention restricted target.
	reqNoTargets := baseReq()
	reqNoTargets.Role = "admin"
	reqNoTargets.Question = "请问通用口径是什么？"
	dNone, err := store.ResolveExternalAccess(t.Context(), reqNoTargets)
	require.NoError(t, err)
	require.Equal(t, AccessBlockerNoTargets, dNone.PrimaryBlocker)

	// target_cooldown.
	until := strconv.FormatInt(time.Now().Add(5*time.Minute).UnixNano(), 10)
	require.NoError(t, s.db.Exec(
		"INSERT INTO octo_relay_claims (tenant_id, kind, request_key, target_id, revision, child, seq) VALUES (?, 'health', ?, ?, ?, ?, 3)",
		1, "health-1", target.ID, target.Revision, until,
	).Error)
	dCool, err := store.ResolveExternalAccess(t.Context(), baseReq())
	require.NoError(t, err)
	require.Equal(t, AccessBlockerTargetCooldown, dCool.PrimaryBlocker)
	require.NotEmpty(t, dCool.FixPath)
	require.NoError(t, s.db.Exec("DELETE FROM octo_relay_claims WHERE kind='health' AND target_id=?", target.ID).Error)

	// preflight_failed when scope is unverified.
	require.NoError(t, s.db.Model(scope).Update("member_questions_enabled", false).Error)
	dPreflight, err := store.ResolveExternalAccess(t.Context(), baseReq())
	require.NoError(t, err)
	require.Equal(t, AccessBlockerPreflightFailed, dPreflight.PrimaryBlocker)
	require.NotEmpty(t, dPreflight.FixPath)
	availUnverified := relayRequest(t, r, "GET", "/availability?agent_id=agent&scope_id="+scope.ID+"&role=member", nil, false, 200)
	require.Contains(t, availUnverified, `"reason":"unverified"`)
	require.NoError(t, s.db.Model(scope).Update("member_questions_enabled", true).Error)

	// Confirm admin target projection includes IDs/names only when requested.
	adminReq := baseReq()
	adminReq.Role = "admin"
	adminReq.IncludeAdminTargets = true
	dAdminBlocked, err := store.ResolveExternalAccess(t.Context(), adminReq)
	require.NoError(t, err)
	require.Len(t, dAdminBlocked.BlockedTargets, 1)
	require.Equal(t, target.ID, dAdminBlocked.BlockedTargets[0].ID)
	require.Equal(t, rule.Name, dAdminBlocked.BlockedTargets[0].Name)

	// Attachment + explicit text enables text-only consult mode cleanly.
	attachTextReq := baseReq()
	attachTextReq.HasAttachment = true
	attachTextReq.HasExplicitText = true
	dAttachText, err := store.ResolveExternalAccess(t.Context(), attachTextReq)
	require.NoError(t, err)
	require.True(t, dAttachText.Enabled)
	require.Equal(t, AccessBlockerNone, dAttachText.PrimaryBlocker)
	require.True(t, dAttachText.TextOnlyMode)
	require.True(t, dAttachText.AttachmentsStripped)

	// Attachment request blocker has a sanitized fix path.
	require.NotEmpty(t, ExternalAccessFixPath(AccessBlockerAttachmentRequest))

	// A group-shaped request cannot acquire the DM audience bypass.
	badDM := baseReq()
	badDM.DM, badDM.AllowDM = true, true
	dBad, err := store.ResolveExternalAccess(t.Context(), badDM)
	require.NoError(t, err)
	require.False(t, dBad.Enabled)

	// ConnectionRevision stability: UpdatedAt / Name touch preserves access, while BotUID/OwnerUID rotation or self-loop revokes.
	require.NoError(t, s.db.Model(&Connection{}).Where("tenant_id = ? AND account_id = ?", 1, target.AccountID).Updates(map[string]any{
		"updated_at":        time.Now().Add(time.Minute),
		"verified_identity": `{"bot_uid":"sender","name":"Refreshed Bot"}`,
	}).Error)
	dAfterTouch, err := store.ResolveExternalAccess(t.Context(), baseReq())
	require.NoError(t, err)
	require.True(t, dAfterTouch.Enabled)

	// Legacy UpdatedAt-based revision remains accepted until next re-enable.
	var conn Connection
	require.NoError(t, s.db.Where("tenant_id = ? AND account_id = ?", 1, target.AccountID).Take(&conn).Error)
	legacyRev := relayDigest("sender", "", conn.UpdatedAt.UTC().Format(time.RFC3339Nano))
	require.NoError(t, s.db.Model(&RelayTarget{}).Where("tenant_id = ? AND id = ?", 1, target.ID).Update("connection_revision", legacyRev).Error)
	dLegacy, err := store.ResolveExternalAccess(t.Context(), baseReq())
	require.NoError(t, err)
	require.True(t, dLegacy.Enabled)

	// OwnerUID rotation revokes immediately.
	require.NoError(t, s.db.Model(&Connection{}).Where("tenant_id = ? AND account_id = ?", 1, target.AccountID).Update("verified_identity", `{"bot_uid":"sender","owner_uid":"new-owner"}`).Error)
	dRotated, err := store.ResolveExternalAccess(t.Context(), baseReq())
	require.NoError(t, err)
	require.False(t, dRotated.Enabled)
	require.Equal(t, AccessBlockerNoTargets, dRotated.PrimaryBlocker)

	// Self-loop (identity.BotUID == target.BotUID) is rejected immediately.
	require.NoError(t, s.db.Model(&Connection{}).Where("tenant_id = ? AND account_id = ?", 1, target.AccountID).Update("verified_identity", `{"bot_uid":"`+target.BotUID+`"}`).Error)
	dSelfLoop, err := store.ResolveExternalAccess(t.Context(), baseReq())
	require.NoError(t, err)
	require.False(t, dSelfLoop.Enabled)
	require.Equal(t, AccessBlockerNoTargets, dSelfLoop.PrimaryBlocker)
}

func TestResolveExternalAccessDMChannelAndExpertPolicy(t *testing.T) {
	t.Setenv("SYSTEM_AES_KEY", strings.Repeat("x", 32))
	s, _, target, scope, _ := relayAdminSetup(t)
	store := NewStore(s.db)
	relaySourceFixture(t, store, scope)
	require.NoError(t, s.db.AutoMigrate(&types.CustomAgent{}))
	require.NoError(t, s.db.Create(&types.CustomAgent{
		TenantID: 1, ID: "agent", Name: "entry",
		Config: types.CustomAgentConfig{AgentMode: types.AgentModeSmartReasoning},
	}).Error)
	rule := sampleRelayRule(scope.ID)
	rule.Name = "PrivateExpert"
	target = publishPlannerRule(t, s, target, rule)
	require.NoError(t, s.db.Create(&relayGrant{TenantID: 1, TargetID: target.ID, Revision: target.Revision, GrantDigest: "synthetic"}).Error)
	req := ExternalAccessRequest{TenantID: 1, ChannelID: "channel", AgentID: "agent", ScopeID: "dm:alice", DM: true, Question: "PrivateExpert 如何配置"}
	check := func(blocker string) {
		t.Helper()
		d, err := store.ResolveExternalAccess(t.Context(), req)
		require.NoError(t, err)
		require.Equal(t, blocker, d.PrimaryBlocker)
		require.Equal(t, blocker == "", d.Enabled)
		if blocker == AccessBlockerDMNotSupported {
			require.Equal(t, "当前渠道未开启私聊外部转询，请在【渠道设置 → 协作】开启「允许私聊外部智能体转询」并保存。", d.FixPath)
		}
		body, err := json.Marshal(d)
		require.NoError(t, err)
		require.NotContains(t, string(body), target.ID)
		require.NotContains(t, string(body), rule.Name)
	}
	setPolicy := func(raw string) {
		require.NoError(t, s.db.Exec("UPDATE im_channels SET credentials=json_set(credentials,'$.collaboration',json(?))", raw).Error)
	}
	check(AccessBlockerDMNotSupported)
	req.AllowDM = true
	check(AccessBlockerDMNotSupported)
	setPolicy(`{"mode":"off","allow_dm_external_relay":true}`)
	check(AccessBlockerDMNotSupported)
	setPolicy(`{"mode":"auto","allow_dm_external_relay":true}`)
	check("")
	req.Role = "member"
	check(AccessBlockerPreflightFailed)
	req.Role = relayRoleDM
	require.NoError(t, s.db.Model(&RelayTarget{}).Where("id=?", target.ID).Update("enabled", false).Error)
	check(AccessBlockerNoTargets)
	require.NoError(t, s.db.Model(&RelayTarget{}).Where("id=?", target.ID).Update("enabled", true).Error)
	policy := ExpertPolicy{TenantID: 1, Kind: "agent", OwnerID: "agent", Mode: "selected", TargetIDs: `["other"]`, Strategy: "inherit", Revision: 1}
	require.NoError(t, s.db.Create(&policy).Error)
	check(AccessBlockerNoTargets)
	require.NoError(t, s.db.Model(&policy).Update("target_ids", `["`+target.ID+`"]`).Error)
	check("")
	require.NoError(t, s.db.Model(&policy).Updates(map[string]any{"mode": "disabled", "target_ids": "[]"}).Error)
	check(AccessBlockerAgentPolicyDisabled)
	require.NoError(t, s.db.Model(&policy).Updates(map[string]any{"mode": "inherit", "strategy": "local_only"}).Error)
	check(AccessBlockerLocalOnly)
	require.NoError(t, s.db.Model(&Connection{}).Where("tenant_id=1 AND account_id=?", scope.AccountID).Update("verified_identity", `{"bot_uid":"different_bot"}`).Error)
	check(AccessBlockerPreflightFailed)
}
