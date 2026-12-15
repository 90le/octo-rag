package im

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/Tencent/WeKnora/internal/agent/collaboration"
	"github.com/Tencent/WeKnora/internal/logger"
	"github.com/Tencent/WeKnora/internal/octobusiness"
	"github.com/Tencent/WeKnora/internal/types"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

const (
	teamDetails      = "查看详情"
	teamStop         = "停止任务"
	teamAdd          = "补充指令"
	teamAsk          = "继续追问"
	teamUnavailable  = "当前会话没有可操作的协作任务，请核对任务号。"
	teamReceiptKey   = "octo_recent_teams"
	teamReceiptLimit = 8
)

type octoTeamCommand struct {
	action, id, content string
	fromCard            bool
	nativeSlash         bool
}

func cutTeamField(s string) (string, string) {
	i := strings.IndexFunc(s, unicode.IsSpace)
	if i < 0 {
		return s, ""
	}
	return s[:i], strings.TrimSpace(s[i:])
}

// Parse only an entire native text command. Quoted content, files and strings
// such as "请说明如何停止任务" cannot control a run. Confirmation and approval
// always stay on the existing authenticated confirmation path.
func parseOctoTeamCommand(msg *IncomingMessage) octoTeamCommand {
	if msg == nil || msg.Platform != platformOcto {
		return octoTeamCommand{}
	}
	c := octoTeamCommand{fromCard: msg.Extra["octo_progress_control"] == "true"}
	if msg.MessageType != MessageTypeText && msg.MessageType != "" {
		return c
	}
	action, tail := cutTeamField(strings.TrimSpace(imQuestionText(msg)))
	switch action {
	case teamDetails, teamStop, teamAdd, teamAsk:
		c.action = action
	default:
		return c
	}
	c.id, c.content = cutTeamField(tail)
	return c
}

func (c octoTeamCommand) valid() bool {
	if c.fromCard && (c.action != teamStop || c.id == "") {
		return false
	}
	if c.id != "" && !teamProgressID.MatchString(c.id) {
		return false
	}
	switch c.action {
	case teamList:
		return c.id == "" && c.content == ""
	case "pause", "resume", "retry":
		return c.id != "" && teamProgressID.MatchString(c.content)
	case teamDetails, teamStop:
		return c.content == ""
	case teamAdd, teamAsk:
		return c.id != "" && c.content != ""
	}
	return false
}

func (s *Service) activeOctoTeam(id string, b *octoExecutionBinding) *octoTeamTurn {
	if id != "" {
		entry, _ := s.octoTeams.Load(id)
		t, _ := entry.(*octoTeamTurn)
		return t
	}
	// No card or task handle: an unqualified stop/details may only target the
	// caller's own *single* live task. Never guess among multiple tasks.
	owner := b.ownerDigest()
	var found *octoTeamTurn
	s.octoTeams.Range(func(_, value any) bool {
		t := value.(*octoTeamTurn)
		if t.owner == owner {
			if found != nil {
				found = nil
				return false
			}
			found = t
		}
		return true
	})
	return found
}

func (s *Service) handleOctoTeamCommand(ctx context.Context, c octoTeamCommand, b *octoExecutionBinding,
	mapping *ChannelSession, scope *ExecutionScope, adapter Adapter, msg *IncomingMessage,
) (*octoTeamFollowup, error) {
	if !b.teamOrigin() {
		return nil, ErrScopeDenied
	}
	channel, err := b.recheck(ctx)
	if err != nil {
		return nil, err
	}
	var reply string
	id, matched := b.quotedTeamID(c)
	c.id = id
	policy := OctoTeamPolicyFor(channel)
	switch {
	case !matched:
		reply = teamUnavailable
	case !c.valid() && c.nativeSlash:
		reply = "请先用 /tasks 查看任务号，再发送 /status 任务号。暂停、恢复或重试请复制详情中的完整指令。"
	case !c.valid():
		reply = "请按进度卡中的格式发送指令，例如「查看详情 任务号」或「继续追问 任务号 问题」。"
	case c.nativeSlash && (c.action == teamList || c.action == teamDetails || c.action == teamStop):
		reply = s.nativeRunCommand(ctx, c, b, scope, policy, mapping)
	case c.action == teamStop || policy.Mode != types.CollaborationModeOff:
		// A user can see the delivered answer while SendReply is still
		// returning. Only a follow-up may consult the receipt ahead of the
		// live turn. Stop, details and supplements retain their live gates.
		t := s.activeOctoTeam(c.id, b)
		receipt, ok := b.recentTeam(mapping, c.id)
		if t != nil && (c.action != teamAsk || !ok) {
			reply = t.controlTurn(ctx, c, b, scope, policy)
		} else if ok {
			var follow *octoTeamFollowup
			reply, follow = receipt.continueTurn(ctx, c, b, policy)
			if follow != nil {
				return follow, nil
			}
		}
	}
	if c.fromCard {
		// Progress actions have no ordinary delivery slot. Terminal feedback is
		// the edit of the original card, never a second outbound message.
		return nil, nil
	}
	if reply == "" {
		reply = teamUnavailable
	}
	if err := adapter.SendReply(ctx, msg, &ReplyMessage{Content: reply, IsFinal: true}); err != nil {
		// The native adapter owns the pending reply and its retry. Returning a
		// handler error here would turn a safe delivery retry into failed input.
		logger.Warnf(ctx, "[IM] Collaboration control reply was not acknowledged")
	}
	return nil, nil
}

func (t *octoTeamTurn) controlTurn(ctx context.Context, c octoTeamCommand, b *octoExecutionBinding,
	scope *ExecutionScope, policy OctoTeamPolicy,
) string {
	if t.room != b.room() {
		return ""
	}
	owner := t.owner == b.ownerDigest()
	adminStop := c.action == teamStop && c.id != "" && b.msg.ChatType == ChatTypeGroup &&
		scope.CanManageScope && t.policy.AllowAdminStop && policy.AllowAdminStop
	if !owner && !adminStop {
		return ""
	}
	if t.authorize(ctx) != nil {
		return ""
	}
	t.mu.Lock()
	control, status := t.control, t.status
	if c.action == teamStop {
		if t.stopping || t.sending {
			t.mu.Unlock()
			return "任务正在结束，未重复停止。"
		}
		t.stopping = true
		t.mu.Unlock()
		// Close admission for queued children before cancelling the parent.
		// This works even while the runtime is still binding its callbacks.
		defer t.cancel()
		if control.Stop != nil {
			if err := control.Stop(ctx); err != nil {
				logger.Warnf(ctx, "[IM] Child stop request failed, cancelling the parent turn")
			}
		}
		return "NO_REPLY"
	}
	closing := t.stopping || t.sending
	t.mu.Unlock()
	switch c.action {
	case teamDetails:
		policy.ShowNames = policy.ShowNames && t.policy.ShowNames
		policy.ShowTools = policy.ShowTools && t.policy.ShowTools
		summary := TeamProgressSummary(t.id, status, policy)
		if !closing && control.Control != nil {
			summary += teamControlHints(t.id, status)
		}
		if !closing && control.Supplement != nil && len(status.Tasks) > 1 && status.Revision > 0 {
			summary += "\n复制保留指令会停止其他分支。可在末尾加空格和「只给三点结论，不发附件」。"
			for i, task := range status.Tasks {
				if retentionEligible(task) {
					summary += fmt.Sprintf("\n补充指令 %s 只保留第%d项 %s", t.id, i+1, keepTaskSelector(t.id, status, i))
				}
			}
		}
		return summary
	case "pause", "resume", "retry":
		if closing || control.Control == nil {
			return teamUnavailable
		}
		return controlMember(ctx, t.id, c, status, control)
	case teamAdd:
		if closing || control.Supplement == nil {
			return "任务暂时无法接收补充，请查看详情或在完成后继续追问。"
		}
		hold := octobusiness.ExplicitlyProhibitsFileDelivery(c.content)
		if hold {
			// A failed or uncertain amendment must never reopen the old permission.
			t.mu.Lock()
			if t.stopping || t.sending {
				t.mu.Unlock()
				return teamUnavailable
			}
			t.noFiles = true
			ctx = collaboration.WithoutGoalFiles(ctx)
			t.mu.Unlock()
		}
		instruction, remainder := cutTeamField(c.content)
		selector, amendment := cutTeamField(remainder)
		if index, explicit := keepTaskIndex(instruction); explicit {
			// A retained run can support a smaller summary of the same evidence.
			// Do not apply arbitrary new actions to an old snapshot.
			switch amendment {
			case "", "只给三点结论":
			case "不发附件", "只给三点结论，不发附件":
				if !hold {
					return teamUnavailable
				}
			default:
				if hold {
					return "已禁止继续发送附件，未修改分工。请复制详情中的完整保留指令。"
				}
				return "未修改任务。请复制详情中的完整保留指令，或在完成后另行提问。"
			}
			if index < 0 || index >= len(status.Tasks) || status.Revision <= 0 || selector == "" || selector != keepTaskSelector(t.id, status, index) {
				if hold {
					return "已禁止继续发送附件。请另行查看详情并复制完整保留指令，尚未修改分工。"
				}
				return "请先核对当前执行，发送「查看详情 " + t.id + "」并复制完整的保留指令。未修改任务。"
			}
			task := status.Tasks[index]
			if !retentionEligible(task) {
				return teamUnavailable
			}
			if amendment != "" {
				instruction += "，" + amendment
			}
			change := collaboration.WithRetainedRun(ctx, status.Revision, task.ID, task.RunID)
			if err := control.Supplement(change, b.msg.MessageID, instruction); err != nil {
				return "任务状态已变化或无法确认修订，请重新查看详情。"
			}
			t.mu.Lock()
			t.retainedRun = task.RunID
			t.mu.Unlock()
			summary := fmt.Sprintf("仅保留成员 %d。已请求停止其他分支，已发出的消息无法撤回。", index+1)
			if hold {
				summary += " 已禁止后续附件发送。"
			}
			return summary
		}
		if hold && strings.Contains(c.content, "只保留") {
			return "已禁止继续发送附件，未修改分工。请复制详情中的完整保留指令。"
		}
		if strings.Contains(c.content, "只保留") {
			return "未修改分工，请查看详情并复制完整保留指令。"
		}
		if err := control.Supplement(ctx, b.msg.MessageID, c.content); err != nil {
			if hold {
				return "已禁止继续发送附件，其他补充未确认。已提交的投递无法撤回。"
			}
			return "未能确认补充指令已接收，请查看详情。"
		}
		if hold {
			return "已禁止继续发送附件，已提交的投递无法撤回。其他要求仅补充给主智能体。"
		}
		return "已将补充指令交给主智能体。未自动修改成员分工和投递范围。"
	case teamAsk:
		return "任务仍在进行，请用「补充指令 " + t.id + " 内容」，或在完成后继续追问。"
	}
	return ""
}

func retentionEligible(task types.ChannelCollaborationTask) bool {
	if task.ID == "" || task.RunID == "" {
		return false
	}
	switch task.Status {
	case "succeeded", "running", "waiting", "queued", "paused":
		return true
	}
	return false
}

// Bind both the displayed ordinal and underlying execution to the exact
// snapshot. The opaque handle never exposes internal task or run IDs.
func keepTaskSelector(id string, status types.ChannelCollaborationStatus, index int) string {
	return memberSelector(fmt.Sprintf("keep:%s:%s:%d:%d", id, status.GroupID, status.Revision, index), status.Tasks[index])
}

// Only a complete native instruction can discard work. Never extract an
// ordinal from a broader change request or an explanation of a command.
func keepTaskIndex(content string) (int, bool) {
	value, ok := strings.CutPrefix(strings.TrimSuffix(strings.TrimSpace(content), "。"), "只保留第")
	if !ok {
		return -1, false
	}
	n, ok := strings.CutSuffix(value, "项")
	if !ok {
		return -1, true
	}
	for i, c := range []rune("一二三四五六七八九十") {
		if n == string(c) {
			return i, true
		}
	}
	i, err := strconv.Atoi(n)
	if err != nil || i < 1 || strconv.Itoa(i) != n {
		return -1, true
	}
	return i - 1, true
}

// The inbox retains the actual outbound answer. Never keep model text, raw
// calls, votes, prices, credentials or a reusable capability in session metadata.
type octoTeamReceipt struct {
	ID, Owner, InputID string
	Result             ProcessingResult
	Pending            bool
	Status             types.ChannelCollaborationStatus
	FinishedAt         int64
}

func recentTeamReceipts(metadata map[string]string) []octoTeamReceipt {
	var receipts []octoTeamReceipt
	raw := metadata[teamReceiptKey]
	if raw == "" || len(raw) > 64<<10 || json.Unmarshal([]byte(raw), &receipts) != nil || len(receipts) > teamReceiptLimit {
		return nil
	}
	cutoff := time.Now().Add(-24 * time.Hour).Unix()
	return slices.DeleteFunc(receipts, func(r octoTeamReceipt) bool {
		return r.FinishedAt < cutoff || !teamProgressID.MatchString(r.ID) || len(r.Status.Tasks) > types.MaxCollaborationMembers
	})
}

func (b *octoExecutionBinding) recentTeam(mapping *ChannelSession, id string) (octoTeamReceipt, bool) {
	var metadata map[string]string
	if !teamProgressID.MatchString(id) || mapping.ID != b.mappingID || mapping.SessionID != b.sessionID ||
		json.Unmarshal(mapping.Metadata, &metadata) != nil || metadata["execution_scope"] != b.scopeDigest {
		return octoTeamReceipt{}, false
	}
	for _, r := range recentTeamReceipts(metadata) {
		if r.ID == id && r.Owner == b.ownerDigest() {
			return r, true
		}
	}
	return octoTeamReceipt{}, false
}

func (b *octoExecutionBinding) rememberTeam(parent context.Context, r octoTeamReceipt, policy OctoTeamPolicy) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(parent), 3*time.Second)
	defer cancel()
	r.Status.GroupID = ""
	r.Status.Tasks = slices.Clone(r.Status.Tasks)
	for i, task := range r.Status.Tasks {
		task = task.Public(types.OctoTeamRoleLabel)
		task.ID, task.RunID, task.Role = "", "", ""
		switch task.Status {
		case "queued", "running", "waiting", "cancelling", "paused":
			// A final receipt never advertises a live action or an approval
			// opportunity that no longer belongs to an active parent.
			task.Status = "needs_attention"
			if r.Result == ProcessingStopped {
				task.Status = "interrupted"
			}
		}
		if !policy.ShowNames {
			task.Name = ""
		}
		if !policy.ShowTools {
			task.Phase, task.ToolName = "", ""
		}
		r.Status.Tasks[i] = task
	}
	// Serialize concurrent completions without replacing the scope stamp or
	// resurrecting a cleared mapping. No retry of the operation or answer.
	err := b.service.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var mapping ChannelSession
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).
			Where("id = ? AND tenant_id = ? AND im_channel_id = ? AND session_id = ? AND status = ?",
				b.mappingID, b.tenantID, b.channelID, b.sessionID, "active").First(&mapping).Error; err != nil {
			return err
		}
		var metadata map[string]string
		if json.Unmarshal(mapping.Metadata, &metadata) != nil || metadata["execution_scope"] != b.scopeDigest {
			return ErrScopeDenied
		}
		list := []octoTeamReceipt{r}
		for _, old := range recentTeamReceipts(metadata) {
			if old.ID != r.ID && len(list) < teamReceiptLimit {
				list = append(list, old)
			}
		}
		data, err := json.Marshal(list)
		if err != nil {
			return err
		}
		metadata[teamReceiptKey] = string(data)
		encoded, err := json.Marshal(metadata)
		if err != nil {
			return err
		}
		return tx.Model(&mapping).UpdateColumn("metadata", types.JSON(encoded)).Error
	})
	if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
		logger.Warnf(ctx, "[IM] Unable to save the collaboration follow-up pointer")
	}
}

type octoTeamReplyReader interface {
	DeliveredTeamReply(ctx context.Context, inputID string, caller *IncomingMessage) (string, error)
}

func (r octoTeamReceipt) continueTurn(ctx context.Context, c octoTeamCommand, b *octoExecutionBinding,
	policy OctoTeamPolicy,
) (string, *octoTeamFollowup) {
	result := r.Result
	var answer string
	if r.Pending || (c.action == teamAsk && result == ProcessingCompleted) {
		if reader, ok := b.adapter.(octoTeamReplyReader); ok {
			text, err := reader.DeliveredTeamReply(ctx, r.InputID, &b.msg)
			if err == nil && strings.TrimSpace(text) != "" && text != "NO_REPLY" {
				answer = text
				result = ProcessingCompleted
			}
		}
	}
	switch c.action {
	case teamDetails:
		end := "未能完成或未确认送达"
		switch result {
		case ProcessingCompleted:
			end = "已完成，汇总见原回复"
		case ProcessingStopped:
			end = "已停止"
		}
		return TeamProgressSummary(r.ID, r.Status, policy) + "\n" + end, nil
	case teamAsk:
		if answer != "" {
			return "", &octoTeamFollowup{question: c.content, quote: &QuotedMessage{
				Content: answer, IsBotMessage: true,
			}}
		}
		return "未能确认原任务已送达，请引用原回复重新提问。", nil
	default:
		return "任务已结束，未重复执行。", nil
	}
}
