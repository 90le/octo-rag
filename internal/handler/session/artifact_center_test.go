package session

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/Tencent/WeKnora/internal/application/repository"
	"github.com/Tencent/WeKnora/internal/application/service"
	"github.com/Tencent/WeKnora/internal/middleware"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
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

func TestArtifactCenterHTTPAndDBIntegration(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	require.NoError(t, err)
	require.NoError(t, db.AutoMigrate(&types.Session{}, &types.Message{}, &types.MessageArtifactRecord{}))
	centerSQL, err := os.ReadFile("../../../migrations/sqlite/000090_octo_artifact_center.up.sql")
	require.NoError(t, err)
	require.NoError(t, db.Exec(string(centerSQL)).Error)
	for _, sql := range []string{
		`CREATE TABLE im_channel_sessions(id TEXT PRIMARY KEY, session_id TEXT, tenant_id INTEGER, im_channel_id TEXT, platform TEXT, user_id TEXT, chat_id TEXT, agent_id TEXT DEFAULT '', metadata TEXT DEFAULT '{}', deleted_at DATETIME)`,
		`CREATE TABLE im_channels(id TEXT PRIMARY KEY, tenant_id INTEGER, platform TEXT, name TEXT, deleted_at DATETIME)`,
		`CREATE TABLE im_channel_web_owners(id TEXT PRIMARY KEY, tenant_id INTEGER, im_channel_id TEXT, web_user_id TEXT, deleted_at DATETIME)`,
		`CREATE TABLE tenant_members(id TEXT PRIMARY KEY, tenant_id INTEGER, user_id TEXT, status TEXT, deleted_at DATETIME)`,
		`CREATE TABLE users(id TEXT PRIMARY KEY, is_active BOOLEAN, deleted_at DATETIME)`,
		`INSERT INTO im_channels VALUES ('ch-1',7,'octo','Ops Bot',NULL)`,
		`INSERT INTO users VALUES ('alice',1,NULL)`,
		`INSERT INTO tenant_members VALUES ('tm-1',7,'alice','active',NULL)`,
		`INSERT INTO im_channel_web_owners VALUES ('own-1',7,'ch-1','alice',NULL)`,
	} {
		require.NoError(t, db.Exec(sql).Error)
	}

	startsAt := time.Now().UTC().AddDate(0, 0, -40).Truncate(time.Second)
	require.NoError(t, db.Exec("UPDATE octo_artifact_retention SET starts_at = ? WHERE id = 1", startsAt).Error)
	t.Setenv("OCTO_RAG_ARTIFACT_RETENTION_DAYS", "30")
	t.Setenv("OCTO_RAG_ARTIFACT_EXPIRY_NOTICE_DAYS", "7")

	repo := repository.NewMessageRepository(db)
	msgSvc := service.NewMessageService(repo, nil, nil, nil, nil, nil, nil, nil)
	h := &Handler{messageService: msgSvc}

	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.Use(middleware.ErrorHandler(), func(c *gin.Context) {
		ctx := context.WithValue(c.Request.Context(), types.TenantIDContextKey, uint64(7))
		ctx = context.WithValue(ctx, types.UserIDContextKey, "alice")
		c.Request = c.Request.WithContext(types.WithPrincipal(ctx, types.Principal{Type: types.PrincipalWebUser, ID: "alice"}))
		c.Next()
	})
	r.GET("/artifacts", h.ListArtifactLibrary)
	r.PUT("/artifacts/favorite", h.SetArtifactFavorite)

	// Web artifact created 25 days ago -> RetainUntil ~ +5d -> ExpiringSoon=true.
	webSess := &types.Session{TenantID: 7, UserID: "alice", Title: "Weekly Close"}
	require.NoError(t, db.Create(webSess).Error)
	createdSoon := time.Now().UTC().AddDate(0, 0, -25).Truncate(time.Second)
	webMsg, err := repo.CreateMessage(context.Background(), &types.Message{
		SessionID: webSess.ID, RequestID: "req-weekly", AgentID: "agent-fin", Role: "assistant",
		Artifacts: types.MessageArtifacts{{
			URL: "local://blobs/weekly.xlsx", FileName: "weekly.xlsx", FileType: ".xlsx",
			FileSize: 512, ContentHash: "hash-web-1", SourcePath: "/out/weekly.xlsx", CreatedAt: createdSoon,
		}},
	})
	require.NoError(t, err)

	// Authorized channel artifact with receipt state "sent" and resend expiry.
	chanSess := &types.Session{TenantID: 7}
	require.NoError(t, db.Create(chanSess).Error)
	chanMsg, err := repo.CreateMessage(context.Background(), &types.Message{
		SessionID: chanSess.ID, AgentID: "agent-im", Role: "assistant",
		Artifacts: types.MessageArtifacts{{
			URL: "local://blobs/im.pdf", FileName: "im.pdf", FileType: ".pdf",
			FileSize: 1024, ContentHash: "hash-im-1", SourcePath: "/out/im.pdf", CreatedAt: time.Now().UTC(),
		}},
	})
	require.NoError(t, err)
	ptrJSON, err := json.Marshal([]any{map[string]any{
		"Message": chanMsg.ID, "Hashes": []string{"hash-im-1"}, "States": []string{"sent"}, "Expires": time.Now().Add(48 * time.Hour).Unix(),
	}})
	require.NoError(t, err)
	metaJSON, err := json.Marshal(map[string]string{"octo_output_pointers_v1": string(ptrJSON)})
	require.NoError(t, err)
	require.NoError(t, db.Exec(
		`INSERT INTO im_channel_sessions(id,session_id,tenant_id,im_channel_id,platform,metadata) VALUES ('ics-1',?,7,'ch-1','octo',?)`,
		chanSess.ID, string(metaJSON),
	).Error)

	// 1. Center query by task & agent filters down to Web artifact and flags ExpiringSoon.
	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/artifacts?center=true&task=Weekly&agent_id=agent-fin", nil)
	r.ServeHTTP(w, req)
	require.Equal(t, http.StatusOK, w.Code)
	var listResp struct {
		Success bool                        `json:"success"`
		Total   int64                       `json:"total"`
		Data    []types.ArtifactLibraryItem `json:"data"`
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &listResp))
	require.True(t, listResp.Success)
	require.EqualValues(t, 1, listResp.Total)
	require.Len(t, listResp.Data, 1)
	require.Equal(t, webMsg.ID, listResp.Data[0].MessageID)
	require.NotNil(t, listResp.Data[0].RetainUntil)
	require.True(t, listResp.Data[0].ExpiringSoon)

	// 2. Favorite the channel artifact via PUT /artifacts/favorite, then filter ?favorite=true&delivery_state=sent.
	favReqBody := `{"session_id":"` + chanSess.ID + `","message_id":"` + chanMsg.ID + `","index":0,"favorite":true}`
	w = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPut, "/artifacts/favorite", strings.NewReader(favReqBody))
	r.ServeHTTP(w, req)
	require.Equal(t, http.StatusOK, w.Code)

	w = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodGet, "/artifacts?center=true&favorite=true&delivery_state=sent", nil)
	r.ServeHTTP(w, req)
	require.Equal(t, http.StatusOK, w.Code)
	listResp = struct {
		Success bool                        `json:"success"`
		Total   int64                       `json:"total"`
		Data    []types.ArtifactLibraryItem `json:"data"`
	}{}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &listResp))
	require.EqualValues(t, 1, listResp.Total)
	require.Equal(t, chanMsg.ID, listResp.Data[0].MessageID)
	require.NotNil(t, listResp.Data[0].ExpiresAt)
	require.Nil(t, listResp.Data[0].RetainUntil)
	require.False(t, listResp.Data[0].ExpiringSoon)

	// 3. Revoking Web owner hides channel artifact from both list and favorite endpoints.
	require.NoError(t, db.Exec("UPDATE im_channel_web_owners SET deleted_at = CURRENT_TIMESTAMP").Error)
	w = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodGet, "/artifacts?center=true&favorite=true", nil)
	r.ServeHTTP(w, req)
	require.Equal(t, http.StatusOK, w.Code)
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &listResp))
	require.Zero(t, listResp.Total)

	unfavBody := `{"session_id":"` + chanSess.ID + `","message_id":"` + chanMsg.ID + `","index":0,"favorite":false}`
	w = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPut, "/artifacts/favorite", strings.NewReader(unfavBody))
	r.ServeHTTP(w, req)
	require.Equal(t, http.StatusNotFound, w.Code)
}
