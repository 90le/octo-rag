package im

import (
	"context"
	"testing"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
)

func TestIMArtifactNumericRequest(t *testing.T) {
	for _, tc := range []struct {
		request string
		deliver bool
	}{
		{"请生成 PDF 报告并发送给我", true},
		{"请根据产品版本 v1.0.2 生成 PDF 报告并发送给我", true},
		{"请根据增长率 12.5% 生成 PDF 报告并发送给我", true},
		{"请根据产品版本 v1.0.2 生成 PDF 报告并只发送 other.pdf", false},
		{"请生成文件并只发送 archive.001", false},
		{"请生成文件并只发送 v1.0.2", false},
		{"请根据产品版本 v1.0.2 生成 PDF 报告，不要发送文件", false},
	} {
		t.Run(tc.request, func(t *testing.T) {
			scope := &ExecutionScope{
				AccountID: "a", ScopeID: "s", Revision: "r",
				KnowledgeBaseIDs: []string{"kb"}, AllowFileDelivery: true,
			}
			adapter := &artifactTestAdapter{scopeTestAdapter: &scopeTestAdapter{scope: scope}}
			req := &qaRequest{
				msg: &IncomingMessage{
					UserID: "u", MessageID: "m", Content: tc.request, ChatType: ChatTypeGroup,
					Extra: map[string]string{},
				},
				channel: &IMChannel{TenantID: 7, Platform: "octo"}, channelID: "channel",
				session: &types.Session{ID: "session", TenantID: 7},
				agent:   &types.CustomAgent{TenantID: 7}, adapter: adapter, scope: scope,
			}
			data := []byte("synthetic report")
			report := makeTestArtifact("report.pdf", data)
			temp := makeTestArtifact("draft.pdf", []byte("draft"))
			temp.SourcePath = "/workspace/output/tmp/draft.pdf"
			collector := &fakeIMArtifactCollector{artifacts: types.MessageArtifacts{report, temp}}
			s := wireTestOctoService(&Service{
				artifactCollector: collector,
				defaultFileSvc:    &memoryIMArtifactFiles{files: map[string][]byte{report.URL: data, temp.URL: []byte("draft")}},
			})
			ctx := imArtifactTestGrant(s.businessContext(context.Background(), req, scope))
			ctx = s.beginIMArtifactTurn(ctx, req)
			msg := &types.Message{ID: "answer"}
			answer := s.finalizeIMArtifacts(ctx, msg, "已生成 [报告](sandbox:report.pdf)", true)
			if !tc.deliver {
				require.Empty(t, msg.Artifacts)
				require.Empty(t, adapter.sent)
				return
			}
			require.Equal(t, 1, collector.collects)
			require.Equal(t, types.MessageArtifacts{report}, msg.Artifacts, answer)
			require.Equal(t, []string{report.FileName}, adapter.sent)
			require.Equal(t, [][]byte{data}, adapter.data)
			require.Contains(t, answer, "已发送文件：report.pdf")
		})
	}
}
