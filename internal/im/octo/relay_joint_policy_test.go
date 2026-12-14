package octo

import (
	"context"
	"testing"
	"time"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
)

func TestRelayJointPolicyAndEvidence(t *testing.T) {
	f := newRelayFlow(t)
	f.activate(t, "Example", "expert_bot")
	f.activate(t, "Sample", "second_bot")
	observe := observeExpert(t, f, false)
	const question = "Example 如何配置；Sample 如何使用"
	off := f.question(t, "45", "alice", question)
	off.AgentPolicy = &types.CollaborationConfig{Mode: types.CollaborationModeOff}
	handled, err := f.run(t, off)
	require.NoError(t, err)
	require.False(t, handled)
	refuse := f.question(t, "43", "alice", "不要使用多智能体，"+question)
	require.Equal(t, types.CollaborationModeOff, refuse.JointPolicy().Mode)
	_, _ = f.run(t, refuse)
	require.Empty(t, observe())

	expired := f.question(t, "44", "alice", question)
	expired.AgentPolicy = &types.CollaborationConfig{Mode: types.CollaborationModeAuto, MaxConcurrency: 1, TimeoutSeconds: 10}
	require.NoError(t, f.a.inboxQuery(t.Context(), expired.Message.MessageID).Model(&Inbox{}).Update("created_at", time.Now().Add(-12*time.Second)).Error)
	handled, err = f.run(t, expired)
	require.True(t, handled)
	require.ErrorIs(t, err, context.DeadlineExceeded)
	require.Empty(t, observe())

	in := f.question(t, "42", "alice", question)
	in.AgentPolicy = expired.AgentPolicy
	require.Equal(t, 1, in.JointPolicy().MaxConcurrency)
	in.Local = func(context.Context) (string, error) { return "本地参考：仅适用于旧版本", nil }
	handled, err = f.run(t, in)
	require.NoError(t, err)
	require.True(t, handled)
	sent := observe()
	require.Len(t, sent, 3)
	for _, outbound := range sent[:2] {
		require.NotContains(t, outbound, "旧版本")
	}
	require.Contains(t, sent[2], "仅适用于旧版本")
	require.Contains(t, sent[2], "冲突")
	require.Contains(t, sent[2], "第二份资料")
	_, _ = f.run(t, in)
	require.Equal(t, sent, observe())
}
