package im

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"mime"
	"path"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/Tencent/WeKnora/internal/agent/collaboration"
	appservice "github.com/Tencent/WeKnora/internal/application/service"
	"github.com/Tencent/WeKnora/internal/event"
	"github.com/Tencent/WeKnora/internal/types"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

func teamReceiptLabel(state string) string {
	switch state {
	case "saved":
		return "已保存未发送"
	case "sent":
		return "已确认"
	case "failed":
		return "失败"
	default:
		return "待核实"
	}
}

// hasChannelOutputFiles reports whether any verified child run actually
// persisted deliverable file artifacts. Delivery is driven strictly by real
// persisted child artifacts rather than guessing user intent from prompt keywords.
func hasChannelOutputFiles(outputs []appservice.ChannelTaskOutput) bool {
	for _, output := range outputs {
		if len(output.Files) > 0 {
			return true
		}
	}
	return false
}

func (t *octoTeamTurn) mayExport(ctx context.Context) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	return ctx.Err() == nil && !t.stopping && !t.sending && !t.failed
}

func teamFileNameAllowed(name string) bool {
	if path.Base(name) != name || name != strings.TrimSpace(name) || len(name) > 255 || imTemporaryArtifact(name) {
		return false
	}
	for _, r := range name {
		if !unicode.IsLetter(r) && !unicode.IsDigit(r) && !strings.ContainsRune(" ._-（）()", r) {
			return false
		}
	}
	switch strings.ToLower(path.Ext(name)) {
	case ".md", ".txt", ".csv", ".xlsx", ".docx", ".pptx", ".pdf", ".png", ".jpg", ".jpeg", ".webp":
		return true
	}
	return false
}

func (s *Service) deliverTeamOutputs(ctx context.Context, msg *types.Message) (string, bool) {
	st := imTurnStateFromContext(ctx)
	var team *octoTeamTurn
	var b *octoExecutionBinding
	var stage *textOutputStage
	if st != nil {
		team = st.octoTeamTurn
		b = st.outputBinding
		stage = st.textOutput
	}
	if team == nil || b == nil || stage == nil || msg == nil || msg.IsFallback || msg.Role != "assistant" || msg.SessionID != b.sessionID || msg.ID == "" || len(msg.Artifacts) != 0 || !team.mayExport(ctx) {
		return "", false
	}
	if st != nil && (st.prohibitFileDelivery || st.privateOriginalTurn) {
		return "", false
	}
	stage.mu.Lock()
	occupied := len(stage.files) > 0 || len(stage.attempted) > 0 || stage.message.ID != msg.ID || stage.message.SessionID != msg.SessionID
	stage.mu.Unlock()
	if occupied {
		return "", false
	}
	outputs, err := appservice.ReadChannelTaskOutputs(ctx, s.db, msg.SessionID, msg.ID)
	if err != nil || !hasChannelOutputFiles(outputs) {
		return "", false
	}
	plan, planErr := currentTeamPlan(ctx)
	// The final summary must account for incomplete staging and every stored
	// receipt, even when an intermediate persistence call fails.
	gap := "协作文件未确认交付"
	defer func() { team.mu.Lock(); team.deliveryGap = gap; team.mu.Unlock() }()
	unavailable := func() (string, bool) {
		plan.markPartial()
		reportOutput(ctx, OutputProgress{SaveFailed: true})
		return "未找到可核验的协作成果，未发送子任务文件。", true
	}
	if planErr != nil {
		return unavailable()
	}
	if plan != nil {
		g, err := plan.read(ctx)
		if err != nil || !g.FilesAllowed() || plan.message != msg.ID {
			return unavailable()
		}
	}
	collector, ok := s.artifactCollector.(*appservice.ArtifactCollector)
	sender, canSend := b.adapter.(generatedFileSender)
	if !ok || !canSend || team.authorize == nil {
		return unavailable()
	}
	check := func(c context.Context) error {
		if event.CheckCompletionEvidence(c) != nil || !team.mayExport(c) {
			return ErrScopeDenied
		}
		// The bound team capability rechecks the channel and the current
		// principal before reading its exact completed group.
		current, err := appservice.ReadChannelTaskOutputs(c, s.db, msg.SessionID, msg.ID)
		if err != nil || len(current) != len(outputs) {
			return ErrScopeDenied
		}
		for i, output := range current {
			if output.RunID != outputs[i].RunID || output.Answer != outputs[i].Answer || outputVersion(output.Files) != outputVersion(outputs[i].Files) {
				return ErrScopeDenied
			}
		}
		return nil
	}
	port := s.businessPort()
	call, err := port.WithCurrentFileDeliveryAuthority(port.WithFileDeliveryExtraCheck(ctx, check), true)
	if err != nil {
		return unavailable()
	}
	var files types.MessageArtifacts
	var origins []string
	var receipts []collaboration.GoalReceipt
	var missing bool
	var total int64
	validate := port.ValidateFileDeliveryAuthority
	maxAttachBytes := effectiveIMAttachmentBytes(call)
	for _, output := range outputs {
		for j, source := range output.Files {
			if len(files) >= maxDirectIMArtifactFiles || validate(call) != nil {
				missing = true
				break
			}
			if !teamFileNameAllowed(source.FileName) || source.FileSize > maxAttachBytes-total {
				missing = true
				continue
			}
			data, err := s.readIMArtifact(call, source)
			var file types.MessageArtifact
			if err == nil {
				file, err = collector.CopyChannelArtifact(call, msg.SessionID, msg.ID, b.tenantID, source, data, validate)
			}
			if err != nil {
				missing = true
				continue
			}
			verified, readErr := s.readIMArtifact(call, file)
			if readErr != nil || !bytes.Equal(data, verified) || validate(call) != nil {
				_ = collector.DiscardDeliveredText(call, msg.ID, file)
				missing = true
				continue
			}
			total += file.FileSize
			origin := sha256.Sum256([]byte(fmt.Sprintf("%s/%s/%d/%s", msg.ID, output.RunID, j, file.ContentHash)))
			origins = append(origins, hex.EncodeToString(origin[:]))
			receipts = append(receipts, collaboration.GoalReceipt{RunID: output.RunID, Ordinal: j, Digest: file.ContentHash})
			files = append(files, file)
		}
	}
	if len(files) == 0 {
		return unavailable()
	}
	commitCtx := withIMTurnState(call, func(s *imTurnState) {
		s.teamOutputOrigins = slices.Clone(origins)
		s.hasTeamOutputOrigins = true
	})
	if validate(call) != nil || b.commitOutputBatch(commitCtx, msg, files, true, true, 0) != nil {
		reportOutput(ctx, OutputProgress{SaveFailed: true})
		return "协作成果登记未确认，未发送附件。", true
	}
	stage.mu.Lock()
	stage.files = slices.Clone(files)
	stage.mu.Unlock()
	reportOutput(ctx, OutputProgress{Saved: len(files), SaveFailed: missing})
	receipt := outputReceipts(ctx, len(files))
	notes := []string{"协作成果已保存。"}
	accepted := 0
	for i, file := range files {
		state := "failed"
		data, readErr := s.readIMArtifact(call, file)
		if readErr == nil && validate(call) == nil {
			kind := mime.TypeByExtension(strings.ToLower(path.Ext(file.FileName)))
			sendErr := plan.sendFiles(call, receipts[i:i+1], func() error {
				if validate(call) != nil {
					return ErrScopeDenied
				}
				return sender.SendGeneratedFile(call, &b.msg, file.FileName, data, kind)
			})
			state = outputDeliveryState(sendErr)
			if state == "sent" {
				recordTeamFile(ctx)
			}
		}
		receipt(i, state)
		if state != "sent" {
			plan.markPartial()
		}
		if b.noteTeamReceipt(ctx, msg.ID, files, i, state) != nil {
			for j := i + 1; j < len(files); j++ {
				receipt(j, "failed")
			}
			plan.markPartial()
			notes = append(notes, "回执保存未确认，已停止后续发送。")
			break
		}
		if state == "sent" {
			accepted++
		}
		notes = append(notes, fmt.Sprintf("%d. %s（%s）", i+1, safeIMOutputName(file.FileName), teamReceiptLabel(state)))
	}
	gap = ""
	if accepted < len(files) {
		gap = fmt.Sprintf("已保存 %d 份文件，渠道确认接受 %d 份，其余请按清单核对", len(files), accepted)
	}
	if missing {
		plan.markPartial()
		if gap != "" {
			gap += "，"
		}
		gap += "部分原件未确认保存"
		notes = append(notes, "部分成果不可用或超出交付范围，未发送。")
	}
	notes = append(notes, "如需补发，请引用原提问回复「重发文件 序号」。")
	return strings.Join(notes, "\n"), true
}

// Persist each acknowledgement before the next send. A crash leaves every
// unacknowledged position uncertain and the original files recoverable.
func (b *octoExecutionBinding) noteTeamReceipt(ctx context.Context, message string, files types.MessageArtifacts, index int, state string) error {
	keep, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	return b.service.db.WithContext(keep).Transaction(func(tx *gorm.DB) error {
		var mapping ChannelSession
		if err := b.outputMapping(tx.Clauses(clause.Locking{Strength: "UPDATE"})).First(&mapping).Error; err != nil {
			return err
		}
		meta, list, err := outputPointers(mapping, b.stableOwnerIdentity(), b.scopeDigest)
		if err != nil {
			return err
		}
		for i, p := range list {
			if p.Input != b.msg.MessageID {
				continue
			}
			if !p.Staged || !b.ownerMatches(p.Owner) || p.Message != message || p.Version != outputVersion(files) || len(p.States) != len(files) || index < 0 || index >= len(files) || p.States[index] != "unknown" {
				return ErrScopeDenied
			}
			list[i].States[index] = state
			raw, err := json.Marshal(list)
			if err != nil {
				return err
			}
			meta[outputPointersKey] = string(raw)
			encoded, err := json.Marshal(meta)
			if err != nil {
				return err
			}
			res := b.outputMapping(tx.Model(&mapping)).UpdateColumn("metadata", types.JSON(encoded))
			if res.Error != nil {
				return res.Error
			}
			if res.RowsAffected != 1 {
				return ErrScopeDenied
			}
			return nil
		}
		return ErrScopeDenied
	})
}
