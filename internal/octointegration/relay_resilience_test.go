package octointegration

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestRelayUncertainTurnsExpireBounded(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)

	// unknown with Deadline=0 and ConfirmedAt>0 expires at ConfirmedAt + max(WaitSeconds, 600s).
	turn := RelayTurn{State: "unknown", Deadline: 0, WaitSeconds: 120, ConfirmedAt: now.Unix()}
	require.Equal(t, now.Add(600*time.Second), turn.DeadlineTime())

	// When WaitSeconds > 600, WaitSeconds wins.
	turnLong := RelayTurn{State: "asking", Deadline: 0, WaitSeconds: 900, ConfirmedAt: now.Unix()}
	require.Equal(t, now.Add(900*time.Second), turnLong.DeadlineTime())

	// When both Deadline=0 and ConfirmedAt=0, uncertainExpiry falls back to thread generation (Unix nanos).
	oldGen := now.Add(-601 * time.Second).UnixNano()
	turnNoConf := RelayTurn{State: "unknown", Deadline: 0, WaitSeconds: 0, ConfirmedAt: 0}
	require.True(t, now.After(turnNoConf.uncertainExpiry(oldGen)))

	recentGen := now.Add(-60 * time.Second).UnixNano()
	require.True(t, now.Before(turnNoConf.uncertainExpiry(recentGen)))
}

func TestRelayUncertainTurnsDoNotBrickCapacity(t *testing.T) {
	relay, _, target, _ := setupRelay(t)
	ctx := t.Context()
	require.NoError(t, relay.SetEnabled(ctx, 1, target.ID, 1, true))
	target.Revision = 2
	oldGen := time.Now().UTC().Add(-650 * time.Second).UnixNano()

	// Insert 6 expired uncertain ("unknown", deadline=0) turns.
	for i := range 6 {
		thread := relayThread{
			TenantID: target.TenantID, ID: "expired-thread-" + string(rune('a'+i)),
			TargetID: target.ID, TargetRevision: target.Revision,
			RelayOrigin: RelayOrigin{
				ChannelID: "ch", ScopeID: "scope", SessionID: "sess", UserID: "u",
				Generation: oldGen + int64(i),
			},
			GroupID: "g", SubareaID: "sub-exp-" + string(rune('a'+i)),
		}
		require.NoError(t, relay.db.Create(&thread).Error)
		turn := RelayTurn{
			TenantID: target.TenantID, ID: "expired-turn-" + string(rune('a'+i)),
			ThreadID: thread.ID, RequestKey: "req-exp-" + string(rune('a'+i)),
			OriginalID: "orig-exp-" + string(rune('a'+i)), Deadline: 0, State: "unknown",
		}
		require.NoError(t, relay.db.Create(&turn).Error)
	}

	active, err := activeRelayTurns(relay.db, target.TenantID, target.ID, target.Revision, time.Now().Unix())
	require.NoError(t, err)
	require.Zero(t, active, "6 expired uncertain turns must not brick target capacity")
}

func TestRelayDisclosureAndLocalOnlyRelaxation(t *testing.T) {
	// Common harmless filenames and ordinary business prose should be allowed in outbound questions.
	for _, q := range []string{
		"请查一下 README.md 的部署说明",
		"config.yaml 里有哪些参数",
		"schema.sql 和 app.log 怎么查看",
		"deploy.yml 和 main.go 以及 index.ts 区别",
		"这份 doc.doc 和 archive.zip 是什么版本",
		"report_20261225 怎么导出",
		"请帮我确认 20261225 生效的策略",
		"script.py 和 app.js 如何配置",
		"如何修改密码",
		"密码是临时的",
		"验证码收不到",
		"代码块 ```\nhello\n``` 如何渲染",
		"打开 https://example.com/a",
		"活动 ID 2026122701 版本 version 1.2.3.4 CTR > 0.5 && CVR < 0.2",
	} {
		require.True(t, RelayDisclosureSafe(q, true), "expected safe question: %s", q)
	}

	// Phone numbers, credentials, and high-confidence secrets must remain blocked.
	for _, q := range []string{
		"联系电话 13800138000",
		"token bf_secret123456",
		"Bearer synthetic_token_123",
		"api_key=synthetic_key_123",
		"身份证号 110101199001011234",
		"密码: secret123",
		"[RELAY_DONE]",
	} {
		require.False(t, RelayDisclosureSafe(q, true), "expected unsafe question: %s", q)
	}

	// Natural-language phrases must not trigger heuristic local_only regexes.
	require.False(t, relayLocalOnly("告警规则配置时要求不要发送邮件，怎么设置"))
	require.False(t, relayLocalOnly("请确认 alpha-bot 中如何设置无需发送通知"))
	require.False(t, relayLocalOnly("不要外发给外部助手"))
	require.False(t, relayLocalOnly("只查本地知识库"))
	// Explicit slash directives must deterministically disable external relay.
	require.True(t, relayLocalOnly("/local"))
	require.True(t, relayLocalOnly("/solo"))
	require.True(t, relayLocalOnly("/no-external"))
}

func TestRelayDisabledAndCorruptTargetIsolation(t *testing.T) {
	relay, _, active, _ := setupRelay(t)
	ctx := t.Context()
	require.NoError(t, relay.SetEnabled(ctx, 1, active.ID, 1, true))
	active.Revision = 2
	active.Enabled = true
	validRuleBytes, err := json.Marshal(RelayRule{
		Name:           "alpha-bot",
		Aliases:        []string{"alpha"},
		ScopeIDs:       []string{"scope-1"},
		Roles:          []string{"member"},
		Strategy:       "product_first",
		Responsibility: "alpha support",
	})
	require.NoError(t, err)
	require.NoError(t, relay.db.Model(&RelayTarget{}).Where("tenant_id = ? AND id = ?", active.TenantID, active.ID).
		UpdateColumn("rule_json", string(validRuleBytes)).Error)

	// Insert a disabled target whose rule mentions "alpha-bot" (must NOT block active).
	disabled := RelayTarget{
		TenantID: active.TenantID, ID: "disabled-target-1",
		AccountID: active.AccountID, GroupID: "disabled-group", BotUID: "disabled_bot",
		ConnectionRevision: active.ConnectionRevision, Enabled: false, Revision: 1,
	}
	require.NoError(t, relay.db.Create(&disabled).Error)
	badRule := `{not valid json`
	require.NoError(t, relay.db.Model(&RelayTarget{}).Where("tenant_id = ? AND id = ?", disabled.TenantID, disabled.ID).
		UpdateColumn("rule_json", badRule).Error)

	// Insert an enabled target with corrupt RuleJSON (must be skipped, not fail tenant).
	corrupt := RelayTarget{
		TenantID: active.TenantID, ID: "corrupt-enabled-1",
		AccountID: active.AccountID, GroupID: "corrupt-group", BotUID: "corrupt_bot",
		ConnectionRevision: active.ConnectionRevision, Enabled: true, Revision: 1,
	}
	require.NoError(t, relay.db.Create(&corrupt).Error)
	require.NoError(t, relay.db.Model(&RelayTarget{}).Where("tenant_id = ? AND id = ?", corrupt.TenantID, corrupt.ID).
		UpdateColumn("rule_json", badRule).Error)

	store := NewStore(relay.db)
	got, err := store.ExpertBindings(ctx, active.TenantID, "scope-1", "member", func(string) bool { return true }, "请帮我查一下 alpha-bot 怎么配置")
	require.NoError(t, err)
	require.Contains(t, got, active.ID)
	require.NotContains(t, got, disabled.ID)
	require.NotContains(t, got, corrupt.ID)
}

func TestRelayExpertBindingsPartialRestrictionIsolation(t *testing.T) {
	relay, _, alpha, _ := setupRelay(t)
	ctx := t.Context()
	require.NoError(t, relay.SetEnabled(ctx, 1, alpha.ID, 1, true))
	alpha.Revision = 2
	alpha.Enabled = true
	alphaRule, err := json.Marshal(RelayRule{
		Name: "alpha-bot", Aliases: []string{"alpha"}, ScopeIDs: []string{"scope-1"},
		Roles: []string{"member"}, Strategy: "product_first", Responsibility: "alpha support",
	})
	require.NoError(t, err)
	require.NoError(t, relay.db.Model(&RelayTarget{}).Where("tenant_id = ? AND id = ?", alpha.TenantID, alpha.ID).
		UpdateColumn("rule_json", string(alphaRule)).Error)

	// Add enabled beta-bot restricted to scope-2 (not scope-1).
	beta := RelayTarget{
		TenantID: alpha.TenantID, ID: "beta-restricted-1",
		AccountID: alpha.AccountID, GroupID: "beta-group", BotUID: "beta_bot",
		ConnectionRevision: alpha.ConnectionRevision, Enabled: true, Revision: 1,
	}
	require.NoError(t, relay.db.Create(&beta).Error)
	betaRule, err := json.Marshal(RelayRule{
		Name: "beta-bot", Aliases: []string{"beta"}, ScopeIDs: []string{"scope-2"},
		Roles: []string{"member"}, Strategy: "product_first", Responsibility: "beta support",
	})
	require.NoError(t, err)
	require.NoError(t, relay.db.Model(&RelayTarget{}).Where("tenant_id = ? AND id = ?", beta.TenantID, beta.ID).
		UpdateColumn("rule_json", string(betaRule)).Error)

	store := NewStore(relay.db)

	// When both alpha-bot (allowed) and beta-bot (restricted) are mentioned,
	// isolate beta-bot and keep alpha-bot available.
	allowed, blocked, err := store.ExpertBindingsWithBlocked(ctx, alpha.TenantID, "scope-1", "member", func(string) bool { return true }, "对比 alpha-bot 和 beta-bot")
	require.NoError(t, err)
	require.Contains(t, allowed, alpha.ID)
	require.NotContains(t, allowed, beta.ID)
	require.Equal(t, []string{beta.ID}, blocked)

	// When ALL targets are restricted (none authorized remains), fail closed.
	allowed, blocked, err = store.ExpertBindingsWithBlocked(ctx, alpha.TenantID, "scope-1", "member", func(id string) bool { return id != alpha.ID }, "对比 alpha-bot 和 beta-bot")
	require.ErrorIs(t, err, ErrRelayDenied)
	require.Empty(t, allowed)
	require.ElementsMatch(t, []string{alpha.ID, beta.ID}, blocked)

	// When auth/parameter resolution itself fails (nil permit / invalid role), fail closed.
	_, _, err = store.ExpertBindingsWithBlocked(ctx, alpha.TenantID, "scope-1", "member", nil, "alpha-bot")
	require.ErrorIs(t, err, ErrRelayDenied)
	_, _, err = store.ExpertBindingsWithBlocked(ctx, alpha.TenantID, "scope-1", "invalid-role", func(string) bool { return true }, "alpha-bot")
	require.ErrorIs(t, err, ErrRelayDenied)
}
