package types

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"time"
)

// KnowledgeLifecycle records the review of one source version. The server
// supplies revision, fingerprint, author and reviewer, never the document body.
type KnowledgeLifecycle struct {
	Revision    int64     `json:"revision"`
	State       string    `json:"state"`
	Product     string    `json:"product"`
	Owner       string    `json:"owner"`
	SourceRef   string    `json:"source_ref"`
	Version     string    `json:"version"`
	Fingerprint string    `json:"fingerprint"`
	SubmittedBy string    `json:"submitted_by"`
	ReviewedBy  string    `json:"reviewed_by,omitempty"`
	ReviewedAt  time.Time `json:"reviewed_at"`
	ValidFrom   time.Time `json:"valid_from"`
	ValidUntil  time.Time `json:"valid_until"`
	RelatedID   string    `json:"related_id,omitempty"`
}

// KnowledgeFingerprint binds a decision to the document and its content fence.
// An index refresh cannot restore a review from an earlier revision.
func KnowledgeFingerprint(k *Knowledge) string {
	raw, _ := json.Marshal([]any{k.TenantID, k.KnowledgeBaseID, k.ID, k.FileHash, k.OctoContentRevision, k.UpdatedAt.UTC().UnixMicro()})
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

// KnowledgeLifecycleAllows supplements authorization and publication checks.
// Only SQL NULL denotes a legacy document. Damaged managed records fail closed.
func KnowledgeLifecycleAllows(k *Knowledge, now time.Time) bool {
	if k == nil {
		return false
	}
	if k.OctoLifecycle == nil {
		return true
	}
	var v KnowledgeLifecycle
	if json.Unmarshal([]byte(*k.OctoLifecycle), &v) != nil {
		return false
	}
	return v.Revision > 0 && v.State == "approved" && v.Owner != "" && v.Product != "" && v.Version != "" && v.SourceRef != "" &&
		v.SubmittedBy != "" && v.ReviewedBy != "" && v.ReviewedBy != v.SubmittedBy && !v.ReviewedAt.IsZero() && !now.Before(v.ReviewedAt) &&
		!v.ValidFrom.IsZero() && !now.Before(v.ValidFrom) && now.Before(v.ValidUntil) && v.RelatedID == "" &&
		v.Fingerprint == KnowledgeFingerprint(k)
}
