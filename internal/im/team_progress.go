package im

import (
	"context"
	"fmt"
	"regexp"
	"strings"

	"github.com/Tencent/WeKnora/internal/types"
)

// TeamProgress is optional. A channel which only understands ordinary stages
// keeps the normal answer delivery path and never receives child events.
type TeamProgress interface {
	ReportTeamProgress(taskID string, snapshot types.ChannelCollaborationStatus) bool
	ReportTeamResult(references, attachments int)
}

// TeamProgressVisible distinguishes an acknowledged native card from an
// asynchronously attempted one. Without it, the answer carries the task handle.
func TeamProgressVisible(p ProcessingProgress) bool {
	display, ok := p.(interface{ TeamProgressVisible() bool })
	return ok && display.TeamProgressVisible()
}

// ValidTeamProgressID checks the public identifier used for progress commands.
func ValidTeamProgressID(id string) bool {
	return teamProgressID.MatchString(id)
}

// TeamProgressConfig is a turn-local display preference, never proof of access.
// Bind it before StartProcessingProgress, only for a planned team.
type TeamProgressConfig struct {
	TaskID       string
	Policy       OctoTeamPolicy
	PlannedNames []string
}

var teamProgressID = regexp.MustCompile("^[0-9a-f]{12}$")

// WithTeamProgressConfig binds a task and its channel display policy to the turn.
func WithTeamProgressConfig(ctx context.Context, taskID string, cfg OctoTeamPolicy, plannedNames ...string) context.Context {
	return withIMTurnState(ctx, func(s *imTurnState) {
		s.teamProgress = &TeamProgressConfig{
			TaskID:       taskID,
			Policy:       cfg,
			PlannedNames: append([]string(nil), plannedNames...),
		}
	})
}

// TeamProgressConfigFromContext returns the policy captured for this turn.
func TeamProgressConfigFromContext(ctx context.Context) (TeamProgressConfig, bool) {
	st := imTurnStateFromContext(ctx)
	if st == nil || st.teamProgress == nil {
		return TeamProgressConfig{}, false
	}
	cfg := *st.teamProgress
	cfg.PlannedNames = append([]string(nil), cfg.PlannedNames...)
	return cfg, true
}

// Enabled reports whether this turn can publish a team progress card.
func (cfg TeamProgressConfig) Enabled() bool {
	return teamProgressID.MatchString(cfg.TaskID) && cfg.Policy.ProgressCard &&
		(cfg.Policy.Mode == types.CollaborationModeAuto || cfg.Policy.Mode == types.CollaborationModeRequired) &&
		len(cfg.PlannedNames) <= types.MaxCollaborationMembers
}

// ReportTeamProgress forwards a task update to the current channel adapter.
func ReportTeamProgress(ctx context.Context, taskID string, snapshot types.ChannelCollaborationStatus) bool {
	st := imTurnStateFromContext(ctx)
	if st == nil {
		return false
	}
	display, ok := st.processingProgress.(TeamProgress)
	return ok && display.ReportTeamProgress(taskID, snapshot)
}

// ReportTeamResult records the actual reply counters. A negative count is
// unknown and must not be presented as zero.
// ReportTeamResult records the citation and attachment counts of the final response.
func ReportTeamResult(ctx context.Context, references, attachments int) {
	st := imTurnStateFromContext(ctx)
	if st == nil {
		return
	}
	if display, ok := st.processingProgress.(TeamProgress); ok {
		display.ReportTeamResult(references, attachments)
	}
}

// TeamProgressView is the same public projection for cards and authorized
// detail requests. It cannot contain raw tool calls, IDs, prompts or model text.
type TeamProgressView struct {
	Members                                               []TeamProgressMember
	Started, Succeeded, Ended                             int
	Queued, Running, Waiting, Paused, Stopping, Attention int
	Failed, TimedOut, Stopped, TakenOver                  int
}

// TeamProgressMember is the public projection of a single child task.
type TeamProgressMember struct {
	Label, Stage         string
	Attention, Succeeded bool
}

// ChildrenEnded does not imply the parent has begun summarizing.
func (v TeamProgressView) ChildrenEnded() bool {
	return len(v.Members) > 0 && v.Ended == len(v.Members)
}

// Counts distinguishes successful children from started children.
func (v TeamProgressView) Counts() string {
	return fmt.Sprintf("已启动 %d/%d · 已完成 %d/%d", v.Started, len(v.Members), v.Succeeded, len(v.Members))
}

// NewTeamProgressView applies the channel display policy to public task states.
func NewTeamProgressView(tasks []types.ChannelCollaborationTask, policy OctoTeamPolicy) TeamProgressView {
	var view TeamProgressView
	if len(tasks) > types.MaxCollaborationMembers {
		return view
	}
	for i, task := range tasks {
		task = task.Public(types.OctoTeamRoleLabel)
		member := TeamProgressMember{Label: fmt.Sprintf("成员 %d", i+1), Stage: "等待状态更新"}
		if policy.ShowNames && task.Role != "" {
			member.Label += " · " + task.Role
		}
		switch task.Status {
		case "queued":
			view.Queued++
			member.Stage = "排队中"
		case "running":
			view.Running++
			member.Stage = "分析中"
		case "waiting":
			view.Waiting++
			member.Stage = "等待审批或答复"
		case "succeeded":
			member.Stage, member.Succeeded = "已完成", true
			view.Succeeded++
			view.Ended++
		case "failed", "timed_out", "cancelled", "interrupted", "taken_over":
			switch task.Status {
			case "timed_out":
				view.TimedOut++
			case "cancelled":
				view.Stopped++
			case "taken_over":
				view.TakenOver++
			default:
				view.Failed++
			}
			member.Stage = map[string]string{
				"failed": "执行失败", "timed_out": "已超时", "cancelled": "已停止",
				"interrupted": "已中断", "taken_over": "已接管",
			}[task.Status]
			member.Attention = true
			view.Ended++
		case "cancelling":
			view.Stopping++
			member.Stage = "正在停止"
		case "needs_attention", "paused":
			member.Attention = true
			member.Stage = "状态待核实"
			if task.Status == "paused" {
				view.Paused++
				member.Stage = "已暂停"
			} else {
				view.Attention++
			}
		default:
			view.Attention++
		}
		if member.Attention && task.Failure != "" && task.Failure != task.Status {
			if message := teamFailureText(task.Failure); message != "" {
				member.Stage += " · " + message
			}
		}
		if task.Started {
			view.Started++
		}
		if policy.ShowTools {
			if activity := teamToolActivity(task); activity != "" {
				if task.Status == "running" {
					member.Stage = activity
				} else {
					member.Stage += " · " + activity
				}
			}
		}
		view.Members = append(view.Members, member)
	}
	return view
}

func teamToolActivity(task types.ChannelCollaborationTask) string {
	var label string
	switch safeProgressToolStage(task.ToolName) {
	case "knowledge":
		label = "检索知识库"
	case "documents":
		label = "查阅文档"
	case "source":
		label = "查阅资料"
	default:
		switch task.ToolName {
		case "query_knowledge_graph":
			label = "查询知识图谱"
		case "thinking":
			label = "分析"
		case "todo_write":
			label = "整理任务"
		default:
			return ""
		}
	}
	switch task.Phase {
	case "tool_running":
		if task.Status == "running" {
			return "正在" + label
		}
	case "tool_succeeded":
		return label + "已返回"
	case "tool_failed":
		return label + "未成功"
	}
	return ""
}

func teamFailureText(code string) string {
	switch code {
	case "deadline", "timed_out":
		return "执行超时"
	case "admin_stop":
		return "管理员停止"
	case "user_stop":
		return "用户停止"
	case "lease_lost":
		return "执行权失效，先核实结果"
	case "access_changed":
		return "权限校验未通过"
	case "uncertain":
		return "结果待核实，勿重复操作"
	case "budget_exhausted":
		return "模型调用额度用尽"
	case "model_cost_bound":
		return "缺少可信报价或币种不匹配"
	case "model_cost_budget":
		return "费用余量不足"
	case "no_progress":
		return "连续执行没有进展，已暂停该分支，请调整要求"
	case "parent_no_progress":
		return "主流程重复调用没有进展已暂停，已完成的子任务结果已保留"
	case "model_token_bound":
		return "模型声明不足，无法安全预留"
	case "model_token_budget":
		return "Token 余量不足"
	case "task_budget":
		return "任务额度用尽"
	case "history_limit":
		return "协作记录达到上限"
	case "interrupted":
		return "执行中断"
	case "failed":
		return "执行失败"
	}
	return ""
}

// TeamIncidentSummary keeps the earliest cause distinct from later cleanup.
func TeamIncidentSummary(first, stop string) string {
	var result string
	if msg := teamFailureText(first); msg != "" {
		result = " · 首次异常：" + msg
	}
	if msg := teamFailureText(stop); msg != "" && first != stop {
		result += " · 终止原因：" + msg
	}
	return result
}

// TeamProgressSummary only formats a snapshot. The caller must reauthorize
// the operator and bind the task to the current account and conversation.
func TeamProgressSummary(taskID string, snapshot types.ChannelCollaborationStatus, policy OctoTeamPolicy) string {
	if !teamProgressID.MatchString(taskID) {
		return ""
	}
	v := NewTeamProgressView(snapshot.Tasks, policy)
	first, stop := snapshot.FirstIssue, snapshot.StopReason
	childStalled := false
	for _, task := range snapshot.Tasks {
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
	var out strings.Builder
	fmt.Fprintf(&out, "协作任务 %s", taskID)
	if len(v.Members) == 0 && snapshot.StopReason == "no_progress" {
		return out.String() + TeamIncidentSummary(first, stop)
	}
	if len(v.Members) == 0 {
		out.WriteString(" · 等待任务进度")
		return out.String()
	}
	out.WriteString(" · " + v.Counts() + TeamIncidentSummary(first, stop))
	for _, member := range v.Members {
		fmt.Fprintf(&out, "\n%s  %s", member.Label, member.Stage)
	}
	return out.String()
}
