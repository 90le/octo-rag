package octointegration

import (
	"context"
	"errors"
	"os"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

type relayCheck struct {
	err     error
	checked int
}

func (a *relayCheck) CheckRelay(_ context.Context, t RelayTarget, source *RelayOrigin, child string) error {
	a.checked++
	if (source == nil) != (child == "") || t.TenantID != 1 || t.AccountID != "relay" || t.BotUID != "expert" {
		return ErrRelayDenied
	}
	return a.err
}

func setupRelay(t *testing.T) (*RelayStore, *relayCheck, RelayTarget, RelayOrigin) {
	t.Helper()
	store := testStore(t)
	for _, name := range []string{"000051_octo_file_deliveries", "000084_octo_relay", "000085_octo_relay_rule", "000087_octo_relay_runtime", "000088_octo_expert_policies", "000095_octo_relay_target_revisions", "000105_octo_relay_request_timing"} {
		sql, err := os.ReadFile("../../migrations/sqlite/" + name + ".up.sql")
		require.NoError(t, err)
		require.NoError(t, store.db.Exec(string(sql)).Error)
	}
	require.NoError(t, store.db.Exec("INSERT INTO octo_connections (tenant_id,account_id,token,verified_identity,updated_at) VALUES (?,?,?,?,?)", 1, "relay", "unusable", `{"bot_uid":"sender"}`, time.Now().UTC()).Error)
	checker := &relayCheck{}
	relay := store.Relay(checker)
	target, err := relay.RegisterTarget(t.Context(), 1, "relay", "dedicated", "expert")
	require.NoError(t, err)
	return relay, checker, target, RelayOrigin{ChannelID: "im", ScopeID: "group/child", SessionID: "session", UserID: "user", Generation: 1}
}

func TestRelayRequiresExplicitGrant(t *testing.T) {
	relay, checker, target, from := setupRelay(t)
	ctx := t.Context()
	require.False(t, target.Enabled)
	_, err := relay.BeginTurn(ctx, 1, target.ID, 1, from, "thread", "orig", time.Now().Add(time.Minute))
	require.ErrorIs(t, err, ErrRelayDenied)
	require.Zero(t, checker.checked)
	noAdapter := NewStore(relay.db).Relay(nil)
	require.ErrorIs(t, noAdapter.SetEnabled(ctx, 1, target.ID, 1, true), ErrRelayDenied)
	_, err = relay.RegisterTarget(ctx, 2, "relay", "dedicated", "expert")
	require.Error(t, err)
	_, err = relay.RegisterTarget(ctx, 1, "relay", "dedicated", "sender")
	require.ErrorIs(t, err, ErrRelayRevoked)
	require.NoError(t, relay.SetEnabled(ctx, 1, target.ID, 1, true))
	require.ErrorIs(t, relay.SetEnabled(ctx, 1, target.ID, 1, true), ErrRelayDenied)
	require.NoError(t, noAdapter.SetEnabled(ctx, 1, target.ID, 2, false))
	require.NoError(t, relay.SetEnabled(ctx, 1, target.ID, 3, true))
	_, err = relay.BeginTurn(ctx, 1, target.ID, 2, from, "thread", "orig", time.Now().Add(time.Minute))
	require.ErrorIs(t, err, ErrRelayDenied)
}

func TestRelayRecoveryAndIsolation(t *testing.T) {
	relay, checker, target, from := setupRelay(t)
	ctx := t.Context()
	require.NoError(t, relay.SetEnabled(ctx, 1, target.ID, 1, true))
	begin := func(source RelayOrigin, thread, original string) (RelayTurn, error) {
		return relay.BeginTurn(ctx, 1, target.ID, 2, source, thread, original, time.Now().Add(time.Minute))
	}
	turn, err := begin(from, "thread", "orig")
	require.NoError(t, err)
	_, err = begin(from, "thread", "next")
	require.Error(t, err)
	_, err = begin(from, "other-thread", "orig")
	require.Error(t, err)
	other := from
	other.UserID = "other"
	_, err = begin(other, "thread", "new")
	require.ErrorIs(t, err, ErrRelayDenied)
	_, err = relay.Turn(ctx, 1, other, turn.ID)
	require.ErrorIs(t, err, ErrRelayDenied)
	_, err = relay.Turn(ctx, 2, from, turn.ID)
	require.Error(t, err)
	step := func(state, ref string, seq uint32) error {
		return relay.Advance(ctx, 1, from, turn.ID, state, ref, seq)
	}
	require.NoError(t, step("asking", "", 0))
	require.ErrorIs(t, step("asking", "", 0), ErrRelayDenied)
	require.Error(t, step("waiting", "", 0))
	require.NoError(t, step("waiting", "ask", 0))
	require.NoError(t, step("waiting", "", 6))
	require.Error(t, step("waiting", "", 5))
	relay = NewStore(relay.db.Session(&gorm.Session{NewDB: true})).Relay(checker)
	saved, err := relay.Turn(ctx, 1, from, turn.ID)
	require.NoError(t, err)
	require.Equal(t, uint32(6), saved.CursorSeq)
	require.Equal(t, "ask", saved.QuestionID)
	require.NoError(t, step("ready", "answer", 7))
	require.NoError(t, step("delivering", "", 0))
	require.Error(t, step("delivering", "", 0))
	require.NoError(t, step("delivered", "receipt", 0))
	saved, err = relay.Turn(ctx, 1, from, turn.ID)
	require.NoError(t, err)
	require.Equal(t, "receipt", saved.ReceiptID)
	require.Equal(t, "answer", saved.AnswerRef)
	_, err = begin(from, "thread", "orig")
	require.Error(t, err)
	turn, err = begin(from, "thread", "second")
	require.NoError(t, err)
	require.NoError(t, step("asking", "", 0))
	require.NoError(t, step("unknown", "", 0))
	require.Error(t, step("asking", "", 0))
	_, err = begin(from, "thread", "third")
	require.Error(t, err)
}

func TestRelayRevocationAndRotation(t *testing.T) {
	for _, mode := range []string{"revoke", "rotate", "temporary", "expired"} {
		t.Run(mode, func(t *testing.T) {
			relay, checker, target, from := setupRelay(t)
			ctx := t.Context()
			require.NoError(t, relay.SetEnabled(ctx, 1, target.ID, 1, true))
			turn, err := relay.BeginTurn(ctx, 1, target.ID, 2, from, "thread", "orig", time.Now().Add(time.Minute))
			require.NoError(t, err)
			switch mode {
			case "temporary":
				checker.err = errors.New("unavailable")
			case "expired":
				require.NoError(t, relay.db.Model(&RelayTurn{}).Where("tenant_id = ? AND id = ?", 1, turn.ID).Update("deadline", 1).Error)
			case "rotate":
				require.NoError(t, relay.db.Exec("UPDATE octo_connections SET verified_identity = ?", `{"bot_uid":"replacement"}`).Error)
			default:
				checker.err = ErrRelayRevoked
			}
			require.Error(t, relay.Advance(ctx, 1, from, turn.ID, "asking", "", 0))
			after, err := relay.Target(ctx, 1, target.ID)
			require.NoError(t, err)
			require.Equal(t, mode == "temporary" || mode == "expired", after.Enabled)
			require.NoError(t, relay.Advance(ctx, 1, from, turn.ID, "cancelled", "", 0))
		})
	}
}

func TestRelayReadRequiresCurrentAuthority(t *testing.T) {
	relay, checker, target, from := setupRelay(t)
	ctx := t.Context()
	require.NoError(t, relay.SetEnabled(ctx, 1, target.ID, 1, true))
	turn, err := relay.BeginTurn(ctx, 1, target.ID, 2, from, "thread", "orig", time.Now().Add(time.Minute))
	require.NoError(t, err)
	checker.err = ErrRelayRevoked
	result, err := relay.Turn(ctx, 1, from, turn.ID)
	require.ErrorIs(t, err, ErrRelayRevoked)
	require.Zero(t, result)
	checker.err = nil
	require.NoError(t, relay.SetEnabled(ctx, 1, target.ID, 3, true))
	_, err = relay.Turn(ctx, 1, from, turn.ID)
	require.ErrorIs(t, err, ErrRelayDenied)
	require.NoError(t, relay.Advance(ctx, 1, from, turn.ID, "cancelled", "", 0))
}
