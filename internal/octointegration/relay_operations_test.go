package octointegration

import (
	"encoding/json"
	"net/http"
	"strconv"
	"testing"
	"time"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

func TestRelayOperationsQueueSurvivesRestart(t *testing.T) {
	s, f, o := singleFixture(t)
	ctx := t.Context()
	target := f.grant.ids[0]
	deadline := time.Now().Add(time.Minute)
	var first, last SingleRelayStep
	for i := range 6 {
		key := "input-" + strconv.Itoa(i)
		sample := f.inputs["original"]
		sample.Origin.UserID = "peer-" + key
		f.inputs[key] = sample
		step, err := s.StartSingleRelay(ctx, 1, sample.Origin, key, deadline)
		require.NoError(t, err)
		if i == 0 {
			first = step
		}
		if i == 5 {
			last = step
		} else {
			require.Equal(t, "waiting", step.Status)
		}
	}
	require.Equal(t, "queued", last.Status)
	require.Len(t, f.questions, 5)
	op, err := s.operations(ctx, 1, target)
	require.NoError(t, err)
	require.True(t, op.Limited)
	require.EqualValues(t, 5, op.Active)
	require.EqualValues(t, 1, op.Pending)
	require.EqualValues(t, 5, op.Submitted)
	require.NotNil(t, op.AnswerRate)
	require.Zero(t, *op.AnswerRate)
	s = restartSingle(t, s, f)
	o.UserID = "peer-input-5"
	step, err := s.ResumeSingleRelay(ctx, 1, o, last.TurnID)
	require.NoError(t, err)
	require.Equal(t, "queued", step.Status)
	require.Len(t, f.questions, 5)
	require.NoError(t, s.Advance(ctx, 1, f.inputs["input-0"].Origin, first.TurnID, "cancelled", "", 0))
	step, err = s.ResumeSingleRelay(ctx, 1, o, last.TurnID)
	require.NoError(t, err)
	require.Equal(t, "waiting", step.Status)
	require.Len(t, f.questions, 6)
	f.finish("结果")
	step, err = s.ResumeSingleRelay(ctx, 1, o, last.TurnID)
	require.NoError(t, err)
	require.Equal(t, "delivered", step.Status)
	op, err = s.operations(ctx, 1, target)
	require.NoError(t, err)
	require.False(t, op.Limited)
	require.Zero(t, op.Pending)
	require.EqualValues(t, 4, op.Active)
	require.EqualValues(t, 1, op.Answers)
	require.EqualValues(t, 1, op.Delivered)
	require.EqualValues(t, 1, op.Cancelled)
	require.NotNil(t, op.LastDelivered)
	require.NotNil(t, op.AnswerRate)
	require.Equal(t, 1.0/6, *op.AnswerRate)
}

func TestRelayOperationsReceiptClassification(t *testing.T) {
	s, f, o := singleFixture(t)
	ctx := t.Context()
	target := f.grant.ids[0]
	op, err := s.operations(ctx, 1, target)
	require.NoError(t, err)
	require.Nil(t, op.AnswerRate)
	step, err := s.StartSingleRelay(ctx, 1, o, "original", time.Now().Add(time.Minute))
	require.NoError(t, err)
	f.finish("请补充产品版本")
	f.syncPage.Messages[1].Kind = "clarification"
	f.lose = "answer"
	step, err = s.ResumeSingleRelay(ctx, 1, o, step.TurnID)
	require.NoError(t, err)
	require.Equal(t, "unknown", step.Status)
	op, err = s.operations(ctx, 1, target)
	require.NoError(t, err)
	require.EqualValues(t, 1, op.Unknown)
	require.EqualValues(t, 1, op.Responses)
	require.Zero(t, op.Answers)
	require.NotNil(t, op.AnswerRate)
	require.Zero(t, *op.AnswerRate)
	require.Nil(t, op.LastDelivered)
	require.NoError(t, s.db.Where("action = ?", "octo.relay.clarification").Delete(&types.AuditLog{}).Error)
	op, err = s.operations(ctx, 1, target)
	require.NoError(t, err)
	require.Nil(t, op.AnswerRate)
}

func TestRelayOperationsPauseAndRevocation(t *testing.T) {
	s, checker, target, scope, r := relayAdminSetup(t)
	ctx := t.Context()
	h := NewHandler(s.db)
	h.platform = nil
	r.GET("/targets/:target_id/operations", h.RelayOperations)
	r.POST("/targets/:target_id/pause", h.PauseRelayTarget)
	root := "/targets/" + target.ID
	view, err := s.saveRule(ctx, 1, target.ID, 1, sampleRelayRule(scope.ID))
	require.NoError(t, err)
	require.NoError(t, s.SetEnabled(ctx, 1, target.ID, view.Revision, true))
	o := RelayOrigin{ChannelID: "source-channel", ScopeID: scope.ID, SessionID: "private-session", UserID: "private-sender", Generation: 1}
	original, err := s.BeginTurn(ctx, 1, target.ID, 3, o, "private-child", "private-question", time.Now().Add(time.Minute))
	require.NoError(t, err)
	relayRequest(t, r, http.MethodGet, root+"/operations", nil, true, 404)
	relayRequest(t, r, http.MethodPost, root+"/pause", gin.H{"revision": 3}, true, 409)
	relayRequest(t, r, http.MethodPost, root+"/pause", gin.H{"revision": 3, "enabled": true}, false, 400)
	relayRequest(t, r, http.MethodPost, root+"/pause", gin.H{"revision": 3}, false, 200)
	relayRequest(t, r, http.MethodPost, root+"/pause", gin.H{"revision": 3}, false, 409)
	paused := relayRequest(t, r, http.MethodGet, root+"/operations", nil, false, 200)
	require.Contains(t, paused, `"access":"paused"`)
	require.Contains(t, paused, `"membership":"not_checked"`)
	require.ErrorIs(t, h.store.Relay(nil).SetEnabled(ctx, 1, target.ID, 4, true), ErrRelayDenied)
	checker.err = ErrRelayRevoked
	require.ErrorIs(t, s.SetEnabled(ctx, 1, target.ID, 4, true), ErrRelayRevoked)
	checker.err = nil
	require.NoError(t, s.SetEnabled(ctx, 1, target.ID, 4, true))
	// Recheck the original connection, preserve the original rule, never wake a stale turn.
	restored, err := s.readRule(ctx, 1, target.ID)
	require.NoError(t, err)
	require.Equal(t, view.Rule, restored.Rule)
	require.True(t, restored.Enabled)
	require.ErrorIs(t, s.Advance(ctx, 1, o, original.ID, "asking", "", 0), ErrRelayDenied)
	fresh, err := s.BeginTurn(ctx, 1, target.ID, 5, o, "fresh-child", "fresh-question", time.Now().Add(time.Minute))
	require.NoError(t, err)
	checker.err = ErrRelayRevoked
	require.ErrorIs(t, s.Advance(ctx, 1, o, fresh.ID, "asking", "", 0), ErrRelayRevoked)
	before := checker.checked
	revoked := relayRequest(t, r, http.MethodGet, root+"/operations", nil, false, 200)
	require.Equal(t, before, checker.checked)
	require.Contains(t, revoked, `"access":"revoked"`)
	require.Contains(t, revoked, `"enabled":false`)
	var logs []types.AuditLog
	require.NoError(t, s.db.Where("scope_type = ? AND scope_id = ?", "octo_relay", target.ID).Order("id").Find(&logs).Error)
	require.Len(t, logs, 4)
	for _, log := range logs {
		var d map[string]any
		require.NoError(t, json.Unmarshal(log.Details, &d))
		require.Len(t, d, 1)
		require.Contains(t, d, "revision")
	}
	encoded, err := json.Marshal(logs)
	require.NoError(t, err)
	for _, secret := range []string{"private-", "fresh-", "source-channel", "unusable", "dedicated", "expert", "sync", "Example", "demo"} {
		require.NotContains(t, string(encoded)+revoked+paused, secret)
	}
	// Non-identity updates (UpdatedAt, display Name) must preserve connection revision.
	require.NoError(t, s.db.Model(&Connection{}).Where("tenant_id = ?", 1).Updates(map[string]any{
		"updated_at":        time.Now().Add(time.Minute),
		"verified_identity": `{"bot_uid":"sender","name":"Refreshed Display Name"}`,
	}).Error)
	preserved, err := s.operations(ctx, 1, target.ID)
	require.NoError(t, err)
	require.Equal(t, "revoked", preserved.Access)

	// Re-enable and verify an active target preserves "not_checked" across UpdatedAt/name refresh.
	checker.err = nil
	require.NoError(t, s.SetEnabled(ctx, 1, target.ID, 6, true))
	require.NoError(t, s.db.Model(&Connection{}).Where("tenant_id = ?", 1).Updates(map[string]any{
		"updated_at":        time.Now().Add(2 * time.Minute),
		"verified_identity": `{"bot_uid":"sender","name":"Second Name Refresh"}`,
	}).Error)
	stillActive, err := s.operations(ctx, 1, target.ID)
	require.NoError(t, err)
	require.Equal(t, "not_checked", stillActive.Access)

	// Substantive identity rotation (owner_uid or bot_uid) must report connection_changed.
	require.NoError(t, s.db.Model(&Connection{}).Where("tenant_id = ?", 1).Update("verified_identity", `{"bot_uid":"sender","owner_uid":"rotated-owner"}`).Error)
	changed, err := s.operations(ctx, 1, target.ID)
	require.NoError(t, err)
	require.Equal(t, "connection_changed", changed.Access)
	require.NoError(t, s.db.Model(&Connection{}).Where("tenant_id = ?", 1).Update("verified_identity", `{"bot_uid":"rotated-bot","owner_uid":"rotated-owner"}`).Error)
	changedBot, err := s.operations(ctx, 1, target.ID)
	require.NoError(t, err)
	require.Equal(t, "connection_changed", changedBot.Access)

	// Self-loop (identity.BotUID == t.BotUID) must be rejected across connectionRevisionMatches, operations, and authorize.
	live, err := s.Target(ctx, 1, target.ID)
	require.NoError(t, err)
	require.True(t, live.Enabled)
	require.NoError(t, s.db.Model(&Connection{}).Where("tenant_id = ?", 1).Update("verified_identity", `{"bot_uid":"`+live.BotUID+`"}`).Error)
	_, revErr := connectionRevisionMatches(s.db, live)
	require.ErrorIs(t, revErr, ErrRelayRevoked)
	selfLoopOps, err := s.operations(ctx, 1, target.ID)
	require.NoError(t, err)
	require.Equal(t, "connection_changed", selfLoopOps.Access)
	require.ErrorIs(t, s.authorize(ctx, relayThread{TenantID: 1, TargetID: live.ID, TargetRevision: live.Revision, GroupID: live.GroupID, SubareaID: "child"}), ErrRelayRevoked)
	disabledAfterLoop, err := s.Target(ctx, 1, target.ID)
	require.NoError(t, err)
	require.False(t, disabledAfterLoop.Enabled)

	_, err = s.operations(ctx, 2, target.ID)
	require.ErrorIs(t, err, gorm.ErrRecordNotFound)
}
