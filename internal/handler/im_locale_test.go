package handler

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Tencent/WeKnora/internal/im"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

const wantIMLocaleValidationErr = "locale must be one of: 'en-US', 'zh-CN', 'zh-TW'"

func TestNormalizeIMLocale(t *testing.T) {
	for _, tt := range []struct {
		name    string
		locale  string
		want    string
		wantErr bool
	}{
		{name: "empty", locale: "", want: ""},
		{name: "supported en-US", locale: "en-US", want: "en-US"},
		{name: "supported zh-TW", locale: "zh-TW", want: "zh-TW"},
		{name: "trimmed zh-CN", locale: "  zh-CN ", want: "zh-CN"},
		{name: "removed ja-JP", locale: "ja-JP", wantErr: true},
		{name: "removed ko-KR", locale: "ko-KR", wantErr: true},
		{name: "removed ru-RU", locale: "ru-RU", wantErr: true},
		{name: "unsupported", locale: "fr-FR", wantErr: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			got, err := normalizeIMLocale(tt.locale)
			if (err != nil) != tt.wantErr {
				t.Fatalf("normalizeIMLocale(%q) error = %v, wantErr %v", tt.locale, err, tt.wantErr)
			}
			if tt.wantErr && err.Error() != wantIMLocaleValidationErr {
				t.Fatalf("normalizeIMLocale(%q) error = %q, want %q", tt.locale, err.Error(), wantIMLocaleValidationErr)
			}
			if got != tt.want {
				t.Fatalf("normalizeIMLocale(%q) = %q, want %q", tt.locale, got, tt.want)
			}
		})
	}
}

func TestCreateIMChannelRejectsUnsupportedLocale(t *testing.T) {
	gin.SetMode(gin.TestMode)
	router := gin.New()
	handler := NewIMHandler(nil)
	router.POST("/agents/:id/im-channels", handler.CreateIMChannel)

	for _, badLocale := range []string{"ja-JP", "ko-KR", "ru-RU", "fr-FR"} {
		t.Run(badLocale, func(t *testing.T) {
			req := httptest.NewRequest(
				http.MethodPost,
				"/agents/agent-1/im-channels",
				strings.NewReader(`{"platform":"feishu","locale":"`+badLocale+`"}`),
			)
			req.Header.Set("Content-Type", "application/json")
			req = req.WithContext(context.WithValue(req.Context(), types.TenantIDContextKey, uint64(42)))
			recorder := httptest.NewRecorder()

			router.ServeHTTP(recorder, req)

			if recorder.Code != http.StatusBadRequest {
				t.Fatalf("status = %d, want %d; body=%s", recorder.Code, http.StatusBadRequest, recorder.Body.String())
			}
			if !strings.Contains(recorder.Body.String(), wantIMLocaleValidationErr) {
				t.Fatalf("body = %s, want %q", recorder.Body.String(), wantIMLocaleValidationErr)
			}
		})
	}
}

func TestUpdateIMChannelLegacyLocalePartialUpdateNormalizesAndExplicitRejects(t *testing.T) {
	t.Setenv("SYSTEM_AES_KEY", testHandlerAESKey)
	const (
		tenant  = uint64(42)
		agentID = "agent-im-legacy-locale"
		channel = "legacy-locale-channel"
	)
	router, imSvc, db := setupIMHandlerTestEnv(t, tenant, agentID)
	now := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	require.NoError(t, db.Exec(`INSERT INTO im_channels (
		id, tenant_id, agent_id, platform, name, enabled, mode, output_mode, locale,
		knowledge_base_id, bot_identity, session_mode, credentials, created_at, updated_at)
		VALUES (?, ?, ?, 'feishu', 'legacy', 0, 'webhook', 'full', 'ja-JP', '', '', 'user', ?, ?, ?)`,
		channel, tenant, agentID, `{"app_id":"cli_legacy","app_secret":"secret"}`, now, now).Error)

	// Explicitly submitting a removed locale must still be rejected with 400.
	explicit := doIMJSONRequest(t, router, http.MethodPut, "/im-channels/"+channel,
		`{"locale":"ja-JP"}`, tenant)
	require.Equal(t, http.StatusBadRequest, explicit.Code, explicit.Body.String())
	require.Contains(t, explicit.Body.String(), wantIMLocaleValidationErr)

	// A partial update omitting locale must succeed (not 500) and clear the removed locale.
	partial := doIMJSONRequest(t, router, http.MethodPut, "/im-channels/"+channel,
		`{"name":"renamed"}`, tenant)
	require.Equal(t, http.StatusOK, partial.Code, partial.Body.String())
	var summary struct {
		Data im.IMChannelSummary `json:"data"`
	}
	require.NoError(t, json.Unmarshal(partial.Body.Bytes(), &summary))
	require.Equal(t, "renamed", summary.Data.Name)
	require.Equal(t, "", summary.Data.Locale)

	stored, err := imSvc.GetChannelByIDAndTenant(channel, tenant)
	require.NoError(t, err)
	require.Equal(t, "renamed", stored.Name)
	require.Equal(t, "", stored.Locale)
}
