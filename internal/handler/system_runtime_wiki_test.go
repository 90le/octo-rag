package handler

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/alicebob/miniredis/v2"
	"github.com/gin-gonic/gin"
	"github.com/hibiken/asynq"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

type stubWikiRecoverEnqueuer struct {
	tasks []*asynq.Task
}

func (s *stubWikiRecoverEnqueuer) Enqueue(task *asynq.Task, _ ...asynq.Option) (*asynq.TaskInfo, error) {
	s.tasks = append(s.tasks, task)
	return &asynq.TaskInfo{ID: "enqueued"}, nil
}

func TestRuntimeWikiBacklogAndRecoverStalled(t *testing.T) {
	gin.SetMode(gin.TestMode)
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	require.NoError(t, err)
	require.NoError(t, db.Exec(`CREATE TABLE knowledge_bases (
		im_visibility TEXT NOT NULL DEFAULT 'restricted',
		is_temporary BOOLEAN NOT NULL DEFAULT FALSE,
		id TEXT PRIMARY KEY, tenant_id INTEGER, name TEXT, deleted_at DATETIME)`).Error)
	require.NoError(t, db.Exec(`CREATE TABLE task_pending_ops (
		id INTEGER PRIMARY KEY AUTOINCREMENT, tenant_id INTEGER, task_type TEXT, scope TEXT,
		scope_id TEXT, op TEXT, dedup_key TEXT, payload TEXT, fail_count INTEGER DEFAULT 0,
		enqueued_at DATETIME, claimed_at DATETIME, claim_epoch INTEGER NOT NULL DEFAULT 0)`).Error)

	require.NoError(t, db.Exec(`INSERT INTO knowledge_bases (id, tenant_id, name) VALUES ('kb-1', 100, 'Case `+
		`KB')`).Error)
	claimedAt := time.Now().Add(-5 * time.Minute)
	require.NoError(t, db.Create(&types.TaskPendingOp{
		TenantID: 100, TaskType: types.TypeWikiIngest, Scope: types.TaskScopeKnowledgeBase,
		ScopeID: "kb-1", Op: "ingest", DedupKey: "doc-1", Payload: []byte(`{"op":"ingest","knowledge_id":"doc-1"}`),
		EnqueuedAt: claimedAt, ClaimedAt: &claimedAt,
	}).Error)
	require.NoError(t, db.Create(&types.TaskPendingOp{
		TenantID: 100, TaskType: types.TypeWikiIngest, Scope: types.TaskScopeKnowledgeBase,
		ScopeID: "kb-1", Op: "ingest", DedupKey: "doc-2", Payload: []byte(`{"op":"ingest","knowledge_id":"doc-2"}`),
		EnqueuedAt: time.Now(),
	}).Error)

	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { _ = rdb.Close() })

	enqueuer := &stubWikiRecoverEnqueuer{}
	h := &SystemHandler{taskInspector: runtimeTestInspector{}}
	h.SetRuntimeWikiDeps(db, rdb, enqueuer)

	// Before recovery: 2 total, 1 stalled (no live inflight slot), 1 queued.
	backlog := h.runtimeWikiBacklog(context.Background())
	require.NotNil(t, backlog)
	require.Equal(t, int64(2), backlog.Total)
	require.Equal(t, int64(1), backlog.Stalled)
	require.Equal(t, int64(1), backlog.Queued)
	require.Equal(t, int64(0), backlog.Running)
	require.Len(t, backlog.KnowledgeBases, 1)
	require.Equal(t, "Case KB", backlog.KnowledgeBases[0].KBName)

	raw, err := json.Marshal(RuntimeQueuesResponse{WikiBacklog: backlog, WorkersError: true})
	require.NoError(t, err)
	require.Contains(t, string(raw), `"wiki_backlog":`)
	require.Contains(t, string(raw), `"workers_error":true`)

	// Recover stalled claims via HTTP handler.
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodPost, "/api/v1/system/admin/runtime/wiki/recover", nil)
	h.RecoverRuntimeWikiStalled(c)
	require.Equal(t, http.StatusOK, rec.Code)

	var body struct {
		Success      bool  `json:"success"`
		ReleasedOps  int64 `json:"released_ops"`
		TriggeredKBs int   `json:"triggered_kbs"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body))
	require.True(t, body.Success)
	require.Equal(t, int64(1), body.ReleasedOps)
	require.Equal(t, 1, body.TriggeredKBs)
	require.Len(t, enqueuer.tasks, 1)

	// After recovery: 0 stalled, 2 queued.
	after := h.runtimeWikiBacklog(context.Background())
	require.Equal(t, int64(0), after.Stalled)
	require.Equal(t, int64(2), after.Queued)
}
