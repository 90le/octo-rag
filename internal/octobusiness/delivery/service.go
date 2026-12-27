package delivery

import (
	"context"

	"github.com/Tencent/WeKnora/internal/octobusiness/shared"
)

// Service implements configuration, managed documents, proposals, file/artifact
// delivery, retrieval tracking, and source evidence verification.
type Service struct {
	*shared.Base
	ConfirmIssue func(context.Context, shared.Principal, *shared.Proposal, bool) error
}

// NewService constructs a delivery domain service backed by base.
func NewService(base *shared.Base) *Service {
	return &Service{Base: base}
}
