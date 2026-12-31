package octo

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/Tencent/WeKnora/internal/application/repository"
	app "github.com/Tencent/WeKnora/internal/application/service"
	filesvc "github.com/Tencent/WeKnora/internal/application/service/file"
	"github.com/Tencent/WeKnora/internal/models/chat"
	"github.com/Tencent/WeKnora/internal/models/rerank"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"github.com/stretchr/testify/require"
)

const (
	saveNeutralFiles = "创建三个中性的文本文件，先不发送。"
	manualQuestion   = "错误码 5002 怎么处理"
	manualTitle      = "校时操作手册.pdf"
	manualAnswer     = "错误码 5002 请校正时区后再试。"
)

// The scripted model exercises the registered tools against a synthetic
// manual and the local file backend. Inspect both stored tool results and
// the outbound native reply, without contacting a live Octo client.
func TestOctoHistorySaveAndEvidence(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, question string }{
		{"stage_three", saveNeutralFiles},
		{"document_reply", manualQuestion},
	} {
		t.Run(tc.name, func(t *testing.T) {
			model := &historyGateModel{teamModel: &teamModel{}}
			files := filesvc.NewLocalFileService(t.TempDir(), "")
			index := &historyGateIndex{}
			docs := &openManualSource{originalSourceFixture: &originalSourceFixture{}}
			chunks := &openManualChunks{}
			b := newTeamBot(t, teamScenario{mode: "off", chatOverride: model, index: index, documents: docs, chunks: chunks, files: files})
			docs.db = b.adapter.db
			chunks.repo = repository.NewChunkRepository(docs.db)
			// Native search revalidates both the published document and the exact indexed chunk.
			require.NoError(t, docs.db.Exec(`INSERT INTO knowledges(id,tenant_id,knowledge_base_id,title,type,source,parse_status,enable_status,updated_at)
				VALUES ('sample-manual',1,'kb',?,'file','fixture','completed','enabled',CURRENT_TIMESTAMP)`, manualTitle).Error)
			require.NoError(t, docs.db.Create(&types.Chunk{
				TenantID: 1, ID: "sample-chunk", KnowledgeID: "sample-manual", KnowledgeBaseID: "kb",
				Content: manualAnswer, ChunkType: types.ChunkTypeText, IndexStatus: "ready", IsEnabled: true,
			}).Error)
			b.bridge.ConfigureArtifactCollector(app.NewArtifactCollector(nil, files, nil, nil, app.ArtifactCollectorConfig{}))
			transport := &noUploadTransport{RoundTripper: b.platform}
			b.adapter.api.http.Transport = transport
			session, ask := b.historyEntry("octo", true)
			b.seedHistory(session)
			reply := ask("102", tc.question)
			require.Zero(t, transport.attempts.Load())
			require.NotContains(t, reply, "http://")
			require.NotContains(t, reply, "https://")
			require.NotContains(t, reply, "sandbox:")
			require.NotContains(t, reply, "RECORDED_FACT")
			require.NotContains(t, reply, "源码")
			require.NotContains(t, reply, "发布记录")
			model.checkGate(t, tc.question)
			// historyEntry checked the quoted native message ID. Confirm there was
			// one text response per input and no native file or extra message.
			var replies []string
			for _, frame := range b.platform.snapshot() {
				if frame.Payload.Type == 0 || frame.Payload.Type == 17 {
					continue
				}
				require.Equal(t, 1, frame.Payload.Type)
				require.Equal(t, "user", frame.Payload.Reply.Sender)
				replies = append(replies, frame.Payload.Reply.ID)
			}
			require.Equal(t, []string{"101", "102"}, replies)
			var request, parent types.Message
			require.NoError(t, b.adapter.db.Where("session_id = ? AND content = ? AND role = ?", session, tc.question, "user").First(&request).Error)
			require.NotEmpty(t, request.RequestID)
			require.NoError(t, b.adapter.db.Where("session_id = ? AND request_id = ? AND role = ?", session, request.RequestID, "assistant").First(&parent).Error)
			require.True(t, parent.IsCompleted)
			require.False(t, parent.IsFallback)
			var tools []string
			for _, step := range parent.AgentSteps {
				for _, call := range step.ToolCalls {
					tools = append(tools, call.Name)
					require.NotNil(t, call.Result)
					require.True(t, call.Result.Success, "%s failed: %s", call.Name, call.Result.Error)
				}
			}
			var stored []types.MessageArtifactRecord
			require.NoError(t, b.adapter.db.Where("session_id = ?", session).Order("position").Find(&stored).Error)
			if tc.question == manualQuestion {
				require.Equal(t, []string{"search_knowledge"}, tools)
				require.Equal(t, []string{"kb:" + manualQuestion}, index.queries())
				require.Contains(t, reply, manualTitle)
				require.Contains(t, reply, manualAnswer)
				require.Empty(t, stored)
				return
			}
			require.Equal(t, []string{"deliver_text_file", "deliver_text_file", "deliver_text_file"}, tools)
			require.Empty(t, index.queries(), "a new file request must not retrieve the former topic")
			require.Contains(t, reply, "已保存 3 份原件")
			require.Contains(t, reply, "未发送附件")
			require.Len(t, stored, 3)
			for i, file := range stored {
				name, body := gateFile(i)
				require.Equal(t, parent.ID, file.MessageID)
				require.Equal(t, i, file.Position)
				require.Equal(t, name, file.FileName)
				require.Contains(t, reply, name)
				require.Equal(t, fmt.Sprintf("%x", sha256.Sum256([]byte(body))), file.ContentHash)
				reader, err := files.GetFile(b.ctx, file.URL)
				require.NoError(t, err)
				data, readErr := io.ReadAll(reader)
				require.NoError(t, reader.Close())
				require.NoError(t, readErr)
				require.Equal(t, body, string(data))
			}
		})
	}
}

func gateFile(n int) (string, string) {
	return fmt.Sprintf("note-%d.txt", n+1), fmt.Sprintf("中性样例 %d", n+1)
}

type noUploadTransport struct {
	http.RoundTripper
	attempts atomic.Int32
}

func (p *noUploadTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	if strings.Contains(r.URL.Path, "/upload/") || r.Method == http.MethodPut {
		p.attempts.Add(1)
	}
	return p.RoundTripper.RoundTrip(r)
}

type historyGateIndex struct {
	interfaces.KnowledgeBaseService
	mu       sync.Mutex
	searched []string
}

func (s *historyGateIndex) queries() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.searched...)
}

func (*historyGateIndex) ResolveEmbeddingModelKeys(context.Context, []*types.KnowledgeBase) map[string]string {
	return nil
}

func (s *historyGateIndex) HybridSearch(_ context.Context, kb string, p types.SearchParams) ([]*types.SearchResult, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.searched = append(s.searched, kb+":"+p.QueryText)
	if kb != "kb" || p.QueryText != manualQuestion {
		return nil, nil
	}
	return []*types.SearchResult{{
		ID: "sample-chunk", KnowledgeID: "sample-manual", KnowledgeTitle: manualTitle,
		KnowledgeBaseID: kb, Content: manualAnswer, ChunkType: types.ChunkTypeText, Score: 1,
	}}, nil
}

type historyGateModel struct {
	*teamModel
	lock  sync.Mutex
	calls []historyGateCall
}
type historyGateCall struct {
	query, tool, output string
	available           []string
	history             bool
	stale               bool
}

func (m *historyGateModel) ChatStream(ctx context.Context, messages []chat.Message, opts *chat.ChatOptions) (<-chan types.StreamResponse, error) {
	m.lock.Lock()
	defer m.lock.Unlock()
	c := historyGateCall{query: types.CollaborationQueryFromContext(ctx)}
	for _, tool := range opts.Tools {
		c.available = append(c.available, tool.Function.Name)
	}
	for _, msg := range messages {
		if msg.Role == "tool" {
			c.output = msg.Content
		}
		if strings.Contains(msg.Content, "RECORDED_FACT") {
			c.history = true
		}
		for _, marker := range []string{"OLD_FAILURE", "OLD_EMPTY", "OLD_CANCELLATION", "STALE_BODY"} {
			if strings.Contains(msg.Content, marker) {
				c.stale = true
			}
		}
	}
	out := types.StreamResponse{ResponseType: types.ResponseTypeAnswer, Content: "已就绪。", Done: true, FinishReason: "stop"}
	n := len(m.calls)
	var args map[string]string
	switch c.query {
	case saveNeutralFiles:
		if n < 3 {
			name, body := gateFile(n)
			c.tool = "deliver_text_file"
			args = map[string]string{"name": name, "content": body}
		} else {
			out.Content = "已完成。"
		}
	case manualQuestion:
		if n == 0 {
			c.tool = "search_knowledge"
			args = map[string]string{"query": manualQuestion, "mode": "keyword"}
		} else if strings.Contains(c.output, "校正时区") {
			out.Content = "《" + manualTitle + "》" + manualAnswer
		} else {
			out.Content = "缺少手册证据。"
		}
	}
	if c.tool != "" {
		raw, err := json.Marshal(args)
		if err != nil {
			return nil, err
		}
		out.Content = ""
		out.FinishReason = "tool_calls"
		out.ToolCalls = []types.LLMToolCall{{
			ID: fmt.Sprintf("call-%d", n), Type: "function",
			Function: types.FunctionCall{Name: c.tool, Arguments: string(raw)},
		}}
	}
	if c.query == saveNeutralFiles || c.query == manualQuestion {
		m.calls = append(m.calls, c)
	}
	ch := make(chan types.StreamResponse, 1)
	ch <- out
	close(ch)
	return ch, nil
}

func (m *historyGateModel) checkGate(t *testing.T, question string) {
	t.Helper()
	m.lock.Lock()
	defer m.lock.Unlock()
	want := []string{"deliver_text_file", "deliver_text_file", "deliver_text_file", ""}
	if question == manualQuestion {
		want = []string{"search_knowledge", ""}
	}
	require.Len(t, m.calls, len(want))
	require.Contains(t, m.calls[0].available, "search_knowledge")
	for i, c := range m.calls {
		require.Equal(t, question, c.query)
		require.True(t, c.history)
		require.False(t, c.stale)
		require.NotContains(t, c.available, "source_browse")
		require.NotContains(t, c.available, "github_release_lookup")
		require.Equal(t, want[i], c.tool)
		if c.tool != "" {
			require.Contains(t, c.available, c.tool)
		}
	}
	if question == manualQuestion {
		require.Contains(t, m.calls[1].output, "校正时区")
	}
}

// Supply the same deterministic, local model for the search tool's second
// stage. Keep the fixture's retrieval order and expose all matching rows.
func (m *teamModel) GetRerankModel(_ context.Context, id string) (rerank.Reranker, error) {
	if id != m.GetModelID() {
		return nil, fmt.Errorf("unexpected reranker %q", id)
	}
	return m, nil
}

func (*teamModel) Rerank(_ context.Context, _ string, documents []string) ([]rerank.RankResult, error) {
	rows := make([]rerank.RankResult, len(documents))
	for i := range rows {
		rows[i] = rerank.RankResult{Index: i, RelevanceScore: 1}
	}
	return rows, nil
}
