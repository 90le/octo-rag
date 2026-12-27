// Package quality implements QA quality review, background analysis, and triage.
package quality

import (
	"github.com/Tencent/WeKnora/internal/octobusiness/shared"
	"gorm.io/gorm"
)

// Service implements QA quality review, background analysis, and triage.
type Service struct {
	*shared.Base
}

// NewService constructs a quality domain service backed by base.
func NewService(base *shared.Base) *Service {
	return &Service{Base: base}
}

func (s *Service) withDB(tx *gorm.DB) *Service {
	return &Service{Base: s.WithDB(tx)}
}
