package handler

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/Tencent/WeKnora/internal/application/repository"
	apperrors "github.com/Tencent/WeKnora/internal/errors"
	"github.com/Tencent/WeKnora/internal/middleware"
	"github.com/Tencent/WeKnora/internal/octointegration"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

type kbDeleteServiceStub struct {
	interfaces.KnowledgeBaseService
	kb        *types.KnowledgeBase
	deletes   int
	deleteErr error
}

func (s *kbDeleteServiceStub) GetKnowledgeBaseByID(context.Context, string) (*types.KnowledgeBase, error) {
	return s.kb, nil
}

func (s *kbDeleteServiceStub) DeleteKnowledgeBase(context.Context, string) error {
	s.deletes++
	return s.deleteErr
}

type octoScopeImpactStub struct {
	uses  []octointegration.EffectiveUse
	err   error
	calls int
}

func (s *octoScopeImpactStub) EffectiveUses(_ context.Context, _ uint64, _ string) ([]octointegration.EffectiveUse, error) {
	s.calls++
	return s.uses, s.err
}

func deleteKnowledgeBaseTestResponse(svc *kbDeleteServiceStub, impact octoScopeImpactReader) *httptest.ResponseRecorder {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.Use(middleware.ErrorHandler(), func(c *gin.Context) {
		c.Set(types.TenantIDContextKey.String(), uint64(1))
		c.Set(types.UserIDContextKey.String(), "owner")
		c.Next()
	})
	r.DELETE("/knowledge-bases/:id", (&KnowledgeBaseHandler{service: svc, octoScopeImpact: impact}).DeleteKnowledgeBase)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodDelete, "/knowledge-bases/kb", nil))
	return w
}

func TestKBDeleteBlocksEveryOctoDependencyType(t *testing.T) {
	for _, mode := range []string{"direct", "inherited", "none"} {
		t.Run(mode, func(t *testing.T) {
			svc := &kbDeleteServiceStub{kb: &types.KnowledgeBase{ID: "kb", TenantID: 1, Name: "Product"}}
			impact := &octoScopeImpactStub{uses: []octointegration.EffectiveUse{{ScopeID: "scope", QueryMode: mode, CanManage: mode == "none"}}}
			w := deleteKnowledgeBaseTestResponse(svc, impact)
			require.Equal(t, http.StatusConflict, w.Code, w.Body.String())
			require.Contains(t, w.Body.String(), "解绑")
			require.Contains(t, w.Body.String(), "撤销")
			require.Equal(t, 1, impact.calls)
			require.Zero(t, svc.deletes)
		})
	}
}

func TestKBDeleteAllowsUnreferencedKBAndFailsClosedOnImpactError(t *testing.T) {
	svc := &kbDeleteServiceStub{kb: &types.KnowledgeBase{ID: "kb", TenantID: 1, Name: "Product"}}
	impact := &octoScopeImpactStub{}
	w := deleteKnowledgeBaseTestResponse(svc, impact)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	require.Equal(t, 1, svc.deletes)

	svc.deletes = 0
	impact.err = errors.New("database unavailable")
	w = deleteKnowledgeBaseTestResponse(svc, impact)
	require.Equal(t, http.StatusInternalServerError, w.Code, w.Body.String())
	require.Zero(t, svc.deletes)
	w = deleteKnowledgeBaseTestResponse(svc, nil)
	require.Equal(t, http.StatusInternalServerError, w.Code, w.Body.String())
	require.Zero(t, svc.deletes)
}

func TestKBDeleteChecksOwnershipBeforeOctoImpact(t *testing.T) {
	svc := &kbDeleteServiceStub{kb: &types.KnowledgeBase{ID: "kb", TenantID: 2, Name: "Foreign"}}
	impact := &octoScopeImpactStub{uses: []octointegration.EffectiveUse{{ScopeID: "private", QueryMode: "direct"}}}
	w := deleteKnowledgeBaseTestResponse(svc, impact)
	require.Equal(t, http.StatusForbidden, w.Code, w.Body.String())
	require.Zero(t, impact.calls, "foreign Octo scope metadata must not be read")
	require.Zero(t, svc.deletes)
}

func TestKBDeleteMapsConcurrentOctoDependencyToConflict(t *testing.T) {
	svc := &kbDeleteServiceStub{kb: &types.KnowledgeBase{ID: "kb", TenantID: 1, Name: "Product"}, deleteErr: repository.ErrKnowledgeBaseInUse}
	impact := &octoScopeImpactStub{}
	w := deleteKnowledgeBaseTestResponse(svc, impact)
	require.Equal(t, http.StatusConflict, w.Code, w.Body.String())
	require.Contains(t, w.Body.String(), "撤销维护授权")
	require.Equal(t, 1, impact.calls)
	require.Equal(t, 1, svc.deletes)
}

func TestDeleteKnowledgeBaseForwardsBindingErrors(t *testing.T) {
	rejected := apperrors.NewBadRequestError("Migrate the retired storage binding")
	for _, tc := range []struct {
		name   string
		err    error
		status int
	}{
		{"retired backend", rejected, http.StatusBadRequest},
		{"wrapped binding error", fmt.Errorf("preflight: %w", rejected), http.StatusBadRequest},
		{"unexpected error", errors.New("private database details"), http.StatusInternalServerError},
		{"concurrent dependency", repository.ErrKnowledgeBaseInUse, http.StatusConflict},
	} {
		t.Run(tc.name, func(t *testing.T) {
			svc := &kbDeleteServiceStub{kb: &types.KnowledgeBase{ID: "kb", TenantID: 1, Name: "Product"}, deleteErr: tc.err}
			w := deleteKnowledgeBaseTestResponse(svc, &octoScopeImpactStub{})
			require.Equal(t, tc.status, w.Code, w.Body.String())
			require.Equal(t, 1, svc.deletes)
			require.NotContains(t, w.Body.String(), "private database details")
			if tc.status == http.StatusBadRequest {
				require.Contains(t, w.Body.String(), rejected.Message)
			}
		})
	}
}

func TestDeleteKnowledgeBaseRequiresRestrictedVisibility(t *testing.T) {
	svc := &kbDeleteServiceStub{kb: &types.KnowledgeBase{ID: "kb", TenantID: 1, IMVisibility: types.KBIMVisibilityTenantPublic}}
	impact := &octoScopeImpactStub{}
	result := deleteKnowledgeBaseTestResponse(svc, impact)
	require.Equal(t, http.StatusConflict, result.Code)
	require.Contains(t, result.Body.String(), "restricted")
	require.Zero(t, svc.deletes)
	svc.kb.IMVisibility = types.KBIMVisibilityRestricted
	svc.deleteErr = repository.ErrKnowledgeBaseTenantPublic
	result = deleteKnowledgeBaseTestResponse(svc, impact)
	require.Equal(t, http.StatusConflict, result.Code)
	require.Contains(t, result.Body.String(), "restricted")
	svc.deleteErr = nil
	require.Equal(t, http.StatusOK, deleteKnowledgeBaseTestResponse(svc, impact).Code)
}
