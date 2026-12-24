package types

import (
	"crypto/sha256"
	"encoding/hex"
	"regexp"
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

var wikiInlineChunkCitationRegex = regexp.MustCompile(`[ \t]*\[c\d{3,}(?:\s*[,;]\s*c\d{3,})*\]`)

// StripWikiInlineChunkCitations removes internal ingest citation handles that
// are never part of the reader-visible Wiki Markdown.
func StripWikiInlineChunkCitations(content string) string {
	return wikiInlineChunkCitationRegex.ReplaceAllString(content, "")
}

// WikiContentDigest binds a Wiki evidence citation to the reader-visible page
// body. Normalizing the same internal handles makes a stored DB row and a
// tool-returned page comparable without weakening the digest.
func WikiContentDigest(content string) string {
	sum := sha256.Sum256([]byte(StripWikiInlineChunkCitations(content)))
	return hex.EncodeToString(sum[:])
}
