package container

import (
	"testing"

	"github.com/Tencent/WeKnora/internal/application/repository"
	"github.com/Tencent/WeKnora/internal/application/service"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"
	"go.uber.org/dig"
)

type wikiIngestDependencies struct {
	dig.In
	Progress interfaces.WikiIngestProgressRepository
	Handler  interfaces.TaskHandler `name:"wikiIngest"`
}

func TestWikiIngestWiring(t *testing.T) {
	c := BuildContainer(dig.New(dig.DryRun(true)))
	require.NoError(t, c.Invoke(func(wikiIngestDependencies) {}))

	// DryRun checks the production graph but does not execute constructors.
	pending := repository.NewTaskPendingOpsRepository(nil)
	progress, ok := pending.(interfaces.WikiIngestProgressRepository)
	require.True(t, ok)
	require.NotNil(t, progress)
	type inputs struct {
		dig.Out
		interfaces.SystemSettingService
		interfaces.WikiPageService
		interfaces.KnowledgeBaseService
		interfaces.KnowledgeService
		interfaces.KnowledgeRepository
		interfaces.ChunkRepository
		interfaces.ModelService
		interfaces.TaskEnqueuer
		interfaces.AuditLogService
		interfaces.TaskPendingOpsRepository
		interfaces.WikiIngestProgressRepository
		interfaces.TaskDeadLetterRepository
		Redis *redis.Client
		service.SpanTracker
	}
	for _, missing := range []bool{false, true} {
		c := dig.New()
		require.NoError(t, c.Provide(func() inputs {
			deps := inputs{TaskPendingOpsRepository: pending}
			if !missing {
				deps.WikiIngestProgressRepository = progress
			}
			return deps
		}))
		require.NoError(t, c.Provide(service.NewWikiIngestService, dig.Name("wikiIngest")))
		err := c.Invoke(func(deps wikiIngestDependencies) {
			require.NotNil(t, deps.Handler)
			require.Same(t, progress, deps.Progress)
		})
		if missing {
			require.ErrorContains(t, err, "wiki ingest service: progress repository is required")
		} else {
			require.NoError(t, err)
		}
	}
}
