package session

import (
	"bytes"
	"context"
	"encoding/json"
	stderrors "errors"
	"io"
	"net/http"
	"unicode/utf8"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"

	"github.com/Tencent/WeKnora/internal/agent/collaboration"
	"github.com/Tencent/WeKnora/internal/application/service"
	"github.com/Tencent/WeKnora/internal/errors"
	"github.com/Tencent/WeKnora/internal/types"
)

// CollaborationControls exposes only the scoped web projection and task actions.
type CollaborationControls interface {
	CollaborationSnapshot(ctx context.Context, sessionID, groupID string) (collaboration.StatusSnapshot, error)
	ControlCollaborationTask(
		ctx context.Context, sessionID, groupID, taskID string, cmd service.CollaborationTaskControl,
	) (collaboration.StatusSnapshot, error)
}

// SetCollaborationControls binds web controls without exposing the raw runtime.
func (h *Handler) SetCollaborationControls(controls CollaborationControls) {
	h.collaborationControls = controls
}

func (h *Handler) collaborationTarget(c *gin.Context) (string, string, bool) {
	c.Header("Cache-Control", "private, no-store")
	ctx := c.Request.Context()
	if !types.HasDirectWebPrincipal(ctx) || types.PrincipalAuthSourceFromContext(ctx) != types.AuthSourceWeb {
		_ = c.Error(errors.NewForbiddenError("Collaboration controls require a signed-in web user"))
		return "", "", false
	}
	if h.collaborationControls == nil {
		_ = c.Error(errors.NewNotFoundError("Collaboration unavailable"))
		return "", "", false
	}
	sessionID, groupID := paramSessionID(c), c.Param("group_id")
	if !collaborationID(sessionID) || !collaborationID(groupID) {
		_ = c.Error(errors.NewBadRequestError("Invalid collaboration target"))
		return "", "", false
	}
	return sessionID, groupID, true
}

func collaborationID(id string) bool {
	return len(id) == 36 && uuid.Validate(id) == nil
}

// GetCollaboration refreshes one task panel after a reconnect or stale control.
func (h *Handler) GetCollaboration(c *gin.Context) {
	sessionID, groupID, ok := h.collaborationTarget(c)
	if !ok {
		return
	}
	view, err := h.collaborationControls.CollaborationSnapshot(c.Request.Context(), sessionID, groupID)
	writeCollaborationResponse(c, view, err)
}

// ControlCollaborationTask applies an action once to the observed run.
func (h *Handler) ControlCollaborationTask(c *gin.Context) {
	sessionID, groupID, ok := h.collaborationTarget(c)
	if !ok {
		return
	}
	taskID := c.Param("task_id")
	var cmd service.CollaborationTaskControl
	if !collaborationID(taskID) || !decodeCollaborationControl(c, &cmd) {
		_ = c.Error(errors.NewBadRequestError("Invalid collaboration control"))
		return
	}
	view, err := h.collaborationControls.ControlCollaborationTask(c.Request.Context(), sessionID, groupID, taskID, cmd)
	writeCollaborationResponse(c, view, err)
}

// CancelCollaborationGroup accepts only the last observed revision.
// The caller cannot supply an owner, recipients or task IDs.
func (h *Handler) CancelCollaborationGroup(c *gin.Context) {
	sessionID, groupID, ok := h.collaborationTarget(c)
	if !ok {
		return
	}
	controls, ok := h.collaborationControls.(interface {
		CancelCollaborationGroup(context.Context, string, string, int64) (collaboration.StatusSnapshot, error)
	})
	if !ok {
		_ = c.Error(errors.NewNotFoundError("Collaboration unavailable"))
		return
	}
	var expected *int64
	if !decodeControlFields(controlBody(c), map[string]any{"expected": &expected}) || expected == nil || *expected < 0 {
		_ = c.Error(errors.NewBadRequestError("Invalid collaboration revision"))
		return
	}
	view, err := controls.CancelCollaborationGroup(c.Request.Context(), sessionID, groupID, *expected)
	writeCollaborationResponse(c, view, err)
}

// ReviseCollaborationGoals accepts a structured narrowing instruction only.
// Missing keep and no_files are different from deliberate [] and false.
func (h *Handler) ReviseCollaborationGoals(c *gin.Context) {
	sessionID, groupID, ok := h.collaborationTarget(c)
	if !ok {
		return
	}
	controls, ok := h.collaborationControls.(interface {
		ReviseCollaborationGoals(context.Context, string, string, collaboration.GoalRevision) (collaboration.StatusSnapshot, error)
	})
	if !ok {
		_ = c.Error(errors.NewNotFoundError("Collaboration unavailable"))
		return
	}
	var cmd collaboration.GoalRevision
	if !decodeGoalRevision(c, &cmd) {
		_ = c.Error(errors.NewBadRequestError("Invalid goal revision"))
		return
	}
	view, err := controls.ReviseCollaborationGoals(c.Request.Context(), sessionID, groupID, cmd)
	writeCollaborationResponse(c, view, err)
}

func decodeGoalRevision(c *gin.Context, cmd *collaboration.GoalRevision) bool {
	var expected *int64
	var noFiles *bool
	var refs []json.RawMessage
	if !decodeControlFields(controlBody(c), map[string]any{
		"request_id": &cmd.RequestID, "expected": &expected, "goal": &cmd.Goal, "keep": &refs, "no_files": &noFiles,
	}) || !collaborationID(cmd.RequestID) || expected == nil || *expected < 0 || noFiles == nil || refs == nil ||
		len(refs) > types.MaxCollaborationMembers || collaboration.ValidateControl("takeover", cmd.Goal) != nil {
		return false
	}
	cmd.Expected, cmd.NoFiles = *expected, *noFiles
	for _, raw := range refs {
		var ref collaboration.RunRef
		if !decodeControlFields(raw, map[string]any{"task_id": &ref.TaskID, "run_id": &ref.RunID}) ||
			!collaborationID(ref.TaskID) || !collaborationID(ref.RunID) {
			return false
		}
		cmd.Keep = append(cmd.Keep, ref)
	}
	return true
}

func decodeCollaborationControl(c *gin.Context, cmd *service.CollaborationTaskControl) bool {
	return decodeControlFields(controlBody(c), map[string]any{
		"run_id": &cmd.RunID, "control_version": &cmd.ControlVersion, "action": &cmd.Action, "content": &cmd.Content,
	}) && collaborationID(cmd.RunID) && cmd.ControlVersion != nil && *cmd.ControlVersion >= 0 &&
		collaboration.ValidateControl(cmd.Action, cmd.Content) == nil
}

// Allow JSON escapes for the full 16,000-byte takeover, with a bounded body
// even on chunked requests. Reject duplicate or unknown fields, including
// attempts to provide the user, workspace or an approval decision.
func controlBody(c *gin.Context) []byte {
	if c.Request.Body == nil {
		return nil
	}
	raw, err := io.ReadAll(http.MaxBytesReader(c.Writer, c.Request.Body, 100<<10))
	if err != nil || !utf8.Valid(raw) || !json.Valid(raw) {
		return nil
	}
	return raw
}

func decodeControlFields(raw []byte, fields map[string]any) bool {
	dec := json.NewDecoder(bytes.NewReader(raw))
	if first, err := dec.Token(); err != nil || first != json.Delim('{') {
		return false
	}
	for dec.More() {
		key, err := dec.Token()
		name, ok := key.(string)
		if err != nil || !ok || fields[name] == nil || dec.Decode(fields[name]) != nil {
			return false
		}
		delete(fields, name)
	}
	return true
}

func writeCollaborationResponse(c *gin.Context, view collaboration.StatusSnapshot, err error) {
	switch {
	case err == nil:
		c.JSON(http.StatusOK, gin.H{"success": true, "data": view})
	case stderrors.Is(err, collaboration.ErrScope):
		_ = c.Error(errors.NewNotFoundError("Collaboration unavailable"))
	case stderrors.Is(err, collaboration.ErrInvalidControl):
		_ = c.Error(errors.NewBadRequestError("Invalid collaboration control"))
	case stderrors.Is(err, collaboration.ErrHistoryLimit):
		_ = c.Error(errors.NewConflictError("Collaboration limit reached"))
	case stderrors.Is(err, collaboration.ErrConflict), stderrors.Is(err, collaboration.ErrClosed):
		_ = c.Error(errors.NewConflictError("Task state changed, refresh the collaboration"))
	default:
		_ = c.Error(errors.NewInternalServerError("Collaboration temporarily unavailable"))
	}
}
