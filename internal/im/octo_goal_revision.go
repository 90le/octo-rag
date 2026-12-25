package im

import (
	"context"
	"crypto/sha256"
	"fmt"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/Tencent/WeKnora/internal/logger"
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
	return fmt.Sprintf("\n引用原题或进度卡，回复「只要第一项，不发文件」或「去掉第二项」；重做某项回复「重做第2项」。也可复制指令并修改保留序号和目标：\n/revise %s %s 保留1 新目标\n多项写「保留1,2」，保留全部写「全部」，重做写「重做2」。", id, revisionToken(id, status))
}

func (t *octoTeamTurn) revise(ctx context.Context, c octoTeamCommand, b *octoExecutionBinding) string {
	const stale = "未修改任务。请用 /status 任务号 查看当前分工和版本，复制最新指令。"
	if !c.valid() || b.msg.MessageID == "" || b.msg.FileKey != "" || strings.HasSuffix(b.msg.UserID, "_bot") {
		return stale
	}
	if c.revision != nil {
		if !t.applyRevisionCommand(ctx, *c.revision, b) {
			return stale
		}
		if c.revisionReply != "" {
			return c.revisionReply
		}
		return "已更新目标，其他部分保持不变。"
	}
	t.mu.Lock()
	state := t.status
	requestID := b.msg.MessageID
	if c.controlRequestID != "" {
		requestID = c.controlRequestID
	}
	t.mu.Unlock()
	cmd, reply, ok := prepareRevisionCommand(c, t.id, state, requestID)
	if !ok {
		return stale
	}
	if !t.applyRevisionCommand(ctx, cmd, b) {
		return stale
	}
	return reply
}

func prepareRevisionCommand(
	c octoTeamCommand,
	id string,
	state types.ChannelCollaborationStatus,
	requestID string,
) (types.ChannelGoalRevision, string, bool) {
	goal, keep, redo, ok := revisionSelection(c, id, state)
	if !ok {
		return types.ChannelGoalRevision{}, "", false
	}
	cmd := types.ChannelGoalRevision{RequestID: requestID, Expected: state.PlanRevision, Goal: goal, NoFiles: noRevisionFiles(goal)}
	var kept, removed, redone []string
	for i, task := range state.Tasks {
		if len(redo) > 0 {
			if !redo[i+1] {
				continue
			}
			if task.ID == "" || task.RunID == "" {
				return types.ChannelGoalRevision{}, "", false
			}
			cmd.Affected = append(cmd.Affected, types.ChannelRunRef{TaskID: task.ID, RunID: task.RunID})
			redone = append(redone, strconv.Itoa(i+1))
			continue
		}
		if task.ID == "" || task.RunID == "" || task.Status == "cancelled" || task.Status == "cancelling" || task.Status == "interrupted" {
			if keep[i+1] {
				return types.ChannelGoalRevision{}, "", false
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
	if len(redo) > 0 && len(cmd.Affected) == 0 || len(redo) == 0 && len(kept) == 0 {
		return types.ChannelGoalRevision{}, "", false
	}
	if cmd.Goal == "" || utf8.RuneCountInString(cmd.Goal) > 2000 {
		return types.ChannelGoalRevision{}, "", false
	}
	notice := "附件沿用原有授权和限制。"
	if cmd.NoFiles {
		notice = "不再发送附件。"
	}
	if len(redone) > 0 {
		return cmd, "已更新目标，重做第 " + strings.Join(redone, "、") + " 项，其他部分保留。" + notice + "已发出的请求或附件无法撤回。", true
	}
	if len(removed) > 0 {
		notice = "第 " + strings.Join(removed, "、") + " 项已请求停止，不再采用其结果。" + notice
	}
	return cmd, "已更新目标，保留第 " + strings.Join(kept, "、") + " 项。" + notice + "已发出的请求或附件无法撤回。", true
}

func (t *octoTeamTurn) applyRevisionCommand(
	ctx context.Context,
	cmd types.ChannelGoalRevision,
	b *octoExecutionBinding,
) bool {
	if t == nil || b == nil || cmd.RequestID == "" || cmd.Goal == "" || utf8.RuneCountInString(cmd.Goal) > 2000 {
		return false
	}
	t.mu.Lock()
	state, update := t.status, t.control.Revise
	expected := cmd.Expected
	if t.revising || t.sending || t.stopping || !t.guarded || update == nil || state.GroupID == "" ||
		state.GroupID != t.assistantID || (expected > 0 && state.PlanRevision != expected) {
		t.mu.Unlock()
		return false
	}
	t.revising = true
	t.mu.Unlock()
	defer func() {
		t.mu.Lock()
		t.revising = false
		t.mu.Unlock()
	}()
	if t.authorize(ctx) != nil || update(ctx, cmd) != nil {
		return false
	}
	t.mu.Lock()
	// Freeze any late progress from the old plan even when the runtime
	// notification is delayed. No old revision may pass the delivery CAS.
	t.status.PlanRevision = max(t.status.PlanRevision, cmd.Expected+1)
	t.mu.Unlock()
	if b.service != nil {
		if err := b.service.updateOctoTaskGroup(ctx, b, t.id, "", cmd.Expected+1); err != nil {
			logger.Warnf(ctx, "[IM] Octo task goal revision was not persisted: %v", err)
		}
	}
	return true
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
	for _, p := range []string{"只要第", "只保留", "改为只要", "去掉第", "取消第", "删掉第", "重做第", "重算第", "重新做第", "重新生成第", "不发文件", "不发附件", "先别发文件", "先别发附件", "不要发文件", "不要发附件", "修改目标", "调整目标"} {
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
func revisionSelection(c octoTeamCommand, id string, state types.ChannelCollaborationStatus) (string, map[int]bool, map[int]bool, bool) {
	var selection string
	var redoSelection string
	goal := strings.TrimSpace(c.content)
	drop := false
	fillRest := false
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
			if selection != "" || redoSelection != "" {
				return "", nil, nil, false
			}
			matched := false
			for _, verb := range []string{"只要", "只保留", "改为只要", "去掉", "取消", "删掉"} {
				if rest, match := strings.CutPrefix(part, verb); match {
					drop = verb == "去掉" || verb == "取消" || verb == "删掉"
					selection = strings.TrimSpace(rest)
					if selection == "" {
						return "", nil, nil, false
					}
					matched = true
					break
				}
			}
			if !matched {
				for _, verb := range []string{"重新生成", "重新做", "重做", "重算"} {
					if rest, match := strings.CutPrefix(part, verb); match {
						redoSelection = strings.TrimSpace(rest)
						if redoSelection == "" {
							return "", nil, nil, false
						}
						matched = true
						break
					}
				}
			}
			if !matched {
				return "", nil, nil, false
			}
		}
		if selection == "" && redoSelection == "" && !restrictFiles {
			return "", nil, nil, false
		}
		if redoSelection != "" || selection == "" || drop {
			goal = "其他原要求保持不变。" + goal
		}
		fillRest = selection == ""
	} else {
		token, tail := cutTeamField(c.content)
		if token != revisionToken(id, state) {
			return "", nil, nil, false
		}
		field, rest := cutTeamField(tail)
		switch {
		case field == "全部":
			fillRest = true
		case strings.HasPrefix(field, "重做"):
			redoSelection = strings.TrimSpace(strings.TrimPrefix(field, "重做"))
			if redoSelection == "" {
				return "", nil, nil, false
			}
		default:
			var ok bool
			selection, ok = strings.CutPrefix(field, "保留")
			if !ok || selection == "" {
				return "", nil, nil, false
			}
		}
		goal = strings.TrimSpace(rest)
	}
	var indices, redo map[int]bool
	if selection != "" {
		var ok bool
		indices, ok = parseRevisionIndices(selection, len(state.Tasks))
		if !ok {
			return "", nil, nil, false
		}
	}
	if redoSelection != "" {
		var ok bool
		redo, ok = parseRevisionIndices(redoSelection, len(state.Tasks))
		if !ok || len(redo) == 0 {
			return "", nil, nil, false
		}
		return goal, nil, redo, true
	}
	if drop && selection != "" {
		inverted := map[int]bool{}
		for i, task := range state.Tasks {
			if !indices[i+1] && task.Status != "cancelled" && task.Status != "cancelling" && task.Status != "interrupted" {
				inverted[i+1] = true
			}
		}
		indices = inverted
	} else if fillRest {
		for i, task := range state.Tasks {
			if task.Status != "cancelled" && task.Status != "cancelling" && task.Status != "interrupted" {
				indices[i+1] = true
			}
		}
	}
	return goal, indices, nil, true
}

func parseRevisionIndices(selection string, count int) (map[int]bool, bool) {
	if strings.TrimSpace(selection) == "" {
		return nil, false
	}
	indices := map[int]bool{}
	list := strings.NewReplacer("、", ",", "和", ",", "，", ",").Replace(selection)
	for _, part := range strings.Split(list, ",") {
		part = strings.TrimSpace(part)
		part = strings.TrimSuffix(strings.TrimPrefix(part, "第"), "项")
		n := originalCount(part)
		if n < 1 || n > count || indices[n] {
			return nil, false
		}
		indices[n] = true
	}
	return indices, true
}
