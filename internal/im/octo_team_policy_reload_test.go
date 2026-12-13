package im

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestOctoTeamHotSaveAndPlan(t *testing.T) {
	db := newLifecycleTestDB(t)
	channel, msg, agent := octoTeamFixture()
	channel.ID, channel.Mode, channel.SessionMode = "team-channel", "websocket", "user"
	require.NoError(t, db.Create(channel).Error)
	counters := &lifecycleFactoryCounters{}
	svc := newLifecycleTestService(db, nil, "octo-team-test")
	svc.RegisterAdapterFactory("octo", counters.factory())
	t.Cleanup(svc.Stop)
	require.NoError(t, svc.StartChannel(channel))

	load := func() *IMChannel {
		t.Helper()
		fresh, err := svc.GetChannelByIDAndTenant(channel.ID, channel.TenantID)
		require.NoError(t, err)
		return fresh
	}
	original := load()
	save := func(raw string) *IMChannel {
		t.Helper()
		current := load()
		next := *current
		next.Credentials = Credentials(raw)
		require.NoError(t, PrepareOctoTeamSave(current, &next))
		require.NoError(t, svc.PrepareOctoPrivateSave(context.Background(), current, &next, ""))
		require.NoError(t, svc.UpdateChannel(&next))
		svc.reloadChannelFromDB(channel.ID, "test team policy changed")
		require.EqualValues(t, 1, counters.starts.Load())
		require.Zero(t, counters.stops.Load())
		fresh := load()
		require.True(t, original.sameRuntimeIdentity(fresh))
		return fresh
	}

	msg.Content = "请用三个智能体分别调查"
	kbs := []string{"kb"}
	defaultPlan := octoPlanForTest(original, msg, agent, kbs)
	require.NotNil(t, defaultPlan)
	require.Equal(t, 4, defaultPlan.MaxConcurrency)
	off := save(`{"collaboration":{"mode":"off","show_names":false}}`)
	require.Nil(t, octoPlanForTest(off, msg, agent, kbs))

	enabled := save(`{"collaboration":{"mode":"required","max_concurrency":1,"timeout_seconds":40}}`)
	require.False(t, OctoTeamPolicyFor(enabled).ShowNames)
	limited := octoPlanForTest(enabled, msg, agent, kbs)
	require.NotNil(t, limited)
	require.Len(t, limited.Members, 3)
	require.Equal(t, 1, limited.MaxConcurrency)
	require.Equal(t, 40, limited.TimeoutSeconds)
	// Policy-only changes must not invalidate an authorized user's history.
	scope := &ExecutionScope{KnowledgeBaseIDs: kbs, Revision: "r1"}
	before := ExecutionScopeFingerprint(scope)
	team := OctoTeamPolicyFor(enabled)
	scope.TeamPolicy = &team
	require.Equal(t, before, ExecutionScopeFingerprint(scope))
	scope.KnowledgeBaseIDs = []string{"other"}
	require.NotEqual(t, before, ExecutionScopeFingerprint(scope))
	require.ErrorIs(t, svc.UpdateChannel(original), ErrOctoPrivatePreview)
}
