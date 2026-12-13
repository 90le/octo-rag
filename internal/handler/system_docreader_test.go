package handler

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/Tencent/WeKnora/internal/agent/operations"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type versionInfoReader struct {
	interfaces.DocumentReader
	version  string
	commitID string
	err      error
}

func (r versionInfoReader) GetVersionInfo(context.Context) (string, string, error) {
	return r.version, r.commitID, r.err
}

func TestSystemInfoDocReaderVersionIsOptional(t *testing.T) {
	t.Setenv("RETRIEVE_DRIVER", "")
	op, ok := operations.Builtin().Get("system.get_info")
	require.True(t, ok)
	for _, tt := range []struct {
		name   string
		reader interfaces.DocumentReader
		want   bool
	}{
		{name: "connected", reader: versionInfoReader{version: "0.8.3", commitID: "abcdef0"}, want: true},
		{name: "unavailable", reader: versionInfoReader{
			version: "stale", commitID: "stale", err: errors.New("docreader unavailable"),
		}},
		{name: "legacy reader without GetInfo", reader: struct{ interfaces.DocumentReader }{}},
		{name: "no reader"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			h := &SystemHandler{documentReader: tt.reader}
			r := gin.New()
			r.GET("/api/v1/system/info", h.GetSystemInfo)
			w := httptest.NewRecorder()
			r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/v1/system/info", nil))
			require.Equal(t, http.StatusOK, w.Code, w.Body.String())
			projected, err := op.Project(w.Body.Bytes())
			require.NoError(t, err)
			data, ok := projected.Data.(map[string]any)
			require.True(t, ok)
			if tt.want {
				assert.Equal(t, "0.8.3", data["docreader_version"])
				assert.Equal(t, "abcdef0", data["docreader_commit_id"])
				assert.Contains(t, w.Body.String(), `"docreader_version":"0.8.3"`)
				assert.Contains(t, w.Body.String(), `"docreader_commit_id":"abcdef0"`)
			} else {
				assert.NotContains(t, data, "docreader_version")
				assert.NotContains(t, data, "docreader_commit_id")
				assert.NotContains(t, w.Body.String(), "docreader unavailable")
				assert.NotContains(t, w.Body.String(), `"docreader_version"`)
				assert.NotContains(t, w.Body.String(), `"docreader_commit_id"`)
			}
		})
	}
}
