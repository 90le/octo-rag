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
		in.Embedder = routeEmbeddings(func([]string) ([][]float32, error) {
			t.Fatal("slash command must not reach embedder")
			return nil, nil
		})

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

		// Unapproved CollaborationModeOff strictly blocks external consultation.
		permit, strategy, err := store.ExpertRestrictions(t.Context(), 1, "agent", scope.ID)
		require.NoError(t, err)
		require.Equal(t, "local_only", strategy)
		require.False(t, permit(target.ID))

		dOff, err := store.ResolveExternalAccess(t.Context(), ExternalAccessRequest{
			TenantID: 1, AgentID: "agent", ScopeID: scope.ID, Role: "member", Question: "Demo 如何同步",
			ChannelPolicyCheck: func(map[string]any) bool { return true },
		})
		require.NoError(t, err)
		require.False(t, dOff.Enabled)
		require.Equal(t, AccessBlockerAgentOffUnapproved, dOff.PrimaryBlocker)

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
		req := base()
		req.DM = true
		req.AllowDM = true
		d, err := store.ResolveExternalAccess(t.Context(), req)
		require.NoError(t, err)
		require.True(t, d.Enabled)
		require.Equal(t, AccessBlockerNone, d.PrimaryBlocker)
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
