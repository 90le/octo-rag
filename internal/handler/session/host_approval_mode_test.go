package session

import (
	"bytes"
	"context"
	"encoding/json"
	stderrors "errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"

	apperrors "github.com/Tencent/WeKnora/internal/errors"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
)

type modeSessionService struct {
	interfaces.SessionService
	owned    map[string]bool
	readOnly map[string]bool
}

func (s modeSessionService) GetSession(_ context.Context, id string) (*types.Session, error) {
	if !s.owned[id] && !s.readOnly[id] {
		return nil, apperrors.ErrSessionNotFound
	}
	return &types.Session{ID: id, TenantID: 7, UserID: "u1"}, nil
}

func (s modeSessionService) GetOwnedSession(_ context.Context, id string) (*types.Session, error) {
	if !s.owned[id] {
		return nil, apperrors.ErrSessionNotFound
	}
	return &types.Session{ID: id, TenantID: 7, UserID: "u1"}, nil
}

type fakeHostModes struct {
	modes map[string]string
	err   error
	reads int
}

func (f *fakeHostModes) SessionApprovalMode(_ context.Context, id string) (string, string) {
	f.reads++
	if m, ok := f.modes[id]; ok {
		return m, "ask"
	}
	return "ask", "ask"
}

func (f *fakeHostModes) SetSessionApprovalMode(_ context.Context, id, mode string) error {
	if f.err != nil {
		return f.err
	}
	f.modes[id] = mode
	return nil
}

func modeRequest(t *testing.T, h *Handler, method, id, body string) (*httptest.ResponseRecorder, *gin.Context) {
	t.Helper()
	gin.SetMode(gin.TestMode)
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(method, "/api/v1/sessions/"+id+"/host-approval-mode", bytes.NewBufferString(body))
	ctx := context.WithValue(c.Request.Context(), types.TenantIDContextKey, uint64(7))
	ctx = context.WithValue(ctx, types.UserIDContextKey, "u1")
	c.Request = c.Request.WithContext(types.WithPrincipal(ctx, types.Principal{
		Type: types.PrincipalWebUser, ID: "u1",
	}))
	c.Request.Header.Set("Content-Type", "application/json")
	c.Params = gin.Params{{Key: "id", Value: id}}
	if method == http.MethodGet {
		h.GetHostApprovalMode(c)
	} else {
		h.SetHostApprovalMode(c)
	}
	return rec, c
}

func lastAppError(t *testing.T, c *gin.Context) *apperrors.AppError {
	t.Helper()
	require.NotEmpty(t, c.Errors)
	var appErr *apperrors.AppError
	require.True(t, stderrors.As(c.Errors.Last().Err, &appErr))
	return appErr
}

func TestHostApprovalModeRoundTrip(t *testing.T) {
	modes := &fakeHostModes{modes: map[string]string{}}
	h := &Handler{sessionService: modeSessionService{owned: map[string]bool{"s1": true}}, hostModes: modes}

	rec, c := modeRequest(t, h, http.MethodPut, "s1", `{"mode":"auto"}`)
	require.Empty(t, c.Errors)
	require.Equal(t, http.StatusOK, rec.Code)

	rec, c = modeRequest(t, h, http.MethodGet, "s1", "")
	require.Empty(t, c.Errors)
	var got struct {
		Data struct{ Mode, Default string } `json:"data"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &got))
	require.Equal(t, "auto", got.Data.Mode)
	require.Equal(t, "ask", got.Data.Default)
}

func TestHostApprovalModeChecksOwnership(t *testing.T) {
	h := &Handler{
		sessionService: modeSessionService{owned: map[string]bool{}},
		hostModes:      &fakeHostModes{modes: map[string]string{}},
	}
	_, c := modeRequest(t, h, http.MethodGet, "other", "")
	require.Equal(t, http.StatusNotFound, lastAppError(t, c).HTTPCode)
}

func TestHostApprovalModeDoesNotProbeOrChangeLiteFromChannelHistory(t *testing.T) {
	denied := false
	for _, row := range []*types.Session{
		{ID: "im", TenantID: 7, UserID: "u1", IMPlatform: "octo", CanContinue: true},
		{ID: "im", TenantID: 7, UserID: "u1", OwnerAuthSource: types.AuthSourceIM},
		{ID: "unknown", TenantID: 7, UserID: "u1", WebSandboxAllowed: &denied},
	} {
		modes := &fakeHostModes{modes: map[string]string{row.ID: "ask"}}
		h := &Handler{sessionService: &stubSessionService{session: row}, hostModes: modes}
		for _, method := range []string{http.MethodGet, http.MethodPut} {
			_, c := modeRequest(t, h, method, row.ID, `{"mode":"auto"}`)
			require.Equal(t, http.StatusNotFound, lastAppError(t, c).HTTPCode)
		}
		require.Zero(t, modes.reads)
		require.Equal(t, "ask", modes.modes[row.ID])
	}
}

func TestSetHostApprovalModeRejectsASessionTheCallerCanOnlyRead(t *testing.T) {
	modes := &fakeHostModes{modes: map[string]string{}}
	h := &Handler{
		sessionService: modeSessionService{owned: map[string]bool{}, readOnly: map[string]bool{"channel": true}},
		hostModes:      modes,
	}
	_, c := modeRequest(t, h, http.MethodPut, "channel", `{"mode":"auto"}`)
	require.Equal(t, http.StatusNotFound, lastAppError(t, c).HTTPCode)
	require.Empty(t, modes.modes)

	rec, c := modeRequest(t, h, http.MethodGet, "channel", "")
	require.Empty(t, c.Errors)
	require.Equal(t, http.StatusOK, rec.Code)
}

func TestHostApprovalModeValidatesTheMode(t *testing.T) {
	modes := &fakeHostModes{modes: map[string]string{}}
	h := &Handler{sessionService: modeSessionService{owned: map[string]bool{"s1": true}}, hostModes: modes}
	for _, body := range []string{`{"mode":"full"}`, `{"mode":"yolo"}`, `{}`} {
		_, c := modeRequest(t, h, http.MethodPut, "s1", body)
		require.Equal(t, http.StatusBadRequest, lastAppError(t, c).HTTPCode, body)
	}
	require.Empty(t, modes.modes)
}

func TestHostApprovalModeIsLiteOnly(t *testing.T) {
	h := &Handler{sessionService: modeSessionService{owned: map[string]bool{"s1": true}}}
	_, c := modeRequest(t, h, http.MethodGet, "s1", "")
	require.Equal(t, http.StatusNotFound, lastAppError(t, c).HTTPCode)
}

func TestHostApprovalModeRejectsDelegatedAndUnattendedIdentities(t *testing.T) {
	web := types.Principal{Type: types.PrincipalWebUser, ID: "u1"}
	direct := types.WithPrincipal(context.Background(), web)
	delegated := web
	delegated.ActingVia = "automation"
	for name, ctx := range map[string]context.Context{
		"missing":    context.Background(),
		"delegated":  types.WithPrincipal(context.Background(), delegated),
		"dispatched": types.WithAuditAgentAction(direct, types.AuditAgentAction{AgentID: "assistant"}),
		"IM":         types.WithIMKnowledgeScope(direct, nil),
		"API":        types.WithTenantAPIKeyScope(direct, types.TenantAPIKeyScope{FullAccess: true}),
		"embedded":   types.WithPrincipal(direct, types.Principal{Type: types.PrincipalEmbedVisitor, ID: "visitor"}),
	} {
		t.Run(name, func(t *testing.T) {
			modes := &fakeHostModes{modes: map[string]string{}}
			h := &Handler{sessionService: modeSessionService{owned: map[string]bool{"s1": true}}, hostModes: modes}
			c, _ := gin.CreateTestContext(httptest.NewRecorder())
			c.Request = httptest.NewRequestWithContext(ctx, http.MethodPut, "/", bytes.NewBufferString(`{"mode":"auto"}`))
			c.Params = gin.Params{{Key: "id", Value: "s1"}}
			h.SetHostApprovalMode(c)
			require.Equal(t, http.StatusForbidden, lastAppError(t, c).HTTPCode)
			require.Empty(t, modes.modes)
		})
	}
}

func TestHostApprovalModeRejectsAnOversizedBody(t *testing.T) {
	modes := &fakeHostModes{modes: map[string]string{}}
	h := &Handler{sessionService: modeSessionService{owned: map[string]bool{"s1": true}}, hostModes: modes}

	oversized := `{"mode":"auto","padding":"` + strings.Repeat("x", 8<<10) + `"}`
	_, c := modeRequest(t, h, http.MethodPut, "s1", oversized)

	appErr := lastAppError(t, c)
	require.Equal(t, http.StatusBadRequest, appErr.HTTPCode)
	require.Contains(t, appErr.Error(), "too large")
	// The oversized body must not reach the mode store.
	require.Empty(t, modes.modes)
}

func TestHostApprovalModeBodyBoundary(t *testing.T) {
	const mode = `{"mode":"auto"}`
	padded := mode + strings.Repeat(" ", hostApprovalModeMaxBodyBytes-len(mode))
	for _, tc := range []struct {
		name  string
		body  string
		valid bool
	}{
		{"exactly at limit", padded, true},
		{"over limit with trailing whitespace", padded + " ", false},
		{"two values", mode + mode, false},
		{"empty", "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			modes := &fakeHostModes{modes: map[string]string{}}
			h := &Handler{sessionService: modeSessionService{owned: map[string]bool{"s1": true}}, hostModes: modes}
			rec, c := modeRequest(t, h, http.MethodPut, "s1", tc.body)
			if tc.valid {
				require.Empty(t, c.Errors)
				require.Equal(t, http.StatusOK, rec.Code)
				require.Equal(t, "auto", modes.modes["s1"])
				return
			}
			require.Equal(t, http.StatusBadRequest, lastAppError(t, c).HTTPCode)
			require.Empty(t, modes.modes)
		})
	}
}

func TestQARequestPromptModeDoesNotGrantHostAccess(t *testing.T) {
	web := types.WithPrincipal(t.Context(), types.Principal{Type: types.PrincipalWebUser, ID: "user"})
	for _, tc := range []struct {
		name string
		ctx  context.Context
		mode types.RunMode
		host bool
	}{
		{"web", web, types.RunModeAttended, true},
		{"embed", types.WithPrincipal(t.Context(), types.EmbedSessionPrincipal(7, "channel", "session")), types.RunModeAttended, false},
		{"api", types.WithTenantAPIKeyScope(web, types.TenantAPIKeyScope{FullAccess: true}), types.RunModeUnattended, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rc := &qaRequestContext{ctx: tc.ctx, session: &types.Session{ID: "s"}, assistantMessage: &types.Message{ID: "m"}}
			req := rc.buildQARequest()
			require.Equal(t, tc.mode, req.Mode)
			require.Equal(t, tc.mode.Attended(), req.Suspendable)
			require.Equal(t, tc.host, types.CanManageHostApprovals(types.WithRunMode(tc.ctx, req.Mode)))
		})
	}
}
