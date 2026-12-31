package types

import (
	"encoding/json"
	"time"
)

// IsPublishedKnowledgeForAnswer is shared by retrieval and public IM tools.
// Preparing repository candidates and manual drafts must not become answers.
func IsPublishedKnowledgeForAnswer(k *Knowledge) bool {
	if k == nil || k.EnableStatus != "enabled" || !KnowledgeLifecycleAllows(k, time.Now()) {
		return false
	}
	if k.Channel == ConnectorTypeGitHub || k.Channel == "local_folder" {
		var metadata map[string]string
		if json.Unmarshal(k.Metadata, &metadata) != nil || metadata["sync_target_external_id"] != "" {
			return false
		}
	}
	if k.IsManual() {
		meta, err := k.ManualMetadata()
		return err == nil && meta != nil && meta.Status == ManualKnowledgeStatusPublish
	}
	return true
}

// IsCurrentReferenceDocument checks publication and removal, not read access.
func IsCurrentReferenceDocument(k *Knowledge) bool {
	if !IsPublishedKnowledgeForAnswer(k) || k.DeletedAt.Valid || k.ParseStatus == ParseStatusDeleting {
		return false
	}
	// Cancellation stops the attempt, not the last published document. A
	// successful switch sets processed_at (completed cloned docs also carry
	// enable_status=enabled with storage_size>0). A cancelled initial parse has
	// neither and stays hidden.
	return k.ParseStatus != ParseStatusCancelled || (k.ProcessedAt != nil && !k.ProcessedAt.IsZero()) || k.StorageSize > 0
}

// MatchesReferenceChunk assumes a currently published, authorized document.
// Stored references omit ContentRevision, so compare the body even at revision
// zero. A merged or media reference cannot be verified from a single chunk.
func MatchesReferenceChunk(k *Knowledge, c *Chunk, r *SearchResult) bool {
	return liveReferenceChunk(k, c, r) && c.Content == r.Content && c.ContentRevision == r.ContentRevision
}

// IsCurrentReferenceChunk verifies publication, identity and availability of a
// single chunk across content syncs. Callers must independently authorize the KB.
func IsCurrentReferenceChunk(k *Knowledge, c *Chunk, r *SearchResult) bool {
	return liveReferenceChunk(k, c, r) && IsCurrentReferenceDocument(k)
}

// IsCurrentCitedChunk checks that a stored citation still points to a live,
// published chunk: empty metadata-only citations and tampered same-revision
// bodies fail closed, while forward background sync revisions remain valid.
func IsCurrentCitedChunk(k *Knowledge, c *Chunk, r *SearchResult) bool {
	if !IsCurrentReferenceChunk(k, c, r) || r.Content == "" ||
		(r.ChunkType != "" && r.ChunkType != string(c.ChunkType)) {
		return false
	}
	if r.ContentRevision == c.ContentRevision {
		if r.Content == c.Content {
			return true
		}
		projected, ok := IMTextProjectionContent(k, c)
		return ok && projected == r.Content
	}
	return r.ContentRevision >= 0 && c.ContentRevision > r.ContentRevision
}

func liveReferenceChunk(k *Knowledge, c *Chunk, r *SearchResult) bool {
	return k != nil && c != nil && r != nil && k.TenantID != 0 && c.TenantID == k.TenantID &&
		c.ParseGeneration == k.ActiveParseGeneration &&
		k.ID != "" && r.KnowledgeID == k.ID && c.KnowledgeID == k.ID &&
		k.KnowledgeBaseID != "" && c.KnowledgeBaseID == k.KnowledgeBaseID &&
		(r.KnowledgeBaseID == "" || r.KnowledgeBaseID == k.KnowledgeBaseID) &&
		r.ID != "" && c.ID == r.ID && !c.DeletedAt.Valid && c.IsEnabled &&
		(c.IndexStatus == "" || c.IndexStatus == "ready") &&
		c.Content != "" &&
		len(r.SubChunkID) == 0 && len(r.MatchedImages) == 0 && len(r.EvidenceHandles) == 0
}
