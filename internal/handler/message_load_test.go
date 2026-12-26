package handler

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/Tencent/WeKnora/internal/agent/operations"
	"github.com/Tencent/WeKnora/internal/middleware"
	"github.com/Tencent/WeKnora/internal/types"
)

func makeSyntheticLargeSessionMessages(count int) []*types.Message {
	base := time.Date(2026, 10, 15, 8, 0, 0, 0, time.UTC)
	largeContent := strings.Repeat("长文本内容", 35*1024) // >175 KB UTF-8 per message
	largeStep := strings.Repeat("step-output-", 4*1024)
	largeRef := strings.Repeat("ref-chunk-", 4*1024)

	msgs := make([]*types.Message, 0, count)
	for i := 0; i < count; i++ {
		msgs = append(msgs, &types.Message{
			ID:        fmt.Sprintf("msg-%03d", i),
			SessionID: "sess-large",
			RequestID: fmt.Sprintf("req-%03d", i),
			Role:      "assistant",
			Content:   fmt.Sprintf("[%03d] %s", i, largeContent),
			AgentSteps: types.AgentSteps{
				{
					Thought: largeStep,
					ToolCalls: []types.ToolCall{
						{
							ID:   "tc-1",
							Name: "search_knowledge",
							Result: &types.ToolResult{
								Success: true,
								Output:  largeStep,
							},
						},
					},
				},
			},
			KnowledgeReferences: types.References{
				{
					ID:      "chunk-1",
					Content: largeRef,
				},
			},
			CreatedAt: base.Add(time.Duration(i) * time.Minute),
			UpdatedAt: base.Add(time.Duration(i) * time.Minute),
		})
	}
	return msgs
}

func newMessageLoadTestRouter(svc *stubMessageService) *gin.Engine {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.Use(middleware.ErrorHandler())
	h := &MessageHandler{MessageService: svc}
	r.GET("/api/v1/messages/:session_id/load", h.LoadMessages)
	return r
}

func TestLoadMessagesAgentProjectionGQ24(t *testing.T) {
	allMsgs := makeSyntheticLargeSessionMessages(25)

	var capturedLimit int
	svc := &stubMessageService{
		getRecent: func(_ context.Context, _ string, limit int) ([]*types.Message, error) {
			capturedLimit = limit
			if limit >= len(allMsgs) {
				return allMsgs, nil
			}
			return allMsgs[len(allMsgs)-limit:], nil
		},
		getBeforeTime: func(_ context.Context, _ string, before time.Time, limit int) ([]*types.Message, error) {
			capturedLimit = limit
			var matched []*types.Message
			for _, m := range allMsgs {
				if m.CreatedAt.Before(before) {
					matched = append(matched, m)
				}
			}
			if len(matched) > limit {
				matched = matched[len(matched)-limit:]
			}
			return matched, nil
		},
	}
	router := newMessageLoadTestRouter(svc)

	// 1. Direct non-agent Web UI call preserves full fields and requested limit > 20.
	wDirect := httptest.NewRecorder()
	router.ServeHTTP(wDirect, httptest.NewRequest(
		http.MethodGet, "/api/v1/messages/sess-large/load?limit=25", nil,
	))
	require.Equal(t, http.StatusOK, wDirect.Code)
	assert.Equal(t, 25, capturedLimit)
	require.Greater(t, wDirect.Body.Len(), 2<<20, "direct unprojected response should exceed 2 MiB")

	var directResp struct {
		Success bool             `json:"success"`
		Data    []*types.Message `json:"data"`
	}
	require.NoError(t, json.Unmarshal(wDirect.Body.Bytes(), &directResp))
	require.Len(t, directResp.Data, 25)
	assert.NotEmpty(t, directResp.Data[0].AgentSteps)
	assert.NotEmpty(t, directResp.Data[0].KnowledgeReferences)
	assert.NotContains(t, directResp.Data[0].Content, "...[truncated]")
	assert.Equal(t, allMsgs[0].Content, directResp.Data[0].Content)

	// 2. Agent call (recent branch) caps limit <= 20, strips heavy fields, truncates content, keeps cursor.
	wAgent := httptest.NewRecorder()
	reqAgent := httptest.NewRequest(http.MethodGet, "/api/v1/messages/sess-large/load?limit=100", nil)
	reqAgent = reqAgent.WithContext(types.WithAuditAgentAction(reqAgent.Context(), types.AuditAgentAction{
		Operation: "message.list",
	}))
	router.ServeHTTP(wAgent, reqAgent)
	require.Equal(t, http.StatusOK, wAgent.Code)
	assert.Equal(t, 20, capturedLimit)
	require.Less(t, wAgent.Body.Len(), 1<<20, "agent response must stay well below 1 MiB")

	var agentResp struct {
		Success bool             `json:"success"`
		Data    []*types.Message `json:"data"`
	}
	require.NoError(t, json.Unmarshal(wAgent.Body.Bytes(), &agentResp))
	require.Len(t, agentResp.Data, 20)
	for i, msg := range agentResp.Data {
		expectedIdx := 5 + i
		assert.Nil(t, msg.AgentSteps)
		assert.Nil(t, msg.KnowledgeReferences)
		assert.Contains(t, msg.Content, "...[truncated]")
		assert.True(t, msg.CreatedAt.Equal(allMsgs[expectedIdx].CreatedAt), "created_at cursor must stay intact")
	}

	// Ensure original in-memory slice was never mutated by agent projection.
	assert.NotEmpty(t, allMsgs[5].AgentSteps)
	assert.NotEmpty(t, allMsgs[5].KnowledgeReferences)
	assert.NotContains(t, allMsgs[5].Content, "...[truncated]")

	// 3. Agent call (before_time branch) also caps limit <= 20, strips heavy fields, and truncates content.
	cursor := agentResp.Data[0].CreatedAt.Format(time.RFC3339Nano)
	wBefore := httptest.NewRecorder()
	reqBefore := httptest.NewRequest(
		http.MethodGet,
		"/api/v1/messages/sess-large/load?limit=50&before_time="+cursor,
		nil,
	)
	reqBefore = reqBefore.WithContext(types.WithAuditAgentAction(reqBefore.Context(), types.AuditAgentAction{
		Operation: "message.list",
	}))
	router.ServeHTTP(wBefore, reqBefore)
	require.Equal(t, http.StatusOK, wBefore.Code)
	assert.Equal(t, 20, capturedLimit)
	require.Less(t, wBefore.Body.Len(), 1<<20)

	var beforeResp struct {
		Success bool             `json:"success"`
		Data    []*types.Message `json:"data"`
	}
	require.NoError(t, json.Unmarshal(wBefore.Body.Bytes(), &beforeResp))
	require.Len(t, beforeResp.Data, 5)
	assert.Nil(t, beforeResp.Data[0].AgentSteps)
	assert.Nil(t, beforeResp.Data[0].KnowledgeReferences)
	assert.Contains(t, beforeResp.Data[0].Content, "...[truncated]")
	assert.True(t, beforeResp.Data[0].CreatedAt.Equal(allMsgs[0].CreatedAt))
}

func TestLoadMessagesRunOperationDispatchGQ24(t *testing.T) {
	allMsgs := makeSyntheticLargeSessionMessages(25)
	svc := &stubMessageService{
		getRecent: func(_ context.Context, _ string, limit int) ([]*types.Message, error) {
			if limit >= len(allMsgs) {
				return allMsgs, nil
			}
			return allMsgs[len(allMsgs)-limit:], nil
		},
		getBeforeTime: func(_ context.Context, _ string, before time.Time, limit int) ([]*types.Message, error) {
			var matched []*types.Message
			for _, m := range allMsgs {
				if m.CreatedAt.Before(before) {
					matched = append(matched, m)
				}
			}
			if len(matched) > limit {
				matched = matched[len(matched)-limit:]
			}
			return matched, nil
		},
	}

	dispatcher := operations.NewHandlerDispatcher()
	dispatcher.Bind(newMessageLoadTestRouter(svc))

	op, ok := operations.Builtin().Get("message.list")
	require.True(t, ok)

	call, err := op.Build(map[string]json.RawMessage{
		"session_id": json.RawMessage(`"sess-large"`),
		"limit":      json.RawMessage(`20`),
	})
	require.NoError(t, err)

	identity := operations.Identity{
		UserID:   "u1",
		TenantID: 7,
		Agent:    types.AuditAgentAction{AgentID: types.BuiltinWeKnoraAssistantID, Operation: "message.list"},
	}

	resp, err := dispatcher.Dispatch(context.Background(), identity, call)
	require.NoError(t, err, "bounded message.list must not trigger ErrResponseTooLarge")
	require.Equal(t, http.StatusOK, resp.Status)
	require.Less(t, len(resp.Body), 2<<20)

	projected, err := op.Project(resp.Body)
	require.NoError(t, err)
	rows, ok := projected.Data.([]any)
	require.True(t, ok)
	require.Len(t, rows, 20)

	firstRow := rows[0].(map[string]any)
	cursor, ok := firstRow["created_at"].(string)
	require.True(t, ok)
	require.NotEmpty(t, cursor)

	// Paginate older messages using the returned created_at cursor.
	callOlder, err := op.Build(map[string]json.RawMessage{
		"session_id":  json.RawMessage(`"sess-large"`),
		"limit":       json.RawMessage(`20`),
		"before_time": json.RawMessage(fmt.Sprintf("%q", cursor)),
	})
	require.NoError(t, err)

	respOlder, err := dispatcher.Dispatch(context.Background(), identity, callOlder)
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, respOlder.Status)

	projectedOlder, err := op.Project(respOlder.Body)
	require.NoError(t, err)
	olderRows := projectedOlder.Data.([]any)
	require.Len(t, olderRows, 5)
	assert.Equal(t, "msg-000", olderRows[0].(map[string]any)["message_id"])
}
