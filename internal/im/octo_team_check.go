package im

import (
	"context"
	"crypto/sha256"
	"fmt"
	"strings"

	"github.com/Tencent/WeKnora/internal/agent/collaboration"
	appservice "github.com/Tencent/WeKnora/internal/application/service"
	"github.com/Tencent/WeKnora/internal/types"
)

// checkedAnswerAt rechecks the parent-only projection, which verifies current
// authority, terminal child events and artifact records. Never hold the turn
// mutex over a database query or an authorization callback.
func (t *octoTeamTurn) checkedAnswerAt(ctx context.Context, b *octoExecutionBinding, answer string, plan *collaboration.Group) string {
	t.mu.Lock()
	group, skip := t.status.GroupID, t.stopping || t.failed
	t.mu.Unlock()
	if skip || strings.TrimSpace(answer) == "NO_REPLY" {
		return answer
	}
	if group == "" || b == nil || b.service == nil {
		return t.checkedAnswer(answer)
	}
	question := imQuestionText(&b.msg)
	review := &teamEvidence{group: group, files: wantsTeamOutputs(question), question: question}
	if plan != nil && plan.PlanRevision > 0 {
		review.onlyCurrent(plan.ReviewGoals(nil), plan.FilesAllowed())
	}
	outputs, err := appservice.ReadChannelTaskOutputs(ctx, b.service.db, b.sessionID, group)
	if err == nil {
		review.results = make(map[string]appservice.ChannelTaskOutput, len(outputs))
		for _, item := range outputs {
			if _, dup := review.results[item.RunID]; dup || item.RunID == "" {
				review.results = nil
				break
			}
			review.results[item.RunID] = item
		}
		if review.files {
			if p, err := b.findOutput(ctx, b.msg.MessageID); err == nil && p.Message == group {
				review.batch = p
			}
		}
	}
	return t.checkedGoals(answer, review)
}

type teamEvidence struct {
	group, question string
	results         map[string]appservice.ChannelTaskOutput
	files           bool
	batch           outputPointer
	retained        map[string]string
}

// A progress snapshot can include retired runs. Never count them as failed
// deliveries or accept an older attempt for the same retained assignment.
func (e *teamEvidence) onlyCurrent(review collaboration.GoalReview, allowFiles bool) {
	e.files = e.files && allowFiles
	e.retained = make(map[string]string, len(review.Items))
	for _, item := range review.Items {
		e.retained[item.TaskID] = item.RunID
	}
}

// Match the exact parent message, child execution, child ordinal and saved
// hash. A receipt for a sibling or a previous execution is never sufficient.
func (e *teamEvidence) receipt(run string, ordinal int, digest string) string {
	p := e.batch
	if p.Message != e.group || p.Staged || p.Uncertain || len(p.Origins) != len(p.Hashes) || len(p.States) != len(p.Hashes) {
		return "待核实"
	}
	found := -1
	for i, h := range p.Hashes {
		if h == "" || h != digest {
			continue
		}
		expected := sha256.Sum256([]byte(fmt.Sprintf("%s/%s/%d/%s", e.group, run, ordinal, h)))
		if p.Origins[i] != fmt.Sprintf("%x", expected[:]) {
			continue
		}
		if found >= 0 {
			return "待核实"
		}
		found = i
	}
	if found < 0 {
		return "未核实保存"
	}
	switch p.deliveryStates()[found] {
	case "sent":
		return ""
	case "failed":
		return "发送失败"
	case "saved":
		return "已保存未发"
	default:
		return "回执待核实"
	}
}

func (e *teamEvidence) gap(task types.ChannelCollaborationTask) string {
	if task.Status != "succeeded" && task.Status != "taken_over" {
		switch task.Status {
		case "waiting":
			return "等待审批或答复"
		case "paused":
			return "已暂停"
		case "cancelled", "interrupted":
			return "已停止"
		case "failed":
			return "执行失败"
		case "timed_out":
			return "已超时"
		default:
			return "结果未确认"
		}
	}
	if e == nil {
		return ""
	}
	if task.Status == "taken_over" {
		if e.files {
			return "已接管，文件待核实"
		}
		return ""
	}
	output, ok := e.results[task.RunID]
	if !ok || task.RunID == "" || output.RunID != task.RunID || (strings.TrimSpace(output.Answer) == "" && len(output.Files) == 0) {
		return "结果依据未核实"
	}
	if !e.files {
		return ""
	}
	var missing []string
	for i := 0; i < max(1, len(output.Files)); i++ {
		var digest string
		if len(output.Files) > 0 {
			digest = output.Files[i].ContentHash
		} else if _, data := teamTextResult(e.question, output.Answer); len(data) > 0 {
			digest = fmt.Sprintf("%x", sha256.Sum256(data))
		}
		if state := e.receipt(task.RunID, i, digest); state != "" {
			missing = append(missing, fmt.Sprintf("第 %d 件%s", i+1, state))
		}
	}
	return strings.Join(missing, "、")
}

func (t *octoTeamTurn) checkedAnswer(answer string) string { return t.checkedGoals(answer, nil) }

func (t *octoTeamTurn) checkedGoals(answer string, e *teamEvidence) string {
	t.mu.Lock()
	defer t.mu.Unlock()
	if strings.TrimSpace(answer) == "NO_REPLY" || t.stopping || t.failed {
		return answer
	}
	var gaps []string
	if t.status.GroupID != "" {
		revised := e != nil && e.retained != nil
		seen := make(map[string]bool)
		for i, task := range t.status.Tasks {
			if revised {
				run, kept := e.retained[task.ID]
				if !kept || task.RunID != run || run == "" || seen[task.ID] {
					continue
				}
				seen[task.ID] = true
			}
			if issue := e.gap(task); issue != "" {
				gaps = append(gaps, fmt.Sprintf("成员 %d %s", i+1, issue))
			}
		}
		if (revised && len(seen) != len(e.retained)) || (!revised && len(t.status.Tasks) == 0) {
			gaps = append(gaps, "当前计划的执行记录待核实")
		}
	}
	if t.deliveryGap != "" {
		gaps = append(gaps, t.deliveryGap)
	}
	if len(gaps) == 0 {
		return answer
	}
	return "部分完成。" + strings.Join(gaps, "，") + "。\n\n" + answer
}
