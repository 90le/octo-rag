package octointegration

import (
	"context"
	"errors"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// The in-process protocol fixture retains idempotent creation keys across
// adapter replacement. It has no network, chat or user credential methods.
type threadFixture struct {
	mu         sync.Mutex
	byKey      map[string]string
	status     map[string]RelayThreadStatus
	denied     string
	revoke     bool
	loseOnce   bool
	wrongGroup bool
	checked    int
}

func (f *threadFixture) CheckRelayOrigin(_ context.Context, t RelayTarget, origin RelayOrigin) error {
	if f.revoke {
		return ErrRelayRevoked
	}
	if origin.ScopeID == t.GroupID || origin.UserID == f.denied {
		return ErrRelayDenied
	}
	return nil
}

func (f *threadFixture) CheckRelay(ctx context.Context, t RelayTarget, o *RelayOrigin, child string) error {
	if o == nil && child == "" {
		return nil
	}
	if o == nil {
		return ErrRelayDenied
	}
	f.mu.Lock()
	st, ok := f.status[child]
	f.mu.Unlock()
	if !ok || st.GroupID != t.GroupID || !st.Writable {
		return ErrRelayDenied
	}
	return f.CheckRelayOrigin(ctx, t, *o)
}

func (f *threadFixture) ResolveRelayThread(_ context.Context, t RelayTarget, key, current string) (RelayThreadStatus, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.checked++
	if current == "" {
		current = f.byKey[key]
		if current == "" {
			current = strconv.Itoa(len(f.byKey) + 10)
			f.byKey[key] = current
			f.status[current] = RelayThreadStatus{GroupID: t.GroupID, SubareaID: current, Writable: true}
		}
	}
	if f.loseOnce {
		f.loseOnce = false
		return RelayThreadStatus{}, errors.New("creation result lost")
	}
	st := f.status[current]
	if f.wrongGroup {
		st.GroupID = "other"
	}
	return st, nil
}

func newThreadFixture(t *testing.T) (*RelayStore, *threadFixture, RelayTarget, RelayOrigin) {
	t.Helper()
	s, _, target, o := setupRelay(t)
	f := &threadFixture{byKey: map[string]string{}, status: map[string]RelayThreadStatus{}}
	s = NewStore(s.db).Relay(f)
	require.NoError(t, s.SetEnabled(t.Context(), 1, target.ID, 1, true))
	target, err := s.Target(t.Context(), 1, target.ID)
	require.NoError(t, err)
	return s, f, target, o
}

func TestRelayThreadSourceIsolation(t *testing.T) {
	s, f, target, o := newThreadFixture(t)
	ctx := t.Context()
	deadline := time.Now().Add(time.Minute)
	open := func(target RelayTarget, source RelayOrigin, original string) (RelayTurn, string, error) {
		return s.OpenRelayTurn(ctx, target.TenantID, target.ID, target.Revision, source, original, deadline)
	}
	first, child, err := open(target, o, "1")
	require.NoError(t, err)
	_, _, err = open(target, o, "1")
	require.ErrorIs(t, err, ErrRelayInFlight)
	_, _, err = open(target, o, "2")
	require.ErrorIs(t, err, ErrRelayInFlight)
	require.Equal(t, 1, f.checked)
	seen := map[string]bool{child: true}
	for i, change := range []func(*RelayOrigin){
		func(p *RelayOrigin) { p.UserID = "peer" },
		func(p *RelayOrigin) { p.ScopeID = "another-group" },
		func(p *RelayOrigin) { p.ScopeID = "group/other-child" },
		func(p *RelayOrigin) { p.ScopeID = "dm:user" },
		func(p *RelayOrigin) { p.ChannelID = "other-channel" },
		func(p *RelayOrigin) { p.SessionID = "new-session" },
		func(p *RelayOrigin) { p.Generation++ },
	} {
		other := o
		change(&other)
		turn, id, err := open(target, other, strconv.Itoa(100+i))
		require.NoError(t, err)
		require.False(t, seen[id])
		seen[id] = true
		_, err = s.Turn(ctx, 1, other, first.ID)
		require.ErrorIs(t, err, ErrRelayDenied)
		_, err = s.Turn(ctx, 1, o, turn.ID)
		require.ErrorIs(t, err, ErrRelayDenied)
	}
	require.NoError(t, s.db.Exec("INSERT INTO octo_connections (tenant_id,account_id,token,verified_identity,updated_at) VALUES (?,?,?,?,?)", 2, "relay", "fixture", `{"bot_uid":"sender"}`, time.Now().UTC()).Error)
	for _, tenant := range []uint64{1, 2} {
		other, err := s.RegisterTarget(ctx, tenant, "relay", "dedicated", "other")
		require.NoError(t, err)
		require.NoError(t, s.SetEnabled(ctx, tenant, other.ID, 1, true))
		other.Revision = 2
		turn, id, err := open(other, o, "1")
		require.NoError(t, err)
		require.False(t, seen[id])
		seen[id] = true
		_, err = s.Turn(ctx, 3-tenant, o, turn.ID)
		require.Error(t, err)
	}
	require.Len(t, seen, 10)
}

func TestRelayThreadArchiveAndRecovery(t *testing.T) {
	s, f, target, o := newThreadFixture(t)
	ctx := t.Context()
	open := func(original string) (RelayTurn, string, error) {
		return s.OpenRelayTurn(ctx, 1, target.ID, target.Revision, o, original, time.Now().Add(time.Minute))
	}
	f.loseOnce = true
	_, _, err := open("1")
	require.Error(t, err)
	s = NewStore(s.db).Relay(f)
	first, id, err := open("1")
	require.NoError(t, err)
	require.Len(t, f.byKey, 1)
	for _, item := range [][2]string{{"asking", ""}, {"waiting", "q"}, {"ready", "answer"}, {"delivering", ""}, {"delivered", "receipt"}} {
		require.NoError(t, s.Advance(ctx, 1, o, first.ID, item[0], item[1], 1))
	}
	st := f.status[id]
	st.Archived = true
	f.status[id] = st
	next, same, err := open("2")
	require.NoError(t, err)
	require.Equal(t, id, same)
	require.Equal(t, first.ThreadID, next.ThreadID)
	require.NoError(t, s.Advance(ctx, 1, o, next.ID, "cancelled", "", 0))
	st.Writable = false
	f.status[id] = st
	_, _, err = open("3")
	require.ErrorIs(t, err, ErrRelayTopicClosed)
	require.Len(t, f.byKey, 1)
	o.Generation++
	_, fresh, err := open("3")
	require.NoError(t, err)
	require.NotEqual(t, id, fresh)
	require.Len(t, f.byKey, 2)
	o.Generation--
	_, _, err = open("4")
	require.ErrorIs(t, err, ErrRelayTopicClosed)
	var stored relayThread
	require.NoError(t, s.db.Where("tenant_id = ? AND id = ?", 1, first.ThreadID).Take(&stored).Error)
	require.Equal(t, id, stored.SubareaID)
}

func TestRelayThreadRejectsUnsafeReopen(t *testing.T) {
	for _, state := range []string{"unknown", "cancelled"} {
		t.Run(state, func(t *testing.T) {
			s, f, target, o := newThreadFixture(t)
			ctx := t.Context()
			open := func(original string) (RelayTurn, string, error) {
				return s.OpenRelayTurn(ctx, 1, target.ID, target.Revision, o, original, time.Now().Add(time.Minute))
			}
			turn, _, err := open("a")
			require.NoError(t, err)
			require.NoError(t, s.Advance(ctx, 1, o, turn.ID, "asking", "", 0))
			want := ErrRelayInFlight
			if state == "cancelled" {
				require.NoError(t, s.Advance(ctx, 1, o, turn.ID, "waiting", "q", 0))
				want = ErrRelayTopicClosed
			}
			require.NoError(t, s.Advance(ctx, 1, o, turn.ID, state, "", 0))
			_, _, err = open("b")
			require.ErrorIs(t, err, want)
			require.Equal(t, 1, f.checked)
		})
	}
}

func TestRelayThreadChecksBeforeCreation(t *testing.T) {
	s, f, target, o := newThreadFixture(t)
	ctx := t.Context()
	open := func() (RelayTurn, string, error) {
		return s.OpenRelayTurn(ctx, 1, target.ID, target.Revision, o, "original", time.Now().Add(time.Minute))
	}
	previous := o.ScopeID
	o.ScopeID = target.GroupID
	_, _, err := open()
	require.ErrorIs(t, err, ErrRelayDenied)
	o.ScopeID = previous
	f.denied = o.UserID
	_, _, err = open()
	require.ErrorIs(t, err, ErrRelayDenied)
	require.Zero(t, f.checked)
	f.denied = ""
	f.wrongGroup = true
	_, _, err = open()
	require.ErrorIs(t, err, ErrRelayDenied)
	var count int64
	require.NoError(t, s.db.Model(&RelayTurn{}).Count(&count).Error)
	require.Zero(t, count)
	f.revoke = true
	_, _, err = open()
	require.ErrorIs(t, err, ErrRelayRevoked)
	updated, err := s.Target(ctx, 1, target.ID)
	require.NoError(t, err)
	require.False(t, updated.Enabled)
	require.Equal(t, 1, f.checked)
}
