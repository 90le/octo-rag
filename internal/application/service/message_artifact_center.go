package service

import (
	"context"
	"errors"

	"github.com/Tencent/WeKnora/internal/types"
	"gorm.io/gorm"
)

// SetArtifactFavorite uses the same Web identity as channel downloads, never
// an agent's execution tenant, a supplied user ID or a full-access API key.
func (s *messageService) SetArtifactFavorite(ctx context.Context, addr types.ArtifactCoordinate, favorite bool) error {
	owner := artifactWebOwnerID(ctx)
	repo, ok := s.messageRepo.(interface {
		SetArtifactFavorite(context.Context, uint64, string, types.ArtifactCoordinate, bool) error
	})
	if !ok || owner == "" || owner != types.SessionOwnerIDFromContext(ctx) || addr.SessionID == "" || addr.MessageID == "" || addr.Index < 0 {
		return ErrArtifactNotFound
	}
	err := repo.SetArtifactFavorite(ctx, types.MustTenantIDFromContext(ctx), owner, addr, favorite)
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return ErrArtifactNotFound
	}
	return err
}
