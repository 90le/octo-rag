package router

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestReservedWorkspaceDownloadDeniedBeforeOpen(t *testing.T) {
	gin.SetMode(gin.TestMode)
	server := gin.New()
	catalog := &stubResourceCatalog{resource: &types.StoredResource{TenantID: 7, PhysicalPath: "local://7/workspace/project.md"}}
	opens := 0
	storage := &stubFileService{getFile: func(context.Context, string) (io.ReadCloser, error) {
		opens++
		return io.NopCloser(strings.NewReader("must not leak")), nil
	}}
	server.GET("/files", newFileServeHandler(storage, nil, catalog))
	for _, value := range []string{
		catalog.resource.PhysicalPath, "storage://test/local://7/workspace/project.md",
		"local://7/exports/../workspace/project.md", "resource://abcdefghijklmnopqrstuv",
	} {
		req := httptest.NewRequest(http.MethodGet, "/files?file_path="+url.QueryEscape(value), nil)
		ctx := context.WithValue(req.Context(), types.TenantInfoContextKey, &types.Tenant{ID: 7})
		out := httptest.NewRecorder()
		server.ServeHTTP(out, req.WithContext(ctx))
		require.GreaterOrEqual(t, out.Code, 400)
		require.NotContains(t, out.Body.String(), "must not leak")
	}
	require.Zero(t, opens)
}
