package im

import (
	"context"
	"testing"

	agenttools "github.com/Tencent/WeKnora/internal/agent/tools"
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
			require.Contains(t, got, "未发送文件：未找到可确认属于本轮的目标文件", "claim=%q", claim)
		}
	})

	t.Run("output_write_via_relative_path_or_shell_exec_triggers_warning", func(t *testing.T) {
		s1, ctx1 := newTurn("运行汇总脚本")
		markIMSandboxWriteToolCall(ctx1, agenttools.ToolWriteSandboxFile, map[string]any{"path": "output/summary.md"})
		got1 := s1.finishIMArtifactTurn(ctx1, &types.Message{ID: "ans1"}, "已写入 summary.md。")
		require.Contains(t, got1, "未发送文件：未找到可确认属于本轮的目标文件")

		s2, ctx2 := newTurn("运行汇总脚本")
		markIMSandboxWriteToolCall(ctx2, agenttools.ToolShellExec, map[string]any{"command": "echo report > /workspace/output/report.md"})
		got2 := s2.finishIMArtifactTurn(ctx2, &types.Message{ID: "ans2"}, "脚本已执行完毕。")
		require.Contains(t, got2, "未发送文件：未找到可确认属于本轮的目标文件")
	})
}
