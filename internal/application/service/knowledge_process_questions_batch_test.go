package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"testing"

	"github.com/Tencent/WeKnora/internal/application/repository"
	"github.com/Tencent/WeKnora/internal/config"
	"github.com/Tencent/WeKnora/internal/models/chat"
	"github.com/Tencent/WeKnora/internal/models/embedding"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"github.com/hibiken/asynq"
	"github.com/stretchr/testify/require"
)

type questionChunkReads struct {
	interfaces.ChunkRepository
	lists   [][]string
	reads   []string
	listErr error
}

func (r *questionChunkReads) ListChunksByID(ctx context.Context, tenant uint64, ids []string) ([]*types.Chunk, error) {
	r.lists = append(r.lists, slices.Clone(ids))
	if r.listErr != nil {
		return nil, r.listErr
	}
	rows, err := r.ChunkRepository.ListChunksByID(ctx, tenant, ids)
	slices.Reverse(rows)
	return append(rows, nil), err
}

func (r *questionChunkReads) ListChunksByKnowledgeID(
	ctx context.Context, tenant uint64, id string,
) ([]*types.Chunk, error) {
	if r.listErr != nil {
		return nil, r.listErr
	}
	return r.ChunkRepository.ListChunksByKnowledgeID(ctx, tenant, id)
}

func (r *questionChunkReads) GetChunkByID(ctx context.Context, tenant uint64, id string) (*types.Chunk, error) {
	r.reads = append(r.reads, id)
	switch id {
	case "deleted":
		return nil, fmt.Errorf("deleted: %w", repository.ErrChunkNotFound)
	case "db-error":
		return nil, errors.New("verification failed")
	case "nil-row":
		return nil, nil
	}
	return r.ChunkRepository.GetChunkByID(ctx, tenant, id)
}

type questionBatchModel struct {
	budgetCaptureChatModel
	prompts []string
	onChat  func()
}

func (m *questionBatchModel) Chat(
	_ context.Context, messages []chat.Message, _ *chat.ChatOptions,
) (*types.ChatResponse, error) {
	m.prompts = append(m.prompts, messages[0].Content)
	if m.onChat != nil {
		m.onChat()
	}
	return &types.ChatResponse{Content: "What is in this section?"}, nil
}

type questionBatchModels struct {
	parentChildModelService
	model *questionBatchModel
	opens int
}

func (m *questionBatchModels) GetChatModel(context.Context, string) (chat.Chat, error) {
	m.opens++
	return m.model, nil
}

type questionBatchTenant struct{ interfaces.TenantRepository }

func (questionBatchTenant) GetTenantByID(_ context.Context, id uint64) (*types.Tenant, error) {
	return &types.Tenant{ID: id, RetrieverEngines: types.RetrieverEngines{Engines: []types.RetrieverEngineParams{{
		RetrieverType: types.VectorRetrieverType, RetrieverEngineType: types.PostgresRetrieverEngineType,
	}}}}, nil
}

type questionBatchIndex struct {
	parentChildRetrieveEngine
	calls int
}

func (e *questionBatchIndex) BatchIndex(
	ctx context.Context, model embedding.Embedder, infos []*types.IndexInfo, kinds []types.RetrieverType,
) error {
	e.calls++
	return e.parentChildRetrieveEngine.BatchIndex(ctx, model, infos, kinds)
}

type questionBatchFixture struct {
	*documentWriteFixture
	reads   *questionChunkReads
	models  *questionBatchModels
	index   *questionBatchIndex
	payload types.QuestionGenerationPayload
}

func newQuestionBatchFixture(t *testing.T) *questionBatchFixture {
	t.Helper()
	f := newDocumentWriteFixture(t)
	r := &questionChunkReads{ChunkRepository: f.chunkRepo}
	f.svc.chunkRepo, f.chunks.chunkRepository = r, r
	f.svc.config = &config.Config{Conversation: &config.ConversationConfig{
		GenerateQuestionsPrompt: "target={{content}}\n{{context}}",
	}}
	f.kbs.values["kb"].SummaryModelID = "summary"
	models := &questionBatchModels{
		parentChildModelService: parentChildModelService{embedder: parentChildEmbedder{}},
		model:                   &questionBatchModel{},
	}
	index := &questionBatchIndex{}
	f.svc.modelService = models
	f.svc.tenantRepo = questionBatchTenant{}
	f.svc.retrieveEngine = parentChildRetrieveRegistry{engine: index}
	return &questionBatchFixture{
		documentWriteFixture: f, reads: r, models: models, index: index,
		payload: types.QuestionGenerationPayload{KnowledgeID: "doc", KnowledgeBaseID: "kb", TenantID: 7},
	}
}

func (f *questionBatchFixture) add(t *testing.T, id, content string, start int) {
	t.Helper()
	require.NoError(t, f.db.Create(&types.Chunk{
		ID: id, TenantID: 7, KnowledgeID: "doc", KnowledgeBaseID: "kb",
		ChunkType: types.ChunkTypeText, Content: content, StartAt: start, ContentRevision: 3,
	}).Error)
}

func (f *questionBatchFixture) run(t *testing.T) error {
	t.Helper()
	data, err := json.Marshal(f.payload)
	require.NoError(t, err)
	return f.svc.ProcessQuestionGeneration(f.ctx, asynq.NewTask("questions", data))
}

func (f *questionBatchFixture) requirePersisted(t *testing.T, ids []string) {
	t.Helper()
	require.Equal(t, len(ids), f.chunkRepo.writes)
	require.Equal(t, 1, f.index.calls)
	var indexed []string
	for _, info := range f.index.indexed {
		indexed = append(indexed, info.ChunkID)
		require.Contains(t, info.Content, "What is in this section?")
	}
	require.ElementsMatch(t, ids, indexed)
	for _, id := range ids {
		row, err := f.chunkRepo.GetChunkByID(f.ctx, 7, id)
		require.NoError(t, err)
		meta, err := row.DocumentMetadata()
		require.NoError(t, err)
		require.NotNil(t, meta)
		require.Equal(t, row.ContentRevision, meta.GeneratedQuestionsRevision)
		require.Len(t, meta.GeneratedQuestions, 1)
		require.Equal(t, "What is in this section?", meta.GeneratedQuestions[0].Question)
		require.Equal(t, row.ContentRevision, *meta.GeneratedQuestions[0].ContentRevision)
	}
}

func TestQuestionGenerationBatchReads(t *testing.T) {
	f := newQuestionBatchFixture(t)
	var ids []string
	for i := 0; i < 22; i++ {
		id := fmt.Sprintf("part-%02d", i)
		ids = append(ids, id)
		f.add(t, id, id, i)
	}
	f.payload.ChunkIDs = ids[1:21]
	f.payload.PrevChunkID, f.payload.NextChunkID = ids[0], ids[21]
	m := f.models.model
	m.onChat = func() {
		require.Len(t, f.reads.reads, len(m.prompts)-1, "only prior generations should have revision reads")
	}
	require.NoError(t, f.run(t))
	require.Len(t, f.reads.lists, 1)
	require.ElementsMatch(t, ids, f.reads.lists[0])
	require.Equal(t, f.payload.ChunkIDs, f.reads.reads)
	require.Len(t, m.prompts, 20)
	for i, prompt := range m.prompts {
		require.Contains(t, prompt, "target="+ids[i+1])
		require.Contains(t, prompt, "<preceding_content>\n"+ids[i])
		require.Contains(t, prompt, "<following_content>\n"+ids[i+2])
	}
	f.requirePersisted(t, f.payload.ChunkIDs)
}

func TestQuestionGenerationLegacyOrder(t *testing.T) {
	f := newQuestionBatchFixture(t)
	f.add(t, "last", "last text", 20)
	f.add(t, "middle", "middle text", 10)
	require.NoError(t, f.run(t))
	require.Empty(t, f.reads.lists)
	ids := []string{"chunk", "middle", "last"}
	require.Equal(t, ids, f.reads.reads)
	prompts := f.models.model.prompts
	require.Len(t, prompts, 3)
	require.Contains(t, prompts[0], "target=original")
	require.Contains(t, prompts[0], "<following_content>\nmiddle text")
	require.Contains(t, prompts[1], "<preceding_content>\noriginal")
	require.Contains(t, prompts[1], "<following_content>\nlast text")
	require.Contains(t, prompts[2], "<preceding_content>\nmiddle text")
	f.requirePersisted(t, ids)
}

func TestQuestionGenerationLegacyRepositoryFallback(t *testing.T) {
	f := newQuestionBatchFixture(t)
	f.svc.chunkService = nil
	require.NoError(t, f.run(t))
	f.requirePersisted(t, []string{"chunk"})
}

func TestQuestionGenerationSingleChunkPayload(t *testing.T) {
	f := newQuestionBatchFixture(t)
	f.payload.ChunkID = "chunk"
	require.NoError(t, f.run(t))
	require.Equal(t, [][]string{{"chunk"}}, f.reads.lists)
	f.requirePersisted(t, []string{"chunk"})
}

func TestQuestionGenerationReadStatus(t *testing.T) {
	for _, tc := range []struct {
		name         string
		legacy, fail bool
	}{
		{"batch failure", false, true},
		{"legacy failure", true, true},
		{"missing and blank", false, false},
		{"legacy blank", true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newQuestionBatchFixture(t)
			tracker, db := setupSpanTrackerTest(t)
			f.svc.spanTracker = tracker
			_, attempt, err := tracker.OpenAttempt(f.ctx, "doc", "question-trace")
			require.NoError(t, err)
			tracker.BeginStage(f.ctx, "doc", attempt, types.StagePostProcess, nil)
			f.payload.Attempt = attempt
			name := "postprocess.question"
			if !tc.legacy {
				f.payload.ChunkIDs = []string{"missing", "chunk", "other-chunk", ""}
				f.payload.PrevChunkID = "chunk"
				name = "postprocess.question.batch[0]"
			}
			if tc.fail {
				f.reads.listErr = errors.New("database unavailable")
			} else {
				require.NoError(t, f.db.Model(&types.Chunk{}).Where("id = ?", "chunk").Update("content", "   ").Error)
				require.NoError(t, f.db.Model(&types.Chunk{}).Where("id = ?", "other-chunk").
					Update("content", "foreign document").Error)
			}
			err = f.run(t)
			var span types.KnowledgeProcessingSpan
			require.NoError(t, db.Where("knowledge_id = ? AND name = ?", "doc", name).First(&span).Error)
			if tc.fail {
				require.ErrorIs(t, err, f.reads.listErr)
				require.Equal(t, types.SpanStatusFailed, span.Status)
				require.Equal(t, "QUESTION_FAILED", span.ErrorCode)
			} else {
				require.NoError(t, err)
				require.Equal(t, types.SpanStatusDone, span.Status)
				require.Equal(t, "success", span.Output["status"])
			}
			if !tc.legacy {
				require.Equal(t, [][]string{{"missing", "chunk", "other-chunk"}}, f.reads.lists)
			}
			require.Zero(t, f.models.opens)
			require.Empty(t, f.models.model.prompts)
			require.Zero(t, f.index.calls)
			require.Zero(t, f.chunkRepo.writes)
		})
	}
}

func TestQuestionGenerationRevisionRecheck(t *testing.T) {
	f := newQuestionBatchFixture(t)
	for _, id := range []string{"deleted", "db-error", "nil-row", "sibling"} {
		f.add(t, id, id, 1)
	}
	f.payload.ChunkIDs = []string{"chunk", "deleted", "db-error", "nil-row", "sibling"}
	f.models.model.onChat = func() {
		f.models.model.onChat = nil
		require.NoError(t, f.db.Model(&types.Chunk{}).Where("id = ?", "chunk").
			Updates(map[string]any{"content_revision": 1, "content": "edited during generation"}).Error)
	}
	require.NoError(t, f.run(t))
	require.Equal(t, f.payload.ChunkIDs, f.reads.reads)
	f.requirePersisted(t, []string{"sibling"})
	row, err := f.chunkRepo.GetChunkByID(f.ctx, 7, "chunk")
	require.NoError(t, err)
	require.Equal(t, "edited during generation", row.Content)
	require.Empty(t, row.Metadata)
}
