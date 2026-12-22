package handler

import (
	"context"
	"net/http"

	"github.com/gin-gonic/gin"

	"github.com/Tencent/WeKnora/internal/application/service"
	apperrors "github.com/Tencent/WeKnora/internal/errors"
)

type skillCenterService interface {
	SkillVersions(ctx context.Context, tenant uint64, id string) ([]service.SkillVersionView, error)
	RollbackSkill(ctx context.Context, tenant uint64, id, target, expected string) error
	SkillGrants(ctx context.Context, tenant uint64, id, agent string) ([]service.SkillGrantView, error)
	ChangeSkillGrants(ctx context.Context, tenant uint64, b service.SkillGrantBatch) error
	SkillCollections(ctx context.Context, tenant uint64) ([]service.SkillCollection, error)
	SaveSkillCollection(ctx context.Context, tenant uint64, in service.SkillCollectionInput) (*service.SkillCollection, error)
	DeleteSkillCollection(ctx context.Context, tenant uint64, id string) error
	ApplySkillCollection(ctx context.Context, tenant uint64, id string, in service.SkillCollectionApplyInput) error
}

func (h *SkillHandler) PreviewSkillSuites(c *gin.Context) { h.skillSuites(c, false) }
func (h *SkillHandler) ApplySkillSuites(c *gin.Context)   { h.skillSuites(c, true) }

func (h *SkillHandler) skillSuites(c *gin.Context, apply bool) {
	svc, ok := h.catalog.(interface {
		SkillSuites(context.Context, uint64, service.SkillSuiteRequest, bool) (*service.SkillSuitePlan, error)
	})
	if !ok {
		_ = c.Error(apperrors.NewInternalServerError("skill suites unavailable"))
		return
	}
	limitJSONBody(c, 32<<10)
	var in service.SkillSuiteRequest
	if c.ShouldBindJSON(&in) != nil {
		_ = c.Error(apperrors.NewBadRequestError("invalid suite request"))
		return
	}
	plan, err := svc.SkillSuites(c.Request.Context(), sandboxConfigTenantID(c), in, apply)
	if err != nil {
		respondSkillServiceError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"success": true, "data": plan})
}

func (h *SkillHandler) center(c *gin.Context) skillCenterService {
	svc, _ := h.catalog.(skillCenterService)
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

// SkillCollections lists reviewed skill collections in the caller's workspace.
func (h *SkillHandler) SkillCollections(c *gin.Context) {
	svc := h.center(c)
	if svc == nil {
		return
	}
	rows, err := svc.SkillCollections(c.Request.Context(), sandboxConfigTenantID(c))
	if err != nil {
		respondSkillServiceError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"success": true, "data": rows})
}

// SaveSkillCollection creates or updates a reviewed skill collection snapshot.
func (h *SkillHandler) SaveSkillCollection(c *gin.Context) {
	svc := h.center(c)
	if svc == nil {
		return
	}
	limitJSONBody(c, 32<<10)
	var input service.SkillCollectionInput
	if c.ShouldBindJSON(&input) != nil {
		_ = c.Error(apperrors.NewBadRequestError("invalid skill collection"))
		return
	}
	col, err := svc.SaveSkillCollection(c.Request.Context(), sandboxConfigTenantID(c), input)
	if err != nil {
		respondSkillServiceError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"success": true, "data": col})
}

// DeleteSkillCollection deletes a named skill collection without revoking grants.
func (h *SkillHandler) DeleteSkillCollection(c *gin.Context) {
	svc := h.center(c)
	if svc == nil {
		return
	}
	if err := svc.DeleteSkillCollection(c.Request.Context(), sandboxConfigTenantID(c), c.Param("id")); err != nil {
		respondSkillServiceError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"success": true})
}

// ApplySkillCollection applies one reviewed collection revision onto selected agents.
func (h *SkillHandler) ApplySkillCollection(c *gin.Context) {
	svc := h.center(c)
	if svc == nil {
		return
	}
	limitJSONBody(c, 32<<10)
	var input service.SkillCollectionApplyInput
	if c.ShouldBindJSON(&input) != nil {
		_ = c.Error(apperrors.NewBadRequestError("invalid skill collection apply request"))
		return
	}
	if err := svc.ApplySkillCollection(c.Request.Context(), sandboxConfigTenantID(c), c.Param("id"), input); err != nil {
		respondSkillServiceError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"success": true})
}
