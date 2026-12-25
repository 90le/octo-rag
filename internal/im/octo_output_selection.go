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
	number        int
	all           bool
	firstDelivery bool
	failedOnly    bool
	unsentOnly    bool
	confirm       bool
	edit          *outputEdit
}

func hasUnsentOutputs(states []string) bool {
	return slices.Contains(states, "failed") || slices.Contains(states, "saved")
}

func parseOutputSelection(text string) (outputSelection, bool) {
	if isOutputEdit(text) {
		return parseOutputEdit(text), true
	}
	switch text {
	case "把文件全部发给我", "全部重发文件", "重发全部文件":
		return outputSelection{all: true}, true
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

// outputManifest pins the exact original and validates it again at each upload
// and send boundary, including receipt changes made by this request.
func (s *Service) outputManifest(
	ctx context.Context, req *qaRequest, item *outputPointer, selection outputSelection,
) (context.Context, types.MessageArtifacts, error) {
	n := selection.number
	if item.Version == "" || len(item.Hashes) == 0 || len(item.Hashes) > 50 || n < 0 || n > len(item.Hashes) {
		return ctx, nil, ErrScopeDenied
	}
	b := req.octoBinding
	// Re-read the current manifest at every disclosure boundary. A stop,
	// deletion or pointer change during storage reads must withhold the file.
	var files types.MessageArtifacts
	check := func(checkCtx context.Context) error {
		if err := s.verifyProjectOutputRevision(
			checkCtx, item.ProjectRevision, item.Message, item.ProjectBound, item.ProjectHeadOnly,
		); err != nil {
			return err
		}
		if _, err := b.recheck(checkCtx); err != nil {
			return err
		}
		live, err := b.findOutput(checkCtx, item.Input)
		if err != nil || live.Message != item.Message || live.Version != item.Version ||
			live.Expires != item.Expires || live.Uncertain != item.Uncertain || live.Staged != item.Staged ||
			!slices.Equal(live.Hashes, item.Hashes) || !slices.Equal(live.States, item.States) ||
			!slices.Equal(live.Resends, item.Resends) || !slices.Equal(live.Origins, item.Origins) {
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
				((selection.all || n == i+1) && file.Deleted()) {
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
	if err != nil || len(files) == 0 || callCtx.Err() != nil {
		return ctx, nil, ErrScopeDenied
	}
	return callCtx, files, nil
}

// The return value indicates channel acceptance of the entire selected subset.
func (s *Service) handleOutputSelection(
	ctx context.Context, req *qaRequest, sender generatedFileSender, item *outputPointer,
	selection outputSelection, reply func(string),
) bool {
	const unavailable = "原件当前不可用，未发送或重新生成。"
	n := selection.number
	callCtx, files, err := s.outputManifest(ctx, req, item, selection)
	if err != nil {
		reply(unavailable)
		return false
	}
	// An implicit first delivery must not guess between indistinguishable versions.
	if selection.firstDelivery && !distinctOriginalNames(files) {
		reply("文件名无法唯一识别，请引用原提问查看清单，再按序号选择。未发送。")
		return false
	}
	states := item.deliveryStates()
	if selection.all {
		if item.Staged || (len(item.States) > 0 && len(item.States) != len(files)) {
			reply("原件保存或发送结果待核实，未整批重发。请先查看文件清单。")
			return false
		}
		for _, status := range states {
			if !knownOutputState(status) {
				reply("部分投递结果待核实，未整批重发。请先查看文件清单。")
				return false
			}
		}
		// The original manifest is immutable. Stop at the first unresolved
		// outcome so the caller can recover by number without replaying a batch.
		partial := hasUnsentOutputs(states)
		accepted := 0
		if partial {
			for _, state := range states {
				if state == "sent" {
					accepted++
				}
			}
		}
		for i, file := range files {
			if (selection.failedOnly && states[i] != "failed") || ((partial || selection.unsentOnly) && states[i] == "sent") {
				continue
			}
			if octobusiness.ValidateFileDeliveryAuthority(callCtx) != nil {
				return false
			}
			result := s.resendOne(callCtx, req, sender, item, i, file)
			if result != originalSent {
				reply(fmt.Sprintf("渠道已接受 %d/%d。第 %d 件：%s 已停止本次补发，请按序号核对。", accepted, len(files), i+1, originalDeliveryText(result)))
				return false
			}
			accepted++
		}
		if selection.failedOnly && accepted < len(files) {
			reply(fmt.Sprintf("渠道已接受 %d/%d 份原件，其余 %d 份仍为暂存，未发送。", accepted, len(files), len(files)-accepted))
			return true
		}
		reply(fmt.Sprintf("渠道已接受 %d/%d 份原件，未重新生成。", accepted, len(files)))
		return true
	}
	if n == 0 {
		uncertain := item.Staged || slices.ContainsFunc(states, func(status string) bool { return !knownOutputState(status) })
		if len(item.States) == 0 && len(item.Resends) == 0 {
			states = nil
		}
		reply(originalArtifactList(files, item.Expires, uncertain, states...))
		return false
	}
	if selection.edit != nil {
		if item.Staged || item.Uncertain || !knownOutputState(states[n-1]) {
			reply("原任务保存或发送结果待核实，未修改、重发或重新生成。")
			return false
		}
		s.editSelectedOutput(callCtx, req, sender, *item, selection, files[n-1], reply)
		return false
	}
	uncertain := !knownOutputState(states[n-1])
	if (uncertain || item.Staged) && !selection.confirm {
		reply(fmt.Sprintf("发送结果待核实，重复发送可能产生多份附件。请先检查会话，仍需原件时引用原提问回复「确认重发文件 %d」。", n))
		return false
	}
	result := s.resendOne(callCtx, req, sender, item, n-1, files[n-1])
	reply(originalDeliveryText(result))
	return result == originalSent
}

func distinctOriginalNames(files types.MessageArtifacts) bool {
	seen := make(map[string]bool, len(files))
	for _, file := range files {
		name := strings.ToLower(strings.TrimSpace(safeIMOutputName(file.FileName)))
		if name == "" || name == "文件" || seen[name] {
			return false
		}
		seen[name] = true
	}
	return true
}

// The display name comes from untrusted sandbox output. Never expose paths,
// links or active mentions, and keep the stored name unchanged for downloads.
func safeIMOutputName(name string) string {
	if strings.TrimSpace(name) == "" || strings.ContainsAny(name, "/\\:\r\n@[]") || strings.Contains(strings.ToLower(name), "www.") {
		return "文件"
	}
	clean := strings.Map(func(r rune) rune {
		if unicode.IsLetter(r) || unicode.IsDigit(r) || strings.ContainsRune(" ._-（）()", r) {
			return r
		}
		return '_'
	}, name)
	return fmt.Sprintf("%.48s", clean)
}

// Keep original numbering across deletions.
func originalArtifactList(files types.MessageArtifacts, expires int64, uncertain bool, states ...string) string {
	var out strings.Builder
	fmt.Fprintf(&out, "原任务文件（有效期至 %s UTC）", time.Unix(expires, 0).UTC().Format("2006-01-02 15:04"))
	if remaining := time.Until(time.Unix(expires, 0)); remaining > 0 && remaining <= time.Duration(types.ArtifactExpiryNoticeDays())*24*time.Hour {
		out.WriteString("\n原件即将到期，请及时取回。")
	}
	for i, file := range files {
		if file.Deleted() {
			fmt.Fprintf(&out, "\n%d. 已删除", i+1)
			continue
		}
		fmt.Fprintf(&out, "\n%d. %s（%d 字节）", i+1, safeIMOutputName(file.FileName), file.FileSize)
		if len(states) == len(files) {
			out.WriteString(" · 当前状态：" + teamReceiptLabel(states[i]))
		}
	}
	if uncertain {
		out.WriteString("\n上次发送结果待核实，请先检查会话。")
	}
	out.WriteString("\n请引用原提问回复「重发文件 序号」，或「把文件全部发给我」取回本批原件。")
	out.WriteString("\n修改文本可回复「修改文件 1 追加 内容」，另存新版并发送。")
	return out.String()
}
