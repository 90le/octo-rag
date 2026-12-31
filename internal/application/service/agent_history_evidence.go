package service

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"sync"
	"time"

	"github.com/Tencent/WeKnora/internal/agent"
	"github.com/Tencent/WeKnora/internal/agent/collaboration"
	"github.com/Tencent/WeKnora/internal/agent/compaction"
	"github.com/Tencent/WeKnora/internal/agent/tools"
	chatpipeline "github.com/Tencent/WeKnora/internal/application/service/chat_pipeline"
	"github.com/Tencent/WeKnora/internal/models/chat"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
)

const maxResumeSourceProofs = 4096

var errResumeKnowledgeUnavailable = errors.New("knowledge evidence is no longer available, start a new request")

// agentHistoryEvidence is a read-only view for one turn. Its targets come
// from the current agent after delegated limits, never from the old request.
type agentHistoryEvidence struct {
	interfaces.MessageRepository
	documents         interfaces.KnowledgeService
	chunks            interfaces.ChunkService
	wikiPages         interfaces.WikiPageService
	targets           types.SearchTargets
	extensions        func(context.Context, *types.QARequest, types.SearchTargets, []types.ResumeSource) error
	historyMu         sync.Mutex
	historySrc        map[string][]types.ResumeSource
	scopedTurns       map[string]bool
	checkpointSummary string
	checkpointSources []types.ResumeSource
}

func (h *agentHistoryEvidence) recordHistorySources(messageID string, sources []types.ResumeSource) {
	h.historyMu.Lock()
	defer h.historyMu.Unlock()
	if h.historySrc == nil {
		h.historySrc = make(map[string][]types.ResumeSource)
	}
	h.historySrc[messageID] = append([]types.ResumeSource(nil), sources...)
}

func (h *agentHistoryEvidence) clearHistorySources(messageID string) {
	h.historyMu.Lock()
	defer h.historyMu.Unlock()
	delete(h.historySrc, messageID)
	delete(h.scopedTurns, messageID)
}

func (h *agentHistoryEvidence) recordScopedHistoryTurn(messageID string, scoped bool) {
	h.historyMu.Lock()
	defer h.historyMu.Unlock()
	if !scoped {
		delete(h.scopedTurns, messageID)
		return
	}
	if h.scopedTurns == nil {
		h.scopedTurns = make(map[string]bool)
	}
	h.scopedTurns[messageID] = true
}

func (h *agentHistoryEvidence) isScopedHistoryTurn(messageID string) bool {
	h.historyMu.Lock()
	defer h.historyMu.Unlock()
	return h.scopedTurns[messageID]
}

// loadedHistorySources returns only sources belonging to turns that actually
// survived session loading, checkpointing and token-budget trimming.
func (h *agentHistoryEvidence) loadedHistorySources(messages []chat.Message) []types.ResumeSource {
	h.historyMu.Lock()
	defer h.historyMu.Unlock()
	turns := make(map[string]bool)
	seen := make(map[types.ResumeSource]bool)
	var out []types.ResumeSource
	for _, message := range messages {
		var sources []types.ResumeSource
		if message.Kind == chat.MessageKindCompactionSummary && message.Content == h.checkpointSummary {
			sources = h.checkpointSources
		} else {
			turn := message.TurnID
			if turn == "" || turns[turn] {
				continue
			}
			turns[turn] = true
			sources = h.historySrc[turn]
		}
		for _, source := range sources {
			if seen[source] {
				continue
			}
			seen[source] = true
			out = append(out, source)
		}
	}
	return out
}

func (h *agentHistoryEvidence) current(ctx context.Context, refs types.References) bool {
	if len(refs) == 0 {
		return false
	}
	_, ok := h.project(ctx, refs, true)
	return ok
}

// CurrentStreamReferences is called only after session and message ownership
// checks. Reconnects have no fresh agent request. Resolve the viewer's KB
// permissions, IM and application scopes independently of session ownership.
func (s *sessionService) CurrentStreamReferences(ctx context.Context, refs types.References) (types.References, bool) {
	h := agentHistoryEvidence{documents: s.knowledgeService, chunks: s.chunkService}
	return h.project(ctx, refs, false)
}

// ValidateResumeSources re-authorizes every source exposed before a channel
// wait, using this turn's freshly built search targets. Unrelated open-library
// changes leave an allowed source intact; revoked, deleted or
// explicitly excluded sources fail closed.
func (s *sessionService) ValidateResumeSources(ctx context.Context, req *types.QARequest, sources []types.ResumeSource) error {
	if s == nil || req == nil || s.knowledgeService == nil || s.chunkService == nil || s.knowledgeBaseService == nil {
		return errResumeKnowledgeUnavailable
	}
	if len(sources) == 0 {
		return nil
	}
	if len(req.KnowledgeIDs) > 0 {
		allowedDocs := make(map[string]bool, len(req.KnowledgeIDs))
		for _, id := range req.KnowledgeIDs {
			if id != "" {
				allowedDocs[id] = true
			}
		}
		for _, source := range sources {
			if !allowedDocs[source.KnowledgeID] {
				return errResumeKnowledgeUnavailable
			}
		}
	}
	tenant, ok := types.TenantIDFromContext(ctx)
	if !ok || tenant == 0 {
		return errResumeKnowledgeUnavailable
	}
	targets, err := s.buildSearchTargets(ctx, tenant, req.KnowledgeBaseIDs, req.KnowledgeIDs, req.TagScopes)
	if err != nil || len(targets) == 0 {
		return errResumeKnowledgeUnavailable
	}
	h := agentHistoryEvidence{documents: s.knowledgeService, chunks: s.chunkService, targets: targets}
	if validator, ok := s.agentService.(interface {
		ValidateResumeSourceExtensions(context.Context, *types.QARequest, types.SearchTargets, []types.ResumeSource) error
	}); ok {
		h.extensions = validator.ValidateResumeSourceExtensions
	}
	return h.resumeSourcesWithExtensionsCurrent(ctx, req, sources)
}

func (h *agentHistoryEvidence) resumeSourcesWithExtensionsCurrent(
	ctx context.Context, req *types.QARequest, sources []types.ResumeSource,
) error {
	var chunks, extensions []types.ResumeSource
	for _, source := range sources {
		switch source.Kind {
		case "", types.ResumeSourceKindChunk:
			chunks = append(chunks, source)
		case types.ResumeSourceKindResource, types.ResumeSourceKindDocument:
			extensions = append(extensions, source)
		default:
			return errResumeKnowledgeUnavailable
		}
	}
	if !h.resumeSourcesCurrent(ctx, chunks) {
		return errResumeKnowledgeUnavailable
	}
	if len(extensions) > 0 {
		if h.extensions == nil || h.extensions(ctx, req, h.targets, extensions) != nil {
			return errResumeKnowledgeUnavailable
		}
	}
	return nil
}

func (h *agentHistoryEvidence) project(ctx context.Context, refs types.References, agentTurn bool) (types.References, bool) {
	return h.verifyReferences(ctx, refs, agentTurn, nil)
}

// Chunk proofs track live access across syncs. Document-only proofs remain
// bound to the independently authorized original version and bytes.
func (h *agentHistoryEvidence) currentPages(ctx context.Context, proofs []tools.ResultPageProof) bool {
	refs := make(types.References, len(proofs))
	for i, p := range proofs {
		refs[i] = &types.SearchResult{ID: p.ID, KnowledgeID: p.KnowledgeID, KnowledgeBaseID: p.KnowledgeBaseID, ContentRevision: p.ContentRevision}
	}
	_, ok := h.verifyReferences(ctx, refs, true, proofs)
	return ok
}

func (h *agentHistoryEvidence) resumeSourcesCurrent(ctx context.Context, sources []types.ResumeSource) bool {
	if len(sources) == 0 {
		return true
	}
	if len(sources) > maxResumeSourceProofs {
		return false
	}
	proofs := make([]tools.ResultPageProof, 0, len(sources))
	for _, source := range sources {
		if source.Kind != "" && source.Kind != types.ResumeSourceKindChunk {
			return false
		}
		digest, err := hex.DecodeString(source.Digest)
		if err != nil || len(digest) != sha256.Size || source.KnowledgeBaseID == "" ||
			source.KnowledgeID == "" || source.ChunkID == "" || source.ContentRevision < 0 {
			return false
		}
		var sum [sha256.Size]byte
		copy(sum[:], digest)
		proofs = append(proofs, tools.ResultPageProof{
			ID: source.ChunkID, KnowledgeID: source.KnowledgeID, KnowledgeBaseID: source.KnowledgeBaseID,
			ContentRevision: source.ContentRevision, Digest: sum,
		})
	}
	return h.currentPages(ctx, proofs)
}

func (h *agentHistoryEvidence) verifyReferences(ctx context.Context, refs types.References, agentTurn bool, proofs []tools.ResultPageProof) (types.References, bool) {
	tenant, ok := types.TenantIDFromContext(ctx)
	if !ok || tenant == 0 || h.documents == nil || len(refs) == 0 {
		return nil, false
	}
	if proofs != nil && len(proofs) != len(refs) {
		return nil, false
	}
	chunksRequired := proofs == nil
	for _, proof := range proofs {
		if !proof.DocumentOnly() {
			chunksRequired = true
			break
		}
	}
	if chunksRequired && h.chunks == nil {
		return nil, false
	}
	ids := make([]string, 0, len(refs))
	for i, r := range refs {
		if r == nil || r.ID == "" || r.KnowledgeID == "" || r.KnowledgeBaseID == "" || !types.IMKnowledgeScopeAllows(ctx, r.KnowledgeBaseID) {
			return nil, false
		}
		if proofs != nil && proofs[i].DocumentOnly() &&
			(r.ID != tools.DocumentResultSourceID(r.KnowledgeID) || proofs[i].ID != r.ID ||
				proofs[i].KnowledgeID != r.KnowledgeID || proofs[i].KnowledgeBaseID != r.KnowledgeBaseID) {
			return nil, false
		}
		if key, ok := types.TenantAPIKeyScopeFromContext(ctx); ok && !key.AllowsKnowledgeBase(r.KnowledgeBaseID) {
			return nil, false
		}
		if agentTurn && !chatpipeline.PermitsHistoryRef(ctx, h.targets, r, nil) {
			return nil, false
		}
		ids = append(ids, r.KnowledgeID)
	}
	docs, err := h.documents.GetKnowledgeBatchWithSharedAccess(ctx, tenant, ids)
	if err != nil {
		return nil, false
	}
	allowed := make(map[string]*types.Knowledge, len(docs))
	for _, k := range docs {
		if types.IsCurrentReferenceDocument(k) {
			allowed[k.ID] = k
		}
	}
	out := make(types.References, 0, len(refs))
	for i, r := range refs {
		k := allowed[r.KnowledgeID]
		if k == nil || k.KnowledgeBaseID != r.KnowledgeBaseID {
			return nil, false
		}
		if proofs != nil && proofs[i].DocumentOnly() {
			if _, err := tools.AuthorizeLoadedKnowledge(ctx, h.targets, k, h.documents); err != nil {
				return nil, false
			}
			if !proofs[i].Current(ctx, k, nil) {
				return nil, false
			}
			continue
		}
		c, err := h.chunks.GetChunkByIDOnly(ctx, r.ID)
		if err != nil || c == nil || (agentTurn && !chatpipeline.PermitsHistoryRef(ctx, h.targets, r, c)) {
			return nil, false
		}
		checkRef := r
		if agentTurn && proofs == nil && (len(r.SubChunkID) > 0 || len(r.MatchedImages) > 0 || len(r.EvidenceHandles) > 0) {
			for _, img := range r.MatchedImages {
				if img.KnowledgeBaseID == "" || img.KnowledgeBaseID == r.KnowledgeBaseID {
					continue
				}
				if !types.IMKnowledgeScopeAllows(ctx, img.KnowledgeBaseID) {
					return nil, false
				}
				if key, ok := types.TenantAPIKeyScopeFromContext(ctx); ok && !key.AllowsKnowledgeBase(img.KnowledgeBaseID) {
					return nil, false
				}
				imgAllowed := false
				for _, target := range h.targets {
					if target != nil && target.TenantID != 0 && target.KnowledgeBaseID == img.KnowledgeBaseID {
						imgAllowed = true
						break
					}
				}
				if !imgAllowed {
					return nil, false
				}
			}
			stripped := *r
			stripped.SubChunkID = nil
			stripped.MatchedImages = nil
			stripped.EvidenceHandles = nil
			checkRef = &stripped
		}
		if !types.IsCurrentReferenceChunk(k, c, checkRef) {
			return nil, false
		}
		if _, scoped := types.IMOriginalsFromContext(ctx); scoped {
			if k.TenantID != tenant {
				return nil, false
			}
			c = types.IMTextChunk(k, c)
			if c == nil || c.Content == "" {
				return nil, false
			}
		}
		if proofs != nil {
			continue
		}
		out = append(out, &types.SearchResult{
			ID: c.ID, KnowledgeID: k.ID, KnowledgeBaseID: k.KnowledgeBaseID,
			KnowledgeTitle: k.Title, KnowledgeFilename: k.FileName,
			Content: c.Content, ContentRevision: c.ContentRevision, ChunkIndex: c.ChunkIndex,
			Seq: r.Seq, StartAt: c.StartAt, EndAt: c.EndAt, Score: r.Score,
			ChunkType: string(c.ChunkType), ImageInfo: c.ImageInfo,
		})
	}
	return out, true
}

// Reconstruct the checkpoint's provenance from every covered answer. If the
// prefix is incomplete or revoked, let the loader rebuild from individual rows.
func (h *agentHistoryEvidence) GetLatestContextCheckpoint(ctx context.Context, id string) (*types.Message, error) {
	h.historyMu.Lock()
	h.checkpointSummary, h.checkpointSources = "", nil
	h.historyMu.Unlock()
	cp, err := h.MessageRepository.GetLatestContextCheckpoint(ctx, id)
	if err != nil || cp == nil || cp.ContextCheckpoint == nil {
		return nil, err
	}
	rows, err := h.MessageRepository.ListMessagesBySessionBeforeCursorForLLM(
		ctx, id, cp.CreatedAt.Add(time.Microsecond), "", agentHistoryPageSize,
	)
	if err != nil || len(rows) == 0 || len(rows) >= agentHistoryPageSize || rows[0].ID != cp.ID {
		return nil, err
	}
	var validated []types.ResumeSource
	seen := make(map[types.ResumeSource]bool)
	for _, m := range rows {
		if m.Role != "assistant" || !m.IsCompleted || m.IsFallback {
			continue
		}
		sources, _, ok := h.validateHistoryMessage(ctx, m)
		if !ok {
			return nil, nil
		}
		for _, source := range sources {
			if seen[source] {
				continue
			}
			if len(validated) >= maxResumeSourceProofs {
				return nil, nil
			}
			seen[source] = true
			validated = append(validated, source)
		}
	}
	if len(validated) > 0 {
		summary := historicalCheckpointSummary(cp.ContextCheckpoint.Summary)
		if summary == "" {
			return nil, nil
		}
		h.historyMu.Lock()
		h.checkpointSummary = compaction.SummaryMessage(summary).Content
		h.checkpointSources = validated
		h.historyMu.Unlock()
	}
	return cp, nil
}

func (h *agentHistoryEvidence) ListMessagesBySessionBeforeCursorForLLM(
	ctx context.Context, id string, before time.Time, beforeID string, limit int,
) ([]*types.Message, error) {
	page, err := h.MessageRepository.ListMessagesBySessionBeforeCursorForLLM(ctx, id, before, beforeID, limit)
	if err != nil {
		return nil, err
	}
	rows := append([]*types.Message(nil), page...)
	for i, m := range rows {
		if m.Role != "assistant" || !m.IsCompleted {
			continue
		}
		// Keep the cursor and page size intact. Ordinary completed non-fallback
		// turns are replayed after verifying any live KB references or complete
		// source proofs; only turns whose referenced KB/documents were revoked,
		// deleted, or reverted to draft (or fallback rows) are closed so their
		// content, references, steps, and proof never enter the model context.
		view := *m
		sources, scoped, ok := h.validateHistoryMessage(ctx, m)
		if !ok {
			h.clearHistorySources(m.ID)
			view.IsCompleted = true
			view.IsFallback = true
			view.Content = historicalClosedTurn
			view.KnowledgeReferences = nil
			view.AgentSteps = nil
			view.Images = nil
			view.ExecutionContext.ResultSourceProof = nil
		} else {
			h.recordScopedHistoryTurn(m.ID, scoped)
			if scoped {
				view.AgentSteps = nil
			}
			if len(sources) > 0 {
				h.recordHistorySources(m.ID, sources)
			} else {
				h.historyMu.Lock()
				delete(h.historySrc, m.ID)
				h.historyMu.Unlock()
			}
		}
		rows[i] = &view
	}
	return rows, nil
}

// validateHistoryMessage returns the exact sources that must remain allowed
// before a historical assistant answer can enter another turn.
//
// Ordinary multi-turn history enforces live enterprise KB authorization rather
// than requiring strict ResultSourceProof.Complete + AnswerDigest equality:
//   - When a complete runtime ResultSourceProof with sources is present (even if
//     AnswerDigest shifted after IM delivery receipt suffixes), verify those
//     sources against the live scope.
//   - When KnowledgeReferences are present, verify via live DB and h.targets
//     that every referenced KB, document, and chunk is still authorized, not
//     deleted, and not a draft.
//   - When neither proof sources nor KnowledgeReferences are present on a
//     completed non-fallback message (plain chat, workspace summary, resend
//     receipt, or knowledge tools without chunk refs), replay cleanly while
//     stripping knowledge-tool AgentSteps so the next turn retrieves fresh
//     evidence from the live scope.
func (h *agentHistoryEvidence) validateHistoryMessage(
	ctx context.Context, message *types.Message,
) ([]types.ResumeSource, bool, bool) {
	if message == nil || message.IsFallback {
		return nil, false, false
	}
	proof := message.ExecutionContext.ResultSourceProof
	scoped := len(message.KnowledgeReferences) > 0 || agent.HasKnowledgeHistory(message.AgentSteps) ||
		(proof != nil && len(proof.Sources) > 0)

	var sources []types.ResumeSource
	seen := make(map[types.ResumeSource]bool)
	appendUnique := func(incoming []types.ResumeSource) bool {
		for _, source := range incoming {
			if source.Kind == "" {
				source.Kind = types.ResumeSourceKindChunk
			}
			if seen[source] {
				continue
			}
			if len(sources) >= maxResumeSourceProofs {
				return false
			}
			seen[source] = true
			sources = append(sources, source)
		}
		return true
	}

	if proof != nil && proof.Complete {
		if verified, err := collaboration.ValidateStoredResultSourceProof(proof, message.Content); err == nil {
			if !appendUnique(verified) {
				return nil, true, false
			}
		} else if len(proof.Sources) > 0 &&
			proof.Version == types.ResultSourceProofVersion &&
			proof.Authority == types.SourceProofAuthorityRuntime &&
			len(proof.Sources) <= maxResumeSourceProofs {
			// Legacy or IM-suffixed answers can have a shifted AnswerDigest while
			// still recording valid runtime sources; keep enforcing live auth on them.
			if !appendUnique(proof.Sources) {
				return nil, true, false
			}
		}
	}

	if len(message.KnowledgeReferences) > 0 {
		referenced, ok := h.historyReferenceSources(ctx, message.KnowledgeReferences)
		if !ok {
			return nil, true, false
		}
		if !appendUnique(referenced) {
			return nil, true, false
		}
	}
	if len(sources) > 0 && h.resumeSourcesWithExtensionsCurrent(ctx, nil, sources) != nil {
		return nil, true, false
	}
	return sources, scoped, true
}

func (h *agentHistoryEvidence) historyReferenceSources(
	ctx context.Context, refs types.References,
) ([]types.ResumeSource, bool) {
	projected, ok := h.project(ctx, refs, true)
	if !ok || len(projected) > maxResumeSourceProofs {
		return nil, false
	}
	sources := make([]types.ResumeSource, 0, len(projected))
	seen := make(map[types.ResumeSource]bool, len(projected))
	for _, ref := range projected {
		source, valid := agent.ResumeSourceFromReference(ref)
		if !valid {
			return nil, false
		}
		if seen[source] {
			continue
		}
		seen[source] = true
		sources = append(sources, source)
	}
	return sources, true
}

// A suspended call may execute a side effect. Never silently rewrite its
// arguments or replay retrieval output without a verifiable source.
func (h *agentHistoryEvidence) validateResume(ctx context.Context, raw []byte) error {
	snap, err := agent.DecodeRunSnapshot(raw)
	if err != nil {
		return err
	}
	sources, err := snap.ResumeSources()
	if err != nil {
		return err
	}
	if len(sources) > 0 || (snap.SourceManifestVersion == agent.RunSourceManifestVersion && agent.HasKnowledgeSourceHistory(snap.DisplaySteps())) {
		if h.resumeSourcesWithExtensionsCurrent(ctx, nil, sources) != nil {
			return errResumeKnowledgeUnavailable
		}
	}
	if len(snap.KnowledgeRefs) > 0 && !h.current(ctx, snap.KnowledgeRefs) {
		return errResumeKnowledgeUnavailable
	}
	return nil
}
