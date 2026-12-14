package session

import (
	"context"
	"encoding/json"
	stderrors "errors"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/Tencent/WeKnora/internal/application/service"
	"github.com/Tencent/WeKnora/internal/errors"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/gin-gonic/gin"
)

func parseArtifactCenter(c *gin.Context, q *types.ArtifactLibraryQuery) error {
	params := c.Request.URL.Query()
	if c.Query("center") != "true" && !params.Has("favorite") && !params.Has("session_id") &&
		!params.Has("message_id") && !params.Has("index") && !params.Has("task") &&
		!params.Has("agent_id") && !params.Has("from") && !params.Has("to") && !params.Has("delivery_state") {
		return nil
	}
	invalid := stderrors.New("invalid artifact center filter")
	f := &types.ArtifactCenterFilter{Task: strings.TrimSpace(c.Query("task")), AgentID: c.Query("agent_id"), DeliveryState: c.Query("delivery_state")}
	if len(f.Task) > 512 || len(f.AgentID) > 128 {
		return invalid
	}
	if raw, ok := c.GetQuery("favorite"); ok {
		if raw != "true" && raw != "false" {
			return invalid
		}
		f.Favorite = raw == "true"
	}
	switch f.DeliveryState {
	case "", "saved", "staged", "sent", "failed", "unknown":
	default:
		return invalid
	}
	for name, dst := range map[string]*time.Time{"from": &f.From, "to": &f.To} {
		if raw, ok := c.GetQuery(name); ok {
			ts, err := time.Parse(time.RFC3339Nano, raw)
			if err != nil {
				return invalid
			}
			*dst = ts.UTC()
		}
	}
	if !f.From.IsZero() && !f.To.IsZero() && f.From.After(f.To) {
		return invalid
	}
	if params.Has("session_id") || params.Has("message_id") || params.Has("index") {
		index, err := strconv.Atoi(c.Query("index"))
		if err != nil || index < 0 || c.Query("session_id") == "" || c.Query("message_id") == "" {
			return invalid
		}
		f.Anchor = &types.ArtifactCoordinate{SessionID: c.Query("session_id"), MessageID: c.Query("message_id"), Index: index}
	}
	q.Center = f
	return nil
}

// SetArtifactFavorite changes only the authenticated Web user's bookmark.
func (h *Handler) SetArtifactFavorite(c *gin.Context) {
	var req struct {
		SessionID string `json:"session_id"`
		MessageID string `json:"message_id"`
		Index     *int   `json:"index"`
		Favorite  *bool  `json:"favorite"`
	}
	decoder := json.NewDecoder(http.MaxBytesReader(c.Writer, c.Request.Body, 4096))
	decoder.DisallowUnknownFields()
	if decoder.Decode(&req) != nil || decoder.Decode(new(any)) != io.EOF || req.SessionID == "" || req.MessageID == "" || req.Favorite == nil || req.Index == nil || *req.Index < 0 {
		_ = c.Error(errors.NewBadRequestError("invalid artifact reference"))
		return
	}
	writer, ok := h.messageService.(interface {
		SetArtifactFavorite(context.Context, types.ArtifactCoordinate, bool) error
	})
	if !ok {
		_ = c.Error(errors.NewNotFoundError("artifact not accessible"))
		return
	}
	addr := types.ArtifactCoordinate{SessionID: req.SessionID, MessageID: req.MessageID, Index: *req.Index}
	if err := writer.SetArtifactFavorite(c.Request.Context(), addr, *req.Favorite); err != nil {
		if stderrors.Is(err, service.ErrArtifactNotFound) {
			_ = c.Error(errors.NewNotFoundError("artifact not accessible"))
		} else {
			_ = c.Error(errors.NewInternalServerError("unable to save artifact favorite"))
		}
		return
	}
	c.JSON(http.StatusOK, gin.H{"success": true, "data": gin.H{"favorite": *req.Favorite}})
}
