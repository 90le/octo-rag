package session

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

type favoriteMessageStub struct {
	interfaces.MessageService
	calls int
}

func (s *favoriteMessageStub) SetArtifactFavorite(_ context.Context, addr types.ArtifactCoordinate, favorite bool) error {
	if favorite && addr.MessageID == "m" && addr.Index == 0 {
		s.calls++
	}
	return nil
}

func TestArtifactCenterFilters(t *testing.T) {
	for _, raw := range []string{"?index=0", "?message_id=x&session_id=y&index=-1", "?favorite=1", "?from=invalid", "?to=2026-01-01T00:00:00Z&from=2026-03-01T00:00:00Z", "?delivery_state=delivered"} {
		c, _ := gin.CreateTestContext(httptest.NewRecorder())
		c.Request = httptest.NewRequest(http.MethodGet, "/artifacts"+raw, nil)
		require.Error(t, parseArtifactCenter(c, &types.ArtifactLibraryQuery{}), raw)
	}
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest(http.MethodGet, "/artifacts?session_id=s&message_id=m&index=0&from=2026-01-01T00:00:00Z&favorite=true&agent_id=a&delivery_state=sent", nil)
	q := &types.ArtifactLibraryQuery{}
	require.NoError(t, parseArtifactCenter(c, q))
	require.Equal(t, &types.ArtifactCenterFilter{
		From:    time.Date(2026, time.January, 1, 0, 0, 0, 0, time.UTC),
		AgentID: "a", Favorite: true, DeliveryState: "sent", Anchor: &types.ArtifactCoordinate{SessionID: "s", MessageID: "m"},
	}, q.Center)
}

func TestArtifactCenterFavoritePayload(t *testing.T) {
	s := &favoriteMessageStub{}
	h := &Handler{messageService: s}
	for _, raw := range []string{
		`{"session_id":"s","message_id":"m","index":0,"favorite":true,"user_id":"a"}`,
		`{"session_id":"s","message_id":"m","index":0}`,
		`{"session_id":"s","message_id":"m","favorite":true}`,
		`{"session_id":"s","message_id":"m","index":0,"favorite":true}`,
	} {
		c, _ := gin.CreateTestContext(httptest.NewRecorder())
		c.Request = httptest.NewRequest(http.MethodPut, "/artifacts/favorite", strings.NewReader(raw))
		h.SetArtifactFavorite(c)
		require.Equal(t, len(c.Errors) == 0, s.calls == 1)
	}
	require.Equal(t, 1, s.calls)
}
