package types

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"regexp"
	"slices"
	"strings"
	"sync"

	"gorm.io/gorm"
)

// WikiReadEvidence records the exact published page version and content
// digest observed by a current Wiki read tool. It is server-produced metadata
// and is rechecked before a delivered team reply may be reused as context.
type WikiReadEvidence struct {
	SourceDocs      string `json:"source_docs,omitempty"`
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

// WikiSourceDocsNone explicitly records that a Wiki page was observed at read
// time with zero backing source documents. It is distinct from "", which marks
// legacy evidence that predates source-document tracking and must stay exact.
const WikiSourceDocsNone = "[]"

// CanonicalWikiSourceDocs captures only the document IDs from bare or
// ID|title references. The stable string keeps evidence comparable.
func CanonicalWikiSourceDocs(refs []string) string {
	ids := make([]string, 0, len(refs))
	for _, ref := range refs {
		if id := WikiSourceKnowledgeID(ref); id != "" {
			ids = append(ids, id)
		}
	}
	if len(ids) == 0 {
		return ""
	}
	slices.Sort(ids)
	raw, err := json.Marshal(slices.Compact(ids))
	if err != nil {
		return ""
	}
	return string(raw)
}

// ParseWikiSourceDocs accepts only a bounded canonical list of IDs.
// Empty string (legacy) and WikiSourceDocsNone ("[]") are handled separately.
func ParseWikiSourceDocs(raw string) ([]string, bool) {
	var ids []string
	if raw == "" || json.Unmarshal([]byte(raw), &ids) != nil || len(ids) == 0 || len(ids) > 4096 ||
		CanonicalWikiSourceDocs(ids) != raw {
		return nil, false
	}
	for _, id := range ids {
		if strings.IndexByte(id, 0) >= 0 {
			return nil, false
		}
	}
	return ids, true
}

// WikiEvidenceCurrent checks both the page's current sources and the original
// contributors, which may have disappeared from the page during a rebuild.
// Callers authorize the tenant and KB and load the page by its scoped slug.
func WikiEvidenceCurrent(ctx context.Context, db *gorm.DB, tenant uint64, page *WikiPage, sourceDocs string, version int, digest string) bool {
	if page == nil || page.DeletedAt.Valid || page.Status != WikiPageStatusPublished ||
		!WikiSourceDocsCurrent(ctx, db, tenant, page) {
		return false
	}
	if sourceDocs == "" {
		// Legacy evidence without source tracking stays exact even if the live
		// page later drops its source_refs or is recreated as an unbacked page.
		return page.Version == version && WikiContentDigest(page.Content) == digest
	}
	if sourceDocs == WikiSourceDocsNone {
		return true
	}
	ids, ok := ParseWikiSourceDocs(sourceDocs)
	if !ok {
		return false
	}
	for batch := range slices.Chunk(ids, 128) {
		var docs []Knowledge
		if err := db.WithContext(ctx).Where("tenant_id = ? AND knowledge_base_id = ? AND id IN ?", tenant, page.KnowledgeBaseID, batch).Find(&docs).Error; err != nil || len(docs) != len(batch) {
			return false
		}
		for i := range docs {
			if !IsCurrentReferenceDocument(&docs[i]) {
				return false
			}
		}
	}
	return true
}

// WikiReadSources joins legacy tool and team fingerprints to the document
// IDs observed on the same turn. This carries identity only, never permission.
type WikiReadSources struct {
	mu     sync.Mutex
	byRead map[WikiReadEvidence]string
}

type wikiReadSourcesKey struct{}

// WithWikiReadSources binds a fresh index to the retrieval trace.
func WithWikiReadSources(ctx context.Context, index *WikiReadSources) context.Context {
	return context.WithValue(ctx, wikiReadSourcesKey{}, index)
}

// ObserveWikiRead keeps all contributors if two reads have the same
// fingerprint but different source lists. An empty SourceDocs records
// WikiSourceDocsNone because callers only observe live loaded Wiki pages.
func ObserveWikiRead(ctx context.Context, ev WikiReadEvidence) {
	index, _ := ctx.Value(wikiReadSourcesKey{}).(*WikiReadSources)
	if index == nil {
		return
	}
	docs := ev.SourceDocs
	if docs == "" {
		docs = WikiSourceDocsNone
	}
	ev.SourceDocs = ""
	index.mu.Lock()
	defer index.mu.Unlock()
	if index.byRead == nil {
		index.byRead = make(map[WikiReadEvidence]string)
	}
	if old := index.byRead[ev]; old != "" && old != docs {
		switch {
		case old == WikiSourceDocsNone:
			// Keep the richer document list.
		case docs == WikiSourceDocsNone:
			docs = old
		default:
			previous, ok := ParseWikiSourceDocs(old)
			additional, valid := ParseWikiSourceDocs(docs)
			if !ok {
				return
			}
			if valid {
				docs = CanonicalWikiSourceDocs(append(previous, additional...))
			}
		}
	}
	index.byRead[ev] = docs
}

// Lookup requires an exact KB, slug, version and digest match.
func (index *WikiReadSources) Lookup(ev WikiReadEvidence) string {
	if index == nil {
		return ""
	}
	index.mu.Lock()
	defer index.mu.Unlock()
	return index.byRead[ev]
}

// ObservedWikiSourceDocs recovers only exact observations in this turn.
func ObservedWikiSourceDocs(ctx context.Context, ev WikiReadEvidence) string {
	index, _ := ctx.Value(wikiReadSourcesKey{}).(*WikiReadSources)
	return index.Lookup(ev)
}
