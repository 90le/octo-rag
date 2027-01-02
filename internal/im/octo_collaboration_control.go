package im

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/Tencent/WeKnora/internal/logger"
	"github.com/Tencent/WeKnora/internal/types"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

const (
	teamDetails      = "查看详情"
	teamStop         = "停止任务"
	teamAdd          = "补充指令"
	teamRevise       = "修改目标"
	teamAsk          = "继续追问"
	teamUnavailable  = "当前会话没有可操作的协作任务，请核对任务号。"
	teamReceiptKey   = "octo_recent_teams"
	teamReceiptLimit = 8
)

type octoTeamCommand struct {
	action, id, content string
	fromCard            bool
	nativeSlash         bool
	nativeRevision      bool
	controlRequestID    string
	revision            *types.ChannelGoalRevision
	revisionReply       string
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
	if msg == nil || msg.Platform != platformOcto || isVoiceTranscribed(msg) {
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
	case teamRevise:
		return c.nativeSlash && c.id != "" && c.content != ""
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
	var found *octoTeamTurn
	s.octoTeams.Range(func(_, value any) bool {
		t := value.(*octoTeamTurn)
		if b.ownerMatches(t.owner) {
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
) (*octoTeamFollowup, bool, error) {
	if !b.teamOrigin() {
		return nil, true, ErrScopeDenied
	}
	channel, err := b.recheck(ctx)
	if err != nil {
		return nil, true, err
	}
	policy := OctoTeamPolicyFor(channel)
	send := func(text string) error {
		if text == "" || c.fromCard {
			return nil
		}
		if err := adapter.SendReply(ctx, msg, &ReplyMessage{Content: text, IsFinal: true}); err != nil {
			// The native adapter owns the pending reply and its retry. Returning a
			// handler error here would turn a safe delivery retry into failed input.
			logger.Warnf(ctx, "[IM] Collaboration control reply was not acknowledged")
		}
		return nil
	}
	if c.action == teamList {
		if !c.valid() {
			return nil, true, send("请发送 /tasks 查看本会话中可操作的任务。")
		}
		decision, aerr := s.acceptOctoTaskControl(ctx, b, scope, policy, octoTaskControlInput{
			RequestMessageID: b.msg.MessageID, SourceKind: octoSourceList,
			Action: octoActionList, ReceivedAt: s.octoControlReceivedAt(ctx, b, b.msg.MessageID),
		})
		if aerr != nil {
			logger.Warnf(ctx, "[IM] Octo task list admission failed")
			return nil, true, send("暂时无法核实任务记录，未执行操作。")
		}
		if decision.DigestMismatch {
			return nil, true, send(octoControlReplyForDecision(c, decision))
		}
		reply := s.nativeRunCommand(ctx, c, b, scope, policy, mapping)
		if !decision.StorageMissing && !decision.Replayed && decision.Accepted {
			_ = s.completeOctoTaskControl(ctx, b, b.msg.MessageID, octoActionList,
				octoControlApplied, octoOutcomeApplied, decision.ResultVersion, "")
		}
		return nil, true, send(reply)
	}

	target, targetErr := s.octoTaskTargetForCommand(ctx, c, b, scope, policy)
	if targetErr != nil {
		logger.Warnf(ctx, "[IM] Octo task target lookup failed")
		return nil, true, send("暂时无法核实任务记录，未执行操作。")
	}
	if target.ID != "" {
		c.id = target.ID
	}

	var syntaxReply string
	switch {
	case target.Ambiguous:
		syntaxReply = octoTaskAmbiguousReply(target.Candidates)
	case !target.Matched && (b.msg.Quote != nil || c.id != ""):
		syntaxReply = teamUnavailable
	case !c.valid() && c.action == teamRevise:
		syntaxReply = "请引用原题或原卡，并复制 /status 任务号 中的修改目标指令。未修改任务。"
	case !c.valid() && c.nativeSlash:
		syntaxReply = "请先用 /tasks 查看任务号，再发送 /status 任务号。暂停、恢复或重试请复制详情中的完整指令。"
	case !c.valid():
		syntaxReply = "请按进度卡中的格式发送指令，例如「查看详情 任务号」或「继续追问 任务号 问题」。"
	case !target.Matched:
		syntaxReply = teamUnavailable
	}
	if syntaxReply != "" {
		return nil, true, send(syntaxReply)
	}

	liveTeam := s.activeOctoTeam(c.id, b)
	needsLiveTeam := c.action == "pause" || c.action == "resume" || c.action == "retry" ||
		c.action == teamRevise || c.action == teamAdd
	runtimeTarget := s.octoCommandRuntimeFor(liveTeam, c, b)
	canAcceptLive := !needsLiveTeam || (liveTeam != nil && policy.Mode != types.CollaborationModeOff && runtimeTarget.Ready)
	decision := octoTaskControlDecision{}
	enforced := false
	if c.action != teamAsk && target.Ref != nil && !target.StorageUnavailable && canAcceptLive {
		if action, ok := octoTaskCommandAction(c); ok {
			var aerr error
			decision, aerr = s.acceptOctoTaskControl(ctx, b, scope, policy, octoTaskControlInput{
				RequestMessageID: b.msg.MessageID, TaskID: c.id,
				SourceKind: target.SourceKind, Action: action, Content: c.content,
				ExpectedVersion: octoCommandExpectedVersion(target.Ref),
				RuntimeVersion:  runtimeTarget.Version, RuntimePayload: runtimeTarget.Payload,
				MemberTaskID: runtimeTarget.MemberTaskID, MemberRunID: runtimeTarget.MemberRunID,
				NativeRevision:       c.nativeRevision,
				DeferLocalStopNotify: action == octoActionStop,
				ReceivedAt:           s.octoControlReceivedAt(ctx, b, b.msg.MessageID),
			})
			if aerr != nil {
				logger.Warnf(ctx, "[IM] Octo task control admission failed")
				return nil, true, send("暂时无法核实任务记录，未执行操作。")
			}
			if !decision.StorageMissing && decision.Outcome != octoOutcomeNotFound {
				enforced = true
			}
		}
	}
	readOnly := c.action == teamDetails
	if enforced {
		if decision.DigestMismatch || !decision.Replayed && !decision.Accepted {
			return nil, true, send(octoControlReplyForDecision(c, decision))
		}
		if decision.Replayed && !readOnly {
			return nil, true, send(octoControlReplyForDecision(c, decision))
		}
		if decision.Accepted {
			c.controlRequestID = b.msg.MessageID
			if c.action == teamRevise && runtimeTarget.Payload != "" {
				var revision types.ChannelGoalRevision
				if json.Unmarshal([]byte(runtimeTarget.Payload), &revision) == nil {
					c.revision = &revision
					c.revisionReply = runtimeTarget.Reply
				}
			}
		}
	}

	var reply string
	var replyRejected bool
	var followup *octoTeamFollowup
	switch {
	case c.nativeSlash && (c.action == teamDetails || c.action == teamStop):
		reply = s.nativeRunCommand(ctx, c, b, scope, policy, mapping)
	case c.action == teamStop || c.action == teamDetails || policy.Mode != types.CollaborationModeOff:
		// A user can see the delivered answer while SendReply is still
		// returning. Only a follow-up may consult the receipt ahead of the
		// live turn. Stop, details and supplements retain their live gates.
		t := liveTeam
		receipt, ok := b.recentTeam(mapping, c.id)
		if t != nil && (c.action != teamAsk || !ok) {
			reply, replyRejected = t.controlTurn(ctx, c, b, scope, policy)
		} else if ok {
			reply, followup, replyRejected = receipt.continueTurn(ctx, c, b, policy)
		} else if target.Ref != nil && (c.action == teamDetails || c.action == teamStop) {
			if c.action == teamStop {
				reply = s.nativeRunCommand(ctx, c, b, scope, policy, mapping)
			} else {
				reply = octoTaskStatusText(target.Ref)
			}
		}
	}
	if enforced && !decision.Replayed && decision.Accepted && c.action == teamStop && c.id != "" {
		s.notifyOctoTaskStopLocal(c.id)
	}
	if followup != nil {
		return followup, true, nil
	}
	if reply == "" {
		reply = teamUnavailable
		replyRejected = true
	}
	if enforced && !decision.Replayed && decision.Accepted {
		action, _ := octoTaskCommandAction(c)
		switch {
		case action == octoActionStop:
			_ = s.completeOctoTaskControl(ctx, b, b.msg.MessageID, action,
				octoControlAccepted, octoOutcomeAccepted, decision.ResultVersion, "")
		case action == octoActionList || action == octoActionStatus:
			_ = s.completeOctoTaskControl(ctx, b, b.msg.MessageID, action,
				octoControlApplied, octoOutcomeApplied, decision.ResultVersion, "")
		case replyRejected || reply == teamUnavailable:
			_ = s.completeOctoTaskControl(ctx, b, b.msg.MessageID, action,
				octoControlRejected, octoOutcomeStale, decision.ResultVersion, "action_rejected")
		default:
			_ = s.completeOctoTaskControl(ctx, b, b.msg.MessageID, action,
				octoControlApplied, octoOutcomeApplied, decision.ResultVersion, "")
		}
	} else if enforced && readOnly && !decision.Replayed {
		_ = s.completeOctoTaskControl(ctx, b, b.msg.MessageID, octoActionStatus,
			octoControlApplied, octoOutcomeApplied, decision.ResultVersion, "")
	}
	if c.fromCard {
		// Progress actions have no ordinary delivery slot. Terminal feedback is
		// the edit of the original card, never a second outbound message.
		return nil, true, nil
	}
	return nil, true, send(reply)
}

func (t *octoTeamTurn) controlTurn(ctx context.Context, c octoTeamCommand, b *octoExecutionBinding,
	scope *ExecutionScope, policy OctoTeamPolicy,
) (string, bool) {
	if t.room != b.room() {
		return "", true
	}
	owner := b.ownerMatches(t.owner)
	adminStop := c.action == teamStop && c.id != "" && b.msg.ChatType == ChatTypeGroup &&
		scope.CanManageScope && t.policy.AllowAdminStop && policy.AllowAdminStop
	if !owner && !adminStop {
		return "", true
	}
	if t.authorize(ctx) != nil {
		return "", true
	}
	t.mu.Lock()
	control, status, readUsage := t.control, t.status, t.readUsage
	if c.action == teamStop {
		if t.stopping || t.sending {
			t.mu.Unlock()
			return "任务正在结束，未重复停止。", false
		}
		t.stopping = true
		if t.status.StopReason == "" {
			t.status.StopReason = "user_stop"
			if !owner {
				t.status.StopReason = "admin_stop"
			}
		}
		t.mu.Unlock()
		// Close admission for queued children before cancelling the parent.
		// This works even while the runtime is still binding its callbacks.
		defer t.cancel()
		stop := control.Stop
		if !owner && control.AdminStop != nil {
			stop = control.AdminStop
		}
		if stop != nil {
			if err := stop(ctx); err != nil {
				logger.Warnf(ctx, "[IM] Child stop request failed, cancelling the parent turn")
			}
		}
		if len(status.Tasks) == 0 && c.nativeSlash {
			return "已请求中止当前回答。已发出的消息无法撤回。", false
		}
		return "NO_REPLY", false
	}
	closing := t.stopping || t.sending
	t.mu.Unlock()
	switch c.action {
	case teamDetails:
		usage := teamUsageText(b, directTeamUsage(ctx, b, readUsage))
		if len(status.Tasks) == 0 && status.StopReason != "no_progress" && c.nativeSlash && !closing {
			if c.id != "" {
				return "任务 " + c.id + " 主智能体正在执行，尚未分派子任务。" + usage, false
			}
			return "主智能体正在执行，尚未分派子任务。" + usage, false
		}
		policy.ShowNames = policy.ShowNames && t.policy.ShowNames
		policy.ShowTools = policy.ShowTools && t.policy.ShowTools
		summary := TeamProgressSummary(t.id, status, policy) + usage
		if !closing && control.Control != nil {
			summary += teamControlHints(t.id, status)
		}
		if !closing && control.Revise != nil && status.GroupID != "" {
			summary += revisionHint(t.id, status)
		}
		return summary, false
	case teamRevise:
		return t.revise(ctx, c, b)
	case "pause", "resume", "retry":
		if closing || control.Control == nil {
			return teamUnavailable, true
		}
		return controlMember(ctx, t.id, c, b.msg.MessageID, status, control)
	case teamAdd:
		if closing || control.Supplement == nil {
			return "任务暂时无法接收补充，请查看详情或在完成后继续追问。", true
		}
		requestID := c.controlRequestID
		if requestID == "" {
			requestID = b.msg.MessageID
		}
		if err := control.Supplement(ctx, requestID, c.content); err != nil {
			return "未能确认补充指令已接收，请查看详情。", true
		}
		return "已将补充指令交给主智能体。", false
	case teamAsk:
		return "任务仍在进行，请用「补充指令 " + t.id + " 内容」，或在完成后继续追问。", true
	}
	return "", true
}

func directTeamUsage(ctx context.Context, b *octoExecutionBinding, read func(context.Context) *types.CollaborationUsage) *types.CollaborationUsage {
	if b == nil || b.msg.ChatType != ChatTypeDirect || b.msg.UserID == "" || read == nil {
		return nil
	}
	bounded, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Second)
	defer cancel()
	return read(bounded)
}

func teamUsageText(b *octoExecutionBinding, u *types.CollaborationUsage) string {
	if b == nil || b.msg.ChatType != ChatTypeDirect || b.msg.UserID == "" || u == nil {
		return ""
	}
	tokens := func(t types.AttemptTotals) string {
		if t.Calls == t.Unknown+t.Pending && t.Calls > 0 {
			return "未知"
		}
		return fmt.Sprintf("已报告 %d Token", t.TotalTokens)
	}
	cache := "缓存未报告"
	if u.Total.CacheReported > 0 {
		cache = fmt.Sprintf("缓存读取 %d Token（%d 次有报告）", u.Total.CacheReadTokens, u.Total.CacheReported)
	}
	return fmt.Sprintf("\n总用量%s，共 %d 次请求（业务 %d 次，摘要 %d 次、%s，旧记录 %d 次），其中重试 %d 次。%s，用量未知 %d 次，待结算 %d 次。",
		tokens(u.Total), u.Total.Calls, u.Business.Calls, u.Summary.Calls, tokens(u.Summary), u.Legacy.Calls, u.Retry.Calls, cache, u.Total.Unknown, u.Total.Pending)
}

// The inbox retains the actual outbound answer. Never keep model text, raw
// calls, votes, prices, credentials or a reusable capability in session metadata.
type octoTeamReceipt struct {
	Usage              *types.CollaborationUsage `json:"usage,omitempty"`
	ID, Owner, InputID string
	Result             ProcessingResult
	Pending, Partial   bool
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
		json.Unmarshal(mapping.Metadata, &metadata) != nil || !b.metadataMatches(metadata) {
		return octoTeamReceipt{}, false
	}
	for _, r := range recentTeamReceipts(metadata) {
		if r.ID == id && b.ownerMatches(r.Owner) {
			return r, true
		}
	}
	return octoTeamReceipt{}, false
}

func (b *octoExecutionBinding) rememberTeam(parent context.Context, r octoTeamReceipt, policy OctoTeamPolicy) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(parent), 3*time.Second)
	defer cancel()
	r.Status.GroupID = ""
	r.Status.FirstIssue = types.PublicTeamIssue(r.Status.FirstIssue)
	r.Status.StopReason = types.PublicTeamIssue(r.Status.StopReason)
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
		if json.Unmarshal(mapping.Metadata, &metadata) != nil || !b.metadataMatches(metadata) {
			return ErrScopeDenied
		}
		list := []octoTeamReceipt{r}
		for _, old := range recentTeamReceipts(metadata) {
			if old.ID != r.ID && len(list) < teamReceiptLimit {
				list = append(list, old)
			}
		}
		data, err := json.Marshal(list)
		// Keep the newest receipt readable even at the metadata limit.
		for len(data) > 64<<10 && len(list) > 1 {
			list = list[:len(list)-1]
			data, err = json.Marshal(list)
		}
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

func (b *octoExecutionBinding) metadataMatches(metadata map[string]string) bool {
	if stable := metadata["stable_identity"]; stable != "" {
		return stable == b.stableOwnerIdentity()
	}
	return b.scopeDigest != "" && metadata["execution_scope"] == b.scopeDigest
}

type octoTeamReplyReader interface {
	DeliveredTeamReply(ctx context.Context, inputID string, caller *IncomingMessage) (string, error)
}

func (r octoTeamReceipt) continueTurn(ctx context.Context, c octoTeamCommand, b *octoExecutionBinding,
	policy OctoTeamPolicy,
) (string, *octoTeamFollowup, bool) {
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
			if r.Partial {
				end = "部分完成，具体以原回复及最新文件回执为准"
			}
		case ProcessingStopped:
			end = "已停止"
		}
		return TeamProgressSummary(r.ID, r.Status, policy) + "\n" + end + teamUsageText(b, r.Usage), nil, false
	case teamAsk:
		if answer != "" {
			return "", &octoTeamFollowup{question: c.content, quote: &QuotedMessage{
				Content: answer, IsBotMessage: true,
			}}, false
		}
		return "未能确认原任务已送达，请引用原回复重新提问。", nil, true
	default:
		return "任务已结束，未重复执行。", nil, true
	}
}
