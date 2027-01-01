package im

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
)

type stubScopedSearchAdapter struct {
	lifecycleTestAdapter
	scope *ExecutionScope
	tool  types.Tool
}

func (a *stubScopedSearchAdapter) AuthorizeExecution(context.Context, *IMChannel, *IncomingMessage) (*ExecutionScope, error) {
	if a.scope == nil {
		return nil, ErrScopeDenied
	}
	return a.scope, nil
}

func (a *stubScopedSearchAdapter) ScopedMessageSearchTool(caller *IncomingMessage) types.Tool {
	if caller == nil {
		return nil
	}
	return a.tool
}

type stubMessageSearchTool struct {
	called int
}

func (t *stubMessageSearchTool) Name() string        { return "octo_message_search" }
func (t *stubMessageSearchTool) Description() string { return "stub search" }
func (t *stubMessageSearchTool) Parameters() json.RawMessage {
	return json.RawMessage(`{"type":"object"}`)
}

func (t *stubMessageSearchTool) Execute(context.Context, json.RawMessage) (*types.ToolResult, error) {
	t.called++
	return &types.ToolResult{
		Success: true,
		Output:  `{"scope_channel_id":"group_alpha","scope_channel_type":2,"items":[{"message_id":"2098355867442221056","text":"历史记录"}],"complete":true}`,
		Data: map[string]any{
			"scope_channel_id":   "group_alpha",
			"scope_channel_type": 2,
			"complete":           true,
		},
	}, nil
}

func TestOctoMessageSearchWiredOnDemandAndNeverTriggersProjectSourceProofFalseRevoke(t *testing.T) {
	t.Parallel()

	searchTool := &stubMessageSearchTool{}
	scope := &ExecutionScope{
		AccountID:         "acc-1",
		ScopeID:           "scope-1",
		Revision:          "rev-1",
		KnowledgeBaseIDs:  []string{"kb-1"},
		AllowFileDelivery: true,
		AllowProject:      true,
	}
	adapter := &stubScopedSearchAdapter{scope: scope, tool: searchTool}
	svc := &Service{}

	msg := &IncomingMessage{
		Platform:    "octo",
		UserID:      "user-1",
		ChatType:    ChatTypeGroup,
		ChatID:      "group_alpha",
		MessageID:   "octo:bot:999",
		Content:     "请查一下本群上周发过的报告并生成汇总文件",
		MessageType: MessageTypeText,
		Extra: map[string]string{
			"octo_group_id":     "group_alpha",
			"octo_channel_id":   "group_alpha",
			"octo_channel_type": "2",
		},
	}
	req := &qaRequest{
		msg:       msg,
		adapter:   adapter,
		channel:   &IMChannel{ID: "ch-1", TenantID: 1, Platform: "octo", Enabled: true},
		channelID: "ch-1",
		scope:     scope,
		session:   &types.Session{ID: "sess-1", TenantID: 1},
		agent:     &types.CustomAgent{ID: "agent-1", TenantID: 1},
	}

	// 1. Authorized Octo turn registers octo_message_search as a turn-scoped tool
	// without injecting any chat history into QuotedContext.
	turnCtx := svc.businessContext(context.Background(), req, scope)
	turnTools := types.IMTurnToolsFromContext(turnCtx)
	require.Len(t, turnTools, 1)
	require.Equal(t, "octo_message_search", turnTools[0].Name())
	qaReq := &types.QARequest{}
	addExecutionContext(turnCtx, qaReq)
	require.Empty(t, qaReq.QuotedContext, "octo_message_search must be on-demand only and never auto-inject chat history")

	// 2. Non-Octo channel MUST NOT receive octo_message_search.
	feishuReq := *req
	feishuReq.channel = &IMChannel{ID: "ch-2", TenantID: 1, Platform: "feishu", Enabled: true}
	require.Empty(t, types.IMTurnToolsFromContext(svc.businessContext(context.Background(), &feishuReq, scope)))

	// 3. Invalid/revoked scope MUST NOT receive octo_message_search.
	invalidScope := &ExecutionScope{AccountID: "acc-1", ScopeID: "scope-1"}
	require.Empty(t, types.IMTurnToolsFromContext(svc.businessContext(context.Background(), req, invalidScope)))

	// 4. Anti-false-revoke regression: calling octo_message_search alongside
	// workspace/multi-agent KB retrieval MUST NOT poison ProjectSourceProof or
	// trigger scope_revoked when validating project commit sources.
	res, err := turnTools[0].Execute(turnCtx, json.RawMessage(`{"action":"messages","query":"报告"}`))
	require.NoError(t, err)
	require.True(t, res.Success)
	require.Nil(t, res.SourceProof, "octo_message_search must not emit fake KB SourceProof records")
	require.Equal(t, 1, searchTool.called)

	// Simulate runtime ProjectSourceProof collected in a workspace + multi-agent turn
	// where octo_message_search was invoked alongside authorized KB retrieval.
	kbSource := types.ResumeSource{
		Kind:             types.ResumeSourceKindDocument,
		KnowledgeBaseID:  "kb-1",
		KnowledgeID:      "doc-1",
		DocumentRevision: "v1",
		ContentRevision:  1,
		Digest:           "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef",
	}
	projectProof := &types.ResultSourceProof{
		Version:   types.ResultSourceProofVersion,
		Complete:  true,
		Authority: types.SourceProofAuthorityRuntime,
		Sources:   []types.ResumeSource{kbSource},
	}

	proofState := &imSourceProof{}
	proofState.recordProjectProof(projectProof)
	turnCtx = withIMTurnState(turnCtx, func(st *imTurnState) {
		st.sourceProof = proofState
		st.artifactTurn = &imArtifactTurn{req: req}
	})

	assistantMsg := &types.Message{
		ID:   "msg-1",
		Role: "assistant",
		ExecutionContext: types.MessageExecutionContext{
			ResultSourceProof: &types.ResultSourceProof{
				Version:   types.ResultSourceProofVersion,
				Complete:  false, // even if strict child/tool proof had Complete=false
				Authority: types.SourceProofAuthorityRuntime,
				Sources:   []types.ResumeSource{kbSource},
			},
		},
	}
	sources, err := imProjectResumeSourcesForTurn(turnCtx, assistantMsg)
	require.NoError(t, err, "octo_message_search combined with workspace/multi-agent must never trigger ProjectSourceProof/scope_revoked")
	require.Len(t, sources, 1)
	require.Equal(t, "kb-1", sources[0].KnowledgeBaseID)
	require.Equal(t, "doc-1", sources[0].KnowledgeID)
}
