package router

import (
	"github.com/Tencent/WeKnora/internal/config"
	"github.com/Tencent/WeKnora/internal/middleware"
	"github.com/Tencent/WeKnora/internal/octointegration"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/gin-gonic/gin"
)

// RegisterOctoRoutes exposes authenticated workspace configuration. Public Agent
// tools must not use these routes: native Octo identity mapping is a separate
// integration step. In particular, supplying a scope ID is not authentication.
func RegisterOctoRoutes(r *gin.RouterGroup, h *octointegration.Handler, g *rbacGuards) {
	// Reuse native RBAC but never inherit its legacy log-only rollout mode.
	cfg := config.Config{}
	if g.cfg != nil {
		cfg = *g.cfg
	}
	tenantConfig := config.TenantConfig{}
	if cfg.Tenant != nil {
		tenantConfig = *cfg.Tenant
	}
	enforce := true
	tenantConfig.EnableRBAC = &enforce
	cfg.Tenant = &tenantConfig
	registerEmployeeExpertRoutes(r, h, g)
	// User-facing catalogs enforce their own live, resource-specific grants.
	// No API-key policies are registered for these management endpoints.
	experts := r.Group("/octo/experts", middleware.RequireRole(types.TenantRoleViewer, &cfg), octointegration.WorkspaceRequired)
	experts.GET("", h.ListInternalExperts)
	experts.POST("", h.CreateInternalExpert)
	experts.PUT("/:id", h.UpdateInternalExpert)
	experts.POST("/:id/simulate", h.SimulateInternalExpert)
	experts.POST("/:id/publish", h.PublishInternalExpert)
	experts.POST("/:id/pause", h.PauseInternalExpert)
	experts.GET("/:id/dependencies", h.InternalExpertDependencies)
	teams := r.Group("/octo/team-templates", middleware.RequireRole(types.TenantRoleContributor, &cfg), octointegration.WorkspaceRequired)
	teams.GET("", h.TeamTemplates)
	teams.POST("", h.SaveTeamTemplate)
	teams.GET("/:id", h.TeamTemplate)
	teams.POST("/:id/rollback", h.RollbackTeamTemplate)
	teams.POST("/:id/unshare", h.UnshareTeamTemplate)
	admin := r.Group("/octo", middleware.RequireRole(types.TenantRoleAdmin, &cfg), octointegration.WorkspaceRequired)
	// No API-key route policy is registered: the native API-key gate denies
	// these admin configuration endpoints, including for full-access keys.
	admin.GET("/open-knowledge", h.OpenKnowledge)
	admin.POST("/open-knowledge/preview", h.OpenKnowledge)
	admin.PUT("/open-knowledge", h.OpenKnowledge)
	admin.GET("/scopes", h.List)
	admin.GET("/directory/groups", h.DirectoryGroups)
	admin.GET("/directory/bots", h.DirectoryBots)
	admin.GET("/directory/areas", h.DirectoryAreas)
	admin.GET("/directory/comparison", h.DirectoryComparison)
	admin.GET("/relay/targets", h.RelayTargets)
	admin.GET("/relay/availability", h.RelayAvailability)
	admin.GET("/relay/policies/:kind/:owner_id", h.GetExpertPolicy)
	admin.PUT("/relay/policies/:kind/:owner_id", h.PutExpertPolicy)
	admin.GET("/relay/bots", h.RelayBots)
	admin.POST("/relay/profile/preview", h.PreviewRelayProfile)
	admin.POST("/relay/targets", h.CreateRelayTarget)
	admin.GET("/relay/targets/:target_id/rule", h.RelayRule)
	admin.PUT("/relay/targets/:target_id/rule", h.SaveRelayRule)
	admin.POST("/relay/targets/:target_id/preview", h.PreviewRelayRule)
	admin.POST("/relay/targets/:target_id/preflight", h.PreflightRelayTarget)
	admin.POST("/relay/targets/:target_id/enable", h.EnableRelayTarget)
	admin.GET("/relay/targets/:target_id/operations", h.RelayOperations)
	admin.POST("/relay/targets/:target_id/pause", h.PauseRelayTarget)
	admin.POST("/relay/targets/:target_id/reset-cooldown", h.ResetRelayTargetCooldown)
	admin.GET("/connections", h.Connections)
	admin.POST("/connections/probe", h.ProbeConnection)
	admin.GET("/connections/:account_id/identity", h.ConnectionIdentity)
	admin.GET("/connections/:account_id/available-scopes", h.AvailableScopes)
	admin.PUT("/connections/:account_id/credentials", h.PutConnection)
	admin.POST("/scopes", h.Create)
	admin.POST("/scopes/attach-preview", h.PreviewAttachment)
	admin.GET("/scopes/:scope_id/configuration", h.Configuration)
	admin.POST("/scopes/:scope_id/configuration/preview", h.PreviewConfiguration)
	admin.PUT("/scopes/:scope_id/configuration", h.SaveConfiguration)
	admin.DELETE("/scopes/:scope_id", h.RemoveScope)
	admin.PUT("/scopes/:scope_id", h.Update)
	admin.POST("/scopes/:scope_id/sync", h.SyncName)
	admin.GET("/scopes/:scope_id/members/:uid/role", h.MemberRole)
	admin.GET("/scopes/:scope_id/effective-bindings", h.Effective)
	admin.GET("/scopes/:scope_id/managed-knowledge-bases", h.ManagedKnowledgeBases)
	admin.DELETE("/scopes/:scope_id/managed-knowledge-bases/:id", g.KBAccessWrite("id"), h.RevokeKnowledgeManagement)
	admin.PUT("/scopes/:scope_id/knowledge-bases/:id", g.KBAccessWrite("id"), h.Bind)
	admin.DELETE("/scopes/:scope_id/knowledge-bases/:id", g.KBAccessWrite("id"), h.Unbind)
	admin.GET("/knowledge-bases/:id/documents/:knowledge_id/lifecycle", g.KBAccessWrite("id"), h.KnowledgeLifecycle)
	admin.PUT("/knowledge-bases/:id/documents/:knowledge_id/lifecycle", g.KBAccessWrite("id"), h.KnowledgeLifecycle)
	admin.GET("/knowledge-bases/:id/scopes", g.KBAccessRead("id"), h.Uses)
	admin.GET("/knowledge-bases/:id/effective-scopes", g.KBAccessRead("id"), h.EffectiveUses)
}
