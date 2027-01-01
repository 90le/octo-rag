package service

import (
	"context"
	"errors"

	"github.com/Tencent/WeKnora/internal/agent/tools"
	"github.com/Tencent/WeKnora/internal/application/repository"
	"github.com/Tencent/WeKnora/internal/datasource"
	githubConnector "github.com/Tencent/WeKnora/internal/datasource/connector/github"
	"github.com/Tencent/WeKnora/internal/octobusiness"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"gorm.io/gorm"
)

// NewOctoAgentToolExtensions binds native knowledge dependencies at startup.
// Admission and authorization remain specific to each agent turn.
func NewOctoAgentToolExtensions(
	db *gorm.DB, kbs interfaces.KnowledgeBaseService, knowledge interfaces.KnowledgeService,
	connectors *datasource.ConnectorRegistry,
) (AgentToolExtensions, error) {
	if db == nil || kbs == nil || knowledge == nil || connectors == nil {
		return AgentToolExtensions{}, errors.New("registering Octo agent tools requires a database, knowledge services and a connector registry")
	}
	releases := githubConnector.NewReleaseCatalogCache()
	return AgentToolExtensions{
		knowledge: map[string]func(types.SearchTargets) types.Tool{
			tools.ToolSourceBrowse: func(targets types.SearchTargets) types.Tool {
				reader := &DataSourceService{
					dsRepo:            repository.NewDataSourceRepository(db),
					kbService:         kbs,
					connectorRegistry: connectors,
				}
				return tools.NewSourceBrowseTool(reader, kbs, targets)
			},
			tools.ToolGitHubReleaseLookup: func(targets types.SearchTargets) types.Tool {
				return tools.NewGitHubReleaseLookupTool(
					repository.NewDataSourceRepository(db), kbs, targets, releases, nil,
				)
			},
		},
		groups: map[string]func() []types.Tool{
			octobusiness.ToolGroupKnowledgeOperations: func() []types.Tool {
				// Do not inject the administrative singleton. The IM bridge
				// configures report and manual-delivery callbacks on it.
				return octobusiness.NewTools(NewOctoBusiness(db, kbs, knowledge))
			},
		},
		decorate: octobusiness.TrackRetrieval,
		forTurn: func(ctx context.Context) (visible, deferred []types.Tool) {
			turnTools := types.IMTurnToolsFromContext(ctx)
			if !octobusiness.HasFileDeliverySink(ctx) {
				if len(turnTools) == 0 {
					return nil, nil
				}
				return turnTools, nil
			}
			var artifactTools []types.Tool
			if octobusiness.ValidateSessionArtifactsAccess(ctx) == nil {
				artifactTools = octobusiness.SessionArtifactTools(ctx)
			}
			if p, ok := octobusiness.PrincipalFromContext(ctx); ok && p.AllowOriginalDelivery && !p.AllowFileDelivery && !p.AllowGeneratedFiles {
				visible = append(visible, artifactTools...)
				visible = append(visible, turnTools...)
				if len(visible) == 0 {
					return nil, nil
				}
				return visible, nil
			}
			visible = []types.Tool{octobusiness.NewFileDeliveryTool()}
			if len(artifactTools) > 0 {
				visible = append(visible, artifactTools...)
			}
			if len(turnTools) > 0 {
				visible = append(visible, turnTools...)
			}
			return visible,
				[]types.Tool{octobusiness.NewLegacyMarkdownFileTool()}
		},
	}, nil
}

func setTurnCitationRenderingEnabled(ctx context.Context, enabled bool) {
	octobusiness.SetCitationRenderingEnabled(ctx, enabled)
}

func recordTurnWikiEvidence(ctx context.Context, evidence []types.WikiReadEvidence) {
	octobusiness.RecordWikiEvidence(ctx, evidence)
}

func recordTurnDocumentEvidence(ctx context.Context, evidence []types.DocumentReadEvidence) {
	octobusiness.RecordDocumentEvidence(ctx, evidence)
}
