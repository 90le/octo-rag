package octo

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/require"
	"gorm.io/gorm"

	"github.com/Tencent/WeKnora/internal/im"
	"github.com/Tencent/WeKnora/internal/octobusiness"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
)

func newTestOctoBusinessPort(db *gorm.DB, business *octobusiness.Service) im.OctoBusinessPort {
	return NewBusinessPort(db, business)
}

func newTestOctoIntegrationPort(db *gorm.DB, knowledge interfaces.KnowledgeService) im.OctoIntegrationPort {
	return NewIntegrationPort(db, knowledge)
}

func TestBusinessReportSinkPropagatesMutatedFilename(t *testing.T) {
	t.Parallel()
	sink := toBusinessReportSink(func(_ context.Context, dto *im.OctoReportArtifact) error {
		if dto != nil {
			dto.Name += ".zip"
		}
		return nil
	})
	artifact := &octobusiness.ReportArtifact{
		Name:        "summary.html",
		Content:     "<html/>",
		ContentType: "text/html",
	}
	require.NoError(t, sink(context.Background(), artifact))
	require.Equal(t, "summary.html.zip", artifact.Name)
	require.NoError(t, sink(context.Background(), nil))
}

func TestScheduledPrincipalPreservesRevocationError(t *testing.T) {
	t.Parallel()
	a, s := scheduledAdapter(t)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"group_no":"group","short_id":"2098355867442221056","status":1}`))
	}))
	t.Cleanup(server.Close)
	a.api.base = server.URL
	ctx, err := a.ReportContext(t.Context(), s)
	require.NoError(t, err)
	p, ok := octobusiness.PrincipalFromContext(ctx)
	require.True(t, ok)
	require.NoError(t, a.db.Exec("UPDATE im_channels SET enabled=0").Error)
	_, err = p.Validate(ctx)
	require.ErrorIs(t, err, im.ErrOctoDenied)
	require.ErrorIs(t, err, im.ReportAccessError("channel"))
	_, err = renderOctoReportMarkdown(nil)
	require.ErrorIs(t, err, im.ErrOctoInvalid)
}
