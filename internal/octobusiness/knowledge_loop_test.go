package octobusiness

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http/httptest"
	"testing"

	"github.com/Tencent/WeKnora/internal/application/repository/retriever/sqlite"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestQualityConversionPreservesInboxAuthority(t *testing.T) {
	s := testService(t)
	seedV3ScopesAndInbox(t, s)
	ctx := consoleTestContext()
	in := convertQualityInput{ChannelID: "ch-1", KnowledgeBaseID: "kb-a", Title: "sample", Kind: "missing"}
	in.IsDirect = true
	_, err := s.convertQualityToIssue(ctx, "msg-group-1", in)
	require.ErrorIs(t, err, ErrDenied)
	in.IsDirect = false
	in.ScopeID = "scope-g1"
	_, err = s.convertQualityToIssue(ctx, "msg-dm-1", in)
	require.ErrorIs(t, err, ErrDenied)
	for _, kb := range []string{"kb-b", "kb-other", "unknown"} {
		in.KnowledgeBaseID = kb
		_, err = s.convertQualityToIssue(ctx, "msg-group-1", in)
		require.ErrorIs(t, err, ErrDenied)
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		respond(c, nil, err)
		require.Equal(t, 403, w.Code)
		require.JSONEq(t, `{"success":false,"error":"operation is not authorized in this conversation: `+
			`select a knowledge base authorized for the original message"}`, w.Body.String())
	}
	queue, err := s.ListIssues(ctx, IssueFilter{})
	require.NoError(t, err)
	require.Zero(t, queue.Total)
}

// Use the console handlers and real SQLite index. File synchronization is
// represented by its persisted publication states. QA and IM stay in process.
func TestKnowledgeOperationsLoop(t *testing.T) {
	s := testService(t)
	seedV3ScopesAndInbox(t, s)
	qa := &fixtureRepairQA{t: t}
	h := NewHandler(s, qa, nil)
	router := gin.New()
	router.GET("/quality", h.QualityReview)
	router.POST("/quality/:id/convert-issue", h.ConvertQualityToIssue)
	router.PATCH("/issues/:id", h.UpdateIssue)
	router.PUT("/issues/:id/remediation", h.IssueRemediation)
	router.POST("/issues/:id/retest", h.RetestIssue)
	router.POST("/issues/:id/retests/:run/review", h.ReviewIssueRetest)
	router.POST("/issues/:id/replies", h.PreviewIssueReply)
	router.POST("/issues/:id/replies/:reply/send", h.SendIssueReply)
	ctx := types.WithCaller(context.Background(), types.Caller{
		TenantID: 1, UserID: "operator", Role: types.TenantRoleAdmin,
	})
	call := func(method, path string, in any, code int, out any) {
		t.Helper()
		body, err := json.Marshal(in)
		require.NoError(t, err)
		w := httptest.NewRecorder()
		router.ServeHTTP(w, httptest.NewRequest(method, path, bytes.NewReader(body)).WithContext(ctx))
		require.Equal(t, code, w.Code, "%s %s: %s", method, path, w.Body.String())
		if out != nil {
			var reply struct {
				Data json.RawMessage `json:"data"`
			}
			require.NoError(t, json.Unmarshal(w.Body.Bytes(), &reply))
			require.NoError(t, json.Unmarshal(reply.Data, out))
		}
	}
	var page qualityPage
	call("GET", "/quality", nil, 200, &page)
	require.Equal(t, 3, page.Total)
	queue, err := s.ListIssues(consoleTestContext(), IssueFilter{})
	require.NoError(t, err)
	require.Zero(t, queue.Total, "quality attention alone must not create issues")

	in := convertQualityInput{ChannelID: "ch-1", KnowledgeBaseID: "kb-a", Title: "sample", Kind: "missing"}
	var issue Issue
	require.NoError(t, s.db.Exec(`INSERT INTO octo_quality_reviews
		(tenant_id,channel_id,scope_id,message_id,library_id,state,suggestion,finding,updated_at)
		VALUES (1,'ch-1','','msg-dm-1','kb-a','done','process','{"root_cause":"permission"}',CURRENT_TIMESTAMP)`).Error)
	call("POST", "/quality/msg-dm-1/convert-issue", in, 200, &issue)
	require.Equal(t, "suggestion", issue.Kind)
	require.Equal(t, "dm:u2", issue.ScopeID)
	call("POST", "/quality/msg-fail-1/convert-issue", in, 200, &issue)
	require.Equal(t, "bug", issue.Kind)
	call("POST", "/quality/msg-group-1/convert-issue", in, 200, &issue)
	require.Equal(t, "missing", issue.Kind)
	path := "/issues/" + issue.ID
	owner, name := "maintainer", "Editor"
	call("PATCH", path, IssueUpdate{Status: "inprogress", OwnerUID: &owner, OwnerName: &name}, 200, &issue)
	require.Equal(t, owner, issue.OwnerUID)
	require.Equal(t, "inprogress", issue.Status)

	require.NoError(t, s.db.Exec(`CREATE TABLE custom_agents (id TEXT,tenant_id INTEGER,config TEXT,deleted_at DATETIME);
        CREATE TABLE im_channels (id TEXT,tenant_id INTEGER,agent_id TEXT,enabled BOOLEAN,platform TEXT,
            credentials TEXT,deleted_at DATETIME);
        INSERT INTO custom_agents VALUES ('agent',1,'{"agent_mode":"smart-reasoning"}',NULL);
        INSERT INTO im_channels VALUES ('ch-1',1,'agent',TRUE,'octo','{"account_id":"bot"}',NULL);
        CREATE TABLE chunks (id TEXT PRIMARY KEY,chunk_type TEXT,is_enabled BOOLEAN);
        CREATE TABLE knowledges (id TEXT PRIMARY KEY,tenant_id INTEGER,knowledge_base_id TEXT,channel TEXT,
            enable_status TEXT,parse_status TEXT,processed_at DATETIME,metadata TEXT,deleted_at DATETIME);
        INSERT INTO knowledges VALUES ('published',1,'kb-a','local_folder','enabled','completed',CURRENT_TIMESTAMP,
            '{"datasource_id":"folder","external_id":"file","source_version":"v1","source_path":"rates.xlsx"}',
            NULL)`).Error)
	plan := remediationInput{
		Cause: "material", Acceptance: "cite the revised guide", Paraphrase: "Eligibility?",
		Counterexample: "Outside the pilot?", DocumentID: "published", WaitForUpdate: true,
	}
	var view remediationView
	call("PUT", path+"/remediation", plan, 200, &view)
	require.Equal(t, "waiting", view.State)
	status := IssueUpdate{Status: "resolved"}
	call("PATCH", path, status, 409, nil)
	index := sqlite.NewSQLiteRetrieveEngineRepository(s.db)
	chunk := &types.IndexInfo{
		SourceID: "source", SourceType: types.ChunkSourceType, ChunkID: "chunk", KnowledgeBaseID: "kb-a",
		KnowledgeID: "published", IsEnabled: true, Content: "oldanswer",
	}
	save := func() {
		t.Helper()
		require.NoError(t, index.Save(ctx, chunk, nil))
	}
	save()
	require.NoError(t, s.db.Exec(`UPDATE knowledges SET processed_at=NULL,
		metadata=json_set(metadata,'$.source_version','v2')`).Error)
	retest := map[string]any{"scenario": "original", "revision": view.Revision}
	call("POST", path+"/retest", retest, 409, nil)
	require.Empty(t, qa.seen)
	chunk.Content = "newanswer"
	save()
	var fts bool
	require.NoError(t, s.db.Raw("SELECT sqlite_compileoption_used('ENABLE_FTS5')").Scan(&fts).Error)
	if fts {
		for query, want := range map[string]int{"oldanswer": 0, "newanswer": 1} {
			hits, err := index.Retrieve(ctx, types.RetrieveParams{
				Query: query, KnowledgeBaseIDs: []string{"kb-a"}, TopK: 2, RetrieverType: types.KeywordsRetrieverType,
			})
			require.NoError(t, err)
			require.Len(t, hits, 1)
			require.Len(t, hits[0].Results, want)
		}
	} else {
		t.Log("build with sqlite_fts5 for keyword assertions")
	}
	require.NoError(t, s.db.Exec("UPDATE knowledges SET processed_at=CURRENT_TIMESTAMP").Error)
	for _, scenario := range []string{"original", "paraphrase", "counterexample"} {
		retest["scenario"] = scenario
		var run issueRetest
		call("POST", path+"/retest", retest, 200, &run)
		call("PATCH", path, status, 409, nil)
		call("POST", path+"/retests/"+run.ID+"/review", retestReview{State: "verified", Note: "checked revision"}, 200, nil)
	}
	call("PATCH", path, status, 200, &issue)
	require.Equal(t, "resolved", issue.Status)
	deliveries := 0
	s.ManualReplyDelivery = func(_ context.Context, target ManualReplyTarget, id, body string) (string, error) {
		require.Equal(t, "scope-g1", target.ScopeID)
		require.Equal(t, "msg-group-1", target.InboxID)
		require.Equal(t, "kb-a", target.LibraryID)
		require.NotEmpty(t, id)
		require.Contains(t, body, "newanswer")
		deliveries++
		return "fixture-receipt", nil
	}
	preview := map[string]string{"target": "question", "body": "newanswer"}
	var reply manualReply
	call("POST", path+"/replies", preview, 200, &reply)
	require.Equal(t, "u1", reply.UserUID)
	require.Equal(t, "101", reply.MessageID)
	send := path + "/replies/" + reply.ID + "/send"
	call("POST", send, nil, 200, &reply)
	require.Equal(t, "sent", reply.Status)
	require.Equal(t, "fixture-receipt", reply.Receipt)
	call("POST", send, nil, 200, nil)
	call("POST", path+"/replies", preview, 200, &reply)
	require.NoError(t, s.db.Exec("DELETE FROM octo_scope_bindings WHERE scope_id='scope-g1'").Error)
	call("POST", path+"/replies/"+reply.ID+"/send", nil, 409, nil)
	call("POST", path+"/replies", preview, 409, nil)
	call("POST", path+"/retest", retest, 409, nil)
	require.Len(t, qa.seen, 3)
	require.Equal(t, 1, deliveries)
}
