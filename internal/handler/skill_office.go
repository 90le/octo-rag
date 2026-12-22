package handler

import (
	"context"
	"net/http"

	apperrors "github.com/Tencent/WeKnora/internal/errors"
	"github.com/Tencent/WeKnora/internal/sandbox"
	"github.com/gin-gonic/gin"
)

// CheckOfficeEnvironment runs the platform's fixed offline check only.
func (h *SkillHandler) CheckOfficeEnvironment(c *gin.Context) {
	service, ok := h.catalog.(interface {
		CheckOfficeEnvironment(context.Context, uint64, string) (sandbox.OfficeProbeResult, error)
	})
	if !ok {
		_ = c.Error(apperrors.NewInternalServerError("office check unavailable"))
		return
	}
	id := c.Param("config_id")
	if id == "" || len(id) > 36 || c.Request.ContentLength != 0 || c.Request.URL.RawQuery != "" {
		_ = c.Error(apperrors.NewBadRequestError("only the sandbox config identifier is accepted"))
		return
	}
	result, err := service.CheckOfficeEnvironment(c.Request.Context(), sandboxConfigTenantID(c), id)
	if err != nil {
		respondSkillServiceError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"success": true, "data": result})
}
