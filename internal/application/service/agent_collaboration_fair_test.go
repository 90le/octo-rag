package service

import (
	"testing"

	"github.com/stretchr/testify/require"
)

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
