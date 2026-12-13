package session

import (
	"context"
	"encoding/json"
	stderrors "errors"
	"io"
	"net/http"

	"github.com/gin-gonic/gin"

	"github.com/Tencent/WeKnora/internal/application/service"
	"github.com/Tencent/WeKnora/internal/errors"
	"github.com/Tencent/WeKnora/internal/logger"
	"github.com/Tencent/WeKnora/internal/types"
	secutils "github.com/Tencent/WeKnora/internal/utils"
)

// HostApprovalModes reads and switches the Lite host approval mode of one
// session. Nil outside Lite, where the routes answer 404.
type HostApprovalModes interface {
	SessionApprovalMode(ctx context.Context, sessionID string) (mode, defaultMode string)
	SetSessionApprovalMode(ctx context.Context, sessionID, mode string) error
}

type hostApprovalModeBody struct {
	Mode string `json:"mode"`
}

// hostApprovalModeMaxBodyBytes bounds the mode switch body, which is one enum
// field. Match the limit on other small session settings.
const hostApprovalModeMaxBodyBytes = 4 << 10

// Reading a mode preserves the console's read scope. Neither reading nor
// changing Lite settings is available on an IM history, even to its owner.
func (h *Handler) checkHostModeSession(c *gin.Context) (string, bool) {
	return h.lookupHostModeSession(c, false)
}

func (h *Handler) checkOwnedHostModeSession(c *gin.Context) (string, bool) {
	return h.lookupHostModeSession(c, true)
}

func (h *Handler) lookupHostModeSession(c *gin.Context, write bool) (string, bool) {
	ctx := c.Request.Context()
	if h.hostModes == nil {
		_ = c.Error(errors.NewNotFoundError("host approval mode is only available in Octo Lite"))
		return "", false
	}
	if !types.CanManageHostApprovals(ctx) {
		_ = c.Error(errors.NewForbiddenError("host approval mode requires a signed-in user"))
		return "", false
	}
	id := secutils.SanitizeForLog(c.Param("id"))
	if id == "" {
		_ = c.Error(errors.NewBadRequestError(errors.ErrInvalidSessionID.Error()))
		return "", false
	}
	var err error
	if write {
		_, err = service.OwnedWebSandboxSession(ctx, h.sessionService, id)
	} else {
		var session *types.Session
		session, err = h.sessionService.GetSession(ctx, id)
		if err == nil && (types.IsIMSandboxTurn(ctx) || !types.SessionAllowsWebSandbox(session)) {
			err = errors.ErrSessionNotFound
		}
	}
	if err != nil {
		if stderrors.Is(err, errors.ErrSessionNotFound) {
			_ = c.Error(errors.NewNotFoundError(err.Error()))
			return "", false
		}
		logger.ErrorWithFields(ctx, err, nil)
		_ = c.Error(errors.NewInternalServerError(err.Error()))
		return "", false
	}
	return id, true
}

// GetHostApprovalMode returns the session's host approval mode and the default.
func (h *Handler) GetHostApprovalMode(c *gin.Context) {
	id, ok := h.checkHostModeSession(c)
	if !ok {
		return
	}
	mode, def := h.hostModes.SessionApprovalMode(c.Request.Context(), id)
	c.JSON(http.StatusOK, gin.H{"success": true, "data": gin.H{"mode": mode, "default": def}})
}

// SetHostApprovalMode switches the session's host approval mode.
func (h *Handler) SetHostApprovalMode(c *gin.Context) {
	id, ok := h.checkOwnedHostModeSession(c)
	if !ok {
		return
	}
	// Read through EOF under the limit, including trailing bytes on chunked
	// requests. Apply the setting only after validating the entire document.
	if c.Request.Body == nil {
		_ = c.Error(errors.NewBadRequestError("missing request body"))
		return
	}
	raw, err := io.ReadAll(http.MaxBytesReader(c.Writer, c.Request.Body, hostApprovalModeMaxBodyBytes))
	if err != nil {
		var tooLarge *http.MaxBytesError
		if stderrors.As(err, &tooLarge) {
			_ = c.Error(errors.NewBadRequestError("request body is too large"))
			return
		}
		_ = c.Error(errors.NewBadRequestError("cannot read request body"))
		return
	}
	var body hostApprovalModeBody
	if err := json.Unmarshal(raw, &body); err != nil {
		_ = c.Error(errors.NewBadRequestError("invalid request body"))
		return
	}
	switch body.Mode {
	case "ask", "auto":
	case "full":
		_ = c.Error(errors.NewBadRequestError("approval mode \"full\" is not available yet"))
		return
	default:
		_ = c.Error(errors.NewBadRequestError("mode must be ask or auto"))
		return
	}
	ctx := c.Request.Context()
	if err := h.hostModes.SetSessionApprovalMode(ctx, id, body.Mode); err != nil {
		logger.ErrorWithFields(ctx, err, nil)
		_ = c.Error(errors.NewInternalServerError(err.Error()))
		return
	}
	logger.Infof(ctx, "[LocalSandbox] approval mode session=%s mode=%s", id, body.Mode)
	mode, def := h.hostModes.SessionApprovalMode(ctx, id)
	c.JSON(http.StatusOK, gin.H{"success": true, "data": gin.H{"mode": mode, "default": def}})
}
