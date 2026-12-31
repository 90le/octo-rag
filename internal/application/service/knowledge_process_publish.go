package service

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/Tencent/WeKnora/internal/application/repository"
	"github.com/Tencent/WeKnora/internal/application/service/retriever"
	werrors "github.com/Tencent/WeKnora/internal/errors"
	"github.com/Tencent/WeKnora/internal/logger"
	"github.com/Tencent/WeKnora/internal/models/embedding"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"github.com/google/uuid"
)

// The generation alone does not identify an attempt: competing workers can
// stage the same next generation. Rollback always uses the worker's UUIDs.
type stagedGeneration struct {
	knowledge        *types.Knowledge
	model            embedding.Embedder
	engine           *retriever.CompositeRetrieveEngine
	generation       int64
	chunks, text     []*types.Chunk
	ids, textIDs     []string
	indexedAttempted bool
	size             int64
}

func buildGenerationChunks(knowledge *types.Knowledge, chunks []types.ParsedChunk, options ProcessChunksOptions, nextGen int64) ([]*types.Chunk, []*types.Chunk) {
	// === Parent-Child Chunking: create parent chunks first ===
	hasParentChild := len(options.ParentChunks) > 0
	var parentDBChunks []*types.Chunk // indexed by ParsedParentChunk position
	if hasParentChild {
		parentDBChunks = make([]*types.Chunk, len(options.ParentChunks))
		for i, pc := range options.ParentChunks {
			parentDBChunks[i] = &types.Chunk{
				ID:              uuid.New().String(),
				TenantID:        knowledge.TenantID,
				KnowledgeID:     knowledge.ID,
				KnowledgeBaseID: knowledge.KnowledgeBaseID,
				Content:         pc.Content,
				ChunkIndex:      pc.Seq,
				IsEnabled:       false,
				ParseGeneration: nextGen,
				Status:          int(types.ChunkStatusStored),
				CreatedAt:       time.Now(),
				UpdatedAt:       time.Now(),
				StartAt:         pc.Start,
				EndAt:           pc.End,
				ChunkType:       types.ChunkTypeParentText,
				SourceLocators:  pc.SourceLocators,
			}
		}
		// Set prev/next links for parent chunks
		for i := range parentDBChunks {
			if i > 0 {
				parentDBChunks[i-1].NextChunkID = parentDBChunks[i].ID
				parentDBChunks[i].PreChunkID = parentDBChunks[i-1].ID
			}
		}
	}

	// 重新分配容量，考虑图片相关的Chunk + parent chunks
	parentCount := len(options.ParentChunks)
	insertChunks := make([]*types.Chunk, 0, len(chunks)+parentCount)
	// Add parent chunks first (they go into DB but NOT into the vector index)
	if hasParentChild {
		insertChunks = append(insertChunks, parentDBChunks...)
	}

	for idx, chunkData := range chunks {
		if strings.TrimSpace(chunkData.Content) == "" {
			continue
		}

		// 创建主文本Chunk
		textChunk := &types.Chunk{
			ID:              uuid.New().String(),
			TenantID:        knowledge.TenantID,
			KnowledgeID:     knowledge.ID,
			KnowledgeBaseID: knowledge.KnowledgeBaseID,
			Content:         chunkData.Content,
			ContextHeader:   chunkData.ContextHeader,
			ChunkIndex:      int(chunkData.Seq),
			IsEnabled:       false,
			ParseGeneration: nextGen,
			Status:          int(types.ChunkStatusStored),
			CreatedAt:       time.Now(),
			UpdatedAt:       time.Now(),
			StartAt:         int(chunkData.Start),
			EndAt:           int(chunkData.End),
			ChunkType:       types.ChunkTypeText,
			SourceLocators:  chunkData.SourceLocators,
		}

		// Wire up ParentChunkID for child chunks
		if hasParentChild && chunkData.ParentIndex >= 0 && chunkData.ParentIndex < len(parentDBChunks) {
			textChunk.ParentChunkID = parentDBChunks[chunkData.ParentIndex].ID
		}

		chunks[idx].ChunkID = textChunk.ID
		insertChunks = append(insertChunks, textChunk)
	}

	// Sort chunks by index for proper ordering
	sort.Slice(insertChunks, func(i, j int) bool {
		return insertChunks[i].ChunkIndex < insertChunks[j].ChunkIndex
	})

	// Collect retrievable text chunks only. ParentChunkID only controls parent expansion after retrieval.
	// When ParentChunkID is empty, retrieval keeps the standalone child content without loading a parent.
	textChunks := make([]*types.Chunk, 0, len(chunks))
	for _, chunk := range insertChunks {
		if chunk.ChunkType == types.ChunkTypeText {
			textChunks = append(textChunks, chunk)
		}
	}

	// 设置文本Chunk之间的前后关系 (skip if parent-child, children don't need prev/next links)
	if !hasParentChild {
		for i, chunk := range textChunks {
			if i > 0 {
				textChunks[i-1].NextChunkID = chunk.ID
			}
			if i < len(textChunks)-1 {
				textChunks[i+1].PreChunkID = chunk.ID
			}
		}
	}

	return insertChunks, textChunks
}

func (s *knowledgeService) stopGeneration(ctx context.Context, k *types.Knowledge) (bool, error) {
	if err := ctx.Err(); err != nil {
		return true, err
	}
	if aborted, status := s.isKnowledgeAborted(ctx, k.TenantID, k.ID); aborted {
		return true, abortRetryErr(ctx, k.ID, status)
	}
	return s.isKnowledgeSourceReplaced(ctx, k) || s.currentAttemptSuperseded(ctx, k.ID), nil
}

func (s *knowledgeService) publishParsedChunks(ctx context.Context, kb *types.KnowledgeBase, knowledge *types.Knowledge, chunks []types.ParsedChunk, options ProcessChunksOptions, tenant *types.Tenant, model embedding.Embedder, engine *retriever.CompositeRetrieveEngine) error {
	hadPreviousContent := hasPreviousIndexedContent(knowledge)
	previousStorageSize := max(int64(0), knowledge.StorageSize)
	previousModel := strings.TrimSpace(knowledge.EmbeddingModelID)
	var obsolete []string
	if hadPreviousContent {
		obsolete = s.collectObsoleteChunkImageURLs(ctx, kb, knowledge.TenantID, knowledge.ID, chunks, options)
		obsolete = slices.DeleteFunc(obsolete, func(url string) bool { return url == "" || url == knowledge.FilePath })
	}

	g := &stagedGeneration{knowledge: knowledge, model: model, engine: engine, generation: knowledge.ActiveParseGeneration + 1}
	g.chunks, g.text = buildGenerationChunks(knowledge, chunks, options, g.generation)
	for _, c := range g.chunks {
		g.ids = append(g.ids, c.ID)
	}
	for _, c := range g.text {
		g.textIDs = append(g.textIDs, c.ID)
	}
	if stop, err := s.stopGeneration(ctx, knowledge); stop {
		return err
	}
	s.beginStage(ctx, knowledge.ID, types.StageChunking, types.JSONMap{"chunks_planned": len(g.chunks)})
	if err := s.chunkRepo.CreateChunks(ctx, g.chunks); err != nil {
		if errors.Is(err, repository.ErrKnowledgeGenerationConflict) {
			if aborted, status := s.isKnowledgeAborted(ctx, knowledge.TenantID, knowledge.ID); aborted {
				return abortRetryErr(ctx, knowledge.ID, status)
			}
			return nil
		}
		s.cleanupStagedGeneration(ctx, g)
		return s.failKnowledgeDuringStaging(ctx, knowledge, types.StageChunking, werrors.ErrCodeChunkingFailed, "create chunks failed", err, false)
	}
	chars := 0
	for _, c := range g.chunks {
		chars += len(c.Content)
	}
	s.endStage(ctx, knowledge.ID, types.StageChunking, types.JSONMap{"chunks_written": len(g.chunks), "total_text_chars": chars})

	if kb.NeedsEmbeddingModel() && model != nil {
		if ok, err := s.stageGenerationIndex(ctx, kb, tenant, g, previousStorageSize); !ok {
			return err
		}
	} else {
		s.skipStage(ctx, knowledge.ID, types.StageEmbedding, "skipped")
	}

	pending := !IsVideoType(knowledge.FileType) && options.EnableMultimodel && len(options.StoredImages) > 0
	next := *knowledge
	now := time.Now().UTC().Truncate(time.Microsecond)
	finalizeIndexedKnowledgeState(&next, g.size, len(g.text), pending, now)
	next.ActiveParseGeneration = g.generation
	if hadPreviousContent {
		next.Description = ""
		next.EmbeddingModelID = kb.EmbeddingModelID
	}
	if stop, err := s.stopGeneration(ctx, knowledge); stop {
		s.cleanupStagedGeneration(ctx, g)
		return err
	}
	res, err := s.commitGeneration(ctx, g, &next, hadPreviousContent, previousStorageSize)
	if err != nil {
		if errors.Is(err, repository.ErrKnowledgeGenerationConflict) {
			s.cleanupStagedGeneration(ctx, g)
			if aborted, status := s.isKnowledgeAborted(ctx, knowledge.TenantID, knowledge.ID); aborted {
				return abortRetryErr(ctx, knowledge.ID, status)
			}
			return nil
		}
		if errors.Is(err, repository.ErrStagedEmbeddingsIncomplete) {
			s.cleanupStagedGeneration(ctx, g)
			return s.failKnowledgeDuringStaging(ctx, knowledge, types.StageEmbedding, werrors.ErrCodeVectorStoreWriteFailed, "staged embeddings incomplete", err, summaryTaskWillRetry(ctx))
		}
		safe, committed := s.verifyStagedUncommitted(ctx, g)
		if committed {
			logger.Warnf(ctx, "Generation %d for %s is live despite publish error; recovering retired cleanup and continuing downstream: %v", g.generation, knowledge.ID, err)
			if recErr := s.recoverCommittedGeneration(ctx, kb, knowledge, tenant, g, previousStorageSize, previousModel, obsolete); recErr != nil {
				return fmt.Errorf("recover committed generation %d after publish error (%w): %v", g.generation, err, recErr)
			}
		} else {
			if !safe {
				return fmt.Errorf("publish knowledge generation outcome uncertain: %w", err)
			}
			s.cleanupStagedGeneration(ctx, g)
			return s.failKnowledgeDuringStaging(ctx, knowledge, types.StageEmbedding, werrors.ErrCodeVectorStoreWriteFailed, "publish knowledge generation", err, summaryTaskWillRetry(ctx))
		}
	} else {
		next.UpdatedAt = res.UpdatedAt
		next.Metadata = res.Metadata
		*knowledge = next
		tenant.StorageUsed = max(int64(0), tenant.StorageUsed+res.StorageDelta)
		if _, sql := s.repo.(interfaces.KnowledgeGenerationPublisher); sql && (!res.EmbeddingsSwitchedInTx || (kb.VectorStoreID != nil && res.EmbeddingsEnabledCount == 0)) {
			if err := g.enableEmbeddings(ctx); err != nil {
				return fmt.Errorf("enable committed embeddings: %w", err)
			}
		}
		s.cleanupRetiredGeneration(ctx, kb, g, res.RetiredChunkIDs, previousModel, obsolete)
	}

	// Cleanup may outlast a later reparse. Recheck before creating any
	// downstream stage or touching the shared multimodal counter.
	owned, err := s.ownsCommittedGeneration(ctx, g)
	if err != nil {
		return err
	}
	if !owned {
		logger.Infof(ctx, "Skipping downstream tasks for superseded generation %d of %s", g.generation, knowledge.ID)
		return nil
	}
	// Enqueue data-table summary only after this generation is committed and
	// still owned, so table_summary/table_column chunks bind to g.generation
	// instead of racing and getting retired by switchGenerationChunks.
	if s.task != nil && (knowledge.FilePath != "" || (knowledge.Type == "file_url" && knowledge.Source != "")) {
		enqueueDataTableSummaryIfNeeded(ctx, s.task, knowledge.TenantID, knowledge.ID, knowledge.FileName, knowledge.FileType, kb.SummaryModelID, kb.EmbeddingModelID, g.generation)
	}
	// Enqueue multimodal tasks for images (async, non-blocking)
	if options.EnableMultimodel && len(options.StoredImages) > 0 {
		// Counts only, no policy claims: whether a given image is OCR'd is
		// decided per image once its attributes are observed, so a boolean here
		// would assert something the pipeline has not decided yet — and would
		// drift from what actually happened.
		s.beginStage(ctx, knowledge.ID, types.StageMultimodal, types.JSONMap{
			"image_count": len(options.StoredImages),
		})
		if err := s.enqueueImageMultimodalTasks(
			ctx, knowledge, kb, options.StoredImages, chunks, options.Metadata,
		); err != nil {
			// Nothing else moves the row out of "processing"; let asynq
			// run the (idempotent) parse again, or dead-letter it.
			return err
		}
	} else {
		s.skipStage(ctx, knowledge.ID, types.StageMultimodal, "skipped")
		// If there are no multimodal tasks, enqueue the post process task immediately
		if err := s.enqueueKnowledgePostProcessTask(ctx, knowledge); err != nil {
			return err
		}
	}

	logger.GetLogger(ctx).Infof("processChunks successfully")
	return nil
}

func (s *knowledgeService) stageGenerationIndex(ctx context.Context, kb *types.KnowledgeBase, tenant *types.Tenant, g *stagedGeneration, previousStorageSize int64) (bool, error) {
	knowledge := g.knowledge
	s.beginStage(ctx, knowledge.ID, types.StageEmbedding, types.JSONMap{"chunks_to_embed": len(g.text), "model_id": kb.EmbeddingModelID, "dim": g.model.GetDimensions()})
	const indexWindowSize = 200
	buildIndexWindow := func(chunks []*types.Chunk) []*types.IndexInfo {
		infos := make([]*types.IndexInfo, 0, len(chunks))
		for _, chunk := range chunks {
			// chunk.EmbeddingContent prepends ContextHeader (heading breadcrumb)
			// when the chunker populated it during Tier-1 splitting; falls back
			// to plain Content otherwise. The document title sits outermost;
			// custom metadata remains document-scoped model context.
			indexContent := buildKnowledgeIndexContent(knowledge, chunk.EmbeddingContent())
			infos = append(infos, &types.IndexInfo{
				Content:         indexContent,
				SourceID:        chunk.ID,
				SourceType:      types.ChunkSourceType,
				ChunkID:         chunk.ID,
				KnowledgeID:     knowledge.ID,
				KnowledgeBaseID: knowledge.KnowledgeBaseID,
				IsEnabled:       false,
			})
		}
		return infos
	}

	for batch := range slices.Chunk(g.text, indexWindowSize) {
		g.size += g.engine.EstimateStorageSize(ctx, g.model, buildIndexWindow(batch))
	}
	if tenant.StorageQuota > 0 {
		current, err := s.tenantRepo.GetTenantByID(ctx, tenant.ID)
		if err != nil || current == nil {
			if err == nil {
				err = errors.New("tenant not found")
			}
			s.cleanupStagedGeneration(ctx, g)
			return false, s.failKnowledgeDuringStaging(ctx, knowledge, types.StageEmbedding, werrors.ErrCodeUnknown, "reload tenant storage failed", err, false)
		}
		effectiveUsed := max(int64(0), current.StorageUsed-previousStorageSize)
		if current.StorageQuota > 0 && g.size > current.StorageQuota-effectiveUsed {
			s.cleanupStagedGeneration(ctx, g)
			return false, s.failKnowledgeDuringStaging(ctx, knowledge, types.StageEmbedding, werrors.ErrCodeStorageQuotaExceeded, "storage quota exceeded", errors.New("存储空间不足"), false)
		}
	}
	for batch := range slices.Chunk(g.text, indexWindowSize) {
		if stop, err := s.stopGeneration(ctx, knowledge); stop {
			s.cleanupStagedGeneration(ctx, g)
			return false, err
		}
		g.indexedAttempted = true
		if err := g.engine.BatchIndex(ctx, g.model, buildIndexWindow(batch)); err != nil {
			s.cleanupStagedGeneration(ctx, g)
			code := werrors.ErrCodeVectorStoreWriteFailed
			var embeddingErr *retriever.BatchEmbeddingError
			if isLikelyRateLimitError(err) {
				code = werrors.ErrCodeEmbeddingRateLimit
			} else if errors.As(err, &embeddingErr) {
				code = werrors.ErrCodeEmbeddingProviderFail
			}
			return false, s.failKnowledgeDuringStaging(ctx, knowledge, types.StageEmbedding, code, "batch index failed", err, summaryTaskWillRetry(ctx))
		}
	}
	s.endStage(ctx, knowledge.ID, types.StageEmbedding, types.JSONMap{"vectors_written": len(g.text), "storage_bytes": g.size})
	return true, nil
}

// A lost COMMIT acknowledgement is not proof of rollback. Read the UUIDs
// owned by this attempt because a sibling can publish the same generation.
// An unreadable outcome leaves invisible staging rows for later reclamation.
func (s *knowledgeService) verifyStagedUncommitted(ctx context.Context, g *stagedGeneration) (safeToDiscard, committed bool) {
	if _, persistent := s.repo.(interfaces.KnowledgeGenerationPublisher); !persistent {
		return true, false
	}
	verifyCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
	defer cancel()
	k := g.knowledge
	found := 0
	for ids := range slices.Chunk(g.ids, 500) {
		rows, err := s.chunkRepo.ListChunksByID(verifyCtx, k.TenantID, ids)
		if err != nil {
			return false, false
		}
		for _, row := range rows {
			if row == nil {
				return false, false
			}
			// Committed rows transition out of ChunkStatusStored to Indexed or
			// Default; a user disabling a published chunk after commit keeps
			// that non-stored status and must never be treated as uncommitted.
			if row.IsEnabled || row.Status != int(types.ChunkStatusStored) {
				return false, true
			}
			found++
		}
	}
	doc, err := s.repo.GetKnowledgeByID(verifyCtx, k.TenantID, k.ID)
	if err != nil || doc == nil {
		return false, false
	}
	if len(g.ids) == 0 && doc.ActiveParseGeneration >= g.generation {
		return false, true
	}
	if doc.ActiveParseGeneration >= g.generation && found < len(g.ids) {
		return false, false
	}
	return true, false
}

// recoverCommittedGeneration reconciles retired external resources (embeddings,
// graph, images, soft-deleted chunks) when the DB commit succeeded before the
// driver returned an error, so retired UUIDs are never leaked permanently.
func (s *knowledgeService) recoverCommittedGeneration(
	ctx context.Context,
	kb *types.KnowledgeBase,
	knowledge *types.Knowledge,
	tenant *types.Tenant,
	g *stagedGeneration,
	previousStorageSize int64,
	previousModel string,
	obsolete []string,
) error {
	recCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Minute)
	defer cancel()
	doc, err := s.repo.GetKnowledgeByID(recCtx, knowledge.TenantID, knowledge.ID)
	if err != nil || doc == nil {
		if err == nil {
			err = repository.ErrKnowledgeNotFound
		}
		return err
	}
	*knowledge = *doc
	if tenant != nil {
		delta := doc.StorageSize - previousStorageSize
		tenant.StorageUsed = max(int64(0), tenant.StorageUsed+delta)
	}
	if g.indexedAttempted && doc.ActiveParseGeneration == g.generation {
		if err := g.enableEmbeddings(recCtx); err != nil {
			return err
		}
	}
	var retired []string
	if store, ok := s.chunkRepo.(interfaces.ChunkGenerationStore); ok {
		retired, err = store.ListRetiredChunkIDs(recCtx, knowledge.TenantID, knowledge.ID, g.generation)
		if err != nil {
			return err
		}
	}
	s.cleanupRetiredGeneration(recCtx, kb, g, retired, previousModel, obsolete)
	return nil
}

func (s *knowledgeService) ownsCommittedGeneration(ctx context.Context, g *stagedGeneration) (bool, error) {
	k := g.knowledge
	if err := ctx.Err(); err != nil {
		return false, err
	}
	if s.currentAttemptSuperseded(ctx, k.ID) {
		return false, nil
	}
	if s.repo == nil {
		return true, nil
	}
	doc, err := s.repo.GetKnowledgeByID(ctx, k.TenantID, k.ID)
	if errors.Is(err, repository.ErrKnowledgeNotFound) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("verify committed generation %d for %s: %w", g.generation, k.ID, err)
	}
	if doc == nil || doc.KnowledgeBaseID != k.KnowledgeBaseID || doc.ActiveParseGeneration != g.generation ||
		doc.ParseStatus == types.ParseStatusDeleting || doc.ParseStatus == types.ParseStatusCancelled ||
		doc.ParseStatus == types.ManualKnowledgeStatusDraft || (k.FilePath != "" && doc.FilePath != k.FilePath) {
		return false, nil
	}
	if k.IsManual() {
		before, err := k.ManualMetadata()
		if err != nil || before == nil {
			return false, nil
		}
		now, err := doc.ManualMetadata()
		if err != nil || now == nil || now.Status != types.ManualKnowledgeStatusPublish || now.Version != before.Version || now.Content != before.Content {
			return false, nil
		}
	}
	if err := ctx.Err(); err != nil {
		return false, err
	}
	return true, nil
}

func (s *knowledgeService) cleanupStagedGeneration(ctx context.Context, g *stagedGeneration) {
	k := g.knowledge
	embeddingsRemoved := true
	if g.indexedAttempted {
		cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Minute)
		if err := g.engine.DeleteByChunkIDList(cleanup, g.textIDs, g.model.GetDimensions(), k.Type); err != nil {
			embeddingsRemoved = false
			logger.Warnf(cleanup, "Discard staged embeddings for %s: %v", k.ID, err)
		}
		cancel()
	}
	// If staged embedding deletion failed, keep the invisible disabled staged
	// chunk rows in place so the next successful PublishKnowledgeGeneration
	// collects their UUIDs in RetiredChunkIDs and retries index removal.
	if !embeddingsRemoved || len(g.ids) == 0 {
		return
	}
	cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Minute)
	defer cancel()
	var err error
	if store, ok := s.chunkRepo.(interfaces.ChunkGenerationStore); ok {
		err = store.DeleteStagedChunks(cleanup, k.TenantID, k.ID, g.generation, g.ids)
	} else {
		err = s.chunkRepo.DeleteChunks(cleanup, k.TenantID, g.ids)
	}
	if err != nil {
		logger.Warnf(cleanup, "Discard staged chunks for %s: %v", k.ID, err)
	}
}

type generationAttemptStarter interface {
	BeginGenerationAttempt(context.Context, *types.Knowledge, int, *types.KnowledgeProcessOverrides) error
}

type generationAttemptClaimer interface {
	ClaimGenerationAttempt(context.Context, *types.Knowledge, string, *types.KnowledgeProcessOverrides, int) (int, error)
}

func (s *knowledgeService) startGenerationProcessing(ctx context.Context, k *types.Knowledge) error {
	now := time.Now()
	if k.OctoLifecycle != nil {
		now = k.UpdatedAt
	}
	markKnowledgeProcessing(k, now)
	if starter, ok := s.repo.(generationAttemptStarter); ok {
		return starter.BeginGenerationAttempt(ctx, k, attemptFromCtx(ctx), nil)
	}
	return s.updateKnowledgeUnlessSourceReplaced(ctx, k)
}

func (s *knowledgeService) claimGenerationProcessing(ctx context.Context, k *types.Knowledge, traceID string) (int, error) {
	baselineAttempt := s.tracker().LatestAttempt(ctx, k.ID)
	now := time.Now()
	if k.OctoLifecycle != nil {
		now = k.UpdatedAt
	}
	markKnowledgeProcessing(k, now)
	if _, sqlTracker := s.tracker().(*spanTracker); sqlTracker {
		if claimer, ok := s.repo.(generationAttemptClaimer); ok {
			return claimer.ClaimGenerationAttempt(ctx, k, traceID, nil, baselineAttempt)
		}
	}
	if starter, ok := s.repo.(generationAttemptStarter); ok {
		if err := starter.BeginGenerationAttempt(ctx, k, 0, nil); err != nil {
			return 0, err
		}
	} else if err := s.updateKnowledgeUnlessSourceReplaced(ctx, k); err != nil {
		return 0, err
	}
	if root, n, err := s.tracker().OpenAttempt(ctx, k.ID, traceID); err == nil && root != nil {
		return n, nil
	} else if err != nil {
		logger.Warnf(ctx, "claimGenerationProcessing: OpenAttempt failed for %s: %v", k.ID, err)
	}
	return 0, nil
}

type generationFailureRecorder interface {
	RecordGenerationFailure(context.Context, *types.Knowledge, string, int) error
}

func (s *knowledgeService) failKnowledgeDuringStaging(ctx context.Context, k *types.Knowledge, stage, code, message string, cause error, retry bool) error {
	if current, err := s.canRecordProcessingFailure(ctx, k); !current {
		return err
	}
	if retry {
		s.failStageRetryable(ctx, k.ID, stage, code, message, cause)
		return fmt.Errorf("%s: %w", message, cause)
	}
	if err := s.recordGenerationFailure(ctx, k, cause.Error()); err != nil {
		if errors.Is(err, repository.ErrKnowledgeGenerationConflict) {
			return nil
		}
		return err
	}
	s.failStage(ctx, k.ID, stage, code, message, cause)
	return nil
}

func (s *knowledgeService) recordGenerationFailure(ctx context.Context, k *types.Knowledge, message string) error {
	if recorder, ok := s.repo.(generationFailureRecorder); ok {
		if err := recorder.RecordGenerationFailure(ctx, k, message, attemptFromCtx(ctx)); err != nil {
			return err
		}
		k.ParseStatus = types.ParseStatusFailed
		k.ErrorMessage = message
		return nil
	}
	k.ParseStatus = types.ParseStatusFailed
	k.ErrorMessage = message
	k.UpdatedAt = time.Now()
	return s.updateKnowledgeUnlessSourceReplaced(ctx, k)
}

func (g *stagedGeneration) enableEmbeddings(ctx context.Context) error {
	if g.engine == nil || g.model == nil || len(g.textIDs) == 0 {
		return nil
	}
	enabled := make(map[string]bool, len(g.textIDs))
	for _, id := range g.textIDs {
		enabled[id] = true
	}
	return g.engine.BatchUpdateChunkEnabledStatus(ctx, enabled)
}

func (s *knowledgeService) commitGeneration(ctx context.Context, g *stagedGeneration, next *types.Knowledge, replace bool, previousSize int64) (interfaces.KnowledgeGenerationPublishResult, error) {
	k := g.knowledge
	if publisher, ok := s.repo.(interfaces.KnowledgeGenerationPublisher); ok {
		params, err := repository.GenerationExpectations(k, attemptFromCtx(ctx))
		if err != nil {
			return interfaces.KnowledgeGenerationPublishResult{}, err
		}
		params.NextGeneration = g.generation
		params.StagedChunkIDs, params.StagedTextChunkIDs = g.ids, g.textIDs
		params.Indexed = g.indexedAttempted
		// Explicitly bound PG/SQLite vector stores also share the app database
		// (see internal/container/engine_factory.go), so verify local index
		// completeness whenever the composite engine uses local SQL storage.
		params.ExpectLocalEmbeddings = g.indexedAttempted && len(g.textIDs) > 0 && g.engine != nil && g.engine.UsesLocalSQLStore()
		params.NewStorageSize = next.StorageSize
		params.ParseStatus, params.SummaryStatus, params.EnableStatus = next.ParseStatus, next.SummaryStatus, next.EnableStatus
		params.EmbeddingModelID, params.UpdateEmbeddingModelID = next.EmbeddingModelID, replace
		params.Description, params.UpdateDescription = next.Description, replace
		params.ErrorMessage, params.ClearErrorMessage = next.ErrorMessage, next.ErrorMessage == ""
		params.ProcessedAt, params.UpdatedAt = next.ProcessedAt, next.UpdatedAt
		if replace {
			params.SetContentUpdatedAt = &next.UpdatedAt
		}
		return publisher.PublishKnowledgeGeneration(ctx, params)
	}

	if replace {
		if err := next.SetContentUpdatedAt(next.UpdatedAt); err != nil {
			return interfaces.KnowledgeGenerationPublishResult{}, err
		}
	}
	// In-memory repositories keep pointers to the inserted rows.
	res := interfaces.KnowledgeGenerationPublishResult{Metadata: next.Metadata, PreviousStorageSize: previousSize, StorageDelta: g.size - previousSize, UpdatedAt: next.UpdatedAt}
	for _, c := range g.chunks {
		c.IsEnabled = true
		c.Status = int(types.ChunkStatusDefault)
		if g.indexedAttempted && c.ChunkType == types.ChunkTypeText {
			c.Status = int(types.ChunkStatusIndexed)
		}
	}
	if err := g.enableEmbeddings(ctx); err != nil {
		return res, err
	}
	if err := s.repo.UpdateKnowledge(ctx, next); err != nil {
		return res, err
	}
	if res.StorageDelta != 0 && s.tenantRepo != nil {
		if err := s.tenantRepo.AdjustStorageUsed(ctx, k.TenantID, res.StorageDelta); err != nil {
			logger.Errorf(ctx, "Adjust tenant storage after publication: %v", err)
		}
	}
	return res, nil
}

func (s *knowledgeService) cleanupRetiredGeneration(ctx context.Context, kb *types.KnowledgeBase, g *stagedGeneration, retired []string, previousModel string, obsolete []string) {
	cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Minute)
	defer cancel()
	k := g.knowledge
	// Also pick up any soft-deleted retired IDs left unpurged by an earlier
	// failed DeleteByChunkIDList so index cleanup self-heals on later publishes.
	if store, ok := s.chunkRepo.(interfaces.ChunkGenerationStore); ok {
		if pendingRetired, err := store.ListRetiredChunkIDs(cleanup, k.TenantID, k.ID, g.generation); err == nil && len(pendingRetired) > 0 {
			seen := make(map[string]struct{}, len(retired)+len(pendingRetired))
			merged := make([]string, 0, len(retired)+len(pendingRetired))
			for _, id := range retired {
				if _, dup := seen[id]; !dup {
					seen[id] = struct{}{}
					merged = append(merged, id)
				}
			}
			for _, id := range pendingRetired {
				if _, dup := seen[id]; !dup {
					seen[id] = struct{}{}
					merged = append(merged, id)
				}
			}
			retired = merged
		}
	}
	embeddingsRemoved := true
	if len(retired) > 0 && g.engine != nil {
		remove := func(dim int) {
			if err := g.engine.DeleteByChunkIDList(cleanup, retired, dim, k.Type); err != nil {
				embeddingsRemoved = false
				logger.Warnf(cleanup, "Remove retired embeddings for %s: %v", k.ID, err)
			}
		}
		if g.model != nil {
			remove(g.model.GetDimensions())
		}
		if previousModel != "" && (g.model == nil || previousModel != kb.EmbeddingModelID) && s.modelService != nil {
			prev, err := s.modelService.GetEmbeddingModel(cleanup, previousModel)
			if err != nil {
				embeddingsRemoved = false
				logger.Warnf(cleanup, "Resolve previous embedding model: %v", err)
			} else if prev != nil && (g.model == nil || prev.GetDimensions() != g.model.GetDimensions()) {
				remove(prev.GetDimensions())
			}
		}
	}
	// Only physically purge the exact soft-deleted retired chunks whose index
	// entries were removed in this pass, so a delayed cleanup for an older
	// generation can never purge rows that a newer cleanup kept for retry.
	if embeddingsRemoved {
		if scopedPurger, ok := s.chunkRepo.(retiredChunkPurger); ok {
			if len(retired) > 0 {
				if _, err := scopedPurger.PurgeRetiredChunks(cleanup, k.TenantID, k.ID, retired); err != nil {
					logger.Warnf(cleanup, "Purge retired chunks for %s: %v", k.ID, err)
				}
			}
		} else if purger, ok := s.chunkRepo.(supersededChunkPurger); ok {
			if _, err := purger.PurgeSupersededChunksByKnowledgeID(cleanup, k.TenantID, k.ID); err != nil {
				logger.Warnf(cleanup, "Purge retired chunks for %s: %v", k.ID, err)
			}
		}
	}
	if len(obsolete) > 0 {
		obsolete = s.unreferencedGenerationImages(cleanup, g, obsolete)
	}
	if len(obsolete) > 0 {
		deleteExtractedImagesWithResolver(cleanup, s.newPathFileServiceResolver(cleanup, kb, s.resolveFileService(cleanup, kb)), knowledgeResourceOwners(s.resourceCatalog, k.ID), obsolete)
	}
	if s.graphEngine == nil {
		return
	}
	ns := types.NameSpace{KnowledgeBase: k.KnowledgeBaseID, Knowledge: k.ID}
	current := func() bool {
		if s.repo == nil {
			return true
		}
		doc, err := s.repo.GetKnowledgeByID(cleanup, k.TenantID, k.ID)
		return err == nil && doc != nil && doc.KnowledgeBaseID == ns.KnowledgeBase && doc.ActiveParseGeneration == g.generation
	}
	var err error
	if cleaner, ok := s.graphEngine.(interfaces.ChunkGraphCleaner); ok {
		err = cleaner.DelGraphByChunkIDs(cleanup, ns, retired, g.generation == 1 && current())
	} else if current() {
		err = s.graphEngine.DelGraph(cleanup, []types.NameSpace{ns})
	}
	if err != nil {
		logger.Warnf(cleanup, "Remove retired graph for %s: %v", k.ID, err)
	}
}

// The pre-staging snapshot is only a set of candidates. Include disabled
// staging rows here: a future generation may reuse a deduplicated image.
func (s *knowledgeService) unreferencedGenerationImages(ctx context.Context, g *stagedGeneration, urls []string) []string {
	k := g.knowledge
	if s.repo == nil || s.chunkRepo == nil {
		return nil
	}
	if _, persistent := s.repo.(interfaces.KnowledgeGenerationPublisher); !persistent {
		return nil
	}
	doc, err := s.repo.GetKnowledgeByID(ctx, k.TenantID, k.ID)
	if err != nil || doc == nil || doc.KnowledgeBaseID != k.KnowledgeBaseID || doc.ActiveParseGeneration != g.generation ||
		doc.ParseStatus == types.ParseStatusDeleting || doc.DeletedAt.Valid {
		return nil
	}
	var manual string
	if doc.IsManual() {
		meta, err := doc.ManualMetadata()
		if err != nil || meta == nil {
			return nil
		}
		manual = meta.Content
	}
	rows, err := s.chunkRepo.ListAllChunksByKnowledgeID(ctx, k.TenantID, k.ID)
	if err != nil {
		logger.Warnf(ctx, "Skipping image deletion for %s: cannot verify current references: %v", k.ID, err)
		return nil
	}
	var infos []string
	for _, c := range rows {
		if c != nil && !c.DeletedAt.Valid && c.ImageInfo != "" {
			infos = append(infos, c.ImageInfo)
		}
	}
	retained := map[string]bool{k.FilePath: true, doc.FilePath: true}
	for _, url := range collectImageURLs(ctx, infos) {
		retained[url] = true
	}
	return slices.DeleteFunc(urls, func(url string) bool {
		if url == "" || retained[url] || strings.Contains(manual, url) {
			return true
		}
		return slices.ContainsFunc(rows, func(c *types.Chunk) bool {
			return c != nil && !c.DeletedAt.Valid && strings.Contains(c.Content, url)
		})
	})
}
