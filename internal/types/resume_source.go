package types

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
)

// ResumeResourceDigest binds the exact authorized resource bytes together
// with the annotation text that was returned to the model.
func ResumeResourceDigest(sourceSHA256, caption, ocrText string) string {
	raw, _ := json.Marshal([]string{sourceSHA256, caption, ocrText})
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

// ResumeResourceMetadataDigest binds a too-large resource's metadata without
// reading its bytes. The model only received this metadata, so replay remains
// safe while it still describes the same active resource.
func ResumeResourceMetadataDigest(
	kbID, knowledgeID, resourceID, resourceRef, kind, relation, mimeType, originalName, title string,
	size int64,
) string {
	raw, _ := json.Marshal([]any{
		kbID, knowledgeID, resourceID, resourceRef, kind, relation, mimeType, originalName, title, size,
	})
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

// ResumeDocumentDigest binds a document view exactly as returned to the
// model. Validation rebuilds the same view under current authorization.
func ResumeDocumentDigest(view any) (string, error) {
	raw, err := json.Marshal(view)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:]), nil
}
