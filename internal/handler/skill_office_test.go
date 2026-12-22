package handler

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/Tencent/WeKnora/internal/sandbox"
)

type officeHandlerStub struct {
	fakeSkillCenter
	calls  int
	tenant uint64
	config string
}

func (s *officeHandlerStub) CheckOfficeEnvironment(_ context.Context, tenant uint64, id string) (sandbox.OfficeProbeResult, error) {
	s.calls++
	s.tenant, s.config = tenant, id
	return sandbox.OfficeProbeResult{Image: "not-public", Failure: "missing_font"}, nil
}

func TestOfficeCheckHandler(t *testing.T) {
	spy := &officeHandlerStub{}
	h := NewSkillHandler(nil, spy, nil)
	r := newSkillCenterRouter(h)
	r.POST("/skills/catalog/office-check/:config_id", h.CheckOfficeEnvironment)
	const url = "/skills/catalog/office-check/office"
	for _, request := range []*http.Request{
		httptest.NewRequest(http.MethodPost, url+"?command=probe", nil),
		httptest.NewRequest(http.MethodPost, url, strings.NewReader(`{"script":"test"}`)),
	} {
		w := httptest.NewRecorder()
		r.ServeHTTP(w, request)
		require.Equal(t, http.StatusBadRequest, w.Code)
	}
	require.Zero(t, spy.calls)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodPost, url, nil))
	require.Equal(t, http.StatusOK, w.Code)
	require.Equal(t, 1, spy.calls)
	require.EqualValues(t, testSkillTenantID, spy.tenant)
	require.Equal(t, "office", spy.config)
	require.Contains(t, w.Body.String(), "missing_font")
	require.NotContains(t, w.Body.String(), "not-public")
}
