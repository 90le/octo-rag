package service

import (
	"context"
	"fmt"
	"strings"
	"testing"

	apprepo "github.com/Tencent/WeKnora/internal/application/repository"
	"github.com/Tencent/WeKnora/internal/models/chat"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"github.com/stretchr/testify/require"
)

func syntheticProductTable(first, last int, crlf bool, withRefHandle bool) string {
	eol := "\n"
	if crlf {
		eol = "\r\n"
	}
	var b strings.Builder
	b.WriteString("| SKU | Product Name | Category | Reference |" + eol)
	b.WriteString("| --- | --- | --- | --- |" + eol)
	for i := first; i <= last; i++ {
		ref := fmt.Sprintf("Spec-%03d", i)
		if withRefHandle && i == 1 {
			ref = "[[summary/07a20bb1-a662-47cf-9929-06fb5d5b5b5e|Catalog Overview]]"
		}
		b.WriteString(fmt.Sprintf("| SKU-%03d | Synthetic Item %03d | Category-%d | %s |", i, i, i%5, ref))
		if i < last {
			b.WriteString(eol)
		}
	}
	return b.String()
}

func TestSplitMarkdownTablesAndProse(t *testing.T) {
	largeTableCRLF := syntheticProductTable(1, 15, true, false)
	largeTableLF := strings.ReplaceAll(largeTableCRLF, "\r\n", "\n")
	smallTable := syntheticProductTable(1, 4, false, false)
	fencedTable := "```md\n" + syntheticProductTable(1, 12, false, false) + "\n```"
	quotedTable := "> | SKU | Name |\n> | --- | --- |\n"
	for i := 1; i <= 12; i++ {
		quotedTable += fmt.Sprintf("> | Q-%02d | Quoted %02d |\n", i, i)
	}
	mismatchedTable := "|||\n|-|-|-|\n"
	for i := 1; i <= 12; i++ {
		mismatchedTable += fmt.Sprintf("| M-%02d | x | y |\n", i)
	}

	doc := "# Overview\r\n\r\n" +
		smallTable + "\r\n\r\n" +
		fencedTable + "\r\n\r\n" +
		quotedTable + "\r\n" +
		mismatchedTable + "\r\n" +
		largeTableCRLF + "\r\n\r\nTrailing prose.\r\n"

	segs := splitMarkdownTablesAndProse(doc)
	var tableCount int
	var reconstructed strings.Builder
	for _, seg := range segs {
		reconstructed.WriteString(seg.text)
		if seg.isTable {
			tableCount++
			require.Equal(t, largeTableLF, seg.text)
		}
	}
	require.Equal(t, 1, tableCount, "only the standalone large table must be extracted")
	require.Equal(t, strings.ReplaceAll(doc, "\r\n", "\n"), reconstructed.String())

	// Byte threshold (>= 2048 bytes) also qualifies even with fewer than 10 rows.
	wideTable := "| Key | Payload |\n| --- | --- |\n" +
		fmt.Sprintf("| K-1 | %s |\n", strings.Repeat("alpha ", 200)) +
		fmt.Sprintf("| K-2 | %s |", strings.Repeat("beta ", 200))
	wideSegs := splitMarkdownTablesAndProse(wideTable)
	require.Len(t, wideSegs, 1)
	require.True(t, wideSegs[0].isTable)
}

func TestWikiTablePlaceholderValidationAndMerge(t *testing.T) {
	baseTable := syntheticProductTable(1, 10, false, false)
	nonce := "0123456789abcdef0123456789abcdef"
	ph0 := wikiTablePreserveMarker(nonce, 0)
	ph1 := wikiTablePreserveMarker(nonce, 1)

	// Missing placeholder -> ErrWikiWriteDroppedTableRows.
	_, _, err := validateAndRestoreWikiTablePlaceholders("SUMMARY: ok\n\n# Page\n\nNo placeholder", nonce, []string{baseTable}, true)
	require.ErrorIs(t, err, ErrWikiWriteDroppedTableRows)

	// Duplicate placeholder -> errWikiRewriteQuality.
	_, _, err = validateAndRestoreWikiTablePlaceholders("SUMMARY: ok\n\n"+ph0+"\n\n"+ph0, nonce, []string{baseTable}, true)
	require.ErrorIs(t, err, errWikiRewriteQuality)

	// Reordered placeholders -> errWikiRewriteQuality.
	_, _, err = validateAndRestoreWikiTablePlaceholders("SUMMARY: ok\n\n"+ph1+"\n\n"+ph0, nonce, []string{baseTable, baseTable}, true)
	require.ErrorIs(t, err, errWikiRewriteQuality)

	// Placeholder in summary line -> errWikiRewriteQuality.
	_, _, err = validateAndRestoreWikiTablePlaceholders("SUMMARY: "+ph0+"\n\n"+ph0, nonce, []string{baseTable}, true)
	require.ErrorIs(t, err, errWikiRewriteQuality)

	// Deterministic merge: update SKU-002 in-place, deduplicate identical SKU-001, append SKU-011.
	delta := "| SKU | Product Name | Category | Reference |\n" +
		"| --- | --- | --- | --- |\n" +
		"| SKU-001 | Synthetic Item 001 | Category-1 | Spec-001 |\n" +
		"| **SKU-002** | Updated Item 002 | Category-2 | Spec-002-rev |\n" +
		"| SKU-011 | New Item 011 | Category-1 | Spec-011 |"
	llmReply := "SUMMARY: updated\n\n# Products\n\n" + ph0 + "\n\n" + delta + "\n\n## Notes\n\nMerged."
	restored, mergedTables, err := validateAndRestoreWikiTablePlaceholders(llmReply, nonce, []string{baseTable}, true)
	require.NoError(t, err)
	require.Len(t, mergedTables, 1)
	require.NotContains(t, restored, ph0)
	require.Contains(t, restored, "| **SKU-002** | Updated Item 002 | Category-2 | Spec-002-rev |")
	require.Contains(t, restored, "| SKU-011 | New Item 011 | Category-1 | Spec-011 |")
	require.Equal(t, 1, strings.Count(restored, "SKU-001"))
	require.Equal(t, 11, len(wikiWriteTableRowIdentities(restored)))
}

func TestWikiTablePassthroughPreventsRowDropRetryAvalanche(t *testing.T) {
	summarySlug := "summary/07a20bb1-a662-47cf-9929-06fb5d5b5b5e"
	literalCollision := "<!-- WIKI_TABLE_PRESERVE:fake:0 -->"
	existingTableCRLF := syntheticProductTable(1, 150, true, true)
	existingPageBody := "# Product Matrix\r\n\r\n" + literalCollision + "\r\n\r\n" + existingTableCRLF

	t.Run("preserves 150-row table with slugHandles and literal comment collision", func(t *testing.T) {
		svc, db := newWikiLookupRecoveryService(t, "kb-table-150", nil)
		require.NoError(t, db.AutoMigrate(
			&types.KnowledgeBase{}, &types.WikiFolder{}, &types.WikiPage{}, &types.WikiPageRevision{},
			&types.TaskDeadLetter{}, &types.WikiIngestResult{}, &types.WikiIngestPlan{}, &types.WikiIngestPageProgress{},
		))
		require.NoError(t, db.Exec("PRAGMA foreign_keys=ON").Error)
		require.NoError(t, db.Exec(housekeepingSpansDDL).Error)

		kb := svc.kbService.(*wikiLookupKBService).kb
		kb.TenantID = 7
		kb.WikiConfig = &types.WikiConfig{IngestMapParallel: 1, IngestReduceParallel: 1}
		require.NoError(t, db.Create(kb).Error)

		pageSvc := NewWikiPageService(apprepo.NewWikiPageRepository(db), nil, nil, nil, nil, nil)
		_, err := pageSvc.CreatePage(context.Background(), &types.WikiPage{
			TenantID: 7, KnowledgeBaseID: "kb-table-150", Slug: summarySlug,
			Title: "Catalog Overview", PageType: types.WikiPageTypeSummary,
			Content: "Catalog summary", Status: types.WikiPageStatusPublished,
		})
		require.NoError(t, err)
		_, err = pageSvc.CreatePage(context.Background(), &types.WikiPage{
			TenantID: 7, KnowledgeBaseID: "kb-table-150", Slug: "entity/product-matrix",
			Title: "Product Matrix", PageType: types.WikiPageTypeEntity,
			Content: existingPageBody, Status: types.WikiPageStatusPublished,
		})
		require.NoError(t, err)

		model := newWikiPageRetryModel()
		model.respond = func(_ context.Context, purpose, prompt string, _ int) (string, error) {
			switch purpose {
			case "wiki_candidate_slug", "wiki_knowledge_extract":
				return `{"entities":[{"name":"Product Matrix","slug":"entity/product-matrix","description":"Product matrix","details":"Added SKU-151 and SKU-152"}],"concepts":[]}`, nil
			case "wiki_summary":
				return "SUMMARY: Synthetic catalog\n\nSynthetic product update.", nil
			case "wiki_chunk_citation":
				return `{"citations":{},"new_slugs":[]}`, nil
			case "wiki_taxonomy_plan":
				return `{"assignments":[]}`, nil
			case "wiki_index_intro":
				return "Updated index.", nil
			case "wiki_page_modify":
				// Locate the per-invocation nonce placeholder injected by rewriteWikiPage.
				idx := strings.Index(prompt, wikiTablePreservePrefix)
				for idx >= 0 {
					after := prompt[idx+len(wikiTablePreservePrefix):]
					if !strings.HasPrefix(after, "fake:") {
						end := strings.Index(after, wikiTablePreserveSuffix)
						require.Greater(t, end, 0)
						ph := prompt[idx : idx+len(wikiTablePreservePrefix)+end+len(wikiTablePreserveSuffix)]
						return "SUMMARY: Updated product matrix\n\n# Product Matrix\n\n" +
							literalCollision + "\n\n" + ph + "\n\n" +
							"| SKU | Product Name | Category | Reference |\n" +
							"| --- | --- | --- | --- |\n" +
							"| SKU-151 | Synthetic Item 151 | Category-1 | Spec-151 |\n" +
							"| SKU-152 | Synthetic Item 152 | Category-2 | Spec-152 |\n\n" +
							"New prose section describing SKU-151 and SKU-152.", nil
					}
					next := strings.Index(after, wikiTablePreservePrefix)
					if next < 0 {
						break
					}
					idx += len(wikiTablePreservePrefix) + next
				}
				return "", fmt.Errorf("expected non-fake table preserve placeholder in prompt")
			default:
				return "", fmt.Errorf("unexpected purpose %s", purpose)
			}
		}

		store := newWikiPageRetryStore(pageSvc)
		svc.wikiService = store
		svc.modelService = wikiPageRetryModelService{model: model}
		svc.chunkRepo = &wikiPageRetryChunks{}
		svc.progressRepo = svc.pendingRepo.(interfaces.WikiIngestProgressRepository)
		svc.deadLetterRepo = apprepo.NewTaskDeadLetterRepository(db)

		task := seedWikiLookupTask(t, svc, db, "kb-table-150", "k-table-1")
		require.NoError(t, svc.ProcessWikiIngest(context.Background(), task))

		// Exactly 1 wiki_page_modify call (0 ErrWikiWriteDroppedTableRows retries).
		require.Equal(t, 1, model.count("wiki_page_modify:entity/alpha")+model.count("wiki_page_modify:entity/product-matrix"))
		// Prompt did NOT expand the 150-row table in ExistingContent.
		var modifyPrompt string
		for _, p := range model.captured("wiki_page_modify:entity/alpha") {
			if strings.Contains(p, "entity/product-matrix") {
				modifyPrompt = p
			}
		}
		require.NotContains(t, modifyPrompt, "SKU-075")
		require.Contains(t, modifyPrompt, "- ref-1 (Catalog Overview)")

		updated, err := pageSvc.GetPageBySlug(context.Background(), "kb-table-150", "entity/product-matrix")
		require.NoError(t, err)
		require.Contains(t, updated.Content, literalCollision)
		require.Contains(t, updated.Content, "[["+summarySlug+"|Catalog Overview]]")
		require.NotContains(t, updated.Content, "[[ref-1|")
		require.Contains(t, updated.Content, "SKU-001")
		require.Contains(t, updated.Content, "SKU-150")
		require.Contains(t, updated.Content, "SKU-151")
		require.Contains(t, updated.Content, "SKU-152")
		require.Contains(t, updated.Content, "New prose section describing SKU-151 and SKU-152.")
		require.Len(t, wikiWriteTableRowIdentities(updated.Content), 152)

		var dlCount int64
		require.NoError(t, db.Model(&types.TaskDeadLetter{}).Count(&dlCount).Error)
		require.Zero(t, dlCount)

		var result types.WikiIngestResult
		require.NoError(t, db.First(&result).Error)
		require.Equal(t, "completed", result.Status)
		require.Zero(t, result.PageRetries)
	})

	t.Run("withWikiCorrection retries once with placeholder lock on small table drop", func(t *testing.T) {
		svc, db, store, model, _ := newMeteredWikiBatch(t, nil)
		smallExisting := syntheticProductTable(1, 5, false, false)
		require.NoError(t, db.Model(&types.WikiPage{}).
			Where("slug = ?", "entity/alpha").
			Update("content", smallExisting).Error)

		fallbackModel := newWikiPageRetryModel()
		model.respond = func(_ context.Context, purpose, prompt string, call int) (string, error) {
			if purpose != "wiki_page_modify" || !strings.Contains(prompt, "entity/alpha") {
				resp, err := fallbackModel.Chat(types.WithLLMCallMetadata(context.Background(), purpose, ""), []chat.Message{{Content: prompt}}, nil)
				if err != nil {
					return "", err
				}
				return resp.Content, nil
			}
			if call == 1 {
				// First attempt drops rows (<10 rows wasn't placeholder-locked yet).
				return "SUMMARY: dropped\n\n# Alpha\n\n| SKU | Product Name | Category | Reference |\n| --- | --- | --- | --- |\n| SKU-001 | Synthetic Item 001 | Category-1 | Spec-001 |", nil
			}
			// Second attempt (withWikiCorrection) receives nonce placeholder lock.
			idx := strings.Index(prompt, wikiTablePreservePrefix)
			require.GreaterOrEqual(t, idx, 0, "correction retry must lock table behind nonce placeholder")
			after := prompt[idx+len(wikiTablePreservePrefix):]
			end := strings.Index(after, wikiTablePreserveSuffix)
			require.Greater(t, end, 0)
			ph := prompt[idx : idx+len(wikiTablePreservePrefix)+end+len(wikiTablePreserveSuffix)]
			return "SUMMARY: corrected\n\n# Alpha\n\n" + ph + "\n\n| SKU | Product Name | Category | Reference |\n| --- | --- | --- | --- |\n| SKU-006 | New Item 006 | Category-1 | Spec-006 |", nil
		}

		task := seedWikiLookupTask(t, svc, db, "kb-1", "k-1")
		require.NoError(t, svc.ProcessWikiIngest(context.Background(), task))

		require.Equal(t, 2, model.count("wiki_page_modify:entity/alpha"))
		require.Equal(t, 2, store.count("entity/alpha"))

		page, err := svc.wikiService.GetPageBySlug(context.Background(), "kb-1", "entity/alpha")
		require.NoError(t, err)
		require.Len(t, wikiWriteTableRowIdentities(page.Content), 6)

		var dlCount int64
		require.NoError(t, db.Model(&types.TaskDeadLetter{}).Count(&dlCount).Error)
		require.Zero(t, dlCount)

		var res types.WikiIngestResult
		require.NoError(t, db.First(&res).Error)
		require.Equal(t, "completed", res.Status)
		require.Equal(t, 1, res.PageRetries)
	})
}

func TestWikiRewriteBatchesLargeProseAndTableSplitCap(t *testing.T) {
	svc := &wikiIngestService{}
	t.Setenv(wikiLimitEnv, "22000")
	t.Setenv(wikiBatchEnv, "true")

	largeTable := syntheticProductTable(1, 25, false, false)
	// Oversized prose (> 250KB) + embedded 25-row table inside a single evidence item.
	hugeProse := strings.Repeat("Synthetic architectural paragraph explaining component interactions and design invariants. ", 3000)
	parts := []wikiEvidence{{
		header:  "<document>\n<title>Spec</title>\n<content>\n\n",
		body:    hugeProse + "\n\n" + largeTable + "\n\n" + hugeProse,
		context: "Spec summary",
	}}
	data := modifyTemplateData()
	data["ExistingContent"] = "(New page)"
	wikiBatchData(data, parts)

	model := newWikiPageRetryModel()
	model.respond = func(_ context.Context, _ string, prompt string, _ int) (string, error) {
		var body strings.Builder
		body.WriteString("SUMMARY: batched\n\n# Batched Page\n\n")
		// Preserve any existing placeholder from prior batch.
		if idx := strings.Index(prompt, wikiTablePreservePrefix); idx >= 0 {
			after := prompt[idx:]
			if end := strings.Index(after, wikiTablePreserveSuffix); end > 0 {
				body.WriteString(after[:end+len(wikiTablePreserveSuffix)])
				body.WriteString("\n\n")
			}
		}
		// Echo any markdown table present in NewContent.
		if ni := strings.Index(prompt, "<new_information>"); ni >= 0 {
			newSec := strings.ReplaceAll(prompt[ni:], "\n</content>", "\n\n</content>")
			for _, seg := range splitMarkdownTablesAndProse(newSec) {
				if seg.isTable {
					body.WriteString(seg.text)
					body.WriteString("\n\n")
				}
			}
		}
		body.WriteString("Prose batch processed.")
		return body.String(), nil
	}

	answer, err := svc.rewriteWikiPage(context.Background(), model, parts, data)
	require.NoError(t, err)
	calls := model.count("wiki_page_modify:entity/alpha")
	require.Greater(t, calls, 1)
	require.LessOrEqual(t, calls, maxWikiRewriteBatches)

	// Verify prose truncation marker was used when hitting split cap/floor, while table stayed intact.
	prompts := model.captured("wiki_page_modify:entity/alpha")
	sawTruncationMarker := false
	for _, p := range prompts {
		if strings.Contains(p, strings.TrimSpace(wikiProseTruncatedMarker)) {
			sawTruncationMarker = true
			break
		}
	}
	require.True(t, sawTruncationMarker, "oversized prose should be truncated with explicit marker at split floor/cap")
	require.Len(t, wikiWriteTableRowIdentities(answer), 25, "all 25 table rows must survive intact")

	// Batch-to-batch row loss guard aligns with wikiWriteIngestRowIdentityLossLimit (0.20).
	t.Run("batch row loss limit matches 0.20", func(t *testing.T) {
		smallParts := []wikiEvidence{
			{header: "<document>A", body: strings.Repeat("First batch prose. ", 600), context: "A"},
			{header: "<document>B", body: strings.Repeat("Second batch prose. ", 600), context: "B"},
		}
		smallData := modifyTemplateData()
		smallData["ExistingContent"] = "(New page)"
		wikiBatchData(smallData, smallParts)

		probe := &scriptedTemplateChatModel{responses: []*types.ChatResponse{{Content: "SUMMARY: A\n\n" + syntheticProductTable(1, 5, false, false)}}}
		t.Setenv(wikiLimitEnv, "0")
		_, err := svc.rewriteWikiPage(context.Background(), probe, smallParts, smallData)
		require.NoError(t, err)
		var size int
		for _, m := range probe.calls[0] {
			size += len(m.Content)
		}
		t.Setenv(wikiLimitEnv, fmt.Sprintf("%d", size-1000))

		// Losing 1 of 5 rows (0.20 <= 0.20) is allowed across batches.
		allowed := &scriptedTemplateChatModel{responses: []*types.ChatResponse{
			{Content: "SUMMARY: A\n\n" + syntheticProductTable(1, 5, false, false)},
			{Content: "SUMMARY: B\n\n" + syntheticProductTable(1, 4, false, false)},
		}}
		_, err = svc.rewriteWikiPage(context.Background(), allowed, smallParts, smallData)
		require.NoError(t, err)

		// Losing 2 of 5 rows (0.40 > 0.20) is refused with ErrWikiWriteDroppedTableRows.
		refused := &scriptedTemplateChatModel{responses: []*types.ChatResponse{
			{Content: "SUMMARY: A\n\n" + syntheticProductTable(1, 5, false, false)},
			{Content: "SUMMARY: B\n\n" + syntheticProductTable(1, 3, false, false)},
		}}
		_, err = svc.rewriteWikiPage(context.Background(), refused, smallParts, smallData)
		require.ErrorIs(t, err, ErrWikiWriteDroppedTableRows)
	})
}

func TestTruncateWikiEvidenceProsePreservesAdjacentTableSeparators(t *testing.T) {
	table1 := syntheticProductTable(1, 12, false, false)
	table2 := syntheticProductTable(101, 112, false, false)
	hugeProse := strings.Repeat("Synthetic narrative paragraph explaining architectural constraints. ", 1000)

	parts := []wikiEvidence{{
		header:  "<document>\n<title>Adjacent</title>\n<content>\n\n",
		body:    table1 + "\n\n" + table2 + "\n\n" + hugeProse,
		context: "Adjacent tables",
	}}

	truncated, ok := truncateWikiEvidenceProse(parts, &wikiInputError{size: 40000, limit: 12000})
	require.True(t, ok)
	require.Len(t, truncated, 1)

	segs := splitMarkdownTablesAndProse(truncated[0].body)
	var tables []string
	for _, seg := range segs {
		if seg.isTable {
			tables = append(tables, seg.text)
		}
	}
	require.Len(t, tables, 2, "adjacent tables must never fuse into one corrupted table")
	require.Equal(t, table1, tables[0])
	require.Equal(t, table2, tables[1])
	require.Contains(t, truncated[0].body, strings.TrimSpace(wikiProseTruncatedMarker))
	require.Len(t, wikiWriteTableRowIdentities(truncated[0].body), 24)
}

func TestRewriteWikiPageSplitsPure200RowTableBelow16KBFloor(t *testing.T) {
	svc := &wikiIngestService{}
	t.Setenv(wikiLimitEnv, "14000")
	t.Setenv(wikiBatchEnv, "true")

	// 200-row table (~20KB): first split produces ~10KB halves (<= 16384),
	// which still exceed 14000 when combined with prompt overhead and must
	// continue splitting cleanly into ~50-row batches.
	var tableBuilder strings.Builder
	tableBuilder.WriteString("| SKU | Product Name | Category | Specification Notes |\n")
	tableBuilder.WriteString("| --- | --- | --- | --- |\n")
	for i := 1; i <= 200; i++ {
		tableBuilder.WriteString(fmt.Sprintf(
			"| SKU-%03d | Synthetic Item %03d | Category-%d | Detailed synthetic specification attributes %03d |",
			i, i, i%5, i,
		))
		if i < 200 {
			tableBuilder.WriteByte('\n')
		}
	}
	table200 := tableBuilder.String()
	require.Greater(t, len(table200), 18000)
	parts := []wikiEvidence{{
		header:  "<document>\n<title>Ledger</title>\n<content>\n\n",
		body:    table200,
		context: "Ledger summary",
	}}
	data := modifyTemplateData()
	data["ExistingContent"] = "(New page)"
	wikiBatchData(data, parts)

	model := newWikiPageRetryModel()
	model.respond = func(_ context.Context, _ string, prompt string, _ int) (string, error) {
		var out strings.Builder
		out.WriteString("SUMMARY: ledger\n\n# Ledger\n\n")
		if idx := strings.Index(prompt, wikiTablePreservePrefix); idx >= 0 {
			after := prompt[idx:]
			if end := strings.Index(after, wikiTablePreserveSuffix); end > 0 {
				out.WriteString(after[:end+len(wikiTablePreserveSuffix)])
				out.WriteString("\n\n")
			}
		}
		if ni := strings.Index(prompt, "<new_information>"); ni >= 0 {
			newSec := strings.ReplaceAll(prompt[ni:], "\n</content>", "\n\n</content>")
			for _, seg := range splitMarkdownTablesAndProse(newSec) {
				if seg.isTable {
					out.WriteString(seg.text)
					out.WriteString("\n\n")
				}
			}
		}
		return out.String(), nil
	}

	answer, err := svc.rewriteWikiPage(context.Background(), model, parts, data)
	require.NoError(t, err)
	calls := model.count("wiki_page_modify:entity/alpha")
	require.GreaterOrEqual(t, calls, 4, "must split past 10KB halves into <=50-row batches")
	require.LessOrEqual(t, calls, maxWikiRewriteBatches)
	for _, prompt := range model.captured("wiki_page_modify:entity/alpha") {
		require.LessOrEqual(t, len(prompt), 14000)
	}
	require.Len(t, wikiWriteTableRowIdentities(answer), 200)
}

func TestValidateAndRestoreWikiTablePlaceholdersHandlesInlineProse(t *testing.T) {
	baseTable := syntheticProductTable(1, 10, false, false)
	nonce := "fedcba9876543210fedcba9876543210"
	ph0 := wikiTablePreserveMarker(nonce, 0)

	cases := []struct {
		name string
		in   string
	}{
		{
			name: "inline prefix before placeholder",
			in:   "SUMMARY: inline prefix\n\n# Page\n\nTable: " + ph0 + "\n\nDone.",
		},
		{
			name: "inline suffix after placeholder",
			in:   "SUMMARY: inline suffix\n\n# Page\n\n" + ph0 + " (note)\n\nDone.",
		},
		{
			name: "inline prefix and single-newline suffix",
			in:   "SUMMARY: both\n\n# Page\n\nTable: " + ph0 + "\nTrailing prose.",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			restored, _, err := validateAndRestoreWikiTablePlaceholders(tc.in, nonce, []string{baseTable}, true)
			require.NoError(t, err)
			require.NotContains(t, restored, ph0)
			require.Len(t, wikiWriteTableRowIdentities(restored), 10)
			segs := splitMarkdownTablesAndProse(restored)
			var tableCount int
			for _, seg := range segs {
				if seg.isTable {
					tableCount++
					require.Equal(t, baseTable, seg.text)
				}
			}
			require.Equal(t, 1, tableCount)
		})
	}
}
