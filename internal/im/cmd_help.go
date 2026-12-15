package im

import (
	"context"
	"fmt"
	"sort"
	"strings"
)

// HelpCommand implements /help [command].
type HelpCommand struct {
	registry *CommandRegistry
}

func newHelpCommand(registry *CommandRegistry) *HelpCommand {
	return &HelpCommand{registry: registry}
}

func (c *HelpCommand) Name() string { return "help" }
func (c *HelpCommand) Description() string {
	return "显示可用指令列表，或查看某个指令的详细用法"
}

// Execute lists the commands available through the current transport.
func (c *HelpCommand) Execute(_ context.Context, command *CommandContext, args []string) (*CommandResult, error) {
	const controls = "用 /tasks 列出本机排队和已登记的在途问答、协作。用 /status 任务号 查看分工，复制详情中可用的 /pause、/resume、/retry 指令。用 /stop 任务号 停止。"
	const files = "用 /files 查看原件。引用本人原提问，发 /send 2 取第二件，或 /send all 取回整批。"
	octo := command != nil && command.Incoming != nil && command.Incoming.Platform == platformOcto
	if octo && len(args) == 1 {
		switch strings.ToLower(strings.TrimPrefix(args[0], "/")) {
		case "tasks", "pause", "resume", "retry":
			return &CommandResult{Content: controls}, nil
		case "files", "send":
			return &CommandResult{Content: files}, nil
		}
	}
	// /help <command> — show detailed usage for a specific command
	if len(args) > 0 {
		name := strings.ToLower(args[0])
		cmd, _, ok := c.registry.Parse("/" + name)
		if !ok {
			return &CommandResult{
				Content: fmt.Sprintf("未知指令 `%s`，发送 `/help` 查看所有可用指令。", args[0]),
			}, nil
		}
		return &CommandResult{
			Content: fmt.Sprintf("**/%s** — %s", cmd.Name(), cmd.Description()),
		}, nil
	}

	// /help — list all commands sorted by name
	cmds := c.registry.All()
	sort.Slice(cmds, func(i, j int) bool { return cmds[i].Name() < cmds[j].Name() })

	var sb strings.Builder
	sb.WriteString("**可用指令**\n\n")
	for _, cmd := range cmds {
		sb.WriteString(fmt.Sprintf("· `/%s` — %s\n", cmd.Name(), cmd.Description()))
	}
	if octo {
		sb.WriteString("\n" + controls + "\n" + files + "\n")
	}
	sb.WriteString("\n私聊直接发送 /help，群聊请先原生 @机器人 再输入指令。\n发送 `/help <指令名>` 查看详细用法")
	return &CommandResult{Content: sb.String()}, nil
}
