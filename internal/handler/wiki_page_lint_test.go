package handler

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/Tencent/WeKnora/internal/agent/operations"
	"github.com/Tencent/WeKnora/internal/application/service"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
)

type stubWikiLintPageService struct {
	interfaces.WikiPageService
	pages []*types.WikiPage
	slugs []string
	stats *types.WikiStats
}

func (s *stubWikiLintPageService) GetStats(_ context.Context, _ string) (*types.WikiStats, error) {
	return s.stats, nil
}

func (s *stubWikiLintPageService) ListAllSlugs(_ context.Context, _ string) ([]string, error) {
	return s.slugs, nil
}

func (s *stubWikiLintPageService) ListPagesCursor(
	_ context.Context, _ string, cursor string, limit int,
) ([]*types.WikiPage, string, error) {
	start := 0
	if cursor != "" {
		idx, err := strconv.Atoi(cursor)
		if err != nil {
			return nil, "", err
		}
		start = idx
	}
	if start >= len(s.pages) {
		return nil, "", nil
	}
	end := start + limit
	if end > len(s.pages) {
		end = len(s.pages)
	}
	next := ""
	if end < len(s.pages) {
		next = strconv.Itoa(end)
	}
	return s.pages[start:end], next, nil
}

type stubWikiLintKBService struct {
	interfaces.KnowledgeBaseService
}

func (s *stubWikiLintKBService) GetKnowledgeBaseByID(_ context.Context, id string) (*types.KnowledgeBase, error) {
	return &types.KnowledgeBase{
		ID:               id,
		IndexingStrategy: types.IndexingStrategy{WikiEnabled: true},
	}, nil
}

func (s *stubWikiLintKBService) GetKnowledgeBaseByIDOnly(_ context.Context, id string) (*types.KnowledgeBase, error) {
	return s.GetKnowledgeBaseByID(context.Background(), id)
}

func newSyntheticLargeWikiPages(pageCount int) (*stubWikiLintPageService, *stubWikiLintKBService) {
	pages := make([]*types.WikiPage, 0, pageCount)
	slugs := make([]string, 0, pageCount)
	for i := 0; i < pageCount; i++ {
		slug := fmt.Sprintf("summary/page-%05d", i)
		slugs = append(slugs, slug)
		content := "short"
		if i%3 == 0 {
			content = "[[missing/target]]"
		}
		pages = append(pages, &types.WikiPage{
			ID:       fmt.Sprintf("p-%05d", i),
			Slug:     slug,
			Title:    fmt.Sprintf("Synthetic Page Title Number %05d With Extra Descriptive Context", i),
			PageType: types.WikiPageTypeSummary,
			Content:  content,
		})
	}
	return &stubWikiLintPageService{
		pages: pages,
		slugs: slugs,
		stats: &types.WikiStats{
			TotalPages:  int64(pageCount),
			OrphanCount: int64(pageCount),
		},
	}, &stubWikiLintKBService{}
}

func newWikiLintTestRouter(wikiSvc interfaces.WikiPageService, kbSvc interfaces.KnowledgeBaseService) *gin.Engine {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.Use(func(c *gin.Context) {
		tenantID := uint64(1)
		if d, ok := types.InternalDispatchFromContext(c.Request.Context()); ok && d.TenantID > 0 {
			tenantID = d.TenantID
		}
		c.Set(types.TenantIDContextKey.String(), tenantID)
		c.Next()
	})
	lintSvc := service.NewWikiLintService(wikiSvc, kbSvc, nil)
	h := &WikiPageHandler{
		wikiService: wikiSvc,
		kbService:   kbSvc,
		lintService: lintSvc,
	}
	r.GET("/api/v1/knowledgebase/:kb_id/wiki/lint", h.Lint)
	return r
}

func TestWikiLintPaginationAndDirectCompat(t *testing.T) {
	// 5000 pages produce >11,000 issues (~2.5+ MiB unpaginated JSON).
	wikiSvc, kbSvc := newSyntheticLargeWikiPages(5000)
	router := newWikiLintTestRouter(wikiSvc, kbSvc)

	// 1. Direct non-agent request without limit/offset returns the full report.
	wDirect := httptest.NewRecorder()
	reqDirect := httptest.NewRequest(http.MethodGet, "/api/v1/knowledgebase/kb1/wiki/lint", nil)
	router.ServeHTTP(wDirect, reqDirect)
	require.Equal(t, http.StatusOK, wDirect.Code)
	require.Greater(t, wDirect.Body.Len(), 2<<20, "synthetic full report must exceed 2 MiB raw")

	var fullReport service.WikiLintReport
	require.NoError(t, json.Unmarshal(wDirect.Body.Bytes(), &fullReport))
	assert.Equal(t, fullReport.TotalIssues, fullReport.ReturnedIssues)
	assert.Equal(t, len(fullReport.Issues), fullReport.TotalIssues)
	assert.False(t, fullReport.Truncated)
	assert.Equal(t, 0, fullReport.NextOffset)
	assert.Equal(t, 5000, fullReport.ByTypeCounts[string(service.LintIssueOrphanPage)])
	assert.Equal(t, 5000, fullReport.ByTypeCounts[string(service.LintIssueEmptyContent)])
	assert.Greater(t, fullReport.ByTypeCounts[string(service.LintIssueBrokenLink)], 1600)

	// 2. Agent request without explicit limit/offset defaults to 50 issues and stays well under 2 MiB.
	wAgent := httptest.NewRecorder()
	reqAgent := httptest.NewRequest(http.MethodGet, "/api/v1/knowledgebase/kb1/wiki/lint", nil)
	reqAgent = reqAgent.WithContext(types.WithAuditAgentAction(reqAgent.Context(), types.AuditAgentAction{
		Operation: "wiki.lint",
	}))
	router.ServeHTTP(wAgent, reqAgent)
	require.Equal(t, http.StatusOK, wAgent.Code)
	require.Less(t, wAgent.Body.Len(), 2<<20)

	var agentReport service.WikiLintReport
	require.NoError(t, json.Unmarshal(wAgent.Body.Bytes(), &agentReport))
	assert.Equal(t, fullReport.TotalIssues, agentReport.TotalIssues)
	assert.Equal(t, service.DefaultWikiLintLimit, agentReport.ReturnedIssues)
	assert.Len(t, agentReport.Issues, service.DefaultWikiLintLimit)
	assert.True(t, agentReport.Truncated)
	assert.Equal(t, service.DefaultWikiLintLimit, agentReport.NextOffset)
	assert.Equal(t, fullReport.ByTypeCounts, agentReport.ByTypeCounts)
	assert.Equal(t, fullReport.Issues[:service.DefaultWikiLintLimit], agentReport.Issues)

	// 3. Explicit limit/offset windowing and upper bound clamping.
	wPage := httptest.NewRecorder()
	router.ServeHTTP(wPage, httptest.NewRequest(
		http.MethodGet, "/api/v1/knowledgebase/kb1/wiki/lint?limit=120&offset=50", nil,
	))
	require.Equal(t, http.StatusOK, wPage.Code)
	var pageReport service.WikiLintReport
	require.NoError(t, json.Unmarshal(wPage.Body.Bytes(), &pageReport))
	assert.Equal(t, 120, pageReport.ReturnedIssues)
	assert.Equal(t, 170, pageReport.NextOffset)
	assert.True(t, pageReport.Truncated)
	assert.Equal(t, fullReport.Issues[50:170], pageReport.Issues)

	wClamp := httptest.NewRecorder()
	router.ServeHTTP(wClamp, httptest.NewRequest(
		http.MethodGet, "/api/v1/knowledgebase/kb1/wiki/lint?limit=999", nil,
	))
	require.Equal(t, http.StatusOK, wClamp.Code)
	var clampReport service.WikiLintReport
	require.NoError(t, json.Unmarshal(wClamp.Body.Bytes(), &clampReport))
	assert.Equal(t, service.MaxWikiLintLimit, clampReport.ReturnedIssues)
	assert.True(t, clampReport.Truncated)
	assert.Equal(t, service.MaxWikiLintLimit, clampReport.NextOffset)

	// 4. Offset past the end returns an empty slice and Truncated=false.
	wEnd := httptest.NewRecorder()
	router.ServeHTTP(wEnd, httptest.NewRequest(
		http.MethodGet, fmt.Sprintf("/api/v1/knowledgebase/kb1/wiki/lint?limit=50&offset=%d", fullReport.TotalIssues+10), nil,
	))
	require.Equal(t, http.StatusOK, wEnd.Code)
	var endReport service.WikiLintReport
	require.NoError(t, json.Unmarshal(wEnd.Body.Bytes(), &endReport))
	assert.Empty(t, endReport.Issues)
	assert.Equal(t, 0, endReport.ReturnedIssues)
	assert.False(t, endReport.Truncated)
	assert.Equal(t, 0, endReport.NextOffset)
	assert.Equal(t, fullReport.TotalIssues, endReport.TotalIssues)
}

func TestWikiLintRunOperationDispatchGQ24(t *testing.T) {
	wikiSvc, kbSvc := newSyntheticLargeWikiPages(5000)
	router := newWikiLintTestRouter(wikiSvc, kbSvc)

	dispatcher := operations.NewHandlerDispatcher()
	dispatcher.Bind(router)

	op, ok := operations.Builtin().Get("wiki.lint")
	require.True(t, ok)

	call, err := op.Build(map[string]json.RawMessage{
		"knowledge_base_id": json.RawMessage(`"kb1"`),
	})
	require.NoError(t, err)

	identity := operations.Identity{
		UserID:   "u1",
		TenantID: 7,
		Agent:    types.AuditAgentAction{AgentID: types.BuiltinWeKnoraAssistantID, Operation: "wiki.lint"},
	}

	resp, err := dispatcher.Dispatch(context.Background(), identity, call)
	require.NoError(t, err, "paginated wiki.lint must not trigger ErrResponseTooLarge")
	require.Equal(t, http.StatusOK, resp.Status)
	require.Less(t, len(resp.Body), 2<<20)

	projected, err := op.Project(resp.Body)
	require.NoError(t, err)
	issues, ok := projected.Data.([]any)
	require.True(t, ok)
	assert.Len(t, issues, service.DefaultWikiLintLimit)
	assert.Equal(t, json.Number(strconv.Itoa(service.DefaultWikiLintLimit)), projected.Meta["returned_issues"])
	assert.Equal(t, true, projected.Meta["truncated"])
	assert.Equal(t, json.Number(strconv.Itoa(service.DefaultWikiLintLimit)), projected.Meta["next_offset"])
	assert.Equal(t, json.Number("5000"), projected.Meta["orphan_page"])
	assert.Equal(t, json.Number("5000"), projected.Meta["empty_content"])

	// Follow up with page 2 using next_offset and explicit limit=100.
	callPage2, err := op.Build(map[string]json.RawMessage{
		"knowledge_base_id": json.RawMessage(`"kb1"`),
		"limit":             json.RawMessage(`100`),
		"offset":            json.RawMessage(`50`),
	})
	require.NoError(t, err)

	resp2, err := dispatcher.Dispatch(context.Background(), identity, callPage2)
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, resp2.Status)
	projected2, err := op.Project(resp2.Body)
	require.NoError(t, err)
	issues2, ok := projected2.Data.([]any)
	require.True(t, ok)
	assert.Len(t, issues2, 100)
	assert.Equal(t, json.Number("150"), projected2.Meta["next_offset"])
}
