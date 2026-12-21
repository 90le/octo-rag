package octobusiness

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

func TestOperationsAuditRoundRobinAndScopeErrors(t *testing.T) {
	s := testService(t)
	seedOpsScopes(t, s)
	now := time.Now().UTC()
	queued := make([]qualityReview, 0, 410)
	for i := 0; i < 401; i++ {
		queued = append(queued, qualityReview{TenantID: 1, ChannelID: "c", State: "queued", MessageID: fmt.Sprintf("old-%04d", i), UpdatedAt: now.Add(-time.Hour)})
	}
	for _, tenant := range []uint64{2, 3} {
		queued = append(queued, qualityReview{TenantID: tenant, ChannelID: "c", State: "queued", MessageID: "new", UpdatedAt: now})
	}
	require.NoError(t, s.db.CreateInBatches(queued, 40).Error)
	require.NoError(t, s.db.Create(&qualitySettings{TenantID: 1, PerRun: 2, DailyLimit: 2}).Error)
	require.NoError(t, s.db.Create(&qualitySettings{TenantID: 3, PerRun: 1, DailyLimit: 1}).Error)
	require.NoError(t, s.db.Create(&qualityAttempt{TenantID: 3, ID: "budget", StartedAt: now}).Error)
	pending, err := s.pendingQualityReviews(t.Context(), now, 0)
	require.NoError(t, err)
	require.Len(t, pending, 3)
	require.EqualValues(t, 1, pending[0].TenantID)
	require.EqualValues(t, 2, pending[1].TenantID)
	require.Equal(t, "old-0001", pending[2].MessageID)
	pending, err = s.pendingQualityReviews(t.Context(), now, 2)
	require.NoError(t, err)
	require.Len(t, pending, 1)
	require.EqualValues(t, 2, pending[0].TenantID)
	require.NoError(t, s.db.Exec("DROP TABLE octo_scopes").Error)
	require.Error(t, s.scheduleQualityCandidates(qualityWorkerContext(t.Context(), 1), qualityDefaults(1), now))
}

func auditIssue(id string) Issue {
	return Issue{ID: id, TenantID: 1, ChannelID: "c", KnowledgeBaseID: "kb-a", Status: "open", Kind: "bug", MessageID: id, Attachments: types.JSON("[]"), IdempotencyKey: id}
}

func TestOperationsAuditHintAndWorkbenchBeyondOldCaps(t *testing.T) {
	s := testService(t)
	ctx := consoleTestContext()
	seedOpsScopes(t, s)
	seedWorkbenchHealth(t, s)
	issues := make([]Issue, 0, 1005)
	for i := 0; i < 1005; i++ {
		item := auditIssue(fmt.Sprintf("issue-%04d", i))
		item.CreatedAt = time.Now().UTC().Add(-time.Duration(i) * time.Minute)
		issues = append(issues, item)
	}
	require.NoError(t, s.db.CreateInBatches(issues, 25).Error)
	require.NoError(t, s.db.Create(&manualReply{ID: "unknown", TenantID: 1, IssueID: issues[1004].ID, Status: "uncertain"}).Error)
	late, err := s.ListIssues(ctx, IssueFilter{Hint: "blocked", PageSize: 1})
	require.NoError(t, err)
	require.EqualValues(t, 1, late.Total)
	require.Len(t, late.Items, 1)
	require.Equal(t, issues[1004].ID, late.Items[0].ID)
	page, err := s.ListIssues(ctx, IssueFilter{Hint: "unassigned", Page: 6, PageSize: 200})
	require.NoError(t, err)
	require.EqualValues(t, 1004, page.Total)
	require.Len(t, page.Items, 4)
	require.EqualValues(t, 1005, page.Counts["open"])
	require.NoError(t, s.db.Create(&ReportRunDelivery{ID: "stale", TenantID: 1, RunID: "run", Status: "sending", UpdatedAt: time.Now().UTC().Add(-time.Hour)}).Error)
	summary, err := s.workbenchSummary(ctx, "", qualityFilterV3{IncludeDM: true})
	require.NoError(t, err)
	require.Equal(t, 1005, summary.OpenIssues)
	require.Equal(t, 2, summary.Alerts.UncertainDeliveries)
	require.Equal(t, "report-uncertain", summary.ActionStream[0].ID)
	require.Len(t, summary.ActionStream, 30)
	require.NoError(t, s.db.Exec("DROP TABLE octo_report_run_deliveries").Error)
	_, err = s.workbenchSummary(ctx, "", qualityFilterV3{})
	require.Error(t, err)
	require.NoError(t, s.db.Exec("DROP TABLE octo_issue_replies").Error)
	_, err = s.ListIssues(ctx, IssueFilter{})
	require.Error(t, err)
}

func TestOperationsAuditStrictHintsUseOnePublicationBatch(t *testing.T) {
	s := testService(t)
	ctx := consoleTestContext()
	require.NoError(t, s.db.Exec(`CREATE TABLE knowledges(id TEXT PRIMARY KEY,tenant_id INTEGER,knowledge_base_id TEXT,channel TEXT,
		enable_status TEXT,parse_status TEXT,processed_at DATETIME,metadata TEXT,deleted_at DATETIME);
		INSERT INTO knowledges VALUES ('d',1,'kb-a','local_folder','enabled','completed',CURRENT_TIMESTAMP,
		'{"datasource_id":"ds","external_id":"source","source_version":"v2","source_path":"plan"}',NULL)`).Error)
	for index, ver := range []string{"v2", "v1", "v2", "v1"} {
		item := auditIssue(fmt.Sprintf("strict-%d", index))
		require.NoError(t, s.db.Create(&item).Error)
		record := remediationRecord{
			TenantID: 1, IssueID: item.ID, Revision: 1, VerificationMode: "strict",
			Plan: remediationPlan{WaitForUpdate: true, Source: &repairSource{DataSource: "ds", ExternalID: "source", Version: ver}},
		}
		require.NoError(t, s.db.Create(&record).Error)
	}
	docQueries := 0
	require.NoError(t, s.db.Callback().Query().Before("gorm:query").Register("audit:documents", func(tx *gorm.DB) {
		if tx.Statement.Table == "knowledges" {
			docQueries++
		}
	}))
	all, err := s.ListIssues(ctx, IssueFilter{})
	require.NoError(t, err)
	require.Equal(t, 1, docQueries)
	require.Len(t, all.Items, 4)
	for _, hint := range []string{"blocked", "verify"} {
		page, err := s.ListIssues(ctx, IssueFilter{Hint: hint})
		require.NoError(t, err)
		require.EqualValues(t, 2, page.Total)
		for _, item := range page.Items {
			require.Equal(t, hint, item.DerivedHint)
		}
	}
	require.NoError(t, s.db.Exec("UPDATE knowledges SET enable_status='disabled'").Error)
	blocked, err := s.ListIssues(ctx, IssueFilter{Hint: "blocked"})
	require.NoError(t, err)
	require.EqualValues(t, 4, blocked.Total)
}

func TestOperationsAuditReportPageAndReadFailure(t *testing.T) {
	s := testService(t)
	var runs []ReportRun
	now := time.Now().UTC()
	for i := 0; i < 102; i++ {
		runs = append(runs, ReportRun{TenantID: 1, ID: fmt.Sprintf("r-%03d", i), ScheduleID: "adhoc", DueAt: now.Add(time.Duration(i) * time.Minute), Status: "sent", Snapshot: "hidden"})
	}
	require.NoError(t, s.db.CreateInBatches(runs, 25).Error)
	request := func(query string, status int) []ReportRunViewV3 {
		t.Helper()
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		ctx := types.WithCaller(t.Context(), types.Caller{TenantID: 1, UserID: "admin", Role: types.TenantRoleAdmin})
		c.Request = httptest.NewRequest(http.MethodGet, "/report-runs"+query, nil).WithContext(ctx)
		NewHandler(s, nil, nil).ListAllReportRuns(c)
		require.Equal(t, status, rec.Code, rec.Body.String())
		require.NotContains(t, rec.Body.String(), "hidden")
		if status != 200 {
			return nil
		}
		var result struct {
			Total int
			Data  []ReportRunViewV3
		}
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &result))
		require.Equal(t, 102, result.Total)
		return result.Data
	}
	require.Len(t, request("", 200), 100)
	page := request("?page=2&page_size=100", 200)
	require.Len(t, page, 2)
	require.Equal(t, "r-001", page[0].ID)
	request("?offset=-1", 400)
	request("?limit=201", 400)
	require.NoError(t, s.db.Exec("DROP TABLE octo_report_run_deliveries").Error)
	request("?limit=1", 500)
}

func TestOperationsAuditInheritedReadCounts(t *testing.T) {
	s := testService(t)
	seedV3ScopesAndInbox(t, s)
	require.NoError(t, s.db.Exec(`CREATE TABLE im_channels(id TEXT,name TEXT,credentials TEXT,tenant_id INTEGER,platform TEXT,deleted_at DATETIME);
		INSERT INTO im_channels VALUES('ch','test','{"account_id":"bot"}',1,'octo',NULL);
		INSERT INTO octo_scopes(id,tenant_id,account_id,group_id,subarea_id,display_name,inherit_parent,created_at,updated_at) VALUES
		('child',1,'bot','g1','t','child',TRUE,CURRENT_TIMESTAMP,CURRENT_TIMESTAMP);
		INSERT INTO octo_scope_bindings(tenant_id,scope_id,knowledge_base_id,created_at) VALUES
		(1,'child','kb-a',CURRENT_TIMESTAMP),(1,'child','kb-b',CURRENT_TIMESTAMP),(1,'child','kb-other',CURRENT_TIMESTAMP)`).Error)
	result, err := s.fallbackBotDeliveryTargets(t.Context(), 1, "ch")
	require.NoError(t, err)
	require.Len(t, result.Groups, 2)
	require.Equal(t, 1, result.Groups[0].BoundKBCount)
	require.Equal(t, 2, result.Groups[1].BoundKBCount)
	require.NoError(t, s.db.Exec("UPDATE knowledge_bases SET deleted_at=CURRENT_TIMESTAMP WHERE id='kb-b'").Error)
	result, err = s.fallbackBotDeliveryTargets(t.Context(), 1, "ch")
	require.NoError(t, err)
	require.Equal(t, 1, result.Groups[1].BoundKBCount)
}

func TestOperationsAuditEffectiveReportStatusBeforePagination(t *testing.T) {
	s := testService(t)
	now := time.Now().UTC()
	for i, st := range []string{"pending", "pending", "uncertain", "sent", "failed"} {
		id := fmt.Sprintf("run%d", i)
		schedule := "a"
		if i == 2 {
			schedule = "b"
		}
		require.NoError(t, s.db.Create(&ReportRun{ID: id, TenantID: 1, DueAt: now.Add(-time.Duration(i) * time.Minute), ScheduleID: schedule, Status: st}).Error)
	}
	for i, run := range []string{"run0", "run1", "run3"} {
		touched := now.Add(-time.Hour)
		tenant := uint64(1)
		if i == 1 {
			touched = now
		}
		if i == 2 {
			tenant = 2
		}
		require.NoError(t, s.db.Create(&ReportRunDelivery{ID: "d" + run, TenantID: tenant, RunID: run, IdempotencyKey: run, Status: "sending", UpdatedAt: touched}).Error)
	}
	for _, tc := range []struct {
		status, schedule string
		offset, total    int
		id               string
	}{
		{"uncertain", "", 0, 2, "run0"},
		{"uncertain", "", 1, 2, "run2"},
		{"uncertain", "a", 0, 1, "run0"},
		{"pending", "", 0, 1, "run1"},
		{"pending", "", 1, 1, ""},
		{"sent", "", 0, 1, "run3"},
	} {
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		ctx := types.WithCaller(t.Context(), types.Caller{TenantID: 1, UserID: "admin", Role: types.TenantRoleAdmin})
		c.Request = httptest.NewRequest(http.MethodGet, fmt.Sprintf("/report-runs?limit=1&offset=%d&status=%s&schedule_id=%s", tc.offset, tc.status, tc.schedule), nil).WithContext(ctx)
		NewHandler(s, nil, nil).ListAllReportRuns(c)
		require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
		var payload struct {
			Total, Offset, Limit int
			Attention            int `json:"attention_total"`
			Data                 []ReportRunViewV3
		}
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &payload))
		require.Equal(t, tc.offset, payload.Offset)
		require.Equal(t, 1, payload.Limit)
		require.Equal(t, tc.total, payload.Total)
		require.Equal(t, 4, payload.Attention)
		if tc.id == "" {
			require.Empty(t, payload.Data)
			continue
		}
		require.Len(t, payload.Data, 1)
		require.Equal(t, tc.id, payload.Data[0].ID)
		require.Equal(t, tc.status, payload.Data[0].Status)
		if tc.id == "run0" {
			require.Equal(t, "uncertain", payload.Data[0].Deliveries[0].Status)
		}
	}
	var row ReportRunDelivery
	require.NoError(t, s.db.Where("id=?", "drun0").Take(&row).Error)
	require.Equal(t, "sending", row.Status)
}

func TestOperationsAuditDiscoveryAdvancesOnActualRuns(t *testing.T) {
	s := testService(t)
	settings := make([]qualitySettings, 201)
	for i := range settings {
		settings[i] = qualityDefaults(uint64(i + 1))
		settings[i].Enabled = true
	}
	require.NoError(t, s.db.CreateInBatches(settings, 50).Error)
	start := time.Date(2026, 1, 1, 1, 0, 0, 0, time.UTC)
	var visited []uint64
	record := func(_ context.Context, setting qualitySettings, _ time.Time) error {
		visited = append(visited, setting.TenantID)
		return nil
	}
	for _, step := range []int{0, 3, 9} {
		// Skipped cron ticks would always select the same page using Unix minutes.
		require.NoError(t, s.discoverQualityReviews(t.Context(), start.Add(time.Duration(step)*time.Minute), record))
	}
	require.Len(t, visited, 201)
	for i, tenant := range visited {
		require.EqualValues(t, i+1, tenant)
	}
	require.NoError(t, s.discoverQualityReviews(t.Context(), start.Add(12*time.Minute), record))
	require.EqualValues(t, 1, visited[201])
}

func TestOperationsAuditSlowDiscoveryDoesNotStarveQueuedTenant(t *testing.T) {
	s := testService(t)
	seedOpsScopes(t, s)
	one := qualityDefaults(1)
	one.Enabled = true
	two := qualityDefaults(2)
	two.ModelID = "stub"
	require.NoError(t, s.db.Create(&[]qualitySettings{one, two}).Error)
	require.NoError(t, s.db.Exec(`INSERT INTO octo_message_inbox (tenant_id,channel_id,message_id,input,authority,reply,state,created_at)
		VALUES (2,'c','m','{"MessageType":"text","ChatType":"direct","UserID":"u","Content":"How?"}',
		'{"KnowledgeBaseIDs":["kb-other"]}','No pricing details','delivered',CURRENT_TIMESTAMP)`).Error)
	require.NoError(t, s.db.Create(&qualityReview{TenantID: 2, ChannelID: "c", MessageID: "m", LibraryID: "kb-other", State: "queued"}).Error)
	require.NoError(t, s.db.Callback().Query().Before("gorm:query").Register("audit:slow_discovery", func(tx *gorm.DB) {
		if tx.Statement.Table == "octo_scopes" {
			<-tx.Statement.Context.Done()
			_ = tx.AddError(tx.Statement.Context.Err())
		}
	}))
	ctx, stop := context.WithTimeout(t.Context(), 4*time.Second)
	defer stop()
	models := stubQualityModelResolver{model: stubQualityChat{reply: `{"category":"missing","topic":"Price","title":"Price","reason":"Missing pricing","suggestion":"Add the pricing details","confidence":"high","issue_kind":"missing","root_cause":"material","evidence":[{"ref":"A1","quote":"No pricing details"}]}`}}
	require.ErrorIs(t, s.runQualityReviews(ctx, models), context.DeadlineExceeded)
	require.NoError(t, ctx.Err())
	var row qualityReview
	require.NoError(t, s.db.Where("tenant_id = ?", 2).Take(&row).Error)
	require.Equal(t, 1, row.AttemptCount)
	require.Equal(t, "done", row.State)
}
