package service

import (
	"context"
	"slices"
	"time"

	"github.com/Tencent/WeKnora/internal/types"
)

type relayModelSnapshot struct {
	id, name string
	updated  time.Time
}

func (s *modelService) relaySnapshot(ctx context.Context, tenant uint64, ids []string) (relayModelSnapshot, error) {
	current, ok := types.TenantIDFromContext(ctx)
	if !ok || current != tenant || tenant == 0 || len(ids) == 0 || ctx.Err() != nil || !types.HasIMKnowledgeScope(ctx) || types.PrincipalAuthSourceFromContext(ctx) != types.AuthSourceIM {
		return relayModelSnapshot{}, ErrModelNotFound
	}
	var modelID string
	for _, id := range ids {
		if id == "" || !types.IMKnowledgeScopeAllows(ctx, id) {
			return relayModelSnapshot{}, ErrModelNotFound
		}
		kb, err := s.kbRepo.GetKnowledgeBaseByIDAndTenant(ctx, id, tenant)
		if err != nil || kb == nil || kb.ID != id || kb.TenantID != tenant || kb.EmbeddingModelID == "" || (modelID != "" && modelID != kb.EmbeddingModelID) {
			return relayModelSnapshot{}, ErrModelNotFound
		}
		modelID = kb.EmbeddingModelID
	}
	m, err := s.repo.GetByID(ctx, tenant, modelID)
	if err != nil || m == nil || m.ID != modelID || m.Name == "" || m.IsBuiltin || m.TenantID != tenant || m.DeletedAt.Valid || m.Status != types.ModelStatusActive || m.Type != types.ModelTypeEmbedding || m.Source != types.ModelSourceLocal {
		return relayModelSnapshot{}, ErrModelNotFound
	}
	return relayModelSnapshot{m.ID, m.Name, m.UpdatedAt}, nil
}

// LocalRelayEmbedder never falls back to a remote provider or the default
// tenant. Lock the model identity for a question, and verify it before use.
func (s *modelService) LocalRelayEmbedder(ctx context.Context, kbs []string) (func(context.Context, []string) ([][]float32, error), error) {
	if s.ollamaService == nil || s.kbRepo == nil || s.repo == nil {
		return nil, ErrModelNotFound
	}
	authority := types.ChannelCollaborationFromContext(ctx)
	if authority == nil || authority.Platform != "octo" || authority.Reauthorize == nil || authority.Reauthorize(ctx) != nil {
		return nil, ErrModelNotFound
	}
	ids := slices.Clone(kbs)
	model, err := s.relaySnapshot(ctx, authority.TenantID, ids)
	if err != nil {
		return nil, err
	}
	return func(call context.Context, texts []string) ([][]float32, error) {
		check := func() error {
			if ctx.Err() != nil || authority.Reauthorize(call) != nil {
				return ErrModelNotFound
			}
			next, e := s.relaySnapshot(call, authority.TenantID, ids)
			if e != nil || model != next {
				return ErrModelNotFound
			}
			return nil
		}
		if check() != nil {
			return nil, ErrModelNotFound
		}
		return s.ollamaService.EmbedInstalledLocal(call, model.name, texts, check)
	}, nil
}
