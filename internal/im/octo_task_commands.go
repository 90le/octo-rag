package im

import (
	"context"
	"crypto/sha256"
	"fmt"
	"strings"

	"github.com/Tencent/WeKnora/internal/types"
)

const teamList = "列出本人在途协作"

// Keep the original message intact for quoting and reauthorization.
// Accept only the two file operations, never an edit or a confirmation.
func nativeFileCommand(text string) string {
	fields := strings.Fields(text)
	if len(fields) == 1 && strings.EqualFold(fields[0], "/files") {
		return "查看文件"
	}
	if len(fields) != 2 || !strings.EqualFold(fields[0], "/send") {
		return ""
	}
	if strings.EqualFold(fields[1], "all") {
		return "把文件全部发给我"
	}
	if len(fields[1]) > 2 || strings.Trim(fields[1], "0123456789") != "" {
		return ""
	}
	return "重发文件 " + fields[1]
}

// Only called with the command body validated by the native adapter.
// Unbound channels retain the original status and stop path.
func nativeTaskCommand(text string, scoped bool) (octoTeamCommand, bool) {
	action, tail := cutTeamField(strings.TrimSpace(text))
	cmd := octoTeamCommand{nativeSlash: true}
	switch strings.ToLower(action) {
	case "/tasks":
		cmd.action = teamList
	case "/status", "/stop":
		if tail == "" && !scoped {
			return cmd, false
		}
		cmd.action = teamDetails
		if strings.EqualFold(action, "/stop") {
			cmd.action = teamStop
		}
	case "/revise", "修改目标":
		cmd.action = teamRevise
		if strings.HasPrefix(tail, "v") {
			// Omit only the task handle when replying to the native
			// original question or a live card. Never infer the version.
			cmd.content = tail
			return cmd, true
		}
	case "/pause", "/resume", "/retry":
		cmd.action = strings.ToLower(action[1:])
	default:
		return cmd, false
	}
	cmd.id, cmd.content = cutTeamField(tail)
	return cmd, true
}

// Session, actor, room and policy are part of the handle. Never fall back
// to the only live task when the native quote is stale or conflicts with an ID.
func (b *octoExecutionBinding) quotedTeamID(c octoTeamCommand) (string, bool) {
	q := b.msg.Quote
	if !c.nativeSlash || q == nil || c.action == teamList {
		return c.id, true
	}
	i := strings.LastIndexByte(b.msg.MessageID, ':')
	if i < 0 || q.MessageID == "" || len(q.MessageID) > 20 || strings.Trim(q.MessageID, "0123456789") != "" {
		return "", false
	}
	source := b.msg.MessageID[:i+1] + q.MessageID
	if c.action == teamRevise && q.IsBotMessage {
		resolver, ok := b.adapter.(interface{ ActiveProgressInput(string) string })
		if !ok {
			return "", false
		}
		source = resolver.ActiveProgressInput(q.MessageID)
		if source == "" {
			return "", false
		}
	} else if q.SenderID != b.msg.UserID {
		return "", false
	}
	id := b.teamIDForInput(source)
	return id, c.id == "" || id == c.id
}

// A short selector binds the displayed command to one run and revision.
// It conveys no authority. The owner, room and policy are checked separately.
func memberSelector(id string, t types.ChannelCollaborationTask) string {
	sum := sha256.Sum256([]byte(fmt.Sprintf("%s:%s:%s:%s:%d", id, t.ID, t.RunID, t.ControlAction, t.ControlVersion)))
	return fmt.Sprintf("%x", sum[:6])
}

func teamControlHints(id string, status types.ChannelCollaborationStatus) string {
	var out strings.Builder
	for i, t := range status.Tasks {
		if t.ID == "" || t.RunID == "" {
			continue
		}
		switch t.ControlAction {
		case "pause", "resume", "retry":
			fmt.Fprintf(&out, "\n子任务 %d · /%s %s %s", i+1, t.ControlAction, id, memberSelector(id, t))
		}
	}
	return out.String()
}

func controlMember(
	ctx context.Context,
	id string,
	c octoTeamCommand,
	requestID string,
	status types.ChannelCollaborationStatus,
	control types.ChannelCollaborationControl,
) (string, bool) {
	const stale = "指令已失效或当前不可操作，请重新查看任务详情。"
	var match *types.ChannelCollaborationTask
	for i, t := range status.Tasks {
		if t.ID != "" && t.RunID != "" && t.ControlAction == c.action && memberSelector(id, t) == c.content {
			if match != nil {
				return stale, true
			}
			match = &status.Tasks[i]
		}
	}
	if match == nil {
		return stale, true
	}
	var err error
	if control.ControlWithRequestID != nil && requestID != "" {
		err = control.ControlWithRequestID(ctx, requestID, match.ID, match.RunID, c.action, match.ControlVersion)
	} else if control.Control != nil {
		err = control.Control(ctx, match.ID, match.RunID, c.action, match.ControlVersion)
	} else {
		return stale, true
	}
	if err != nil {
		return stale, true
	}
	switch c.action {
	case "pause":
		return "已请求暂停该子任务。已开始的操作可能仍在执行。", false
	case "resume":
		return "已提交恢复请求，原任务期限不变。", false
	default:
		return "已提交该子任务的安全重试请求，请查看任务进度。", false
	}
}
