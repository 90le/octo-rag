package handler

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Tencent/WeKnora/internal/im"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestOctoPermissionPreviewRequest(t *testing.T) {
	router := gin.New()
	router.POST("/channels/:id", NewIMHandler(&im.Service{}).PreviewOctoPermissions)
	for _, body := range []string{
		`{"uid":"employee","scope_id":"group","private":true}`,
		`{"uid":"employee","private":true,"scope_id":""}`,
		`{"uid":"employee","scope_id":"group","tenant_id":7}`,
		`{"uid":"employee","scope_id":"group","AccountID":"other"}`,
		`{"uid":"employee","uid":"other","private":true}`,
		`{"uid":"employee","private":true} {}`,
		`{"uid":"employee","private":null}`,
		`{"uid":"employee","private":"true"}`,
		`{"uid":"employee"}`,
		`{"uid":"employee","private":true}` + strings.Repeat(" ", 4100),
	} {
		w := httptest.NewRecorder()
		router.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/channels/demo", strings.NewReader(body)))
		require.Equal(t, 400, w.Code)
		require.Equal(t, "no-store", w.Header().Get("Cache-Control"))
		require.Empty(t, w.Body.String())
	}
	for _, body := range []string{`{"uid":"employee","scope_id":"room"}`, `{"uid":"employee","private":true}`} {
		w := httptest.NewRecorder()
		router.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/channels/demo", strings.NewReader(body)))
		require.Equal(t, 403, w.Code)
		require.Empty(t, w.Body.String())
	}
}
