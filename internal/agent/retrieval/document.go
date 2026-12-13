package retrieval

import "strings"

// HasDocumentEvidence checks the body returned by a successful tool call.
// Keep the original name here: retired tools used different payloads. A
// completed search with zero hits supplies no evidence for an answer.
func HasDocumentEvidence(toolName, output string, data map[string]any) bool {
	if strings.TrimSpace(output) == "" || data == nil {
		return false
	}
	switch toolName {
	case ToolSearchKnowledge, LegacyToolKnowledgeSearch:
		// Upstream 0.8.3 merged the former knowledge_search and grep_chunks
		// tools, so a snippet match is evidence here as well.
		return positiveEvidenceCount(data["count"]) &&
			(strings.Contains(output, "<content>") ||
				strings.Contains(output, "<answer>") ||
				strings.Contains(output, "<match_snippet>"))
	case LegacyToolGrepChunks:
		return positiveEvidenceCount(data["result_count"]) && strings.Contains(output, "<match_snippet>")
	case ToolReadDocument, LegacyToolListKnowledgeChunks:
		// A title alone is navigation. A fetched chunk is a body, and FAQ
		// entries are emitted as <faq> instead of <chunk>.
		return positiveEvidenceCount(data["fetched_chunks"]) &&
			(strings.Contains(output, "<chunk ") ||
				strings.Contains(output, "<faq ") ||
				strings.Contains(output, "<content>"))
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
		found, ok := data["found_kbs"].(map[string][]string)
		return ok && len(found) > 0 && strings.Contains(output, "<wiki_page>")
	case LegacyToolWikiReadSourceDoc:
		return positiveEvidenceCount(data["fetched_chunks"])
	case ToolWebFetch:
		return positiveEvidenceCount(data["successful_count"]) &&
			strings.Contains(output, "Content (untrusted evidence):")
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
