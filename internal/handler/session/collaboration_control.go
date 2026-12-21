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

// CancelCollaborationRequest documents the strict group cancellation body.
// These schemas describe required wire fields, including explicit zero,
// empty-array and false values accepted by the custom decoders.
type CancelCollaborationRequest struct {
	// Current group revision from the snapshot.
	Expected int64 `json:"expected" binding:"required" minimum:"0"`
}

// CollaborationRunRef identifies an unchanged execution to retain.
type CollaborationRunRef struct {
	TaskID string `json:"task_id" binding:"required" format:"uuid"`
	RunID  string `json:"run_id" binding:"required" format:"uuid"`
}

// ReviseCollaborationRequest can narrow an existing plan only.
type ReviseCollaborationRequest struct {
	RequestID string `json:"request_id" binding:"required" format:"uuid"`
	// Current plan_revision, independent of group revision and task control_version.
	Expected int64                 `json:"expected" binding:"required" minimum:"0"`
	Goal     string                `json:"goal" binding:"required"`
	Keep     []CollaborationRunRef `json:"keep" binding:"required"`
	NoFiles  bool                  `json:"no_files" binding:"required"`
}

// ControlCollaborationRequest applies only to the displayed task execution.
type ControlCollaborationRequest struct {
	RunID          string `json:"run_id" binding:"required" format:"uuid"`
	ControlVersion int64  `json:"control_version" binding:"required" minimum:"0"`
	Action         string `json:"action" binding:"required" enums:"pause,resume,retry,takeover"`
	Content        string `json:"content,omitempty"`
}

// GetCollaboration refreshes one task panel after a reconnect or stale control.
// @Summary      读取 Web 协作进度
// @Description  仅限已登录的 Web 会话所有者。断线或控制冲突后重新读取。任务 error 仅返回 cancelled、timed_out、output_limit、budget_exhausted、uncertain 或 failed 等公开原因码。usage 仅在会话所有者仍有管理员权限时可见。
// @Tags         协作
// @Produce      json
// @Param        id path string true "会话 UUID" format(uuid)
// @Param        group_id path string true "协作组 UUID" format(uuid)
// @Success      200 {object} object{success=boolean,data=collaboration.StatusSnapshot} "公开快照，不含租约、委派正文、模型配置或原始工具结果"
// @Header       200 {string} Cache-Control "private, no-store"
// @Failure      400 {object} object{success=boolean,error=errors.AppError} "目标或请求格式无效"
// @Failure      401 {object} object{error=string} "未登录"
// @Failure      403 {object} object{success=boolean,error=errors.AppError} "需要直接登录的 Web 用户"
// @Failure      404 {object} object{success=boolean,error=errors.AppError} "协作不可用或不在当前会话范围内"
// @Failure      500 {object} object{success=boolean,error=errors.AppError} "协作暂不可用"
// @Security     Bearer
// @Router       /sessions/{id}/collaboration/{group_id} [get]
func (h *Handler) GetCollaboration(c *gin.Context) {
	sessionID, groupID, ok := h.collaborationTarget(c)
	if !ok {
		return
	}
	view, err := h.collaborationControls.CollaborationSnapshot(c.Request.Context(), sessionID, groupID)
	writeCollaborationResponse(c, view, err)
}

// ControlCollaborationTask applies an action once to the observed run.
// @Summary      控制协作任务的当前运行
// @Description  仅限已登录的 Web 会话所有者。仅可选择当前任务 actions 内的操作。run_id 和 control_version 必须匹配当前运行。仅 takeover 需要非空 content，最多 16000 个 UTF-8 字节。此入口不能代答审批。
// @Tags         协作
// @Produce      json
// @Param        session_id path string true "会话 UUID" format(uuid)
// @Param        group_id path string true "协作组 UUID" format(uuid)
// @Param        task_id path string true "任务 UUID" format(uuid)
// @Accept       json
// @Param        request body ControlCollaborationRequest true "UTF-8 JSON，最多 100 KiB，拒绝重复或未知字段"
// @Success      200 {object} object{success=boolean,data=collaboration.StatusSnapshot} "公开快照，不含租约、委派正文、模型配置或原始工具结果"
// @Header       200 {string} Cache-Control "private, no-store"
// @Failure      400 {object} object{success=boolean,error=errors.AppError} "目标或请求格式无效"
// @Failure      401 {object} object{error=string} "未登录"
// @Failure      403 {object} object{success=boolean,error=errors.AppError} "需要直接登录的 Web 用户"
// @Failure      404 {object} object{success=boolean,error=errors.AppError} "协作不可用或不在当前会话范围内"
// @Failure      409 {object} object{success=boolean,error=errors.AppError} "状态已变化、协作已结束或已达限制，请先重新获取快照"
// @Failure      500 {object} object{success=boolean,error=errors.AppError} "协作暂不可用"
// @Security     Bearer
// @Router       /sessions/{session_id}/collaboration/{group_id}/tasks/{task_id}/control [post]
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
// @Summary      取消当前协作组
// @Description  仅限已登录的 Web 会话所有者。expected 必须是当前快照的 revision。仅在 can_cancel 为真时可取消。
// @Tags         协作
// @Produce      json
// @Param        session_id path string true "会话 UUID" format(uuid)
// @Param        group_id path string true "协作组 UUID" format(uuid)
// @Accept       json
// @Param        request body CancelCollaborationRequest true "UTF-8 JSON，最多 100 KiB，拒绝重复或未知字段"
// @Success      200 {object} object{success=boolean,data=collaboration.StatusSnapshot} "公开快照，不含租约、委派正文、模型配置或原始工具结果"
// @Header       200 {string} Cache-Control "private, no-store"
// @Failure      400 {object} object{success=boolean,error=errors.AppError} "目标或请求格式无效"
// @Failure      401 {object} object{error=string} "未登录"
// @Failure      403 {object} object{success=boolean,error=errors.AppError} "需要直接登录的 Web 用户"
// @Failure      404 {object} object{success=boolean,error=errors.AppError} "协作不可用或不在当前会话范围内"
// @Failure      409 {object} object{success=boolean,error=errors.AppError} "状态已变化、协作已结束或已达限制，请先重新获取快照"
// @Failure      500 {object} object{success=boolean,error=errors.AppError} "协作暂不可用"
// @Security     Bearer
// @Router       /sessions/{session_id}/collaboration/{group_id}/cancel [post]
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
// @Summary      收窄协作目标
// @Description  仅限已登录的 Web 会话所有者。仅在 can_revise_goals 为真时可修订。expected 取 plan_revision。request_id 是幂等 UUID，重试须沿用原内容。goal 非空且不超过 16000 个 UTF-8 字节。keep 最多保留 16 个运行，空数组表示撤回所有委派。no_files 必填，已禁止交付文件后不能重新开启。
// @Tags         协作
// @Produce      json
// @Param        session_id path string true "会话 UUID" format(uuid)
// @Param        group_id path string true "协作组 UUID" format(uuid)
// @Accept       json
// @Param        request body ReviseCollaborationRequest true "UTF-8 JSON，最多 100 KiB，拒绝重复或未知字段"
// @Success      200 {object} object{success=boolean,data=collaboration.StatusSnapshot} "公开快照，不含租约、委派正文、模型配置或原始工具结果"
// @Header       200 {string} Cache-Control "private, no-store"
// @Failure      400 {object} object{success=boolean,error=errors.AppError} "目标或请求格式无效"
// @Failure      401 {object} object{error=string} "未登录"
// @Failure      403 {object} object{success=boolean,error=errors.AppError} "需要直接登录的 Web 用户"
// @Failure      404 {object} object{success=boolean,error=errors.AppError} "协作不可用或不在当前会话范围内"
// @Failure      409 {object} object{success=boolean,error=errors.AppError} "状态已变化、协作已结束或已达限制，请先重新获取快照"
// @Failure      500 {object} object{success=boolean,error=errors.AppError} "协作暂不可用"
// @Security     Bearer
// @Router       /sessions/{session_id}/collaboration/{group_id}/goals [post]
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
