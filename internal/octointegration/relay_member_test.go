package octointegration

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// A normal reviewer could send a second question. Observation, including
// restart, must not invoke it or take delivery ownership.
type memberReviewFixture struct {
	*singleTransport
	calls   int
	reviews int
}

func (f *memberReviewFixture) ReviewRelayAnswer(_ context.Context, sources []RelaySummarySource) (string, error) {
	f.reviews++
	if len(sources) != 1 || sources[0].Question == "" || sources[0].Text != "依据需要核对" || sources[0].Local {
		return "", ErrRelayDenied
	}
	return "缺少适用版本，请补充版本。", nil
}

func (f *memberReviewFixture) ReviewRelayEvidence(_ context.Context, _ RelayTarget, _ RelayTurn, result RelayReplyResult, digest string) (RelayReplyResult, string, error) {
	f.calls++
	return result, digest, nil
}

func TestRelayMemberReadOnlyUntilEntryDelivery(t *testing.T) {
	ctx := t.Context()
	s, f, o := singleFixture(t)
	reviewer := &memberReviewFixture{singleTransport: f}
	s = NewStore(s.db).Relay(reviewer)
	target, err := s.Target(ctx, 1, f.grant.ids[0])
	require.NoError(t, err)
	stale := target
	stale.Revision++
	_, err = s.StartRelayMember(ctx, stale, o, "original", time.Now().Add(time.Minute))
	require.ErrorIs(t, err, ErrRelayDenied)
	require.Empty(t, f.questions)
	ref, err := s.StartRelayMember(ctx, target, o, "original", time.Now().Add(time.Minute))
	require.NoError(t, err)
	require.NotEmpty(t, ref.QuestionID)
	pending, err := s.ReadRelayMember(ctx, o, ref)
	require.NoError(t, err)
	require.Empty(t, pending.Digest)
	require.Equal(t, uint32(1), pending.Cursor)
	f.finish("依据需要核对")
	s = NewStore(restartSingle(t, s, f).db).Relay(reviewer)
	observed, err := s.ReadRelayMember(ctx, o, pending)
	require.NoError(t, err)
	require.NotEmpty(t, observed.Digest)
	require.Equal(t, uint32(2), observed.Cursor)
	require.Empty(t, f.deliveries)
	require.Zero(t, reviewer.calls)
	require.Len(t, f.questions, 1)
	turn, err := s.Turn(ctx, 1, o, ref.TurnID)
	require.NoError(t, err)
	require.Equal(t, "waiting", turn.State)
	forged := observed
	forged.QuestionID = "other"
	_, err = s.DeliverRelayMember(ctx, o, forged)
	require.ErrorIs(t, err, ErrRelayDenied)
	forged = observed
	forged.Cursor++
	_, err = s.DeliverRelayMember(ctx, o, forged)
	require.ErrorIs(t, err, ErrRelayDenied)
	forged = observed
	forged.Digest = "not-the-observed-span"
	_, err = s.DeliverRelayMember(ctx, o, forged)
	require.ErrorIs(t, err, ErrRelayDenied)
	require.Zero(t, reviewer.calls)
	require.Empty(t, f.deliveries)
	for range 2 {
		step, err := s.DeliverRelayMember(ctx, o, observed)
		require.NoError(t, err)
		require.Equal(t, "delivered", step.Status)
	}
	require.Equal(t, 1, reviewer.calls)
	require.Equal(t, 1, reviewer.reviews)
	require.Equal(t, "缺少适用版本，请补充版本。", f.deliveries[0].text)
	require.Len(t, f.deliveries, 1)
	require.Len(t, f.questions, 1)
}

func TestRelayMemberRevokedDuringWait(t *testing.T) {
	ctx := t.Context()
	s, f, o := singleFixture(t)
	target, err := s.Target(ctx, 1, f.grant.ids[0])
	require.NoError(t, err)
	ref, err := s.StartRelayMember(ctx, target, o, "original", time.Now().Add(time.Minute))
	require.NoError(t, err)
	f.finish("evidence")
	observed, err := s.ReadRelayMember(ctx, o, ref)
	require.NoError(t, err)
	require.NotEmpty(t, observed.Digest)
	f.grant.ids = nil
	_, err = s.DeliverRelayMember(ctx, o, observed)
	require.ErrorIs(t, err, ErrRelayDenied)
	require.Empty(t, f.deliveries)
	require.Len(t, f.questions, 1)
}
