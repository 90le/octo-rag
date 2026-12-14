package handler

import (
	"github.com/Tencent/WeKnora/internal/errors"
	"github.com/Tencent/WeKnora/internal/middleware"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"github.com/gin-gonic/gin"
)

// This narrows a previously authorized read. Public answers use the publication
// gate unconditionally; only the native KB management view can inspect history.
func canReadManagedKnowledge(c *gin.Context, k *types.Knowledge, svc interfaces.KnowledgeService) bool {
	if k == nil {
		return false
	}
	if k.OctoLifecycle == nil || types.IsCurrentReferenceDocument(k) {
		return true
	}
	ctx := c.Request.Context()
	principal, ok := types.PrincipalFromContext(ctx)
	caller := types.CallerFromContext(ctx)
	if !ok || principal.Type != types.PrincipalWebUser || principal.ID == "" || caller.UserID != principal.ID ||
		types.PrincipalAuthSourceFromContext(ctx) != types.AuthSourceWeb || caller.TenantID == 0 || caller.TenantID != k.TenantID ||
		c.Query("agent_id") != "" || types.HasIMKnowledgeScope(ctx) {
		return false
	}
	if _, key := types.TenantAPIKeyScopeFromContext(ctx); key {
		return false
	}
	if caller.Role.HasPermission(types.TenantRoleAdmin) {
		return true
	}
	if !caller.Role.HasPermission(types.TenantRoleContributor) {
		return false
	}
	if grant, found := middleware.KBAccessFromContext(c); found && grant.KnowledgeBase != nil && grant.KnowledgeBase.ID == k.KnowledgeBaseID && grant.EffectiveTenantID == k.TenantID {
		return grant.KnowledgeBase.CreatorID == principal.ID
	}
	if svc == nil {
		return false
	}
	creator, err := svc.GetOwningKBCreatorID(ctx, k.ID)
	return err == nil && creator == principal.ID
}

func filterManagedKnowledge(c *gin.Context, docs []*types.Knowledge, svc interfaces.KnowledgeService) []*types.Knowledge {
	if docs == nil {
		return nil
	}
	allowed := make([]*types.Knowledge, 0, len(docs))
	for _, doc := range docs {
		if canReadManagedKnowledge(c, doc, svc) {
			allowed = append(allowed, doc)
		}
	}
	return allowed
}

func (h *ChunkHandler) checkChunkDocument(c *gin.Context, id string, chunk *types.Chunk) bool {
	if h.kgService != nil && id != "" {
		k, err := h.kgService.GetKnowledgeByIDOnly(c.Request.Context(), id)
		if err == nil && k != nil && k.ID == id && (chunk == nil || (k.KnowledgeBaseID == chunk.KnowledgeBaseID && k.TenantID == chunk.TenantID)) && canReadManagedKnowledge(c, k, h.kgService) {
			if grant, found := middleware.KBAccessFromContext(c); !found || (grant.KnowledgeBase != nil && grant.KnowledgeBase.ID == k.KnowledgeBaseID && grant.EffectiveTenantID == k.TenantID) {
				return true
			}
		}
	}
	_ = c.Error(errors.NewNotFoundError("Knowledge not found"))
	return false
}
