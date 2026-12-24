package octobusiness

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/Tencent/WeKnora/internal/octointegration"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
)

type qualityWikiTool struct {
	fakeRetrieval
	result *types.ToolResult
}

type qualityDocumentTool struct {
	fakeRetrieval
	result *types.ToolResult
}

func (*qualityDocumentTool) Name() string { return "read_document" }

func (t *qualityDocumentTool) Execute(context.Context, json.RawMessage) (*types.ToolResult, error) {
	return t.result, nil
}

func (*qualityWikiTool) Name() string { return "wiki_read_page" }

func (t *qualityWikiTool) Execute(context.Context, json.RawMessage) (*types.ToolResult, error) {
	return t.result, nil
}

func TestQualityTurnTracksReadPagesWithoutRoutingNeighbors(t *testing.T) {
	ctx := WithRetrievalTrace(context.Background())
	tool := &qualityWikiTool{result: &types.ToolResult{
		Success: true,
		Data: map[string]any{
			"found_kbs": map[string][]string{"guide": {"kb-a"}, "neighbor": {"kb-a"}},
			"read_kbs":  map[string][]string{"guide": {"kb-a"}},
		},
	}}
	for range 2 {
		_, err := TrackRetrieval(tool).Execute(ctx, nil)
		require.NoError(t, err)
	}
	RecordQualityTurn(ctx, nil, false)
	var turn QualityTurn
	require.NoError(t, json.Unmarshal([]byte(EncodedQualityTurn(ctx)), &turn))
	require.Equal(t, []QualitySource{{Library: "kb-a", WikiSlug: "guide"}}, turn.Sources)
}

func TestQualityTurnKeepsEveryWikiSourceBeyondTwelve(t *testing.T) {
	ctx := WithRetrievalTrace(context.Background())
	readEvidence := make([]types.WikiReadEvidence, 0, 15)
	for i := range 15 {
		slug := fmt.Sprintf("page-%02d", i)
		readEvidence = append(readEvidence, types.WikiReadEvidence{
			KnowledgeBaseID: "kb-a", Slug: slug, Version: i + 1,
			ContentDigest: types.WikiContentDigest(slug),
		})
	}
	tool := &qualityWikiTool{result: &types.ToolResult{
		Success: true,
		Data:    map[string]any{"read_evidence": readEvidence},
	}}
	_, err := TrackRetrieval(tool).Execute(ctx, nil)
	require.NoError(t, err)
	refs := make([]*types.SearchResult, 0, 15)
	for i := range 15 {
		refs = append(refs, &types.SearchResult{
			ID: fmt.Sprintf("chunk-%02d", i), KnowledgeBaseID: "kb-a",
		})
	}
	RecordQualityTurn(ctx, refs, false)
	var turn QualityTurn
	require.NoError(t, json.Unmarshal([]byte(EncodedQualityTurn(ctx)), &turn))
	require.Len(t, turn.Sources, 30, "every cited chunk and every read Wiki page must remain verifiable")
	seen := make(map[QualitySource]bool, len(turn.Sources))
	for _, source := range turn.Sources {
		seen[source] = true
	}
	for _, evidence := range readEvidence {
		require.True(t, seen[QualitySource{
			Library: evidence.KnowledgeBaseID, WikiSlug: evidence.Slug,
			Version: evidence.Version, Digest: evidence.ContentDigest,
		}], "missing Wiki source %s", evidence.Slug)
	}
}

func TestQualityTurnRecordsDocumentOnlyProofAndBoundsPersistedJSON(t *testing.T) {
	ctx := WithRetrievalTrace(context.Background())
	digest := strings.Repeat("a", 64)
	documentSource := &types.SearchResult{
		ID: "document:doc-a", KnowledgeID: "doc-a", KnowledgeBaseID: "kb-a",
		ResultDocumentVersion: "fingerprint-a", ResultDocumentDigest: digest, ResultDocumentPages: "1,2",
	}
	_, err := TrackRetrieval(&qualityDocumentTool{result: &types.ToolResult{
		Success: true, ResultSources: types.References{documentSource},
	}}).Execute(ctx, nil)
	require.NoError(t, err)
	RecordDocumentEvidence(ctx, []types.DocumentReadEvidence{{
		KnowledgeBaseID: "kb-a", KnowledgeID: "doc-a", Version: "fingerprint-a",
		Digest: digest, Pages: "3",
	}})
	refs := make([]*types.SearchResult, 0, 1000)
	for i := range 1000 {
		refs = append(refs, &types.SearchResult{
			ID: fmt.Sprintf("chunk-%04d", i), KnowledgeBaseID: "kb-a",
		})
	}
	RecordQualityTurn(ctx, refs, false)
	encoded := EncodedQualityTurn(ctx)
	require.LessOrEqual(t, len(encoded), qualityTurnMaxBytes)
	var turn QualityTurn
	require.NoError(t, json.Unmarshal([]byte(encoded), &turn))
	require.False(t, turn.Truncated)
	require.Len(t, turn.Sources, qualityTurnMaxSources)
	require.Contains(t, turn.Sources, QualitySource{
		Library: "kb-a", DocumentID: "doc-a", DocumentVersion: "fingerprint-a",
		DocumentDigest: digest, DocumentPages: "1,2,3",
	})
	chunks := 0
	for _, source := range turn.Sources {
		if source.ChunkID != "" {
			chunks++
		}
	}
	require.Less(t, chunks, 1000)

	overflow := WithRetrievalTrace(context.Background())
	wiki := make([]types.WikiReadEvidence, 0, 600)
	for i := range 600 {
		slug := fmt.Sprintf("long-wiki-page-%04d-%s", i, strings.Repeat("x", 120))
		wiki = append(wiki, types.WikiReadEvidence{
			KnowledgeBaseID: "kb-a", Slug: slug, Version: i + 1,
			ContentDigest: types.WikiContentDigest(slug),
		})
	}
	RecordWikiEvidence(overflow, wiki)
	RecordQualityTurn(overflow, nil, false)
	encodedOverflow := EncodedQualityTurn(overflow)
	require.LessOrEqual(t, len(encodedOverflow), qualityTurnMaxBytes)
	var capped QualityTurn
	require.NoError(t, json.Unmarshal([]byte(encodedOverflow), &capped))
	require.True(t, capped.Truncated)
}

func TestQualityInboxRequiresExactChannelAuthorityAndLibraries(t *testing.T) {
	scope := &qualityScope{Scope: &octointegration.Scope{
		ID: "scope", GroupID: "group", SubareaID: "sub", AccountID: "bot",
	}, Libraries: []qualityLibrary{{ID: "kb"}}}
	entry := qualityInbox{
		MessageID: "msg", State: "delivered", Reply: "现有资料没有明确归档期限。",
		Input: `{"MessageType":"text","ChatType":"group","UserID":"user","Content":"归档期限？",` +
			`"Extra":{"octo_group_id":"group","octo_subarea_id":"sub"}}`,
		Authority: `{"AccountID":"bot","ScopeID":"scope","KnowledgeBaseIDs":["kb"]}`,
	}
	row, ok := entry.row(scope)
	require.True(t, ok)
	require.Equal(t, "suspected_gap", row.Outcome)
	entry.State = "failed"
	row, ok = entry.row(scope)
	require.True(t, ok)
	require.Empty(t, row.Answer)
	require.Equal(t, "failed", row.Outcome)
	scope.SubareaID = "other"
	_, ok = entry.row(scope)
	require.False(t, ok)
	scope.SubareaID = "sub"
	scope.Libraries = nil
	_, ok = entry.row(scope)
	require.False(t, ok)
}

func TestQualityReviewKeepsDocumentOnlySourcesAndAvailability(t *testing.T) {
	scope := &qualityScope{Scope: &octointegration.Scope{
		ID: "scope", GroupID: "group", SubareaID: "sub", AccountID: "bot", TenantID: 1,
	}, Libraries: []qualityLibrary{{ID: "kb"}}}
	digest := strings.Repeat("a", 64)
	quality, err := json.Marshal(QualityTurn{Status: "answered", Sources: []QualitySource{{
		Library: "kb", DocumentID: "doc-pdf", DocumentVersion: "v1", DocumentDigest: digest, DocumentPages: "1,2",
	}}})
	require.NoError(t, err)
	input, err := json.Marshal(map[string]any{
		"MessageType": "text", "ChatType": "group", "UserID": "user", "Content": "总结报告",
		"Extra": map[string]string{
			"octo_group_id": "group", "octo_subarea_id": "sub", QualityTurnKey: string(quality),
		},
	})
	require.NoError(t, err)
	authority, err := json.Marshal(map[string]any{
		"AccountID": "bot", "ScopeID": "scope", "KnowledgeBaseIDs": []string{"kb"},
	})
	require.NoError(t, err)
	entry := qualityInbox{
		MessageID: "msg", State: "delivered", Reply: "answer", Input: string(input), Authority: string(authority),
	}
	row, ok := entry.row(scope)
	require.True(t, ok)
	require.Len(t, row.Sources, 1, "document-only PDF sources must be surfaced for review")
	require.Equal(t, "doc-pdf", row.Sources[0].DocumentID)

	service := testService(t)
	require.NoError(t, service.db.AutoMigrate(&types.Knowledge{}))
	doc := &types.Knowledge{
		ID: "doc-pdf", TenantID: 1, KnowledgeBaseID: "kb", Type: "file",
		EnableStatus: "enabled", ParseStatus: types.ParseStatusCompleted, Title: "report",
	}
	require.NoError(t, service.db.Create(doc).Error)
	rows := []qualityRow{row}
	require.NoError(t, service.markUnavailableQualitySources(t.Context(), 1, rows))
	require.Zero(t, rows[0].UnavailableSources)

	require.NoError(t, service.db.Model(&types.Knowledge{}).Where("id = ?", doc.ID).Update("enable_status", "disabled").Error)
	row, ok = entry.row(scope)
	require.True(t, ok)
	rows = []qualityRow{row}
	require.NoError(t, service.markUnavailableQualitySources(t.Context(), 1, rows))
	require.Equal(t, 1, rows[0].UnavailableSources)
}

func TestQualityReviewKeepsVersionSeparatorsAndRejectsInventedQuotes(t *testing.T) {
	require.Equal(t, qualityQuestionKey("GEO  v1.2？"), qualityQuestionKey("geo v1.2!"))
	require.NotEqual(t, qualityQuestionKey("GEO v1.2？"), qualityQuestionKey("GEO v12？"))
	excerpts := []qualityExcerpt{{ID: "A1", Text: "现有资料没有明确归档期限。"}}
	finding := qualityFinding{
		Category: "missing", Title: "归档期限", Reason: "资料缺口", Suggestion: "请明确归档期限",
		Evidence: []qualityQuote{{Ref: "A1", Quote: "没有明确归档期限"}},
	}
	require.True(t, validQualityFinding(finding, excerpts))
	finding.Evidence[0].Quote = "保留三年"
	require.False(t, validQualityFinding(finding, excerpts))
	finding.Evidence[0] = qualityQuote{Ref: "S1", Quote: "没有明确归档期限"}
	require.False(t, validQualityFinding(finding, excerpts))
}
