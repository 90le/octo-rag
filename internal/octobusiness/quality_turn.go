package octobusiness

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"slices"
	"strings"

	"github.com/Tencent/WeKnora/internal/types"
)

// QualityTurnKey names server-produced metadata in the durable Octo inbox.
const QualityTurnKey = "octo_quality_turn_v1"

const (
	// Keep durable inbox evidence aligned with the bounded model-visible
	// transcript/read budgets. Chunk citations remain verifiable through the
	// assistant message references; Wiki and document-only proofs are kept
	// first-class and overflow fails closed through Truncated.
	qualityTurnMaxBytes   = 64 << 10
	qualityTurnMaxSources = 512
)

// QualitySource identifies a retrieved Wiki page, a cited chunk or a
// version-bound physical document page read.
type QualitySource struct {
	Library         string `json:"library"`
	WikiSlug        string `json:"wiki_slug,omitempty"`
	Version         int    `json:"wiki_version,omitempty"`
	Digest          string `json:"wiki_digest,omitempty"`
	ChunkID         string `json:"chunk_id,omitempty"`
	ContentRevision int    `json:"content_revision,omitempty"`
	ContentDigest   string `json:"content_digest,omitempty"`
	DocumentID      string `json:"document_id,omitempty"`
	DocumentVersion string `json:"document_version,omitempty"`
	DocumentDigest  string `json:"document_digest,omitempty"`
	DocumentPages   string `json:"document_pages,omitempty"`
}

// QualityTurn records a completed question-answer attempt, including retrieval health.
type QualityTurn struct {
	Status    string          `json:"status"`
	Sources   []QualitySource `json:"sources,omitempty"`
	Truncated bool            `json:"truncated,omitempty"`
}

// RecordQualityTurn captures evidence from verified tool results and final citations.
func RecordQualityTurn(ctx context.Context, refs []*types.SearchResult, failed bool) {
	trace, _ := ctx.Value(retrievalTraceKey{}).(*RetrievalTrace)
	if trace == nil {
		return
	}
	trace.mu.Lock()
	defer trace.mu.Unlock()
	turn := &QualityTurn{Status: "answered"}
	switch {
	case failed:
		turn.Status = "failed"
	case trace.failed:
		turn.Status = "retrieval_warning"
	case trace.succeeded:
		turn.Status = "retrieved"
	}
	for _, ref := range refs {
		if ref == nil || ref.ID == "" || ref.KnowledgeBaseID == "" {
			continue
		}
		if strings.HasPrefix(ref.ID, "document:") {
			if ref.KnowledgeID != "" && ref.ResultDocumentVersion != "" && len(ref.ResultDocumentDigest) == 64 &&
				types.ValidateDocumentPages(ref.ResultDocumentPages) {
				recordDocumentQualitySource(&trace.documentRead, QualitySource{
					Library: ref.KnowledgeBaseID, DocumentID: ref.KnowledgeID,
					DocumentVersion: ref.ResultDocumentVersion, DocumentDigest: ref.ResultDocumentDigest,
					DocumentPages: ref.ResultDocumentPages,
				})
			}
			continue
		}
		item := QualitySource{
			Library: ref.KnowledgeBaseID, ChunkID: ref.ID, ContentRevision: ref.ContentRevision,
		}
		if ref.Content != "" {
			sum := sha256.Sum256([]byte(ref.Content))
			item.ContentDigest = hex.EncodeToString(sum[:])
		}
		if !slices.Contains(turn.Sources, item) {
			turn.Sources = append(turn.Sources, item)
		}
	}
	for _, src := range trace.wikiRead {
		if !slices.Contains(turn.Sources, src) {
			turn.Sources = append(turn.Sources, src)
		}
	}
	for _, src := range trace.documentRead {
		if !slices.Contains(turn.Sources, src) {
			turn.Sources = append(turn.Sources, src)
		}
	}
	compactQualityTurn(turn)
	trace.quality = turn
}

// RecordDocumentEvidence adds server-verified physical document reads from
// shared team evidence to this turn's trace.
func RecordDocumentEvidence(ctx context.Context, evidence []types.DocumentReadEvidence) {
	trace, ok := ctx.Value(retrievalTraceKey{}).(*RetrievalTrace)
	if !ok || trace == nil {
		return
	}
	trace.mu.Lock()
	defer trace.mu.Unlock()
	for _, ev := range evidence {
		if ev.KnowledgeBaseID == "" || ev.KnowledgeID == "" || ev.Version == "" ||
			len(ev.Digest) != 64 || !types.ValidateDocumentPages(ev.Pages) {
			continue
		}
		recordDocumentQualitySource(&trace.documentRead, QualitySource{
			Library: ev.KnowledgeBaseID, DocumentID: ev.KnowledgeID,
			DocumentVersion: ev.Version, DocumentDigest: ev.Digest, DocumentPages: ev.Pages,
		})
	}
}

func recordDocumentQualitySource(sources *[]QualitySource, item QualitySource) {
	if item.Library == "" || item.DocumentID == "" || item.DocumentVersion == "" ||
		len(item.DocumentDigest) != 64 || !types.ValidateDocumentPages(item.DocumentPages) {
		return
	}
	for i := range *sources {
		existing := &(*sources)[i]
		if existing.Library != item.Library || existing.DocumentID != item.DocumentID ||
			existing.DocumentVersion != item.DocumentVersion || existing.DocumentDigest != item.DocumentDigest {
			continue
		}
		merged, ok := types.MergeDocumentPages(existing.DocumentPages, item.DocumentPages)
		if !ok {
			return
		}
		existing.DocumentPages = merged
		return
	}
	*sources = append(*sources, item)
}

func compactQualityTurn(turn *QualityTurn) {
	if turn == nil {
		return
	}
	proof := make([]QualitySource, 0)
	chunks := make([]QualitySource, 0)
	for _, source := range turn.Sources {
		if source.WikiSlug != "" || source.DocumentID != "" {
			if !slices.Contains(proof, source) {
				proof = append(proof, source)
			}
		} else if source.ChunkID != "" && !slices.Contains(chunks, source) {
			chunks = append(chunks, source)
		}
	}
	if len(proof) > qualityTurnMaxSources {
		proof = proof[:qualityTurnMaxSources]
		turn.Truncated = true
	}
	if chunkLimit := qualityTurnMaxSources - len(proof); len(chunks) > chunkLimit {
		chunks = chunks[:chunkLimit]
	}
	turn.Sources = append(append([]QualitySource(nil), chunks...), proof...)
	raw, _ := json.Marshal(turn)
	for len(raw) > qualityTurnMaxBytes && len(chunks) > 0 {
		chunks = chunks[:len(chunks)-1]
		turn.Sources = append(append([]QualitySource(nil), chunks...), proof...)
		raw, _ = json.Marshal(turn)
	}
	for len(raw) > qualityTurnMaxBytes && len(proof) > 0 {
		turn.Truncated = true
		proof = proof[:len(proof)-1]
		turn.Sources = append(append([]QualitySource(nil), chunks...), proof...)
		raw, _ = json.Marshal(turn)
	}
	if len(raw) > qualityTurnMaxBytes {
		turn.Sources = nil
		turn.Truncated = true
	}
}

// EncodedQualityTurn returns optional server-produced inbox metadata.
func EncodedQualityTurn(ctx context.Context) string {
	trace, _ := ctx.Value(retrievalTraceKey{}).(*RetrievalTrace)
	if trace == nil {
		return ""
	}
	trace.mu.Lock()
	defer trace.mu.Unlock()
	if trace.quality == nil {
		return ""
	}
	compactQualityTurn(trace.quality)
	encoded, _ := json.Marshal(trace.quality)
	return string(encoded)
}
