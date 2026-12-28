package im

import (
	"context"
	"testing"

	agenttools "github.com/Tencent/WeKnora/internal/agent/tools"
	"github.com/Tencent/WeKnora/internal/event"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
)

func TestArtifactH23MissingFooterClaimAndOutputPathRegressions(t *testing.T) {
	newTurn := func(query string) (*Service, context.Context) {
		scope := &ExecutionScope{
			AccountID: "a", ScopeID: "s", Revision: "r",
			KnowledgeBaseIDs: []string{"kb"}, AllowFileDelivery: true,
		}
		adapter := &artifactTestAdapter{scopeTestAdapter: &scopeTestAdapter{scope: scope}}
		agent := &types.CustomAgent{
			TenantID: 7,
			Config:   types.CustomAgentConfig{AgentMode: types.AgentModeSmartReasoning, SandboxConfigID: "cfg"},
		}
		req := &qaRequest{
			msg: &IncomingMessage{
				UserID: "u", MessageID: "m", Content: query, ChatType: ChatTypeDirect, Extra: map[string]string{},
			},
			channel: &IMChannel{TenantID: 7, Platform: "octo"}, channelID: "channel",
			session: &types.Session{ID: "session", TenantID: 7}, agent: agent, adapter: adapter, scope: scope,
		}
		s := wireTestOctoService(&Service{
			artifactCollector: &fakeIMArtifactCollector{},
			messageService:    &fullOutputMessageService{},
			streamManager:     &fullOutputStreamManager{},
		})
		ctx := imArtifactTestGrant(s.businessContext(context.Background(), req, scope))
		return s, s.beginIMArtifactTurn(ctx, req)
	}

	t.Run("polite_compound_claim_without_sandbox_write_triggers_warning", func(t *testing.T) {
		for _, claim := range []string{
			"已为您生成并发送文件",
			"已帮您生成并发送文件",
			"已经为您制作并发送了附件",
		} {
			s, ctx := newTurn("请帮我整理文档并生成 .md 文件发送给我")
			got := s.finishIMArtifactTurn(ctx, &types.Message{ID: "ans"}, claim)
			require.Equal(t, "生成和发送状态未确认\n\n"+missingOutputFooter, got, "claim=%q", claim)
		}
	})

	t.Run("output_write_via_relative_path_or_shell_exec_triggers_warning", func(t *testing.T) {
		s1, ctx1 := newTurn("运行汇总脚本")
		markIMSandboxWriteToolCall(ctx1, event.AgentToolCallData{ToolCallID: "write", ToolName: agenttools.ToolWriteSandboxFile, Arguments: map[string]any{"path": "output/summary.md"}})
		markIMSandboxWriteToolResult(ctx1, event.AgentToolResultData{ToolCallID: "write", Success: true})
		got1 := s1.finishIMArtifactTurn(ctx1, &types.Message{ID: "ans1"}, "已写入 summary.md。")
		require.Contains(t, got1, missingOutputFooter)

		s2, ctx2 := newTurn("运行汇总脚本")
		markIMSandboxWriteToolCall(ctx2, event.AgentToolCallData{ToolCallID: "write", ToolName: agenttools.ToolShellExec, Arguments: map[string]any{"command": "echo report > /workspace/output/report.md"}})
		markIMSandboxWriteToolResult(ctx2, event.AgentToolResultData{ToolCallID: "write", Success: true})
		got2 := s2.finishIMArtifactTurn(ctx2, &types.Message{ID: "ans2"}, "脚本已执行完毕。")
		require.Contains(t, got2, missingOutputFooter)
	})

	t.Run("negative and non-deliverable prose remains intact", func(t *testing.T) {
		for _, reply := range []string{
			"未能成功生成 PDF", "未成功发送文件", "已完成环境检查，无法生成", "检查是否已生成文件",
			"已做好准备，稍后再制作报告。", "如果已生成文件，请核对是否已发送文件。", "并非已为您生成并发送文件。",
			"已经完成了分析。还需要 PDF 吗？", "未能成功生成 PDF，文件未成功发送。",
		} {
			s, ctx := newTurn("请帮我生成 PDF")
			require.False(t, hasAffirmativeArtifactClaim(reply, true), reply)
			require.Equal(t, reply, imUnconfirmedArtifactAnswer(reply))
			require.Equal(t, reply, s.finishIMArtifactTurn(ctx, &types.Message{ID: "answer"}, reply))
		}
	})

	t.Run("plain text generation does not report a save failure", func(t *testing.T) {
		for _, reply := range []string{"已生成以下摘要，请参考。", "已为您生成三个候选标题。", "已生成摘要，请参考原始文件。"} {
			for _, denied := range []bool{false, true} {
				s, ctx := newTurn("请概括这段文字")
				log := &receiptProgressLog{}
				ctx = withIMTurnState(ctx, func(st *imTurnState) { st.processingProgress = log })
				st := imTurnStateFromContext(ctx)
				require.False(t, st.fileRequest)
				if denied {
					st.artifactTurn.startErr = ErrScopeDenied
				}
				require.Equal(t, reply, s.finishIMArtifactTurn(ctx, &types.Message{ID: "ans"}, reply))
				require.Empty(t, log.events, "plain text must not set SaveFailed")
			}
		}
	})

	t.Run("non-file turns still guard explicit deliverables and delivery", func(t *testing.T) {
		for _, reply := range []string{"已生成文件", "已生成 a.docx", "已生成 A.ZIP", "已生成 a.html", "已为您生成并发送文件", "已确认文件已发送，请查收。", "经检查文件已发送", "[下载](sandbox:a.pdf)"} {
			s, ctx := newTurn("请概括这段文字")
			got := s.finishIMArtifactTurn(ctx, &types.Message{ID: "ans"}, reply)
			require.Contains(t, got, "未发送文件：", reply)
			require.NotContains(t, got, "已生成")
			require.NotContains(t, got, "已发送")
			require.NotContains(t, got, "sandbox:")
		}
	})

	t.Run("only file claims change in mixed non-file replies", func(t *testing.T) {
		s, ctx := newTurn("请概括这段文字")
		got := s.finishIMArtifactTurn(ctx, &types.Message{ID: "ans"}, "已生成以下摘要，请参考。另已生成 a.pdf。")
		require.Equal(t, "已生成以下摘要，请参考。另生成状态未确认 a.pdf。\n\n"+missingOutputFooter, got)
	})

	t.Run("correlate results by ID and consume failed calls", func(t *testing.T) {
		s, ctx := newTurn("请生成报告")
		turn := imTurnStateFromContext(ctx).artifactTurn
		markIMSandboxWriteToolCall(ctx, event.AgentToolCallData{
			ToolCallID: "write", ToolName: agenttools.ToolWriteSandboxFile, Arguments: map[string]any{"path": "output/a.pdf"},
		})
		markIMSandboxWriteToolCall(ctx, event.AgentToolCallData{
			ToolCallID: "probe", ToolName: agenttools.ToolShellExec, Arguments: map[string]any{"command": "stat output/a.pdf"},
		})
		markIMSandboxWriteToolResult(ctx, event.AgentToolResultData{ToolCallID: "unknown", Success: true})
		require.False(t, turn.sandboxWriteInvoked.Load())
		markIMSandboxWriteToolResult(ctx, event.AgentToolResultData{ToolCallID: "probe", Success: true})
		markIMSandboxWriteToolResult(ctx, event.AgentToolResultData{ToolCallID: "write", Success: false})
		markIMSandboxWriteToolResult(ctx, event.AgentToolResultData{ToolCallID: "write", Success: true})
		require.Empty(t, turn.pendingCalls)
		require.False(t, turn.sandboxOutputWriteInvoked.Load())
		require.Equal(t, "目录为空。", s.finishIMArtifactTurn(ctx, &types.Message{ID: "ans"}, "目录为空。"))
	})

	t.Run("start error needs a claim, link or successful output write", func(t *testing.T) {
		s, ctx := newTurn("请帮我生成并发送 PDF 文件")
		turn := imTurnStateFromContext(ctx).artifactTurn
		turn.startErr = ErrScopeDenied
		msg := &types.Message{ID: "answer"}
		require.Equal(t, "未能成功生成 PDF", s.finishIMArtifactTurn(ctx, msg, "未能成功生成 PDF"))
		for _, reply := range []string{"已生成 PDF", "[下载](sandbox:a.pdf)"} {
			got := s.finishIMArtifactTurn(ctx, msg, reply)
			require.Contains(t, got, "无法安全读取")
			require.NotContains(t, got, "已生成")
			require.NotContains(t, got, "sandbox:")
		}
		msg.AgentSteps = types.AgentSteps{{ToolCalls: []types.ToolCall{{
			Name: agenttools.ToolWriteSandboxFile, Args: map[string]any{"path": "output/a.pdf"},
			Result: &types.ToolResult{Success: true},
		}}}}
		require.False(t, turn.sandboxOutputWriteInvoked.Load())
		require.Contains(t, s.finishIMArtifactTurn(ctx, msg, "脚本已执行。"), "无法安全读取")
		msg.AgentSteps = nil
		turn.sandboxOutputWriteInvoked.Store(true)
		require.Contains(t, s.finishIMArtifactTurn(ctx, msg, "脚本已执行。"), "无法安全读取")
	})
}

func TestArtifactAffirmativeSpans(t *testing.T) {
	for _, claim := range []string{"报告已完成", "已经完成 PPT", "已做好 a.XLSX", "已生成文件", "生成成功"} {
		require.True(t, hasAffirmativeArtifactClaim(claim, true), claim)
		require.False(t, hasAffirmativeArtifactClaim(claim, false), claim)
		require.Contains(t, sanitizeAffirmativeArtifactClaims(claim), "生成状态未确认")
	}
	require.True(t, hasAffirmativeArtifactClaim("已为您生成并发送文件", false))
	const mixed = "未能成功生成 PDF，已为您生成并发送文件；未成功发送文件！已完成环境检查，文件已发送。"
	require.Equal(t, "未能成功生成 PDF，生成和发送状态未确认；未成功发送文件！已完成环境检查，文件发送状态待确认。",
		sanitizeAffirmativeArtifactClaims(mixed))
}

func TestArtifactShellOutputProbe(t *testing.T) {
	for _, tool := range []string{agenttools.ToolShellExec, agenttools.ToolShellExecAsync} {
		for _, probe := range []string{"ls", "stat", "cat", "head", "tail", "wc", "file", "find", "test -f", "du", "which", "md5sum", "sha256sum", "/bin/ls -la"} {
			cmd := probe + " /workspace/output/a.txt 2>/dev/null"
			require.False(t, isIMSandboxOutputWriteArgs(tool, map[string]any{"command": cmd}), cmd)
		}
		for _, cmd := range []string{
			"cat a >output/a.txt", "head a >> ./output/b.txt", "cat a | tee /workspace/output/a.txt",
			"test -d output/ && cp a output/b.txt", "ls output/; python3 build.py", "touch /workspace/output/a.txt",
		} {
			require.True(t, isIMSandboxOutputWriteArgs(tool, map[string]any{"command": cmd}), cmd)
		}
	}
}

func TestArtifactExplicitFailure(t *testing.T) {
	for _, reply := range []string{
		"无法生成", "未能生成", "无法创建", "做不到", "生成失败", "制作失败", "写入失败",
		"导出失败", "无法编辑", "没有文件读写权限", "未生成", "未能成功生成 PDF", "无法发送文件",
	} {
		require.True(t, imReportsArtifactFailure(reply), reply)
	}
	for _, reply := range []string{"脚本执行完毕，未发现异常。", "没有失败记录。", "连接失败，重试成功。", "未能打开日志。"} {
		require.False(t, imReportsArtifactFailure(reply), reply)
	}
}
