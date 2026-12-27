// Package delivery implements Octo configuration, managed documents, proposals,
// artifact delivery, retrieval tracking, and source evidence verification.
package delivery

import (
	"context"

	"github.com/Tencent/WeKnora/internal/octobusiness/shared"
)

// Configuration exposes only current conversation targets, including delegated
// assets that are no longer bound for retrieval. Listing their names never adds
// them to a retrieval scope or changes a binding.
func (s *Service) Configuration(ctx context.Context) (*shared.Configuration, error) {
	p, err := shared.CurrentPrincipal(ctx)
	if err != nil {
		return nil, err
	}
	load := func(ids []string) ([]shared.KnowledgeTarget, error) {
		rows := []shared.KnowledgeTarget{}
		if len(ids) == 0 {
			return rows, nil
		}
		err := s.DB.WithContext(ctx).Table("knowledge_bases").Select("id AS knowledge_base_id, name").Where("tenant_id = ? AND id IN ? AND deleted_at IS NULL", p.TenantID, ids).Order("name, id").Scan(&rows).Error
		return rows, err
	}
	readable, err := load(p.KnowledgeBaseIDs)
	if err != nil {
		return nil, err
	}
	manageable, err := load(p.ManageKnowledgeBaseIDs)
	if err != nil {
		return nil, err
	}
	return &shared.Configuration{
		CanCreateKnowledgeBase:   p.CanCreateKnowledgeBase,
		ScopeID:                  p.ScopeID,
		ScopeName:                p.ScopeName,
		GroupID:                  p.GroupID,
		SubareaID:                p.SubareaID,
		IsDirect:                 p.IsDirect,
		CanManageScope:           p.CanManageScope,
		ReadableKnowledgeBases:   readable,
		ManageableKnowledgeBases: manageable,
	}, nil
}
