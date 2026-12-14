package service

import (
	"context"
	"testing"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"github.com/stretchr/testify/require"
)

type artifactFavoriteRepository struct {
	interfaces.MessageRepository
	calls int
}

func (r *artifactFavoriteRepository) SetArtifactFavorite(_ context.Context, tenant uint64, user string, addr types.ArtifactCoordinate, favorite bool) error {
	if tenant == 7 && user == "alice" && addr.MessageID == "m" && favorite {
		r.calls++
	}
	return nil
}

func TestArtifactCenterWebIdentity(t *testing.T) {
	repo := &artifactFavoriteRepository{}
	s := &messageService{messageRepo: repo}
	ctx := context.WithValue(t.Context(), types.TenantIDContextKey, uint64(7))
	ctx = context.WithValue(ctx, types.UserIDContextKey, "alice")
	web := types.WithPrincipal(ctx, types.Principal{Type: types.PrincipalWebUser, ID: "alice"})
	a := types.ArtifactCoordinate{SessionID: "s", MessageID: "m"}
	require.NoError(t, s.SetArtifactFavorite(web, a, true))
	for _, bad := range []context.Context{
		ctx, types.WithExecutionTenant(web, 8), types.WithPrincipal(ctx, types.Principal{Type: types.PrincipalWebUser, ID: "bob"}),
		types.WithPrincipal(ctx, types.Principal{Type: types.PrincipalIMUser, ID: "alice"}),
	} {
		require.ErrorIs(t, s.SetArtifactFavorite(bad, a, true), ErrArtifactNotFound)
	}
	require.Equal(t, 1, repo.calls)
}
