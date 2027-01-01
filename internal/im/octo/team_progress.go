package octo

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/Tencent/WeKnora/internal/im"
	"github.com/Tencent/WeKnora/internal/im/octo/format"
	"github.com/Tencent/WeKnora/internal/types"
)

const teamProgressKey = "octo_progress_team"

var _ im.TeamProgress = (*progressCard)(nil)

// TeamProgressVisible reports whether a team card is visible in this conversation.
func (p *progressCard) TeamProgressVisible() bool {
	return p.visible.Load()
}

// Only this bounded projection may be saved with the card in the inbox.
// Runtime identifiers are useful for ordering while the turn is live, but
// are not action tokens and must never appear in a group-visible payload.
type teamProgress struct {
	FirstIssue, StopReason  string `json:",omitempty"`
	TaskID                  string
	ShowNames, ShowTools    bool
	Tasks                   []types.ChannelCollaborationTask
	References, Attachments int
	StartedAt, FinishedAt   time.Time
	Outcome                 im.ProcessingResult
	HasResult               bool
	Partial                 bool
	PlanRevision            int64

	groupID     string
	revision    int64
	interrupted bool
}

func newTeamProgress(cfg im.TeamProgressConfig, now time.Time) *teamProgress {
	t := &teamProgress{
		TaskID: cfg.TaskID, StartedAt: now, References: -1, Attachments: -1,
		ShowNames: cfg.Policy.ShowNames, ShowTools: cfg.Policy.ShowTools,
	}
	for _, name := range cfg.PlannedNames {
		t.Tasks = append(t.Tasks, types.ChannelCollaborationTask{Name: name, Status: "queued"})
	}
	t.sanitize()
	return t
}

func (t *teamProgress) sanitize() {
	t.FirstIssue = types.PublicTeamIssue(t.FirstIssue)
	t.StopReason = types.PublicTeamIssue(t.StopReason)
	for i, task := range t.Tasks {
		task = task.Public(types.OctoTeamRoleLabel)
		task.ID, task.RunID, task.Role = "", "", ""
		if !t.ShowNames {
			task.Name = ""
		}
		if !t.ShowTools {
			task.ToolName, task.Phase = "", ""
		}
		t.Tasks[i] = task
	}
}

func readTeamProgress(raw string) *teamProgress {
	var t teamProgress
	if raw == "" || len(raw) > 16<<10 || json.Unmarshal([]byte(raw), &t) != nil ||
		len(t.Tasks) > types.MaxCollaborationMembers || t.StartedAt.IsZero() {
		return nil
	}
	if !im.ValidTeamProgressID(t.TaskID) {
		return nil
	}
	t.sanitize()
	return &t
}

// Apply the intersection on every reauthorization, including recovery. A
// preference disabled mid-turn must also hide data in subsequent frames.
func (p *progressCard) refreshTeamPolicy(policy *im.OctoTeamPolicy) bool {
	if p.team == nil || policy == nil {
		return true
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if !policy.ProgressCard || (policy.Mode != types.CollaborationModeAuto && policy.Mode != types.CollaborationModeRequired) {
		return false
	}
	p.team.ShowNames = p.team.ShowNames && policy.ShowNames
	p.team.ShowTools = p.team.ShowTools && policy.ShowTools
	p.team.sanitize()
	return true
}

// ReportTeamProgress updates the task on its original card.
func (p *progressCard) ReportTeamProgress(taskID string, status types.ChannelCollaborationStatus) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	t := p.team
	if t == nil || !t.FinishedAt.IsZero() || taskID != t.TaskID ||
		status.GroupID == "" || (t.groupID != "" && status.GroupID != t.groupID) ||
		status.Revision <= t.revision || (len(status.Tasks) == 0 && status.StopReason != "no_progress") || len(status.Tasks) > types.MaxCollaborationMembers {
		return false
	}
	if status.PlanRevision < t.PlanRevision {
		return false
	}
	revised := status.PlanRevision > t.PlanRevision
	t.PlanRevision = status.PlanRevision
	t.groupID, t.revision = status.GroupID, status.Revision
	beforeIssue, beforeStop := t.FirstIssue, t.StopReason
	t.FirstIssue, t.StopReason = status.FirstIssue, status.StopReason
	prev := t.Tasks
	t.Tasks = slices.Clone(status.Tasks)
	t.sanitize()
	// A draft emitted before delegation or a new run cannot prove synthesis.
	if len(prev) == 0 || !im.NewTeamProgressView(t.Tasks, im.OctoTeamPolicy{}).ChildrenEnded() {
		p.history = slices.DeleteFunc(p.history, func(stage string) bool { return stage == "answer" })
		p.outputChars = 0
	}
	if !revised && beforeIssue == t.FirstIssue && beforeStop == t.StopReason && slices.Equal(prev, t.Tasks) {
		return false
	}
	p.notify()
	return true
}

// ReportGoalReview updates the original card without exposing the plan.
func (p *progressCard) ReportGoalReview(partial bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.team != nil && p.team.FinishedAt.IsZero() {
		p.team.Partial = partial
		p.notify()
	}
}

// ReportTeamResult records delivery counts without copying the response text.
func (p *progressCard) ReportTeamResult(references, attachments int) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.team != nil && p.team.FinishedAt.IsZero() {
		p.team.References, p.team.Attachments = references, attachments
		p.team.HasResult = true
	}
}

// applyToCardInput projects the sanitized multi-agent collaboration state into
// the unified Compact AdaptiveCard 1.5 ProgressCardInput (Plan A).
func (t *teamProgress) applyToCardInput(input *format.ProgressCardInput, state string, waiting, group bool) {
	active := state == "reasoning" || state == "answering"
	cmdTitle, cmdHint := t.commandHints(state, group)

	// Auto mode before delegation: keep single-agent parent tool timeline while
	// still surfacing the task ID and native /stop command hints.
	if len(t.Tasks) == 0 && !t.interrupted && t.StopReason != "no_progress" {
		input.Team = &format.ProgressTeamSection{
			TaskID:       t.TaskID,
			Title:        t.title() + " · " + t.TaskID,
			Tone:         "Accent",
			CommandTitle: cmdTitle,
			CommandHint:  cmdHint,
		}
		return
	}

	view := im.NewTeamProgressView(t.Tasks, im.OctoTeamPolicy{ShowNames: t.ShowNames, ShowTools: t.ShowTools})
	total := len(view.Members)
	heading, tone := teamStage(view, state)

	first, stop := t.FirstIssue, t.StopReason
	childStalled := false
	for _, task := range t.Tasks {
		if task.Failure == "no_progress" {
			childStalled = true
			break
		}
	}
	if !childStalled {
		if first == "no_progress" {
			first = "parent_no_progress"
		}
		if stop == "no_progress" {
			stop = "parent_no_progress"
		}
	}

	detail := teamCounts(view, active) + im.TeamIncidentSummary(first, stop)
	if t.PlanRevision > 0 {
		detail = fmt.Sprintf("目标已更新 %d 次 · ", t.PlanRevision) + detail
	}

	switch {
	case state == "error" && t.interrupted:
		input.StatusOverride = "协作已中断"
		input.ToneOverride = "Attention"
		input.Notice = "未重复执行任务。若有待确认的变更，请按原预览核实状态。"
	case t.StopReason == "no_progress":
		input.StatusOverride = "等待调整要求"
		input.ToneOverride = "Warning"
		if childStalled {
			input.Notice = "子分支执行没有进展，已暂停该分支，请补充资料或调整要求。"
		} else {
			input.Notice = "主流程重复调用已暂停，已完成的子任务结果已保留，请补充资料或调整要求。"
			if total == 0 {
				detail = "主流程当前步骤没有进展，请补充资料或调整要求"
			}
		}
	case active:
		input.StatusOverride = heading
		input.ToneOverride = tone
	case state == "completed":
		switch {
		case waiting:
			input.StatusOverride = "等待发起人确认"
			input.ToneOverride = "Warning"
		case t.Partial:
			input.StatusOverride = "部分完成，请核对任务和附件"
			input.ToneOverride = "Warning"
		case view.Succeeded+view.TakenOver < total:
			input.StatusOverride = "已回复，部分子任务未确认完成"
			input.ToneOverride = "Warning"
		case view.TakenOver > 0:
			input.StatusOverride = "已回复，部分子任务已接管"
			input.ToneOverride = "Good"
		default:
			input.StatusOverride = "协作已回复"
			input.ToneOverride = "Good"
		}
		input.TeamReferences = t.References
		input.TeamAttachments = t.Attachments
	}

	members := make([]format.ProgressTeamMember, 0, total)
	for _, member := range view.Members {
		label, stage, mTone := teamMemberAction(member, state, active)
		mStatus := "active"
		switch mTone {
		case "Good":
			mStatus = "done"
		case "Attention":
			mStatus = "failed"
		}
		members = append(members, format.ProgressTeamMember{
			Label:  label,
			Stage:  stage,
			Status: mStatus,
		})
	}

	groupSummary := ""
	groupTone := "Accent"
	if total > 0 {
		groupSummary = fmt.Sprintf("已完成 %d/%d", view.Succeeded, total)
		switch {
		case view.Failed+view.TimedOut > 0:
			groupTone = "Attention"
		case view.Waiting+view.Paused+view.Stopping+view.Attention > 0:
			groupTone = "Warning"
		case view.Succeeded == total:
			groupTone = "Good"
		}
	}

	input.Team = &format.ProgressTeamSection{
		TaskID:       t.TaskID,
		Title:        t.title() + " · " + t.TaskID,
		Summary:      groupSummary,
		Detail:       detail,
		Tone:         groupTone,
		Members:      members,
		CommandTitle: cmdTitle,
		CommandHint:  cmdHint,
	}
}

func teamCounts(v im.TeamProgressView, active bool) string {
	if len(v.Members) == 0 {
		return "未收到成员进度"
	}
	var parts []string
	if active {
		parts = append(parts, v.Counts())
	} else {
		parts = append(parts, fmt.Sprintf("参与 %d 个智能体 · 已完成 %d/%d", v.Started, v.Succeeded, len(v.Members)))
	}
	add := func(n int, label string) {
		if n > 0 {
			parts = append(parts, fmt.Sprintf("%d 项%s", n, label))
		}
	}
	add(v.TimedOut, "超时")
	add(v.Failed, "失败或中断")
	add(v.TakenOver, "接管")
	add(v.Stopped, "停止")
	if active {
		add(v.Waiting, "待回应")
		add(v.Paused, "暂停")
		add(v.Stopping, "停止中")
		add(v.Attention, "待核实")
		add(v.Queued, "排队")
		add(v.Running, "处理中")
	}
	return strings.Join(parts, " · ")
}

func teamStage(v im.TeamProgressView, state string) (string, string) {
	switch {
	case v.Stopping > 0:
		return "正在停止子任务", "Warning"
	case v.Waiting > 0:
		return "有子任务等待审批或答复", "Warning"
	case v.Attention > 0:
		return "子任务状态待核实", "Warning"
	case v.Paused > 0:
		return "有子任务已暂停", "Warning"
	case v.ChildrenEnded():
		if state == "answering" {
			return "主智能体正在汇总", "Accent"
		}
		return "子任务已结束，等待主智能体处理", "Accent"
	case v.TimedOut+v.Failed+v.Stopped > 0:
		return "部分子任务未完成，其余任务继续", "Warning"
	case v.Started == 0:
		return "正在分配任务", "Accent"
	default:
		return "子任务处理中", "Accent"
	}
}

func (t *teamProgress) commandHints(state string, group bool) (string, string) {
	active := state == "reasoning" || state == "answering"
	title := "任务操作 · 在当前会话发送"
	if group {
		title = "任务操作 · 在本群或子区 @机器人 发送"
	}
	parts := []string{"查看详情 " + t.TaskID}
	if active {
		parts = append(parts, "停止任务 "+t.TaskID+"（或 /stop）", "补充指令 "+t.TaskID+" 内容")
	} else if state == "completed" {
		parts = append(parts, "继续追问 "+t.TaskID+" 内容")
	}
	return title, strings.Join(parts, " · ")
}

func teamMemberAction(member im.TeamProgressMember, state string, active bool) (string, string, string) {
	if !active && !member.Succeeded && !member.Attention {
		member.Stage = "未确认完成"
		if state == "stopped" {
			member.Stage = "已停止"
		}
		member.Attention = true
	}
	tone := "Accent"
	switch {
	case member.Succeeded:
		tone = "Good"
	case member.Attention:
		tone = "Attention"
	}
	return member.Label, member.Stage, tone
}

func (t *teamProgress) title() string {
	if t.ShowNames && len(t.Tasks) > 0 {
		switch t.Tasks[0].Name {
		case "feedback", "product_data", "competitors", "strategy":
			return "多智能体协作 · 产品调研"
		case "report_1":
			return "多智能体协作 · 报告对比"
		case "research_1":
			return "多智能体协作 · 资料调研"
		}
	}
	return "多智能体协作"
}
