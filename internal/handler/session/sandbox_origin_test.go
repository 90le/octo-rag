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
	// No terminal provider is configured. Scope must be resolved
	// before an upgrade, operation hold, allocation, or even a lookup.
	h := &Handler{
		sessionService: &stubSessionService{session: session},
		userService:    users,
		memberService:  sandboxOriginMembers{},
	}
	r := gin.New()
	r.Use(middleware.ErrorHandler())
	r.GET("/:id", h.GetSession)
	r.POST("/:session_id/sandbox/terminal-ticket", h.IssueSandboxTerminalTicket)
	r.GET("/:id/sandbox/terminal", h.SandboxTerminalWS)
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

func TestSandboxOriginOldTicketsRecheckBeforeLookupOrProvision(t *testing.T) {
	for _, endpoint := range []string{"terminal"} {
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
