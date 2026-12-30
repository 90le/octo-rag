package retrieval

import (
	"strings"

	"github.com/Tencent/WeKnora/internal/types"
)

// HasDocumentEvidenceResult trusts the tool's explicit decision, including
// false. Only results predating ToolOutcome need payload inspection.
func HasDocumentEvidenceResult(toolName string, result *types.ToolResult) bool {
	if result == nil || !result.Success || toolName == ToolListDocuments {
		return false
	}
	if result.Outcome != nil {
		return result.Outcome.HasDocumentEvidence
	}
	return HasDocumentEvidence(toolName, result.Output, result.Data)
}

// HasReadableBody checks both live rows and rows decoded from persisted JSON.
func HasReadableBody(row map[string]any) bool {
	if hasText(row["content"]) || hasText(row["match_snippet"]) {
		return true
	}
	switch answers := row["faq_answers"].(type) {
	case []string:
		for _, a := range answers {
			if hasText(a) {
				return true
			}
		}
	case []any:
		for _, a := range answers {
			if hasText(a) {
				return true
			}
		}
	}
	return false
}

func hasText(v any) bool {
	s, _ := v.(string)
	return strings.TrimSpace(s) != ""
}

func anyRow(rows any, matches func(map[string]any) bool) bool {
	switch values := rows.(type) {
	case []map[string]any:
		for _, row := range values {
			if matches(row) {
				return true
			}
		}
	case []any:
		for _, value := range values {
			if row, ok := value.(map[string]any); ok && matches(row) {
				return true
			}
		}
	}
	return false
}

func hasRenderedPDFPages(pages any) bool {
	if typed, ok := pages.([]types.PDFPage); ok {
		for _, p := range typed {
			if p.Method == "render" && strings.TrimSpace(p.Text) != "" && p.Problem == "" {
				return true
			}
		}
		return false
	}
	return anyRow(pages, func(row map[string]any) bool {
		return row["method"] == "render" && hasText(row["text"]) && !hasText(row["problem"])
	})
}

func hasWikiReads(value any) bool {
	switch v := value.(type) {
	case []types.WikiReadEvidence:
		return len(v) > 0
	case []any:
		return len(v) > 0
	case map[string][]string:
		return len(v) > 0
	case map[string]any:
		return len(v) > 0
	}
	return false
}

// HasDocumentEvidence checks the body returned by a successful tool call.
// Keep the original name here: retired tools used different payloads. A
// completed search with zero hits supplies no evidence for an answer.
func HasDocumentEvidence(toolName, output string, data map[string]any) bool {
	if data == nil {
		return false
	}
	switch toolName {
	case ToolSearchKnowledge, LegacyToolKnowledgeSearch:
		// Upstream 0.8.3 merged the former knowledge_search and grep_chunks
		// tools, so a snippet match is evidence here as well.
		if !positiveEvidenceCount(data["count"]) {
			return false
		}
		if rows, present := data["results"]; present {
			return anyRow(rows, HasReadableBody)
		}
		return strings.Contains(output, "<content>") ||
			strings.Contains(output, "<answer>") ||
			strings.Contains(output, "<match_snippet>")
	case LegacyToolGrepChunks:
		return positiveEvidenceCount(data["result_count"]) && strings.Contains(output, "<match_snippet>")
	case ToolReadDocument, LegacyToolListKnowledgeChunks:
		if pages, present := data["pdf_pages"]; present {
			return hasRenderedPDFPages(pages)
		}
		// A title alone is navigation. A fetched chunk is a body, and FAQ
		// entries are emitted as <faq> instead of <chunk>.
		if !positiveEvidenceCount(data["fetched_chunks"]) {
			return false
		}
		if rows, present := data["chunks"]; present {
			return anyRow(rows, HasReadableBody)
		}
		return strings.Contains(output, "<chunk ") ||
			strings.Contains(output, "<faq ") ||
			strings.Contains(output, "<content>")
	case LegacyToolGetDocumentInfo:
		// A document title is only navigation. An FAQ answer is a body, and
		// its typed data cannot be forged by an unrelated document's text.
		if !strings.Contains(output, "Answers:") {
			return false
		}
		if docs, ok := data["documents"].([]map[string]any); ok {
			for _, doc := range docs {
				if answers, ok := doc["faq_answers"].([]string); ok && len(answers) > 0 {
					return true
				}
			}
		}
		return false
	case ToolListDocuments:
		// Listing document titles never answers a question.
		return false
	case ToolWikiReadPage:
		reads, hasReads := data["read_evidence"]
		kbs, hasKBs := data["read_kbs"]
		if hasReads || hasKBs {
			return hasWikiReads(reads) || hasWikiReads(kbs)
		}
		return hasWikiReads(data["found_kbs"]) && strings.Contains(output, "<wiki_page>")
	case LegacyToolWikiReadSourceDoc:
		return strings.TrimSpace(output) != "" && positiveEvidenceCount(data["fetched_chunks"])
	case ToolWebFetch:
		if !positiveEvidenceCount(data["successful_count"]) {
			return false
		}
		if rows, present := data["results"]; present {
			return anyRow(rows, func(row map[string]any) bool {
				return row["status"] == "success" && (hasText(row["raw_content"]) || positiveEvidenceCount(row["returned_chars"]))
			})
		}
		return strings.Contains(output, "Content (untrusted evidence):")
	default:
		return false
	}
}

func positiveEvidenceCount(value any) bool {
	switch count := value.(type) {
	case int:
		return count > 0
	case int64:
		return count > 0
	case float64:
		return count > 0
	default:
		return false
	}
}
