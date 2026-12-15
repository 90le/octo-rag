package im

import "context"

// StopCommand implements /stop.
// It cancels the in-flight QA request for the current user+chat, allowing the
// user to abort a long-running ReAct reasoning chain without waiting for it to
// complete. If no request is in progress the command simply acknowledges.
type StopCommand struct{}

func newStopCommand() *StopCommand { return &StopCommand{} }

func (c *StopCommand) Name() string        { return "stop" }
func (c *StopCommand) Description() string { return "中止当前正在进行的回答" }

// Execute requests cancellation without guessing a target from free text.
func (c *StopCommand) Execute(_ context.Context, _ *CommandContext, args []string) (*CommandResult, error) {
	if len(args) != 0 {
		return &CommandResult{Content: "请单独发送 /stop，未停止任何任务。"}, nil
	}
	return &CommandResult{
		Content: "✅ 已请求中止当前回答。",
		Action:  ActionStop,
	}, nil
}

type statusCommand struct{}

func (statusCommand) Name() string { return "status" }
func (statusCommand) Description() string {
	return "查看本人当前会话的问答排队和执行状态"
}

func (statusCommand) Execute(_ context.Context, _ *CommandContext, args []string) (*CommandResult, error) {
	if len(args) != 0 {
		return &CommandResult{Content: "请单独发送 /status 查看当前会话。"}, nil
	}
	return &CommandResult{Action: actionStatus}, nil
}

// Match only one session-bound request. Never leave a generic Redis stop
// marker: if no target exists such a marker cancels the next question.
func (s *Service) commandTask(ctx context.Context, key string, session *ChannelSession, stop bool) string {
	const unknown = "没有找到可核实的当前任务。"
	const multiple = "有多个任务，未停止任何任务。请从对应的任务卡操作。"
	raw, loaded := s.inflight.Load(key)
	var active *inflightEntry
	if loaded {
		active = raw.(*inflightEntry)
	}
	remoteSession, remoteMsg, remote := s.loadInflightMapping(ctx, key)
	q := s.qaQueue
	q.mu.Lock()
	var queued *qaRequest
	for _, r := range q.queue {
		if r.userKey != key {
			continue
		}
		if queued != nil || loaded || remote {
			q.mu.Unlock()
			return multiple
		}
		queued = r
	}
	if queued != nil {
		defer q.mu.Unlock()
		if session == nil || queued.session == nil || queued.session.ID != session.SessionID {
			return unknown
		}
		if !stop {
			return "当前任务正在排队。"
		}
		q.removeLocked(key)
		return "已取消排队中的任务。"
	}
	q.mu.Unlock()
	if loaded {
		if session != nil && active.sessionID != session.SessionID {
			return unknown
		}
		target := active.target.Load()
		if remote && (target == nil || target.sessionID != remoteSession || target.assistantMessageID != remoteMsg) {
			return multiple
		}
		if !stop {
			return "当前任务正在执行。"
		}
		if !s.inflight.CompareAndDelete(key, active) {
			return unknown
		}
		active.cancel()
		if target != nil {
			_ = s.writeStopEvent(ctx, target.sessionID, target.assistantMessageID)
		}
		return "已请求中止当前回答。已发出的消息无法撤回。"
	}
	if !remote || session == nil || session.SessionID != remoteSession || remoteMsg == "" {
		return unknown
	}
	if !stop {
		return "已找到运行中的任务记录，等待处理结果。"
	}
	if err := s.writeStopEvent(ctx, remoteSession, remoteMsg); err != nil {
		return "无法确认停止请求已提交，请核实任务状态。"
	}
	return "已提交停止请求，等待执行端确认。"
}
