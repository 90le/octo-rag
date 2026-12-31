package octo

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/Tencent/WeKnora/internal/im"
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

func (p *progressCard) frame(id, state string, history []string, waiting bool) map[string]any {
	elapsed := time.Duration(0)
	if !p.started.IsZero() {
		elapsed = time.Since(p.started)
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	var data map[string]any
	if p.team == nil {
		data = progressData(id, state, history, waiting, elapsed)
	} else {
		group := p.message.ChatType == im.ChatTypeGroup
		if len(p.team.Tasks) == 0 && !p.team.interrupted && p.team.StopReason != "no_progress" {
			if !p.team.ShowTools {
				history = nil
			}
			if !p.team.FinishedAt.IsZero() {
				elapsed = p.team.FinishedAt.Sub(p.team.StartedAt)
			}
			data = progressData(id, state, history, waiting, elapsed)
			phases, _ := data["phases"].([]any)
			if len(phases) > 5 {
				phases = phases[len(phases)-5:]
			}
			data["phases"] = append(phases, p.team.commandPhase(state, group))
		} else {
			data = p.team.frame(id, state, waiting, group)
		}
	}
	p.appendEvidence(data)
	appendProductWait(data, p.product, waiting)
	appendOutput(data, p.output, waiting || data["statusLabel"] == "有子任务等待审批或答复")
	appendSessionPending(data, p.sessionPending)
	return data
}

// appendSessionPending adds only a bounded pending-queue count to active
// progress frames. It never includes queued message text or appears on
// terminal (completed/stopped/error) frames.
func appendSessionPending(data map[string]any, pending int) {
	if pending <= 0 || data == nil {
		return
	}
	state, _ := data["state"].(string)
	if state != "reasoning" && state != "answering" {
		return
	}
	badge := fmt.Sprintf(" · 后续 %d 条消息排队中", pending)
	for _, key := range []string{"collapsedSummary", "progressText"} {
		if existing, ok := data[key].(string); ok && existing != "" {
			data[key] = existing + badge
		}
	}
}

func (t *teamProgress) frame(id, state string, waiting, group bool) map[string]any {
	elapsed := time.Since(t.StartedAt)
	if !t.FinishedAt.IsZero() {
		elapsed = t.FinishedAt.Sub(t.StartedAt)
	}
	view := im.NewTeamProgressView(t.Tasks, im.OctoTeamPolicy{ShowNames: t.ShowNames, ShowTools: t.ShowTools})
	active := state == "reasoning" || state == "answering"

	data := progressData(id, state, nil, waiting, elapsed)
	if state == "error" && t.interrupted {
		data["statusLabel"], data["errorTitle"] = "协作已中断", "协作已中断"
		data["errorMessage"] = "未重复执行任务。若有待确认的变更，请按原预览核实状态。"
	}
	data["title"] = t.title() + " · " + t.TaskID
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
	if t.StopReason == "no_progress" {
		if childStalled {
			data["statusLabel"], data["statusTone"] = "等待调整要求", "Warning"
			data["errorTitle"], data["errorMessage"] = "子分支执行没有进展", "已暂停该分支，请补充资料或调整要求。"
		} else {
			data["statusLabel"], data["statusTone"] = "等待调整要求", "Warning"
			data["errorTitle"], data["errorMessage"] = "主流程重复调用已暂停", "已完成的子任务结果已保留，请补充资料或调整要求。"
			if total == 0 {
				detail = "主流程当前步骤没有进展，请补充资料或调整要求"
			}
		}
	} else if active {
		data["statusLabel"], data["statusTone"], data["progressText"] = heading, tone, detail
	} else if state == "completed" {
		switch {
		case waiting:
			data["statusLabel"], data["statusTone"] = "等待发起人确认", "Warning"
			detail = "请查看确认卡或最新回复 · " + detail
		case t.Partial:
			data["statusLabel"], data["statusTone"] = "部分完成，请核对任务和附件", "Warning"
		case view.Succeeded+view.TakenOver < total:
			data["statusLabel"], data["statusTone"] = "已回复，部分子任务未确认完成", "Warning"
		case view.TakenOver > 0:
			data["statusLabel"] = "已回复，部分子任务已接管"
		default:
			data["statusLabel"] = "协作已回复"
		}
		if t.References >= 0 {
			detail += fmt.Sprintf(" · 引用 %d 条", t.References)
		}
		if t.Attachments >= 0 {
			detail += fmt.Sprintf(" · 附件 %d 个", t.Attachments)
		}
	}
	if t.PlanRevision > 0 {
		detail = fmt.Sprintf("目标已更新 %d 次 · ", t.PlanRevision) + detail
	}
	data["collapsedSummary"] = detail + fmt.Sprintf(" · 用时 %d 秒", max(0, int(elapsed.Seconds())))

	// Reserve one of the template's 12 rendered actions for commands.
	// Pair adjacent members for larger teams without omitting their status.
	var phases []any
	if total > 0 {
		actions := make([]any, 0, min(11, total))
		step := 1
		if total > 11 {
			step = 2
		}
		for i := 0; i < total; i += step {
			label, stage, tone := teamMemberAction(view.Members[i], state, active)
			if step == 2 && i+1 < total {
				name, next, nextTone := teamMemberAction(view.Members[i+1], state, active)
				stage = label + "  " + stage + "\n" + name + "  " + next
				label = fmt.Sprintf("成员 %d、%d", i+1, i+2)
				if tone == "Attention" || nextTone == "Attention" {
					tone = "Attention"
				} else if tone != nextTone {
					tone = "Accent"
				}
			}
			actions = append(actions, progressAction(label, stage, tone))
		}
		if total <= 5 {
			for i, action := range actions {
				label, stage, _ := teamMemberAction(view.Members[i], state, active)
				phases = append(phases, map[string]any{"thought": label + " · " + stage, "actions": []any{action}})
			}
		} else {
			phases = append(phases, map[string]any{"thought": "查看成员分工与状态", "actions": actions})
		}
	}
	data["phases"] = append(phases, t.commandPhase(state, group))
	return data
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

func (t *teamProgress) commandPhase(state string, group bool) map[string]any {
	active := state == "reasoning" || state == "answering"
	hint := "任务操作 · 在当前会话发送"
	if group {
		hint = "任务操作 · 在本群或子区 @机器人 发送"
	}
	commands := "查看详情 " + t.TaskID
	if active {
		commands += "\n停止任务 " + t.TaskID + "\n补充指令 " + t.TaskID + " 内容"
	} else if state == "completed" {
		commands += "\n继续追问 " + t.TaskID + " 内容"
	}
	return map[string]any{
		"thought": hint,
		"actions": []any{progressAction("任务指令", commands, "Accent")},
	}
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

func progressAction(label, detail, tone string) map[string]any {
	return map[string]any{"tool": label, "detail": detail, "statusGlyph": "●", "statusTone": tone}
}
