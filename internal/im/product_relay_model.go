package im

import (
	"context"
	"slices"
	"sync"
	"time"

	"github.com/Tencent/WeKnora/internal/types/interfaces"
)

// Optional so deployments without a trusted local model retain rule routing.
type relayModelService interface {
	LocalRelayEmbedder(context.Context, []string) (func(context.Context, []string) ([][]float32, error), error)
}

// ConfigureRelayModels installs the local ranking model resolver.
func (s *Service) ConfigureRelayModels(models interfaces.ModelService) {
	s.relayModels, _ = models.(relayModelService)
}

type relayEmbedFunc func(context.Context, []string) ([][]float32, error)

func (f relayEmbedFunc) BatchEmbed(ctx context.Context, input []string) ([][]float32, error) {
	return f(ctx, input)
}

// Resolve once on the first semantic miss. Workers cannot replace the
// original user's authority with their own context or select another model.
func (t *productRelayTurn) relayEmbedder(origin context.Context, models relayModelService, kbs []string) relayEmbedFunc {
	ids := slices.Clone(kbs)
	resolve := sync.OnceValues(func() (func(context.Context, []string) ([][]float32, error), error) {
		return models.LocalRelayEmbedder(origin, ids)
	})
	return func(caller context.Context, texts []string) ([][]float32, error) {
		if caller.Err() != nil || origin.Err() != nil {
			return nil, ErrScopeDenied
		}
		ctx, cancel := context.WithTimeout(origin, 5*time.Second)
		defer cancel()
		stop := context.AfterFunc(caller, cancel)
		defer stop()
		if t.recheck(ctx) != nil {
			return nil, ErrScopeDenied
		}
		embed, err := resolve()
		if err != nil || embed == nil {
			return nil, ErrScopeDenied
		}
		return embed(ctx, texts)
	}
}
