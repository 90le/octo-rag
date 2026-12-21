package service

import (
	"context"
	"errors"

	"github.com/Tencent/WeKnora/internal/agent/tools"
	"github.com/Tencent/WeKnora/internal/types"
)

// Both QA modes consume the same transport-bound guard. Query may be a
// local filename-based prompt and is never a source of public authority.
func scopedWebSearchEnabled(ctx context.Context, agent *types.CustomAgent, enabled bool) (bool, error) {
	if !enabled || !types.HasIMKnowledgeScope(ctx) {
		return enabled, nil
	}
	if agent == nil || types.IMPublicWebAuthorizer(ctx) == nil {
		return false, errors.New("public web permission is unavailable for this IM scope")
	}
	return tools.WebEgressGuardFromContext(ctx) != nil, nil
}
