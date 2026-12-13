package session

import (
	"context"

	"github.com/Tencent/WeKnora/internal/types"
)

// sessionForResponse keeps user-specific permissions off the service's session.
// The optional bridge adds provenance. Continuing a conversation must still
// follow the same access rules when reply routing is not installed.
func (h *Handler) sessionForResponse(ctx context.Context, session *types.Session) *types.Session {
	if session == nil || session.IMPlatform != "octo" {
		return session
	}
	result := *session
	result.IMOrigin = nil
	result.CanContinue = h.canOperateOctoSession(ctx, session.ID)
	if h.octoBridge != nil {
		origins := h.octoBridge.ResolveSessionOrigins(ctx, session.TenantID, []string{session.ID})
		if origin := origins[session.ID]; origin != nil {
			detail := *origin
			detail.CanReplyOcto = result.CanContinue
			result.IMOrigin = &detail
		}
	}
	return &result
}

// This is an additional check. Neither the owner lookup (which matches
// empty user IDs) nor a history binding grants console access. Both detail
// and delivery still require an independent successful GetSession.
func (h *Handler) canContinueOctoChat(ctx context.Context, id string) bool {
	checker, ok := h.messageService.(interface {
		CheckChannelChatAccess(context.Context, string) error
	})
	if !ok {
		return false
	}
	owned, err := h.sessionService.GetOwnedSession(ctx, id)
	if err != nil || owned == nil || owned.ID != id {
		return false
	}
	return checker.CheckChannelChatAccess(ctx, id) == nil
}

// decorateSessionList resolves badges in one batch per tenant, never per
// session. The detail and send endpoints check permissions independently.
func (h *Handler) decorateSessionList(ctx context.Context, items []*types.SessionListItem) {
	if h.octoBridge == nil {
		return
	}
	batches := make(map[uint64][]*types.SessionListItem)
	for _, item := range items {
		if item != nil && item.IMPlatform == "octo" && item.TenantID != 0 && item.ID != "" {
			batches[item.TenantID] = append(batches[item.TenantID], item)
		}
	}
	for tenant, batch := range batches {
		ids := make([]string, len(batch))
		for i, item := range batch {
			ids[i] = item.ID
		}
		origins := h.octoBridge.ResolveSessionOrigins(ctx, tenant, ids)
		for _, item := range batch {
			item.IMOrigin = origins[item.ID]
		}
	}
}
