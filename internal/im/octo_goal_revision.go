package im

import (
	"context"
	"crypto/sha256"
	"fmt"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/Tencent/WeKnora/internal/octobusiness"
	"github.com/Tencent/WeKnora/internal/types"
)

// The capability is supplied by the live runtime. This short revision hint
// binds displayed ordinals to exact member runs, not to mutable task names.
func revisionToken(id string, status types.ChannelCollaborationStatus) string {
	hash := sha256.New()
	_, _ = fmt.Fprintf(hash, "%s/%s/%d", id, status.GroupID, status.PlanRevision)
	for _, task := range status.Tasks {
		_, _ = fmt.Fprintf(hash, "/%s/%s", task.ID, task.RunID)
	}
	return fmt.Sprintf("v%d-%x", status.PlanRevision, hash.Sum(nil)[:4])
}

func revisionHint(id string, status types.ChannelCollaborationStatus) string {
	return fmt.Sprintf("\n引用原题或进度卡，回复「只要第一项，不发文件」或「去掉第二项」。也可复制指令并修改保留序号和目标：\n/revise %s %s 保留1 新目标\n多项写「保留1,2」，保留全部写「全部」。", id, revisionToken(id, status))
}

func (t *octoTeamTurn) revise(ctx context.Context, c octoTeamCommand, b *octoExecutionBinding) string {
	const stale = "未修改任务。请用 /status 任务号 查看当前分工和版本，复制最新指令。"
	if !c.valid() || b.msg.MessageID == "" || b.msg.FileKey != "" || strings.HasSuffix(b.msg.UserID, "_bot") {
		return stale
	}
	t.mu.Lock()
	state, update := t.status, t.control.Revise
	if t.revising || t.sending || t.stopping || !t.guarded || update == nil || state.GroupID == "" || state.GroupID != t.assistantID {
		t.mu.Unlock()
		return stale
	}
	t.revising = true
	t.mu.Unlock()
	defer func() {
		t.mu.Lock()
		t.revising = false
		t.mu.Unlock()
	}()
	cmd := types.ChannelGoalRevision{RequestID: b.msg.MessageID, Expected: state.PlanRevision}
	goal, keep, ok := revisionSelection(c, t.id, state)
	if !ok {
		return "尚未修改。请引用原题或进度卡，明确保留或去掉的序号。例如「只要第一项，不发附件」「去掉第2项」「先别发文件」。分工见 /status " + t.id
	}
	cmd.Goal = goal
	cmd.NoFiles = noRevisionFiles(goal)
	var kept, removed []string
	for i, task := range state.Tasks {
		if task.ID == "" || task.RunID == "" || task.Status == "cancelled" || task.Status == "cancelling" || task.Status == "interrupted" {
			if keep[i+1] {
				return stale
			}
			continue
		}
		if keep[i+1] {
			cmd.Keep = append(cmd.Keep, types.ChannelRunRef{TaskID: task.ID, RunID: task.RunID})
			kept = append(kept, strconv.Itoa(i+1))
		} else {
			removed = append(removed, strconv.Itoa(i+1))
		}
	}
	if len(kept) == 0 {
		return stale
	}
	if cmd.Goal == "" || utf8.RuneCountInString(cmd.Goal) > 2000 || t.authorize(ctx) != nil || update(ctx, cmd) != nil {
		return stale
	}
	t.mu.Lock()
	// Freeze any late progress from the old plan even when the runtime
	// notification is delayed. No old revision may pass the delivery CAS.
	t.status.PlanRevision = max(t.status.PlanRevision, cmd.Expected+1)
	t.mu.Unlock()
	notice := "附件沿用原有授权和限制。"
	if cmd.NoFiles {
		notice = "不再发送附件。"
	}
	if len(removed) > 0 {
		notice = "第 " + strings.Join(removed, "、") + " 项已请求停止，不再采用其结果。" + notice
	}
	return "已更新目标，保留第 " + strings.Join(kept, "、") + " 项。" + notice + "已发出的请求或附件无法撤回。"
}

// Only an explicit instruction in the current native text can revise a
// live turn. A normal follow-up to an ended task remains a new question.
func (s *Service) quotedRevision(text string, b *octoExecutionBinding) octoTeamCommand {
	text = strings.TrimSpace(text)
	if !b.teamOrigin() || b.msg.Quote == nil || b.msg.FileKey != "" || text == "" || !revisionIntent(text) {
		return octoTeamCommand{}
	}
	c := octoTeamCommand{action: teamRevise, nativeSlash: true, nativeRevision: true, content: text}
	id, ok := b.quotedTeamID(c)
	if !ok {
		return c
	}
	if t := s.activeOctoTeam(id, b); t == nil && !b.msg.Quote.IsBotMessage {
		return octoTeamCommand{}
	}
	c.id = id
	return c
}

func revisionIntent(text string) bool {
	text = strings.TrimPrefix(text, "请")
	for _, p := range []string{"只要第", "只保留", "改为只要", "去掉第", "取消第", "删掉第", "不发文件", "不发附件", "先别发文件", "先别发附件", "不要发文件", "不要发附件", "修改目标", "调整目标"} {
		if strings.HasPrefix(text, p) {
			return true
		}
	}
	return false
}

func noRevisionFiles(goal string) bool {
	return strings.Contains(goal, "不发文件") || strings.Contains(goal, "不发附件") ||
		strings.Contains(goal, "别发文件") || strings.Contains(goal, "别发附件") ||
		octobusiness.ExplicitlyProhibitsFileDelivery(goal)
}

// Native replies use the current, server-projected member order. Ambiguous
// lists, contradictory clauses or unrecognized changes prompt a choice.
// The optional copyable advanced command binds a snapshot as well.
func revisionSelection(c octoTeamCommand, id string, state types.ChannelCollaborationStatus) (string, map[int]bool, bool) {
	var selection string
	goal := strings.TrimSpace(c.content)
	drop := false
	if c.nativeRevision {
		clauses := strings.FieldsFunc(goal, func(r rune) bool { return strings.ContainsRune("，,。；;\n", r) })
		restrictFiles := false
		for _, part := range clauses {
			part = strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(part), "请"))
			switch part {
			case "不发文件", "不发附件", "先别发文件", "先别发附件", "不要发文件", "不要发附件":
				restrictFiles = true
				continue
			}
			if selection != "" {
				return "", nil, false
			}
			for _, verb := range []string{"只要", "只保留", "改为只要", "去掉", "取消", "删掉"} {
				if rest, match := strings.CutPrefix(part, verb); match {
					drop = verb == "去掉" || verb == "取消" || verb == "删掉"
					selection = strings.TrimSpace(rest)
					break
				}
			}
			if selection == "" {
				return "", nil, false
			}
		}
		if selection == "" && !restrictFiles {
			return "", nil, false
		}
		if selection == "" || drop {
			goal = "其他原要求保持不变。" + goal
		}
	} else {
		token, tail := cutTeamField(c.content)
		if token != revisionToken(id, state) {
			return "", nil, false
		}
		field, rest := cutTeamField(tail)
		if field != "全部" {
			var ok bool
			selection, ok = strings.CutPrefix(field, "保留")
			if !ok || selection == "" {
				return "", nil, false
			}
		}
		goal = strings.TrimSpace(rest)
	}
	indices := map[int]bool{}
	if selection != "" {
		list := strings.NewReplacer("、", ",", "和", ",", "，", ",").Replace(selection)
		for _, part := range strings.Split(list, ",") {
			part = strings.TrimSpace(part)
			part = strings.TrimSuffix(strings.TrimPrefix(part, "第"), "项")
			n := originalCount(part)
			if n < 1 || n > len(state.Tasks) || indices[n] {
				return "", nil, false
			}
			indices[n] = true
		}
	}
	if selection == "" || drop {
		for i, task := range state.Tasks {
			indices[i+1] = !indices[i+1] && task.Status != "cancelled" && task.Status != "cancelling" && task.Status != "interrupted"
		}
	}
	return goal, indices, true
}
