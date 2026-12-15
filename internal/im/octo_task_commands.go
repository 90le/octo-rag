package im

import (
	"context"
	"crypto/sha256"
	"fmt"
	"slices"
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
// Unqualified status/stop stay on the ordinary question path.
func nativeTaskCommand(text string, quoted bool) (octoTeamCommand, bool) {
	action, tail := cutTeamField(strings.TrimSpace(text))
	cmd := octoTeamCommand{nativeSlash: true}
	switch strings.ToLower(action) {
	case "/tasks":
		cmd.action = teamList
	case "/status", "/stop":
		if tail == "" && !quoted {
			return cmd, false
		}
		cmd.action = teamDetails
		if strings.EqualFold(action, "/stop") {
			cmd.action = teamStop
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
	if i < 0 || q.SenderID != b.msg.UserID || q.MessageID == "" || len(q.MessageID) > 20 || strings.Trim(q.MessageID, "0123456789") != "" {
		return "", false
	}
	id := b.teamIDForInput(b.msg.MessageID[:i+1] + q.MessageID)
	return id, c.id == "" || id == c.id
}

func (s *Service) listLiveTeams(ctx context.Context, b *octoExecutionBinding) string {
	owner := b.ownerDigest()
	var rows []string
	s.octoTeams.Range(func(_, v any) bool {
		t := v.(*octoTeamTurn)
		if t.owner == owner && t.room == b.room() && t.authorize(ctx) == nil {
			t.mu.Lock()
			status, closing := t.status, t.sending || t.stopping
			t.mu.Unlock()
			if !closing {
				rows = append(rows, fmt.Sprintf("%s · %s", t.id, NewTeamProgressView(status.Tasks, t.policy).Counts()))
			}
		}
		return true
	})
	if len(rows) == 0 {
		return "当前会话未找到本人正在执行的协作任务。"
	}
	slices.Sort(rows)
	return "本会话中我发起的协作任务（当前执行实例）\n" + strings.Join(rows, "\n") + "\n查看 /status 任务号，停止 /stop 任务号"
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

func controlMember(ctx context.Context, id string, c octoTeamCommand, status types.ChannelCollaborationStatus, control types.ChannelCollaborationControl) string {
	const stale = "指令已失效或当前不可操作，请重新查看任务详情。"
	var match *types.ChannelCollaborationTask
	for i, t := range status.Tasks {
		if t.ID != "" && t.RunID != "" && t.ControlAction == c.action && memberSelector(id, t) == c.content {
			if match != nil {
				return stale
			}
			match = &status.Tasks[i]
		}
	}
	if match == nil || control.Control(ctx, match.ID, match.RunID, c.action, match.ControlVersion) != nil {
		return stale
	}
	switch c.action {
	case "pause":
		return "已请求暂停该子任务。已开始的操作可能仍在执行。"
	case "resume":
		return "已提交恢复请求，原任务期限不变。"
	default:
		return "已提交该子任务的安全重试请求，请查看任务进度。"
	}
}
