package handler

import (
	"encoding/json"
	"io"
	"net/http"

	"github.com/Tencent/WeKnora/internal/errors"
	"github.com/Tencent/WeKnora/internal/logger"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/gin-gonic/gin"
)

// GetTenantDefaultSettings returns the workspace's default model choices.
// Members read it to see which model a feature falls back to; it holds model
// IDs only, never connection details.
func (h *TenantHandler) GetTenantDefaultSettings(c *gin.Context) {
	ctx := c.Request.Context()
	tenant, _ := types.TenantInfoFromContext(ctx)
	tenantID, ok := types.TenantIDFromContext(ctx)
	if !ok || tenantID == 0 || tenant == nil || tenant.ID != tenantID {
		logger.Error(ctx, "Workspace is empty")
		_ = c.Error(errors.NewBadRequestError("Workspace is empty"))
		return
	}
	data := types.DefaultSettings{}
	if tenant.DefaultSettings != nil {
		data = *tenant.DefaultSettings
	}
	data.Normalize()
	c.JSON(http.StatusOK, gin.H{
		"success": true,
		"data":    data,
	})
}

// updateTenantDefaultSettingsInternal replaces the workspace's default model
// choices. Newly selected IDs must be usable models of the slot's type.
// Unchanged stale IDs are allowed so admins can repair slots one at a time;
// an empty ID returns the slot to the deployment default.
func (h *TenantHandler) updateTenantDefaultSettingsInternal(c *gin.Context) {
	ctx := c.Request.Context()

	tenant, _ := types.TenantInfoFromContext(ctx)
	tenantID, ok := types.TenantIDFromContext(ctx)
	if !ok || tenantID == 0 || tenant == nil || tenant.ID != tenantID {
		logger.Error(ctx, "Workspace is empty")
		_ = c.Error(errors.NewBadRequestError("Workspace is empty"))
		return
	}
	var cfg *types.DefaultSettings
	decoder := json.NewDecoder(http.MaxBytesReader(c.Writer, c.Request.Body, 64<<10))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&cfg); err != nil || cfg == nil || decoder.Decode(&struct{}{}) != io.EOF {
		_ = c.Error(errors.NewValidationError("Invalid default settings"))
		return
	}
	cfg.Normalize()

	if h.modelService == nil {
		_ = c.Error(errors.NewServiceUnavailableError("Model service is unavailable"))
		return
	}
	models, err := h.modelService.ListModels(ctx)
	if err != nil {
		logger.ErrorWithFields(ctx, err, nil)
		_ = c.Error(errors.NewInternalServerError("Failed to read models"))
		return
	}
	previous := types.DefaultSettings{}
	if tenant.DefaultSettings != nil {
		previous = *tenant.DefaultSettings
	}
	if err := cfg.ValidateChanges(previous, models); err != nil {
		_ = c.Error(errors.NewBadRequestError(err.Error()))
		return
	}

	if err := h.service.SetDefaultSettings(ctx, tenantID, cfg); err != nil {
		if appErr, ok := errors.IsAppError(err); ok {
			_ = c.Error(appErr)
		} else {
			logger.ErrorWithFields(ctx, err, nil)
			_ = c.Error(errors.NewInternalServerError("Failed to update default settings"))
		}
		return
	}
	c.JSON(http.StatusOK, gin.H{
		"success": true,
		"data":    cfg,
		"message": "Default settings updated successfully",
	})
}
