package octo

import (
	"context"
	"time"

	"github.com/Tencent/WeKnora/internal/logger"
)

const commandMenuPublishTimeout = 10 * time.Second

// BotCommand describes one safe native slash command published via POST /v1/bot/setCommands.
type BotCommand struct {
	Command     string `json:"command"`
	Description string `json:"description"`
}

// DefaultBotCommands returns the safe native Octo slash commands published on User Bot startup.
func DefaultBotCommands() []BotCommand {
	return []BotCommand{
		{Command: "help", Description: "查看可用指令与使用帮助"},
		{Command: "status", Description: "查看当前任务状态与进度"},
		{Command: "tasks", Description: "查看当前会话排队与在途任务"},
		{Command: "files", Description: "查看本轮可取回的文件列表"},
		{Command: "new", Description: "开启新会话并重置上下文"},
		{Command: "clear", Description: "清空当前对话上下文"},
		{Command: "stop", Description: "停止当前正在执行的任务"},
	}
}

// PublishCommands publishes Octo's safe native slash commands via
// POST /v1/bot/setCommands for User Bots (`bf_`). App Bots are skipped cleanly.
func (a *Adapter) PublishCommands(ctx context.Context) error {
	if a == nil || a.api == nil || !isUserBotToken(a.api.token) {
		return nil
	}
	callCtx := ctx
	var cancel context.CancelFunc
	if _, hasDeadline := ctx.Deadline(); !hasDeadline {
		callCtx, cancel = context.WithTimeout(ctx, commandMenuPublishTimeout)
		defer cancel()
	}
	return a.api.post(callCtx, "/v1/bot/setCommands", map[string]any{
		"commands": DefaultBotCommands(),
	}, nil)
}

func (a *Adapter) publishCommandMenu(ctx context.Context) {
	if err := a.PublishCommands(ctx); err != nil && ctx.Err() == nil {
		logger.Warnf(ctx, "[IM] Octo setCommands failed (channel=%s): %v", a.channelID, err)
	}
}
