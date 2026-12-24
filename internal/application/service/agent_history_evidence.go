package service

import (
	"context"
	"errors"
	"time"

	"github.com/Tencent/WeKnora/internal/agent"
	"github.com/Tencent/WeKnora/internal/agent/tools"
	chatpipeline "github.com/Tencent/WeKnora/internal/application/service/chat_pipeline"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
)

// agentHistoryEvidence is a read-only view for one turn. Its targets come
// from the current agent after delegated limits, never from the old request.
type agentHistoryEvidence struct {
	interfaces.MessageRepository
	documents interfaces.KnowledgeService
	chunks    interfaces.ChunkService
	wikiPages interfaces.WikiPageService
	targets   types.SearchTargets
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

func (h *agentHistoryEvidence) project(ctx context.Context, refs types.References, agentTurn bool) (types.References, bool) {
	return h.verifyReferences(ctx, refs, agentTurn, nil)
}

// Temporary tool pages have their own digest of the authorized view. Raw
// history and resumed requests retain their byte-exact verification.
func (h *agentHistoryEvidence) currentPages(ctx context.Context, proofs []tools.ResultPageProof) bool {
	refs := make(types.References, len(proofs))
	for i, p := range proofs {
		refs[i] = &types.SearchResult{ID: p.ID, KnowledgeID: p.KnowledgeID, KnowledgeBaseID: p.KnowledgeBaseID, ContentRevision: p.ContentRevision}
	}
	_, ok := h.verifyReferences(ctx, refs, true, proofs)
	return ok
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
		if proofs != nil {
			if !proofs[i].Current(ctx, k, c) {
				return nil, false
			}
			continue
		}
		if !types.MatchesReferenceChunk(k, c, r) {
			return nil, false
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

// A checkpoint has no source list of its own. Reuse it only for a bounded,
// fully observable conversation without retrieval. Otherwise the loader
// rebuilds the window from the original rows, without using the old cursor.
func (h *agentHistoryEvidence) GetLatestContextCheckpoint(ctx context.Context, id string) (*types.Message, error) {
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
	for _, m := range rows {
		if len(m.KnowledgeReferences) > 0 || agent.HasKnowledgeHistory(m.AgentSteps) {
			return nil, nil
		}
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
		if m.Role != "assistant" || !m.IsCompleted || (len(m.KnowledgeReferences) == 0 && !agent.HasKnowledgeHistory(m.AgentSteps)) {
			continue
		}
		// Keep the cursor and page size intact. Never replay intermediate
		// tool outputs or reasoning: the cited subset covers only the answer.
		view := *m
		view.AgentSteps = nil
		if !h.current(ctx, m.KnowledgeReferences) {
			view.IsCompleted = false
			view.Content = ""
		}
		rows[i] = &view
	}
	return rows, nil
}

// A suspended call may execute a side effect. Never silently rewrite its
// arguments or replay retrieval output without a verifiable source.
func (h *agentHistoryEvidence) validateResume(ctx context.Context, raw []byte) error {
	snap, err := agent.DecodeRunSnapshot(raw)
	if err != nil {
		return err
	}
	if len(snap.KnowledgeRefs) == 0 && !agent.HasKnowledgeHistory(snap.DisplaySteps()) {
		return nil
	}
	if !h.current(ctx, snap.KnowledgeRefs) {
		return errors.New("knowledge evidence is no longer available, start a new request")
	}
	return nil
}
