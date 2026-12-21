package service

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/Tencent/WeKnora/internal/agent"
	"github.com/Tencent/WeKnora/internal/agent/collaboration"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
)

func TestChannelWaitResumeOnlyReplaysFinalReadOnlyWait(t *testing.T) {
	for _, tc := range []struct {
		name, tool, args  string
		trailing, allowed bool
	}{
		{"legacy", "wait_agent", `{"timeout_ms":1000}`, false, true},
		{"unified", "delegate_agent", `{"action":"wait"}`, false, true},
		{"bounded", "delegate_agent", `{"timeout_ms":1700,"action":"wait"}`, false, true},
		{"expired bound", "delegate_agent", `{"action":"wait","timeout_ms":999}`, false, false},
		{"duplicate action", "delegate_agent", `{"action":"assign","action":"wait"}`, false, false},
		{"duplicate timeout", "delegate_agent", `{"action":"wait","timeout_ms":1000,"timeout_ms":2000}`, false, false},
		{"send", "delegate_agent", `{"action":"send_message","target":"internal:review","message":"go"}`, false, false},
		{"extra field", "delegate_agent", `{"action":"wait","assignments":[]}`, false, false},
		{"pending write", "delegate_agent", `{"action":"wait"}`, true, false},
		{"other tool", "spawn_agent", `{}`, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newChannelTestTurn(t)
			ctx := WithChannelCheckpoint(f.ctx, "receipt", func(context.Context, string) error { return nil })
			r := f.service.Runtime
			b, err := r.AcquireRecoverableParent(ctx, f.scope, strings.Repeat("a", 64))
			require.NoError(t, err)
			require.NoError(t, r.ConfigureLocal(ctx, f.scope, b.ParentOwner, nil))
			req := &types.QARequest{
				Session:            &types.Session{ID: f.scope.SessionID, TenantID: f.scope.TenantID},
				AssistantMessageID: f.scope.ID, UserMessageID: "user-message", Query: "compare two reports",
				CustomAgent:      &types.CustomAgent{ID: "a", TenantID: f.scope.TenantID},
				KnowledgeBaseIDs: []string{"kb"},
			}
			request, err := json.Marshal(types.ResumableAgentRequest{
				AgentID: req.CustomAgent.ID, AgentTenantID: f.scope.TenantID, Query: req.Query,
				UserMessageID: req.UserMessageID, KnowledgeBaseIDs: req.KnowledgeBaseIDs,
			})
			require.NoError(t, err)
			pending := agent.PendingRound{
				BlockedIndex: 1, Step: types.AgentStep{ToolCalls: []types.ToolCall{{ID: "first", Name: "read_file"}}},
				Calls: []agent.PendingCall{{ID: "first", Name: "read_file", Arguments: `{}`}, {ID: "pending", Name: tc.tool, Arguments: tc.args}},
			}
			if tc.trailing {
				pending.Calls = append(pending.Calls, agent.PendingCall{ID: "later", Name: "spawn_agent", Arguments: `{}`})
			}
			raw, err := json.Marshal(agent.RunSnapshot{
				Version: agent.RunSnapshotVersion, CollaborationWait: true, Query: req.Query, Request: request, PendingRound: pending,
			})
			require.NoError(t, err)
			require.NoError(t, b.SaveWait(ctx, raw, time.Now().Add(time.Minute)))
			_, err = ChannelWaitResume(ctx, f.service.db, req)
			require.ErrorIs(t, err, collaboration.ErrConflict, "the original owner's live lease wins")
			require.NoError(t, r.Store.Change(ctx, f.scope, func(g *collaboration.Group) error {
				g.ParentLease = time.Now().Add(-time.Second)
				return nil
			}))
			resumed, err := ChannelWaitResume(ctx, f.service.db, req)
			if !tc.allowed {
				require.ErrorIs(t, err, collaboration.ErrScope)
				require.Nil(t, req.Resume)
				require.Empty(t, channelCheckpointFrom(resumed).saved)
				return
			}
			require.NoError(t, err)
			require.NotNil(t, req.Resume)
			require.Equal(t, raw, req.Resume.Snapshot)
			require.Equal(t, raw, channelCheckpointFrom(resumed).saved)
		})
	}
}
