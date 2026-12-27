// Package reports implements operational reports, schedules, and multi-target deliveries.
package reports

import (
	"context"
	"time"

	"github.com/Tencent/WeKnora/internal/octobusiness/shared"
)

// Service implements operational reports, schedules, and multi-target deliveries.
type Service struct {
	*shared.Base
	SummarizeQuality func(
		ctx context.Context,
		scope *shared.QualityScope,
		template, topic string,
		from, to time.Time,
	) (*shared.OperationalReportQualitySummary, error)
	RunQualityReviews   func(ctx context.Context, models shared.QualityModelResolver) error
	LoadQualityOverview func(ctx context.Context, scopeID string, f shared.QualityFilterV3) (*shared.QualityStatistics, bool, error)
}

// NewService constructs a reports domain service backed by base.
func NewService(base *shared.Base) *Service {
	return &Service{Base: base}
}
