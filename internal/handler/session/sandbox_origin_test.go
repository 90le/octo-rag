package session

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"

	"github.com/Tencent/WeKnora/internal/application/service"
	"github.com/Tencent/WeKnora/internal/middleware"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
)

type sandboxOriginUsers struct {
	interfaces.UserService
	token        *types.AuthToken
	mintChecks   int
	ticketChecks int
}

func (u *sandboxOriginUsers) GetAccessTokenByValue(context.Context, string) (*types.AuthToken, error) {
	u.mintChecks++
	return u.token, nil
}

func (u *sandboxOriginUsers) GetAccessTokenByID(context.Context, string) (*types.AuthToken, error) {
	u.ticketChecks++
	return u.token, nil
}

func (u *sandboxOriginUsers) GetUserByID(context.Context, string) (*types.User, error) {
	return &types.User{ID: u.token.UserID, TenantID: 42, IsActive: true}, nil
}

type sandboxOriginMembers struct{ interfaces.TenantMemberService }

func (sandboxOriginMembers) GetMembership(_ context.Context, userID string, tenantID uint64) (*types.TenantMember, error) {
	return &types.TenantMember{
		UserID: userID, TenantID: tenantID, Status: types.TenantMemberStatusActive, Role: types.TenantRoleAdmin,
	}, nil
}

func sandboxOriginFixture(t *testing.T) (
	*types.Session, *sandboxOriginUsers, func(method, suffix string) *httptest.ResponseRecorder,
) {
	t.Helper()
	session := &types.Session{ID: "sandbox-origin", UserID: "owner", TenantID: 42, Title: "History"}
	users := &sandboxOriginUsers{token: &types.AuthToken{
		ID: "record", UserID: session.UserID, TokenType: "access_token", ExpiresAt: time.Now().Add(time.Hour),
	}}
	// No terminal or desktop provider is configured. Scope must be resolved
	// before an upgrade, operation hold, allocation, or even a lookup.
	h := &Handler{
		sessionService: &stubSessionService{session: session},
		userService:    users,
		memberService:  sandboxOriginMembers{},
		desktopTickets: service.NewSandboxDesktopTicketStore(nil),
	}
	r := gin.New()
	r.Use(middleware.ErrorHandler())
	r.GET("/:id", h.GetSession)
	r.POST("/:session_id/sandbox/terminal-ticket", h.IssueSandboxTerminalTicket)
	r.POST("/:session_id/sandbox/desktop-ticket", h.IssueSandboxDesktopTicket)
	r.POST("/:session_id/sandbox/desktop/activity", h.ReportSandboxDesktopActivity)
	r.GET("/:id/sandbox/terminal", h.SandboxTerminalWS)
	r.GET("/:id/sandbox/desktop", h.SandboxDesktopWS)
	return session, users, func(method, suffix string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		req := httptest.NewRequest(method, "/"+session.ID+suffix, nil)
		// WebSocket routes validate tickets independently of the HTTP user's
		// request context, including on reconnect.
		if method == http.MethodPost || suffix == "" {
			ctx := context.WithValue(req.Context(), types.TenantIDContextKey, session.TenantID)
			ctx = context.WithValue(ctx, types.UserIDContextKey, session.UserID)
			ctx = context.WithValue(ctx, types.TenantRoleContextKey, types.TenantRoleAdmin)
			ctx = types.WithPrincipal(ctx, types.Principal{Type: types.PrincipalWebUser, ID: session.UserID})
			req = req.WithContext(types.WithPrincipalAuthSource(ctx, types.AuthSourceWeb))
			req.Header.Set("Authorization", "Bearer fixture")
		}
		r.ServeHTTP(w, req)
		return w
	}
}

func TestSandboxOriginChannelHistoryCannotMintOrExtendDesktop(t *testing.T) {
	session, users, request := sandboxOriginFixture(t)
	relay := &desktopRelay{sessionID: session.ID, idleDisconnect: time.Minute}
	relay.stream.Consume(append([]byte("RFB 003.008\n"), 1, 1))
	relay.stream.Consume([]byte{99, 0, 0})
	require.False(t, relay.stream.ParsingEnabled())
	activeDesktopRelays.Store(session.ID, relay)
	t.Cleanup(func() { activeDesktopRelays.Delete(session.ID) })
	relay.lastActivity = time.Now().Add(-2 * time.Minute)
	require.Equal(t, http.StatusOK, request(http.MethodPost, "/sandbox/desktop/activity").Code)
	require.False(t, relay.isIdle(time.Now()), "ordinary web activity must still reach its relay")

	// The same owner can still open authorized history. Neither an existing
	// relay nor a browser parameter grants access to a channel sandbox.
	session.IMPlatform, session.CanContinue = "octo", true
	relay.lastActivity = time.Now().Add(-2 * time.Minute)
	w := request(http.MethodGet, "")
	require.Equal(t, http.StatusOK, w.Code)
	require.Contains(t, w.Body.String(), session.Title)
	for _, path := range []string{"terminal-ticket", "desktop-ticket", "desktop/activity"} {
		w = request(http.MethodPost, "/sandbox/"+path+"?provision=1")
		require.Equal(t, http.StatusNotFound, w.Code)
		require.NotContains(t, w.Body.String(), "ticket")
	}
	require.True(t, relay.isIdle(time.Now()))
	require.Zero(t, users.mintChecks, "a denied session must stop before ticket issuance")
}

func TestSandboxOriginOldTicketsRecheckBeforeLookupOrProvision(t *testing.T) {
	for _, endpoint := range []string{"terminal", "desktop"} {
		for _, provision := range []string{"0", "1"} {
			t.Run(endpoint+"/provision="+provision, func(t *testing.T) {
				session, users, request := sandboxOriginFixture(t)
				w := request(http.MethodPost, "/sandbox/"+endpoint+"-ticket")
				require.Equal(t, http.StatusOK, w.Code)
				var response struct {
					Data struct{ Ticket string }
				}
				require.NoError(t, json.Unmarshal(w.Body.Bytes(), &response))
				require.NotEmpty(t, response.Data.Ticket)
				require.Equal(t, 1, users.mintChecks)

				session.IMOrigin = &types.SessionIMOrigin{Platform: "octo"}
				path := "/sandbox/" + endpoint + "?provision=" + provision + "&ticket=" + url.QueryEscape(response.Data.Ticket)
				w = request(http.MethodGet, path)
				require.Equal(t, http.StatusUnauthorized, w.Code)
				require.Equal(t, 1, users.ticketChecks, "the ticket was valid and reached current authorization")
				require.NotContains(t, w.Body.String(), response.Data.Ticket)
			})
		}
	}
}

func TestSandboxOriginChannelHistoryRetainsStoredArtifactDownload(t *testing.T) {
	session := &types.Session{ID: "history", TenantID: 42, UserID: "owner", IMPlatform: "octo"}
	file := &fakeArtifactFileService{url: "local://42/exports/history.txt", data: []byte("saved report")}
	h := &Handler{
		sessionService: &stubSessionService{session: session},
		messageService: &stubMessageServiceForArtifacts{
			getMessage: func(_ context.Context, sid, mid string) (*types.Message, error) {
				return &types.Message{
					ID: mid, SessionID: sid,
					Artifacts: types.MessageArtifacts{{
						URL: file.url, FileName: "history.txt", FileType: ".txt", FileSize: int64(len(file.data)),
					}},
				}, nil
			},
		},
		fileService: file,
	}
	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/sessions/history/messages/message/artifacts/0/download", nil)
	newArtifactTestRouter(h).ServeHTTP(w, req)
	require.Equal(t, http.StatusOK, w.Code)
	require.Equal(t, file.data, w.Body.Bytes())
	require.Equal(t, 1, file.calls)
}
