package container

import (
	"context"

	"go.uber.org/dig"
	"gorm.io/gorm"

	"github.com/Tencent/WeKnora/internal/application/service"
	"github.com/Tencent/WeKnora/internal/handler/session"
	"github.com/Tencent/WeKnora/internal/im"
	octoIM "github.com/Tencent/WeKnora/internal/im/octo"
	"github.com/Tencent/WeKnora/internal/logger"
	"github.com/Tencent/WeKnora/internal/octobusiness"
	"github.com/Tencent/WeKnora/internal/octointegration"
	"github.com/Tencent/WeKnora/internal/router"
	"github.com/Tencent/WeKnora/internal/sandbox"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
)

// Keep product-specific providers in one composition root. A configured
// provider with missing dependencies still fails container construction.
func registerProductExtensions(c *dig.Container) {
	must(c.Provide(service.NewOctoAgentToolExtensions))
	must(c.Decorate(service.WithAgentToolExtensions))
	must(c.Provide(func(db *gorm.DB, sessions interfaces.SessionService, models interfaces.ModelService, knowledge interfaces.KnowledgeService) *octointegration.Handler {
		return octointegration.NewHandler(db).WithOpenFileSource(knowledge).WithEmployeeExperts(sessions, models).
			WithRelayAudienceProbe(octoIM.ProbeRelayAudience).WithRelayBots(octoIM.ListRelayBots).
			WithRelayChannelPolicy(func(cfg map[string]any) bool {
				policy, err := im.ReadOctoTeamPolicy(cfg)
				return err == nil && policy.Mode != types.CollaborationModeOff
			})
	}))
	must(c.Provide(service.NewOctoBusiness))
	must(c.Provide(octobusiness.NewHandler))
	workspace := dig.Group("workspaceRoutes")
	must(c.Provide(router.NewOctoWorkspaceRoutes, workspace))
	must(c.Provide(router.NewOctoChannelRoutes, workspace))
	must(c.Provide(router.NewOctoSessionRoutes, workspace))
	must(c.Provide(router.NewOctoDataSourceRoutes, workspace))
	must(c.Provide(newOctoReportTask, dig.Group("productTasks")))
	must(c.Provide(newOctoIMExtension, dig.Group("imExtensions")))
}

func newOctoReportTask(business *octobusiness.Service) router.ProductTask {
	return router.ProductTask{Name: octobusiness.TypeReportSend, Handle: business.ProcessReportTask}
}

type imExtension struct {
	register func(*im.Service)
	start    func(*im.Service)
	stop     func()
}

// Dig groups are unordered. Extensions must be independent of each other.
// Register every adapter before loading channels, and start background
// work only after the channels have been loaded.
type imExtensions struct {
	dig.In
	Modules []imExtension `group:"imExtensions"`
}

func (e imExtensions) register(s *im.Service) {
	for _, m := range e.Modules {
		m.register(s)
	}
}

func (e imExtensions) start(s *im.Service) {
	for _, m := range e.Modules {
		m.start(s)
	}
}

func (e imExtensions) stop() {
	for i := len(e.Modules) - 1; i >= 0; i-- {
		e.Modules[i].stop()
	}
}

func newOctoIMExtension(db *gorm.DB, business *octobusiness.Service, queue interfaces.TaskEnqueuer,
	sessions *session.Handler, models interfaces.ModelService, collab *service.AgentCollaboration,
	policy *service.TenantSandboxConfigService, skills *service.TenantSkillService,
	files interfaces.FileService, storageResolver interfaces.StorageBackendResolver,
	pinner *service.SessionSandboxPinner, sandboxResolver sandbox.TenantSandboxResolver,
	sandboxMgr sandbox.Manager, knowledge interfaces.KnowledgeService,
) imExtension {
	executor := octoIM.NewOctoProductBotExecutor(collab.Runtime)
	must(collab.Runtime.RegisterExecutor(executor))
	return imExtension{
		register: func(s *im.Service) {
			s.ConfigureOctoPorts(newOctoBusinessPort(db, business), newOctoIntegrationPort(db, knowledge))
			s.ConfigureProductRelayModels(models)
			sessions.SetOctoSessionBridge(s.OctoSessionBridge())
			s.ConfigureIMProjectTurns(service.NewIMProjectTurnManager(
				db, files, storageResolver, pinner, sandboxResolver, sandboxMgr, policy, skills,
			).WithOpenFileSource(knowledge))
			project := func(ctx context.Context, tenant uint64, channelID, agentID string, fileDelivery bool) bool {
				return service.ResolveIMProjectCapability(ctx, db, policy, service.IMProjectCapabilityInput{
					TenantID: tenant, ChannelID: channelID, AgentID: agentID, FileDelivery: fileDelivery,
					Files: files, StorageResolver: storageResolver,
				})
			}
			s.RegisterAdapterFactory("octo", octoIM.NewFactoryWithProductExecutorAndProject(db, executor, project, business))
		},
		start: func(s *im.Service) {
			s.ConfigureOctoReports()
			if err := business.StartReports(context.Background(), queue, models); err != nil {
				logger.Errorf(context.Background(), "Octo reports unavailable: %v", err)
			}
		},
		stop: business.StopReports,
	}
}
