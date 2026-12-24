package types

import (
	"sort"
	"strconv"
	"strings"
)

const (
	maxDocumentEvidencePages = 1024
	maxDocumentEvidencePage  = 100000
)

// DocumentReadEvidence records the exact document version, approved original
// digest and physical pages observed by a server-side PDF read.
type DocumentReadEvidence struct {
	KnowledgeBaseID string `json:"knowledge_base_id"`
	KnowledgeID     string `json:"knowledge_id"`
	Version         string `json:"version"`
	Digest          string `json:"digest"`
	Pages           string `json:"pages"`
}

func parseDocumentPages(proof string) ([]int, bool) {
	if proof == "" {
		return nil, false
	}
	parts := strings.Split(proof, ",")
	if len(parts) == 0 || len(parts) > maxDocumentEvidencePages {
		return nil, false
	}
	pages := make([]int, 0, len(parts))
	previous := 0
	for _, part := range parts {
		if part == "" || (len(part) > 1 && part[0] == '0') {
			return nil, false
		}
		page, err := strconv.Atoi(part)
		if err != nil || page <= previous || page > maxDocumentEvidencePage {
			return nil, false
		}
		pages = append(pages, page)
		previous = page
	}
	return pages, true
}

// CanonicalDocumentPages validates strictly increasing positive page numbers
// and returns their stable persisted proof.
func CanonicalDocumentPages(pages []int) (string, bool) {
	if len(pages) == 0 || len(pages) > maxDocumentEvidencePages {
		return "", false
	}
	var b strings.Builder
	for i, page := range pages {
		if page <= 0 || page > maxDocumentEvidencePage || (i > 0 && page <= pages[i-1]) {
			return "", false
		}
		if i > 0 {
			b.WriteByte(',')
		}
		b.WriteString(strconv.Itoa(page))
	}
	return b.String(), true
}

// ValidateDocumentPages checks a canonical persisted page proof.
func ValidateDocumentPages(proof string) bool {
	_, ok := parseDocumentPages(proof)
	return ok
}

// MergeDocumentPages unions previously proven page reads without losing any
// page that was actually returned to the model.
func MergeDocumentPages(proofs ...string) (string, bool) {
	seen := make(map[int]bool)
	for _, proof := range proofs {
		pages, ok := parseDocumentPages(proof)
		if !ok {
			return "", false
		}
		for _, page := range pages {
			seen[page] = true
		}
	}
	if len(seen) == 0 || len(seen) > maxDocumentEvidencePages {
		return "", false
	}
	pages := make([]int, 0, len(seen))
	for page := range seen {
		pages = append(pages, page)
	}
	sort.Ints(pages)
	return CanonicalDocumentPages(pages)
}
