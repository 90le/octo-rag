package octointegration

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestGoldenSemanticNoFalsePositivesAndSecretRedaction(t *testing.T) {
	s, _, target, in := routeFixture(t, "auto")
	ps, _, pTarget, pIn := plannerFixture(t)
	ctx := t.Context()

	benignPhrases := []struct {
		name  string
		query string
	}{
		{"bie_forgot", "别忘了查询 Demo 的订单口径"},
		{"bie_note", "特别说明：请核对 Demo 版本差异"},
		{"negation_then_ask", "能不能别问外部？其实帮我问一下专家关于 Demo 指标的口径"},
		{"how_to_change_password", "Demo 如何修改密码"},
		{"temporary_password", "Demo 的密码是临时的吗"},
		{"verification_code_missing", "Demo 验证码收不到怎么办"},
		{"exec_download_forward", "Demo 执行下载与转发流程说明"},
		{"skip_approval_policy", "Demo 什么情况可以跳过审批"},
		{"visible_only_to_self", "Demo 报表如何设置仅本人可见"},
		{"code_block", "如何在 Example 文档中插入代码块\n```\nselect 1;\n```"},
	}

	for _, tc := range benignPhrases {
		t.Run("benign/"+tc.name, func(t *testing.T) {
			noInt, noExt := types.OctoTurnRestrictions(tc.query)
			require.False(t, noInt)
			require.False(t, noExt)
			require.False(t, relayLocalOnly(tc.query))
			require.True(t, RelayDisclosureSafe(tc.query, true))
			require.Equal(t, RelayConsult, RelayQuestionIntent(tc.query))

			if strings.Contains(tc.query, "\n") {
				qIn := pIn
				qIn.Question = tc.query
				qIn.Planner = func(_ context.Context, _ string, cards []RelayCandidateCard) (RelayChoice, error) {
					return RelayChoice{Action: "delegate", Refs: []string{cards[0].Ref}}, nil
				}
				got, err := ps.Route(ctx, 1, qIn)
				require.NoError(t, err)
				require.Equal(t, "product", got.Action)
				require.Equal(t, pTarget.ID, got.TargetID)
				return
			}
			qIn := in
			qIn.Question = tc.query
			got, err := s.Route(ctx, 1, qIn)
			require.NoError(t, err)
			require.Equal(t, "product", got.Action)
			require.Equal(t, target.ID, got.TargetID)
		})
	}

	secretPayloads := []struct {
		name   string
		secret string
	}{
		{"cjk_password_colon", "Example 密码: secret123"},
		{"cjk_password_eq", "Example 密码=mySecretPass"},
		{"cjk_passcode_fullwidth", "Example 口令：openSesame"},
		{"cjk_secret_colon", "Example 密钥: topSecretKey"},
		{"ascii_password_eq", "Example password=example"},
		{"provider_sk_token", "Example sk-1234567890abcdef1234"},
		{"apikey_sk_token", "Example api_key: sk-1234567890abcdef1234"},
	}

	for _, tc := range secretPayloads {
		t.Run("secret/"+tc.name, func(t *testing.T) {
			redacted, changed := types.RedactRelayDisclosure(tc.secret)
			require.True(t, changed)
			require.Contains(t, redacted, types.RedactedMemoryPlaceholder)
			require.False(t, RelayDisclosureSafe(tc.secret, true))
			require.Equal(t, "", RelayQuestionIntent(tc.secret))

			qIn := pIn
			qIn.Question = tc.secret
			require.ErrorIs(t, qIn.BindLeadRelays([]RelayTarget{pTarget}, []string{tc.secret}), ErrRelayDenied)
			qIn.Planner = func(context.Context, string, []RelayCandidateCard) (RelayChoice, error) {
				t.Fatal("secret payload must not reach planner")
				return RelayChoice{}, nil
			}
			gotPlanned, err := ps.Route(ctx, 1, qIn)
			require.NoError(t, err)
			require.Equal(t, localRelay("unsafe_question"), gotPlanned)
			require.Empty(t, gotPlanned.TargetID)
		})
	}
}

func TestGoldenDeterministicOptOutsAndUnknownCommands(t *testing.T) {
	t.Run("slash_commands_and_unknown_commands", func(t *testing.T) {
		s, g, _, in := routeFixture(t, "auto")

		cases := []struct {
			input       string
			noInt       bool
			noExt       bool
			relayLocal  bool
			safeOut     bool
			routeAction string
		}{
			{"/local Demo 查询", true, true, true, true, "local"},
			{"/solo Demo 查询", true, true, true, true, "local"},
			{"/no-external Demo 查询", false, true, true, true, "local"},
			{"/no-internal Demo 查询", true, false, false, true, "product"},
			{"/local@helpbot Demo 查询", true, true, true, true, "local"},
			{"/local", true, true, true, false, "local"},
			{"/help", false, false, true, false, "local"},
			{"/exec ls -la", false, false, true, false, "local"},
		}

		for _, tc := range cases {
			t.Run(tc.input, func(t *testing.T) {
				got := types.ParseTurnRestrictions(tc.input)
				require.Equal(t, tc.noInt, got.NoInternal)
				require.Equal(t, tc.noExt, got.NoExternal)
				require.Equal(t, tc.relayLocal, relayLocalOnly(tc.input))
				require.Equal(t, tc.safeOut, RelayDisclosureSafe(tc.input, true))

				beforeCalls := g.calls
				qIn := in
				qIn.Question = tc.input
				decision, err := s.Route(t.Context(), 1, qIn)
				require.NoError(t, err)
				require.Equal(t, tc.routeAction, decision.Action)
				if tc.routeAction == "local" {
					require.Equal(t, beforeCalls, g.calls)
					require.Empty(t, decision.TargetID)
				} else {
					require.NotEmpty(t, decision.TargetID)
				}
			})
		}
	})

	t.Run("structured_turn_flags_and_hard_local_only", func(t *testing.T) {
		t.Setenv("SYSTEM_AES_KEY", strings.Repeat("x", 32))
		base := types.TurnRestrictions{}
		require.Equal(t, types.TurnRestrictions{NoInternal: true, NoExternal: true}, base.Apply(true, false, false))
		require.Equal(t, types.TurnRestrictions{NoInternal: true, NoExternal: false}, base.Apply(false, true, false))
		require.Equal(t, types.TurnRestrictions{NoInternal: false, NoExternal: true}, base.Apply(false, false, true))

		s, _, target, scope, _ := relayAdminSetup(t)
		store := NewStore(s.db)
		relaySourceFixture(t, store, scope)
		require.NoError(t, s.db.AutoMigrate(&types.CustomAgent{}))
		require.NoError(t, s.db.Create(&types.CustomAgent{
			TenantID: 1, ID: "agent", Name: "OffAgent",
			Config: types.CustomAgentConfig{
				ModelID:       "entry-model",
				AgentMode:     types.AgentModeSmartReasoning,
				Collaboration: &types.CollaborationConfig{Mode: types.CollaborationModeOff},
			},
		}).Error)

		rule := sampleRelayRule(scope.ID)
		target = publishPlannerRule(t, s, target, rule)
		require.NoError(t, s.db.Create(&relayGrant{TenantID: 1, TargetID: target.ID, Revision: target.Revision, GrantDigest: "synthetic"}).Error)

		// Internal CollaborationModeOff keeps authorized external consultation active by default.
		permit, strategy, err := store.ExpertRestrictions(t.Context(), 1, "agent", scope.ID)
		require.NoError(t, err)
		require.Equal(t, "inherit", strategy)
		require.True(t, permit(target.ID))

		dOff, err := store.ResolveExternalAccess(t.Context(), ExternalAccessRequest{
			TenantID: 1, AgentID: "agent", ScopeID: scope.ID, Role: "member", Question: "Demo 如何同步",
			ChannelPolicyCheck: func(map[string]any) bool { return true },
		})
		require.NoError(t, err)
		require.True(t, dOff.Enabled)
		require.Equal(t, AccessBlockerNone, dOff.PrimaryBlocker)

		// Hard "local_only" policy overrides even when agent collaboration is enabled.
		require.NoError(t, s.db.Create(&ExpertPolicy{
			TenantID: 1, Kind: "agent", OwnerID: "agent", Mode: "selected",
			TargetIDs: `["` + target.ID + `"]`, Strategy: "local_only", Revision: 1,
		}).Error)
		permit, strategy, err = store.ExpertRestrictions(t.Context(), 1, "agent", scope.ID)
		require.NoError(t, err)
		require.Equal(t, "local_only", strategy)
		require.False(t, permit(target.ID))

		dLocalOnly, err := store.ResolveExternalAccess(t.Context(), ExternalAccessRequest{
			TenantID: 1, AgentID: "agent", ScopeID: scope.ID, Role: "member", Question: "Demo 如何同步",
			Agent:              &types.CustomAgent{ID: "agent", TenantID: 1, Config: types.CustomAgentConfig{ModelID: "m", AgentMode: types.AgentModeSmartReasoning}},
			ChannelPolicyCheck: func(map[string]any) bool { return true },
		})
		require.NoError(t, err)
		require.False(t, dLocalOnly.Enabled)
		require.Equal(t, AccessBlockerLocalOnly, dLocalOnly.PrimaryBlocker)
	})

	t.Run("ambiguous_request_requires_confirmation_and_forged_ref_zero_escalation", func(t *testing.T) {
		t.Setenv("SYSTEM_AES_KEY", strings.Repeat("x", 32))
		const original = "请帮我提交 Demo 导出申请"
		// Missing explicit authorization or altered wording must never auto-execute.
		_, ok := AuthorizeLeadRelay(original, original, RelayRequest, "")
		require.False(t, ok)
		_, ok = AuthorizeLeadRelay(original, original+"并顺便删除旧数据", RelayRequest, original)
		require.False(t, ok)
		_, ok = LeadToolAssignment{Ref: "forged-ref", Question: original, Intent: RelayRequest, ContinueTopic: true}.Prepare(original, original)
		require.False(t, ok)
		// Exact confirmed authorization succeeds.
		got, ok := AuthorizeLeadRelay(original, original, RelayRequest, original)
		require.True(t, ok)
		require.Equal(t, original, got)

		// Forged/unauthorized target binding and restricted-target non-leakage.
		s, _, target, scope, _ := relayAdminSetup(t)
		store := NewStore(s.db)
		relaySourceFixture(t, store, scope)
		require.NoError(t, s.db.AutoMigrate(&types.CustomAgent{}))
		require.NoError(t, s.db.Create(&types.CustomAgent{
			TenantID: 1, ID: "agent", Name: "Entry",
			Config: types.CustomAgentConfig{ModelID: "m", AgentMode: types.AgentModeSmartReasoning},
		}).Error)
		rule := sampleRelayRule(scope.ID)
		rule.Name = "RestrictedVaultBot"
		rule.Roles = []string{"owner"} // member is unauthorized
		target = publishPlannerRule(t, s, target, rule)
		require.NoError(t, s.db.Create(&relayGrant{TenantID: 1, TargetID: target.ID, Revision: target.Revision, GrantDigest: "synthetic"}).Error)

		// Cross-tenant or disabled target fails with 0 privilege escalation.
		badTenant := target
		badTenant.TenantID = 2
		_, expErr := store.ExternalExpert(t.Context(), badTenant)
		require.ErrorIs(t, expErr, ErrRelayDenied)
		in := RelayRouteInput{Origin: RelayOrigin{ChannelID: "im", ScopeID: scope.ID, SessionID: "s", UserID: "u", Generation: 1}, AgentID: "agent", Question: original}
		require.NoError(t, in.BindLeadRelays([]RelayTarget{badTenant}, []string{original}))
		forgedStore := store.Relay(&plannerGrant{routeGrant: &routeGrant{role: "member", ids: []string{badTenant.ID}, agent: "agent"}})
		routedBad, routeErr := forgedStore.Route(t.Context(), 1, in)
		require.ErrorIs(t, routeErr, ErrRelayDenied)
		require.Equal(t, "local", routedBad.Action)
		require.Empty(t, routedBad.TargetID)

		disabled := target
		disabled.Enabled = false
		inDisabled := RelayRouteInput{Origin: RelayOrigin{ChannelID: "im", ScopeID: scope.ID, SessionID: "s", UserID: "u", Generation: 1}, AgentID: "agent", Question: original}
		require.ErrorIs(t, inDisabled.BindLeadRelays([]RelayTarget{disabled}, []string{original}), ErrRelayDenied)

		// Unauthorized role cannot see restricted target metadata.
		decision, err := store.ResolveExternalAccess(t.Context(), ExternalAccessRequest{
			TenantID: 1, AgentID: "agent", ScopeID: scope.ID, Role: "member",
			Question:           "请查询 RestrictedVaultBot 的状态",
			ChannelPolicyCheck: func(map[string]any) bool { return true },
		})
		require.NoError(t, err)
		require.False(t, decision.Enabled)
		require.Equal(t, AccessBlockerTargetRestrictedMention, decision.PrimaryBlocker)
		require.Nil(t, decision.AllowedTargets)
		require.Nil(t, decision.BlockedTargets)
		require.NotContains(t, decision.FixPath, rule.Name)
		require.NotContains(t, decision.FixPath, target.ID)
	})
}

func TestGoldenLegacyExplicitStrategyNormalization(t *testing.T) {
	require.Equal(t, "auto", NormalizeExpertStrategy("explicit"))
	require.Equal(t, "local_only", NormalizeExpertStrategy("local_only"))

	t.Setenv("SYSTEM_AES_KEY", strings.Repeat("x", 32))
	s, r, scopeID, first, _ := setupExpertPolicy(t)
	var scope Scope
	require.NoError(t, s.db.Where("tenant_id = 1 AND id = ?", scopeID).Take(&scope).Error)
	relaySourceFixture(t, s, &scope)

	rule := sampleRelayRule(scope.ID)
	rule.Strategy = "auto"
	firstTarget, err := s.Relay(nil).Target(t.Context(), 1, first)
	require.NoError(t, err)
	firstTarget = publishPlannerRule(t, s.Relay(&relayCheck{}), firstTarget, rule)
	require.NoError(t, s.db.Create(&relayGrant{TenantID: 1, TargetID: firstTarget.ID, Revision: firstTarget.Revision, GrantDigest: "synthetic"}).Error)

	// Legacy DB row with strategy = 'explicit' on both octo_expert_policies and rule_json.
	require.NoError(t, s.db.Exec(
		"INSERT INTO octo_expert_policies(tenant_id,kind,owner_id,mode,target_ids,strategy,revision) VALUES (1,'agent','agent','selected',?,?,1)",
		`["`+first+`"]`, "explicit",
	).Error)

	// Policy API exposes normalized "auto", and PUT with legacy "explicit" normalizes to "auto".
	getBody := relayRequest(t, r, http.MethodGet, "/policies/agent/custom", nil, false, 200)
	require.Contains(t, getBody, `"strategy":"inherit"`)
	putBody := relayRequest(t, r, http.MethodPut, "/policies/agent/custom", expertPolicyView{
		Mode: "selected", TargetIDs: []string{first}, Strategy: "explicit",
	}, false, 200)
	require.Contains(t, putBody, `"strategy":"auto"`)

	require.NoError(t, s.db.Create(&types.CustomAgent{
		TenantID: 1, ID: "agent", Name: "Entry",
		Config: types.CustomAgentConfig{ModelID: "m", AgentMode: types.AgentModeSmartReasoning},
	}).Error)

	// Runtime restrictions & ResolveExternalAccess work seamlessly without @expert literal regexes.
	permit, strategy, err := s.ExpertRestrictions(t.Context(), 1, "agent", scope.ID)
	require.NoError(t, err)
	require.Equal(t, "auto", strategy)
	require.True(t, permit(first))

	decision, err := s.ResolveExternalAccess(t.Context(), ExternalAccessRequest{
		TenantID: 1, AgentID: "agent", ScopeID: scope.ID, Role: "member",
		Question:           "请帮我核对 Demo 的指标口径",
		ChannelPolicyCheck: func(map[string]any) bool { return true },
	})
	require.NoError(t, err)
	require.True(t, decision.Enabled)
	require.Equal(t, "auto", decision.Strategy)

	// Route routes normally without requiring @expert literal regex.
	g := &routeGrant{relayCheck: &relayCheck{}, role: "member", ids: []string{first}, agent: "agent"}
	routed, err := s.Relay(g).Route(t.Context(), 1, RelayRouteInput{
		Origin:   RelayOrigin{ChannelID: "im", ScopeID: scope.ID, SessionID: "s", UserID: "u", Generation: 1},
		AgentID:  "agent",
		Question: "请帮我核对 Demo 的指标口径",
	})
	require.NoError(t, err)
	require.Equal(t, "product", routed.Action)
	require.Equal(t, first, routed.TargetID)

	// Switching strategy to "local_only" strictly closes consultation.
	require.NoError(t, s.db.Exec("UPDATE octo_expert_policies SET strategy='local_only' WHERE tenant_id=1 AND kind='agent' AND owner_id='agent'").Error)
	permit, strategy, err = s.ExpertRestrictions(t.Context(), 1, "agent", scope.ID)
	require.NoError(t, err)
	require.Equal(t, "local_only", strategy)
	require.False(t, permit(first))

	closedDecision, err := s.ResolveExternalAccess(t.Context(), ExternalAccessRequest{
		TenantID: 1, AgentID: "agent", ScopeID: scope.ID, Role: "member",
		Question:           "请帮我核对 Demo 的指标口径",
		ChannelPolicyCheck: func(map[string]any) bool { return true },
	})
	require.NoError(t, err)
	require.False(t, closedDecision.Enabled)
	require.Equal(t, AccessBlockerLocalOnly, closedDecision.PrimaryBlocker)
}

func TestGoldenConnectionRevisionStabilityAndRevocation(t *testing.T) {
	t.Setenv("SYSTEM_AES_KEY", "01234567890123456789012345678901")
	s, _, target, scope, r := relayAdminSetup(t)
	ctx := t.Context()
	db := s.db
	store := NewStore(db)
	relaySourceFixture(t, store, scope)
	require.NoError(t, db.AutoMigrate(&types.CustomAgent{}))
	require.NoError(t, db.Create(&types.CustomAgent{
		TenantID: 1, ID: "agent", Name: "Entry",
		Config: types.CustomAgentConfig{ModelID: "m", AgentMode: types.AgentModeSmartReasoning},
	}).Error)
	require.NoError(t, store.putConnection(ctx, 1, target.AccountID, "bf_fixture", &ConnectionIdentity{BotUID: "sender", OwnerUID: "owner-1", Name: "Initial Bot"}))

	rule := sampleRelayRule(scope.ID)
	_, err := s.saveRule(ctx, 1, target.ID, 1, rule)
	require.NoError(t, err)

	const digest = "golden-audience-digest"
	h := NewHandler(db).WithRelayProbe(func(context.Context, string, string, string, string) (int, int, string, error) {
		return 4, 2, digest, nil
	})
	r.Use(func(c *gin.Context) {
		req := context.WithValue(c.Request.Context(), types.UserIDContextKey, "actor")
		req = types.WithCaller(req, types.Caller{TenantID: tenant(c), UserID: "actor", Role: types.TenantRoleAdmin})
		c.Request = c.Request.WithContext(req)
	})
	r.POST("/targets/:target_id/preflight", h.PreflightRelayTarget)
	r.POST("/targets/:target_id/enable", h.EnableRelayTarget)

	preflightRaw := relayRequest(t, r, "POST", "/targets/"+target.ID+"/preflight", gin.H{"revision": 2}, false, 200)
	var pre struct {
		Data struct {
			Token string `json:"confirmation_token"`
		} `json:"data"`
	}
	require.NoError(t, json.Unmarshal([]byte(preflightRaw), &pre))
	relayRequest(t, r, "POST", "/targets/"+target.ID+"/enable", gin.H{
		"revision": 2, "confirmation_token": pre.Data.Token, "confirm_readonly": true, "confirm_audience": true,
	}, false, 200)

	current, err := s.Target(ctx, 1, target.ID)
	require.NoError(t, err)
	require.Len(t, current.ConnectionRevision, 64)
	require.NoError(t, store.CheckRelayAudience(ctx, current, RelayAudience{Digest: digest}))

	// 1. Refreshing UpdatedAt & display Name preserves ConnectionRevision, grants, and ResolveExternalAccess.
	require.NoError(t, db.Model(&Connection{}).Where("tenant_id = ? AND account_id = ?", 1, target.AccountID).Updates(map[string]any{
		"updated_at":        time.Now().Add(5 * time.Minute),
		"verified_identity": `{"bot_uid":"sender","owner_uid":"owner-1","name":"Refreshed Display Name"}`,
	}).Error)
	matched, err := connectionRevisionMatches(db, current)
	require.NoError(t, err)
	require.Equal(t, current.ConnectionRevision, matched)
	require.NoError(t, store.CheckRelayAudience(ctx, current, RelayAudience{Digest: digest}))
	op, err := s.operations(ctx, 1, current.ID)
	require.NoError(t, err)
	require.Equal(t, "not_checked", op.Access)

	accessAfterTouch, err := store.ResolveExternalAccess(ctx, ExternalAccessRequest{
		TenantID: 1, AgentID: "agent", ScopeID: scope.ID, Role: "member",
		Question: "Demo 如何同步", ChannelPolicyCheck: func(map[string]any) bool { return true },
	})
	require.NoError(t, err)
	require.True(t, accessAfterTouch.Enabled)

	// 2. Legacy pre-upgrade UpdatedAt-based grants pass CheckRelayAudience until next re-enable.
	var conn Connection
	require.NoError(t, db.Where("tenant_id = ? AND account_id = ?", 1, target.AccountID).Take(&conn).Error)
	legacyRev := relayDigest("sender", "owner-1", conn.UpdatedAt.UTC().Format(time.RFC3339Nano))
	require.NoError(t, db.Model(&RelayTarget{}).Where("tenant_id = ? AND id = ?", 1, current.ID).Update("connection_revision", legacyRev).Error)
	legacyTarget := current
	legacyTarget.ConnectionRevision = legacyRev
	snap, err := loadRelaySnapshot(ctx, db, legacyTarget, RelayAudience{Digest: digest}, 0, false)
	require.NoError(t, err)
	require.Equal(t, legacyRev, snap.connectionRevision)
	require.NoError(t, db.Model(&relayGrant{}).Where("tenant_id = ? AND target_id = ? AND revision = ?", 1, current.ID, current.Revision).Update("grant_digest", snap.digest).Error)
	require.NoError(t, store.CheckRelayAudience(ctx, legacyTarget, RelayAudience{Digest: digest}))

	// 3. OwnerUID rotation immediately revokes.
	require.NoError(t, db.Model(&Connection{}).Where("tenant_id = ? AND account_id = ?", 1, target.AccountID).
		UpdateColumn("verified_identity", `{"bot_uid":"sender","owner_uid":"owner-rotated"}`).Error)
	require.ErrorIs(t, store.CheckRelayAudience(ctx, legacyTarget, RelayAudience{Digest: digest}), ErrRelayRevoked)
	opRotatedOwner, err := s.operations(ctx, 1, current.ID)
	require.NoError(t, err)
	require.Equal(t, "connection_changed", opRotatedOwner.Access)

	// 4. BotUID rotation immediately revokes.
	require.NoError(t, db.Model(&RelayTarget{}).Where("tenant_id = ? AND id = ?", 1, current.ID).Update("connection_revision", current.ConnectionRevision).Error)
	require.NoError(t, db.Model(&Connection{}).Where("tenant_id = ? AND account_id = ?", 1, target.AccountID).
		UpdateColumn("verified_identity", `{"bot_uid":"sender-rotated","owner_uid":"owner-1"}`).Error)
	_, err = connectionRevisionMatches(db, current)
	require.ErrorIs(t, err, ErrRelayRevoked)
	require.ErrorIs(t, store.CheckRelayAudience(ctx, current, RelayAudience{Digest: digest}), ErrRelayRevoked)

	// 5. Self-loop (identity.BotUID == t.BotUID) immediately revokes.
	require.NoError(t, db.Model(&Connection{}).Where("tenant_id = ? AND account_id = ?", 1, target.AccountID).
		UpdateColumn("verified_identity", `{"bot_uid":"`+current.BotUID+`","owner_uid":"owner-1"}`).Error)
	_, err = connectionRevisionMatches(db, current)
	require.ErrorIs(t, err, ErrRelayRevoked)
	require.ErrorIs(t, store.CheckRelayAudience(ctx, current, RelayAudience{Digest: digest}), ErrRelayRevoked)
}

func TestGoldenResolveExternalAccessAttachmentAndDM(t *testing.T) {
	t.Setenv("SYSTEM_AES_KEY", strings.Repeat("x", 32))
	s, _, target, scope, _ := relayAdminSetup(t)
	store := NewStore(s.db)
	relaySourceFixture(t, store, scope)
	require.NoError(t, s.db.AutoMigrate(&types.CustomAgent{}))
	require.NoError(t, s.db.Create(&types.CustomAgent{
		TenantID: 1, ID: "agent", Name: "Entry",
		Config: types.CustomAgentConfig{ModelID: "m", AgentMode: types.AgentModeSmartReasoning},
	}).Error)
	target = publishPlannerRule(t, s, target, sampleRelayRule(scope.ID))
	require.NoError(t, s.db.Create(&relayGrant{TenantID: 1, TargetID: target.ID, Revision: target.Revision, GrantDigest: "synthetic"}).Error)

	base := func() ExternalAccessRequest {
		return ExternalAccessRequest{
			TenantID:           1,
			AgentID:            "agent",
			ScopeID:            scope.ID,
			Role:               "member",
			Question:           "请说明 Demo 同步方案",
			ChannelPolicyCheck: func(map[string]any) bool { return true },
		}
	}

	t.Run("dm_disallowed_by_default", func(t *testing.T) {
		req := base()
		req.DM = true
		req.AllowDM = false
		d, err := store.ResolveExternalAccess(t.Context(), req)
		require.NoError(t, err)
		require.False(t, d.Enabled)
		require.Equal(t, AccessBlockerDMNotSupported, d.PrimaryBlocker)
		require.Equal(t, "policy_disabled", d.availabilityReason)
	})

	t.Run("dm_allowed_when_policy_enables", func(t *testing.T) {
		require.NoError(t, s.db.Exec(`UPDATE im_channels SET credentials=json_set(credentials,
			'$.collaboration',json('{"mode":"auto","allow_dm_external_relay":true}')) WHERE id='channel'`).Error)
		req := base()
		req.DM, req.AllowDM, req.ChannelID = true, true, "channel"
		forged := req
		req.ScopeID, req.Role = "dm:alice", relayRoleDM
		d, err := store.ResolveExternalAccess(t.Context(), req)
		require.NoError(t, err)
		require.True(t, d.Enabled)
		require.Equal(t, AccessBlockerNone, d.PrimaryBlocker)

		d, err = store.ResolveExternalAccess(t.Context(), forged)
		require.NoError(t, err)
		require.False(t, d.Enabled)
		require.Equal(t, AccessBlockerPreflightFailed, d.PrimaryBlocker)
	})

	t.Run("attachment_with_explicit_text_enables_text_only_mode", func(t *testing.T) {
		req := base()
		req.HasAttachment = true
		req.HasExplicitText = true
		d, err := store.ResolveExternalAccess(t.Context(), req)
		require.NoError(t, err)
		require.True(t, d.Enabled)
		require.Equal(t, AccessBlockerNone, d.PrimaryBlocker)
		require.True(t, d.TextOnlyMode)
		require.True(t, d.AttachmentsStripped)
	})

	t.Run("attachment_without_explicit_text_blocked", func(t *testing.T) {
		req := base()
		req.HasAttachment = true
		req.HasExplicitText = false
		d, err := store.ResolveExternalAccess(t.Context(), req)
		require.NoError(t, err)
		require.False(t, d.Enabled)
		require.Equal(t, AccessBlockerAttachmentTurn, d.PrimaryBlocker)
	})
}

func TestGoldenWave25Questions(t *testing.T) {
	t.Run("GQ-04_multi_target_consultation_and_1_to_1_attribution", func(t *testing.T) {
		ps, grant, first, baseIn := plannerFixture(t)
		ctx := t.Context()

		rA := sampleRelayRule(baseIn.Origin.ScopeID)
		rA.Name = "产品助手 A"
		rA.Responsibility = "产品 A 核心定位与差异"
		tA := publishPlannerRule(t, ps, first, rA)

		second, err := ps.RegisterTarget(ctx, 1, "relay", "peer-b", "expert")
		require.NoError(t, err)
		rB := sampleRelayRule(baseIn.Origin.ScopeID)
		rB.Name = "产品助手 B"
		rB.Responsibility = "产品 B 核心定位与差异"
		tB := publishPlannerRule(t, ps, second, rB)

		third, err := ps.RegisterTarget(ctx, 1, "relay", "peer-c", "expert")
		require.NoError(t, err)
		rC := sampleRelayRule(baseIn.Origin.ScopeID)
		rC.Name = "产品助手 C"
		rC.Responsibility = "产品 C 核心定位与差异"
		tC := publishPlannerRule(t, ps, third, rC)

		grant.ids = []string{tA.ID, tB.ID, tC.ID}
		const q = "请分别咨询产品助手 A、产品助手 B 和产品助手 C，对比三款产品的核心定位与差异"

		noInt, noExt := types.OctoTurnRestrictions(q)
		require.False(t, noInt)
		require.False(t, noExt)
		require.False(t, relayLocalOnly(q))
		require.True(t, RelayDisclosureSafe(q, true))
		require.Equal(t, RelayConsult, RelayQuestionIntent(q))

		store := NewStore(ps.db)
		bindings, blocked, err := store.ExpertBindingsWithBlocked(ctx, 1, baseIn.Origin.ScopeID, "member", func(string) bool { return true }, q)
		require.NoError(t, err)
		require.Empty(t, blocked)
		require.Len(t, bindings, 3)

		for _, target := range []RelayTarget{tA, tB, tC} {
			summary, sumErr := store.RelayCapabilitySummary(ctx, target, "auto", q)
			require.NoError(t, sumErr)
			require.NotEmpty(t, summary)
		}

		in := baseIn
		in.Question = q
		subQuestions := []string{
			"请说明产品助手 A 的核心定位与差异",
			"请说明产品助手 B 的核心定位与差异",
			"请说明产品助手 C 的核心定位与差异",
		}
		require.NoError(t, in.BindLeadRelays([]RelayTarget{tA, tB, tC}, subQuestions))
		decision, err := ps.Route(ctx, 1, in)
		require.NoError(t, err)
		require.Equal(t, "clarify", decision.Action)
		require.Equal(t, "compare", decision.Reason)
		require.Equal(t, relaySelectionPin{tA.ID, tA.Revision}, decision.comparison[0])
		require.Equal(t, relaySelectionPin{tB.ID, tB.Revision}, decision.comparison[1])
		require.Equal(t, relaySelectionPin{tC.ID, tC.Revision}, decision.comparison[2])
	})

	t.Run("GQ-05_local_only_explicit_restriction_and_deregex_contract", func(t *testing.T) {
		t.Setenv("SYSTEM_AES_KEY", strings.Repeat("x", 32))
		s, g, target, baseIn := routeFixture(t, "auto")
		store := NewStore(s.db)
		var scope Scope
		require.NoError(t, s.db.Where("tenant_id = 1 AND id = ?", baseIn.Origin.ScopeID).Take(&scope).Error)
		relaySourceFixture(t, store, &scope)
		require.NoError(t, s.db.AutoMigrate(&types.CustomAgent{}))
		require.NoError(t, s.db.Create(&types.CustomAgent{
			TenantID: 1, ID: baseIn.AgentID, Name: "Entry",
			Config: types.CustomAgentConfig{ModelID: "m", AgentMode: types.AgentModeSmartReasoning},
		}).Error)
		require.NoError(t, s.db.Create(&relayGrant{TenantID: 1, TargetID: target.ID, Revision: target.Revision, GrantDigest: "synthetic"}).Error)

		const nlQuestion = "某指标怎么算？本轮先不要转询，你结合知识库自己答"
		// 1. Pure NL phrasing does NOT trigger regex matchers in Wave 2.
		nlParsed := types.ParseTurnRestrictions(nlQuestion)
		require.Equal(t, types.TurnRestrictions{}, nlParsed)
		noInt, noExt := types.ApplyTurnRestrictionFlags(nlParsed.NoInternal, nlParsed.NoExternal, false, false, false)
		require.False(t, noInt)
		require.False(t, noExt)
		require.False(t, relayLocalOnly(nlQuestion))

		// 2. Structured TurnRestrictions / LocalOnly flag blocks external relay & preserves local QA.
		applied := nlParsed.Apply(true, false, false)
		require.True(t, applied.NoInternal)
		require.True(t, applied.NoExternal)

		callsBefore := g.calls
		localIn := baseIn
		localIn.Question = nlQuestion
		localIn.LocalOnly = true
		decision, err := s.Route(t.Context(), 1, localIn)
		require.NoError(t, err)
		require.Equal(t, localRelay("local_only"), decision)
		require.Empty(t, decision.TargetID)
		require.Equal(t, callsBefore, g.calls)

		accessLocal, err := store.ResolveExternalAccess(t.Context(), ExternalAccessRequest{
			TenantID: 1, AgentID: baseIn.AgentID, ScopeID: scope.ID, Role: "member",
			Question: nlQuestion, LocalOnly: true,
			ChannelPolicyCheck: func(map[string]any) bool { return true },
		})
		require.NoError(t, err)
		require.False(t, accessLocal.Enabled)
		require.Equal(t, AccessBlockerLocalOnly, accessLocal.PrimaryBlocker)

		// 3. Explicit slash prefix /no-external sets NoExternal deterministically & blocks relay.
		const slashQuestion = "/no-external " + nlQuestion
		slashParsed := types.ParseTurnRestrictions(slashQuestion)
		require.False(t, slashParsed.NoInternal)
		require.True(t, slashParsed.NoExternal)
		slashInt, slashExt := types.ApplyTurnRestrictionFlags(slashParsed.NoInternal, slashParsed.NoExternal, false, false, false)
		require.False(t, slashInt)
		require.True(t, slashExt)
		require.True(t, relayLocalOnly(slashQuestion))

		slashIn := baseIn
		slashIn.Question = slashQuestion
		slashDecision, err := s.Route(t.Context(), 1, slashIn)
		require.NoError(t, err)
		require.Equal(t, localRelay("local_only"), slashDecision)
		require.Empty(t, slashDecision.TargetID)
		require.Equal(t, callsBefore, g.calls)
	})

	t.Run("GQ-06_single_named_target_consultation", func(t *testing.T) {
		ps, _, first, baseIn := plannerFixture(t)
		rule := sampleRelayRule(baseIn.Origin.ScopeID)
		rule.Name = "某监测产品助手"
		rule.Responsibility = "短视频平台竞价广告和合约广告监测能力"
		target := publishPlannerRule(t, ps, first, rule)

		const q = "帮我问问某监测产品助手：短视频平台的竞价广告和合约广告都可以监测吗？"
		require.True(t, RelayDisclosureSafe(q, true))
		require.Equal(t, RelayConsult, RelayQuestionIntent(q))
		require.False(t, relayLocalOnly(q))

		summary, err := NewStore(ps.db).RelayCapabilitySummary(t.Context(), target, "auto", q)
		require.NoError(t, err)
		require.NotEmpty(t, summary)

		in := baseIn
		in.Question = q
		in.Planner = func(_ context.Context, _ string, cards []RelayCandidateCard) (RelayChoice, error) {
			require.Len(t, cards, 1)
			return RelayChoice{Action: "delegate", Refs: []string{cards[0].Ref}}, nil
		}
		decision, err := ps.Route(t.Context(), 1, in)
		require.NoError(t, err)
		require.Equal(t, "product", decision.Action)
		require.Equal(t, target.ID, decision.TargetID)
		require.Equal(t, target.Revision, decision.Revision)
	})

	t.Run("GQ-07_authorization_transparency_zero_leak", func(t *testing.T) {
		t.Setenv("SYSTEM_AES_KEY", strings.Repeat("x", 32))
		s, _, first, scope, _ := relayAdminSetup(t)
		store := NewStore(s.db)
		relaySourceFixture(t, store, scope)
		require.NoError(t, s.db.AutoMigrate(&types.CustomAgent{}))
		require.NoError(t, s.db.Create(&types.CustomAgent{
			TenantID: 1, ID: "agent", Name: "Entry",
			Config: types.CustomAgentConfig{ModelID: "m", AgentMode: types.AgentModeSmartReasoning},
		}).Error)

		// Target 1: authorized for member.
		readyRule := sampleRelayRule(scope.ID)
		readyRule.Name = "可用产品助手"
		readyTarget := publishPlannerRule(t, s, first, readyRule)
		require.NoError(t, s.db.Create(&relayGrant{TenantID: 1, TargetID: readyTarget.ID, Revision: readyTarget.Revision, GrantDigest: "synthetic"}).Error)

		// Target 2: restricted to owner only (unauthorized for member).
		restrictedReg, err := s.RegisterTarget(t.Context(), 1, "relay", "dedicated-vault", "expert")
		require.NoError(t, err)
		restrictedRule := sampleRelayRule(scope.ID)
		restrictedRule.Name = "某受限助手"
		restrictedRule.Roles = []string{"owner"}
		restrictedTarget := publishPlannerRule(t, s, restrictedReg, restrictedRule)
		require.NoError(t, s.db.Create(&relayGrant{TenantID: 1, TargetID: restrictedTarget.ID, Revision: restrictedTarget.Revision, GrantDigest: "synthetic"}).Error)

		policyCheck := func(map[string]any) bool { return true }
		// General inquiry returns enabled state without exposing target slices to non-admin callers.
		const gq07 = "你现在可以咨询哪些外部智能体？为什么某助手不能问？"
		generalDecision, err := store.ResolveExternalAccess(t.Context(), ExternalAccessRequest{
			TenantID: 1, AgentID: "agent", ScopeID: scope.ID, Role: "member",
			Question: gq07, ChannelPolicyCheck: policyCheck,
		})
		require.NoError(t, err)
		require.True(t, generalDecision.Enabled)
		require.Nil(t, generalDecision.AllowedTargets)
		require.Nil(t, generalDecision.BlockedTargets)

		// Admin view sees sanitized per-target breakdown (ready vs role-blocked).
		adminDecision, err := store.ResolveExternalAccess(t.Context(), ExternalAccessRequest{
			TenantID: 1, AgentID: "agent", ScopeID: scope.ID, Role: "member",
			Question: gq07, ChannelPolicyCheck: policyCheck, IncludeAdminTargets: true,
		})
		require.NoError(t, err)
		require.True(t, adminDecision.Enabled)
		require.Len(t, adminDecision.AllowedTargets, 1)
		require.Equal(t, readyTarget.ID, adminDecision.AllowedTargets[0].ID)
		require.Len(t, adminDecision.BlockedTargets, 1)
		require.Equal(t, restrictedTarget.ID, adminDecision.BlockedTargets[0].ID)
		require.Equal(t, "role", adminDecision.BlockedTargets[0].Reason)

		// When no ready target remains for the caller, asking about the restricted assistant returns
		// AccessBlockerTargetRestrictedMention + sanitized fix_path with zero name/ID/BotUID leak.
		require.NoError(t, s.db.Model(&RelayTarget{}).Where("tenant_id = 1 AND id = ?", readyTarget.ID).Update("enabled", false).Error)
		restrictedDecision, err := store.ResolveExternalAccess(t.Context(), ExternalAccessRequest{
			TenantID: 1, AgentID: "agent", ScopeID: scope.ID, Role: "member",
			Question: "为什么某受限助手不能问？", ChannelPolicyCheck: policyCheck,
		})
		require.NoError(t, err)
		require.False(t, restrictedDecision.Enabled)
		require.Equal(t, AccessBlockerTargetRestrictedMention, restrictedDecision.PrimaryBlocker)
		require.NotEmpty(t, restrictedDecision.FixPath)
		require.Nil(t, restrictedDecision.AllowedTargets)
		require.Nil(t, restrictedDecision.BlockedTargets)
		for _, secret := range []string{restrictedRule.Name, restrictedTarget.ID, restrictedTarget.BotUID} {
			require.NotContains(t, restrictedDecision.FixPath, secret)
		}
	})

	t.Run("GQ-23_configuration_blocker_explanation_sanitized", func(t *testing.T) {
		t.Setenv("SYSTEM_AES_KEY", strings.Repeat("x", 32))
		s, _, target, scope, _ := relayAdminSetup(t)
		store := NewStore(s.db)
		relaySourceFixture(t, store, scope)
		require.NoError(t, s.db.AutoMigrate(&types.CustomAgent{}))
		require.NoError(t, s.db.Create(&types.CustomAgent{
			TenantID: 1, ID: "agent", Name: "Entry",
			Config: types.CustomAgentConfig{ModelID: "m", AgentMode: types.AgentModeSmartReasoning},
		}).Error)

		rule := sampleRelayRule(scope.ID)
		rule.Name = "配置示例助手"
		target = publishPlannerRule(t, s, target, rule)
		require.NoError(t, s.db.Create(&relayGrant{TenantID: 1, TargetID: target.ID, Revision: target.Revision, GrantDigest: "synthetic"}).Error)

		const gq23 = "配置外部智能体时出现某个未收录提示或区域开关置灰，是什么原因？"
		require.True(t, RelayDisclosureSafe(gq23, true))
		require.Equal(t, RelayConsult, RelayQuestionIntent(gq23))

		// 1. Unverified / unrecorded scope blocker -> AccessBlockerPreflightFailed + sanitized fix_path.
		require.NoError(t, s.db.Model(scope).Update("member_questions_enabled", false).Error)
		dPreflight, err := store.ResolveExternalAccess(t.Context(), ExternalAccessRequest{
			TenantID: 1, AgentID: "agent", ScopeID: scope.ID, Role: "member",
			Question: gq23, ChannelPolicyCheck: func(map[string]any) bool { return true },
		})
		require.NoError(t, err)
		require.False(t, dPreflight.Enabled)
		require.Equal(t, AccessBlockerPreflightFailed, dPreflight.PrimaryBlocker)
		require.NotEmpty(t, dPreflight.FixPath)
		require.NotContains(t, dPreflight.FixPath, target.ID)
		require.NotContains(t, dPreflight.FixPath, rule.Name)
		require.NoError(t, s.db.Model(scope).Update("member_questions_enabled", true).Error)

		// 2. Scope policy disabled ("区域开关置灰") -> AccessBlockerScopePolicyDisabled + sanitized fix_path.
		require.NoError(t, s.db.Create(&ExpertPolicy{
			TenantID: 1, Kind: "scope", OwnerID: scope.ID, Mode: "disabled",
			TargetIDs: "[]", Strategy: "inherit", Revision: 1,
		}).Error)
		dScopeOff, err := store.ResolveExternalAccess(t.Context(), ExternalAccessRequest{
			TenantID: 1, AgentID: "agent", ScopeID: scope.ID, Role: "member",
			Question: gq23, ChannelPolicyCheck: func(map[string]any) bool { return true },
		})
		require.NoError(t, err)
		require.False(t, dScopeOff.Enabled)
		require.Equal(t, AccessBlockerScopePolicyDisabled, dScopeOff.PrimaryBlocker)
		require.NotEmpty(t, dScopeOff.FixPath)
		require.NotContains(t, dScopeOff.FixPath, target.ID)
		require.NotContains(t, dScopeOff.FixPath, rule.Name)
	})
}
