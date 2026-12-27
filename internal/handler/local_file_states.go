package handler

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strconv"

	"github.com/Tencent/WeKnora/internal/application/service"
	"github.com/Tencent/WeKnora/internal/datasource/connector/localfolder"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/gin-gonic/gin"
)

// LocalFileStates lists the most recent observations for the current source
// selection. Paths are relative to the granted directory, never host paths.
func (h *DataSourceHandler) LocalFileStates(c *gin.Context) {
	tenant := h.getTenantID(c)
	if tenant == 0 {
		c.JSON(http.StatusUnauthorized, gin.H{"error": "unauthorized"})
		return
	}
	ctx := context.WithValue(c.Request.Context(), types.TenantIDContextKey, tenant)
	if _, status, msg := h.getOwnedDataSource(ctx, tenant, c.Param("id")); status != http.StatusOK {
		c.JSON(status, gin.H{"error": msg})
		return
	}
	offset, err := strconv.Atoi(c.DefaultQuery("offset", "0"))
	if err != nil || offset < 0 || offset > 1000000 {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid offset"})
		return
	}
	service, ok := h.service.(interface {
		ListLocalFileStates(context.Context, string, string, int) (*types.LocalSourceFilePage, error)
	})
	if !ok {
		c.JSON(http.StatusServiceUnavailable, gin.H{"error": "file status unavailable"})
		return
	}
	page, err := service.ListLocalFileStates(ctx, c.Param("id"), c.Query("status"), offset)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "file status unavailable"})
		return
	}
	c.JSON(http.StatusOK, page)
}

// LocalUnquarantineFiles clears persisted backoff/quarantine state for all or
// selected relative paths on a local folder document datasource.
func (h *DataSourceHandler) LocalUnquarantineFiles(c *gin.Context) {
	tenant := h.getTenantID(c)
	if tenant == 0 {
		c.JSON(http.StatusUnauthorized, gin.H{"error": "unauthorized"})
		return
	}
	ctx := context.WithValue(c.Request.Context(), types.TenantIDContextKey, tenant)
	ds, status, msg := h.getOwnedDataSource(ctx, tenant, c.Param("id"))
	if status != http.StatusOK {
		c.JSON(status, gin.H{"error": msg})
		return
	}
	if ds.Type != localfolder.Type {
		c.JSON(http.StatusBadRequest, gin.H{"error": "unquarantine is unavailable"})
		return
	}
	var req struct {
		Paths []string `json:"paths"`
	}
	if c.Request != nil && c.Request.Body != nil {
		if err := c.ShouldBindJSON(&req); err != nil && !errors.Is(err, io.EOF) {
			c.JSON(http.StatusBadRequest, gin.H{"error": "invalid request body"})
			return
		}
	}
	svc, ok := h.service.(interface {
		UnquarantineLocalFiles(context.Context, string, []string) (int, error)
	})
	if !ok {
		c.JSON(http.StatusServiceUnavailable, gin.H{"error": "unquarantine is unavailable"})
		return
	}
	count, err := svc.UnquarantineLocalFiles(ctx, c.Param("id"), req.Paths)
	if err != nil {
		if errors.Is(err, service.ErrLocalUnquarantineSyncRunning) {
			c.JSON(http.StatusConflict, gin.H{"error": err.Error()})
			return
		}
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{
		"success":       true,
		"unquarantined": count,
	})
}
