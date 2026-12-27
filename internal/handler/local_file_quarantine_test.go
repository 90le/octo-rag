package handler

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Tencent/WeKnora/internal/application/service"
	"github.com/Tencent/WeKnora/internal/datasource/connector/localfolder"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

type quarantineHandlerService struct {
	*stubDataSourceService
	calledTenant uint64
	calledID     string
	calledPaths  []string
	unqCount     int
	unqErr       error
	filePage     *types.LocalSourceFilePage
	fileErr      error
}

func (s *quarantineHandlerService) UnquarantineLocalFiles(
	ctx context.Context,
	sourceID string,
	paths []string,
) (int, error) {
	s.calledTenant, _ = types.TenantIDFromContext(ctx)
	s.calledID = sourceID
	s.calledPaths = paths
	return s.unqCount, s.unqErr
}

func (s *quarantineHandlerService) ListLocalFileStates(
	ctx context.Context,
	_ string,
	_ string,
	_ int,
) (*types.LocalSourceFilePage, error) {
	s.calledTenant, _ = types.TenantIDFromContext(ctx)
	return s.filePage, s.fileErr
}

func TestLocalUnquarantineHandlerRBACAndOwnership(t *testing.T) {
	gin.SetMode(gin.TestMode)

	newFixture := func(ds *types.DataSource, dsErr error, svc *quarantineHandlerService) (*DataSourceHandler, *quarantineHandlerService) {
		if svc == nil {
			svc = &quarantineHandlerService{}
		}
		svc.stubDataSourceService = &stubDataSourceService{
			getDataSource: func(_ context.Context, _ string) (*types.DataSource, error) {
				if dsErr != nil {
					return nil, dsErr
				}
				return ds, nil
			},
		}
		kb := &stubKBServiceForDS{
			getByID: func(_ context.Context, _ string) (*types.KnowledgeBase, error) {
				return &types.KnowledgeBase{ID: "kb-q", TenantID: 7}, nil
			},
		}
		return NewDataSourceHandler(svc, kb), svc
	}

	invoke := func(h *DataSourceHandler, tenant uint64, body string, withBody bool) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		if tenant != 0 {
			c.Set(types.TenantIDContextKey.String(), tenant)
		}
		c.Params = gin.Params{{Key: "id", Value: "quarantine-src"}}
		if withBody {
			c.Request = httptest.NewRequest(http.MethodPost, "/api/v1/datasource/quarantine-src/local-files/unquarantine", strings.NewReader(body))
			c.Request.Header.Set("Content-Type", "application/json")
		} else {
			c.Request = httptest.NewRequest(http.MethodPost, "/api/v1/datasource/quarantine-src/local-files/unquarantine", nil)
		}
		h.LocalUnquarantineFiles(c)
		return w
	}

	localDS := &types.DataSource{
		ID:              "quarantine-src",
		TenantID:        7,
		KnowledgeBaseID: "kb-q",
		Type:            localfolder.Type,
	}

	t.Run("missing tenant returns 401", func(t *testing.T) {
		h, svc := newFixture(localDS, nil, nil)
		w := invoke(h, 0, "", false)
		require.Equal(t, http.StatusUnauthorized, w.Code)
		require.Zero(t, svc.calledTenant)
	})

	t.Run("cross-tenant returns 403 without calling service", func(t *testing.T) {
		h, svc := newFixture(localDS, nil, nil)
		w := invoke(h, 8, `{"paths":["docs/broken.pdf"]}`, true)
		require.Equal(t, http.StatusForbidden, w.Code)
		require.Zero(t, svc.calledTenant)
	})

	t.Run("missing datasource returns 404", func(t *testing.T) {
		h, svc := newFixture(nil, context.DeadlineExceeded, nil)
		w := invoke(h, 7, "", false)
		require.Equal(t, http.StatusNotFound, w.Code)
		require.Zero(t, svc.calledTenant)
	})

	t.Run("non-local-folder datasource returns 400", func(t *testing.T) {
		feishuDS := &types.DataSource{
			ID:              "quarantine-src",
			TenantID:        7,
			KnowledgeBaseID: "kb-q",
			Type:            types.ConnectorTypeFeishu,
		}
		h, svc := newFixture(feishuDS, nil, nil)
		w := invoke(h, 7, "", false)
		require.Equal(t, http.StatusBadRequest, w.Code)
		require.Zero(t, svc.calledTenant)
	})

	t.Run("running sync conflict returns 409", func(t *testing.T) {
		h, _ := newFixture(localDS, nil, &quarantineHandlerService{
			unqErr: service.ErrLocalUnquarantineSyncRunning,
		})
		w := invoke(h, 7, `{}`, true)
		require.Equal(t, http.StatusConflict, w.Code)
	})

	t.Run("invalid JSON body returns 400", func(t *testing.T) {
		h, svc := newFixture(localDS, nil, nil)
		w := invoke(h, 7, `{invalid`, true)
		require.Equal(t, http.StatusBadRequest, w.Code)
		require.Zero(t, svc.calledTenant)
	})

	t.Run("empty body unquarantines all with 200", func(t *testing.T) {
		h, svc := newFixture(localDS, nil, &quarantineHandlerService{unqCount: 2})
		w := invoke(h, 7, "", false)
		require.Equal(t, http.StatusOK, w.Code)
		require.EqualValues(t, 7, svc.calledTenant)
		require.Equal(t, "quarantine-src", svc.calledID)
		require.Nil(t, svc.calledPaths)

		var resp struct {
			Success       bool `json:"success"`
			Unquarantined int  `json:"unquarantined"`
		}
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
		require.True(t, resp.Success)
		require.Equal(t, 2, resp.Unquarantined)
	})

	t.Run("specific paths unquarantine returns 200", func(t *testing.T) {
		h, svc := newFixture(localDS, nil, &quarantineHandlerService{unqCount: 1})
		w := invoke(h, 7, `{"paths":["docs/broken.pdf"]}`, true)
		require.Equal(t, http.StatusOK, w.Code)
		require.Equal(t, []string{"docs/broken.pdf"}, svc.calledPaths)

		var resp map[string]any
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
		require.Equal(t, true, resp["success"])
		require.EqualValues(t, 1, resp["unquarantined"])
	})
}

func TestLocalFileStatesSurfacesQuarantineFields(t *testing.T) {
	gin.SetMode(gin.TestMode)
	retryAt := time.Date(2026, 12, 27, 15, 30, 0, 0, time.UTC)
	ds := &types.DataSource{
		ID:              "quarantine-src",
		TenantID:        7,
		KnowledgeBaseID: "kb-q",
		Type:            localfolder.Type,
	}
	svc := &quarantineHandlerService{
		stubDataSourceService: &stubDataSourceService{
			getDataSource: func(_ context.Context, _ string) (*types.DataSource, error) {
				return ds, nil
			},
		},
		filePage: &types.LocalSourceFilePage{
			Items: []types.LocalSourceFileState{
				{
					Path:        "docs/broken.pdf",
					Status:      "failed",
					Reason:      "document_parse_failed",
					Quarantined: true,
					FailCount:   3,
				},
				{
					Path:        "docs/backoff.pdf",
					Status:      "failed",
					Reason:      "vector_index_failed",
					FailCount:   1,
					NextRetryAt: &retryAt,
				},
			},
			Counts: map[string]int64{"failed": 2},
		},
	}
	kb := &stubKBServiceForDS{
		getByID: func(_ context.Context, _ string) (*types.KnowledgeBase, error) {
			return &types.KnowledgeBase{ID: "kb-q", TenantID: 7}, nil
		},
	}
	h := NewDataSourceHandler(svc, kb)

	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Set(types.TenantIDContextKey.String(), uint64(7))
	c.Params = gin.Params{{Key: "id", Value: "quarantine-src"}}
	c.Request = httptest.NewRequest(http.MethodGet, "/api/v1/datasource/quarantine-src/local-files", nil)
	h.LocalFileStates(c)

	require.Equal(t, http.StatusOK, w.Code)
	var page types.LocalSourceFilePage
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &page))
	require.Len(t, page.Items, 2)
	require.True(t, page.Items[0].Quarantined)
	require.Equal(t, 3, page.Items[0].FailCount)
	require.Nil(t, page.Items[0].NextRetryAt)
	require.False(t, page.Items[1].Quarantined)
	require.Equal(t, 1, page.Items[1].FailCount)
	require.NotNil(t, page.Items[1].NextRetryAt)
	require.True(t, retryAt.Equal(*page.Items[1].NextRetryAt))
}
