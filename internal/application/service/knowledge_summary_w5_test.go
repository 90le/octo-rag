package service

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/Tencent/WeKnora/internal/agent/tools"
	"github.com/Tencent/WeKnora/internal/application/repository"
	"github.com/Tencent/WeKnora/internal/config"
	"github.com/Tencent/WeKnora/internal/models/chat"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"github.com/hibiken/asynq"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type w5SummarySeqChat struct {
	responses []*types.ChatResponse
	errs      []error
	options   []*chat.ChatOptions
	calls     int
}

func (m *w5SummarySeqChat) Chat(
	_ context.Context, _ []chat.Message, opts *chat.ChatOptions,
) (*types.ChatResponse, error) {
	m.options = append(m.options, opts)
	idx := m.calls
	m.calls++
	var err error
	if idx < len(m.errs) {
		err = m.errs[idx]
	}
	if err != nil {
		return nil, err
	}
	if idx < len(m.responses) {
		return m.responses[idx], nil
	}
	return &types.ChatResponse{}, nil
}

func (m *w5SummarySeqChat) ChatStream(
	context.Context, []chat.Message, *chat.ChatOptions,
) (<-chan types.StreamResponse, error) {
	return nil, nil
}

func (m *w5SummarySeqChat) GetModelName() string { return "w5-summary-seq" }
func (m *w5SummarySeqChat) GetModelID() string   { return "w5-summary-seq" }

type w5SummaryModelService struct {
	interfaces.ModelService
	model chat.Chat
}

func (s w5SummaryModelService) GetChatModel(context.Context, string) (chat.Chat, error) {
	return s.model, nil
}

type w5SummaryChunkService struct {
	interfaces.ChunkService
	chunks []*types.Chunk
	onList func()
}

func (s w5SummaryChunkService) ListChunksByKnowledgeID(context.Context, string) ([]*types.Chunk, error) {
	if s.onList != nil {
		s.onList()
	}
	return s.chunks, nil
}

type w5SummaryChunkRepo struct {
	interfaces.ChunkRepository
	tableChunks []*types.Chunk
}

func (r w5SummaryChunkRepo) ListChunksByParentIDs(context.Context, uint64, []string) ([]*types.Chunk, error) {
	return nil, nil
}

func (r w5SummaryChunkRepo) ListChunksByKnowledgeIDAndTypes(
	_ context.Context, _ uint64, _ string, chunkTypes []types.ChunkType,
) ([]*types.Chunk, error) {
	for _, ct := range chunkTypes {
		if ct == types.ChunkTypeTableSummary {
			return r.tableChunks, nil
		}
	}
	return nil, nil
}

type w5RacePostProcessKnowledgeRepo struct {
	interfaces.KnowledgeRepository
	knowledge           *types.Knowledge
	onBeforeComplete    func()
	onBeforeFinalizing  func()
	summaryStatusWrites []string
}

func (r *w5RacePostProcessKnowledgeRepo) GetKnowledgeByIDOnly(context.Context, string) (*types.Knowledge, error) {
	clone := *r.knowledge
	return &clone, nil
}

func (r *w5RacePostProcessKnowledgeRepo) UpdateKnowledgeColumn(
	_ context.Context, _ string, column string, value interface{},
) error {
	if column == "summary_status" {
		status := value.(string)
		r.knowledge.SummaryStatus = status
		r.summaryStatusWrites = append(r.summaryStatusWrites, status)
	}
	return nil
}

func (r *w5RacePostProcessKnowledgeRepo) CompleteProcessingWithoutSubtasks(context.Context, string) (bool, error) {
	if r.onBeforeComplete != nil {
		r.onBeforeComplete()
	}
	r.knowledge.ParseStatus = types.ParseStatusCompleted
	r.knowledge.SummaryStatus = types.SummaryStatusNone
	return true, nil
}

func (r *w5RacePostProcessKnowledgeRepo) SetFinalizing(context.Context, string, int) (bool, error) {
	if r.onBeforeFinalizing != nil {
		r.onBeforeFinalizing()
	}
	r.knowledge.ParseStatus = types.ParseStatusFinalizing
	return true, nil
}

type w5RaceChunkRepo struct {
	interfaces.ChunkRepository
	chunks      []*types.Chunk
	tableChunks []*types.Chunk
}

func (r *w5RaceChunkRepo) ListChunksByKnowledgeIDAndTypes(
	_ context.Context, _ uint64, _ string, chunkTypes []types.ChunkType,
) ([]*types.Chunk, error) {
	var out []*types.Chunk
	want := make(map[types.ChunkType]bool, len(chunkTypes))
	for _, ct := range chunkTypes {
		want[ct] = true
	}
	for _, c := range r.chunks {
		if c != nil && want[c.ChunkType] {
			out = append(out, c)
		}
	}
	for _, c := range r.tableChunks {
		if c != nil && want[c.ChunkType] {
			out = append(out, c)
		}
	}
	return out, nil
}

func TestSummaryStatusNoFalseFailedOnUnconfiguredModelAndLongJSON(t *testing.T) {
	t.Run("unconfigured summary model transitions cleanly to none and releases subtask slot", func(t *testing.T) {
		db := setupKnowledgeSharedAccessDB(t)
		seed := &types.Knowledge{
			ID:                   "k-unconfigured",
			TenantID:             1,
			KnowledgeBaseID:      "kb-unconfigured",
			ParseStatus:          types.ParseStatusFinalizing,
			SummaryStatus:        types.SummaryStatusPending,
			PendingSubtasksCount: 1,
		}
		seedKnowledge(t, db, seed)

		repo := repository.NewKnowledgeRepository(db)
		kb := &types.KnowledgeBase{ID: "kb-unconfigured", TenantID: 1, SummaryModelID: ""}
		svc := &knowledgeService{
			repo:      repo,
			kbService: &reparseFailureKBService{kb: kb},
		}

		payload, err := json.Marshal(types.SummaryGenerationPayload{
			TenantID:        1,
			KnowledgeID:     "k-unconfigured",
			KnowledgeBaseID: "kb-unconfigured",
		})
		require.NoError(t, err)

		require.NoError(t, svc.ProcessSummaryGeneration(context.Background(), asynq.NewTask(types.TypeSummaryGeneration, payload)))

		var row types.Knowledge
		require.NoError(t, db.Where("id = ?", "k-unconfigured").First(&row).Error)
		assert.Equal(t, types.SummaryStatusNone, row.SummaryStatus)
		assert.Equal(t, types.ParseStatusCompleted, row.ParseStatus)
		assert.Zero(t, row.PendingSubtasksCount)
	})

	t.Run("enqueueSummaryRefresh with unconfigured summary model resets status to none", func(t *testing.T) {
		knowledge := &types.Knowledge{
			ID:              "k-refresh-unconfigured",
			TenantID:        7,
			KnowledgeBaseID: "kb-refresh-unconfigured",
			SummaryStatus:   types.SummaryStatusPending,
		}
		repo := &metadataUpdateKnowledgeRepo{knowledge: knowledge}
		kbReader := &reparseFailureKBService{kb: &types.KnowledgeBase{
			ID:             "kb-refresh-unconfigured",
			TenantID:       7,
			SummaryModelID: "",
		}}

		err := enqueueSummaryRefresh(
			context.Background(), repo, &metadataUpdateTaskEnqueuer{}, kbReader, nil, knowledge,
		)
		require.NoError(t, err)
		require.Equal(t, types.SummaryStatusNone, repo.summaryStatusUpdate)
	})

	t.Run("defaultSummaryMaxTokens is 4096 and plain-text fallback resolves truncated or unparsable JSON", func(t *testing.T) {
		require.Equal(t, 4096, defaultSummaryMaxTokens)

		svc := &knowledgeService{
			config: &config.Config{Conversation: &config.ConversationConfig{
				GenerateSummaryPrompt: "Summarize the document.",
			}},
			chunkRepo: summaryImageInfoChunkRepo{},
		}
		body := "Quarterly compliance guidelines cover access reviews, encryption standards, and retention windows."
		chunks := []*types.Chunk{{
			ID: "c-1", Content: body, ChunkIndex: 0, StartAt: 0, EndAt: len([]rune(body)),
		}}

		t.Run("uses 4096 max tokens on initial structured call", func(t *testing.T) {
			model := &w5SummarySeqChat{
				responses: []*types.ChatResponse{{
					Content:      `{"summary":"Concise compliance overview.","gist":"Compliance overview","topics":["Access"],"doc_type":"Policy","typical_question":"What are the retention rules?"}`,
					FinishReason: "stop",
				}},
			}
			res, err := svc.getSummary(context.Background(), model, &types.Knowledge{ID: "k-json-ok"}, chunks)
			require.NoError(t, err)
			require.NotNil(t, res)
			require.Equal(t, "Concise compliance overview.", res.Summary)
			require.Equal(t, 1, model.calls)
			require.Equal(t, 4096, model.options[0].MaxTokens)
		})

		t.Run("falls back once to plain text on errSummaryOutputTruncated", func(t *testing.T) {
			model := &w5SummarySeqChat{
				responses: []*types.ChatResponse{
					{Content: `{"summary": "Cut off mid-sentence`, FinishReason: "length"},
					{Content: "This document outlines quarterly compliance and access review requirements.", FinishReason: "stop"},
				},
			}
			res, err := svc.getSummary(context.Background(), model, &types.Knowledge{ID: "k-trunc"}, chunks)
			require.NoError(t, err)
			require.NotNil(t, res)
			require.Equal(t, "This document outlines quarterly compliance and access review requirements.", res.Summary)
			require.Nil(t, res.Profile)
			require.Equal(t, 2, model.calls)
			require.LessOrEqual(t, model.options[1].MaxTokens, plainTextSummaryFallbackMaxTokens)
		})

		t.Run("falls back once to plain text on errSummaryOutputNotParsable", func(t *testing.T) {
			model := &w5SummarySeqChat{
				responses: []*types.ChatResponse{
					{Content: "{\"summary\": \"broken\nnewline\"}", FinishReason: "stop"},
					{Content: "Compliance policy summary in plain text.", FinishReason: "stop"},
				},
			}
			res, err := svc.getSummary(context.Background(), model, &types.Knowledge{ID: "k-unparsable"}, chunks)
			require.NoError(t, err)
			require.NotNil(t, res)
			require.Equal(t, "Compliance policy summary in plain text.", res.Summary)
			require.Equal(t, 2, model.calls)
		})

		t.Run("bounded to one fallback when fallback call also fails", func(t *testing.T) {
			model := &w5SummarySeqChat{
				responses: []*types.ChatResponse{
					{Content: `{"summary": "Cut off mid-sentence`, FinishReason: "length"},
				},
				errs: []error{nil, errors.New("upstream error")},
			}
			res, err := svc.getSummary(context.Background(), model, &types.Knowledge{ID: "k-fb-err"}, chunks)
			require.ErrorIs(t, err, errSummaryOutputTruncated)
			require.Nil(t, res)
			require.Equal(t, 2, model.calls)
		})
	})

	t.Run("errInsufficientSummaryContent still marks SummaryStatusFailed for regular documents", func(t *testing.T) {
		db := setupKnowledgeSharedAccessDB(t)
		seed := &types.Knowledge{
			ID:                   "k-insuff",
			TenantID:             1,
			KnowledgeBaseID:      "kb-insuff",
			FileType:             "pdf",
			ParseStatus:          types.ParseStatusFinalizing,
			SummaryStatus:        types.SummaryStatusPending,
			PendingSubtasksCount: 1,
		}
		seedKnowledge(t, db, seed)

		model := &w5SummarySeqChat{}
		svc := &knowledgeService{
			config:       &config.Config{Conversation: &config.ConversationConfig{GenerateSummaryPrompt: "Summarize."}},
			repo:         repository.NewKnowledgeRepository(db),
			kbService:    &reparseFailureKBService{kb: &types.KnowledgeBase{ID: "kb-insuff", TenantID: 1, SummaryModelID: "sum-model"}},
			chunkService: w5SummaryChunkService{chunks: []*types.Chunk{{ID: "c-img", ChunkType: types.ChunkTypeText, Content: "![p](img.png)"}}},
			chunkRepo:    summaryImageInfoChunkRepo{},
			modelService: w5SummaryModelService{model: model},
		}
		payload, err := json.Marshal(types.SummaryGenerationPayload{
			TenantID: 1, KnowledgeID: "k-insuff", KnowledgeBaseID: "kb-insuff",
		})
		require.NoError(t, err)
		require.NoError(t, svc.ProcessSummaryGeneration(context.Background(), asynq.NewTask(types.TypeSummaryGeneration, payload)))
		require.Zero(t, model.calls)

		var row types.Knowledge
		require.NoError(t, db.Where("id = ?", "k-insuff").First(&row).Error)
		assert.Equal(t, types.SummaryStatusFailed, row.SummaryStatus)
		assert.Equal(t, types.ParseStatusCompleted, row.ParseStatus)
	})

	t.Run("spreadsheet coordination never marks SummaryStatusFailed and preserves completed table summary", func(t *testing.T) {
		t.Run("KnowledgePostProcess with zero text chunks leaves SummaryStatusNone for xlsx", func(t *testing.T) {
			knowledge := &types.Knowledge{
				ID: "sheet-empty", TenantID: 7, KnowledgeBaseID: "kb-sheet",
				FileType: "xlsx", ParseStatus: types.ParseStatusProcessing,
			}
			repo := &optionalSummaryKnowledgeRepo{
				wikiEnqueueFailureKnowledgeRepo: wikiEnqueueFailureKnowledgeRepo{knowledge: knowledge},
			}
			queue := &wikiEnqueueFailureTaskQueue{}
			svc := &KnowledgePostProcessService{
				knowledgeRepo: repo,
				kbService:     &wikiEnqueueFailureKBService{kb: &types.KnowledgeBase{ID: "kb-sheet", TenantID: 7, SummaryModelID: "sum-model"}},
				chunkRepo:     &wikiEnqueueFailureChunkRepo{chunks: nil},
				taskEnqueuer:  queue,
			}
			payload, err := json.Marshal(types.KnowledgePostProcessPayload{
				TenantID: 7, KnowledgeID: "sheet-empty", KnowledgeBaseID: "kb-sheet",
			})
			require.NoError(t, err)
			require.NoError(t, svc.Handle(context.Background(), asynq.NewTask(types.TypeKnowledgePostProcess, payload)))
			require.Empty(t, queue.taskTypes)
			require.Equal(t, types.ParseStatusCompleted, knowledge.ParseStatus)
			require.Equal(t, types.SummaryStatusNone, knowledge.SummaryStatus)
		})

		t.Run("ProcessSummaryGeneration with short numeric spreadsheet cells resets to none instead of failed", func(t *testing.T) {
			db := setupKnowledgeSharedAccessDB(t)
			seed := &types.Knowledge{
				ID:                   "sheet-short",
				TenantID:             1,
				KnowledgeBaseID:      "kb-sheet",
				FileType:             "xlsx",
				ParseStatus:          types.ParseStatusFinalizing,
				SummaryStatus:        types.SummaryStatusPending,
				PendingSubtasksCount: 1,
			}
			seedKnowledge(t, db, seed)

			svc := &knowledgeService{
				config:       &config.Config{Conversation: &config.ConversationConfig{GenerateSummaryPrompt: "Summarize."}},
				repo:         repository.NewKnowledgeRepository(db),
				kbService:    &reparseFailureKBService{kb: &types.KnowledgeBase{ID: "kb-sheet", TenantID: 1, SummaryModelID: "sum-model"}},
				chunkService: w5SummaryChunkService{chunks: []*types.Chunk{{ID: "c-num", ChunkType: types.ChunkTypeText, Content: "123"}}},
				chunkRepo:    w5SummaryChunkRepo{},
				modelService: w5SummaryModelService{model: &w5SummarySeqChat{}},
			}
			payload, err := json.Marshal(types.SummaryGenerationPayload{
				TenantID: 1, KnowledgeID: "sheet-short", KnowledgeBaseID: "kb-sheet",
			})
			require.NoError(t, err)
			require.NoError(t, svc.ProcessSummaryGeneration(context.Background(), asynq.NewTask(types.TypeSummaryGeneration, payload)))

			var row types.Knowledge
			require.NoError(t, db.Where("id = ?", "sheet-short").First(&row).Error)
			assert.Equal(t, types.SummaryStatusNone, row.SummaryStatus)
			assert.Equal(t, types.ParseStatusCompleted, row.ParseStatus)
		})

		t.Run("ProcessSummaryGeneration preserves already-completed datatable summary", func(t *testing.T) {
			db := setupKnowledgeSharedAccessDB(t)
			seed := &types.Knowledge{
				ID:                   "sheet-done",
				TenantID:             1,
				KnowledgeBaseID:      "kb-sheet",
				FileType:             "csv",
				Description:          "Table summary generated by datatable worker.",
				ParseStatus:          types.ParseStatusFinalizing,
				SummaryStatus:        types.SummaryStatusCompleted,
				PendingSubtasksCount: 1,
			}
			seedKnowledge(t, db, seed)

			model := &w5SummarySeqChat{}
			svc := &knowledgeService{
				config:       &config.Config{Conversation: &config.ConversationConfig{GenerateSummaryPrompt: "Summarize."}},
				repo:         repository.NewKnowledgeRepository(db),
				kbService:    &reparseFailureKBService{kb: &types.KnowledgeBase{ID: "kb-sheet", TenantID: 1, SummaryModelID: "sum-model"}},
				chunkService: w5SummaryChunkService{chunks: nil},
				chunkRepo:    w5SummaryChunkRepo{},
				modelService: w5SummaryModelService{model: model},
			}
			payload, err := json.Marshal(types.SummaryGenerationPayload{
				TenantID: 1, KnowledgeID: "sheet-done", KnowledgeBaseID: "kb-sheet",
			})
			require.NoError(t, err)
			require.NoError(t, svc.ProcessSummaryGeneration(context.Background(), asynq.NewTask(types.TypeSummaryGeneration, payload)))
			require.Zero(t, model.calls)

			var row types.Knowledge
			require.NoError(t, db.Where("id = ?", "sheet-done").First(&row).Error)
			assert.Equal(t, types.SummaryStatusCompleted, row.SummaryStatus)
			assert.Equal(t, "Table summary generated by datatable worker.", row.Description)
			assert.Equal(t, types.ParseStatusCompleted, row.ParseStatus)
		})

		t.Run("Race A: KnowledgePostProcess expectedSubtasks=0 restores SummaryStatusCompleted when datatable finished concurrently", func(t *testing.T) {
			knowledge := &types.Knowledge{
				ID: "sheet-race-a0", TenantID: 7, KnowledgeBaseID: "kb-sheet",
				FileType: "xlsx", ParseStatus: types.ParseStatusProcessing, SummaryStatus: types.SummaryStatusNone,
			}
			chunkRepo := &w5RaceChunkRepo{}
			repo := &w5RacePostProcessKnowledgeRepo{
				knowledge: knowledge,
				onBeforeComplete: func() {
					// Simulate DataTableSummaryService completing between KnowledgePostProcess's
					// initial GetKnowledgeByIDOnly and CompleteProcessingWithoutSubtasks.
					knowledge.Description = "Quarterly sales summary."
					knowledge.SummaryStatus = types.SummaryStatusCompleted
					chunkRepo.tableChunks = []*types.Chunk{{
						ID: "ts-1", TenantID: 7, KnowledgeID: "sheet-race-a0", KnowledgeBaseID: "kb-sheet",
						ChunkType: types.ChunkTypeTableSummary,
						Content:   "# Table Summary\n\nTable name: " + tools.DataAnalysisTableName + "\n\nQuarterly sales summary.",
					}}
				},
			}
			svc := &KnowledgePostProcessService{
				knowledgeRepo: repo,
				kbService:     &wikiEnqueueFailureKBService{kb: &types.KnowledgeBase{ID: "kb-sheet", TenantID: 7, SummaryModelID: "sum-model"}},
				chunkRepo:     chunkRepo,
				taskEnqueuer:  &wikiEnqueueFailureTaskQueue{},
			}
			payload, err := json.Marshal(types.KnowledgePostProcessPayload{
				TenantID: 7, KnowledgeID: "sheet-race-a0", KnowledgeBaseID: "kb-sheet",
			})
			require.NoError(t, err)
			require.NoError(t, svc.Handle(context.Background(), asynq.NewTask(types.TypeKnowledgePostProcess, payload)))
			require.Equal(t, types.ParseStatusCompleted, knowledge.ParseStatus)
			require.Equal(t, types.SummaryStatusCompleted, knowledge.SummaryStatus)
			require.Equal(t, "Quarterly sales summary.", knowledge.Description)
		})

		t.Run("Race A: KnowledgePostProcess expectedSubtasks>0 preserves SummaryStatusCompleted instead of overwriting with pending", func(t *testing.T) {
			knowledge := &types.Knowledge{
				ID: "sheet-race-a1", TenantID: 7, KnowledgeBaseID: "kb-sheet",
				FileType: "xlsx", ParseStatus: types.ParseStatusProcessing, SummaryStatus: types.SummaryStatusNone,
			}
			chunkRepo := &w5RaceChunkRepo{
				chunks: []*types.Chunk{{
					ID: "c-1", TenantID: 7, KnowledgeID: "sheet-race-a1", KnowledgeBaseID: "kb-sheet",
					ChunkType: types.ChunkTypeText, Content: "Header notes for spreadsheet.",
				}},
			}
			repo := &w5RacePostProcessKnowledgeRepo{
				knowledge: knowledge,
				onBeforeFinalizing: func() {
					knowledge.Description = "Spreadsheet summary."
					knowledge.SummaryStatus = types.SummaryStatusCompleted
					chunkRepo.tableChunks = []*types.Chunk{{
						ID: "ts-2", TenantID: 7, KnowledgeID: "sheet-race-a1", KnowledgeBaseID: "kb-sheet",
						ChunkType: types.ChunkTypeTableSummary,
						Content:   "# Table Summary\n\nTable name: " + tools.DataAnalysisTableName + "\n\nSpreadsheet summary.",
					}}
				},
			}
			svc := &KnowledgePostProcessService{
				knowledgeRepo: repo,
				kbService:     &wikiEnqueueFailureKBService{kb: &types.KnowledgeBase{ID: "kb-sheet", TenantID: 7, SummaryModelID: "sum-model"}},
				chunkRepo:     chunkRepo,
				taskEnqueuer:  &wikiEnqueueFailureTaskQueue{},
			}
			payload, err := json.Marshal(types.KnowledgePostProcessPayload{
				TenantID: 7, KnowledgeID: "sheet-race-a1", KnowledgeBaseID: "kb-sheet",
			})
			require.NoError(t, err)
			require.NoError(t, svc.Handle(context.Background(), asynq.NewTask(types.TypeKnowledgePostProcess, payload)))
			require.Equal(t, types.ParseStatusFinalizing, knowledge.ParseStatus)
			require.Equal(t, types.SummaryStatusCompleted, knowledge.SummaryStatus)
		})

		t.Run("Race B: ProcessSummaryGeneration promotes completed when ChunkTypeTableSummary was indexed mid-run", func(t *testing.T) {
			for _, tc := range []struct {
				name   string
				id     string
				chunks []*types.Chunk
			}{
				{name: "no text chunks", id: "sheet-race-b-empty", chunks: nil},
				{
					name:   "insufficient text content",
					id:     "sheet-race-b-short",
					chunks: []*types.Chunk{{ID: "c-num", ChunkType: types.ChunkTypeText, Content: "123"}},
				},
			} {
				t.Run(tc.name, func(t *testing.T) {
					db := setupKnowledgeSharedAccessDB(t)
					require.NoError(t, db.AutoMigrate(&types.Chunk{}))
					seed := &types.Knowledge{
						ID:                   tc.id,
						TenantID:             1,
						KnowledgeBaseID:      "kb-sheet",
						FileType:             "xlsx",
						ParseStatus:          types.ParseStatusFinalizing,
						SummaryStatus:        types.SummaryStatusPending,
						PendingSubtasksCount: 1,
					}
					seedKnowledge(t, db, seed)

					tableChunk := &types.Chunk{
						ID:              "ts-" + tc.id,
						TenantID:        1,
						KnowledgeID:     tc.id,
						KnowledgeBaseID: "kb-sheet",
						ChunkType:       types.ChunkTypeTableSummary,
						IsEnabled:       true,
						Content:         "# Table Summary\n\nTable name: " + tools.DataAnalysisTableName + "\n\nMonthly ledger totals.",
					}

					svc := &knowledgeService{
						config:    &config.Config{Conversation: &config.ConversationConfig{GenerateSummaryPrompt: "Summarize."}},
						repo:      repository.NewKnowledgeRepository(db),
						kbService: &reparseFailureKBService{kb: &types.KnowledgeBase{ID: "kb-sheet", TenantID: 1, SummaryModelID: "sum-model"}},
						chunkService: w5SummaryChunkService{
							chunks: tc.chunks,
							onList: func() {
								// Simulate DataTableSummaryService indexing table_summary while ProcessSummaryGeneration is in processing.
								require.NoError(t, db.Create(tableChunk).Error)
							},
						},
						chunkRepo:    repository.NewChunkRepository(db),
						modelService: w5SummaryModelService{model: &w5SummarySeqChat{}},
					}
					payload, err := json.Marshal(types.SummaryGenerationPayload{
						TenantID: 1, KnowledgeID: tc.id, KnowledgeBaseID: "kb-sheet",
					})
					require.NoError(t, err)
					require.NoError(t, svc.ProcessSummaryGeneration(context.Background(), asynq.NewTask(types.TypeSummaryGeneration, payload)))

					var row types.Knowledge
					require.NoError(t, db.Where("id = ?", tc.id).First(&row).Error)
					assert.Equal(t, types.SummaryStatusCompleted, row.SummaryStatus)
					assert.Equal(t, "Monthly ledger totals.", row.Description)
					assert.Equal(t, types.ParseStatusCompleted, row.ParseStatus)
				})
			}
		})
	})

	t.Run("housekeeping summaryCutoff uses 2h threshold", func(t *testing.T) {
		db := setupHousekeepingDB(t)
		svc := newHousekeepingSvcForTest(db)
		insertKnowledgeWithSummary(t, db, "k-90m", types.ParseStatusCompleted, types.SummaryStatusProcessing, time.Now().UTC().Add(-90*time.Minute))
		insertKnowledgeWithSummary(t, db, "k-150m", types.ParseStatusCompleted, types.SummaryStatusProcessing, time.Now().UTC().Add(-150*time.Minute))

		svc.runSweep(context.Background())

		assert.Equal(t, types.SummaryStatusProcessing, readSummaryStatus(t, db, "k-90m"))
		assert.Equal(t, types.SummaryStatusFailed, readSummaryStatus(t, db, "k-150m"))
	})
}
