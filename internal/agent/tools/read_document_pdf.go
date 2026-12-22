package tools

import (
	"context"
	"encoding/json"
	"errors"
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
	return &types.ToolResult{Success: false, Error: reason}, nil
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
	pages := t.verifiedPDFIndex(ctx, k, numbers, digest)
	if pages == nil {
		pages = make(map[int]types.PDFPage)
	}
	var missing []int
	for _, n := range numbers {
		if _, ok := pages[n]; !ok {
			missing = append(missing, n)
		}
	}
	if len(missing) > 0 {
		render := types.OriginalPDFRenderer(ctx)
		if render == nil {
			return pdfReadFailure("office_environment_unavailable")
		}
		handle, ref, err := catalog.Select(ctx, 0, check)
		if err != nil || ref.SHA256 != digest || ref.Kind != "original" {
			return pdfReadFailure("document_unavailable")
		}
		file, source, done, err := types.StageKnowledgeOriginal(ctx, handle, 240<<20)
		if errors.Is(err, types.ErrOriginalCapacity) {
			return pdfReadFailure("insufficient_temporary_storage")
		}
		if err != nil {
			return pdfReadFailure("document_unavailable")
		}
		defer done()
		rows, err := render(ctx, file, source, missing)
		if err != nil || len(rows) != len(missing) {
			return pdfReadFailure("office_render_failed")
		}
		for i, row := range rows {
			if row.Number != missing[i] || len(row.Text) > 4096 {
				return pdfReadFailure("office_render_failed")
			}
			pages[row.Number] = row
		}
	}
	if _, err := check(ctx); err != nil || ctx.Err() != nil {
		return pdfReadFailure("document_unavailable")
	}
	ordered := make([]types.PDFPage, 0, len(numbers))
	complete := true
	for _, n := range numbers {
		page := pages[n]
		if page.Problem != "" || page.Truncated {
			complete = false
		}
		ordered = append(ordered, page)
	}
	data := map[string]interface{}{"knowledge_id": k.ID, "knowledge_base_id": k.KnowledgeBaseID, "pdf_pages": ordered, "complete": complete}
	raw, err := json.Marshal(data)
	if err != nil {
		return nil, err
	}
	return &types.ToolResult{Success: true, Output: string(raw), Data: data}, nil
}

// Accept only same-release, exact, single-page text chunks. Never borrow
// locators, OCR or pictures from an old master. Bound repository scanning;
// unverified, incomplete and absent pages go to the fixed offline renderer.
func (t *ReadDocumentTool) verifiedPDFIndex(ctx context.Context, k *types.Knowledge, numbers []int, digest string) map[int]types.PDFPage {
	pages := make(map[int]types.PDFPage)
	if k.FileHash != digest || t.chunkService == nil || t.chunkService.GetRepository() == nil {
		return pages
	}
	requested := make(map[int]bool)
	for _, n := range numbers {
		requested[n] = true
	}
	enabled := true
	for p := 1; p <= 10; p++ {
		chunks, total, err := t.chunkService.GetRepository().ListPagedChunksByKnowledgeID(ctx, k.TenantID, k.ID,
			&types.Pagination{Page: p, PageSize: readDocumentScanPageSize}, []types.ChunkType{types.ChunkTypeText}, nil, "", "", "", "", &enabled)
		if err != nil {
			return nil
		}
		for _, chunk := range chunks {
			c := imTextChunk(k, chunk)
			if c == nil || chunk.ContentRevision != 0 || len(chunk.SourceLocators) != 1 || strings.TrimSpace(c.Content) == "" {
				continue
			}
			loc := chunk.SourceLocators[0]
			if !requested[loc.Page] || loc.Partial || loc.Type != types.SourceLocatorPDF || loc.Mapping != "exact" || loc.SourceHash != digest {
				continue
			}
			page := pages[loc.Page]
			if page.Truncated {
				continue
			}
			page.Number, page.Method = loc.Page, "index"
			text := []rune(strings.TrimSpace(page.Text + "\n" + c.Content))
			page.Truncated = len(text) > 1000
			page.Text = string(text[:min(1000, len(text))])
			pages[loc.Page] = page
		}
		if int64(p*readDocumentScanPageSize) >= total {
			return pages
		}
	}
	return nil
}
