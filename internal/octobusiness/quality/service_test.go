package quality

import (
	"testing"

	"github.com/Tencent/WeKnora/internal/octobusiness/shared"
	"github.com/stretchr/testify/require"
)

func TestQualityDefaultsAndQuestionKey(t *testing.T) {
	cfg := QualityDefaults(9)
	require.Equal(t, uint64(9), cfg.TenantID)
	require.Equal(t, 4, cfg.PerRun)
	require.Equal(t, 24, cfg.DailyLimit)
	require.Equal(t, 10, cfg.SamplePercent)
	require.Equal(t, QualityQuestionKey("GEO v1.2?"), QualityQuestionKey("geo  v1.2!"))
	require.NotEqual(t, QualityQuestionKey("GEO v1.2"), QualityQuestionKey("GEO v12"))
}

func TestQualityServiceRequiresConsolePrincipal(t *testing.T) {
	svc := NewService(shared.NewBase(nil, nil, nil, nil))
	_, _, _, _, _, err := svc.LoadQualityRowsV3(t.Context(), "s1", shared.QualityFilterV3{})
	require.ErrorIs(t, err, shared.ErrDenied)
}
