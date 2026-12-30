package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
	"unicode/utf8"

	"github.com/Tencent/WeKnora/internal/agent/retrieval"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
)

const (
	readDocumentDefaultLimit = 20
	readDocumentMaxLimit     = 100
	readDocumentMaxContext   = 5
	readDocumentMaxMatches   = 20
	readDocumentScanPageSize = 100
	// readDocumentChunkOverhead approximates the per-chunk tags and handles
	// the model rendering adds around each chunk's content.
	readDocumentChunkOverhead = 120
)

var readDocumentTool = BaseTool{
	name: ToolReadDocument,
	description: "Read a document from the knowledge bases in scope: its metadata plus chunks in document order.\n" +
		"id is a doc://N document handle (reads a page of chunks starting at offset) or a chunk://N chunk handle " +
		"(reads that chunk; set context to include neighbouring chunks on each side).\n" +
		"query finds passages inside the document: matching chunks come back with up to one chunk of context on each " +
		"side when it fits the output budget. By default query is case-insensitive and split on whitespace: " +
		"a chunk matches when it contains every word, in any order. Set regex=true to match query as one " +
		"POSIX regular expression instead. " +
		"When a query result is truncated, repeat it with offset=next_offset to get the following matches.\n" +
		"Page through long documents with offset and limit: offset counts chunks in reading order from 0 and is " +
		"not a chunk index, so continue with the returned next_offset, and use id=chunk://N with context " +
		"to read around a specific chunk. A page holds fewer than limit chunks when they would exceed " +
		"the output size budget; " +
		"next_offset always points at the first chunk not yet returned. Reading a long document end to end " +
		"costs many calls, so prefer query or search_knowledge to locate the relevant part first.",
	schema: json.RawMessage(`{
  "type": "object",
  "properties": {
    "id": {
      "type": "string",
      "description": "doc://N document handle or chunk://N chunk handle from retrieval results or the runtime context",
      "minLength": 1
    },
    "offset": {
      "type": "integer",
      "description": "Position in reading order to start from (default 0); continue with next_offset",
      "minimum": 0
    },
    "limit": {
      "type": "integer",
      "description": "Chunks per page (default 20, max 100)",
      "minimum": 1,
      "maximum": 100
    },
    "query": {
      "type": "string",
      "description": "Words a chunk must all contain; returns matching chunks with context instead of a page"
    },
    "regex": {
      "type": "boolean",
      "description": "Match query as one POSIX regular expression (default false: each word matched literally)"
    },
    "context": {
      "type": "integer",
      "description": "Neighbouring chunks to include on each side of a chunk://N chunk (default 0, max 5)",
      "minimum": 0,
      "maximum": 5
    }
  },
  "required": ["id"]
}`),
}

// ReadDocumentInput defines the input parameters for read_document.
type ReadDocumentInput struct {
	PDFPages []int  `json:"pdf_pages,omitempty"`
	ID       string `json:"id"`
	Offset   int    `json:"offset,omitempty"`
	Limit    int    `json:"limit,omitempty"`
	Query    string `json:"query,omitempty"`
	Regex    bool   `json:"regex,omitempty"`
	Context  int    `json:"context,omitempty"`
}

// ReadDocumentTool reads document metadata and chunks by page, by chunk
// handle, or by an in-document text search.
type ReadDocumentTool struct {
	BaseTool
	knowledgeService interfaces.KnowledgeService
	chunkService     interfaces.ChunkService
	searchTargets    types.SearchTargets
	rememberEvidence func(context.Context, *types.Knowledge, types.References) error
	rememberDocument func(context.Context, *types.Knowledge, string, string, string) error
}

// WithEvidenceRecorder binds a server-only callback for all returned rows,
// including short pages, matches and surrounding context.
func (t *ReadDocumentTool) WithEvidenceRecorder(record func(context.Context, *types.Knowledge, types.References) error) *ReadDocumentTool {
	t.rememberEvidence = record
	return t
}

// WithDocumentEvidenceRecorder binds a server-only callback for physical
// document reads whose provenance is the authorized document version, not an
// indexed chunk row. The callback receives the exact version fingerprint and
// approved original digest that were revalidated before rendering.
func (t *ReadDocumentTool) WithDocumentEvidenceRecorder(
	record func(context.Context, *types.Knowledge, string, string, string) error,
) *ReadDocumentTool {
	t.rememberDocument = record
	return t
}

// NewReadDocumentTool creates a new read_document tool.
func NewReadDocumentTool(
	knowledgeService interfaces.KnowledgeService,
	chunkService interfaces.ChunkService,
	searchTargets types.SearchTargets,
) *ReadDocumentTool {
	return &ReadDocumentTool{
		BaseTool:         readDocumentTool,
		knowledgeService: knowledgeService,
		chunkService:     chunkService,
		searchTargets:    searchTargets,
	}
}

// readChunkRow is one chunk in the rendered result together with its role
// (page entry, search match, or context around a match).
type readChunkRow struct {
	chunk   *types.Chunk
	role    string // "", "match", "context_before", "context_after", "focus"
	snippet string
}

// Execute resolves the id, then dispatches to page, chunk or query reading.
func (t *ReadDocumentTool) Execute(ctx context.Context, args json.RawMessage) (*types.ToolResult, error) {
	var input ReadDocumentInput
	if err := json.Unmarshal(args, &input); err != nil {
		return retrievalFailure(fmt.Sprintf("Failed to parse args: %v", err), false), err
	}
	id := strings.TrimSpace(input.ID)
	if id == "" {
		return retrievalFailure("id is required (a doc://N document handle or a chunk://N chunk handle)", false),
			fmt.Errorf("missing id")
	}
	if t.knowledgeService == nil || (t.chunkService == nil && input.PDFPages == nil) {
		return retrievalFailure("document services are unavailable", false),
			fmt.Errorf("services unavailable")
	}

	limit := input.Limit
	if limit <= 0 {
		limit = readDocumentDefaultLimit
	}
	if limit > readDocumentMaxLimit {
		limit = readDocumentMaxLimit
	}
	offset := input.Offset
	if offset < 0 {
		offset = 0
	}
	contextChunks := input.Context
	if contextChunks < 0 {
		contextChunks = 0
	}
	if contextChunks > readDocumentMaxContext {
		contextChunks = readDocumentMaxContext
	}
	query := strings.TrimSpace(input.Query)

	if input.PDFPages != nil {
		if input.Offset != 0 || input.Context != 0 || input.Limit != 0 || query != "" || input.Regex {
			return pdfReadFailure("invalid_page_request")
		}
		if types.OriginalCatalog(ctx) == nil {
			return pdfReadFailure("document_unavailable")
		}
		knowledge, err := t.knowledgeService.GetKnowledgeByIDOnly(ctx, id)
		if err != nil || knowledge == nil || knowledge.ID != id {
			return pdfReadFailure("document_unavailable")
		}
		if _, err := authorizeLoadedKnowledge(ctx, t.searchTargets, knowledge, t.knowledgeService); err != nil {
			return pdfReadFailure("document_unavailable")
		}
		return t.readPDFPages(ctx, knowledge, input.PDFPages)
	}
	knowledge, chunk, err := t.resolveTarget(ctx, id)
	if err != nil {
		return retrievalFailure(err.Error(), false), err
	}
	evidenceDocument := knowledge
	if revision, scoped := types.IMOriginalsFromContext(ctx); scoped {
		if !currentIMDocument(ctx, knowledge) {
			return retrievalFailure("document unavailable", false), nil
		}
		if chunk != nil {
			chunk = imTextChunk(knowledge, chunk)
			if chunk == nil {
				return retrievalFailure("chunk unavailable", false), nil
			}
		}
		knowledge = imTextDocument(ctx, knowledge, revision)
	}

	var matchers []*regexp.Regexp
	switch {
	case query == "":
	case input.Regex:
		compiled, cerr := regexp.Compile("(?i)" + query)
		if cerr != nil {
			return retrievalFailure(fmt.Sprintf("invalid regex query %q: %v", query, cerr), false), cerr
		}
		matchers = []*regexp.Regexp{compiled}
	default:
		// Models write keyword queries ("sunflower f(n,k)"), not exact
		// phrases, so each word is matched on its own and all must appear.
		for _, term := range strings.Fields(query) {
			matchers = append(matchers, regexp.MustCompile("(?i)"+regexp.QuoteMeta(term)))
		}
	}

	// A query always searches the owning document, even when id named a
	// chunk: silently returning the single chunk would read as "no match".
	var result *types.ToolResult
	switch {
	case len(matchers) > 0:
		result, err = t.readByQuery(ctx, knowledge, query, matchers, offset)
	case chunk != nil:
		result, err = t.readAroundChunk(ctx, knowledge, chunk, contextChunks)
	default:
		result, err = t.readPage(ctx, knowledge, offset, limit)
	}
	if err == nil && result != nil && result.Success && len(result.ResultSources) > 0 && t.rememberEvidence != nil {
		if checkErr := t.rememberEvidence(ctx, evidenceDocument, result.ResultSources); checkErr != nil {
			return retrievalFailure("document evidence unavailable", false), checkErr
		}
	}
	return result, err
}

// resolveTarget accepts either a document id or a chunk id. Documents are
// tried first because they are the common case; a chunk id falls through to
// the chunk lookup. Scope violations are reported as such rather than being
// masked as "not found".
func (t *ReadDocumentTool) resolveTarget(ctx context.Context, id string) (*types.Knowledge, *types.Chunk, error) {
	if knowledge, err := t.knowledgeService.GetKnowledgeByIDOnly(ctx, id); err == nil && knowledge != nil {
		authorized, authErr := authorizeLoadedKnowledge(ctx, t.searchTargets, knowledge, t.knowledgeService)
		if authErr != nil {
			return nil, nil, fmt.Errorf("document is not accessible: %w", authErr)
		}
		return authorized, nil, nil
	}
	knowledge, authorizedChunk, authErr := authorizeChunkInSearchTargets(
		ctx, t.searchTargets, id, t.chunkService, t.knowledgeService,
	)
	if authErr != nil {
		return nil, nil, fmt.Errorf("chunk is not accessible: %w", authErr)
	}
	return knowledge, authorizedChunk, nil
}

func (t *ReadDocumentTool) tenantFor(knowledge *types.Knowledge) uint64 {
	if knowledge.TenantID != 0 {
		return knowledge.TenantID
	}
	return t.searchTargets.GetTenantIDForKB(knowledge.KnowledgeBaseID)
}

// listChunks fetches one page of text/FAQ chunks in document order.
func (t *ReadDocumentTool) listChunks(
	ctx context.Context, knowledge *types.Knowledge, page, pageSize int,
) ([]*types.Chunk, int64, error) {
	enabled := true
	chunks, total, err := t.chunkService.GetRepository().ListPagedChunksByKnowledgeID(
		ctx, t.tenantFor(knowledge), knowledge.ID,
		&types.Pagination{Page: page, PageSize: pageSize},
		[]types.ChunkType{types.ChunkTypeText, types.ChunkTypeFAQ},
		nil, "", "", "", "", &enabled,
	)
	if err != nil {
		return nil, 0, fmt.Errorf("failed to list chunks: %w", err)
	}
	if _, scoped := types.IMOriginalsFromContext(ctx); scoped {
		chunks = imTextPage(knowledge, chunks)
	}
	return chunks, total, nil
}

// countChunks returns the number of readable chunks without loading them.
func (t *ReadDocumentTool) countChunks(ctx context.Context, knowledge *types.Knowledge) int64 {
	_, total, err := t.listChunks(ctx, knowledge, 1, 1)
	if err != nil {
		return 0
	}
	return total
}

// fetchWindow returns chunks [offset, offset+limit) in document order. The
// repository pages by page number, so a window that does not start on a page
// boundary is assembled from the two pages that cover it.
func (t *ReadDocumentTool) fetchWindow(
	ctx context.Context, knowledge *types.Knowledge, offset, limit int,
) ([]*types.Chunk, int64, error) {
	if limit <= 0 {
		return nil, 0, nil
	}
	firstPage := offset/limit + 1
	skip := offset % limit
	chunks, total, err := t.listChunks(ctx, knowledge, firstPage, limit)
	if err != nil {
		return nil, 0, err
	}
	if skip > 0 {
		if skip < len(chunks) {
			chunks = chunks[skip:]
		} else {
			chunks = nil
		}
		// The next page exists whenever the first page did not already reach
		// the end of the document, regardless of how far the window extends.
		if int64(firstPage*limit) < total {
			next, _, err := t.listChunks(ctx, knowledge, firstPage+1, limit)
			if err != nil {
				return nil, 0, err
			}
			chunks = append(chunks, next...)
		}
	}
	if len(chunks) > limit {
		chunks = chunks[:limit]
	}
	return chunks, total, nil
}

func documentOutcome(data map[string]any) *types.ToolOutcome {
	outcome := &types.ToolOutcome{}
	rows, _ := data["chunks"].([]map[string]any)
	for _, row := range rows {
		chunkID := row["chunk_id"]
		if chunkID == nil {
			chunkID = row["faq_id"]
		}
		id := fmt.Sprintf("chunk:%s:%s:%s:%d", data["knowledge_base_id"], data["knowledge_id"], chunkID, row["content_revision"])
		outcome.NewEvidenceIDs = append(outcome.NewEvidenceIDs, id)
		outcome.HasDocumentEvidence = outcome.HasDocumentEvidence || retrieval.HasReadableBody(row)
	}
	return outcome
}

// readPage renders metadata plus chunks [offset, offset+limit).
func (t *ReadDocumentTool) readPage(
	ctx context.Context, knowledge *types.Knowledge, offset, limit int,
) (*types.ToolResult, error) {
	chunks, total, err := t.fetchWindow(ctx, knowledge, offset, limit)
	if err != nil {
		return retrievalFailure(err.Error(), true), err
	}
	if len(chunks) == 0 && total > 0 && int64(offset) >= total {
		suggested := int(total) - limit
		if suggested < 0 {
			suggested = 0
		}
		return &types.ToolResult{
			Outcome: &types.ToolOutcome{Exhausted: true, Retryable: true},
			Error: fmt.Sprintf(
				"offset %d is out of range: document has %d chunks (valid offsets 0..%d). Retry with offset=%d.",
				offset, total, total-1, suggested),
			Data: map[string]interface{}{
				"knowledge_id":     knowledge.ID,
				"total_chunks":     total,
				"requested_offset": offset,
				"requested_limit":  limit,
				"suggested_offset": suggested,
			},
		}, nil
	}
	enrichChunkImageInfo(ctx, t.chunkService.GetRepository(), t.tenantFor(knowledge), chunks)
	chunks = fitChunksToBudget(chunks, OutputBudget(ctx)*4/5)

	rows := make([]readChunkRow, 0, len(chunks))
	for _, c := range chunks {
		rows = append(rows, readChunkRow{chunk: c})
	}
	data := t.buildData(knowledge, total, rows)
	data["offset"] = offset
	data["page_size"] = limit
	data["page"] = offset/limit + 1
	if next := offset + len(chunks); int64(next) < total && len(chunks) > 0 {
		data["next_offset"] = next
	}
	outcome := documentOutcome(data)
	more := int64(offset+len(rows)) < total
	outcome.CursorAdvanced = len(rows) > 0 && (offset > 0 || more)
	outcome.Exhausted = len(rows) == 0 || !more
	return &types.ToolResult{
		Success:       true,
		Outcome:       outcome,
		ResultSources: pageSources(knowledge, rows),
		Output:        t.buildOutput(knowledge, total, rows, ""),
		Data:          data,
	}, nil
}

// readAroundChunk renders a single chunk with optional neighbours.
func (t *ReadDocumentTool) readAroundChunk(
	ctx context.Context, knowledge *types.Knowledge, focus *types.Chunk, contextChunks int,
) (*types.ToolResult, error) {
	total := t.countChunks(ctx, knowledge)
	rows := []readChunkRow{{chunk: focus, role: "focus"}}
	if contextChunks > 0 && focus.ChunkType != types.ChunkTypeFAQ {
		// Neighbours are resolved by chunk_index, not by list position:
		// parent, summary and image chunks share the index sequence, so a
		// position computed from ChunkIndex would drift away from the focus.
		neighbours, err := t.chunkService.GetRepository().ListChunkNeighbors(
			ctx, t.tenantFor(knowledge), knowledge.ID, focus.ChunkIndex, contextChunks, contextChunks,
			[]types.ChunkType{types.ChunkTypeText, types.ChunkTypeFAQ},
		)
		if err != nil {
			return retrievalFailure(fmt.Sprintf("failed to list neighbouring chunks: %v", err), true), err
		}
		if _, scoped := types.IMOriginalsFromContext(ctx); scoped {
			neighbours = imTextPage(knowledge, neighbours)
		}
		rows = rows[:0]
		placed := false
		for _, c := range neighbours {
			if !placed && c.ChunkIndex > focus.ChunkIndex {
				rows = append(rows, readChunkRow{chunk: focus, role: "focus"})
				placed = true
			}
			role := "context_after"
			if c.ChunkIndex < focus.ChunkIndex {
				role = "context_before"
			}
			rows = append(rows, readChunkRow{chunk: c, role: role})
		}
		if !placed {
			rows = append(rows, readChunkRow{chunk: focus, role: "focus"})
		}
	}
	chunks := make([]*types.Chunk, 0, len(rows))
	for _, r := range rows {
		chunks = append(chunks, r.chunk)
	}
	enrichChunkImageInfo(ctx, t.chunkService.GetRepository(), t.tenantFor(knowledge), chunks)

	data := t.buildData(knowledge, total, rows)
	data["single_chunk"] = len(rows) == 1
	data["focus_chunk_id"] = focus.ID
	if q := faqStandardQuestion(focus); q != "" {
		data["faq_id"] = focus.ID
		data["faq_question"] = q
	}
	outcome := documentOutcome(data)
	outcome.Exhausted = true
	return &types.ToolResult{
		Success:       true,
		Outcome:       outcome,
		ResultSources: pageSources(knowledge, rows),
		Output:        t.buildOutput(knowledge, total, rows, ""),
		Data:          data,
	}, nil
}

// readByQuery scans the document in order from offset and returns chunks
// matched by every matcher, with one chunk of context on each side, capped at
// readDocumentMaxMatches and the output budget. A truncated result carries
// next_offset, the reading-order position of the first match it left out;
// without it matches past the cap could only be reached by paging the whole
// document.
func (t *ReadDocumentTool) readByQuery(
	ctx context.Context, knowledge *types.Knowledge, query string, matchers []*regexp.Regexp, offset int,
) (*types.ToolResult, error) {
	var rows []readChunkRow
	emitted := make(map[string]bool)
	matchCount := 0
	truncated := false
	var total int64
	var prev *types.Chunk
	forceNext := false
	// Start one chunk before offset so a match at offset still gets its
	// preceding context, also when offset is the first chunk of a page.
	page := max(offset-1, 0)/readDocumentScanPageSize + 1
	nextOffset := -1
	tenantID := t.tenantFor(knowledge)
	// Stop collecting before the registry's head/tail truncation would cut
	// rows in the middle; the header and tags take the remaining share.
	budget := OutputBudget(ctx) * 4 / 5
	used := 0
	emit := func(row readChunkRow, cost int) {
		rows = append(rows, row)
		emitted[row.chunk.ID] = true
		used += cost
	}

scan:
	for {
		chunks, pageTotal, err := t.listChunks(ctx, knowledge, page, readDocumentScanPageSize)
		if err != nil {
			return retrievalFailure(err.Error(), true), err
		}
		total = pageTotal
		if len(chunks) == 0 {
			break
		}
		enrichChunkImageInfo(ctx, t.chunkService.GetRepository(), tenantID, chunks)
		for i, c := range chunks {
			position := (page-1)*readDocumentScanPageSize + i
			if position < offset {
				// Before the requested start: only its text as context.
				prev = c
				continue
			}
			content := enrichChunkContent(c)
			haystack := content
			if q := faqStandardQuestion(c); q != "" {
				haystack += "\n" + q
			}
			if matchesAll(matchers, haystack) {
				snippet := extractChunkMatchSnippet(c, matchers)
				cost := readDocumentRowCost(c, content) + utf8.RuneCountInString(xmlEscape(snippet))
				// Keep the first match even if it is oversized so the cursor advances.
				if matchCount >= readDocumentMaxMatches || (matchCount > 0 && used+cost > budget) {
					truncated = true
					nextOffset = position
					break scan
				}
				matchCount++
				if prev != nil && !emitted[prev.ID] {
					prevCost := readDocumentRowCost(prev, enrichChunkContent(prev))
					if used+prevCost+cost <= budget {
						emit(readChunkRow{chunk: prev, role: "context_before"}, prevCost)
					}
				}
				if !emitted[c.ID] {
					emit(readChunkRow{chunk: c, role: "match", snippet: snippet}, cost)
				}
				forceNext = true
			} else if forceNext {
				if cost := readDocumentRowCost(c, content); !emitted[c.ID] && used+cost <= budget {
					emit(readChunkRow{chunk: c, role: "context_after"}, cost)
				}
				forceNext = false
			}
			prev = c
		}
		if int64(page*readDocumentScanPageSize) >= total {
			break
		}
		page++
	}

	data := t.buildData(knowledge, total, rows)
	data["query"] = query
	data["match_count"] = matchCount
	data["truncated"] = truncated
	if nextOffset >= 0 {
		data["next_offset"] = nextOffset
	}
	outcome := documentOutcome(data)
	outcome.CursorAdvanced = len(rows) > 0 && (offset > 0 || nextOffset >= 0)
	outcome.Exhausted = !truncated
	return &types.ToolResult{
		Success:       true,
		Outcome:       outcome,
		ResultSources: pageSources(knowledge, rows),
		Output:        t.buildOutput(knowledge, total, rows, query),
		Data:          data,
	}, nil
}

// readDocumentRowCost estimates the runes one rendered row contributes to the
// model's view: the escaped content plus its XML overhead, and for FAQ chunks
// the question/answers that render from metadata even when only the question
// is indexed. Rendered content is what the model sees, so budgeting on the raw
// c.Content under-counts images and markup and lets the payload overshoot.
func readDocumentRowCost(chunk *types.Chunk, content string) int {
	cost := utf8.RuneCountInString(xmlEscape(content)) + readDocumentChunkOverhead
	if chunk.ChunkType == types.ChunkTypeFAQ {
		if meta, err := chunk.FAQMetadata(); err == nil && meta != nil {
			cost += utf8.RuneCountInString(xmlEscape(meta.StandardQuestion)) + len("      <question></question>\n")
			for _, answer := range meta.Answers {
				cost += utf8.RuneCountInString(xmlEscape(answer)) + len("      <answer></answer>\n")
			}
		}
	}
	return cost
}

// fitChunksToBudget keeps the leading chunks whose rendered size fits in
// budget runes. The model sees the result rendered from Data, which the
// registry's Output truncation never reaches, so a page must be bounded here;
// the first chunk is always kept so paging makes progress.
func fitChunksToBudget(chunks []*types.Chunk, budget int) []*types.Chunk {
	used := 0
	for i, c := range chunks {
		used += readDocumentRowCost(c, enrichChunkContent(c))
		if used > budget && i > 0 {
			return chunks[:i]
		}
	}
	return chunks
}

func matchesAll(matchers []*regexp.Regexp, s string) bool {
	for _, m := range matchers {
		if !m.MatchString(s) {
			return false
		}
	}
	return true
}

// documentInfo is the metadata header shared by every read mode.
func documentInfo(knowledge *types.Knowledge, total int64) map[string]interface{} {
	info := map[string]interface{}{
		"knowledge_id": knowledge.ID,
		"title":        knowledge.Title,
		"type":         knowledge.Type,
		"source":       formatSource(knowledge.Type, knowledge.Source),
		"parse_status": knowledge.ParseStatus,
		"chunk_count":  total,
	}
	if knowledge.Description != "" {
		info["description"] = knowledge.Description
	}
	if knowledge.FileName != "" {
		info["file_name"] = knowledge.FileName
		info["file_type"] = knowledge.FileType
		info["file_size"] = formatFileSize(knowledge.FileSize)
	}
	if _, ok := types.ParseResourcePath(knowledge.FilePath); ok {
		info["file_resource"] = strings.TrimSpace(knowledge.FilePath)
	}
	if knowledge.Metadata != nil {
		if metadata, err := knowledge.Metadata.Map(); err == nil && len(metadata) > 0 {
			info["metadata"] = metadata
		}
	}
	return info
}

func pageSources(k *types.Knowledge, rows []readChunkRow) types.References {
	refs := make(types.References, 0, len(rows))
	for _, row := range rows {
		c := row.chunk
		refs = append(refs, &types.SearchResult{ID: c.ID, KnowledgeID: k.ID, KnowledgeBaseID: k.KnowledgeBaseID, Content: c.Content, ContentRevision: c.ContentRevision})
	}
	return refs
}

func (t *ReadDocumentTool) buildData(
	knowledge *types.Knowledge, total int64, rows []readChunkRow,
) map[string]interface{} {
	formatted := make([]map[string]interface{}, 0, len(rows))
	chunkIDs := make([]string, 0, len(rows))
	sourceChunkID := ""
	for i, r := range rows {
		chunkIDs = append(chunkIDs, r.chunk.ID)
		if sourceChunkID == "" && len(r.chunk.SourceLocators) > 0 {
			sourceChunkID = r.chunk.ID
		}
		row := chunkDataMap(i+1, r.chunk)
		if row["knowledge_id"] == "" {
			row["knowledge_id"] = knowledge.ID
		}
		if r.role != "" {
			row["role"] = r.role
		}
		if r.snippet != "" {
			row["match_snippet"] = r.snippet
		}
		formatted = append(formatted, row)
	}
	return map[string]interface{}{
		"display_type":      "knowledge_chunks_list",
		"knowledge_id":      knowledge.ID,
		"knowledge_base_id": knowledge.KnowledgeBaseID,
		"knowledge_title":   strings.TrimSpace(knowledge.Title),
		// Keep citation identities when chunks are omitted from SSE/history.
		"resource_references": readDocumentResourceReferences(rows),
		"chunk_ids":           chunkIDs,
		"source_chunk_id":     sourceChunkID,
		"total_chunks":        total,
		"fetched_chunks":      len(formatted),
		"chunks":              formatted,
		"document":            documentInfo(knowledge, total),
	}
}

// readDocumentResourceReferences retains only the canonical resources in the
// returned passages. Chunk bodies and raw tool output are stripped for history,
// but the message-file proxy still needs this evidence alongside the document
// and KB identities. Current sharing and live resource bindings are checked
// independently when the image is requested.
func readDocumentResourceReferences(rows []readChunkRow) []map[string]interface{} {
	var refs []map[string]interface{}
	seen := make(map[string]bool)
	add := func(reference string) {
		handle, ok := types.ParseResourcePath(reference)
		if !ok {
			return
		}
		canonical := types.BuildResourcePath(handle)
		if seen[canonical] {
			return
		}
		seen[canonical] = true
		refs = append(refs, map[string]interface{}{"url": canonical})
	}
	for _, row := range rows {
		for _, ref := range types.ScanResourceReferences(row.chunk.Content) {
			add(ref)
		}
		if row.chunk.ChunkType == types.ChunkTypeFAQ {
			if meta, err := row.chunk.FAQMetadata(); err == nil && meta != nil {
				for _, answer := range meta.Answers {
					for _, ref := range types.ScanResourceReferences(answer) {
						add(ref)
					}
				}
			}
		}
		var images []types.ImageInfo
		if json.Unmarshal([]byte(row.chunk.ImageInfo), &images) == nil {
			for _, image := range images {
				add(image.URL)
			}
		}
	}
	return refs
}

func (t *ReadDocumentTool) buildOutput(
	knowledge *types.Knowledge, total int64, rows []readChunkRow, query string,
) string {
	var b strings.Builder
	fmt.Fprintf(&b, "<document knowledge_id=\"%s\" title=\"%s\" total_chunks=\"%d\" fetched=\"%d\"",
		xmlEscape(knowledge.ID), xmlEscape(strings.TrimSpace(knowledge.Title)), total, len(rows))
	if knowledge.Type != "" {
		fmt.Fprintf(&b, " source=\"%s\"", xmlEscape(formatSource(knowledge.Type, knowledge.Source)))
	}
	if knowledge.FileType != "" {
		fmt.Fprintf(&b, " file_type=\"%s\"", xmlEscape(knowledge.FileType))
	}
	if knowledge.FileSize > 0 {
		fmt.Fprintf(&b, " file_size=\"%s\"", xmlEscape(formatFileSize(knowledge.FileSize)))
	}
	if _, ok := types.ParseResourcePath(knowledge.FilePath); ok {
		fmt.Fprintf(&b, " file_resource=\"%s\"", xmlEscape(strings.TrimSpace(knowledge.FilePath)))
	}
	if knowledge.ParseStatus != "" {
		fmt.Fprintf(&b, " parse_status=\"%s\"", xmlEscape(formatParseStatus(knowledge.ParseStatus)))
	}
	b.WriteString(">\n")
	if knowledge.Description != "" {
		fmt.Fprintf(&b, "<description>%s</description>\n", xmlEscape(knowledge.Description))
	}
	if knowledge.Metadata != nil {
		if metadata, err := knowledge.Metadata.Map(); err == nil && len(metadata) > 0 {
			b.WriteString("<metadata>")
			first := true
			for key, value := range metadata {
				if !first {
					b.WriteString("; ")
				}
				first = false
				fmt.Fprintf(&b, "%s: %v", xmlEscape(key), value)
			}
			b.WriteString("</metadata>\n")
		}
	}
	if query != "" {
		fmt.Fprintf(&b, "<query>%s</query>\n", xmlEscape(query))
	}
	for _, r := range rows {
		extra := ""
		if r.role != "" {
			extra = fmt.Sprintf(" role=\"%s\"", r.role)
		}
		if r.snippet != "" {
			fmt.Fprintf(&b, "<match_snippet>%s</match_snippet>\n", xmlEscape(r.snippet))
		}
		writeChunkXML(&b, r.chunk, extra)
	}
	b.WriteString("</document>")
	return b.String()
}

func formatSource(knowledgeType, source string) string {
	switch knowledgeType {
	case "file":
		return "File Upload"
	case "url":
		return fmt.Sprintf("URL: %s", source)
	case "passage":
		return "Text Input"
	default:
		return knowledgeType
	}
}

func formatFileSize(size int64) string {
	if size == 0 {
		return "Unknown"
	}
	const unit = 1024
	if size < unit {
		return fmt.Sprintf("%d B", size)
	}
	div, exp := int64(unit), 0
	for n := size / unit; n >= unit; n /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f %cB", float64(size)/float64(div), "KMGTPE"[exp])
}

func formatParseStatus(status string) string {
	switch status {
	case "pending":
		return "Pending"
	case "processing":
		return "Processing"
	case "completed", "success":
		return "Completed"
	case "failed":
		return "Failed"
	default:
		return status
	}
}
