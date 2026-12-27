package router

import (
	"errors"

	"github.com/gin-gonic/gin"

	"github.com/Tencent/WeKnora/internal/handler"
)

// NewOctoDataSourceRoutes registers GitHub and local-folder operations together
// with the grant registry that controls which local roots are selectable.
func NewOctoDataSourceRoutes(h *handler.DataSourceHandler, roots *handler.LocalRootHandler) (WorkspaceRoutes, error) {
	if h == nil || roots == nil {
		return nil, errors.New("octo data source routes require the data source and local root handlers")
	}
	return func(v1 *gin.RouterGroup, g *rbacGuards) {
		RegisterLocalSourceRootRoutes(v1, roots, g)

		// Scope preview checks ownership and write access to this particular KB.
		manage := apiKeyManageDataSources(apiKeyFullAccess())
		preview := g.apiKeyGroup(v1.Group("/knowledge-bases/:id/github-document-scope-preview"), manage)
		preview.POST("", g.OwnedKBOrAdmin(), g.KBAccessWrite("id"), h.PreviewGitHubDocumentScope)

		read := g.apiKeyGroup(v1.Group("/knowledge-bases/:id/sources"), apiKeyRetrieve(apiKeyFullAccess()))
		read.GET("", g.Viewer(), g.KBAccessRead("id"), h.SourceSnapshots)
		read.GET("/:source_id/tree", g.Viewer(), g.KBAccessRead("id"), h.SourceSnapshotTree)
		read.GET("/:source_id/read", g.Viewer(), g.KBAccessRead("id"), h.SourceSnapshotRead)
		read.GET("/:source_id/search", g.Viewer(), g.KBAccessRead("id"), h.SourceSnapshotSearch)

		ds := g.apiKeyGroup(v1.Group("/datasource"), manage)
		ds.GET("/local-roots", g.Admin(), h.SourceLocalRoots)
		ds.POST("/github/discover", g.Admin(), h.DiscoverGitHubRepositories)
		ds.POST("/github/batch/scope-preview", g.Admin(), h.PreviewGitHubBatchScope)
		ds.POST("/github/batch", g.Admin(), h.CreateGitHubBatch)
		ds.POST("/github/schedule-migration/preview", g.Admin(), h.PreviewGitHubScheduleMigration)
		ds.POST("/github/schedule-migration/apply", g.Admin(), h.ApplyGitHubScheduleMigration)

		// Native DELETE /:id remains detach-only. Content deletion and restart
		// recovery each require a separate preview and explicit confirmation.
		ds.POST("/:id/delete-preview", g.Admin(), h.PreviewDataSourceDelete)
		ds.POST("/:id/delete", g.Admin(), h.DeleteDataSourceWithMode)
		ds.POST("/:id/restart-recovery/preview", g.Admin(), h.PreviewRestartInterruptedRecovery)
		ds.POST("/:id/restart-recovery", g.Admin(), h.StartRestartInterruptedRecovery)
		ds.GET("/restart-recovery/:run_id", g.Admin(), h.GetRestartInterruptedRecoveryRun)
		ds.GET("/:id/local-deletion-review", g.Admin(), h.LocalDeletionReview)
		ds.POST("/:id/local-deletion-review/confirm", g.Admin(), h.ConfirmLocalDeletionReview)
		ds.GET("/:id/local-files", g.Viewer(), h.LocalFileStates)
		ds.POST("/:id/local-files/unquarantine", g.Admin(), h.LocalUnquarantineFiles)
	}, nil
}
