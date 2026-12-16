package tools

import "github.com/Tencent/WeKnora/internal/types"

// RelayDocumentStatus reuses the search evidence rules on the current stored
// document. Do not trust model text, a cached search row, user-entered custom
// notes or the ingestion timestamp as evidence that a document has expired.
func RelayDocumentStatus(doc *types.Knowledge) string {
	if doc == nil {
		return "unknown"
	}
	return documentVersion(&types.SearchResult{Metadata: doc.GetMetadata()}).status
}
