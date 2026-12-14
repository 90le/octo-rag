package repository

import (
	"context"

	"github.com/Tencent/WeKnora/internal/types"
)

// IsReferencedByKnowledgeBase accepts only explicit bindings to live documents.
// Text mentioning a handle or physical path is never ownership evidence.
func (r *resourceRepository) IsReferencedByKnowledgeBase(
	ctx context.Context, tenantID uint64, kbID, resourceID string,
) (bool, error) {
	if kbID == "" {
		return false, nil
	}
	return r.isBoundToLiveKnowledge(ctx, tenantID, resourceID, kbID)
}

// IsReferencedByTenantKnowledgeBase accepts only explicit bindings to a live
// document of any KB in the tenant. It answers "does this workspace own the
// file through knowledge?", which is the widest scope a caller may grant
// without naming a KB.
func (r *resourceRepository) IsReferencedByTenantKnowledgeBase(
	ctx context.Context, tenantID uint64, resourceID string,
) (bool, error) {
	return r.isBoundToLiveKnowledge(ctx, tenantID, resourceID, "")
}

// isBoundToLiveKnowledge requires a knowledge-owned binding whose knowledge
// document and knowledge base are both live. kbID == "" accepts any live KB of
// the tenant; the KB join stays either way so a deleted KB never authorizes.
func (r *resourceRepository) isBoundToLiveKnowledge(
	ctx context.Context, tenantID uint64, resourceID, kbID string,
) (bool, error) {
	if tenantID == 0 || resourceID == "" {
		return false, nil
	}
	query := r.db.WithContext(ctx).Table("resource_bindings AS b").
		Joins("JOIN knowledges AS k ON k.id = b.owner_id AND k.tenant_id = b.tenant_id").
		Joins("JOIN knowledge_bases AS kb ON kb.id = k.knowledge_base_id "+
			"AND kb.tenant_id = k.tenant_id AND kb.deleted_at IS NULL").
		Where("b.resource_id = ? AND b.owner_type = ? AND b.tenant_id = ? AND k.deleted_at IS NULL",
			resourceID, types.ResourceOwnerKnowledge, tenantID)
	// Editor requests may reference draft attachments, but public embed
	// channels can only serve files from published knowledge.
	channel, _ := ctx.Value(types.EmbedChannelContextKey).(*types.EmbedChannel)
	if channel != nil && channel.TenantID != tenantID {
		return false, nil
	}
	if channel != nil || kbID == "" {
		query = query.Where("k.enable_status = ? AND k.parse_status = ?", "enabled", types.ParseStatusCompleted)
	}
	if kbID != "" {
		query = query.Where("k.knowledge_base_id = ?", kbID)
	}
	var docs []*types.Knowledge
	if err := query.Select("k.*").Scan(&docs).Error; err != nil {
		return false, err
	}
	for _, doc := range docs {
		if doc.OctoLifecycle == nil || types.IsCurrentReferenceDocument(doc) {
			return true, nil
		}
	}
	return false, nil
}

func (r *resourceRepository) GetMessageFileBindings(
	ctx context.Context, tenantID uint64, resourceID, messageID string,
) (*types.MessageFileBindings, error) {
	result := &types.MessageFileBindings{}
	if tenantID == 0 || resourceID == "" {
		return result, nil
	}
	q := r.db.WithContext(ctx).Table("resource_bindings AS b").
		Joins("JOIN knowledges AS k ON k.id = b.owner_id AND k.tenant_id = b.tenant_id").
		Joins("JOIN knowledge_bases AS kb ON kb.id = k.knowledge_base_id "+
			"AND kb.tenant_id = k.tenant_id AND kb.deleted_at IS NULL").
		Where("b.resource_id = ? AND b.owner_type = ? AND b.tenant_id = ? AND k.deleted_at IS NULL",
			resourceID, types.ResourceOwnerKnowledge, tenantID)
	if types.HasIMKnowledgeScope(ctx) {
		q = q.Where("k.enable_status = ? AND k.parse_status = ?", "enabled", types.ParseStatusCompleted)
	}
	var docs []*types.Knowledge
	err := q.Select("k.*").Scan(&docs).Error
	if err != nil {
		return nil, err
	}
	seen := map[string]bool{}
	for _, doc := range docs {
		if !seen[doc.KnowledgeBaseID] && (doc.OctoLifecycle == nil || types.IsCurrentReferenceDocument(doc)) {
			result.KnowledgeBaseIDs = append(result.KnowledgeBaseIDs, doc.KnowledgeBaseID)
			seen[doc.KnowledgeBaseID] = true
		}
	}
	if messageID != "" {
		var count int64
		err = r.db.WithContext(ctx).Model(&types.ResourceBinding{}).
			Where("resource_id = ? AND tenant_id = ? AND owner_type = ? AND owner_id = ? AND relation = ?",
				resourceID, tenantID, types.ResourceOwnerMessage, messageID, types.ResourceRelationArtifact).
			Count(&count).Error
		if err != nil {
			return nil, err
		}
		result.MessageArtifact = count > 0
	}
	return result, nil
}

// ManagedKnowledgeFile checks current document state for generic resource URLs.
// Unlike an exact KB route, a raw URL cannot identify which alias authorized
// the request, so one stale managed source blocks that ambiguous URL.
func (r *resourceRepository) ManagedKnowledgeFile(ctx context.Context, tenant uint64, refs, ids []string) (bool, bool, error) {
	q := r.db.WithContext(ctx).Table("knowledges AS k").Where("k.tenant_id = ? AND k.octo_lifecycle IS NOT NULL", tenant)
	if len(ids) > 0 {
		owners := r.db.WithContext(ctx).Table("resource_bindings").Select("owner_id").Where("tenant_id = ? AND owner_type = ? AND resource_id IN ?", tenant, types.ResourceOwnerKnowledge, ids)
		q = q.Where("(k.file_path IN ? OR k.id IN (?))", refs, owners)
	} else {
		q = q.Where("k.file_path IN ?", refs)
	}
	var docs []*types.Knowledge
	if err := q.Select("k.*").Scan(&docs).Error; err != nil {
		return false, false, err
	}
	for _, doc := range docs {
		if !types.IsCurrentReferenceDocument(doc) {
			return true, false, nil
		}
	}
	return len(docs) > 0, true, nil
}
