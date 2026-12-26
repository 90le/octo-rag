package im

import (
	"context"
	"testing"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
)

func TestOctoExecutionAdapterIdentitySnapshot(t *testing.T) {
	ch := &IMChannel{Platform: "octo", Credentials: Credentials("{\"account_id\":\"one\"}"), OwnerIdentityGeneration: "g1"}
	msg := &IncomingMessage{Platform: platformOcto}
	ch.snapshotAdapterIdentity(msg)
	copy(ch.Credentials, "{\"account_id\":\"two\"}")
	ch.OwnerIdentityGeneration = "g2"
	scope := &ExecutionScope{SenderName: "sender"}
	require.NoError(t, ch.applyExecutionScope(msg, scope))
	require.Same(t, scope, msg.executionScope)
	require.Equal(t, "sender", msg.UserName)
	require.True(t, msg.hasOctoIdentity())
	require.JSONEq(t, "{\"account_id\":\"one\"}", string(msg.octoIdentity))
	require.Equal(t, "g1", msg.octoIdentityGeneration)

	direct := &IncomingMessage{Platform: platformOcto}
	require.NoError(t, ch.applyExecutionScope(direct, scope))
	require.Equal(t, "g2", direct.octoIdentityGeneration)
	require.Equal(t, []byte(ch.Credentials), direct.octoIdentity)
	previous := *ch
	previous.OwnerIdentityGeneration = "g1"
	require.False(t, sameChannelRuntimeConfig(&previous, ch))
	ch.SessionMode = string(SessionModeThread)
	require.Error(t, ch.applyExecutionScope(direct, scope))
	require.False(t, ch.shouldNotifyQueue())

	other := &IMChannel{Platform: string(PlatformFeishu), SessionMode: string(SessionModeThread)}
	foreign := &IncomingMessage{Platform: PlatformFeishu}
	require.NoError(t, other.applyExecutionScope(foreign, nil))
	require.Nil(t, foreign.octoIdentity)
	require.True(t, other.shouldNotifyQueue())
}

func TestOctoExecutionSessionTurnLockPolicy(t *testing.T) {
	req := &qaRequest{channel: &IMChannel{Platform: "octo"}, session: &types.Session{}}
	require.False(t, req.needsSessionTurnLock())
	req.scope = &ExecutionScope{AllowGeneratedFiles: true}
	require.False(t, req.needsSessionTurnLock())
	for _, scope := range []*ExecutionScope{
		{AllowFileDelivery: true},
		{AllowSandboxShell: true},
		{AllowSandboxSkills: true},
	} {
		req.scope = scope
		require.True(t, req.needsSessionTurnLock())
	}
	req.channel.Platform = string(PlatformSlack)
	require.False(t, req.needsSessionTurnLock())
}

func TestOctoExecutionReplyPolicy(t *testing.T) {
	msg := &IncomingMessage{Platform: platformOcto, Extra: map[string]string{"octo_addressed": "true"}}
	hint, ok := emptyIncomingMessageReply(msg)
	require.True(t, ok)
	require.Equal(t, "请补充你想问的问题，或附上图片／文件。", hint)
	msg.Extra["raw_msgtype"] = "video"
	hint, ok = emptyIncomingMessageReply(msg)
	require.True(t, ok)
	require.Contains(t, hint, "暂不支持视频消息")
	svc := &Service{}
	const claim = "已生成并发送文件"
	ctx := context.Background()
	require.Equal(t, claim, svc.finalizeIMArtifacts(ctx, nil, claim, false))
	guarded := withIMTurnState(ctx, func(s *imTurnState) {
		s.octoArtifactGuard = true
	})
	require.Contains(t, svc.finalizeIMArtifacts(guarded, nil, claim, false), "生成和发送状态未确认")
}

func TestOctoExecutionChannelSummaryRequiresAdmin(t *testing.T) {
	row := ChannelWithAgent{Platform: "octo", KnowledgeID: "kb"}
	row.attachPrivateSummary(types.TenantRoleViewer)
	require.Nil(t, row.PrivateAccess)
	row.attachPrivateSummary(types.TenantRoleAdmin)
	require.NotNil(t, row.PrivateAccess)
	require.Equal(t, 1, row.PrivateAccess.Knowledge)
	other := ChannelWithAgent{Platform: string(PlatformWeCom)}
	other.attachPrivateSummary(types.TenantRoleAdmin)
	require.Nil(t, other.PrivateAccess)
}
