package router

import (
	"net/http"

	"github.com/gin-gonic/gin"

	"github.com/Tencent/WeKnora/internal/octointegration"
	"github.com/Tencent/WeKnora/internal/types"
)

func registerEmployeeExpertRoutes(r *gin.RouterGroup, h *octointegration.Handler, g *rbacGuards) {
	// The capability is necessary but never sufficient: require the signed
	// employee marker even for full-access API keys and workspace owners.
	employee := g.apiKeyGroup(r.Group("/employee", func(c *gin.Context) {
		if _, ok := c.Get(types.EmployeeExpertIdentityKey); !ok {
			c.AbortWithStatus(http.StatusForbidden)
		}
	}), apiKeyRetrieve(apiKeyFullAccess()))
	employee.POST("/experts/ask", h.EmployeeExpert("expert"))
	employee.POST("/teams/delegate", h.EmployeeExpert("team"))
	employee.GET("/tasks/:id", h.EmployeeExpert("query"))
	employee.GET("/tasks/:id/artifacts/:artifact_id", h.EmployeeExpert("download"))
}
