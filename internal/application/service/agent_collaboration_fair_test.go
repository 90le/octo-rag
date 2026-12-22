package service

import (
	"context"
	"testing"
	"time"

	"github.com/Tencent/WeKnora/internal/agent/collaboration"
	"github.com/Tencent/WeKnora/internal/types"

	"github.com/stretchr/testify/require"
)

func TestChannelWorkerContextYieldsSingleSlot(t *testing.T) {
	f := newChannelTestTurn(t)
	f.cfg.Collaboration.MaxConcurrency = 1
	turn := f.attach(t)
	r := f.service.Runtime
	r.MaxRunning = 1
	other := collaboration.Scope{TenantID: 8, UserID: "peer", SessionID: "other", ID: "other-group"}
	ctx, stop := context.WithCancel(context.WithValue(f.ctx, channelTestSecret{}, "private"))
	defer stop()
	require.NoError(t, r.Store.Ensure(ctx, other))
	_, err := r.Spawn(ctx, other, "peer", "peer", "", "", "other work")
	require.NoError(t, err)
	cooling := make(chan context.Context, 1)
	advanced := make(chan struct{}, 1)
	resumed := make(chan error, 1)
	r.Run = func(call context.Context, w collaboration.Work) (collaboration.Result, error) {
		if w.Scope == other {
			advanced <- struct{}{}
			return collaboration.Result{Answer: "done"}, nil
		}
		b := &collaboration.Binding{Runtime: r, Scope: w.Scope, Child: &w}
		worker, cancel := turn.workerContext(call, b, nil)
		defer cancel()
		cooling <- worker
		err := collaboration.WaitProviderRetry(worker, 3*time.Second)
		resumed <- err
		return collaboration.Result{Answer: "done"}, err
	}
	r.TickLocal(ctx, f.scope)
	select {
	case worker := <-cooling:
		require.Nil(t, worker.Value(channelTestSecret{}))
		require.Nil(t, types.ChannelCollaborationFromContext(worker))
	case <-time.After(3 * time.Second):
		t.Fatal("no IM worker entered")
	}
	require.Eventually(t, func() bool {
		r.Tick(ctx)
		return len(advanced) > 0
	}, 2*time.Second, 20*time.Millisecond, "the peer must run before the IM cooldown ends")
	require.Empty(t, resumed)
	select {
	case err := <-resumed:
		require.NoError(t, err)
	case <-time.After(5 * time.Second):
		t.Fatal("IM permit was not returned")
	}
	require.Eventually(t, func() bool {
		g, err := r.Store.Read(ctx, f.scope)
		return err == nil && g.Members[0].Runs[0].State == "succeeded"
	}, 3*time.Second, 10*time.Millisecond)
}

func TestFairActorUsesAdmittedChannelIdentity(t *testing.T) {
	f := newChannelTestTurn(t)
	turn := f.attach(t)
	actor := f.service.Runtime.SchedulingUser
	require.NotEmpty(t, actor(f.scope))
	require.NotContains(t, actor(f.scope), turn.principal.ID)
	other := f.scope
	other.ID, other.UserID = "next", "imc:distinct"
	require.Empty(t, actor(other))
	f.service.channelTurns.Store(other, turn)
	defer f.service.channelTurns.Delete(other)
	require.Equal(t, actor(f.scope), actor(other))
}
