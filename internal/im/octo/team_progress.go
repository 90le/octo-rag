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
	TaskID                  string
	ShowNames, ShowTools    bool
	Tasks                   []types.ChannelCollaborationTask
	References, Attachments int
	StartedAt, FinishedAt   time.Time
	Outcome                 im.ProcessingResult
	HasResult               bool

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
		status.Revision <= t.revision || len(status.Tasks) == 0 || len(status.Tasks) > types.MaxCollaborationMembers {
		return false
	}
	t.groupID, t.revision = status.GroupID, status.Revision
	prev := t.Tasks
	t.Tasks = slices.Clone(status.Tasks)
	t.sanitize()
	if slices.Equal(prev, t.Tasks) {
		return false
	}
	p.notify()
	return true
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
		data = p.team.frame(id, state, waiting, p.message.ChatType == im.ChatTypeGroup)
	}
	appendOutput(data, p.output)
	return data
}

func (t *teamProgress) frame(id, state string, waiting, group bool) map[string]any {
	elapsed := time.Since(t.StartedAt)
	if !t.FinishedAt.IsZero() {
		elapsed = t.FinishedAt.Sub(t.StartedAt)
	}
	view := im.NewTeamProgressView(t.Tasks, im.OctoTeamPolicy{ShowNames: t.ShowNames, ShowTools: t.ShowTools})
	active := state == "reasoning" || state == "answering"
	if active && view.Summarizing() {
		state = "answering"
	}
	data := progressData(id, state, nil, waiting, elapsed)
	if state == "error" && t.interrupted {
		data["statusLabel"], data["errorTitle"] = "协作已中断", "协作已中断"
		data["errorMessage"] = "未重复执行任务。若有待确认的变更，请按原预览核实状态。"
	}
	data["title"] = t.title() + " · " + t.TaskID
	heading := "正在分配任务"
	total := len(view.Members)
	detail := "等待任务进度"
	if total > 0 {
		heading = "协作进行中"
		filled := view.Ended * 8 / total
		detail = "子任务 " + strings.Repeat("▰", filled) + strings.Repeat("▱", 8-filled) + " · " + view.Counts()
	}
	if view.Summarizing() {
		heading = "主智能体正在汇总"
	}
	if active {
		data["statusLabel"], data["progressText"] = heading, detail
	} else {
		heading, _ = data["statusLabel"].(string)
		detail = fmt.Sprintf("参与 %d 个智能体 · 已完成 %d/%d", view.Started, view.Succeeded, total)
		if total == 0 {
			detail = "未收到成员进度"
		}
		if state == "completed" {
			if t.References >= 0 {
				detail += fmt.Sprintf(" · 引用 %d 条", t.References)
			}
			if t.Attachments >= 0 {
				detail += fmt.Sprintf(" · 附件 %d 个", t.Attachments)
			}
			if waiting {
				detail += " · 请查看确认卡或最新回复"
			} else {
				detail += " · 发现与建议见本会话答复"
			}
		}
	}
	data["collapsedSummary"] = detail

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
		phases = append(phases, map[string]any{"thought": heading, "actions": actions})
	}
	hint := "在当前会话发送"
	if group {
		hint = "在本群或子区 @机器人 发送"
	}
	commands := "查看详情 " + t.TaskID
	if active {
		commands += "\n停止任务 " + t.TaskID + "\n补充指令 " + t.TaskID + " 内容"
	} else if state == "completed" {
		commands += "\n继续追问 " + t.TaskID + " 内容"
	}
	phases = append(phases, map[string]any{
		"thought": hint,
		"actions": []any{progressAction("任务指令", commands, "Accent")},
	})
	data["phases"] = phases
	return data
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
