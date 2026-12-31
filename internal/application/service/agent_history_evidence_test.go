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
	"time"

	"github.com/Tencent/WeKnora/internal/event"
	"github.com/Tencent/WeKnora/internal/models/chat"

	"github.com/Tencent/WeKnora/internal/agent"
	"github.com/Tencent/WeKnora/internal/agent/collaboration"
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

func TestAgentHistoryProjectedIMPagesRequireLiveText(t *testing.T) {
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
	require.True(t, h.current(ctx, result.ResultSources))
	c.ContentRevision++
	require.True(t, h.currentPages(ctx, proofs))
	c.ContentRevision--
	c.Content = "edited" + c.Content
	require.True(t, h.currentPages(ctx, proofs))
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
	valid := proofs[0]
	proofs[0].DocumentDigest = strings.Repeat("b", 64)
	require.False(t, h.currentPages(ctx, proofs))
	proofs[0] = valid
	proofs[0].DocumentVersion = strings.Repeat("c", 64)
	require.False(t, h.currentPages(ctx, proofs))
	proofs[0] = valid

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
	for _, tc := range []string{"valid", "revoked", "disabled", "edited", "checkpoint", "uncited_tool", "ordinary", "agent_scope", "im_unrelated_scope", "im_scope", "app_scope", "failed", "wrong_owner", "revision", "mixed", "plain_checkpoint"} {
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
				msg.ExecutionContext.ResultSourceProof = nil
			case "ordinary", "plain_checkpoint":
				msg.AgentSteps = nil
				msg.KnowledgeReferences = nil
				if tc == "plain_checkpoint" {
					repo.checkpoint = checkpointOn(msg, "ordinary-summary")
				}
			case "agent_scope":
				h.targets = nil
			case "im_unrelated_scope":
				// An unrelated open-library change must not invalidate an
				// answer whose actual cited source is still current and allowed.
				ctx = types.WithIMKnowledgeScope(ctx, []string{"kb", "unrelated"})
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
			if tc == "valid" || tc == "edited" || tc == "revision" || tc == "ordinary" || tc == "im_unrelated_scope" || tc == "uncited_tool" {
				require.Contains(t, text, "answer 2")
				for _, m := range got {
					if m.Content == "answer 2" {
						require.Equal(t, tc != "ordinary", m.NoCheckpoint, "authorized knowledge must not become unscoped history")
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

func TestLoadedHistorySourcesBindOnlyReplayedKnowledgeTurns(t *testing.T) {
	ctx, h, ref := historyEvidenceFixture()
	rows := storedTurns(3)
	repo := &historyRepo{rows: rows}
	h.MessageRepository = repo
	msg := rows[3]
	msg.KnowledgeReferences = types.References{ref}
	msg.AgentSteps = types.AgentSteps{{ToolCalls: []types.ToolCall{{
		Name: tools.ToolSearchKnowledge, Result: &types.ToolResult{Success: true, Output: "uncited-output"},
	}}}}
	loaded, _, err := LoadAgentHistory(ctx, h, "session", 10000, true)
	require.NoError(t, err)
	sources := h.loadedHistorySources(loaded)
	expected, ok := agent.ResumeSourceFromReference(ref)
	require.True(t, ok)
	require.Equal(t, []types.ResumeSource{expected}, sources)
	for _, message := range loaded {
		if message.TurnID == msg.ID {
			require.True(t, message.NoCheckpoint,
				"replayed knowledge must never be folded into a source-less checkpoint")
		}
	}

	var withoutKnowledgeTurn []chat.Message
	for _, message := range loaded {
		if message.TurnID != msg.ID {
			withoutKnowledgeTurn = append(withoutKnowledgeTurn, message)
		}
	}
	require.Empty(t, h.loadedHistorySources(withoutKnowledgeTurn),
		"a loaded turn's sources must not leak into other turns")

	// Once the source is revoked, the answer is blanked and the turn is not
	// replayed, so its old source must not enter the new turn's proof.
	h.documents.(*historyEvidenceDocuments).doc.EnableStatus = "disabled"
	loaded, _, err = LoadAgentHistory(ctx, h, "session", 10000, true)
	require.NoError(t, err)
	require.Empty(t, h.loadedHistorySources(loaded))
	require.NotContains(t, contents(loaded), "answer 2")
	h.documents.(*historyEvidenceDocuments).doc.EnableStatus = "enabled"

	// A completed turn whose tool steps touched knowledge without persisted
	// chunk citations (e.g. wiki_search / list_documents / resource read) still
	// replays its user+assistant exchange while stripping raw AgentSteps and
	// keeping NoCheckpoint=true; it does not forge chunk resume sources.
	msg.KnowledgeReferences = nil
	msg.ExecutionContext.ResultSourceProof = nil
	msg.AgentSteps = types.AgentSteps{{ToolCalls: []types.ToolCall{{
		Name: tools.ToolReadFile, Args: map[string]interface{}{"path": "resource://AbCdEfGhIjKlMnOpQrStUv"},
		Result: &types.ToolResult{
			Success: true, Output: "resource-only knowledge",
			SourceProof: &types.ToolSourceProof{Complete: true, Sources: []types.ResumeSource{{
				Kind: types.ResumeSourceKindResource, KnowledgeBaseID: "kb", KnowledgeID: "doc",
				ResourceRef: "resource://AbCdEfGhIjKlMnOpQrStUv", Digest: strings.Repeat("a", 64),
			}}},
		},
	}}}}
	loaded, _, err = LoadAgentHistory(ctx, h, "session", 10000, true)
	require.NoError(t, err)
	require.Empty(t, h.loadedHistorySources(loaded))
	require.Contains(t, contents(loaded), "answer 2")
	require.NotContains(t, strings.Join(contents(loaded), " "), "resource-only knowledge")
	for _, message := range loaded {
		if message.TurnID == msg.ID {
			require.True(t, message.NoCheckpoint)
		}
	}
}

func TestThreeTurnInheritedSourceProofIsRevalidated(t *testing.T) {
	source := types.ResumeSource{
		Kind: types.ResumeSourceKindChunk, KnowledgeBaseID: "kb", KnowledgeID: "doc",
		ChunkID: "block", ContentRevision: 0, Digest: fmt.Sprintf("%x", sha256.Sum256([]byte("latest"))),
	}
	rowsFor := func() []*types.Message {
		roundOne := "round one reads kb-a and records fact A"
		roundTwo := "round two repeats the inherited fact A without tools"
		proofOne := collaboration.SealStoredResultSourceProof(&types.ResultSourceProof{
			Version: types.ResultSourceProofVersion, Complete: true,
			Authority: types.SourceProofAuthorityRuntime, Sources: []types.ResumeSource{source},
		}, roundOne)
		proofTwo := collaboration.SealStoredResultSourceProof(&types.ResultSourceProof{
			Version: types.ResultSourceProofVersion, Complete: true,
			Authority: types.SourceProofAuthorityRuntime, Sources: []types.ResumeSource{source},
		}, roundTwo)
		return []*types.Message{
			{
				ID: "u1", RequestID: "r1", Role: "user", Content: "question one",
				IsCompleted: true, CreatedAt: historyBase,
			},
			{
				ID: "a1", RequestID: "r1", Role: "assistant", Content: roundOne,
				IsCompleted: true, CreatedAt: historyBase.Add(time.Second),
				ExecutionContext: types.MessageExecutionContext{ResultSourceProof: proofOne},
			},
			{
				ID: "u2", RequestID: "r2", Role: "user", Content: "restate it",
				IsCompleted: true, CreatedAt: historyBase.Add(2 * time.Second),
			},
			{
				ID: "a2", RequestID: "r2", Role: "assistant", Content: roundTwo,
				IsCompleted: true, CreatedAt: historyBase.Add(3 * time.Second),
				ExecutionContext: types.MessageExecutionContext{ResultSourceProof: proofTwo},
			},
		}
	}
	for _, tc := range []struct {
		name      string
		mutate    func(*agentHistoryEvidence)
		wantFacts bool
	}{
		{
			name: "unrelated open library addition keeps continuity",
			mutate: func(h *agentHistoryEvidence) {
				h.targets = append(h.targets, &types.SearchTarget{
					Type: types.SearchTargetTypeKnowledgeBase, TenantID: 7, KnowledgeBaseID: "unrelated",
				})
			},
			wantFacts: true,
		},
		{
			name: "revoked library A removes inherited turn",
			mutate: func(h *agentHistoryEvidence) {
				h.documents.(*historyEvidenceDocuments).doc.EnableStatus = "disabled"
			},
		},
		{
			name: "changed chunk revision keeps inherited turn", wantFacts: true,
			mutate: func(h *agentHistoryEvidence) {
				h.chunks.(*historyEvidenceChunks).chunk.ContentRevision++
			},
		},
		{
			name: "changed chunk digest keeps inherited turn", wantFacts: true,
			mutate: func(h *agentHistoryEvidence) {
				h.chunks.(*historyEvidenceChunks).chunk.Content = "latest but edited"
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, h, _ := historyEvidenceFixture()
			rows := rowsFor()
			h.MessageRepository = &historyRepo{rows: rows}
			tc.mutate(h)
			loaded, _, err := LoadAgentHistory(ctx, h, "session", 10000, true)
			require.NoError(t, err)
			text := strings.Join(contents(loaded), "\n")
			if tc.wantFacts {
				require.Contains(t, text, "round two repeats the inherited fact A")
				require.Contains(t, text, "round one reads kb-a")
				require.Equal(t, []types.ResumeSource{source}, h.loadedHistorySources(loaded))
			} else {
				require.NotContains(t, text, "round two repeats the inherited fact A")
				require.NotContains(t, text, "round one reads kb-a")
				require.Empty(t, h.loadedHistorySources(loaded),
					"failed validation must not create a Complete proof with sources")
			}
		})
	}
}

func TestHistoricalProofFollowsLiveKBBoundary(t *testing.T) {
	t.Run("completed plain answer without proof replays cleanly", func(t *testing.T) {
		ctx, h, _ := historyEvidenceFixture()
		ctx = types.WithCollaborationQuery(ctx, "还有一个文件呢？")
		rows := storedTurns(2)
		rows[2].Content = "plain question without proof"
		rows[3].Content = "plain answer without proof"
		rows[3].ExecutionContext.ResultSourceProof = nil
		h.MessageRepository = &historyRepo{rows: rows}
		loaded, _, err := LoadAgentHistory(ctx, h, "session", 10000, true)
		require.NoError(t, err)
		require.Contains(t, contents(loaded), "plain question without proof")
		require.Contains(t, contents(loaded), "plain answer without proof")
	})
	t.Run("shifted answer digest after IM suffix still checks recorded sources live", func(t *testing.T) {
		ctx, h, ref := historyEvidenceFixture()
		ctx = types.WithCollaborationQuery(ctx, "还有一个文件呢？")
		source, ok := agent.ResumeSourceFromReference(ref)
		require.True(t, ok)
		message := &types.Message{
			ID: "a1", RequestID: "r1", Role: "assistant", Content: "derived from kb-a",
			IsCompleted: true, CreatedAt: historyBase.Add(time.Second),
			ExecutionContext: types.MessageExecutionContext{ResultSourceProof: &types.ResultSourceProof{
				Version: types.ResultSourceProofVersion, Complete: true,
				Authority: types.SourceProofAuthorityRuntime, Sources: []types.ResumeSource{source},
			}},
		}
		collaboration.FinalizeMessageSourceProof(message)
		// Simulate an IM delivery receipt suffix appended after sealing.
		message.Content += "\n\n已发送附件 report.pdf。"
		rows := []*types.Message{
			{
				ID: "u1", RequestID: "r1", Role: "user", Content: "question",
				IsCompleted: true, CreatedAt: historyBase,
			},
			message,
		}
		h.MessageRepository = &historyRepo{rows: rows}

		// Authorized live source: turn replays with sources tracked.
		loaded, _, err := LoadAgentHistory(ctx, h, "session", 10000, true)
		require.NoError(t, err)
		require.Contains(t, contents(loaded), message.Content)
		require.Equal(t, []types.ResumeSource{source}, h.loadedHistorySources(loaded))

		// Revoked live source: turn is still masked/closed.
		h.documents.(*historyEvidenceDocuments).doc.EnableStatus = "disabled"
		loaded, _, err = LoadAgentHistory(ctx, h, "session", 10000, true)
		require.NoError(t, err)
		require.NotContains(t, contents(loaded), message.Content)
		require.Empty(t, h.loadedHistorySources(loaded))
	})
	t.Run("source-free sealed answer remains eligible", func(t *testing.T) {
		ctx, h, _ := historyEvidenceFixture()
		rows := storedTurns(2)
		rows[3].Content = "new plain answer with no knowledge sources"
		sealHistoryProof(rows[3])
		h.MessageRepository = &historyRepo{rows: rows}
		loaded, _, err := LoadAgentHistory(ctx, h, "session", 10000, true)
		require.NoError(t, err)
		require.Contains(t, contents(loaded), "new plain answer with no knowledge sources")
		require.Empty(t, h.loadedHistorySources(loaded))
	})
}

func TestClosedHistoryRetainsOnlyQuestionForExplicitRetry(t *testing.T) {
	rowsFor := func(ref *types.SearchResult) []*types.Message {
		return []*types.Message{
			{
				ID: "u1", RequestID: "r1", Role: "user", Content: "revoked retry question",
				IsCompleted: true, CreatedAt: historyBase,
				Attachments: types.MessageAttachments{{
					ID: "legacy-doc", FileName: "report.pdf", ContentMode: types.AttachmentContentModeFull,
					Content: "SECRET_ATTACHMENT_BODY",
				}},
			},
			{
				ID: "a1", RequestID: "r1", Role: "assistant", Content: "revoked derived secret answer",
				IsCompleted: true, CreatedAt: historyBase.Add(time.Second),
				KnowledgeReferences: types.References{ref},
				AgentSteps: types.AgentSteps{{ToolCalls: []types.ToolCall{{
					Name: tools.ToolSearchKnowledge, Result: &types.ToolResult{Success: true, Output: "SECRET_TOOL_OUTPUT"},
				}}}},
			},
		}
	}
	t.Run("ordinary request omits the revoked turn", func(t *testing.T) {
		ctx, h, ref := historyEvidenceFixture()
		h.documents.(*historyEvidenceDocuments).doc.EnableStatus = "disabled"
		ctx = types.WithCollaborationQuery(ctx, "new unrelated question")
		h.MessageRepository = &historyRepo{rows: rowsFor(ref)}
		loaded, _, err := LoadAgentHistory(ctx, h, "session", 10000, true)
		require.NoError(t, err)
		require.Empty(t, contents(loaded))
		require.Empty(t, h.loadedHistorySources(loaded))
	})
	t.Run("explicit retry keeps question and attachment reference only", func(t *testing.T) {
		ctx, h, ref := historyEvidenceFixture()
		h.documents.(*historyEvidenceDocuments).doc.EnableStatus = "disabled"
		ctx = types.WithCollaborationQuery(ctx, "请重试上一个问题")
		rows := rowsFor(ref)
		h.MessageRepository = &historyRepo{rows: rows}
		loaded, _, err := LoadAgentHistory(ctx, h, "session", 10000, true)
		require.NoError(t, err)
		require.Len(t, loaded, 2)
		require.Contains(t, loaded[0].Content, "revoked retry question")
		require.Contains(t, loaded[0].Content, types.AttachmentPath("legacy-doc"))
		require.Contains(t, loaded[0].Content, "report.pdf")
		require.Equal(t, historicalClosedTurn, loaded[1].Content)
		joined := strings.Join(contents(loaded), "\n")
		require.NotContains(t, joined, "revoked derived secret answer")
		require.NotContains(t, joined, "SECRET_ATTACHMENT_BODY")
		require.NotContains(t, joined, "SECRET_TOOL_OUTPUT")
		require.Empty(t, h.loadedHistorySources(loaded))
		require.Nil(t, rows[1].ExecutionContext.ResultSourceProof,
			"closing revoked history must never manufacture a source proof")
	})
}

func TestAgentResumeCurrentEvidence(t *testing.T) {
	ctx, h, ref := historyEvidenceFixture()
	targets := h.targets
	sum := sha256.Sum256([]byte(ref.Content))
	source := types.ResumeSource{
		KnowledgeBaseID: ref.KnowledgeBaseID, KnowledgeID: ref.KnowledgeID, ChunkID: ref.ID,
		ContentRevision: ref.ContentRevision, Digest: fmt.Sprintf("%x", sum),
	}
	snapshot := agent.RunSnapshot{
		Version:               agent.RunSnapshotVersion,
		SourceManifestVersion: agent.RunSourceManifestVersion,
		CompletedSteps: []types.AgentStep{{
			ToolCalls: []types.ToolCall{{
				ID: "call-search", Name: tools.ToolSearchKnowledge,
				Result: &types.ToolResult{Success: true, Output: "latest"},
			}},
		}},
		SourceManifest: []types.StepSourceEvidence{{
			Step: 0, Call: 0, ToolCallID: "call-search", ToolName: tools.ToolSearchKnowledge,
			Complete:     true,
			ResultDigest: agent.ToolResultDigest(&types.ToolResult{Success: true, Output: "latest"}),
			Sources:      []types.ResumeSource{source},
		}},
	}
	validate := func() error {
		raw, err := json.Marshal(snapshot)
		require.NoError(t, err)
		return h.validateResume(ctx, raw)
	}
	require.NoError(t, validate())

	chunk := h.chunks.(*historyEvidenceChunks).chunk
	chunk.ContentRevision++
	require.NoError(t, validate())
	chunk.ContentRevision--
	chunk.Content = "edited"
	require.NoError(t, validate())
	chunk.Content = ref.Content

	docs := h.documents.(*historyEvidenceDocuments)
	doc := docs.doc
	docs.doc = nil
	require.Error(t, validate(), "a deleted document cannot be replayed")
	docs.doc = doc
	docs.doc.EnableStatus = "disabled"
	require.Error(t, validate(), "a withdrawn document cannot be replayed")
	docs.doc.EnableStatus = "enabled"
	chunk.IsEnabled = false
	require.Error(t, validate(), "a deleted or disabled chunk cannot be replayed")
	chunk.IsEnabled = true
	require.Error(t, validateResumeFrom(types.WithIMKnowledgeScope(ctx, []string{"other"}), h, snapshot),
		"revoking the source KB must invalidate the resumed excerpt")

	snapshot.SourceManifest[0].Complete = false
	require.Error(t, validate())
	snapshot.SourceManifest[0].Complete = true
	h.targets = nil
	require.Error(t, validate())
	h.targets = targets

	legacy := agent.RunSnapshot{Version: agent.RunSnapshotVersion, PendingRound: agent.PendingRound{
		Step: types.AgentStep{ToolCalls: []types.ToolCall{{Name: tools.ToolReadDocument}}},
	}}
	require.Error(t, validateResumeFrom(ctx, h, legacy), "pre-manifest knowledge history must fail closed")
	withRefs := agent.RunSnapshot{Version: agent.RunSnapshotVersion, KnowledgeRefs: []*types.SearchResult{ref}}
	require.Error(t, validateResumeFrom(ctx, h, withRefs), "pre-manifest references have no source proof")
	empty := agent.RunSnapshot{Version: agent.RunSnapshotVersion}
	require.NoError(t, validateResumeFrom(ctx, h, empty))
	snapshot.PendingRound.Step.ToolCalls = []types.ToolCall{{Name: tools.ToolReadDocument}}
	require.Error(t, validateResumeFrom(ctx, h, snapshot))
	require.Error(t, h.validateResume(ctx, []byte("invalid")))
}

func TestSessionValidateResumeSourcesBuildsCurrentTargets(t *testing.T) {
	ctx, h, ref := historyEvidenceFixture()
	sum := sha256.Sum256([]byte(ref.Content))
	source := types.ResumeSource{
		KnowledgeBaseID: ref.KnowledgeBaseID, KnowledgeID: ref.KnowledgeID, ChunkID: ref.ID,
		ContentRevision: ref.ContentRevision, Digest: fmt.Sprintf("%x", sum),
	}
	s := &sessionService{
		knowledgeService:     h.documents,
		chunkService:         h.chunks,
		knowledgeBaseService: &fakeAgentKnowledgeBaseService{kb: &types.KnowledgeBase{ID: "kb", TenantID: 7}},
	}
	req := &types.QARequest{KnowledgeBaseIDs: []string{"kb"}}
	require.NoError(t, s.ValidateResumeSources(ctx, req, []types.ResumeSource{source}))
	require.Error(t, s.ValidateResumeSources(ctx, &types.QARequest{
		KnowledgeBaseIDs: []string{"kb"}, KnowledgeIDs: []string{"another-doc"},
	}, []types.ResumeSource{source}))
	require.Error(t, s.ValidateResumeSources(types.WithIMKnowledgeScope(ctx, []string{"other"}), req, []types.ResumeSource{source}))

	chunk := h.chunks.(*historyEvidenceChunks).chunk
	chunk.ContentRevision++
	require.NoError(t, s.ValidateResumeSources(ctx, req, []types.ResumeSource{source}))
}

func validateResumeFrom(ctx context.Context, h *agentHistoryEvidence, snapshot agent.RunSnapshot) error {
	raw, err := json.Marshal(snapshot)
	if err != nil {
		return err
	}
	return h.validateResume(ctx, raw)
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
	c.ContentRevision++
	got, ok = s.CurrentStreamReferences(ctx, refs)
	require.True(t, ok)
	require.Equal(t, c.Content, got[0].Content)
	require.Equal(t, c.ContentRevision, got[0].ContentRevision)
	c.Content = r.Content
	docs.doc.EnableStatus = "disabled"
	_, ok = s.CurrentStreamReferences(ctx, refs)
	require.False(t, ok)
	docs.doc = nil
	_, ok = s.CurrentStreamReferences(ctx, refs)
	require.False(t, ok)
}

func TestAgentHistoryCheckpointTracksValidatedSources(t *testing.T) {
	for _, tc := range []string{"deleted", "disabled", "draft", "moved", "unbound", "chunk deleted", "chunk disabled", "plain without proof"} {
		t.Run(tc, func(t *testing.T) {
			ctx, h, ref := historyEvidenceFixture()
			rows := storedTurns(3)
			rows[1].KnowledgeReferences = types.References{ref}
			h.MessageRepository = &historyRepo{rows: rows, checkpoint: checkpointOn(rows[3], "retrieval summary")}
			chunk := h.chunks.(*historyEvidenceChunks).chunk
			chunk.Content = "synchronized"
			chunk.ContentRevision++
			loaded, _, err := LoadAgentHistory(ctx, h, "session", 10000, true)
			require.NoError(t, err)
			require.Contains(t, loaded[0].Content, "retrieval summary")
			sources := h.loadedHistorySources(loaded)
			require.Len(t, sources, 1)
			require.Equal(t, chunk.ContentRevision, sources[0].ContentRevision)
			require.Empty(t, h.loadedHistorySources(loaded[1:]))
			doc := h.documents.(*historyEvidenceDocuments).doc
			switch tc {
			case "deleted":
				doc.DeletedAt.Valid = true
			case "disabled":
				doc.EnableStatus = "disabled"
			case "draft":
				doc.Type = types.KnowledgeTypeManual
				require.NoError(t, doc.SetManualMetadata(types.NewManualKnowledgeMetadata("draft", types.ManualKnowledgeStatusDraft, 1)))
			case "moved":
				doc.KnowledgeBaseID = "other"
			case "unbound":
				ctx = types.WithIMKnowledgeScope(ctx, []string{"other"})
			case "chunk deleted":
				chunk.DeletedAt.Valid = true
			case "chunk disabled":
				chunk.IsEnabled = false
			case "plain without proof":
				rows[1].KnowledgeReferences = nil
				rows[1].ExecutionContext.ResultSourceProof = nil
			}
			if tc != "plain without proof" {
				require.False(t, h.resumeSourcesCurrent(ctx, sources))
			}
			loaded, _, err = LoadAgentHistory(ctx, h, "session", 10000, true)
			require.NoError(t, err)
			text := strings.Join(contents(loaded), " ")
			if tc == "plain without proof" {
				require.Contains(t, text, "retrieval summary")
				require.Contains(t, text, "answer 3")
				require.Empty(t, h.loadedHistorySources(loaded))
				return
			}
			require.NotContains(t, text, "retrieval summary")
			require.NotContains(t, text, "answer 1")
			require.Contains(t, text, "answer 2")
			require.Empty(t, h.loadedHistorySources(loaded))
		})
	}
}

func TestAgentHistoryCheckpointRevalidatesOriginal(t *testing.T) {
	ctx, h, _ := historyEvidenceFixture()
	rows := storedTurns(2)
	original := types.ResumeSource{
		Kind: types.ResumeSourceKindResource, KnowledgeBaseID: "kb", KnowledgeID: "doc", ResourceID: "resource",
		ResourceRef: "original://opaque", ResourceKind: "original", DocumentRevision: "v1", Digest: strings.Repeat("a", 64),
	}
	rows[1].ExecutionContext.ResultSourceProof = collaboration.SealStoredResultSourceProof(&types.ResultSourceProof{
		Version: types.ResultSourceProofVersion, Complete: true, Authority: types.SourceProofAuthorityRuntime, Sources: []types.ResumeSource{original},
	}, rows[1].Content)
	h.MessageRepository = &historyRepo{rows: rows, checkpoint: checkpointOn(rows[1], "original summary")}
	current := original
	h.extensions = func(_ context.Context, _ *types.QARequest, _ types.SearchTargets, sources []types.ResumeSource) error {
		if len(sources) != 1 || sources[0] != current {
			return errResumeKnowledgeUnavailable
		}
		return nil
	}
	loaded, _, err := LoadAgentHistory(ctx, h, "session", 10000, true)
	require.NoError(t, err)
	require.Contains(t, loaded[0].Content, "original summary")
	require.Equal(t, []types.ResumeSource{original}, h.loadedHistorySources(loaded))
	current.Digest = strings.Repeat("b", 64)
	for range 2 {
		loaded, _, err = LoadAgentHistory(ctx, h, "session", 10000, true)
		require.NoError(t, err)
		require.NotContains(t, strings.Join(contents(loaded), " "), "original summary")
		require.NotContains(t, contents(loaded), "answer 1")
		require.Empty(t, h.loadedHistorySources(loaded))
		current = original
		current.DocumentRevision = "v2"
	}
}

func TestAgentHistoryCheckpointSourceLimit(t *testing.T) {
	ctx, h, _ := historyEvidenceFixture()
	rows := storedTurns(2)
	h.MessageRepository = &historyRepo{rows: rows, checkpoint: checkpointOn(rows[3], "bounded summary")}
	h.extensions = func(context.Context, *types.QARequest, types.SearchTargets, []types.ResumeSource) error { return nil }
	sources := make([]types.ResumeSource, maxResumeSourceProofs+1)
	for i := range sources {
		sources[i] = types.ResumeSource{Kind: types.ResumeSourceKindDocument, KnowledgeBaseID: "kb", KnowledgeID: fmt.Sprintf("doc-%d", i), DocumentRevision: "v1", Digest: strings.Repeat("a", 64)}
	}
	bind := func(row *types.Message, refs []types.ResumeSource) {
		row.ExecutionContext.ResultSourceProof = collaboration.SealStoredResultSourceProof(&types.ResultSourceProof{
			Version: types.ResultSourceProofVersion, Complete: true, Authority: types.SourceProofAuthorityRuntime, Sources: refs,
		}, row.Content)
	}
	bind(rows[1], sources[:maxResumeSourceProofs])
	bind(rows[3], sources[:1])
	cp, err := h.GetLatestContextCheckpoint(ctx, "session")
	require.NoError(t, err)
	require.NotNil(t, cp)
	require.Len(t, h.checkpointSources, maxResumeSourceProofs)
	bind(rows[3], sources[maxResumeSourceProofs:])
	cp, err = h.GetLatestContextCheckpoint(ctx, "session")
	require.NoError(t, err)
	require.Nil(t, cp)
	require.Empty(t, h.checkpointSources)
}

func TestMultiTurnKBAndWikiHistoryWithoutCompleteProof(t *testing.T) {
	channels := []struct {
		name     string
		scopedIM bool
	}{
		{name: "web", scopedIM: false},
		{name: "scoped_im", scopedIM: true},
	}
	cases := []struct {
		name         string
		toolName     string
		withRefs     bool
		withImages   bool
		proof        *types.ResultSourceProof
		expectSource bool
	}{
		{
			name:     "wiki_search_incomplete_proof_no_refs",
			toolName: tools.ToolWikiSearch,
			proof:    &types.ResultSourceProof{Version: types.ResultSourceProofVersion, Complete: false, Authority: types.SourceProofAuthorityRuntime},
		},
		{
			name:     "wiki_read_page_nil_proof_no_refs",
			toolName: tools.ToolWikiReadPage,
			proof:    nil,
		},
		{
			name:     "list_documents_incomplete_proof_no_refs",
			toolName: tools.ToolListDocuments,
			proof:    &types.ResultSourceProof{Version: types.ResultSourceProofVersion, Complete: false, Authority: types.SourceProofAuthorityRuntime},
		},
		{
			name:     "query_knowledge_graph_incomplete_proof_no_refs",
			toolName: tools.ToolQueryKnowledgeGraph,
			proof:    &types.ResultSourceProof{Version: types.ResultSourceProofVersion, Complete: false, Authority: types.SourceProofAuthorityRuntime},
		},
		{
			name:         "search_knowledge_with_matched_images_and_incomplete_proof",
			toolName:     tools.ToolSearchKnowledge,
			withRefs:     true,
			withImages:   true,
			proof:        &types.ResultSourceProof{Version: types.ResultSourceProofVersion, Complete: false, Authority: types.SourceProofAuthorityRuntime},
			expectSource: true,
		},
		{
			name:         "search_knowledge_with_refs_and_nil_proof",
			toolName:     tools.ToolSearchKnowledge,
			withRefs:     true,
			proof:        nil,
			expectSource: true,
		},
	}

	for _, ch := range channels {
		for _, tc := range cases {
			t.Run(ch.name+"/"+tc.name, func(t *testing.T) {
				ctx, h, ref := historyEvidenceFixture()
				if ch.scopedIM {
					ctx = types.WithIMKnowledgeScope(ctx, []string{"kb"})
				}
				ctx = types.WithCollaborationQuery(ctx, "还有一个文件呢？")

				if tc.withImages {
					ref.MatchedImages = []types.MatchedImage{{ChunkID: "img-chunk-1", KnowledgeBaseID: "kb", URL: "resource://chart-1"}}
					ref.SubChunkID = []string{"sub-1"}
					ref.EvidenceHandles = []string{"resource://handle-1"}
				}
				turn1User := &types.Message{
					ID: "u1", RequestID: "r1", Role: "user", Content: "查一下知识库里的两份报告并总结",
					IsCompleted: true, CreatedAt: historyBase,
				}
				turn1Assistant := &types.Message{
					ID: "a1", RequestID: "r1", Role: "assistant", Content: "已查到两份报告：架构设计.pdf 与发布说明.md。",
					IsCompleted: true, IsFallback: false, CreatedAt: historyBase.Add(time.Second),
					AgentSteps: types.AgentSteps{{
						ToolCalls: []types.ToolCall{{
							ID: "call-1", Name: tc.toolName,
							Result: &types.ToolResult{Success: true, Output: "RAW_TOOL_TRANSCRIPT_DO_NOT_REPLAY"},
						}},
					}},
					ExecutionContext: types.MessageExecutionContext{ResultSourceProof: tc.proof},
				}
				if tc.withRefs {
					turn1Assistant.KnowledgeReferences = types.References{ref}
				}
				h.MessageRepository = &historyRepo{rows: []*types.Message{turn1User, turn1Assistant}}

				loaded, _, err := LoadAgentHistory(ctx, h, "session", 10000, true)
				require.NoError(t, err)
				require.Len(t, loaded, 2, "Turn 1 user + assistant must be preserved without multi-turn amnesia")
				require.Equal(t, turn1User.Content, loaded[0].Content)
				require.Equal(t, turn1Assistant.Content, loaded[1].Content)
				require.NotContains(t, strings.Join(contents(loaded), "\n"), "RAW_TOOL_TRANSCRIPT_DO_NOT_REPLAY")
				require.True(t, loaded[1].NoCheckpoint)
				if tc.expectSource {
					require.Len(t, h.loadedHistorySources(loaded), 1)
				} else {
					require.Empty(t, h.loadedHistorySources(loaded))
				}
			})
		}
	}
}

func TestMultiTurnHistoryRevocationMasksTurn(t *testing.T) {
	for _, tc := range []struct {
		name   string
		mutate func(context.Context, *agentHistoryEvidence) context.Context
	}{
		{
			name: "kb_revoked_from_im_scope",
			mutate: func(ctx context.Context, _ *agentHistoryEvidence) context.Context {
				return types.WithIMKnowledgeScope(ctx, []string{"other-kb"})
			},
		},
		{
			name: "kb_removed_from_agent_targets",
			mutate: func(ctx context.Context, h *agentHistoryEvidence) context.Context {
				h.targets = nil
				return ctx
			},
		},
		{
			name: "document_deleted",
			mutate: func(ctx context.Context, h *agentHistoryEvidence) context.Context {
				h.documents.(*historyEvidenceDocuments).doc.DeletedAt.Valid = true
				return ctx
			},
		},
		{
			name: "document_reverted_to_draft",
			mutate: func(ctx context.Context, h *agentHistoryEvidence) context.Context {
				doc := h.documents.(*historyEvidenceDocuments).doc
				doc.Type = types.KnowledgeTypeManual
				require.NoError(t, doc.SetManualMetadata(types.NewManualKnowledgeMetadata("draft", types.ManualKnowledgeStatusDraft, 1)))
				return ctx
			},
		},
		{
			name: "document_disabled",
			mutate: func(ctx context.Context, h *agentHistoryEvidence) context.Context {
				h.documents.(*historyEvidenceDocuments).doc.EnableStatus = "disabled"
				return ctx
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, h, ref := historyEvidenceFixture()
			ctx = types.WithIMKnowledgeScope(ctx, []string{"kb"})
			ctx = types.WithCollaborationQuery(ctx, "还有一个文件呢？")
			rows := []*types.Message{
				{ID: "u1", RequestID: "r1", Role: "user", Content: "查一下知识库", IsCompleted: true, CreatedAt: historyBase},
				{
					ID: "a1", RequestID: "r1", Role: "assistant", Content: "涉密文档结论",
					IsCompleted: true, CreatedAt: historyBase.Add(time.Second),
					KnowledgeReferences: types.References{ref},
					ExecutionContext: types.MessageExecutionContext{
						ResultSourceProof: &types.ResultSourceProof{
							Version: types.ResultSourceProofVersion, Complete: false, Authority: types.SourceProofAuthorityRuntime,
						},
					},
				},
			}
			h.MessageRepository = &historyRepo{rows: rows}
			ctx = tc.mutate(ctx, h)

			loaded, _, err := LoadAgentHistory(ctx, h, "session", 10000, true)
			require.NoError(t, err)
			require.Empty(t, loaded, "revoked/deleted/draft referenced turn must be masked/excluded")
			require.Empty(t, h.loadedHistorySources(loaded))
		})
	}
}
