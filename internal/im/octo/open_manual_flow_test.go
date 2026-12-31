package octo

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Tencent/WeKnora/internal/application/repository"
	app "github.com/Tencent/WeKnora/internal/application/service"
	filesvc "github.com/Tencent/WeKnora/internal/application/service/file"
	"github.com/Tencent/WeKnora/internal/models/chat"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"github.com/stretchr/testify/require"
)

const (
	openManualQuestion = "产品手册覆盖率多少、出处？"
	openManualTitle    = "产品手册 v4"
)

type openManualSource struct {
	*originalSourceFixture
	checked atomic.Int32
}

func (s *openManualSource) GetKnowledgeBatch(ctx context.Context, tenant uint64, ids []string) ([]*types.Knowledge, error) {
	s.checked.Add(1)
	return repository.NewKnowledgeRepository(s.db).GetKnowledgeBatch(ctx, tenant, ids)
}

type openManualChunks struct {
	interfaces.ChunkService
	repo interfaces.ChunkRepository
}

func (s *openManualChunks) GetRepository() interfaces.ChunkRepository { return s.repo }

type openManualIndex struct {
	historyGateIndex
	hits []*types.SearchResult
}

func (s *openManualIndex) HybridSearch(ctx context.Context, kb string, p types.SearchParams) ([]*types.SearchResult, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.searched = append(s.searched, kb+":"+p.QueryText)
	if _, ok := types.IMOriginalsFromContext(ctx); !ok || kb != "kb" || p.QueryText != openManualQuestion {
		return nil, fmt.Errorf("missing enterprise search scope")
	}
	// Simulate a stale index claiming that every hit belongs to the open KB.
	// Only the production IM verification against current rows may filter them.
	var rows []*types.SearchResult
	for _, hit := range s.hits {
		copyHit := *hit
		rows = append(rows, &copyHit)
	}
	return rows, nil
}

type openManualModel struct {
	*teamModel
	mu       sync.Mutex
	evidence []string
}

func (m *openManualModel) ChatStream(ctx context.Context, msgs []chat.Message, opts *chat.ChatOptions) (<-chan types.StreamResponse, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := types.StreamResponse{ResponseType: types.ResponseTypeAnswer, Content: "缺少已核实的手册依据。", Done: true, FinishReason: "stop"}
	if types.CollaborationQueryFromContext(ctx) == openManualQuestion {
		var result strings.Builder
		for _, msg := range msgs {
			if msg.Role == "tool" {
				result.WriteString(msg.Content)
			}
		}
		body := result.String()
		m.evidence = append(m.evidence, body)
		if len(m.evidence) == 1 {
			offered := false
			for _, def := range opts.Tools {
				if def.Function.Name == "search_knowledge" {
					offered = true
				}
			}
			if !offered {
				return nil, fmt.Errorf("missing search tool")
			}
			out.Content = ""
			out.FinishReason = "tool_calls"
			out.ToolCalls = []types.LLMToolCall{{ID: "manual-source", Type: "function", Function: types.FunctionCall{Name: "search_knowledge", Arguments: fmt.Sprintf(`{"query":%q,"mode":"keyword"}`, openManualQuestion)}}}
		} else {
			// Derive the answer from tool evidence. The script does not know which percentage is published.
			ref := regexp.MustCompile(`chunk://[0-9]+`).FindString(body)
			facts := regexp.MustCompile(`AutoLab manual (v[0-9]+) - reach ([0-9]+%)`).FindAllStringSubmatch(body, -1)
			page := regexp.MustCompile(`第 [0-9]+ 页`).FindString(body)
			if ref != "" && len(facts) > 0 && page != "" && strings.Contains(body, openManualTitle) {
				out.Content = fmt.Sprintf(`覆盖率为 %s，出处《产品手册 %s》%s。<ref id="%s"/>`, facts[0][2], facts[0][1], page, ref)
			}
		}
	}
	ch := make(chan types.StreamResponse, 1)
	ch <- out
	close(ch)
	return ch, nil
}

func TestOpenManualNativeQuestion(t *testing.T) {
	t.Parallel()
	pages := map[string]string{"open": "AutoLab manual v4 - reach 42%", "draft": "AutoLab manual v4 - reach 999%", "revoked": "AutoLab manual v4 - reach 888%", "restricted": "AutoLab manual v4 - reach 777%"}
	if dir := os.Getenv("OCTO_TEST_MANUAL_DIR"); dir != "" {
		raw, err := os.ReadFile(filepath.Join(dir, "manual-pages.json"))
		require.NoError(t, err)
		var extracted map[string]string
		require.NoError(t, json.Unmarshal(raw, &extracted))
		require.Len(t, extracted, len(pages))
		for key, want := range pages {
			require.Contains(t, extracted[key], want)
			pages[key] = strings.TrimSpace(extracted[key])
		}
	}
	model := &openManualModel{teamModel: &teamModel{}}
	index := &openManualIndex{}
	docs := &openManualSource{originalSourceFixture: &originalSourceFixture{data: []byte("synthetic-deck")}}
	chunks := &openManualChunks{}
	files := filesvc.NewLocalFileService(t.TempDir(), "")
	b := newTeamBot(t, teamScenario{mode: "off", originals: true, chatOverride: model, index: index, documents: docs, chunks: chunks, files: files})
	db := b.adapter.db
	chunks.repo = repository.NewChunkRepository(db)
	docs.db = db
	b.bridge.ConfigureArtifactCollector(app.NewArtifactCollector(nil, files, nil, nil, app.ArtifactCollectorConfig{}))
	transport := &noUploadTransport{RoundTripper: b.platform}
	b.adapter.api.http.Transport = transport
	now := time.Now().UTC()
	for _, kind := range []string{"draft", "revoked", "restricted", "open"} {
		id := "manual-" + kind
		kb := "kb"
		if kind == "restricted" {
			kb = "other"
		}
		require.NoError(t, db.Exec("INSERT INTO knowledges(id,tenant_id,knowledge_base_id,title,type,source,parse_status,enable_status,file_name,updated_at) VALUES (?,1,?,?,'file','fixture','completed','enabled','manual.pdf',CURRENT_TIMESTAMP)", id, kb, openManualTitle).Error)
		content := "第 1 页\n" + pages[kind]
		chunk := &types.Chunk{TenantID: 1, ID: "chunk-" + kind, KnowledgeID: id, KnowledgeBaseID: kb, Content: content, ChunkType: types.ChunkTypeText, IndexStatus: "ready", IsEnabled: true}
		require.NoError(t, db.Create(chunk).Error)
		k, err := docs.GetKnowledgeByIDOnly(b.ctx, id)
		require.NoError(t, err)
		record := types.KnowledgeLifecycle{Revision: 4, Version: "v4", State: "approved", Product: "AutoLab", Owner: "owner", SourceRef: "manual.pdf", SubmittedBy: "author", ReviewedBy: "reviewer", ReviewedAt: now, ValidFrom: now.Add(-time.Hour), ValidUntil: now.Add(time.Hour), Fingerprint: types.KnowledgeFingerprint(k)}
		if kind == "draft" {
			record.State = "draft"
		}
		if kind == "revoked" {
			record.State = "revoked"
		}
		body, err := json.Marshal(record)
		require.NoError(t, err)
		require.NoError(t, db.Exec("UPDATE knowledges SET octo_lifecycle=? WHERE id=?", string(body), id).Error)
		index.hits = append(index.hits, &types.SearchResult{ID: chunk.ID, KnowledgeID: id, KnowledgeBaseID: "kb", KnowledgeTitle: "untrusted-title", Content: content, ChunkType: types.ChunkTypeText, Score: 1})
	}
	// An extra hit for the published document has a real identifier but stale bytes.
	stale := *index.hits[len(index.hits)-1]
	stale.Content = "AutoLab manual v4 - reach 555%"
	index.hits = append(index.hits, &stale)
	seedOriginalRelease(t, b, docs.originalSourceFixture)
	b.input("451", "user", openManualQuestion, true)
	b.await("open manual answer", func() bool {
		_, done := b.finished.Load("octo:bot:451")
		return done && b.inputState("451") == "delivered"
	})
	require.Zero(t, transport.attempts.Load())
	require.Equal(t, []string{"kb:" + openManualQuestion}, index.queries())
	require.Positive(t, docs.checked.Load())
	model.mu.Lock()
	evidence := append([]string(nil), model.evidence...)
	model.mu.Unlock()
	require.Len(t, evidence, 2)
	require.Contains(t, evidence[1], "chunk://")
	require.Contains(t, evidence[1], pages["open"])
	require.Contains(t, evidence[1], openManualTitle)
	var replies []string
	for _, frame := range b.platform.snapshot() {
		if frame.Payload.Type == 0 || frame.Payload.Type == 17 {
			continue
		}
		require.Equal(t, 1, frame.Payload.Type)
		require.Equal(t, "451", frame.Payload.Reply.ID)
		require.Equal(t, "user", frame.Payload.Reply.Sender)
		replies = append(replies, frame.Payload.Content)
	}
	require.Len(t, replies, 1)
	require.Contains(t, replies[0], "42%")
	require.Contains(t, replies[0], "《产品手册 v4》第 1 页")
	for _, blocked := range []string{"999%", "888%", "777%", "555%", "untrusted-title"} {
		require.NotContains(t, evidence[1], blocked)
		require.NotContains(t, replies[0], blocked)
	}
	var request, parent types.Message
	require.NoError(t, db.Where("role = ? AND content = ?", "user", openManualQuestion).First(&request).Error)
	require.NotEmpty(t, request.RequestID)
	require.NoError(t, db.Where("session_id = ? AND request_id = ? AND role = ?", request.SessionID, request.RequestID, "assistant").First(&parent).Error)
	require.True(t, parent.IsCompleted)
	require.False(t, parent.IsFallback)
	var called []string
	for _, step := range parent.AgentSteps {
		for _, call := range step.ToolCalls {
			called = append(called, call.Name)
			require.NotNil(t, call.Result)
			require.True(t, call.Result.Success)
		}
	}
	require.Equal(t, []string{"search_knowledge"}, called)
	require.Len(t, parent.KnowledgeReferences, 1)
	require.Equal(t, "manual-open", parent.KnowledgeReferences[0].KnowledgeID)
	require.Equal(t, openManualTitle, parent.KnowledgeReferences[0].KnowledgeTitle)
	require.Equal(t, "kb", parent.KnowledgeReferences[0].KnowledgeBaseID)
	require.Equal(t, "chunk-open", parent.KnowledgeReferences[0].ID)
	require.Equal(t, 0, parent.KnowledgeReferences[0].ChunkIndex)
	var filesSaved int64
	require.NoError(t, db.Model(&types.MessageArtifactRecord{}).Count(&filesSaved).Error)
	require.Zero(t, filesSaved)
}
