package handler

import (
	"net/http"

	"github.com/gin-gonic/gin"

	"github.com/Tencent/WeKnora/internal/application/service"
	apperrors "github.com/Tencent/WeKnora/internal/errors"
)

func (h *SkillHandler) center(c *gin.Context) *service.TenantSkillService {
	svc, _ := h.catalog.(*service.TenantSkillService)
	if svc == nil {
		_ = c.Error(apperrors.NewInternalServerError("skill center unavailable"))
	}
	return svc
}

// SkillVersions returns version history for one workspace catalog entry.
func (h *SkillHandler) SkillVersions(c *gin.Context) {
	svc := h.center(c)
	if svc == nil {
		return
	}
	versions, err := svc.SkillVersions(c.Request.Context(), sandboxConfigTenantID(c), c.Param("id"))
	if err != nil {
		respondSkillServiceError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"success": true, "data": versions})
}

// RollbackSkill requests a catalog rollback guarded by the expected current digest.
func (h *SkillHandler) RollbackSkill(c *gin.Context) {
	svc := h.center(c)
	if svc == nil {
		return
	}
	var input struct {
		BundleSHA256   string `json:"bundle_sha256"`
		ExpectedSHA256 string `json:"expected_sha256"`
	}
	limitJSONBody(c, skillSourceJSONMaxBytes)
	if c.ShouldBindJSON(&input) != nil {
		_ = c.Error(apperrors.NewBadRequestError("invalid skill rollback"))
		return
	}
	if err := svc.RollbackSkill(c.Request.Context(), sandboxConfigTenantID(c), c.Param("id"), input.BundleSHA256, input.ExpectedSHA256); err != nil {
		respondSkillServiceError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"success": true})
}

// SkillGrants returns approvals filtered by catalog entry or agent.
func (h *SkillHandler) SkillGrants(c *gin.Context) {
	svc := h.center(c)
	if svc == nil {
		return
	}
	rows, err := svc.SkillGrants(c.Request.Context(), sandboxConfigTenantID(c), c.Param("id"), c.Query("agent_id"))
	if err != nil {
		respondSkillServiceError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"success": true, "data": rows})
}

// ChangeSkillGrants submits an administrator's batch of version-specific approvals or revocations.
func (h *SkillHandler) ChangeSkillGrants(c *gin.Context) {
	svc := h.center(c)
	if svc == nil {
		return
	}
	limitJSONBody(c, 32<<10)
	var input service.SkillGrantBatch
	if c.ShouldBindJSON(&input) != nil {
		_ = c.Error(apperrors.NewBadRequestError("invalid skill grant"))
		return
	}
	if err := svc.ChangeSkillGrants(c.Request.Context(), sandboxConfigTenantID(c), input); err != nil {
		respondSkillServiceError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"success": true})
}
