package router

import (
	"errors"

	"github.com/gin-gonic/gin"

	"github.com/Tencent/WeKnora/internal/octobusiness"
	"github.com/Tencent/WeKnora/internal/octointegration"
)

// WorkspaceRoutes receives the authenticated API group and the same guards
// as the built-in handlers, before API-key policies are checked.
type WorkspaceRoutes func(*gin.RouterGroup, *rbacGuards)

// NewOctoWorkspaceRoutes keeps the two related route sets together.
func NewOctoWorkspaceRoutes(
	integration *octointegration.Handler, business *octobusiness.Handler,
) (WorkspaceRoutes, error) {
	if integration == nil || business == nil {
		return nil, errors.New("octo workspace routes require the integration and business handlers")
	}
	return func(v1 *gin.RouterGroup, guards *rbacGuards) {
		RegisterOctoRoutes(v1, integration, guards)
		RegisterOctoBusinessRoutes(v1, business, guards)
	}, nil
}
