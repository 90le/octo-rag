package im

import (
	"strings"
	"unicode"

	"github.com/Tencent/WeKnora/internal/types"
)

const octoVoiceTranscribedKey = "octo_voice_transcribed"

func isVoiceTranscribed(msg *IncomingMessage) bool {
	return msg != nil && msg.Extra != nil && msg.Extra[octoVoiceTranscribedKey] == "true"
}

// Use only the authenticated adapter's leading mention span. A question
// rewrite, quoted text, transcribed voice audio, or a file caption cannot
// become a slash command.
func slashCommandText(channel *IMChannel, msg *IncomingMessage) string {
	if msg == nil || isVoiceTranscribed(msg) {
		return ""
	}
	if msg.MessageType != MessageTypeText && msg.MessageType != "" {
		return ""
	}
	if !channel.isOcto() {
		return msg.Content
	}
	if msg.Platform != platformOcto || msg.MessageType != MessageTypeText {
		return ""
	}
	if msg.Extra["octo_addressed"] == "true" {
		if body, ok := msg.Extra["octo_command_text"]; ok && (msg.Content == body || (strings.HasPrefix(msg.Content, "@") && strings.HasSuffix(strings.TrimSpace(msg.Content), body))) {
			return body
		}
	}
	if msg.ChatType == ChatTypeDirect {
		return msg.Content
	}
	return ""
}

// parseSlashToken extracts the leading slash command token and arguments.
// It rejects whitespace immediately after "/" and multi-segment POSIX paths or
// file-like tokens (e.g. "/usr/local/bin/foo", "/etc/hosts", "/README.md",
// "/.env") so ordinary paths pass through untouched to QA.
func parseSlashToken(content string) (string, []string, bool) {
	content = strings.TrimSpace(content)
	if len(content) < 2 || content[0] != '/' {
		return "", nil, false
	}
	if unicode.IsSpace(rune(content[1])) {
		return "", nil, false
	}
	parts := strings.Fields(content[1:])
	if len(parts) == 0 {
		return "", nil, false
	}
	token := parts[0]
	if !isValidSlashCommandToken(token) {
		return "", nil, false
	}
	return token, parts[1:], true
}

func isValidSlashCommandToken(token string) bool {
	if token == "" || strings.ContainsAny(token, "/\\") {
		return false
	}
	name, bot, hasBot := strings.Cut(token, "@")
	if !isValidCommandIdentifier(name, true) {
		return false
	}
	if hasBot && !isValidCommandIdentifier(bot, false) {
		return false
	}
	return true
}

func isValidCommandIdentifier(s string, requireLeadingLetter bool) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		isLetter := (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z')
		isDigit := c >= '0' && c <= '9'
		if i == 0 && requireLeadingLetter && !isLetter {
			return false
		}
		if !isLetter && !isDigit && c != '_' && c != '-' {
			return false
		}
	}
	return true
}

// CommandRegistry maps slash-command names to their handlers.
type CommandRegistry struct {
	commands map[string]Command
}

// NewCommandRegistry returns an empty registry.
func NewCommandRegistry() *CommandRegistry {
	return &CommandRegistry{commands: make(map[string]Command)}
}

// Register adds cmd to the registry under its Name(). Panics on duplicate names
// to surface misconfiguration at startup rather than silently ignoring it.
func (r *CommandRegistry) Register(cmd Command) {
	key := strings.ToLower(cmd.Name())
	if _, exists := r.commands[key]; exists {
		panic("im: duplicate command registration: " + key)
	}
	r.commands[key] = cmd
}

// Parse checks whether content is a slash-command and, if so, returns the
// matching Command and the remaining tokens as args.
//
// It returns (nil, nil, false) when:
//   - content does not start with "/"
//   - the leading token is a POSIX path or invalid command token
//   - the first token after "/" has no registered handler
//
// Note: unrecognised slash-words are deliberately NOT matched here so that
// the caller can decide whether to treat them as unknown commands (show help)
// or pass them through to the QA pipeline (e.g. "/usr/local/bin/foo" or "/etc/hosts").
// Use LooksLikeCommand to distinguish the two cases.
func (r *CommandRegistry) Parse(content string) (Command, []string, bool) {
	token, args, ok := parseSlashToken(content)
	if !ok {
		return nil, nil, false
	}
	name := strings.ToLower(token)
	cmd, ok := r.commands[name]
	if !ok {
		return nil, nil, false
	}
	return cmd, args, true
}

// IsRegistered returns true when content starts with a registered command name.
// It is cheaper than Parse because it does not allocate a result.
func (r *CommandRegistry) IsRegistered(content string) bool {
	token, _, ok := parseSlashToken(content)
	if !ok {
		return false
	}
	_, ok = r.commands[strings.ToLower(token)]
	return ok
}

// All returns every registered command.
func (r *CommandRegistry) All() []Command {
	cmds := make([]Command, 0, len(r.commands))
	for _, cmd := range r.commands {
		cmds = append(cmds, cmd)
	}
	return cmds
}

// LooksLikeCommand returns true when content appears to be a command attempt—
// it starts with "/" followed immediately by a valid command identifier (with
// optional "@bot" suffix) and no path separators or file-like punctuation.
//
// This distinguishes "/help" or "/unknown" (command attempt) from multi-segment
// POSIX paths like "/usr/local/bin/foo", "/etc/hosts", or "/api/v2/users" and
// file paths like "/README.md" or "/.env" that must fall through to QA.
func LooksLikeCommand(content string) bool {
	_, args, ok := parseSlashToken(content)
	if !ok {
		return false
	}
	if noInternal, noExternal := types.OctoTurnRestrictions(content); (noInternal || noExternal) && len(args) > 0 {
		return false
	}
	return true
}
