package octointegration

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

type legacyConfirmationTransport struct{ *singleTransport }

func (legacyConfirmationTransport) RelayConfirmationTime(context.Context, RelayTarget, string) (time.Time, bool, error) {
	return time.Time{}, true, nil
}

func TestRelayTurnDeadlineTimeConfirmationSemantics(t *testing.T) {
	start := time.Date(2026, 12, 23, 0, 0, 0, 0, time.UTC)
	legacy := RelayTurn{Deadline: start.Add(300 * time.Second).Unix(), State: "waiting"}
	require.Equal(t, start.Add(300*time.Second), legacy.DeadlineTime())

	unconfirmed := RelayTurn{WaitSeconds: 300, State: "pending"}
	require.True(t, unconfirmed.DeadlineTime().IsZero(), "pending work has no wait timer")
	asking := unconfirmed
	asking.State = "asking"
	require.True(t, asking.DeadlineTime().IsZero(), "unconfirmed send has no wait timer")
	asking.ConfirmedAt = start.Unix()
	require.Equal(t, start.Add(300*time.Second), asking.DeadlineTime())
	asking.ConfirmedAt = start.Add(60 * time.Second).Unix()
	require.Equal(t, start.Add(360*time.Second), asking.DeadlineTime(), "retry cannot refresh stored confirmation")

	waiting := RelayTurn{WaitSeconds: 300, State: "waiting"}
	require.Equal(t, time.Unix(1, 0), waiting.DeadlineTime(), "waiting row without a confirmation fails closed")
	hard := RelayTurn{Deadline: start.Add(120 * time.Second).Unix(), WaitSeconds: 300, ConfirmedAt: start.Unix(), State: "waiting"}
	require.Equal(t, start.Add(120*time.Second), hard.DeadlineTime(), "an explicit hard deadline is never extended")
	require.Equal(t, start.Add(300*time.Second), hard.WaitDeadline())
}

func TestStartSingleRelayWithWaitStartsAtConfirmationAndNeverRefreshes(t *testing.T) {
	s, f, o := singleFixture(t)
	ctx := t.Context()
	step, err := s.StartSingleRelayWithWait(ctx, 1, o, "original", time.Time{}, 300*time.Second)
	require.NoError(t, err)
	require.Equal(t, "waiting", step.Status)

	row, err := s.Turn(ctx, 1, o, step.TurnID)
	require.NoError(t, err)
	require.Zero(t, row.Deadline, "per-request wait does not invent a root deadline")
	require.EqualValues(t, 300, row.WaitSeconds)
	require.NotZero(t, row.ConfirmedAt)
	require.Equal(t, time.Unix(row.ConfirmedAt, 0).UTC().Add(300*time.Second), row.WaitDeadline())
	firstConfirmed := row.ConfirmedAt

	for range 2 {
		again, err := s.StartSingleRelayWithWait(ctx, 1, o, "original", time.Time{}, 300*time.Second)
		require.Error(t, err)
		require.Empty(t, again.TurnID)
	}
	resumed, err := s.ResumeSingleRelay(ctx, 1, o, step.TurnID)
	require.NoError(t, err)
	require.Equal(t, "waiting", resumed.Status)
	after, err := s.Turn(ctx, 1, o, step.TurnID)
	require.NoError(t, err)
	require.Equal(t, firstConfirmed, after.ConfirmedAt, "recovery and duplicate calls keep the first confirmation time")
	require.Empty(t, f.deliveries)
}

func TestStartSingleRelayWithWaitUsesPersistedConfirmationDeadline(t *testing.T) {
	s, f, o := singleFixture(t)
	ctx := t.Context()
	step, err := s.StartSingleRelayWithWait(ctx, 1, o, "original", time.Time{}, 300*time.Second)
	require.NoError(t, err)

	expired := time.Now().Add(-301 * time.Second).Unix()
	require.NoError(t, s.db.Exec(
		"UPDATE octo_relay_turns SET confirmed_at = ? WHERE tenant_id = ? AND id = ?",
		expired, 1, step.TurnID,
	).Error)
	resumed, err := s.ResumeSingleRelay(ctx, 1, o, step.TurnID)
	require.NoError(t, err)
	require.Equal(t, "timeout", resumed.Status)
	require.Empty(t, f.deliveries)
	row, err := s.Turn(ctx, 1, o, step.TurnID)
	require.NoError(t, err)
	require.Equal(t, "cancelled", row.State)
	require.Equal(t, expired, row.ConfirmedAt, "expiry cannot refresh the original send time")
}

func TestRelayWaitSecondsValidation(t *testing.T) {
	seconds, err := relayWaitSeconds(300 * time.Second)
	require.NoError(t, err)
	require.EqualValues(t, 300, seconds)
	for _, invalid := range []time.Duration{-time.Second, 500 * time.Millisecond, 1500 * time.Millisecond, 25 * time.Hour} {
		_, err = relayWaitSeconds(invalid)
		require.ErrorIs(t, err, ErrInvalid)
	}
}

func TestThirdPartyWaitsExpireIndependently(t *testing.T) {
	ctx, s, m, o, _, _ := makeBatch(t)
	var targets []RelayTarget
	require.NoError(t, s.db.Order("id").Find(&targets).Error)
	require.Len(t, targets, 2)

	first, childA, err := s.OpenRelayTurnWithWait(ctx, 1, targets[0].ID, targets[0].Revision, o, "original-a", time.Time{}, 300*time.Second)
	require.NoError(t, err)
	require.NoError(t, s.Advance(ctx, 1, o, first.ID, "asking", "", 0))
	ackA, err := m.AskRelayProduct(ctx, targets[0], childA, first.RequestKey, "问题 A")
	require.NoError(t, err)
	require.NoError(t, s.Advance(ctx, 1, o, first.ID, "waiting", ackA, 0))

	other, childB, err := s.OpenRelayTurnWithWait(ctx, 1, targets[1].ID, targets[1].Revision, o, "original-b", time.Time{}, 300*time.Second)
	require.NoError(t, err)
	require.NoError(t, s.Advance(ctx, 1, o, other.ID, "asking", "", 0))
	ackB, err := m.AskRelayProduct(ctx, targets[1], childB, other.RequestKey, "问题 B")
	require.NoError(t, err)
	require.NoError(t, s.Advance(ctx, 1, o, other.ID, "waiting", ackB, 0))

	now := time.Now().Unix()
	require.NoError(t, s.db.Exec("UPDATE octo_relay_turns SET confirmed_at = ? WHERE tenant_id = 1 AND id = ?",
		now-301, first.ID).Error)
	require.NoError(t, s.db.Exec("UPDATE octo_relay_turns SET confirmed_at = ? WHERE tenant_id = 1 AND id = ?",
		now-100, other.ID).Error)

	timedOut, err := s.PollReplies(ctx, 1, o, first.ID, m)
	require.NoError(t, err)
	require.Equal(t, "timeout", timedOut.Status)
	alive, err := s.Turn(ctx, 1, o, other.ID)
	require.NoError(t, err)
	require.Equal(t, "waiting", alive.State, "one member's expiry must not cancel its sibling")
	require.Equal(t, "cancelled", mustTurn(ctx, t, s, o, first.ID).State)

	page, err := s.PollReplies(ctx, 1, o, other.ID, m)
	require.NoError(t, err)
	require.Equal(t, "ready", page.Status)
	require.Equal(t, "ready", mustTurn(ctx, t, s, o, other.ID).State)
}

func mustTurn(ctx context.Context, t *testing.T, s *RelayStore, o RelayOrigin, id string) RelayTurn {
	t.Helper()
	row, err := s.Turn(ctx, 1, o, id)
	require.NoError(t, err)
	return row
}

func TestUnconfirmedSendDoesNotStartWaitOrRefreshOnReplay(t *testing.T) {
	s, f, o := singleFixture(t)
	ctx := t.Context()
	f.lose = "ask"
	step, err := s.StartSingleRelayWithWait(ctx, 1, o, "original", time.Time{}, 300*time.Second)
	require.NoError(t, err)
	require.Equal(t, "unknown", step.Status)
	require.NotEmpty(t, step.TurnID)
	row := mustTurn(ctx, t, s, o, step.TurnID)
	require.Equal(t, "unknown", row.State)
	require.Zero(t, row.ConfirmedAt)
	require.True(t, row.DeadlineTime().IsZero())
	next, err := s.StartSingleRelayWithWait(ctx, 1, o, "original", time.Time{}, 300*time.Second)
	require.Error(t, err)
	require.Empty(t, next.TurnID)
	require.Empty(t, f.deliveries)
}

func TestLegacyClaimWithoutConfirmationTimeKeepsOldDeadline(t *testing.T) {
	s, f, o := singleFixture(t)
	legacy := NewStore(s.db).Relay(legacyConfirmationTransport{singleTransport: f})
	hard := time.Now().Add(time.Minute).Truncate(time.Second)
	step, err := legacy.StartSingleRelayWithWait(t.Context(), 1, o, "original", hard, 300*time.Second)
	require.NoError(t, err)
	row := mustTurn(t.Context(), t, legacy, o, step.TurnID)
	require.Equal(t, hard.Unix(), row.Deadline, "the pre-upgrade absolute cutoff is preserved")
	require.Zero(t, row.WaitSeconds, "no confirmation timestamp cannot start a new confirmed wait")
	require.Zero(t, row.ConfirmedAt)
	require.Equal(t, hard.UTC(), row.DeadlineTime())
}

func TestReadyTurnWithoutConfirmationFailsClosed(t *testing.T) {
	s, _, o := singleFixture(t)
	ctx := t.Context()
	step, err := s.StartSingleRelayWithWait(ctx, 1, o, "original", time.Time{}, 300*time.Second)
	require.NoError(t, err)
	require.NoError(t, s.db.Exec(
		"UPDATE octo_relay_turns SET state = 'ready', answer_ref = ?, confirmed_at = 0 WHERE tenant_id = 1 AND id = ?",
		"corrupt-answer", step.TurnID,
	).Error)
	_, err = s.ResumeSingleRelay(ctx, 1, o, step.TurnID)
	require.ErrorIs(t, err, ErrRelayDenied)
}

func TestStaggeredThirdPartyWaitsStayIndependent(t *testing.T) {
	s, f, o := singleFixture(t)
	ctx := t.Context()
	original, err := s.Target(ctx, 1, f.grant.ids[0])
	require.NoError(t, err)
	targets := []RelayTarget{original}
	for _, name := range []string{"expert2", "expert3"} {
		target, err := s.RegisterTarget(ctx, 1, "relay", "dedicated-"+name, name)
		require.NoError(t, err)
		rule := sampleRelayRule(o.ScopeID)
		rule.Name = "Staggered " + name
		rule.Aliases = []string{name}
		view, err := s.saveRule(ctx, 1, target.ID, target.Revision, rule)
		require.NoError(t, err)
		require.NoError(t, s.SetEnabled(ctx, 1, target.ID, view.Revision, true))
		target, err = s.Target(ctx, 1, target.ID)
		require.NoError(t, err)
		targets = append(targets, target)
	}

	base := time.Now().Add(-time.Hour).Truncate(time.Second).Unix()
	confirmed := []int64{base + 120, base + 240, base + 360}
	want := []time.Time{
		time.Unix(base+420, 0).UTC(),
		time.Unix(base+540, 0).UTC(),
		time.Unix(base+660, 0).UTC(),
	}
	var turns []RelayTurn
	for i, target := range targets {
		turn, _, err := s.OpenRelayTurnWithWait(ctx, 1, target.ID, target.Revision, o,
			"staggered-"+string(rune('a'+i)), time.Time{}, 300*time.Second)
		require.NoError(t, err)
		require.NoError(t, s.Advance(ctx, 1, o, turn.ID, "asking", "", 0))
		require.NoError(t, s.Advance(ctx, 1, o, turn.ID, "waiting", uuid.NewString(), 0))
		require.NoError(t, s.db.Exec("UPDATE octo_relay_turns SET confirmed_at = ? WHERE tenant_id = 1 AND id = ?",
			confirmed[i], turn.ID).Error)
		turn, err = s.Turn(ctx, 1, o, turn.ID)
		require.NoError(t, err)
		require.Equal(t, want[i], turn.DeadlineTime(), "wait %d starts at its own trusted confirmation", i)
		turns = append(turns, turn)
	}

	// Each request has a separate expiry instant; the later requests are not
	// cancelled by the earlier one, and no root deadline was invented.
	for i, turn := range turns {
		require.Zero(t, turn.Deadline)
		require.Equal(t, time.Unix(confirmed[i]+300, 0).UTC(), turn.WaitDeadline())
	}

	// Make the first request expire while the siblings are still alive.
	now := time.Now().Unix()
	require.NoError(t, s.db.Exec("UPDATE octo_relay_turns SET confirmed_at = ? WHERE tenant_id = 1 AND id = ?", now-301, turns[0].ID).Error)
	require.NoError(t, s.db.Exec("UPDATE octo_relay_turns SET confirmed_at = ? WHERE tenant_id = 1 AND id = ?", now-100, turns[1].ID).Error)
	require.NoError(t, s.db.Exec("UPDATE octo_relay_turns SET confirmed_at = ? WHERE tenant_id = 1 AND id = ?", now-1, turns[2].ID).Error)
	expired, err := s.PollReplies(ctx, 1, o, turns[0].ID, f)
	require.NoError(t, err)
	require.Equal(t, "timeout", expired.Status)
	require.Equal(t, "cancelled", mustTurn(ctx, t, s, o, turns[0].ID).State)
	require.Equal(t, "waiting", mustTurn(ctx, t, s, o, turns[1].ID).State)
	require.Equal(t, "waiting", mustTurn(ctx, t, s, o, turns[2].ID).State)
}

func TestA07QueuedExternalRequestDuplicateReceiptAndRevocation(t *testing.T) {
	s, f, o := singleFixture(t)
	ctx := t.Context()
	step, err := s.StartSingleRelayWithWait(ctx, 1, o, "original", time.Time{}, 300*time.Second)
	require.NoError(t, err)
	row := mustTurn(ctx, t, s, o, step.TurnID)
	require.Zero(t, row.Deadline)
	require.EqualValues(t, 300, row.WaitSeconds)
	require.NotZero(t, row.ConfirmedAt)
	firstConfirmed := row.ConfirmedAt
	require.Equal(t, time.Unix(firstConfirmed+300, 0).UTC(), row.WaitDeadline())
	require.Len(t, f.questions, 1)

	// Duplicate admissions/callbacks cannot resend or move the confirmed clock.
	for range 2 {
		_, err := s.StartSingleRelayWithWait(ctx, 1, o, "original", time.Time{}, 300*time.Second)
		require.Error(t, err)
		_, err = s.ResumeSingleRelay(ctx, 1, o, step.TurnID)
		require.NoError(t, err)
	}
	row = mustTurn(ctx, t, s, o, step.TurnID)
	require.Equal(t, firstConfirmed, row.ConfirmedAt)
	require.Len(t, f.questions, 1)
	require.Empty(t, f.deliveries)

	// Revocation blocks delivery even after a confirmed request exists.
	f.grant.ids = nil
	_, err = s.ResumeSingleRelay(ctx, 1, o, step.TurnID)
	require.ErrorIs(t, err, ErrRelayDenied)
	require.Empty(t, f.deliveries)
	require.Equal(t, "waiting", mustTurn(ctx, t, s, o, step.TurnID).State)
	require.Len(t, f.questions, 1, "revocation must not retry the external question")
}
