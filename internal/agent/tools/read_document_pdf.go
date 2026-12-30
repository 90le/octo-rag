package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/Tencent/WeKnora/internal/types"
)

// ForOriginals advertises physical page access only on live IM releases.
func (t *ReadDocumentTool) ForOriginals(ctx context.Context) *ReadDocumentTool {
	if types.OriginalCatalog(ctx) != nil {
		t.schema = json.RawMessage(strings.Replace(string(t.schema), `"properties": {`, `"properties": {
    "pdf_pages": {
      "type":"array",
      "description":"Read physical PDF pages of an authorized original by document ID. Supply strictly increasing 1-based page numbers. Do not mix with chunk offset, query or context. Cite pages and report gaps or truncation.",
      "items":{"type":"integer","minimum":1,"maximum":100000},
      "minItems":1,"maxItems":16,"uniqueItems":true
    },`, 1))
	}
	return t
}

func pdfReadFailure(reason string) (*types.ToolResult, error) {
	return retrievalFailure(reason, false), nil
}

func (t *ReadDocumentTool) readPDFPages(ctx context.Context, k *types.Knowledge, numbers []int) (*types.ToolResult, error) {
	if len(numbers) < 1 || len(numbers) > 16 {
		return pdfReadFailure("invalid_page_request")
	}
	for i, n := range numbers {
		if n <= 0 || n > 100000 || (i > 0 && numbers[i-1] >= n) {
			return pdfReadFailure("invalid_page_request")
		}
	}
	catalog := types.OriginalCatalog(ctx)
	if !currentIMDocument(ctx, k) || !types.IMKnowledgeScopeAllows(ctx, k.KnowledgeBaseID) || catalog.Check(ctx) != nil ||
		(!strings.EqualFold(k.FileType, "pdf") && !strings.HasSuffix(strings.ToLower(k.FileName), ".pdf")) {
		return pdfReadFailure("document_unavailable")
	}
	digest, err := types.RecheckIMOriginal(ctx, k.KnowledgeBaseID, k.ID, k.FilePath)
	if err != nil || len(digest) != 64 {
		return pdfReadFailure("document_unavailable")
	}
	fingerprint := types.KnowledgeDistributionFingerprint(k)
	check := func(call context.Context) (*types.Knowledge, error) {
		fresh, err := t.knowledgeService.GetKnowledgeByIDOnly(call, k.ID)
		if err != nil || !currentIMDocument(call, fresh) || fresh.ID != k.ID || fresh.KnowledgeBaseID != k.KnowledgeBaseID ||
			fresh.FilePath != k.FilePath || fingerprint == "" || types.KnowledgeDistributionFingerprint(fresh) != fingerprint ||
			catalog.Check(call) != nil {
			return nil, types.ErrIncompleteRetrieval
		}
		current, err := types.RecheckIMOriginal(call, fresh.KnowledgeBaseID, fresh.ID, fresh.FilePath)
		if err != nil || current != digest {
			return nil, types.ErrIncompleteRetrieval
		}
		return authorizeLoadedKnowledge(call, t.searchTargets, fresh, t.knowledgeService)
	}
	// An exact locator proves a chunk's alignment, not coverage of the whole
	// page. Until the index has a source-bound page coverage manifest, render
	// every requested physical page. Ordinary chunk queries remain index based.
	unread := func(reason string) (*types.ToolResult, error) {
		return &types.ToolResult{Outcome: &types.ToolOutcome{Retryable: true}, Error: reason, Data: map[string]interface{}{"complete": false, "unread_pages": numbers}}, nil
	}
	render := types.OriginalPDFRenderer(ctx)
	if render == nil {
		return unread("office_environment_unavailable")
	}
	handle, ref, err := catalog.Select(ctx, 0, check)
	if err != nil || ref.SHA256 != digest || ref.Kind != "original" {
		return pdfReadFailure("document_unavailable")
	}
	file, source, done, err := types.StageKnowledgeOriginal(ctx, handle, 240<<20)
	if errors.Is(err, types.ErrOriginalCapacity) {
		return unread("insufficient_temporary_storage")
	}
	if err != nil {
		return pdfReadFailure("document_unavailable")
	}
	defer done()
	rows, err := render(ctx, file, source, numbers)
	fresh, authErr := check(ctx)
	if authErr != nil || ctx.Err() != nil {
		return pdfReadFailure("document_unavailable")
	}
	if err != nil || len(rows) != len(numbers) {
		return unread("office_render_failed")
	}
	complete := true
	readPages := make([]int, 0, len(rows))
	for i, page := range rows {
		if page.Number != numbers[i] || len(page.Text) > 4096 {
			return unread("office_render_failed")
		}
		if page.Problem != "" {
			rows[i] = types.PDFPage{Number: page.Number, Problem: page.Problem}
			complete = false
			continue
		}
		if page.Method != "render" || strings.TrimSpace(page.Text) == "" {
			rows[i] = types.PDFPage{Number: page.Number, Problem: "missing"}
			complete = false
			continue
		}
		readPages = append(readPages, page.Number)
		if page.Truncated {
			complete = false
		}
	}
	data := map[string]interface{}{"knowledge_id": k.ID, "knowledge_base_id": k.KnowledgeBaseID, "pdf_pages": rows, "complete": complete}
	raw, err := json.Marshal(data)
	if err != nil {
		return nil, err
	}
	var sources types.References
	if len(readPages) > 0 {
		pagesProof, ok := types.CanonicalDocumentPages(readPages)
		if !ok {
			return unread("office_render_failed")
		}
		documentSource := DocumentResultSource(fresh, fingerprint, digest, readPages)
		if documentSource == nil {
			return pdfReadFailure("document_unavailable")
		}
		if t.rememberDocument != nil {
			if err := t.rememberDocument(ctx, fresh, fingerprint, digest, pagesProof); err != nil {
				return retrievalFailure("document evidence unavailable", false), err
			}
		}
		sources = types.References{documentSource}
	}
	outcome := &types.ToolOutcome{
		HasDocumentEvidence: len(readPages) > 0,
		Revision:            fingerprint,
		CursorAdvanced:      len(readPages) > 0 && readPages[len(readPages)-1] > 1,
		Exhausted:           complete,
	}
	for _, page := range readPages {
		outcome.NewEvidenceIDs = append(outcome.NewEvidenceIDs, fmt.Sprintf("pdf:%s:%s:p%d", k.KnowledgeBaseID, k.ID, page))
	}
	return &types.ToolResult{
		Outcome:       outcome,
		Success:       true,
		Output:        string(raw),
		Data:          data,
		ResultSources: sources,
	}, nil
}
