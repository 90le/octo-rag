package handler

import (
	"encoding/json"
	"io"
	"net/http"

	"github.com/gin-gonic/gin"

	"github.com/Tencent/WeKnora/internal/application/service"
	apperrors "github.com/Tencent/WeKnora/internal/errors"
)

// WorkspacePersistence returns stored settings only. It grants no session
// access and never changes the separate workspace script kill switch.
func (h *SandboxConfigHandler) WorkspacePersistence(c *gin.Context) {
	if h.liteHidden(c, false) {
		return
	}
	var edit *service.WorkspacePolicyEdit
	if c.Request.Method == http.MethodPatch || c.Request.Method == http.MethodPost {
		edit = &service.WorkspacePolicyEdit{}
		dec := json.NewDecoder(http.MaxBytesReader(c.Writer, c.Request.Body, 16<<10))
		dec.DisallowUnknownFields()
		if dec.Decode(edit) != nil || dec.Decode(new(any)) != io.EOF {
			_ = c.Error(apperrors.NewBadRequestError("invalid persistence policy request"))
			return
		}
		edit.PreviewOnly = c.Request.Method == http.MethodPost
	}
	data, err := h.service.WorkspacePolicySettings(c.Request.Context(), sandboxConfigTenantID(c), c.Param("id"), edit)
	if err != nil {
		_ = c.Error(err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"success": true, "data": data})
}
