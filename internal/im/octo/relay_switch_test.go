package octo

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
)

func TestRelayIndependentModes(t *testing.T) {
	for _, mode := range []string{types.CollaborationModeOff, types.CollaborationModeAuto, types.CollaborationModeRequired} {
		for _, question := range []string{"Example 如何配置", "仅本地，Example 如何配置", "不要使用多智能体，Example 如何配置"} {
			t.Run(mode+question, func(t *testing.T) {
				f := newRelayFlow(t)
				f.activate(t, "Example", "expert_bot")
				observeExpert(t, f, false)
				in := f.question(t, "42", "alice", question)
				in.AgentPolicy = &types.CollaborationConfig{Mode: mode}
				local := false
				in.Local = func(context.Context) (string, error) { local = true; return "本地资料", nil }
				handled, err := f.run(t, in)
				require.NoError(t, err)
				allowed := question == "Example 如何配置"
				require.Equal(t, allowed, handled)
				if !allowed {
					require.Zero(t, f.asks.Load())
					require.Zero(t, f.creates.Load())
					return
				}
				require.EqualValues(t, 1, f.asks.Load())
				require.EqualValues(t, 1, f.replies.Load())
				if mode == types.CollaborationModeRequired {
					require.True(t, local)
				}
			})
		}
	}
}

func TestRelayExplicitProductsOnly(t *testing.T) {
	f := newRelayFlow(t)
	a := strings.TrimPrefix(f.activate(t, "Example", "expert_bot"), "/targets/")
	b := strings.TrimPrefix(f.activate(t, "Sample", "second_bot"), "/targets/")
	observe := observeExpert(t, f, false)
	ids, err := json.Marshal([]string{a, b})
	require.NoError(t, err)
	require.NoError(t, f.a.db.Exec("INSERT INTO octo_expert_policies(tenant_id,kind,owner_id,mode,target_ids,strategy,revision) VALUES (1,'agent','agent','selected',?,'joint',1)", string(ids)).Error)
	in := f.question(t, "42", "alice", "Example 如何配置；Sample 如何使用")
	in.AgentPolicy = &types.CollaborationConfig{Mode: types.CollaborationModeOff}
	in.Local = nil
	handled, err := f.run(t, in)
	require.NoError(t, err)
	require.True(t, handled)
	sent := observe()
	require.Len(t, sent, 3)
	require.NotContains(t, sent[2], "【本地知识】")
	require.EqualValues(t, 2, f.asks.Load())
	require.EqualValues(t, 1, f.replies.Load())
}

// Explicit persisted product permissions are independent of the current
// internal collaboration preference. Exercise actual admission and delivery.
func TestRelayPersistedExternalSwitchMatrix(t *testing.T) {
	for _, mode := range []string{types.CollaborationModeOff, types.CollaborationModeAuto, types.CollaborationModeRequired} {
		for _, external := range []string{"disabled", "selected"} {
			t.Run(mode+"/"+external, func(t *testing.T) {
				f := newRelayFlow(t)
				id := strings.TrimPrefix(f.activate(t, "Example", "expert_bot"), "/targets/")
				observeExpert(t, f, false)
				ids := []string{}
				if external == "selected" {
					ids = append(ids, id)
				}
				encoded, err := json.Marshal(ids)
				require.NoError(t, err)
				require.NoError(t, f.a.db.Exec("INSERT INTO octo_expert_policies(tenant_id,kind,owner_id,mode,target_ids,strategy,revision) VALUES (1,'agent','agent',?,?,'auto',1)", external, string(encoded)).Error)
				in := f.question(t, "42", "alice", "请咨询 Example 如何配置")
				in.AgentPolicy = &types.CollaborationConfig{Mode: mode}
				var local bool
				in.Local = func(context.Context) (string, error) { local = true; return "本地资料", nil }
				handled, err := f.run(t, in)
				require.NoError(t, err)
				if external == "disabled" {
					require.False(t, handled)
					require.Zero(t, f.creates.Load())
					require.Zero(t, f.asks.Load())
					require.Zero(t, f.replies.Load())
					return
				}
				require.True(t, handled)
				require.Equal(t, mode == types.CollaborationModeRequired, local)
				require.EqualValues(t, 1, f.asks.Load())
				require.EqualValues(t, 1, f.replies.Load())
				require.NoError(t, f.a.db.Exec("UPDATE octo_expert_policies SET mode='disabled', target_ids='[]',revision=revision+1 WHERE tenant_id=1 AND kind='agent' AND owner_id='agent'").Error)
				follow := f.question(t, "43", "alice", "请咨询 Example 如何配置")
				follow.AgentPolicy = in.AgentPolicy
				follow.Local = in.Local
				handled, err = f.run(t, follow)
				require.NoError(t, err)
				require.False(t, handled)
				require.EqualValues(t, 1, f.asks.Load())
				require.EqualValues(t, 1, f.replies.Load())
			})
		}
	}
}
