package types

import (
	"crypto/sha256"
	"encoding/hex"
)

// WikiReadEvidence records the exact published page version and content
// digest observed by a current Wiki read tool. It is server-produced metadata
// and is rechecked before a delivered team reply may be reused as context.
type WikiReadEvidence struct {
	KnowledgeBaseID string `json:"knowledge_base_id"`
	Slug            string `json:"slug"`
	Version         int    `json:"version"`
	ContentDigest   string `json:"content_digest"`
}

// WikiContentDigest binds a Wiki evidence citation to the exact page body.
func WikiContentDigest(content string) string {
	sum := sha256.Sum256([]byte(content))
	return hex.EncodeToString(sum[:])
}
