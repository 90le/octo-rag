package im

import "context"

// ClearCommand implements /clear.
// It soft-deletes the current ChannelSession and clears the LLM context so
// the next message starts a completely fresh conversation.
type ClearCommand struct{}

// NewSessionCommand uses the existing lazy session creation path.
type NewSessionCommand struct{ ClearCommand }

// Name identifies the explicit session reset command.
func (*NewSessionCommand) Name() string { return "new" }

// Description explains when a new conversation starts.
func (*NewSessionCommand) Description() string {
	return "下一条消息开启新会话，原任务和文件不迁移"
}

func newClearCommand() *ClearCommand { return &ClearCommand{} }

func (c *ClearCommand) Name() string { return "clear" }
func (c *ClearCommand) Description() string {
	return "结束当前会话，保留历史记录"
}

// Execute requests a reset only for a standalone command.
func (c *ClearCommand) Execute(_ context.Context, _ *CommandContext, args []string) (*CommandResult, error) {
	if len(args) != 0 {
		return &CommandResult{Content: "切换会话的指令不接受参数，请单独发送 /new 或 /clear。"}, nil
	}
	return &CommandResult{
		Content: "下条消息将开始新会话。原会话历史保留，旧文件请从原任务取回。",
		Action:  ActionClear,
	}, nil
}
