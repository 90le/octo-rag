package service

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
	"strings"
	"testing"

	"github.com/Tencent/WeKnora/internal/event"
	"github.com/Tencent/WeKnora/internal/models/chat"

	"github.com/Tencent/WeKnora/internal/agent"
	"github.com/Tencent/WeKnora/internal/agent/tools"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"github.com/stretchr/testify/require"
)

type historyEvidenceDocuments struct {
	interfaces.KnowledgeService
	doc  *types.Knowledge
	err  error
	tags map[string][]*types.KnowledgeTag
}

func (d *historyEvidenceDocuments) GetKnowledgeBatchWithSharedAccess(context.Context, uint64, []string) ([]*types.Knowledge, error) {
	return []*types.Knowledge{d.doc}, d.err
}

func (d *historyEvidenceDocuments) GetKnowledgeBatch(_ context.Context, tenant uint64, ids []string) ([]*types.Knowledge, error) {
	if d.err != nil {
		return nil, d.err
	}
	if d.doc == nil || d.doc.TenantID != tenant {
		return nil, nil
	}
	for _, id := range ids {
		if id == d.doc.ID {
			return []*types.Knowledge{d.doc}, nil
		}
	}
	return nil, nil
}

func (d *historyEvidenceDocuments) GetKnowledgeTags(context.Context, []string) (map[string][]*types.KnowledgeTag, error) {
	return d.tags, d.err
}

type historyEvidenceChunks struct {
	interfaces.ChunkService
	chunk *types.Chunk
}

func (c *historyEvidenceChunks) GetChunkByIDOnly(context.Context, string) (*types.Chunk, error) {
	return c.chunk, nil
}

func historyEvidenceFixture() (context.Context, *agentHistoryEvidence, *types.SearchResult) {
	ctx := context.WithValue(context.Background(), types.TenantIDContextKey, uint64(7))
	doc := &types.Knowledge{ID: "doc", KnowledgeBaseID: "kb", TenantID: 7, EnableStatus: "enabled"}
	c := &types.Chunk{ID: "block", KnowledgeID: doc.ID, KnowledgeBaseID: "kb", TenantID: 7, Content: "latest", IsEnabled: true}
	h := &agentHistoryEvidence{
		documents: &historyEvidenceDocuments{doc: doc}, chunks: &historyEvidenceChunks{chunk: c},
		targets: types.SearchTargets{&types.SearchTarget{Type: types.SearchTargetTypeKnowledgeBase, TenantID: 7, KnowledgeBaseID: "kb"}},
	}
	return ctx, h, &types.SearchResult{ID: c.ID, KnowledgeID: doc.ID, KnowledgeBaseID: "kb", Content: c.Content}
}

type pageEvidenceDocs struct{ *historyEvidenceDocuments }

func (p pageEvidenceDocs) GetKnowledgeByIDOnly(context.Context, string) (*types.Knowledge, error) {
	return p.doc, p.err
}

type pageEvidenceChunkRepo struct {
	interfaces.ChunkRepository
	chunk *types.Chunk
}

func (p pageEvidenceChunkRepo) ListPagedChunksByKnowledgeID(
	context.Context, uint64, string, *types.Pagination, []types.ChunkType, []string, string, string, string, string, *bool,
) ([]*types.Chunk, int64, error) {
	return []*types.Chunk{p.chunk}, 1, nil
}

type pageEvidenceChunks struct{ *historyEvidenceChunks }

func (p pageEvidenceChunks) GetRepository() interfaces.ChunkRepository {
	return pageEvidenceChunkRepo{chunk: p.chunk}
}

func TestProjectedIMDocumentPagesRequireCurrentVersion(t *testing.T) {
	ctx, h, _ := historyEvidenceFixture()
	ctx = types.WithIMOriginals(types.WithIMKnowledgeScope(ctx, []string{"kb"}), "")
	docs := pageEvidenceDocs{h.documents.(*historyEvidenceDocuments)}
	chunks := pageEvidenceChunks{h.chunks.(*historyEvidenceChunks)}
	c := chunks.chunk
	c.ChunkType = types.ChunkTypeText
	c.ContentRevision = 4
	c.Content = strings.Repeat("正文内容", 2400) + " ![PRIVATE](resource://hidden) <image_ocr>PRIVATE</image_ocr> resource://hidden"
	tool := tools.NewReadDocumentTool(docs, chunks, h.targets)
	result, err := tool.Execute(ctx, json.RawMessage(`{"id":"doc"}`))
	require.NoError(t, err)
	require.True(t, result.Success)
	require.Len(t, result.ResultSources, 1)
	ref := result.ResultSources[0]
	require.Greater(t, len(ref.Content), 8192)
	require.NotContains(t, ref.Content, "PRIVATE")
	require.NotContains(t, ref.Content, "resource://")
	require.NotEqual(t, c.Content, ref.Content)
	proofs := []tools.ResultPageProof{{ID: ref.ID, KnowledgeID: ref.KnowledgeID, KnowledgeBaseID: ref.KnowledgeBaseID, ContentRevision: ref.ContentRevision, Digest: sha256.Sum256([]byte(ref.Content))}}
	require.True(t, h.currentPages(ctx, proofs), "first excerpt")
	require.True(t, h.currentPages(ctx, proofs), "next excerpt")
	require.False(t, h.current(ctx, result.ResultSources), "ordinary history still compares unmodified bytes")
	c.ContentRevision++
	require.False(t, h.currentPages(ctx, proofs))
	c.ContentRevision--
	c.Content = "edited" + c.Content
	require.False(t, h.currentPages(ctx, proofs))
	c.Content = strings.TrimPrefix(c.Content, "edited")
	require.True(t, h.currentPages(ctx, proofs))
	require.False(t, h.currentPages(types.WithIMKnowledgeScope(ctx, []string{"other"}), proofs))
	docs.doc.EnableStatus = "disabled"
	require.False(t, h.currentPages(ctx, proofs))
}

func TestDocumentOnlyPagesRequireCurrentTagScope(t *testing.T) {
	ctx, h, _ := historyEvidenceFixture()
	docs := h.documents.(*historyEvidenceDocuments)
	doc := docs.doc
	doc.FileType = "pdf"
	doc.FileName = "deck.pdf"
	doc.FilePath = "resource://AbCdEfGhIjKlMnOpQrStUv"
	digest := strings.Repeat("a", 64)
	doc.FileHash = digest
	ctx = types.WithIMOriginals(types.WithIMKnowledgeScope(ctx, []string{"kb"}), "release")
	ctx = types.WithIMOriginalCheck(ctx, func(_ context.Context, kb, id, resource string) (string, error) {
		if kb != doc.KnowledgeBaseID || id != doc.ID || resource != doc.FilePath {
			return "", errors.New("wrong original target")
		}
		return digest, nil
	})
	docs.tags = map[string][]*types.KnowledgeTag{
		doc.ID: {{ID: "tag-current"}},
	}
	h.targets = types.SearchTargets{{
		Type: types.SearchTargetTypeKnowledgeBase, TenantID: 7, KnowledgeBaseID: doc.KnowledgeBaseID,
		TagIDs: []string{"tag-current"},
	}}
	proofs := []tools.ResultPageProof{{
		ID: tools.DocumentResultSourceID(doc.ID), KnowledgeID: doc.ID, KnowledgeBaseID: doc.KnowledgeBaseID,
		DocumentVersion: types.KnowledgeDistributionFingerprint(doc), DocumentDigest: digest, DocumentPages: "1",
	}}
	require.True(t, h.currentPages(ctx, proofs))

	docs.tags = map[string][]*types.KnowledgeTag{
		doc.ID: {{ID: "tag-other"}},
	}
	require.False(t, h.currentPages(ctx, proofs), "a document outside the current tag scope must not reuse paged evidence")
}

type (
	resultTestChat    = chat.Chat
	pageDocumentModel struct {
		resultTestChat
		t     *testing.T
		calls int
	}
)

func (m *pageDocumentModel) GetModelID() string   { return "synthetic" }
func (m *pageDocumentModel) GetModelName() string { return "synthetic" }
func (m *pageDocumentModel) ChatStream(_ context.Context, msgs []chat.Message, _ *chat.ChatOptions) (<-chan types.StreamResponse, error) {
	m.calls++
	out := types.StreamResponse{ResponseType: types.ResponseTypeAnswer, Done: true, FinishReason: "tool_calls"}
	name, args := tools.ToolReadDocument, `{"id":"doc"}`
	if m.calls > 1 {
		msg := msgs[len(msgs)-1]
		require.Equal(m.t, "tool", msg.Role)
		require.NotContains(m.t, msg.Content, "PRIVATE")
		require.NotContains(m.t, msg.Content, "resource://hidden")
		if m.calls == 2 {
			require.Contains(m.t, msg.Content, "正文内容")
			key := regexp.MustCompile("result://[a-z0-9-]+").FindString(msg.Content)
			require.NotEmpty(m.t, key)
			name = tools.ToolReadFile
			args = fmt.Sprintf(`{"path":%q,"line_offset":3000}`, key)
		} else {
			require.Contains(m.t, msg.Content, "正文内容")
			require.Contains(m.t, msg.Content, "next_line_offset=")
			out.FinishReason = "stop"
			out.Content = "done"
		}
	}
	if m.calls <= 2 {
		out.ToolCalls = []types.LLMToolCall{{ID: fmt.Sprint(m.calls), Type: "function", Function: types.FunctionCall{Name: name, Arguments: args}}}
	}
	ch := make(chan types.StreamResponse, 1)
	ch <- out
	close(ch)
	return ch, nil
}

func TestIMProjectedDocumentContinuesThroughReadFile(t *testing.T) {
	ctx, h, _ := historyEvidenceFixture()
	ctx = types.WithPrincipalAuthSource(types.WithPrincipal(ctx, types.Principal{Type: types.PrincipalIMUser, ID: "owner"}), types.AuthSourceIM)
	ctx = types.WithIMOriginals(types.WithIMKnowledgeScope(ctx, []string{"kb"}), "")
	docs := pageEvidenceDocs{h.documents.(*historyEvidenceDocuments)}
	chunks := pageEvidenceChunks{h.chunks.(*historyEvidenceChunks)}
	chunks.chunk.ChunkType = types.ChunkTypeText
	chunks.chunk.Content = "![PRIVATE](resource://hidden) <image_ocr>PRIVATE</image_ocr> " + strings.Repeat("正文内容", 2400)
	reg := tools.NewToolRegistry()
	reg.RegisterTool(tools.NewReadDocumentTool(docs, chunks, h.targets))
	reg.RegisterTool(tools.NewReadFileTool(nil))
	model := &pageDocumentModel{t: t}
	e := agent.NewAgentEngine(&types.AgentConfig{MaxIterations: 4, MaxContextTokens: 64000, MaxCompletionTokens: 2048}, model, reg, event.NewEventBus(), nil, nil, "s", "")
	e.EnableResultPages(ctx, "s", "msg", h.currentPages)
	state, err := e.Execute(ctx, "s", "msg", "查阅资料", nil)
	require.NoError(t, err)
	require.True(t, state.IsComplete)
	require.Equal(t, 3, model.calls)
}

type pdfPageDocumentModel struct {
	resultTestChat
	t     *testing.T
	calls int
}

func (m *pdfPageDocumentModel) GetModelID() string   { return "synthetic-pdf" }
func (m *pdfPageDocumentModel) GetModelName() string { return "synthetic-pdf" }
func (m *pdfPageDocumentModel) ChatStream(
	_ context.Context, msgs []chat.Message, _ *chat.ChatOptions,
) (<-chan types.StreamResponse, error) {
	m.calls++
	out := types.StreamResponse{ResponseType: types.ResponseTypeAnswer, Done: true, FinishReason: "tool_calls"}
	name, args := tools.ToolReadDocument, `{"id":"doc","pdf_pages":[15,16]}`
	if m.calls > 1 {
		msg := msgs[len(msgs)-1]
		require.Equal(m.t, "tool", msg.Role)
		require.NotContains(m.t, msg.Content, "Large result omitted")
		require.NotContains(m.t, msg.Content, "PRIVATE")
		if m.calls == 2 {
			require.Contains(m.t, msg.Content, "AAAA")
			key := regexp.MustCompile("result://[a-z0-9-]+").FindString(msg.Content)
			require.NotEmpty(m.t, key)
			name = tools.ToolReadFile
			args = fmt.Sprintf(`{"path":%q,"line_offset":4500}`, key)
		} else {
			require.Contains(m.t, msg.Content, "BBBB")
			require.Contains(m.t, msg.Content, "PAGE2")
			out.FinishReason = "stop"
			out.Content = "done"
		}
	}
	if m.calls <= 2 {
		out.ToolCalls = []types.LLMToolCall{{
			ID: fmt.Sprint(m.calls), Type: "function",
			Function: types.FunctionCall{Name: name, Arguments: args},
		}}
	}
	ch := make(chan types.StreamResponse, 1)
	ch <- out
	close(ch)
	return ch, nil
}

func TestIMPhysicalPDFLargeResultContinuesThroughReadFile(t *testing.T) {
	ctx, h, _ := historyEvidenceFixture()
	ctx = types.WithPrincipalAuthSource(
		types.WithPrincipal(ctx, types.Principal{Type: types.PrincipalIMUser, ID: "owner"}), types.AuthSourceIM,
	)
	doc := h.documents.(*historyEvidenceDocuments).doc
	doc.EnableStatus = "enabled"
	doc.FileType = "pdf"
	doc.FileName = "deck.pdf"
	doc.FilePath = "resource://AbCdEfGhIjKlMnOpQrStUv"
	digest := sha256.Sum256([]byte(doc.ID))
	originalDigest := fmt.Sprintf("%x", digest[:])
	doc.FileHash = originalDigest
	reader := &pdfEvidenceOriginalReader{digest: originalDigest}
	ctx = types.WithIMOriginals(types.WithIMKnowledgeScope(ctx, []string{"kb"}), "release")
	ctx = types.WithKnowledgeOriginals(ctx, reader)
	ctx = types.WithIMOriginalCheck(ctx, func(_ context.Context, kb, id, resource string) (string, error) {
		if kb != doc.KnowledgeBaseID || id != doc.ID || resource != doc.FilePath {
			return "", errors.New("wrong original target")
		}
		return originalDigest, nil
	})
	page1 := strings.Repeat("A", 4095)
	page2 := strings.Repeat("B", 4090) + "PAGE2"
	ctx = types.WithPDFRenderer(ctx, func(_ context.Context, _ io.Reader, _ types.KnowledgeOriginalRef, _ []int) ([]types.PDFPage, error) {
		return []types.PDFPage{
			{Number: 15, Text: page1, Method: "render"},
			{Number: 16, Text: page2, Method: "render"},
		}, nil
	})

	docs := pageEvidenceDocs{h.documents.(*historyEvidenceDocuments)}
	reg := tools.NewToolRegistry()
	reg.RegisterTool(tools.NewReadDocumentTool(docs, nil, h.targets).ForOriginals(ctx))
	reg.RegisterTool(tools.NewReadFileTool(nil))
	model := &pdfPageDocumentModel{t: t}
	e := agent.NewAgentEngine(
		&types.AgentConfig{MaxIterations: 4, MaxContextTokens: 64000, MaxCompletionTokens: 2048},
		model, reg, event.NewEventBus(), nil, nil, "s", "",
	)
	e.EnableResultPages(ctx, "s", "msg", h.currentPages)
	state, err := e.Execute(ctx, "s", "msg", "读取 PDF 两页", nil)
	require.NoError(t, err)
	require.True(t, state.IsComplete)
	require.Equal(t, 3, model.calls)
}

func TestAgentHistoryCurrentEvidence(t *testing.T) {
	for _, tc := range []string{"valid", "revoked", "disabled", "edited", "checkpoint", "uncited_tool", "ordinary", "agent_scope", "im_scope", "app_scope", "failed", "wrong_owner", "revision", "mixed", "plain_checkpoint"} {
		t.Run(tc, func(t *testing.T) {
			ctx, h, ref := historyEvidenceFixture()
			rows := storedTurns(3)
			repo := &historyRepo{rows: rows}
			h.MessageRepository = repo
			msg := rows[3]
			msg.KnowledgeReferences = types.References{ref}
			msg.AgentSteps = types.AgentSteps{{ToolCalls: []types.ToolCall{{Name: tools.ToolSearchKnowledge, Result: &types.ToolResult{Success: true, Output: "uncited-output"}}}}}
			docs := h.documents.(*historyEvidenceDocuments)
			chunk := h.chunks.(*historyEvidenceChunks).chunk
			switch tc {
			case "revoked":
				docs.doc = nil
			case "disabled":
				docs.doc.EnableStatus = "disabled"
			case "edited":
				chunk.Content = "edited"
			case "checkpoint":
				repo.checkpoint = checkpointOn(msg, "sensitive-summary")
				docs.doc = nil
			case "uncited_tool":
				msg.KnowledgeReferences = nil
			case "ordinary", "plain_checkpoint":
				msg.AgentSteps = nil
				msg.KnowledgeReferences = nil
				if tc == "plain_checkpoint" {
					repo.checkpoint = checkpointOn(msg, "ordinary-summary")
				}
			case "agent_scope":
				h.targets = nil
			case "im_scope":
				ctx = types.WithIMKnowledgeScope(ctx, []string{"other"})
			case "app_scope":
				ctx = types.WithTenantAPIKeyScope(ctx, types.TenantAPIKeyScope{KnowledgeBaseIDs: types.StringArray{"other"}})
			case "failed":
				docs.err = errors.New("unavailable")
			case "wrong_owner":
				chunk.TenantID = 8
			case "revision":
				chunk.ContentRevision++
			case "mixed":
				msg.KnowledgeReferences = append(msg.KnowledgeReferences, &types.SearchResult{ID: "unknown", KnowledgeID: "private", KnowledgeBaseID: "private"})
			}
			got, _, err := LoadAgentHistory(ctx, h, "session", 10000, true)
			require.NoError(t, err)
			text := contents(got)
			require.Contains(t, text, "answer 3")
			require.NotContains(t, strings.Join(text, " "), "uncited-output")
			require.NotContains(t, strings.Join(text, " "), "sensitive-summary")
			if tc == "valid" || tc == "ordinary" {
				require.Contains(t, text, "answer 2")
				for _, m := range got {
					if m.Content == "answer 2" {
						require.Equal(t, tc == "valid", m.NoCheckpoint, "authorized knowledge must not become unscoped history")
					}
				}
			} else {
				require.NotContains(t, text, "answer 2")
			}
			if tc == "plain_checkpoint" {
				require.Contains(t, text[0], "ordinary-summary")
			} else {
				require.Contains(t, text, "answer 1")
			}
			require.Equal(t, "answer 2", msg.Content)
			require.True(t, msg.IsCompleted)
		})
	}
}

func TestAgentResumeCurrentEvidence(t *testing.T) {
	ctx, h, ref := historyEvidenceFixture()
	snapshot := agent.RunSnapshot{Version: agent.RunSnapshotVersion}
	validate := func() error {
		raw, err := json.Marshal(snapshot)
		require.NoError(t, err)
		return h.validateResume(ctx, raw)
	}
	require.NoError(t, validate())
	snapshot.KnowledgeRefs = []*types.SearchResult{ref}
	require.NoError(t, validate())
	h.targets = nil
	require.Error(t, validate())
	snapshot.KnowledgeRefs = nil
	snapshot.PendingRound.Step.ToolCalls = []types.ToolCall{{Name: tools.ToolReadDocument}}
	require.Error(t, validate())
	require.Error(t, h.validateResume(ctx, []byte("invalid")))
}

func TestCurrentStreamReferences(t *testing.T) {
	ctx, h, r := historyEvidenceFixture()
	s := &sessionService{knowledgeService: h.documents, chunkService: h.chunks}
	refs := types.References{r}
	docs := h.documents.(*historyEvidenceDocuments)
	docs.doc.Title = "current"
	c := h.chunks.(*historyEvidenceChunks).chunk
	c.ImageInfo = "current-image"
	r.ImageInfo = "old-image"
	r.Metadata = map[string]string{"private": "old"}
	ctx = types.WithTenantAPIKeyScope(ctx, types.TenantAPIKeyScope{KnowledgeBaseIDs: types.StringArray{"kb"}})
	got, ok := s.CurrentStreamReferences(ctx, refs)
	require.True(t, ok)
	require.Equal(t, "current", got[0].KnowledgeTitle)
	require.Equal(t, "current-image", got[0].ImageInfo)
	require.Empty(t, got[0].Metadata)
	require.Equal(t, "old-image", r.ImageInfo)
	_, ok = s.CurrentStreamReferences(types.WithIMKnowledgeScope(ctx, []string{"other"}), refs)
	require.False(t, ok)
	_, ok = s.CurrentStreamReferences(types.WithTenantAPIKeyScope(ctx, types.TenantAPIKeyScope{KnowledgeBaseIDs: types.StringArray{"other"}}), refs)
	require.False(t, ok)
	c.Content = "edited"
	_, ok = s.CurrentStreamReferences(ctx, refs)
	require.False(t, ok)
	c.Content = r.Content
	docs.doc.EnableStatus = "disabled"
	_, ok = s.CurrentStreamReferences(ctx, refs)
	require.False(t, ok)
	docs.doc = nil
	_, ok = s.CurrentStreamReferences(ctx, refs)
	require.False(t, ok)
}
