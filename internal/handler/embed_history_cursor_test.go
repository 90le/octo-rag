package handler

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/Tencent/WeKnora/internal/application/repository"
	"github.com/Tencent/WeKnora/internal/application/service"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"gorm.io/driver/postgres"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

type embedHistoryPage struct {
	Success bool
	Data    struct {
		Sessions []struct {
			ID          string
			Sig         string
			HasMessages bool `json:"has_messages"`
		}
		NextCursor string `json:"next_cursor"`
		HasMore    bool   `json:"has_more"`
	}
}

func TestEmbedHistoryCursorSQLite(t *testing.T) {
	verifyEmbedHistoryCursor(t, sqlite.Open(":memory:"), "DATETIME")
}

func TestEmbedHistoryCursorPostgres(t *testing.T) {
	dsn := os.Getenv("WEKNORA_REPOSITORY_TEST_POSTGRES_DSN")
	if dsn == "" {
		t.Skip("isolated postgres test database not configured")
	}
	verifyEmbedHistoryCursor(t, postgres.Open(dsn), "TIMESTAMPTZ")
}

func verifyEmbedHistoryCursor(t *testing.T, driver gorm.Dialector, stamp string) {
	t.Helper()
	t.Setenv("SYSTEM_SIGNING_KEY", strings.Repeat("fixture", 5))
	db, err := gorm.Open(driver, &gorm.Config{})
	require.NoError(t, err)
	raw, err := db.DB()
	require.NoError(t, err)
	t.Cleanup(func() { _ = raw.Close() })
	tx := db.Begin()
	require.NoError(t, tx.Error)
	t.Cleanup(func() { tx.Rollback() })
	require.NoError(t, tx.Exec("CREATE TEMP TABLE sessions(id TEXT PRIMARY KEY,tenant_id BIGINT,user_id TEXT,description TEXT,kind TEXT,title TEXT,created_at "+stamp+",updated_at "+stamp+",deleted_at "+stamp+")").Error)
	require.NoError(t, tx.Exec("CREATE TEMP TABLE messages(session_id TEXT,deleted_at "+stamp+")").Error)
	ch := &types.EmbedChannel{TenantID: 7, ID: "ch", PublishToken: testEmbedPublishTok}
	const visitor = "bound"
	owner := types.EmbedUserPrincipal(ch.TenantID, ch.ID, visitor).StorageID()
	description := service.EmbedSessionDescription(ch.ID)
	seed := func(id string, tenant uint64, uid, desc, kind, updated string) {
		t.Helper()
		require.NoError(t, tx.Exec("INSERT INTO sessions VALUES (?,?,?,?,?,?,?,?,NULL)", id, tenant, uid, desc, kind, id, updated, updated).Error)
	}
	const same = "2026-01-01 12:01:02"
	for i := 0; i < 55; i++ {
		seed(fmt.Sprintf("s-%02d", i), 7, owner, description, "", same)
	}
	seed("older", 7, owner, description, "", "2025-12-01 12:01:02")
	seed("z-owner", 7, types.EmbedUserPrincipal(7, ch.ID, "other").StorageID(), description, "", same)
	seed("z-empty", 7, "", description, "", same)
	seed("z-tenant", 8, owner, description, "", same)
	seed("z-channel", 7, owner, service.EmbedSessionDescription("other"), "", same)
	seed("z-child", 7, owner, description, "delegated", same)
	seed("z-deleted", 7, owner, description, "", same)
	require.NoError(t, tx.Exec("UPDATE sessions SET deleted_at=updated_at WHERE id='z-deleted'").Error)
	require.NoError(t, tx.Exec("INSERT INTO messages VALUES ('s-54',NULL),('s-53',CURRENT_TIMESTAMP)").Error)
	repo := repository.NewSessionRepository(tx)
	sessions := service.NewSessionService(nil, repo, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, service.HostSandboxManager{}, nil, nil, nil, nil, nil)
	h := &EmbedChannelHandler{sessionService: sessions}
	request := func(channel *types.EmbedChannel, uid, query string, want int) embedHistoryPage {
		t.Helper()
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		req := httptest.NewRequest(http.MethodGet, "/api/v1/embed/ch/sessions?"+query, nil)
		ctx := context.WithValue(t.Context(), types.EmbedChannelContextKey, channel)
		c.Request = req.WithContext(types.WithEmbedBoundVisitorID(ctx, uid))
		h.ListEmbedSessions(c)
		require.Equal(t, want, w.Code, w.Body.String())
		var page embedHistoryPage
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &page))
		return page
	}
	first := request(ch, visitor, "", 200)
	require.True(t, first.Success)
	require.Len(t, first.Data.Sessions, 30)
	require.True(t, first.Data.HasMore)
	require.NotEmpty(t, first.Data.NextCursor)
	require.Equal(t, "s-54", first.Data.Sessions[0].ID)
	require.True(t, first.Data.Sessions[0].HasMessages)
	require.False(t, first.Data.Sessions[1].HasMessages)
	require.Equal(t, "s-25", first.Data.Sessions[29].ID)
	require.Len(t, request(ch, visitor, "limit=100", 200).Data.Sessions, 50)
	cursor := first.Data.NextCursor
	request(ch, "", "cursor="+cursor, 403)
	request(ch, "other", "cursor="+cursor, 400)
	request(ch, visitor, "cursor="+cursor+"x", 400)
	request(ch, visitor, "cursor="+cursor+"&cursor="+cursor, 400)
	request(ch, visitor, "cursor="+strings.Repeat("a", 800), 400)
	for _, alter := range []*types.EmbedChannel{
		{TenantID: 8, ID: ch.ID, PublishToken: ch.PublishToken},
		{TenantID: 7, ID: "other", PublishToken: ch.PublishToken},
		{TenantID: 7, ID: ch.ID, PublishToken: "rotated"},
	} {
		request(alter, visitor, "cursor="+cursor, 400)
	}
	// Insertion and deletion of the boundary must not shift the second page.
	seed("newer", 7, owner, description, "", "2026-01-03 00:00:00")
	require.NoError(t, tx.Exec("DELETE FROM sessions WHERE id='s-25'").Error)
	last := request(ch, visitor, "cursor="+cursor, 200)
	require.Len(t, last.Data.Sessions, 26)
	for i, item := range last.Data.Sessions {
		if i < 25 {
			require.Equal(t, fmt.Sprintf("s-%02d", 24-i), item.ID)
		}
		require.True(t, service.VerifyEmbedSessionHandleForVisitor(ch, item.ID, visitor, item.Sig))
		require.False(t, service.VerifyEmbedSessionHandleForVisitor(ch, item.ID, "other", item.Sig))
	}
	require.Equal(t, "older", last.Data.Sessions[25].ID)
	require.Empty(t, last.Data.NextCursor)
	require.False(t, last.Data.HasMore)
}
