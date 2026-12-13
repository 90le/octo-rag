package session

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

type continueSessionStub struct {
	interfaces.SessionService
	session    *types.Session
	owned      bool
	ownerReads int
	items      []*types.SessionListItem
}

func (s *continueSessionStub) GetSession(context.Context, string) (*types.Session, error) {
	return s.session, nil
}

func (s *continueSessionStub) GetOwnedSession(context.Context, string) (*types.Session, error) {
	s.ownerReads++
	if !s.owned {
		return nil, errors.New("not owner")
	}
	return s.session, nil
}

func (s *continueSessionStub) ListSessions(context.Context, *types.SessionListQuery) (*types.PageResult, error) {
	return &types.PageResult{Data: s.items, Total: int64(len(s.items))}, nil
}

type continueMessageStub struct {
	interfaces.MessageService
	bound                bool
	checks, contentReads int
}

func (s *continueMessageStub) CheckChannelChatAccess(context.Context, string) error {
	s.checks++
	if !s.bound {
		return errors.New("not bound")
	}
	return nil
}

func (s *continueMessageStub) ReadChannelChat(
	_ context.Context, id string, _ int, _ *time.Time, _ string,
) (*types.Session, []*types.Message, error) {
	s.contentReads++
	return &types.Session{ID: id}, nil, nil
}

type sessionOriginStub struct {
	fakeOctoBridge
	queries map[uint64][][]string
	origin  *types.SessionIMOrigin
}

func (b *sessionOriginStub) ResolveSessionOrigins(
	_ context.Context, tenant uint64, ids []string,
) map[string]*types.SessionIMOrigin {
	if b.queries == nil {
		b.queries = make(map[uint64][][]string)
	}
	b.queries[tenant] = append(b.queries[tenant], ids)
	b.origin = &types.SessionIMOrigin{Platform: "octo", ChannelName: fmt.Sprintf("tenant-%d", tenant)}
	out := make(map[string]*types.SessionIMOrigin)
	for _, id := range ids {
		out[id] = b.origin
	}
	return out
}

func getSessionDetail(t *testing.T, h *Handler, caller types.Caller) types.Session {
	t.Helper()
	r := gin.New()
	r.GET("/sessions/:id", h.GetSession)
	w := httptest.NewRecorder()
	ctx := types.WithCaller(context.Background(), caller)
	r.ServeHTTP(w, httptest.NewRequestWithContext(ctx, http.MethodGet, "/sessions/test-session", nil))
	require.Equal(t, http.StatusOK, w.Code)
	var body struct{ Data types.Session }
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &body))
	return body.Data
}

// This handler fixture assumes GetSession already allowed the read. A web
// binding alone does not open that gate. TestOctoChannelProjectionAndConsoleAccess
// exercises both reads through the real services and repositories.
func TestChannelContinueRequiresOwnedSession(t *testing.T) {
	gin.SetMode(gin.TestMode)
	viewer := types.Caller{TenantID: 7, UserID: "alice", Role: types.TenantRoleViewer}
	for _, tc := range []struct {
		name                           string
		owned, bound, legacy, noBridge bool
		want                           bool
	}{
		{name: "neither"},
		{name: "binding only", bound: true},
		{name: "owner only", owned: true},
		{name: "owner and binding", owned: true, bound: true, want: true},
		{name: "empty owner still needs binding", owned: true, legacy: true},
		{name: "empty owner with binding", owned: true, bound: true, legacy: true, want: true},
		{name: "continue without bridge", owned: true, bound: true, noBridge: true, want: true},
		{name: "revoked without bridge", owned: true, noBridge: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sess := &types.Session{ID: "test-session", TenantID: 7, IMPlatform: "octo", UserID: "alice"}
			if tc.legacy {
				sess.UserID = ""
			}
			sessions := &continueSessionStub{session: sess, owned: tc.owned}
			messages := &continueMessageStub{bound: tc.bound}
			h := &Handler{sessionService: sessions, messageService: messages}
			bridge := &sessionOriginStub{}
			if !tc.noBridge {
				h.SetOctoSessionBridge(bridge)
			}
			got := getSessionDetail(t, h, viewer)
			require.Equal(t, tc.want, got.CanContinue)
			if tc.noBridge {
				require.Nil(t, got.IMOrigin)
			} else {
				require.NotNil(t, got.IMOrigin)
				require.Equal(t, tc.want, got.IMOrigin.CanReplyOcto)
				require.Equal(t, [][]string{{sess.ID}}, bridge.queries[7])
				require.False(t, bridge.origin.CanReplyOcto)
			}
			require.Nil(t, sess.IMOrigin)
			require.False(t, sess.CanContinue)
			require.Equal(t, 1, sessions.ownerReads)
			if tc.owned {
				require.Equal(t, 1, messages.checks)
			} else {
				require.Zero(t, messages.checks)
			}
			require.Zero(t, messages.contentReads)
		})
	}
}

func TestChannelDetailSkipsUnneededChecks(t *testing.T) {
	gin.SetMode(gin.TestMode)
	sessions := &continueSessionStub{session: &types.Session{ID: "test-session", TenantID: 7, IMPlatform: "octo"}, owned: true}
	messages := &continueMessageStub{bound: true}
	bridge := &sessionOriginStub{}
	h := &Handler{sessionService: sessions, messageService: messages}
	h.SetOctoSessionBridge(bridge)
	for _, role := range []types.TenantRole{types.TenantRoleAdmin, types.TenantRoleOwner} {
		got := getSessionDetail(t, h, types.Caller{TenantID: 7, UserID: "admin", Role: role})
		require.True(t, got.CanContinue)
		require.NotNil(t, got.IMOrigin)
		require.True(t, got.IMOrigin.CanReplyOcto)
	}
	anonymous := getSessionDetail(t, h, types.Caller{})
	require.False(t, anonymous.CanContinue)
	require.False(t, anonymous.IMOrigin.CanReplyOcto)
	h.messageService = nil
	viewer := types.Caller{TenantID: 7, UserID: "alice", Role: types.TenantRoleViewer}
	require.False(t, getSessionDetail(t, h, viewer).CanContinue)
	h.messageService = messages
	sessions.session.IMPlatform = "feishu"
	other := getSessionDetail(t, h, viewer)
	require.Nil(t, other.IMOrigin)
	require.False(t, other.CanContinue)
	require.Len(t, bridge.queries[7], 4)
	require.Zero(t, sessions.ownerReads)
	require.Zero(t, messages.checks)
	require.Zero(t, messages.contentReads)
}

func TestOctoSendRechecksBindingAfterDetail(t *testing.T) {
	gin.SetMode(gin.TestMode)
	sessions := &continueSessionStub{session: &types.Session{ID: "test-session", TenantID: 7, IMPlatform: "octo"}, owned: true}
	messages := &continueMessageStub{bound: true}
	bridge := &sessionOriginStub{}
	h := &Handler{sessionService: sessions, messageService: messages}
	h.SetOctoSessionBridge(bridge)
	viewer := types.Caller{TenantID: 7, UserID: "alice", Role: types.TenantRoleViewer}
	require.True(t, getSessionDetail(t, h, viewer).CanContinue)
	messages.bound = false
	r := gin.New()
	r.POST("/sessions/:session_id/octo-reply", h.SendOctoManualReply)
	r.POST("/sessions/:session_id/messages/:message_id/relay-octo", h.RelayMessageToOcto)
	ctx := types.WithCaller(context.Background(), viewer)
	for _, suffix := range []string{"/octo-reply", "/messages/m/relay-octo"} {
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequestWithContext(ctx, http.MethodPost, "/sessions/test-session"+suffix, nil))
		require.Equal(t, http.StatusForbidden, w.Code)
	}
	require.Zero(t, bridge.sentCount)
	require.Equal(t, 3, sessions.ownerReads)
	require.Equal(t, 3, messages.checks)
	require.Zero(t, messages.contentReads)
}

func TestOctoSessionListBatchesOriginsByTenant(t *testing.T) {
	gin.SetMode(gin.TestMode)
	item := func(tenant uint64, id, platform string) *types.SessionListItem {
		return &types.SessionListItem{Session: types.Session{TenantID: tenant, ID: id}, IMPlatform: platform}
	}
	sessions := &continueSessionStub{items: []*types.SessionListItem{
		item(7, "same", "octo"), nil, item(7, "same", "web"), item(8, "same", "octo"),
		item(7, "second", "octo"), item(0, "unknown", "octo"), item(7, "", "octo"),
	}}
	bridge := &sessionOriginStub{}
	h := &Handler{sessionService: sessions}
	r := gin.New()
	r.GET("/sessions", h.GetSessionsByTenant)
	getList := func() []*types.SessionListItem {
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/sessions", nil))
		require.Equal(t, http.StatusOK, w.Code)
		var body sessionListResponse
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &body))
		require.Len(t, body.Data, len(sessions.items))
		return body.Data
	}
	require.Nil(t, getList()[0].IMOrigin)
	h.SetOctoSessionBridge(bridge)
	items := getList()
	require.Equal(t, map[uint64][][]string{7: {{"same", "second"}}, 8: {{"same"}}}, bridge.queries)
	require.Equal(t, "tenant-7", items[0].IMOrigin.ChannelName)
	require.Nil(t, items[1])
	require.Nil(t, items[2].IMOrigin)
	require.Equal(t, "tenant-8", items[3].IMOrigin.ChannelName)
	require.Equal(t, "tenant-7", items[4].IMOrigin.ChannelName)
	require.Nil(t, items[5].IMOrigin)
	require.Nil(t, items[6].IMOrigin)
	require.Zero(t, sessions.ownerReads)
}
