package handler

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Tencent/WeKnora/internal/middleware"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

type chatHistorySettingsMessages struct {
	interfaces.MessageService
	clears []string
	saved  []types.ChatHistoryConfig
}

func (s *chatHistorySettingsMessages) ClearChatHistoryIndex(
	_ context.Context, expectedKBID string,
) (*types.ChatHistoryKBStats, error) {
	s.clears = append(s.clears, expectedKBID)
	return &types.ChatHistoryKBStats{}, nil
}

func (s *chatHistorySettingsMessages) UpdateChatHistoryConfig(
	_ context.Context, cfg *types.ChatHistoryConfig,
) (*types.ChatHistoryConfig, error) {
	s.saved = append(s.saved, *cfg)
	return cfg, nil
}

func (s *chatHistorySettingsMessages) GetChatHistoryKBStats(context.Context) (*types.ChatHistoryKBStats, error) {
	return nil, errors.New("database failure details")
}

func TestChatHistorySettingsConfirmations(t *testing.T) {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.Use(middleware.ErrorHandler(), func(c *gin.Context) {
		ctx := context.WithValue(c.Request.Context(), types.TenantIDContextKey, uint64(1))
		c.Request = c.Request.WithContext(ctx)
		c.Next()
	})
	svc := &chatHistorySettingsMessages{}
	messages := &MessageHandler{MessageService: svc}
	tenants := &TenantHandler{messageService: svc}
	r.POST("/clear", messages.ClearChatHistoryIndex)
	r.GET("/stats", messages.GetChatHistoryKBStats)
	r.PUT("/config", tenants.updateTenantChatHistoryConfigInternal)
	request := func(method, path, body string, status int) string {
		t.Helper()
		recorder := httptest.NewRecorder()
		r.ServeHTTP(recorder, httptest.NewRequest(method, path, strings.NewReader(body)))
		require.Equal(t, status, recorder.Code, "request %s %s %s: %s", method, path, body, recorder.Body.String())
		return recorder.Body.String()
	}

	request(http.MethodPost, "/clear", `{"expected_tenant_id":1,"expected_knowledge_base_id":"history"}`, http.StatusOK)
	request(http.MethodPost, "/clear", `{"expected_tenant_id":2,"expected_knowledge_base_id":"history"}`, http.StatusConflict)
	for _, body := range []string{
		"", "{}", "null", "{", "[]",
		`{"expected_tenant_id":1}`, `{"expected_knowledge_base_id":"history"}`,
		`{"expected_tenant_id":0,"expected_knowledge_base_id":"history"}`,
		`{"expected_tenant_id":1,"expected_knowledge_base_id":""}`,
		`{"expected_tenant_id":1,"expected_knowledge_base_id":"  "}`,
		`{"expected_tenant_id":1,"expected_knowledge_base_id":null}`,
		`{"expected_tenant_id":1,"expected_knowledge_base_id":"history","unexpected":true}`,
		`{"expected_tenant_id":1,"expected_knowledge_base_id":"history"}{}`,
	} {
		request(http.MethodPost, "/clear", body, http.StatusBadRequest)
	}
	require.Equal(t, []string{"history"}, svc.clears, "only a complete confirmation reaches the service")

	request(http.MethodPut, "/config", `{"enabled":false}`, http.StatusOK)
	request(http.MethodPut, "/config", `{"expected_tenant_id":1,"enabled":true,"embedding_model_id":"model"}`, http.StatusOK)
	request(http.MethodPut, "/config", `{"expected_tenant_id":2,"enabled":false}`, http.StatusConflict)
	require.Equal(t, []types.ChatHistoryConfig{{}, {Enabled: true, EmbeddingModelID: "model"}}, svc.saved)

	body := request(http.MethodGet, "/stats", "", http.StatusInternalServerError)
	require.NotContains(t, body, "database failure details")
}
