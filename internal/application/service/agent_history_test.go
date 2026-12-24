package service

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	agenttools "github.com/Tencent/WeKnora/internal/agent/tools"
	"github.com/Tencent/WeKnora/internal/models/chat"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestBuildHistoricalTurnMessagesScopedIMKeepsConversationWithoutPriorTools(t *testing.T) {
	now := time.Date(2026, 9, 27, 13, 0, 0, 0, time.UTC)
	users := []*types.Message{
		{ID: "original", Content: "Octo 和 Loop 的关系？", CreatedAt: now},
		{ID: "followup", Content: "再讲细一点", CreatedAt: now.Add(time.Second)},
	}
	assistant := &types.Message{
		Content: "Loop 是 Octo 的项目协作模块。",
		AgentSteps: types.AgentSteps{{
			Thought:          "old reasoning",
			ReasoningContent: "old private reasoning",
			ToolCalls: []types.ToolCall{{
				ID: "old-call", Name: agenttools.LegacyToolKnowledgeSearch,
				Result: &types.ToolResult{Success: true, Output: "old source from previous scope"},
			}},
		}},
	}

	scoped := types.WithIMKnowledgeScope(context.Background(), []string{"kb-current"})
	got := buildHistoricalTurnMessages(scoped, users, assistant)
	require.Equal(t, []chat.Message{
		{Role: "user", Content: "Octo 和 Loop 的关系？"},
		{Role: "user", Content: "再讲细一点"},
		{Role: "assistant", Content: "Loop 是 Octo 的项目协作模块。"},
	}, got)
	for _, msg := range got {
		assert.Empty(t, msg.ToolCalls)
		assert.Empty(t, msg.ReasoningContent)
		assert.NotContains(t, msg.Content, "old source")
		assert.NotContains(t, msg.Content, "<continue_task>")
	}

	unscoped := buildHistoricalTurnMessages(context.Background(), users, assistant)
	require.Len(t, unscoped, 5)
	assert.Equal(t, "old-call", unscoped[1].ToolCalls[0].ID)
	assert.Equal(t, "old source from previous scope", unscoped[2].Content)
	assert.Equal(t, "assistant", unscoped[4].Role)
}

func TestLoadAgentHistoryScopedIMClosesEarlierFailedQuestion(t *testing.T) {
	rows := storedTurns(3)
	rows[0].Content = "What is the dashboard?"
	rows[1].Channel, rows[1].IsFallback, rows[1].Content = "im", true, "private failure"
	sealHistoryProof(rows[1])
	rows[2].Content = "Please retry the previous question"
	rows[3].Content = "Dashboard overview"
	sealHistoryProof(rows[3])
	rows[4].Content = "Which file mentions the comparison?"
	ctx := types.WithIMKnowledgeScope(context.Background(), []string{"kb-current"})
	got, _, err := LoadAgentHistory(ctx, &historyRepo{rows: rows}, "s1", unlimitedBudget, false)
	require.NoError(t, err)
	require.Len(t, got, 6)
	require.Equal(t, "assistant", got[1].Role)
	require.Equal(t, got[0].TurnID, got[1].TurnID)
	require.Contains(t, got[1].Content, "closed")
	require.NotContains(t, got[1].Content, "private failure")
	require.Equal(t, []string{rows[0].Content, rows[2].Content, rows[4].Content}, questions(got))
	require.Equal(t, "Dashboard overview", got[3].Content)
	require.Equal(t, "private failure", rows[1].Content)
}

func TestBuildHistoricalTurnMessagesScopedIMSkipsEmptyFinalAnswer(t *testing.T) {
	ctx := types.WithIMKnowledgeScope(context.Background(), []string{})
	got := buildHistoricalTurnMessages(ctx,
		[]*types.Message{{Content: "What changed?"}},
		&types.Message{Content: "<think>incomplete</think>", AgentSteps: types.AgentSteps{{Thought: "unfinished tool step"}}},
	)
	require.Equal(t, []chat.Message{
		{Role: "user", Content: "What changed?"},
		{Role: "assistant", Content: historicalClosedTurn},
	}, got)
}

func TestScopedIMHistoryKeepsQuestionWithoutStaleConfirmation(t *testing.T) {
	ctx := types.WithIMKnowledgeScope(context.Background(), []string{"kb-current"})
	user := []*types.Message{{Content: "这项资料缺口需要处理"}}
	old := &types.Message{Channel: "im", Content: "待确认。请发送 确认 OP-5972ba24-8e67-43a5-9e26-99e547d4de0f"}
	require.Equal(t, []chat.Message{
		{Role: "user", Content: user[0].Content},
		{Role: "assistant", Content: historicalClosedTurn},
	}, buildHistoricalTurnMessages(ctx, user, old))
	require.Equal(t, historicalClosedTurn, buildHistoricalTurnMessages(context.Background(), user, old)[1].Content)
}

func TestBuildHistoricalTurnMessagesScopedIMDoesNotReplayFailureAsAnswer(t *testing.T) {
	ctx := types.WithIMKnowledgeScope(context.Background(), []string{"kb-current"})
	user := []*types.Message{{Content: "How does Octo CLI work?"}}
	for _, assistant := range []*types.Message{
		{Channel: "im", Content: types.IMErrorFallback}, // legacy row
		{Channel: "im", Content: types.IMCancelledFallback},
		{Channel: "im", Content: "A future error notice", IsFallback: true},
	} {
		require.Equal(t, []chat.Message{
			{Role: "user", Content: "How does Octo CLI work?"},
			{Role: "assistant", Content: historicalClosedTurn},
		}, buildHistoricalTurnMessages(ctx, user, assistant))
	}
	require.Equal(t, []chat.Message{
		{Role: "user", Content: "How does Octo CLI work?"},
		{Role: "assistant", Content: "Install it with npm."},
	}, buildHistoricalTurnMessages(ctx, user, &types.Message{Channel: "im", Content: "Install it with npm."}))
}

func TestUserHistoryKeepsOnlyAttachmentReferences(t *testing.T) {
	msg := &types.Message{
		Content: "summarize this", RenderedContent: "old prompt",
		Images: types.MessageImages{{Caption: "old caption"}},
		Attachments: types.MessageAttachments{
			{FileName: "inline.pdf", Content: "old inline body"},
			{ID: "doc-id", FileName: "report.pdf", Content: "old body", Outline: "old outline", ContentMode: types.AttachmentContentModeFull},
		},
	}
	got := buildUserHistoryMessage(msg)
	require.Equal(t, "user", got.Role)
	require.Contains(t, got.Content, "summarize this")
	require.Contains(t, got.Content, "inline.pdf")
	require.Contains(t, got.Content, "report.pdf")
	require.Contains(t, got.Content, types.AttachmentPath("doc-id"))
	require.NotContains(t, got.Content, "old ")
	require.NotContains(t, got.Content, "doc-id")
	require.Equal(t, "old body", msg.Attachments[1].Content)
}

func TestHistoryAttachmentReadKeepsCallPairWithoutBody(t *testing.T) {
	path := types.AttachmentPath("doc")
	got := buildAgentStepMessages(types.AgentStep{ToolCalls: []types.ToolCall{{
		ID: "call", Name: agenttools.ToolReadFile, Args: map[string]interface{}{"path": path},
		Result: &types.ToolResult{Success: true, Output: "stale attachment body"},
	}}})
	require.Len(t, got, 2)
	require.Contains(t, got[0].ToolCalls[0].Function.Arguments, path)
	require.Equal(t, got[0].ToolCalls[0].ID, got[1].ToolCallID)
	require.NotContains(t, got[1].Content, "stale attachment body")
}

func TestLoadAgentHistoryAcrossChannels(t *testing.T) {
	const preview = "确认 OP-5972ba24-8e67-43a5-9e26-99e547d4de0f"
	for _, channel := range []string{"web", "im", "scoped-im"} {
		t.Run(channel, func(t *testing.T) {
			ctx := t.Context()
			storedChannel := channel
			if channel == "scoped-im" {
				ctx = types.WithIMKnowledgeScope(ctx, []string{"kb-current"})
				storedChannel = "im"
			}
			load := func(t *testing.T, rows []*types.Message, query string) []chat.Message {
				t.Helper()
				for _, m := range rows {
					m.Channel = storedChannel
				}
				got, _, err := LoadAgentHistory(types.WithCollaborationQuery(ctx, query),
					&historyRepo{rows: rows}, "s1", unlimitedBudget, true)
				require.NoError(t, err)
				return got
			}
			for _, tc := range []struct {
				name, answer string
				fallback     bool
			}{
				{"failed", types.IMErrorFallback, false},
				{"cancelled", types.IMCancelledFallback, false},
				{"no-answer", types.IMNoAnswerFallback, false},
				{"fallback", "stale error", true},
				{"preview", preview, false},
				{"empty", "<think>stale reasoning</think>", false},
			} {
				t.Run(tc.name, func(t *testing.T) {
					rows := storedTurns(2)
					rows[0].Content = "什么是产品 X？"
					rows[0].Attachments = types.MessageAttachments{{FileName: "old.txt", Content: "stale body"}}
					rows[0].Images = types.MessageImages{{Caption: "stale caption"}}
					rows[1].Content, rows[1].IsFallback = tc.answer, tc.fallback
					rows[1].AgentSteps = types.AgentSteps{{Thought: "stale tool", IntermediateAnswer: true}}
					got := load(t, rows, "创建 3 个文件")
					require.Equal(t, []string{"question 2", "answer 2"}, contents(got))
					require.Equal(t, tc.answer, rows[1].Content)
				})
			}
			t.Run("retry", func(t *testing.T) {
				rows := storedTurns(2)
				rows[1].IsFallback = true
				rows[2].Attachments = types.MessageAttachments{{ID: "doc", FileName: "report.pdf", Content: "stale body"}}
				rows[2].Images = types.MessageImages{{Caption: "stale caption"}}
				rows[3].IsFallback = true
				got := load(t, rows, "请重试上一个问题")
				require.Len(t, got, 2)
				require.Contains(t, got[0].Content, "question 2")
				require.Contains(t, got[0].Content, types.AttachmentPath("doc"))
				require.NotContains(t, got[0].Content, "stale")
				require.Equal(t, historicalClosedTurn, got[1].Content)
			})
			t.Run("no-query", func(t *testing.T) {
				rows := storedTurns(1)
				rows[0].Content = "question\nstale text"
				rows[0].Attachments = types.MessageAttachments{{FileName: "old.txt", Content: "stale body"}}
				rows[1].IsFallback = true
				require.Equal(t, []string{"question", historicalClosedTurn}, contents(load(t, rows, "")))
			})
			t.Run("completed", func(t *testing.T) {
				rows := storedTurns(2)
				rows[0].Content, rows[1].Content = "什么是产品 X？", "产品 X 用于分析数据。"
				sealHistoryProof(rows[1])
				rows[0].Images = types.MessageImages{{Caption: "stale caption"}}
				rows[0].Attachments = types.MessageAttachments{{
					ID: "doc", FileName: "report.pdf",
					ContentMode: types.AttachmentContentModeFull, Content: "stale body",
				}}
				for _, query := range []string{"创建 3 个文件", "继续解释 report.pdf 里的产品 X"} {
					got := load(t, rows, query)
					require.Len(t, got, 4)
					require.Contains(t, got[0].Content, rows[0].Content)
					require.Contains(t, got[0].Content, types.AttachmentPath("doc"))
					require.Contains(t, got[0].Content, "report.pdf")
					require.NotContains(t, strings.Join(contents(got), " "), "stale")
					require.Equal(t, []string{rows[1].Content, "question 2", "answer 2"}, contents(got[1:]))
				}
			})
			t.Run("checkpoint", func(t *testing.T) {
				rows := storedTurns(1)
				summary := "product facts\n\n" + preview + "\n\n" + types.IMCancelledFallback
				repo := &historyRepo{rows: rows, checkpoint: checkpointOn(rows[1], summary)}
				got, _, err := LoadAgentHistory(ctx, repo, "s1", unlimitedBudget, false)
				require.NoError(t, err)
				require.Len(t, got, 1)
				require.Contains(t, got[0].Content, "Pending steps here are historical")
				require.Contains(t, got[0].Content, "product facts")
				require.NotContains(t, got[0].Content, "OP-")
				require.NotContains(t, got[0].Content, types.IMCancelledFallback)
				require.Equal(t, summary, repo.checkpoint.ContextCheckpoint.Summary)
			})
			t.Run("legacy-upload-checkpoint", func(t *testing.T) {
				rows := storedTurns(1)
				for _, summary := range []string{"<attachments>stale\n\nbody</attachments>", "[用户上传图片内容]\nstale"} {
					repo := &historyRepo{rows: rows, checkpoint: checkpointOn(rows[1], summary)}
					got, _, err := LoadAgentHistory(ctx, repo, "s1", unlimitedBudget, false)
					require.NoError(t, err)
					require.Equal(t, []string{"question 1", "answer 1"}, contents(got))
				}
			})
		})
	}
}

// TestBuildAssistantHistoryMessages_NaturalFinishEmitsSingleAnswer covers the
// most common path: a turn with no tool calls (model answered directly). The
// result must be a single assistant message holding the canonical answer —
// duplicates would inflate token usage every turn.
func TestBuildAssistantHistoryMessages_NaturalFinishEmitsSingleAnswer(t *testing.T) {
	msg := &types.Message{
		Role:    "assistant",
		Content: "Hello, nice to meet you!",
		AgentSteps: types.AgentSteps{
			{Iteration: 0, Thought: "Hello, nice to meet you!", ToolCalls: nil},
		},
	}
	got := buildAssistantHistoryMessages(msg)
	if assert.Len(t, got, 1) {
		assert.Equal(t, "assistant", got[0].Role)
		assert.Equal(t, "Hello, nice to meet you!", got[0].Content)
		assert.Empty(t, got[0].ToolCalls)
	}
}

// TestBuildAssistantHistoryMessages_StripsThinkBlocks ensures the trailing
// final-answer assistant message has any <think>…</think> blocks stripped, so
// internal-reasoning text doesn't leak into the next turn's context.
func TestBuildAssistantHistoryMessages_StripsThinkBlocks(t *testing.T) {
	msg := &types.Message{
		Role:    "assistant",
		Content: "<think>plotting...</think>The answer is 42.",
	}
	got := buildAssistantHistoryMessages(msg)
	if assert.Len(t, got, 1) {
		assert.Equal(t, "The answer is 42.", got[0].Content)
	}
}

func TestAssistantHistoryScopesArtifactVersionsToHistoricalTurn(t *testing.T) {
	for _, labels := range [][2]string{
		{"本轮生成的文件", "该历史消息生成的文件"},
		{"File generated this turn", "File generated in that historical turn"},
	} {
		body := "Done.\n\n" + labels[0] + ": ![deck](resource://AbCdEfGhIjKlMnOpQrStUv)"
		message := &types.Message{Role: "assistant", Content: body}
		history := buildAssistantHistoryMessages(message)
		require.Len(t, history, 1)
		require.Contains(t, history[0].Content, labels[1]+": ![deck](resource://AbCdEfGhIjKlMnOpQrStUv)")
		require.Equal(t, body, message.Content, "stored display content must remain unchanged")
	}
	result := &types.ToolResult{Success: true, Output: "command completed", OutputFiles: []string{"sandbox:deck.pptx"}}
	require.Equal(t, "command completed", toolCallOutput(types.ToolCall{Name: agenttools.ToolShellExec, Result: result}))
	require.Contains(t, result.OutputFiles, "sandbox:deck.pptx")
}

// TestBuildAssistantHistoryMessages_ToolCallsExpandIntoOpenAIShape covers the
// option-B replay: non-terminal tool calls from AgentSteps become proper
// assistant_with_tool_calls + tool messages, and the canonical final answer is
// appended last. final_answer entries are filtered because they're terminal
// signals — the trailing assistant message already carries the answer.
func TestBuildAssistantHistoryMessages_ToolCallsExpandIntoOpenAIShape(t *testing.T) {
	msg := &types.Message{
		Role:    "assistant",
		Content: "Found 3 matches in the docs.",
		AgentSteps: types.AgentSteps{
			{
				Iteration: 0,
				Thought:   "Let me search.",
				ToolCalls: []types.ToolCall{
					{
						ID:   "call_1",
						Name: agenttools.ToolSearchKnowledge,
						Args: map[string]interface{}{"query": "foo"},
						Result: &types.ToolResult{
							Success: true,
							Output:  "doc A, doc B, doc C",
						},
					},
				},
			},
			{
				Iteration: 1,
				Thought:   "",
				ToolCalls: []types.ToolCall{
					{
						// Legacy persisted data: old conversations recorded a
						// final_answer terminal tool call. The filter still drops it.
						ID:     "call_2",
						Name:   "final_answer",
						Args:   map[string]interface{}{"answer": "Found 3 matches in the docs."},
						Result: &types.ToolResult{Success: true},
					},
				},
			},
		},
	}
	got := buildAssistantHistoryMessages(msg)
	if !assert.Len(t, got, 3) {
		return
	}
	// 1. assistant message announcing the tool call
	assert.Equal(t, "assistant", got[0].Role)
	assert.Equal(t, "Let me search.", got[0].Content)
	if assert.Len(t, got[0].ToolCalls, 1) {
		assert.Equal(t, "call_1", got[0].ToolCalls[0].ID)
		assert.Equal(t, agenttools.ToolSearchKnowledge, got[0].ToolCalls[0].Function.Name)
		assert.Contains(t, got[0].ToolCalls[0].Function.Arguments, "foo")
	}
	// 2. tool result paired with the call ID
	assert.Equal(t, "tool", got[1].Role)
	assert.Equal(t, "call_1", got[1].ToolCallID)
	assert.Equal(t, "doc A, doc B, doc C", got[1].Content)
	// 3. canonical final answer (final_answer tool call itself was filtered)
	assert.Equal(t, "assistant", got[2].Role)
	assert.Equal(t, "Found 3 matches in the docs.", got[2].Content)
	assert.Empty(t, got[2].ToolCalls)
}

// A fast-answer turn persists its retrieval stages so the UI can redraw the
// timeline after a reload. Those calls came from the pipeline, not the model, so
// replaying them would hand the model tool calls it never made — and, in a
// KnowledgeQA turn, tools it was never offered.
func TestBuildAssistantHistoryMessages_SkipsPipelineTimelineToolCalls(t *testing.T) {
	msg := &types.Message{
		Role:    "assistant",
		Content: "你好！很高兴见到你。",
		AgentSteps: types.AgentSteps{
			{
				Iteration: 0,
				ToolCalls: []types.ToolCall{
					{
						ID:     types.PipelineToolCallIDPrefix + "abc",
						Name:   agenttools.ToolSearchKnowledge,
						Args:   map[string]interface{}{"query": "你好"},
						Result: &types.ToolResult{Success: true, Output: "未检索到相关内容"},
					},
				},
			},
		},
	}
	got := buildAssistantHistoryMessages(msg)
	if !assert.Len(t, got, 1) {
		return
	}
	assert.Equal(t, "assistant", got[0].Role)
	assert.Equal(t, "你好！很高兴见到你。", got[0].Content)
	assert.Empty(t, got[0].ToolCalls)
}

// TestBuildAssistantHistoryMessages_ToolFailureSurfacesAsError ensures a
// historical failed tool call is replayed as an "Error: …" tool message so the
// model can see (and avoid retrying) the same failure path.
func TestBuildAssistantHistoryMessages_ToolFailureSurfacesAsError(t *testing.T) {
	msg := &types.Message{
		Role:    "assistant",
		Content: "Sorry, I could not complete the search.",
		AgentSteps: types.AgentSteps{
			{
				Iteration: 0,
				Thought:   "Trying search.",
				ToolCalls: []types.ToolCall{
					{
						ID:   "call_err",
						Name: agenttools.ToolSearchKnowledge,
						Args: map[string]interface{}{"query": "x"},
						Result: &types.ToolResult{
							Success: false,
							Error:   "kb unreachable",
						},
					},
				},
			},
		},
	}
	got := buildAssistantHistoryMessages(msg)
	if !assert.Len(t, got, 3) {
		return
	}
	assert.Equal(t, chat.Message{
		Role:       "tool",
		Content:    "Error: kb unreachable",
		ToolCallID: "call_err",
		Name:       agenttools.ToolSearchKnowledge,
	}, got[1])
}

func TestBuildAssistantHistoryMessages_SkillScriptFailureKeepsStdout(t *testing.T) {
	stdout := `{"chart":{"success":false,"error":{"error":"X轴字段不存在：工作项目"}}}`
	msg := &types.Message{
		Role:    "assistant",
		Content: "I will retry with a different axis.",
		AgentSteps: types.AgentSteps{
			{
				Iteration: 0,
				Thought:   "Plot the chart.",
				ToolCalls: []types.ToolCall{
					{
						ID:   "call_skill",
						Name: agenttools.LegacyToolExecuteSkillScript,
						Args: map[string]interface{}{"skill_name": "smart-charts", "script_path": "scripts/cli.py"},
						Result: &types.ToolResult{
							Success: false,
							Output:  "=== Script Execution ===\n" + stdout,
							Error:   "Script exited with code 1",
							Data: map[string]interface{}{
								"display_type": "shell_exec",
								"stdout":       stdout,
								"exit_code":    1,
							},
						},
					},
				},
			},
		},
	}
	got := buildAssistantHistoryMessages(msg)
	require.Len(t, got, 3)
	assert.Equal(t, "tool", got[1].Role)
	assert.Contains(t, got[1].Content, "X轴字段不存在：工作项目")
	assert.Contains(t, got[1].Content, "Error: Script exited with code 1")
}

// A steered turn has more than one user message: the original question plus
// whatever the user injected while the agent was working, all sharing the
// run's request ID. Replaying only one of them would hand the next turn a
// conversation that never happened — typically losing the original question,
// since the injected message is the newer row.
func TestBuildTurnBodyMessages_KeepsMidRunUsersInPlace(t *testing.T) {
	firstStep := time.Date(2026, 9, 4, 10, 0, 0, 0, time.UTC)
	secondStep := firstStep.Add(2 * time.Minute)

	assistant := &types.Message{
		Role:    "assistant",
		Content: "Both are covered in the guide.",
		AgentSteps: types.AgentSteps{
			{
				Iteration: 0,
				Thought:   "Search for A.",
				Timestamp: firstStep,
				ToolCalls: []types.ToolCall{{
					ID:     "call_a",
					Name:   agenttools.ToolSearchKnowledge,
					Args:   map[string]interface{}{"query": "A"},
					Result: &types.ToolResult{Success: true, Output: "found A"},
				}},
			},
			{
				Iteration: 1,
				Thought:   "Now search for B.",
				Timestamp: secondStep,
				ToolCalls: []types.ToolCall{{
					ID:     "call_b",
					Name:   agenttools.ToolSearchKnowledge,
					Args:   map[string]interface{}{"query": "B"},
					Result: &types.ToolResult{Success: true, Output: "found B"},
				}},
			},
		},
	}
	midRun := []*types.Message{{
		Role:      "user",
		Content:   "also check B",
		CreatedAt: firstStep.Add(time.Minute),
	}}

	got := buildTurnBodyMessages(assistant, midRun)
	require.Len(t, got, 6)

	assert.Equal(t, "assistant", got[0].Role)
	assert.Equal(t, "tool", got[1].Role)
	assert.Equal(t, "found A", got[1].Content)

	// The injected message belongs between the round it interrupted and the
	// round it caused, not bolted onto either end.
	assert.Equal(t, chat.Message{Role: "user", Content: types.SteerMessageContent("also check B")}, got[2])

	assert.Equal(t, "assistant", got[3].Role)
	assert.Equal(t, "tool", got[4].Role)
	assert.Equal(t, "found B", got[4].Content)
	assert.Equal(t, chat.Message{Role: "assistant", Content: "Both are covered in the guide."}, got[5])
}

// A message injected after the last tool round still has to appear before the
// answer, or the turn reads as if the agent answered a question it was never
// asked.
func TestBuildTurnBodyMessages_LateMidRunUserPrecedesAnswer(t *testing.T) {
	step := time.Date(2026, 9, 4, 10, 0, 0, 0, time.UTC)
	assistant := &types.Message{
		Role:    "assistant",
		Content: "Here you go.",
		AgentSteps: types.AgentSteps{{
			Iteration: 0,
			Timestamp: step,
			ToolCalls: []types.ToolCall{{
				ID:     "call_a",
				Name:   agenttools.ToolSearchKnowledge,
				Result: &types.ToolResult{Success: true, Output: "found"},
			}},
		}},
	}
	midRun := []*types.Message{{
		Role:      "user",
		Content:   "and keep it short",
		CreatedAt: step.Add(time.Minute),
	}}

	got := buildTurnBodyMessages(assistant, midRun)
	require.Len(t, got, 4)
	assert.Equal(t, chat.Message{Role: "user", Content: types.SteerMessageContent("and keep it short")}, got[2])
	assert.Equal(t, chat.Message{Role: "assistant", Content: "Here you go."}, got[3])
}

// TestFilterNonTerminalToolCalls confirms a legacy final_answer entry is
// dropped — every other tool (KB search, web search, MCP tools…) must survive.
func TestFilterNonTerminalToolCalls(t *testing.T) {
	in := []types.ToolCall{
		{Name: agenttools.ToolSearchKnowledge},
		{Name: "final_answer"},
		{Name: agenttools.ToolWebSearch},
	}
	out := filterNonTerminalToolCalls(in)
	if assert.Len(t, out, 2) {
		assert.Equal(t, agenttools.ToolSearchKnowledge, out[0].Name)
		assert.Equal(t, agenttools.ToolWebSearch, out[1].Name)
	}
}

// TestBuildAssistantHistoryMessages_ReplaysReasoningContent guards the
// cross-turn replay path: AgentStep.ReasoningContent persisted on a prior turn
// must be re-attached to the rebuilt assistant message, otherwise MiMo and
// DeepSeek thinking-mode reject the next turn with HTTP 400 (issue #1302).
func TestBuildAssistantHistoryMessages_ReplaysReasoningContent(t *testing.T) {
	msg := &types.Message{
		Role:    "assistant",
		Content: "Found 3 matches in the docs.",
		AgentSteps: types.AgentSteps{
			{
				Iteration:        0,
				Thought:          "Let me search.",
				ReasoningContent: "model's chain of thought",
				ToolCalls: []types.ToolCall{{
					ID:               "call_1",
					Name:             agenttools.ToolSearchKnowledge,
					Args:             map[string]interface{}{"query": "foo"},
					ProviderMetadata: types.ToolCallMetadata{"google": json.RawMessage(`{"thought_signature":"gemini-history-signature"}`)},
					Result: &types.ToolResult{
						Success: true,
						Output:  "doc A",
					},
				}},
			},
		},
	}
	got := buildAssistantHistoryMessages(msg)
	if !assert.Len(t, got, 3) {
		return
	}
	assert.Equal(t, "model's chain of thought", got[0].ReasoningContent,
		"reasoning_content from AgentStep must be replayed onto the rebuilt assistant message "+
			"so MiMo/DeepSeek thinking-mode does not 400 on multi-turn (issue #1302)")
	require.Len(t, got[0].ToolCalls, 1)
	assert.JSONEq(t, `{"thought_signature":"gemini-history-signature"}`,
		string(got[0].ToolCalls[0].ProviderMetadata["google"]))
	// Tool message and final answer message must NOT carry reasoning_content.
	assert.Empty(t, got[1].ReasoningContent)
	assert.Empty(t, got[2].ReasoningContent)
}

// TestBuildAssistantHistoryMessages_ReplaysFinalAnswerReasoning covers the
// common shape the tool-round replay missed: a turn that ends with a plain
// answer and no tool calls.
//
// The engine records that closing round as an ordinary step, artifacts and
// all, but buildAgentStepMessages emits nothing for a step without tool calls,
// so everything the provider needs back — the OpenAI Responses encrypted
// reasoning items, a DeepSeek/MiMo reasoning_content, an Anthropic thinking
// signature — used to end at the turn boundary.
func TestBuildAssistantHistoryMessages_ReplaysFinalAnswerReasoning(t *testing.T) {
	items := json.RawMessage(`[{"type":"reasoning","id":"rs_1","encrypted_content":"opaque"}]`)
	msg := &types.Message{
		Role:    "assistant",
		Content: "<think>leaked</think>The answer is 42.",
		AgentSteps: types.AgentSteps{
			{
				Iteration:          0,
				Thought:            "The answer is 42.",
				ReasoningContent:   "checking the arithmetic",
				ReasoningSignature: "sig-1",
				ReasoningMetadata:  types.ProviderMetadata{"openai_responses_reasoning": items},
			},
		},
	}
	got := buildAssistantHistoryMessages(msg)
	require.Len(t, got, 1)
	assert.Equal(t, "assistant", got[0].Role)
	// The think tags stay out of the visible answer; the artifacts ride in
	// their own fields, which is where the providers read them.
	assert.Equal(t, "The answer is 42.", got[0].Content)
	assert.Equal(t, "checking the arithmetic", got[0].ReasoningContent)
	assert.Equal(t, "sig-1", got[0].ReasoningSignature)
	assert.JSONEq(t, string(items), string(got[0].ReasoningMetadata["openai_responses_reasoning"]))
}

// TestBuildAssistantHistoryMessages_FinalAnswerDoesNotDuplicateReasoning pins
// the other half: artifacts buildAgentStepMessages already replayed must not be
// repeated on the final message. A round that issued tool calls, and a round
// whose text was already emitted as an intermediate answer, both carry their
// own assistant message.
func TestBuildAssistantHistoryMessages_FinalAnswerDoesNotDuplicateReasoning(t *testing.T) {
	toolRound := types.AgentStep{
		Thought:          "Let me search.",
		ReasoningContent: "tool round thinking",
		ToolCalls: []types.ToolCall{{
			ID:     "call_1",
			Name:   agenttools.ToolSearchKnowledge,
			Args:   map[string]interface{}{"query": "foo"},
			Result: &types.ToolResult{Success: true, Output: "doc A"},
		}},
	}
	withTools := buildAssistantHistoryMessages(&types.Message{
		Role: "assistant", Content: "Found it.", AgentSteps: types.AgentSteps{toolRound},
	})
	require.Len(t, withTools, 3)
	assert.Equal(t, "tool round thinking", withTools[0].ReasoningContent)
	assert.Empty(t, withTools[2].ReasoningContent, "the tool round already replayed its own artifacts")

	steered := buildAssistantHistoryMessages(&types.Message{
		Role: "assistant", Content: "Shorter answer.",
		AgentSteps: types.AgentSteps{{
			Thought:            "Long answer.",
			IntermediateAnswer: true,
			ReasoningContent:   "intermediate round thinking",
		}},
	})
	require.Len(t, steered, 2)
	assert.Equal(t, "intermediate round thinking", steered[0].ReasoningContent)
	assert.Empty(t, steered[1].ReasoningContent,
		"the intermediate answer already carries this step's artifacts")
}

func TestMCPProxyHistoryRetainsProtocolCallAndTarget(t *testing.T) {
	msg := &types.Message{Role: "assistant", AgentSteps: types.AgentSteps{{ToolCalls: []types.ToolCall{{
		ID: "proxy-id", Name: "call_mcp_tool",
		Args: map[string]any{"tool_ref": "mcpt_ref", "arguments": map[string]any{"id": "42"}},
		Target: &types.ToolCallTarget{
			Name:        "mcp_orders_get",
			Args:        map[string]any{"id": "42"},
			ServiceName: "Orders",
			ToolName:    "get",
		},
		Result: &types.ToolResult{Success: true, Output: "ok"},
	}}}}}
	data, err := json.Marshal(msg.AgentSteps)
	require.NoError(t, err)
	var restored types.AgentSteps
	require.NoError(t, json.Unmarshal(data, &restored))
	msg.AgentSteps = restored
	require.Equal(t, "mcp_orders_get", restored[0].ToolCalls[0].Target.Name)
	history := buildAssistantHistoryMessages(msg)
	require.Len(t, history, 2)
	require.Equal(t, "call_mcp_tool", history[0].ToolCalls[0].Function.Name)
	require.Contains(t, history[0].ToolCalls[0].Function.Arguments, "tool_ref")
	require.Equal(t, "proxy-id", history[1].ToolCallID)
}

func TestBuildTurnBodyMessages_ReplaysExplicitBoundariesAndIntermediateAnswers(t *testing.T) {
	// Identical (and deliberately misleading) timestamps must not move updates
	// ahead of work the model already did. IDs, not text, distinguish repeats.
	now := time.Now()
	users := []*types.Message{
		{ID: "u2", Content: "revise", CreatedAt: now},
		{ID: "u1", Content: "revise", CreatedAt: now},
	}
	assistant := &types.Message{Content: "final", AgentSteps: types.AgentSteps{
		{Thought: "first draft", IntermediateAnswer: true, Timestamp: now.Add(time.Second)},
		{Thought: "second draft", IntermediateAnswer: true, UserMessagesBefore: []string{"u1"}},
		{Thought: "final", UserMessagesBefore: []string{"u2"}},
	}}
	got := buildTurnBodyMessages(assistant, users)
	require.Len(t, got, 5)
	assert.Equal(t, []chat.Message{
		{Role: "assistant", Content: "first draft"},
		{Role: "user", Content: types.SteerMessageContent("revise")},
		{Role: "assistant", Content: "second draft"},
		{Role: "user", Content: types.SteerMessageContent("revise")},
		{Role: "assistant", Content: "final"},
	}, got)
}
