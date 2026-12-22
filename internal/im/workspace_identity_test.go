package im

import (
	"testing"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
)

func TestWorkspaceIdentityAdmission(t *testing.T) {
	agent := &types.CustomAgent{ID: "assistant", TenantID: 7, Config: types.CustomAgentConfig{SandboxConfigID: "cfg"}}
	scope := &ExecutionScope{AllowFileDelivery: true, AllowSandboxShell: true, Revision: "membership-v1"}
	b := &octoExecutionBinding{
		tenantID: 7, channelID: "connection", accountID: "bot", sessionID: "session", agentID: "assistant", mappingID: "mapping", scopeID: "scope",
		msg: IncomingMessage{ChatType: ChatTypeGroup, Platform: platformOcto, UserID: "employee", Extra: map[string]string{"octo_group_id": "group", "octo_subarea_id": "thread"}},
	}
	bind := func() (types.IMWorkspaceIdentity, bool) {
		return types.IMWorkspaceIdentityFromContext(withBoundIMSandboxGrant(t.Context(), b, agent, scope))
	}
	_, ok := bind()
	require.False(t, ok)
	b.msg.octoIdentity = []byte("{}")
	b.msg.octoIdentityGeneration = "first"
	actor, ok := bind()
	require.True(t, ok)
	require.Equal(t, "subchannel", actor.ConversationKind)
	require.Equal(t, "thread", actor.SubchannelID)
	require.Equal(t, "mapping", actor.MappingID)
	b.msg.ChatType = ChatTypeDirect
	_, ok = bind()
	require.False(t, ok)
	b.msg.Extra = nil
	actor, ok = bind()
	require.True(t, ok)
	require.Equal(t, "employee", actor.ConversationID)
	require.Equal(t, "private", actor.ConversationKind)
}
