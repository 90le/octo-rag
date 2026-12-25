package octointegration

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"

	"github.com/Tencent/WeKnora/internal/agent/executionguard"
	"github.com/Tencent/WeKnora/internal/models/chat"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
)

type employeeSearchStub struct {
	interfaces.SessionService
	extra []*types.SearchResult
}

func (s employeeSearchStub) SearchKnowledge(_ context.Context, kbs, docs []string, _ []types.TagScope, q string, _ *types.KnowledgeSearchOptions) (*types.RetrievalResult, error) {
	if len(kbs) != 1 || kbs[0] != "kb-a" || len(docs) != 0 || q == "" {
		return nil, ErrInvalid
	}
	hits := []*types.SearchResult{
		{ID: "hidden", KnowledgeBaseID: "kb-b", Content: "secret"},
		{ID: "chunk", KnowledgeID: "doc", KnowledgeBaseID: "kb-a", Content: "secret"},
	}
	return &types.RetrievalResult{Results: append(hits, s.extra...)}, nil
}

type employeeModelStub struct {
	interfaces.ModelService
	bot *employeeChatStub
}

func (s employeeModelStub) GetChatModel(_ context.Context, id string) (chat.Chat, error) {
	if id != "model" {
		return nil, ErrInvalid
	}
	return s.bot, nil
}

type (
	employeeChatBase interface{ chat.Chat }
	employeeChatStub struct {
		employeeChatBase
		calls   atomic.Int32
		revoke  func()
		mu      sync.Mutex
		systems []string
		inputs  []string
	}
)

func (s *employeeChatStub) Chat(_ context.Context, msg []chat.Message, _ *chat.ChatOptions) (*types.ChatResponse, error) {
	s.calls.Add(1)
	if len(msg) > 0 {
		s.mu.Lock()
		s.systems = append(s.systems, msg[0].Content)
		if len(msg) == 2 {
			s.inputs = append(s.inputs, msg[1].Content)
		}
		s.mu.Unlock()
	}
	if len(msg) != 2 || strings.Contains(msg[1].Content, "secret") || !strings.Contains(msg[1].Content, "approved") {
		return nil, ErrInvalid
	}
	if s.revoke != nil {
		s.revoke()
	}
	return &types.ChatResponse{Content: "approved answer", ReasoningContent: "private"}, nil
}

func TestEmployeeExpertModelCallGuardFailsClosedBeforeModelResolution(t *testing.T) {
	denied := errors.New("task model authority lost")
	ctx := executionguard.WithModelCallGuard(t.Context(), func(context.Context) error {
		return denied
	})
	call := &employeeCall{}
	answer, err := call.generate(ctx, "model", "research", "how?", "approved material", nil)
	require.ErrorIs(t, err, denied)
	require.Empty(t, answer)
}

func TestEmployeeExpertExecution(t *testing.T) {
	s, r, d := newInternalExpertFixture(t)
	db := s.db
	ddl, err := os.ReadFile("../../migrations/sqlite/000093_octo_employee_expert_tasks.up.sql")
	require.NoError(t, err)
	require.NoError(t, db.Exec(string(ddl)).Error)
	require.NoError(t, db.AutoMigrate(&types.TenantAPIKey{}))
	require.NoError(t, db.Exec(`
 CREATE TABLE tenants(id INTEGER PRIMARY KEY,status TEXT,api_principal_config BLOB,deleted_at DATETIME);
 CREATE TABLE knowledges(id TEXT PRIMARY KEY,tenant_id INTEGER,knowledge_base_id TEXT,title TEXT,enable_status TEXT,deleted_at DATETIME);
 CREATE TABLE chunks(id TEXT PRIMARY KEY,tenant_id INTEGER,knowledge_base_id TEXT,knowledge_id TEXT,content TEXT,is_enabled BOOLEAN,deleted_at DATETIME);
 INSERT INTO knowledges VALUES('doc',1,'kb-a','Manual','enabled',NULL);
 INSERT INTO knowledges VALUES('other',1,'kb-a','Manual','enabled',NULL);
 INSERT INTO chunks VALUES('chunk',1,'kb-a','doc','approved',true,NULL);
 INSERT INTO chunks VALUES('second',1,'kb-a','doc','second passage',true,NULL);
 INSERT INTO chunks VALUES('third',1,'kb-a','other','another document',true,NULL);
 `).Error)
	require.NoError(t, db.Create(&types.Model{ID: "model", TenantID: 1, Type: types.ModelTypeKnowledgeQA, Status: types.ModelStatusActive}).Error)
	var a types.CustomAgent
	require.NoError(t, db.Where("id=?", "agent-a").Take(&a).Error)
	a.Config.ModelID = "model"
	require.NoError(t, db.Save(&a).Error)
	v := publishInternalExpertFixture(t, r, d)
	lead := types.CustomAgent{ID: "lead", Name: "Lead", CreatedBy: "admin", TenantID: 1, Config: a.Config}
	require.NoError(t, db.Create(&lead).Error)
	admin := types.Caller{UserID: "admin", TenantID: 1, Role: types.TenantRoleAdmin}
	team, err := s.writeTeam(types.WithCaller(t.Context(), admin), admin, teamDraft{Shared: true, Name: "shared", LeadAgentID: lead.ID, Config: &types.CollaborationConfig{
		Mode: "required", MaxConcurrency: 2, Members: []types.CollaborationMember{{AgentID: a.ID, Name: "research", Role: "research"}, {AgentID: a.ID, Name: "review", Role: "review"}},
	}}, "save")
	require.NoError(t, err)
	app := types.TenantAPIKey{ID: 5, TenantID: &admin.TenantID, KeyHash: "digest", KnowledgeBaseIDs: types.StringArray{"kb-a"}, Capabilities: types.StringArray{"retrieve"}}
	require.NoError(t, db.Create(&app).Error)
	grants := []types.EmployeeExpertGrant{
		{Kind: "expert", ID: v.ID, Revision: v.Revision, Invoke: true, Query: true, Download: true, DailyLimit: 1},
		{Kind: "team", ID: team.ID, Revision: team.Revision, Invoke: true, Query: true, Download: true, DailyLimit: 1},
	}
	bind := func() {
		cfg := types.APIPrincipalConfig{Mode: types.APIPrincipalModeSignedToken, EmployeeAccess: map[uint64][]types.EmployeeRetrievalBinding{5: {{UserID: "member", Subject: "alice", KnowledgeBaseIDs: []string{"kb-a"}, ExpertGrants: grants}}}}
		require.NoError(t, db.Exec("INSERT OR REPLACE INTO tenants(id,status,api_principal_config) VALUES(1,'active',?)", &cfg).Error)
	}
	bind()
	bot := &employeeChatStub{}
	search := employeeSearchStub{extra: []*types.SearchResult{
		{ID: "second", KnowledgeID: "doc", KnowledgeBaseID: "kb-a"},
		{ID: "third", KnowledgeID: "other", KnowledgeBaseID: "kb-a"},
	}}
	h := NewHandler(db).WithEmployeeExperts(search, employeeModelStub{bot: bot})
	identity := types.EmployeeExpertIdentity{Subject: "alice", Validate: func(*types.Tenant, *types.TenantAPIKey) bool { return true }}
	scope := types.TenantAPIKeyScope{KeyID: app.ID, KnowledgeBaseIDs: app.KnowledgeBaseIDs, Capabilities: app.Capabilities}
	e := gin.New()
	e.Use(func(c *gin.Context) {
		c.Set(types.EmployeeExpertIdentityKey, identity)
		ctx := types.WithCaller(c.Request.Context(), types.Caller{TenantID: 1, UserID: "member", Role: types.TenantRoleViewer})
		c.Request = c.Request.WithContext(types.WithTenantAPIKeyScope(ctx, scope))
	})
	e.POST("/ask", h.EmployeeExpert("expert"))
	e.POST("/delegate", h.EmployeeExpert("team"))
	e.GET("/tasks/:id", h.EmployeeExpert("query"))
	e.GET("/tasks/:id/artifacts/:artifact_id", h.EmployeeExpert("download"))
	request := func(path string, body any, want int) string {
		t.Helper()
		raw, err := json.Marshal(body)
		require.NoError(t, err)
		method := "POST"
		if body == nil {
			method = "GET"
		}
		w := httptest.NewRecorder()
		e.ServeHTTP(w, httptest.NewRequest(method, path, bytes.NewReader(raw)))
		require.Equal(t, want, w.Code, path+" "+w.Body.String())
		require.NotContains(t, w.Body.String(), "private")
		return w.Body.String()
	}
	q := employeeExpertRequest{ID: v.ID, Revision: v.Revision, Question: "how?", Key: "first"}
	entered, release := make(chan struct{}), make(chan struct{})
	bot.revoke = func() {
		if bot.calls.Load() == 1 {
			close(entered)
			<-release
		}
	}
	body, err := json.Marshal(q)
	require.NoError(t, err)
	done := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		w := httptest.NewRecorder()
		e.ServeHTTP(w, httptest.NewRequest("POST", "/ask", bytes.NewReader(body)))
		done <- w
	}()
	select {
	case <-entered:
	case w := <-done:
		t.Fatalf("execution exited before generation: %d", w.Code)
	case <-time.After(10 * time.Second):
		close(release)
		t.Fatal("generation did not start")
	}
	func() {
		defer close(release)
		require.Contains(t, request("/ask", q, 200), "running")
		other := q
		other.Key = "concurrent"
		request("/ask", other, 429)
	}()
	w := <-done
	bot.revoke = nil
	require.Equal(t, 200, w.Code)
	first := w.Body.String()
	require.Contains(t, first, "approved answer")
	require.Equal(t, first, request("/ask", q, 200))
	require.Equal(t, int32(1), bot.calls.Load())
	var response struct{ Data struct{ ID string } }
	require.NoError(t, json.Unmarshal([]byte(first), &response))
	path := "/tasks/" + response.Data.ID
	file := path + "/artifacts/report"
	require.Equal(t, first, request(path, nil, 200))
	require.Len(t, bot.inputs, 1)
	require.Contains(t, bot.inputs[0], "second passage")
	require.Contains(t, bot.inputs[0], "another document")
	// Three chunks, two document identities with the same display title.
	require.Equal(t, "approved answer\n\n参考资料：《Manual》、《Manual》", request(file, nil, 200))
	require.NoError(t, db.Exec("ALTER TABLE knowledges ADD COLUMN type TEXT DEFAULT 'manual'").Error)
	request(file, nil, 403)
	require.NoError(t, db.Exec("UPDATE knowledges SET type='file'").Error)
	// The second chunk still invalidates the whole report when it changes.
	require.NoError(t, db.Exec("UPDATE chunks SET content='replacement' WHERE id='second'").Error)
	request(path, nil, 403)
	request(file, nil, 403)
	require.NoError(t, db.Exec("UPDATE chunks SET content='second passage' WHERE id='second'").Error)
	scope.KnowledgeBaseIDs = types.StringArray{"kb-b"}
	request(path, nil, 403)
	scope.KnowledgeBaseIDs = app.KnowledgeBaseIDs
	request("/ask", gin.H{"session_id": "other", "id": v.ID, "revision": v.Revision, "question": "how?", "idempotency_key": "first"}, 400)
	q.Question = "different"
	request("/ask", q, 409)
	q.Key = "next"
	request("/ask", q, 429)
	q.Revision++
	request("/ask", q, 403)
	identity.Subject = "bob"
	request(path, nil, 403)
	identity.Subject = "alice"
	scope.KeyID++
	request(file, nil, 403)
	scope.KeyID--
	grants[0].Query = false
	bind()
	receipt := request("/ask", employeeExpertRequest{ID: v.ID, Revision: v.Revision, Question: "how?", Key: "first"}, 200)
	require.Contains(t, receipt, response.Data.ID)
	require.NotContains(t, receipt, "answer")
	require.NotContains(t, receipt, "artifacts")
	request(path, nil, 403)
	request(file, nil, 200)
	grants[0].Download = false
	grants[0].Query = true
	bind()
	request(path, nil, 200)
	request(file, nil, 403)
	q = employeeExpertRequest{ID: team.ID, Revision: team.Revision, Question: "second?", Key: "team"}
	require.Contains(t, request("/delegate", q, 200), "approved answer")
	require.Equal(t, int32(4), bot.calls.Load())
	require.NoError(t, db.Exec("UPDATE octo_team_templates SET shared=false").Error)
	request("/delegate", q, 403)
	require.NoError(t, db.Exec("UPDATE chunks SET is_enabled=false").Error)
	request(path, nil, 403)
	require.NoError(t, db.Exec("UPDATE chunks SET is_enabled=true").Error)
	grants[0].DailyLimit = 2
	bind()
	bot.revoke = func() { require.NoError(t, db.Exec("UPDATE tenant_api_keys SET revoked_at=CURRENT_TIMESTAMP").Error) }
	request("/ask", employeeExpertRequest{ID: v.ID, Revision: v.Revision, Question: "again", Key: "revoke"}, 403)
	request(path, nil, 403)
	var stored []employeeExpertTask
	require.NoError(t, db.Find(&stored).Error)
	require.Len(t, stored, 3)
	for _, row := range stored {
		require.NotContains(t, row.Sealed, "approved")
	}
}

func TestEmployeeExpertAuditSkillsTimeoutAndEarlyDownload(t *testing.T) {
	s, r, d := newInternalExpertFixture(t)
	db := s.db
	rawDB, err := db.DB()
	require.NoError(t, err)
	rawDB.SetMaxOpenConns(1)
	ddl, err := os.ReadFile("../../migrations/sqlite/000093_octo_employee_expert_tasks.up.sql")
	require.NoError(t, err)
	require.NoError(t, db.Exec(string(ddl)).Error)
	require.NoError(t, db.AutoMigrate(&types.TenantAPIKey{}))
	require.NoError(t, db.Exec(`
		CREATE TABLE tenants(id INTEGER PRIMARY KEY,status TEXT,api_principal_config BLOB,deleted_at DATETIME);
		CREATE TABLE knowledges(id TEXT PRIMARY KEY,tenant_id INTEGER,knowledge_base_id TEXT,title TEXT,enable_status TEXT,deleted_at DATETIME);
		CREATE TABLE chunks(id TEXT PRIMARY KEY,tenant_id INTEGER,knowledge_base_id TEXT,knowledge_id TEXT,content TEXT,is_enabled BOOLEAN,deleted_at DATETIME);
		INSERT INTO knowledges VALUES('doc',1,'kb-a','Manual','enabled',NULL);
		INSERT INTO chunks VALUES('chunk',1,'kb-a','doc','approved',true,NULL);
	`).Error)
	require.NoError(t, db.Create(&types.Model{ID: "model", TenantID: 1, Type: types.ModelTypeKnowledgeQA, Status: types.ModelStatusActive}).Error)
	require.NoError(t, db.Exec(`INSERT INTO tenant_skills(id,tenant_id,name,status,enabled,sandbox_config_id,instructions) VALUES ('sk-1',1,'guide','ready',TRUE,'box','使用三段式结论并标明适用版本')`).Error)
	var a types.CustomAgent
	require.NoError(t, db.Where("id=?", "agent-a").Take(&a).Error)
	a.Config.ModelID = "model"
	a.Config.SandboxConfigID = "box"
	a.Config.SkillsSelectionMode = "selected"
	a.Config.SelectedSkills = []string{"guide"}
	require.NoError(t, db.Save(&a).Error)
	v := publishInternalExpertFixture(t, r, d)

	app := types.TenantAPIKey{ID: 6, TenantID: &[]uint64{1}[0], KeyHash: "digest-2", KnowledgeBaseIDs: types.StringArray{"kb-a"}, Capabilities: types.StringArray{"retrieve"}}
	require.NoError(t, db.Create(&app).Error)
	cfg := types.APIPrincipalConfig{
		Mode: types.APIPrincipalModeSignedToken,
		EmployeeAccess: map[uint64][]types.EmployeeRetrievalBinding{
			6: {{
				UserID: "member", Subject: "alice", KnowledgeBaseIDs: []string{"kb-a"},
				ExpertGrants: []types.EmployeeExpertGrant{{Kind: "expert", ID: v.ID, Revision: v.Revision, Invoke: true, Query: true, Download: true, DailyLimit: 3}},
			}},
		},
	}
	require.NoError(t, db.Exec("INSERT OR REPLACE INTO tenants(id,status,api_principal_config) VALUES(1,'active',?)", &cfg).Error)

	bot := &employeeChatStub{}
	h := NewHandler(db).WithEmployeeExperts(employeeSearchStub{}, employeeModelStub{bot: bot})
	identity := types.EmployeeExpertIdentity{Subject: "alice", Validate: func(*types.Tenant, *types.TenantAPIKey) bool { return true }}
	scope := types.TenantAPIKeyScope{KeyID: app.ID, KnowledgeBaseIDs: app.KnowledgeBaseIDs, Capabilities: app.Capabilities}
	router := gin.New()
	router.Use(func(c *gin.Context) {
		c.Set(types.EmployeeExpertIdentityKey, identity)
		ctx := types.WithCaller(c.Request.Context(), types.Caller{TenantID: 1, UserID: "member", Role: types.TenantRoleViewer})
		c.Request = c.Request.WithContext(types.WithTenantAPIKeyScope(ctx, scope))
	})
	router.POST("/ask", h.EmployeeExpert("expert"))
	router.GET("/tasks/:id", h.EmployeeExpert("query"))
	router.GET("/tasks/:id/artifacts/:artifact_id", h.EmployeeExpert("download"))
	srv := httptest.NewServer(router)
	defer srv.Close()

	doReq := func(method, path string, body any, wantCode int) (string, http.Header) {
		t.Helper()
		var reader io.Reader
		if body != nil {
			raw, err := json.Marshal(body)
			require.NoError(t, err)
			reader = bytes.NewReader(raw)
		}
		req, err := http.NewRequestWithContext(t.Context(), method, srv.URL+path, reader)
		require.NoError(t, err)
		req.Header.Set("Content-Type", "application/json")
		resp, err := srv.Client().Do(req)
		require.NoError(t, err)
		defer func() { _ = resp.Body.Close() }()
		payload, err := io.ReadAll(resp.Body)
		require.NoError(t, err)
		require.Equal(t, wantCode, resp.StatusCode, string(payload))
		require.Equal(t, "no-store", resp.Header.Get("Cache-Control"))
		return string(payload), resp.Header
	}

	// 1. Approved prompt-only skill guidance reaches model prompt without touching any sandbox.
	entered, release := make(chan struct{}), make(chan struct{})
	bot.revoke = func() {
		if bot.calls.Load() == 1 {
			close(entered)
			<-release
		}
	}
	askDone := make(chan string, 1)
	go func() {
		body, _ := doReq(http.MethodPost, "/ask", employeeExpertRequest{ID: v.ID, Revision: v.Revision, Question: "confidential question?", Key: "k-skill"}, http.StatusOK)
		askDone <- body
	}()
	<-entered
	bot.mu.Lock()
	require.Contains(t, bot.systems[0], "使用三段式结论并标明适用版本")
	bot.mu.Unlock()

	// 2. Downloading while task is still running returns 409, then 200 once finished.
	replayBody, _ := doReq(http.MethodPost, "/ask", employeeExpertRequest{ID: v.ID, Revision: v.Revision, Question: "confidential question?", Key: "k-skill"}, http.StatusOK)
	var runningResp struct{ Data struct{ ID, Status string } }
	require.NoError(t, json.Unmarshal([]byte(replayBody), &runningResp))
	require.Equal(t, "running", runningResp.Data.Status)
	doReq(http.MethodGet, "/tasks/"+runningResp.Data.ID+"/artifacts/report", nil, http.StatusConflict)
	close(release)
	require.Contains(t, <-askDone, "approved answer")
	bot.revoke = nil
	dlBody, dlHeader := doReq(http.MethodGet, "/tasks/"+runningResp.Data.ID+"/artifacts/report", nil, http.StatusOK)
	require.Contains(t, dlBody, "approved answer")
	require.Equal(t, `attachment; filename="report.md"`, dlHeader.Get("Content-Disposition"))
	require.Equal(t, "nosniff", dlHeader.Get("X-Content-Type-Options"))

	// 3. Stale running task (>100s) transitions to failed on query and rejects download with 409.
	require.NoError(t, db.Exec(`INSERT INTO octo_employee_expert_tasks (id,tenant_id,application,actor,idem,fingerprint,kind,target,revision,day,slot,started,status,sealed)
		VALUES ('stale-task',1,6,?,'idem-stale','fp-stale','expert',?,?,'2026-01-01',2,?,'running','')`,
		relayDigest("alice", "member"), v.ID, v.Revision, time.Now().UTC().Unix()-120).Error)
	queryBody, _ := doReq(http.MethodGet, "/tasks/stale-task", nil, http.StatusOK)
	require.Contains(t, queryBody, `"status":"failed"`)
	doReq(http.MethodGet, "/tasks/stale-task/artifacts/report", nil, http.StatusConflict)

	// 4. Disabling the skill immediately fails closed on new invocations.
	require.NoError(t, db.Exec("UPDATE tenant_skills SET enabled=false WHERE name='guide'").Error)
	doReq(http.MethodPost, "/ask", employeeExpertRequest{ID: v.ID, Revision: v.Revision, Question: "confidential question?", Key: "k-disabled"}, http.StatusForbidden)

	// 5. Verify sanitized structured audit_logs entries without leaking raw prompts/answers/external subject.
	var logs []types.AuditLog
	require.NoError(t, db.Where("tenant_id=? AND scope_type=?", 1, "employee_expert").Find(&logs).Error)
	require.GreaterOrEqual(t, len(logs), 5)
	var actions []string
	for _, entry := range logs {
		actions = append(actions, string(entry.Action))
		raw := string(entry.Details)
		require.NotContains(t, raw, "confidential question")
		require.NotContains(t, raw, "approved answer")
		require.NotContains(t, raw, "alice")
	}
	require.Contains(t, actions, "octo.employee.expert")
	require.Contains(t, actions, "octo.employee.query")
	require.Contains(t, actions, "octo.employee.download")
}
