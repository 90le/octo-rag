// Package retrieval shares the tool vocabulary and evidence rules between
// agent registration, answer checks and turn-local retrieval tracking.
package retrieval

// Current tool names and retired names found in saved configurations and traces.
const (
	ToolSearchKnowledge           = "search_knowledge"
	ToolReadDocument              = "read_document"
	ToolListDocuments             = "list_documents"
	ToolSourceBrowse              = "source_browse"
	ToolGitHubReleaseLookup       = "github_release_lookup"
	ToolWikiSearch                = "wiki_search"
	ToolWikiReadPage              = "wiki_read_page"
	ToolWebFetch                  = "web_fetch"
	LegacyToolKnowledgeSearch     = "knowledge_search"
	LegacyToolGrepChunks          = "grep_chunks"
	LegacyToolListKnowledgeChunks = "list_knowledge_chunks"
	LegacyToolGetDocumentInfo     = "get_document_info"
	LegacyToolWikiReadSourceDoc   = "wiki_read_source_doc"
)

// SuccessorToolName returns the current tool that replaces a retired
// allowlist entry, or name itself when it is not retired.
func SuccessorToolName(name string) string {
	switch name {
	case LegacyToolKnowledgeSearch, LegacyToolGrepChunks:
		return ToolSearchKnowledge
	case LegacyToolListKnowledgeChunks, LegacyToolGetDocumentInfo, LegacyToolWikiReadSourceDoc:
		return ToolReadDocument
	default:
		return name
	}
}
