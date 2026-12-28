package im

import (
	"context"
	"encoding/csv"
	"errors"
	"fmt"
	"io"
	"path"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/google/uuid"
)

const outputEditHelp = "请引用自己的原提问，回复「修改文件 2 追加 内容」或「修改文件 2 替换 原文 => 新文」。将另存并发送新版，原件保留。"

// Only literal operations on one numbered version. Do not hand a rejected
// command, quoted payload or original bytes to the model or a sandbox.
type outputEdit struct {
	before string
	after  string
}

func isOutputEdit(text string) bool {
	rest, ok := strings.CutPrefix(text, "修改文件")
	return ok && (rest == "" || rest[0] == ' ' || (rest[0] >= '0' && rest[0] <= '9'))
}

func parseOutputEdit(text string) outputSelection {
	invalid := outputSelection{number: -1}
	if utf8.RuneCountInString(text) >= maxContentLength || types.ExplicitlyProhibitsFileDelivery(text) {
		return invalid
	}
	raw, operation, ok := strings.Cut(strings.TrimSpace(strings.TrimPrefix(text, "修改文件")), " ")
	n, err := strconv.Atoi(raw)
	if !ok || err != nil || n < 1 || n > 50 || strconv.Itoa(n) != raw {
		return invalid
	}
	action, body, ok := strings.Cut(strings.TrimSpace(operation), " ")
	if !ok || strings.TrimSpace(body) == "" {
		return invalid
	}
	edit := &outputEdit{after: strings.TrimSpace(body)}
	switch action {
	case "追加":
	case "替换":
		if strings.Count(body, "=>") != 1 {
			return invalid
		}
		from, to, _ := strings.Cut(body, "=>")
		edit.before, edit.after = strings.TrimSpace(from), strings.TrimSpace(to)
		if edit.before == "" || edit.after == "" || edit.before == edit.after {
			return invalid
		}
	default:
		return invalid
	}
	return outputSelection{number: n, edit: edit}
}

func validOutputText(text string) bool {
	return len(text) <= 1<<20 && utf8.ValidString(text) && strings.IndexFunc(text, func(r rune) bool {
		return unicode.IsControl(r) && r != '\n' && r != '\r' && r != '\t'
	}) < 0
}

// Refuse malformed records, ambiguous separators and spreadsheet formulas.
// Validate both versions so an edit cannot make a previously unsafe file live.
func validOutputCSV(text string) bool {
	if strings.ContainsAny(text, ";\t") {
		return false
	}
	reader := csv.NewReader(strings.NewReader(strings.TrimPrefix(text, "\ufeff")))
	for {
		row, err := reader.Read()
		if errors.Is(err, io.EOF) {
			return reader.FieldsPerRecord > 0
		}
		if err != nil {
			return false
		}
		for _, cell := range row {
			cell = strings.TrimLeftFunc(cell, func(r rune) bool { return unicode.IsSpace(r) || r == '\ufeff' })
			if cell != "" && strings.ContainsAny(cell[:1], "=+-@") {
				return false
			}
		}
	}
}

func (edit *outputEdit) apply(original string, isCSV bool) (string, bool) {
	if !validOutputText(original) || (isCSV && !validOutputCSV(original)) {
		return "", false
	}
	var next string
	if edit.before != "" {
		if first := strings.Index(original, edit.before); first < 0 || first != strings.LastIndex(original, edit.before) {
			return "", false
		}
		next = strings.Replace(original, edit.before, edit.after, 1)
	} else {
		separator := "\n"
		if strings.HasSuffix(original, "\n") {
			separator = ""
		} else if strings.Contains(original, "\r\n") {
			separator = "\r\n"
		}
		next = original + separator + edit.after
	}
	if !validOutputText(next) || (isCSV && !validOutputCSV(next)) {
		return "", false
	}
	return next, true
}

func (s *Service) editSelectedOutput(ctx context.Context, req *qaRequest, sender generatedFileSender,
	item outputPointer, selection outputSelection, file types.MessageArtifact, reply func(string),
) {
	const unavailable = "未能安全读取或保存原件，未发送新版。原件保持不变。"
	ext := strings.ToLower(path.Ext(file.FileName))
	if (ext != ".txt" && ext != ".md" && ext != ".csv") || file.FileSize < 1 || file.FileSize > 1<<20 {
		reply("仅支持修改 1 MiB 以内的 UTF-8 TXT、Markdown 和 CSV 文件。未处理二进制文件或重新生成。")
		return
	}
	b := req.octoBinding
	if _, err := b.findOutput(ctx, req.msg.MessageID); err == nil {
		reply("本次修改已有保存记录，未重复修改或发送。请引用本次修改指令查看文件。")
		return
	}
	if s.verifyProjectOutputPointer(ctx, item) != nil {
		reply(unavailable)
		return
	}
	data, err := s.readIMArtifact(ctx, file)
	if err != nil || s.businessPort().ValidateFileDeliveryAuthority(ctx) != nil {
		reply(unavailable)
		return
	}
	next, ok := selection.edit.apply(string(data), ext == ".csv")
	if !ok {
		reply("修改未执行。请检查文本编码、唯一匹配的原文、文件大小或 CSV 列数与公式。原件保持不变。")
		return
	}
	// Create a fresh history pair. Never copy the original file, paths or
	// private replacement text into the conversation's retrieval history.
	requestID := uuid.NewString()
	title := fmt.Sprintf("修改原任务第 %d 份文件，另存新版", selection.number)
	if _, err := s.messageService.CreateMessage(ctx, createIMUserMessagePayload(b.sessionID, title, requestID)); err != nil {
		reply(unavailable)
		return
	}
	msg, err := s.messageService.CreateMessage(ctx, createIMAssistantMessagePayload(b.sessionID, requestID))
	if err != nil || msg == nil || msg.ID == "" || msg.ID == item.Message || msg.SessionID != b.sessionID || msg.Role != "assistant" {
		reply(unavailable)
		return
	}
	originCopy := item
	ctx = withIMTurnState(ctx, func(s *imTurnState) {
		s.outputBinding = b
		s.outputEditOrigin = &originCopy
		s.textOutput = &textOutputStage{}
	})
	bindTextOutput(ctx, msg)
	send := s.stageTextDelivery(func(sendCtx context.Context, revised *OctoReportArtifact) error {
		if s.verifyProjectOutputPointer(sendCtx, item) != nil {
			return ErrScopeDenied
		}
		return sender.SendGeneratedFile(sendCtx, req.msg, revised.Name, []byte(revised.Content), revised.ContentType)
	})
	err = send(ctx, &OctoReportArtifact{
		Name: "修订版-" + requestID[:8] + ext, Content: next,
		ContentType: map[string]string{".txt": "text/plain", ".md": "text/markdown", ".csv": "text/csv"}[ext] + "; charset=utf-8",
	})
	out, _ := textOutputSnapshot(ctx)
	// BeforeCreate initializes an empty attachment slice. Preserve the rows
	// already committed by the delivery checkpoint during the final update.
	s.persistIMDeliveredText(ctx, msg)
	msg.IsCompleted = true
	switch {
	case len(out) == 0:
		msg.Content = unavailable
		msg.IsFallback = true
	case err != nil:
		msg.Content = "新版已保存，发送结果待核实。请先检查会话，未自动重试。"
	default:
		msg.Content = "新版已保存并发送，原件保持不变。引用本次修改指令可查看新版。"
	}
	if updateErr := s.messageService.UpdateMessage(ctx, msg); updateErr == nil {
		recordOctoOutputs(ctx, msg, nil)
	} else if len(out) > 0 {
		msg.Content = "新版已保存，最终记录待核实。请先检查会话，未自动重试。"
	}
	reply(msg.Content)
}
