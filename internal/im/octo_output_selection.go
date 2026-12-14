package im

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/Tencent/WeKnora/internal/octobusiness"
	"github.com/Tencent/WeKnora/internal/types"
)

// Zero lists the original batch. Invalid numbered commands stay on this path:
// they must not fall through to the model or accidentally send the first file.
type outputSelection struct {
	number  int
	confirm bool
	edit    *outputEdit
}

func parseOutputSelection(text string) (outputSelection, bool) {
	if isOutputEdit(text) {
		return parseOutputEdit(text), true
	}
	switch text {
	case "查看文件", "查看文件清单":
		return outputSelection{}, true
	}
	for _, prefix := range []string{"重发文件", "确认重发文件"} {
		tail, ok := strings.CutPrefix(text, prefix)
		if !ok || tail == "" {
			continue
		}
		raw := strings.TrimSpace(tail)
		n, err := strconv.Atoi(raw)
		if err != nil || n < 1 || n > 50 || strconv.Itoa(n) != raw {
			return outputSelection{number: -1}, true
		}
		return outputSelection{number: n, confirm: prefix == "确认重发文件"}, true
	}
	return outputSelection{}, false
}

func (s *Service) handleOutputSelection(
	ctx context.Context, req *qaRequest, sender generatedFileSender, item outputPointer,
	selection outputSelection, reply func(string),
) {
	const unavailable = "原件当前不可用，未发送或重新生成。"
	n := selection.number
	if item.Version == "" || len(item.Hashes) == 0 || len(item.Hashes) > 50 || n < 0 || n > len(item.Hashes) {
		reply(unavailable)
		return
	}
	b := req.octoBinding
	// Re-read the current manifest at every disclosure boundary. A stop,
	// deletion or pointer change during storage reads must withhold the file.
	var files types.MessageArtifacts
	check := func(checkCtx context.Context) error {
		if _, err := b.recheck(checkCtx); err != nil {
			return err
		}
		live, err := b.findOutput(checkCtx, item.Input)
		if err != nil || live.Message != item.Message || live.Version != item.Version ||
			live.Expires != item.Expires || live.Uncertain != item.Uncertain || live.Staged != item.Staged ||
			!slices.Equal(live.Hashes, item.Hashes) || !slices.Equal(live.States, item.States) ||
			!slices.Equal(live.Origins, item.Origins) {
			return ErrScopeDenied
		}
		msg, err := s.messageService.GetMessage(checkCtx, b.sessionID, item.Message)
		if err != nil || msg == nil || msg.ID != item.Message || msg.SessionID != b.sessionID || msg.Role != "assistant" ||
			msg.DeletedAt.Valid || msg.IsFallback || (!msg.IsCompleted && (!item.Staged || !item.Uncertain)) ||
			len(msg.Artifacts) != len(item.Hashes) || outputVersion(msg.Artifacts) != item.Version {
			return ErrScopeDenied
		}
		for i, file := range msg.Artifacts {
			if file.ContentHash == "" || file.ContentHash != item.Hashes[i] ||
				(n == i+1 && file.Deleted()) {
				return ErrScopeDenied
			}
		}
		// The initial synchronous check captures the selection. Subsequent
		// transport checks only verify it, never replace the outgoing data.
		if files == nil {
			files = slices.Clone(msg.Artifacts)
		}
		return nil
	}
	callCtx, err := octobusiness.WithCurrentFileDeliveryAuthority(octobusiness.WithFileDeliveryExtraCheck(ctx, check), true)
	if err != nil || len(files) == 0 {
		reply(unavailable)
		return
	}
	if n == 0 {
		reply(originalArtifactList(files, item.Expires, item.Uncertain || item.Staged, item.States...))
		return
	}
	if selection.edit != nil {
		if item.Staged || item.Uncertain {
			reply("原任务保存或发送结果待核实，未修改、重发或重新生成。")
			return
		}
		s.editSelectedOutput(callCtx, req, sender, item, selection, files[n-1], reply)
		return
	}
	uncertain := item.Uncertain
	if len(item.States) == len(files) {
		uncertain = item.States[n-1] != "sent" && item.States[n-1] != "failed"
	}
	if (uncertain || item.Staged) && !selection.confirm {
		reply(fmt.Sprintf("发送结果待核实，重复发送可能产生多份附件。请先检查会话，仍需原件时引用原提问回复「确认重发文件 %d」。", n))
		return
	}
	s.sendOriginalArtifact(callCtx, req.msg, sender, files[n-1], reply)
}

// Keep original numbering across deletions, never expose a storage path or
// turn untrusted generated names into links, mentions or extra entries.
func originalArtifactList(files types.MessageArtifacts, expires int64, uncertain bool, states ...string) string {
	var out strings.Builder
	fmt.Fprintf(&out, "原任务文件（有效期至 %s UTC）", time.Unix(expires, 0).UTC().Format("2006-01-02 15:04"))
	for i, file := range files {
		if file.Deleted() {
			fmt.Fprintf(&out, "\n%d. 已删除", i+1)
			continue
		}
		name := "文件"
		if file.FileName != "" && !strings.ContainsAny(file.FileName, "/\\:") {
			name = strings.Map(func(r rune) rune {
				if unicode.IsLetter(r) || unicode.IsDigit(r) || strings.ContainsRune(" ._-（）()", r) {
					return r
				}
				return '_'
			}, file.FileName)
		}
		fmt.Fprintf(&out, "\n%d. %.48s（%d 字节）", i+1, name, file.FileSize)
		if len(states) == len(files) {
			out.WriteString(" · 首次投递" + teamReceiptLabel(states[i]))
		}
	}
	if uncertain {
		out.WriteString("\n上次发送结果待核实，请先检查会话。")
	}
	out.WriteString("\n请引用原提问回复「重发文件 序号」，每次只发一份。")
	out.WriteString("\n修改文本可回复「修改文件 1 追加 内容」，另存新版并发送。")
	return out.String()
}
