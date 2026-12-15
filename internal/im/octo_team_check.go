package im

import (
	"fmt"
	"strings"
)

// Compute coverage from the same versioned status and file acknowledgements
// that drive the card. Do not infer delivery from the parent model's prose.
func (t *octoTeamTurn) checkedAnswer(answer string) string {
	t.mu.Lock()
	defer t.mu.Unlock()
	if strings.TrimSpace(answer) == "NO_REPLY" || t.stopping || t.failed {
		return answer
	}
	var gaps []string
	if t.status.GroupID != "" {
		for i, task := range t.status.Tasks {
			if t.retainedRun != "" && t.retainedRun != task.RunID {
				continue
			}
			if task.Status != "succeeded" && task.Status != "taken_over" {
				gaps = append(gaps, fmt.Sprintf("成员 %d 的结果未确认", i+1))
			}
		}
	}
	if t.deliveryGap != "" {
		gaps = append(gaps, t.deliveryGap)
	}
	if len(gaps) == 0 {
		return answer
	}
	return "任务未全部完成。" + strings.Join(gaps, "，") + "。\n\n" + answer
}
