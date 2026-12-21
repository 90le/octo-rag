package session

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/Tencent/WeKnora/internal/agent/collaboration"
	"github.com/Tencent/WeKnora/internal/application/service"
	"github.com/Tencent/WeKnora/internal/middleware"
	"github.com/Tencent/WeKnora/internal/types"
)

type webControlStub struct {
	sessionID string
	groupID   string
	taskID    string
	cmd       service.CollaborationTaskControl
	calls     int
	err       error
}

func (s *webControlStub) CollaborationSnapshot(
	_ context.Context, sessionID, groupID string,
) (collaboration.StatusSnapshot, error) {
	s.calls++
	s.sessionID, s.groupID = sessionID, groupID
	return collaboration.StatusSnapshot{GroupID: groupID, Revision: 42, Status: "active"}, s.err
}

func (s *webControlStub) ControlCollaborationTask(
	ctx context.Context, sessionID, groupID, taskID string, cmd service.CollaborationTaskControl,
) (collaboration.StatusSnapshot, error) {
	s.taskID, s.cmd = taskID, cmd
	return s.CollaborationSnapshot(ctx, sessionID, groupID)
}

type cancelControlStub struct {
	webControlStub
	expected int64
}

func (s *cancelControlStub) CancelCollaborationGroup(ctx context.Context, session, group string, expected int64) (collaboration.StatusSnapshot, error) {
	s.expected = expected
	return s.CollaborationSnapshot(ctx, session, group)
}

func TestGroupCancellationRequiresWebIdentityAndObservedRevision(t *testing.T) {
	stub := &cancelControlStub{}
	request := webControlHTTP(stub)
	ctx := webControlContext()
	path := "/" + uuid.NewString() + "/collaboration/" + uuid.NewString() + "/cancel"
	for _, body := range []string{"{}", `{"expected":-1}`, `{"expected":null}`, `{"expected":2,"expected":7}`, `{"expected":2,"owner":"someone"}`, `{"expected":2}{}`} {
		require.Equal(t, http.StatusBadRequest, request(ctx, http.MethodPost, path, body).Code)
	}
	const body = `{"expected":12}`
	require.Equal(t, http.StatusForbidden, request(context.Background(), http.MethodPost, path, body).Code)
	require.Equal(t, http.StatusOK, request(ctx, http.MethodPost, path, body).Code)
	require.EqualValues(t, 12, stub.expected)
	require.Equal(t, 1, stub.calls)
}

type goalControlStub struct {
	webControlStub
	revision collaboration.GoalRevision
}

func (s *goalControlStub) ReviseCollaborationGoals(ctx context.Context, sessionID, groupID string, cmd collaboration.GoalRevision) (collaboration.StatusSnapshot, error) {
	s.revision = cmd
	return s.CollaborationSnapshot(ctx, sessionID, groupID)
}

func TestGoalRevisionHTTPStrictEnvelope(t *testing.T) {
	stub := &goalControlStub{}
	request := webControlHTTP(stub)
	path := "/" + uuid.NewString() + "/collaboration/" + uuid.NewString() + "/goals"
	ctx := webControlContext()
	cmd := collaboration.GoalRevision{
		RequestID: uuid.NewString(), Goal: "summary", NoFiles: true,
		Keep: []collaboration.RunRef{{TaskID: uuid.NewString(), RunID: uuid.NewString()}},
	}
	data, err := json.Marshal(cmd)
	require.NoError(t, err)
	body := string(data)
	w := request(ctx, http.MethodPost, path, body)
	require.Equal(t, http.StatusOK, w.Code)
	require.Equal(t, cmd, stub.revision)
	require.Equal(t, http.StatusForbidden, request(context.Background(), http.MethodPost, path, body).Code)
	for _, bad := range []string{
		strings.Replace(body, `"expected":0,`, "", 1),
		strings.Replace(body, `"no_files":true`, `"no_files":null`, 1),
		strings.Replace(body, `"expected":0`, `"expected":0,"expected":1`, 1),
		strings.Replace(body, `"task_id"`, `"user_id":"other","task_id"`, 1),
		strings.Replace(body, `"task_id"`, `"task_id":"spoof","task_id"`, 1),
		strings.Replace(body, `"goal"`, `"target":"other","goal"`, 1),
		body + "{}",
	} {
		require.Equal(t, http.StatusBadRequest, request(ctx, http.MethodPost, path, bad).Code)
	}
	require.Equal(t, 1, stub.calls)
}

func webControlHTTP(controls CollaborationControls) func(context.Context, string, string, string) *httptest.ResponseRecorder {
	h := &Handler{}
	h.SetCollaborationControls(controls)
	r := gin.New()
	r.Use(middleware.ErrorHandler())
	r.GET("/:id/collaboration/:group_id", h.GetCollaboration)
	r.POST("/:session_id/collaboration/:group_id/cancel", h.CancelCollaborationGroup)
	r.POST("/:session_id/collaboration/:group_id/goals", h.ReviseCollaborationGoals)
	r.POST("/:session_id/collaboration/:group_id/tasks/:task_id/control", h.ControlCollaborationTask)
	return func(ctx context.Context, method, path, body string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		req := httptest.NewRequest(method, path, strings.NewReader(body)).WithContext(ctx)
		req.ContentLength = -1
		r.ServeHTTP(w, req)
		return w
	}
}

func webControlContext() context.Context {
	ctx := types.WithPrincipal(context.Background(), types.Principal{Type: types.PrincipalWebUser, ID: "owner"})
	return types.WithPrincipalAuthSource(ctx, types.AuthSourceWeb)
}

func TestCollaborationControlHTTP(t *testing.T) {
	stub := &webControlStub{}
	request := webControlHTTP(stub)
	sessionID, groupID, taskID, runID := uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString()
	path := "/" + sessionID + "/collaboration/" + groupID
	ctx := webControlContext()
	w := request(ctx, http.MethodGet, path, "")
	require.Equal(t, http.StatusOK, w.Code)
	require.Equal(t, "private, no-store", w.Header().Get("Cache-Control"))
	require.Equal(t, sessionID, stub.sessionID)
	require.Equal(t, groupID, stub.groupID)
	var res struct {
		Success bool
		Data    collaboration.StatusSnapshot
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &res))
	require.True(t, res.Success)
	require.Equal(t, groupID, res.Data.GroupID)
	require.EqualValues(t, 42, res.Data.Revision)

	path += "/tasks/" + taskID + "/control"
	for _, action := range []string{"pause", "resume", "retry", "takeover"} {
		content := ""
		if action == "takeover" {
			content = strings.Repeat("<", 16000) // encoded as six-byte JSON escapes
		}
		var version int64
		cmd := service.CollaborationTaskControl{RunID: runID, ControlVersion: &version, Action: action, Content: content}
		body, err := json.Marshal(cmd)
		require.NoError(t, err)
		w = request(ctx, http.MethodPost, path, string(body))
		require.Equal(t, http.StatusOK, w.Code)
		require.Equal(t, "private, no-store", w.Header().Get("Cache-Control"))
		require.Equal(t, taskID, stub.taskID)
		require.Equal(t, cmd, stub.cmd)
		require.NotContains(t, w.Body.String(), "content")
	}
	require.Equal(t, 5, stub.calls)
	for _, tc := range []struct {
		err  error
		want int
	}{
		{collaboration.ErrScope, 404},
		{collaboration.ErrClosed, 409},
		{fmt.Errorf("PRIVATE: %w", collaboration.ErrConflict), 409},
		{collaboration.ErrHistoryLimit, 409},
		{collaboration.ErrInvalidControl, 400},
		{errors.New("PRIVATE error"), 500},
	} {
		stub.err = tc.err
		body := fmt.Sprintf(`{"run_id":%q,"control_version":2,"action":"pause"}`, runID)
		w = request(ctx, http.MethodPost, path, body)
		require.Equal(t, tc.want, w.Code)
		require.NotContains(t, w.Body.String(), "PRIVATE")
		require.NotContains(t, w.Body.String(), groupID)
	}
}

func TestCollaborationControlHTTPRejectsAmbiguousAndOversizedBodies(t *testing.T) {
	stub := &webControlStub{}
	request := webControlHTTP(stub)
	path := "/" + uuid.NewString() + "/collaboration/" + uuid.NewString() + "/tasks/" + uuid.NewString() + "/control"
	ctx := webControlContext()
	run := `"run_id":"` + uuid.NewString() + `"`
	valid := run + `,"action":"pause","control_version":0`
	for i, body := range []string{
		"", "null", "[]", "{", "{}", "{" + valid + "}{}",
		"{" + valid + "}" + strings.Repeat(" ", 100<<10),
		"{" + valid + `,"action":"takeover","content":"private"}`,
		"{" + valid + `,"user_id":"other"}`,
		"{" + valid + `,"approval":true}`,
		"{" + valid + `,"content":"unexpected"}`,
		"{" + run + `,"action":"pause"}`,
		"{" + run + `,"action":"pause","control_version":null}`,
		"{" + run + `,"action":"pause","control_version":-1}`,
		"{" + run + `,"action":"approve","control_version":1}`,
		`{"run_id":"x","action":"pause","control_version":1}`,
		"{" + run + `,"action":"takeover","control_version":1,"content":"  "}`,
		"{" + run + `,"action":"takeover","control_version":1,"content":"` + strings.Repeat("业", 5334) + `"}`,
		"{" + run + `,"action":"takeover","control_version":1,"content":"` + "\xff" + `"}`,
	} {
		w := request(ctx, http.MethodPost, path, body)
		require.Equal(t, http.StatusBadRequest, w.Code, "case %d", i)
	}
	require.Zero(t, stub.calls)
}

func TestCollaborationControlHTTPRequiresInteractiveWeb(t *testing.T) {
	stub := &webControlStub{}
	request := webControlHTTP(stub)
	path := "/" + uuid.NewString() + "/collaboration/" + uuid.NewString()
	ctx := webControlContext()
	for _, denied := range []context.Context{
		context.Background(),
		types.WithPrincipal(ctx, types.Principal{Type: types.PrincipalIMUser, ID: "owner"}),
		types.WithPrincipal(ctx, types.Principal{Type: types.PrincipalWebUser, ID: "owner", ActingVia: "automation:a"}),
		types.WithPrincipalAuthSource(ctx, types.AuthSourceInternal),
		types.WithAuditAgentAction(ctx, types.AuditAgentAction{Operation: "agent"}),
		types.WithIMKnowledgeScope(ctx, nil),
		types.WithTenantAPIKeyScope(ctx, types.TenantAPIKeyScope{KeyID: 1, FullAccess: true}),
	} {
		require.Equal(t, 403, request(denied, http.MethodGet, path, "").Code)
		require.Equal(t, 403, request(denied, http.MethodPost, path+"/tasks/task/control", "").Code)
	}
	require.Equal(t, 404, webControlHTTP(nil)(ctx, http.MethodGet, path, "").Code)
	require.Equal(t, 400, request(ctx, http.MethodGet, "/invalid/collaboration/invalid", "").Code)
	require.Zero(t, stub.calls)
}
