package im

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"mime"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	appservice "github.com/Tencent/WeKnora/internal/application/service"
	"github.com/Tencent/WeKnora/internal/logger"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/google/uuid"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

const outputPointersKey = "octo_output_pointers_v1"

var errAmbiguousOutput = errors.New("multiple matching output batches")

// The mapping stores only version references, never file contents or storage URLs.
type outputPointer struct {
	External []externalFileOrigin `json:",omitempty"`
	Owner    string
	Input    string
	Message  string
	// ProjectRevision binds this output batch to the committed controlled
	// project revision so old-version resend can recheck live sources.
	ProjectRevision string `json:",omitempty"`
	// Edits retain the first verified assistant turn across the entire chain.
	ProjectSourceMessage string `json:",omitempty"`
	// ProjectBound distinguishes outputs produced by a controlled project turn
	// even when that turn had no project revision yet. Legacy non-project
	// pointers omit it.
	ProjectBound       bool `json:",omitempty"`
	ProjectIndependent bool `json:",omitempty"`
	appservice.IMProjectOutputProof
	// ProjectHeadOnly marks derived outputs from a no-change turn verified
	// against the existing project head rather than a new member revision.
	ProjectHeadOnly bool `json:",omitempty"`
	Hashes          []string
	States          []string        `json:",omitempty"`
	Resends         []resendReceipt `json:",omitempty"`
	Origins         []string        `json:",omitempty"`
	Expires         int64
	Uncertain       bool
	GoalVersion     int64  `json:",omitempty"`
	GoalDelivery    bool   `json:",omitempty"`
	Staged          bool   `json:",omitempty"`
	Version         string `json:",omitempty"`
}

// Include the exact object and display name, not only the content. Never put
// object locations in channel metadata. Old pointers only carried hashes.
func outputVersion(files types.MessageArtifacts) string {
	h := sha256.New()
	enc := json.NewEncoder(h)
	for _, f := range files {
		_ = enc.Encode([]any{f.URL, f.FileName, f.FileSize, f.ContentHash})
	}
	return hex.EncodeToString(h.Sum(nil))
}

// Extend only the exact live prefix staged by this execution. A duplicate
// preflight has no prior prefix and cannot reuse another run's attachment.
func stageOutputRows(tx *gorm.DB, msg *types.Message, files types.MessageArtifacts, prior int) error {
	var parent types.Message
	if err := tx.Select("id").Clauses(clause.Locking{Strength: "UPDATE"}).
		Where("id = ? AND session_id = ? AND role = ? AND (is_fallback IS NULL OR is_fallback = ?)", msg.ID, msg.SessionID, "assistant", false).First(&parent).Error; err != nil {
		return err
	}
	var saved []types.MessageArtifactRecord
	if err := tx.Where("message_id = ?", msg.ID).Order("position").Limit(prior + 1).Find(&saved).Error; err != nil {
		return err
	}
	if len(saved) != prior {
		return ErrScopeDenied
	}
	for i, row := range saved {
		if row.Position != i || row.SessionID != msg.SessionID || row.DeletedAt != nil ||
			row.URL != files[i].URL || row.FileName != files[i].FileName ||
			row.FileSize != files[i].FileSize || row.ContentHash != files[i].ContentHash {
			return ErrScopeDenied
		}
	}
	rows := types.NewMessageArtifactRecords(msg.SessionID, msg.ID, files)[prior:]
	result := tx.Create(&rows)
	if result.Error != nil {
		return result.Error
	}
	if result.RowsAffected != int64(len(rows)) {
		return ErrScopeDenied
	}
	return nil
}

type originalArtifactReader interface {
	OriginalArtifactInput(context.Context, *IncomingMessage, string) (string, error)
}

func outputPointers(mapping ChannelSession, stableIdentity, executionScope string) (map[string]string, []outputPointer, error) {
	var metadata map[string]string
	if !validDigest(stableIdentity) || json.Unmarshal(mapping.Metadata, &metadata) != nil {
		return nil, nil, ErrScopeDenied
	}
	if recorded := metadata["stable_identity"]; recorded != "" {
		if recorded != stableIdentity {
			return nil, nil, ErrScopeDenied
		}
	} else if executionScope == "" || metadata["execution_scope"] != executionScope {
		// Pre-v2 mappings had only an authorization stamp. They remain usable
		// for this exact turn and are migrated by normal session resolution.
		return nil, nil, ErrScopeDenied
	}
	var list []outputPointer
	if raw := metadata[outputPointersKey]; raw != "" && json.Unmarshal([]byte(raw), &list) != nil {
		return nil, nil, ErrScopeDenied
	}
	return metadata, list, nil
}

func (b *octoExecutionBinding) outputMapping(db *gorm.DB) *gorm.DB {
	return db.Where("id = ? AND tenant_id = ? AND im_channel_id = ? AND session_id = ? AND status = ?", b.mappingID, b.tenantID, b.channelID, b.sessionID, "active")
}

func (b *octoExecutionBinding) rememberOutputs(ctx context.Context, msg *types.Message, files types.MessageArtifacts, uncertain bool) error {
	return b.commitOutputs(ctx, msg, files, uncertain, false)
}

func (b *octoExecutionBinding) commitOutputs(ctx context.Context, msg *types.Message, files types.MessageArtifacts, uncertain, stage bool) error {
	return b.commitOutputBatch(ctx, msg, files, uncertain, stage, 0)
}

func (b *octoExecutionBinding) commitOutputBatch(
	ctx context.Context, msg *types.Message, files types.MessageArtifacts, uncertain, stage bool, prior int,
) error {
	return b.commitOutputBatchWithRows(ctx, msg, files, uncertain, stage, prior, nil)
}

// afterRows runs within the transaction that publishes the staged pointer.
func (b *octoExecutionBinding) commitOutputBatchWithRows(
	ctx context.Context, msg *types.Message, files types.MessageArtifacts, uncertain, stage bool, prior int, afterRows func(*gorm.DB) error,
) error {
	if prior < 0 || prior >= len(files) || ((prior > 0 || afterRows != nil) && !stage) {
		return ErrScopeDenied
	}
	if b == nil || b.service == nil {
		return ErrScopeDenied
	}
	if b.octoLeaseToken > 0 {
		if err := b.service.octoTaskGate(ctx, b); err != nil {
			return err
		}
	}
	if !b.teamOrigin() || msg == nil || msg.SessionID != b.sessionID || msg.ID == "" || len(files) == 0 || len(files) > 50 {
		return ErrScopeDenied
	}
	if _, err := b.recheck(ctx); err != nil {
		return err
	}
	now := time.Now()
	st := imTurnStateFromContext(ctx)
	record := outputPointer{Owner: b.ownerDigest(), Input: b.msg.MessageID, Message: msg.ID, Expires: now.Add(time.Duration(types.ArtifactRetentionDays()) * 24 * time.Hour).Unix(), Uncertain: uncertain || stage, Staged: stage, Version: outputVersion(files)}
	if st != nil && st.projectOutputRevision != "" {
		record.ProjectRevision = st.projectOutputRevision
		record.ProjectBound = true
	}
	if st != nil {
		record.ProjectBound = record.ProjectBound || st.projectOutputPointer
		record.ProjectHeadOnly = st.projectOutputHeadOnly
		record.ProjectIndependent = st.projectOutputIndependent
		record.IMProjectOutputProof = st.projectOutputProof
		if origin := st.outputEditOrigin; origin != nil && origin.hasProject() {
			record.copyProject(*origin)
			record.ProjectSourceMessage = origin.projectProofMessage()
		}
	}
	if !record.validProjectProof() {
		return ErrScopeDenied
	}
	plan, e := currentTeamPlan(ctx)
	if e != nil {
		return e
	}
	if plan != nil && stage {
		if plan.message != msg.ID {
			return ErrScopeDenied
		}
		record.GoalDelivery = true
		record.GoalVersion = plan.revision
	}
	if st != nil && st.hasTeamOutputOrigins {
		origins := st.teamOutputOrigins
		if !stage || prior != 0 || len(origins) != len(files) {
			return ErrScopeDenied
		}
		record.Origins = slices.Clone(origins)
		for range origins {
			record.States = append(record.States, "unknown")
		}
	}
	saveOnly := st != nil && st.saveOnly
	if record.GoalDelivery && !saveOnly && len(record.Origins) == 0 {
		for range files {
			record.States = append(record.States, "unknown")
		}
	}
	if st != nil && st.hasExternalFileOrigins {
		origins := st.externalFileOrigins
		if !stage || len(origins) != len(files)-prior {
			return ErrScopeDenied
		}
		record.External = slices.Clone(origins)
		record.States = make([]string, len(files))
		for i := range files {
			record.States[i] = "unknown"
		}
	}
	if len(record.States) == 0 {
		if st != nil && (st.projectOutputReceipt == "saved" || st.projectOutputReceipt == "unknown") {
			record.States = make([]string, len(files))
			for i := range record.States {
				record.States[i] = st.projectOutputReceipt
			}
		}
	}
	for _, f := range files {
		if f.Deleted() || f.ContentHash == "" {
			return ErrScopeDenied
		}
		record.Hashes = append(record.Hashes, f.ContentHash)
	}
	return b.service.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var mapping ChannelSession
		if err := b.outputMapping(tx.Clauses(clause.Locking{Strength: "UPDATE"})).First(&mapping).Error; err != nil {
			return err
		}
		metadata, old, err := outputPointers(mapping, b.stableOwnerIdentity(), b.scopeDigest)
		if err != nil {
			return err
		}
		list := []outputPointer{record}
		var origin outputPointer
		var editing bool
		if st != nil && st.outputEditOrigin != nil {
			origin = *st.outputEditOrigin
			editing = true
		}
		matched := false
		for _, o := range old {
			if o.Input == record.Input {
				if o.ProjectRevision != "" && record.ProjectRevision != "" && o.ProjectRevision != record.ProjectRevision {
					return ErrScopeDenied
				}
				if matched || o.Message != record.Message || !b.ownerMatches(o.Owner) || o.Expires <= now.Unix() {
					return ErrScopeDenied
				}
				matched = true
				if (record.hasProject() && !sameProjectProof(record, o)) || !o.validProjectProof() {
					return ErrScopeDenied
				}
				list[0].copyProject(o)
				if stage {
					if prior == 0 || !o.Staged || !o.Uncertain || o.Version != outputVersion(files[:prior]) ||
						!slices.Equal(o.Hashes, record.Hashes[:prior]) {
						return ErrScopeDenied
					}
					if o.GoalDelivery != record.GoalDelivery {
						return ErrScopeDenied
					}
					if len(record.External) > 0 {
						if len(o.External) > 0 {
							return ErrScopeDenied
						}
						if len(o.Origins) > 0 {
							if len(o.Origins) != prior {
								return ErrScopeDenied
							}
							list[0].Origins = append(slices.Clone(o.Origins), make([]string, len(record.External))...)
						}
						if len(o.States) == prior {
							copy(list[0].States, o.States)
						}
					}
					if o.GoalDelivery && len(o.States) > 0 {
						if len(o.States) != prior || len(record.States) < prior {
							return ErrScopeDenied
						}
						copy(list[0].States, o.States)
					}
					list[0].Expires = o.Expires
					continue
				}
				if (o.Version != "" && o.Version != record.Version) || !slices.Equal(o.Hashes, record.Hashes) {
					return ErrScopeDenied
				}
				if !o.Staged {
					if o.Uncertain != record.Uncertain {
						return ErrScopeDenied
					}
					return nil
				}
				if !msg.IsCompleted || msg.IsFallback || msg.Role != "assistant" {
					return ErrScopeDenied
				}
				list[0].External = o.External
				list[0].States, list[0].Origins = o.States, o.Origins
				list[0].GoalDelivery = o.GoalDelivery
				list[0].GoalVersion = o.GoalVersion
				list[0].Resends = o.Resends
				if st != nil && st.saveOnly && !uncertain && len(o.States) == 0 && len(o.Origins) == 0 {
					for range files {
						list[0].States = append(list[0].States, "saved")
					}
				}
				if slices.Contains(o.States, "unknown") {
					list[0].Uncertain = true
				}
				list[0].Expires = o.Expires
				continue
			}
			if o.Expires > now.Unix() {
				if len(list) < 12 {
					list = append(list, o)
				} else if editing && o.Input == origin.Input {
					list[len(list)-1] = o
				}
			}
		}
		if editing {
			// Do not evict the source of this revision from a full pointer list.
			// An old version must remain accessible for its remaining lifetime.
			if !slices.ContainsFunc(list[1:], func(o outputPointer) bool {
				return o.Input == origin.Input && o.Owner == origin.Owner && o.Message == origin.Message &&
					o.Version == origin.Version && o.Expires == origin.Expires && !o.Staged && sameProjectProof(o, origin)
			}) {
				return ErrScopeDenied
			}
		}
		if !list[0].matchesProjectOrigin(list, now.Unix()) {
			return ErrScopeDenied
		}
		// A save-only completion must finalize the exact checkpoint. Never
		// recreate an evicted pointer from a stale in-memory snapshot.
		if st != nil && st.saveOnly && !stage && !matched {
			return ErrScopeDenied
		}
		if stage {
			if prior != 0 && !matched {
				return ErrScopeDenied
			}
			if err := stageOutputRows(tx, msg, files, prior); err != nil {
				return err
			}
			if afterRows != nil {
				if err := afterRows(tx); err != nil {
					return err
				}
			}
		}
		raw, err := json.Marshal(list)
		if err != nil {
			return err
		}
		metadata[outputPointersKey] = string(raw)
		encoded, err := json.Marshal(metadata)
		if err != nil {
			return err
		}
		if list[0].hasProject() && (len(encoded) > 1<<20 || !list[0].validProjectProof()) {
			return ErrScopeDenied
		}
		written := b.outputMapping(tx.Model(&mapping)).UpdateColumn("metadata", types.JSON(encoded))
		if written.Error != nil {
			return written.Error
		}
		if written.RowsAffected != 1 {
			return ErrScopeDenied
		}
		return nil
	})
}

func (b *octoExecutionBinding) findOutput(ctx context.Context, source string) (outputPointer, error) {
	return b.findRequestedOutput(ctx, source, outputSelection{})
}

func (b *octoExecutionBinding) findRequestedOutput(ctx context.Context, source string, pick outputSelection) (outputPointer, error) {
	if !b.identityBindingMatches() {
		return outputPointer{}, ErrScopeDenied
	}
	var mapping ChannelSession
	if err := b.outputMapping(b.service.db.WithContext(ctx)).First(&mapping).Error; err != nil {
		return outputPointer{}, err
	}
	_, list, err := outputPointers(mapping, b.stableOwnerIdentity(), b.scopeDigest)
	if err != nil {
		return outputPointer{}, err
	}
	now := time.Now().Unix()
	var match, saved outputPointer
	var matches, unsent int
	for _, item := range list {
		if source != "" && source != item.Input {
			continue
		}
		if item.Input == "" || !b.ownerMatches(item.Owner) || item.Expires <= now || item.Message == "" {
			if source != "" {
				return outputPointer{}, ErrScopeDenied
			}
			continue
		}
		if source == "" && ((pick.failedOnly && !slices.Contains(item.deliveryStates(), "failed")) ||
			(pick.unsentOnly && !hasUnsentOutputs(item.deliveryStates()))) {
			continue
		}
		matches++
		match = item
		if source == "" && !pick.unsentOnly && item.savedBatch() {
			unsent++
			saved = item
		}
	}
	switch {
	case unsent == 1:
		match = saved
	case source == "" && matches > 1:
		return outputPointer{}, errAmbiguousOutput
	case matches != 1:
		return outputPointer{}, ErrScopeDenied
	}
	if !match.matchesProjectOrigin(list, now) {
		return outputPointer{}, ErrScopeDenied
	}
	return match, b.checkExternalOriginals(ctx, match)
}

// Match the whole utterance. A creation or revision followed by a send
// instruction must never be interpreted as retrieval of an old original.
var batchRequest = regexp.MustCompile(`^把(?:刚才(?:暂存的|的)?|暂存的)(?:([0-9]+|[一二两三四五六七八九十]+|那|那?几)个(?:文件)?|文件)?(?:都)?(?:发来|发给我|发出来)$`)

func requestedBatchSize(text string) (int, bool) {
	m := batchRequest.FindStringSubmatch(text)
	if m == nil || m[1] == "" || strings.HasSuffix(m[1], "几") {
		return 0, false
	}
	if m[1] == "那" {
		return 1, true
	}
	return originalCount(m[1]), true
}

func originalCount(number string) int {
	if n, err := strconv.Atoi(number); err == nil {
		return n
	}
	digit := func(s string) int {
		for i, r := range []rune("一二三四五六七八九") {
			if string(r) == s {
				return i + 1
			}
		}
		return 0
	}
	left, right, tens := strings.Cut(strings.ReplaceAll(number, "两", "二"), "十")
	if !tens {
		return digit(left)
	}
	if left == "" {
		left = "一"
	}
	tensDigit, units := digit(left), digit(right)
	if tensDigit == 0 || (right != "" && units == 0) {
		return 0 // malformed counts fail the count check, never send all
	}
	return 10*tensDigit + units
}

func (p outputPointer) hasProject() bool {
	return p.ProjectIndependent || p.ProjectBound || p.ProjectRevision != ""
}

func (p outputPointer) projectProofMessage() string {
	if p.ProjectSourceMessage != "" {
		return p.ProjectSourceMessage
	}
	return p.Message
}

func (p *outputPointer) copyProject(source outputPointer) {
	p.ProjectSourceMessage = source.ProjectSourceMessage
	p.ProjectBound, p.ProjectHeadOnly = source.ProjectBound, source.ProjectHeadOnly
	p.ProjectIndependent, p.ProjectRevision = source.ProjectIndependent, source.ProjectRevision
	p.IMProjectOutputProof = source.IMProjectOutputProof
}

// Resolve the chain to exactly one retained, verified root pointer. Neither
// a client-supplied message ID nor a different source proof can stand in.
func (p outputPointer) matchesProjectOrigin(list []outputPointer, now int64) bool {
	if p.ProjectSourceMessage == "" {
		return true
	}
	if !p.validProjectProof() {
		return false
	}
	expected := p
	expected.ProjectSourceMessage = ""
	found := false
	for _, root := range list {
		if root.Message != p.ProjectSourceMessage {
			continue
		}
		if found || root.Staged || root.Owner != p.Owner || root.Expires <= now || !sameProjectProof(root, expected) {
			return false
		}
		found = true
	}
	return found
}

func (p outputPointer) validProjectProof() bool {
	if id := p.ProjectSourceMessage; id != "" && (!p.hasProject() || id == p.Message || len(id) > 128 || strings.TrimSpace(id) != id || !validOutputText(id) || strings.ContainsAny(id, "\r\n\t")) {
		return false
	}
	if p.ProjectIndependent {
		return !p.ProjectBound && !p.ProjectHeadOnly && p.ProjectRevision == "" && p.Valid()
	}
	if p.ProjectHeadOnly {
		return p.ProjectBound && p.ProjectRevision != "" && p.Valid()
	}
	return p.ProjectSourceDigest == "" && len(p.ProjectSources) == 0 && len(p.ProjectSourceRefs) == 0
}

func sameProjectProof(a, b outputPointer) bool {
	return a.ProjectSourceMessage == b.ProjectSourceMessage && a.ProjectIndependent == b.ProjectIndependent && a.ProjectBound == b.ProjectBound &&
		a.ProjectHeadOnly == b.ProjectHeadOnly && a.ProjectRevision == b.ProjectRevision &&
		a.ProjectSourceDigest == b.ProjectSourceDigest && slices.Equal(a.ProjectSources, b.ProjectSources) &&
		slices.Equal(a.ProjectSourceRefs, b.ProjectSourceRefs)
}

func (p outputPointer) savedBatch() bool {
	if p.Staged || p.Uncertain || len(p.Resends) != 0 || len(p.States) != len(p.Hashes) || len(p.Hashes) == 0 {
		return false
	}
	if !p.validProjectProof() {
		return false
	}
	if p.ProjectBound && p.ProjectRevision == "" {
		return false
	}
	return !slices.ContainsFunc(p.States, func(state string) bool { return state != "saved" })
}

func resendCommand(msg *IncomingMessage) string {
	if msg == nil || msg.Platform != platformOcto || msg.FileKey != "" || msg.MessageType != MessageTypeText {
		return ""
	}
	if msg.octoOutputCommand != "" {
		return msg.octoOutputCommand
	}
	text := strings.TrimSpace(imQuestionText(msg))
	if isOutputEdit(text) {
		return text // punctuation can be part of the requested text
	}
	text = strings.TrimRight(text, "。！!?？.，,、… \t\r\n")
	if selection, selected := parseOutputSelection(text); selected &&
		(selection.number >= 0 || msg.Quote != nil || strings.ContainsAny(text, "0123456789+- \t")) {
		return text
	}
	if batchRequest.MatchString(text) {
		return text
	}
	switch text {
	case "文件发我", "文件发给我", "把文件发我", "把文件发给我", "请把文件发给我", "请把刚才的文件发给我", "现在发我吧", "现在发给我吧":
		return "重发文件"
	case "重发文件", "再发一次文件", "重新发送文件", "文件没收到", "刚才的报告没收到", "确认重发文件":
		return text
	case "再发一下", "再发一次", "重发一下", "重发", "再发":
		if msg.Quote != nil {
			return text
		}
	}
	return ""
}

func hasOutputBinding(req *qaRequest) bool {
	if req == nil || req.msg == nil || req.octoBinding == nil {
		return false
	}
	b := req.octoBinding
	if (b.msg.Quote == nil) != (req.msg.Quote == nil) || (b.msg.Quote != nil &&
		(b.msg.Quote.MessageID != req.msg.Quote.MessageID || b.msg.Quote.SenderID != req.msg.Quote.SenderID)) {
		return false
	}
	return b.teamOrigin() && req.session != nil && req.session.ID == b.sessionID && req.channelID == b.channelID &&
		b.msg.MessageID == req.msg.MessageID && b.msg.UserID == req.msg.UserID && b.msg.ChatType == req.msg.ChatType &&
		b.msg.ChatID == req.msg.ChatID && sameOctoSubarea(&b.msg, req.msg) &&
		req.scope != nil && scopeFingerprint(req.scope) == b.scopeDigest
}

// A supplied quote must resolve through the native transport. Never fall
// back to the sole visible batch on a stale, foreign or invalid quote.
func outputSource(ctx context.Context, req *qaRequest) (string, error) {
	if req.msg.Quote == nil {
		return "", nil
	}
	reader, ok := req.adapter.(originalArtifactReader)
	if !ok || req.msg.Quote.MessageID == "" {
		return "", ErrScopeDenied
	}
	id, err := reader.OriginalArtifactInput(ctx, req.msg, req.msg.Quote.MessageID)
	if err != nil || id == "" {
		return "", ErrScopeDenied
	}
	return id, nil
}

func (s *Service) handleOctoResend(ctx context.Context, req *qaRequest) bool {
	text := resendCommand(req.msg)
	if req.teamFollowup != nil || (text == "" && !spokenOriginal(req.msg).requested) {
		return false
	}
	confirm := text == "确认重发文件"
	b := req.octoBinding
	if !hasOutputBinding(req) {
		return true
	}
	if _, err := b.recheck(ctx); err != nil {
		return true
	}
	persistHistory := !isOutputEdit(text)
	persisted := false
	reply := func(content string) {
		if _, err := b.recheck(ctx); err == nil {
			if sendErr := sendIMFinalReply(ctx, req.adapter, req.msg, &ReplyMessage{Content: content, IsFinal: true}); sendErr == nil && persistHistory && !persisted {
				persisted = true
				s.persistOctoResendTurn(ctx, req, text, content)
			}
		}
	}
	unavailable := "未找到可安全重发的原件，请引用原提问重试。没有重新生成文件。"
	sender, ok := req.adapter.(generatedFileSender)
	if !ok || !req.scope.AllowFileDelivery || s.messageService == nil {
		reply(unavailable)
		return true
	}
	if text == "" {
		handleSpokenOriginal(ctx, reply)
		return true
	}
	selection, selected := parseOutputSelection(text)
	// Keep numbered selections, edits and /send bound to the original quote.
	unquotedDrafts := req.msg.Quote == nil && req.msg.octoOutputCommand == "" &&
		(text == "把文件全部发给我" || text == "查看文件")
	unquotedList := req.msg.Quote == nil && req.msg.octoOutputCommand == "查看文件"
	if selected && !unquotedDrafts && !unquotedList &&
		(req.msg.Quote == nil || req.msg.Quote.SenderID != req.msg.UserID || selection.number < 0) {
		if isOutputEdit(text) {
			reply(outputEditHelp)
			return true
		}
		reply("请引用自己的原提问，回复「查看文件」或「重发文件 2」。整批取回请引用原提问回复「把文件全部发给我」。")
		return true
	}
	source, err := outputSource(ctx, req)
	if err != nil {
		reply(unavailable)
		return true
	}
	item, err := b.findOutput(ctx, source)
	if errors.Is(err, errAmbiguousOutput) {
		reply("有多批文件可选，请引用原提问并回复「查看文件」确认清单。未发送附件。")
		return true
	}
	if err != nil {
		reply(unavailable)
		return true
	}
	ctx = withOutputVerification(ctx, b, item)
	if selected {
		if unquotedDrafts {
			if !hasUnsentOutputs(item.deliveryStates()) {
				reply("请引用原提问回复「查看文件」确认清单。未发送附件。")
				return true
			}
			selection.firstDelivery = selection.all && item.savedBatch()
		}
		s.handleOutputSelection(ctx, req, sender, &item, selection, reply)
		return true
	}
	count, counted := requestedBatchSize(text)
	if counted && (count == 0 || len(item.Hashes) != count) {
		reply("原任务的文件数量不符，请引用原提问查看文件清单。未发送。")
		return true
	}
	if (text == "重发文件" || batchRequest.MatchString(text)) && item.savedBatch() {
		s.handleOutputSelection(ctx, req, sender, &item, outputSelection{all: true, firstDelivery: true}, reply)
		return true
	}
	if len(item.Hashes) != 1 {
		reply("原任务包含多个文件，请引用原提问回复「查看文件」，再按序号选择。未发送或重新生成。")
		return true
	}
	if strings.Contains(text, "没收到") || ((item.Staged || !knownOutputState(item.deliveryStates()[0])) && !confirm) || (confirm && source == "") {
		reply("请先检查会话，重复发送可能产生多份附件。如需原件，请引用原提问并回复「确认重发文件」。")
		return true
	}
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
		if err != nil || live.Version != item.Version || live.Message != item.Message || !slices.Equal(item.Resends, live.Resends) || !slices.Equal(item.Hashes, live.Hashes) {
			return ErrScopeDenied
		}
		return nil
	}
	port := s.businessPort()
	callCtx, err := port.WithCurrentFileDeliveryAuthority(port.WithFileDeliveryExtraCheck(ctx, check), true)
	if err != nil {
		reply(unavailable)
		return true
	}
	confirmedCheckpoint := item.Staged && item.Uncertain && confirm && source != "" && item.Version != ""
	msg, err := s.messageService.GetMessage(callCtx, b.sessionID, item.Message)
	if err != nil || msg == nil || msg.ID != item.Message || msg.SessionID != b.sessionID || msg.Role != "assistant" ||
		msg.DeletedAt.Valid || (!msg.IsCompleted && !confirmedCheckpoint) || msg.IsFallback || len(msg.Artifacts) != 1 ||
		(item.Version != "" && item.Version != outputVersion(msg.Artifacts)) ||
		msg.Artifacts[0].Deleted() || msg.Artifacts[0].ContentHash != item.Hashes[0] {
		reply(unavailable)
		return true
	}
	reply(originalDeliveryText(s.resendOne(callCtx, req, sender, &item, 0, msg.Artifacts[0])))
	return true
}

func octoResendRequestID(sessionID, incomingMessageID string) string {
	incomingMessageID = strings.TrimSpace(incomingMessageID)
	if incomingMessageID == "" {
		return uuid.NewString()
	}
	return uuid.NewSHA1(uuid.NameSpaceOID, []byte("octo-resend:"+sessionID+":"+incomingMessageID)).String()
}

// persistOctoResendTurn records a synchronous file-resend/list turn into
// messages so Web UI and subsequent multi-turn LLM history stay continuous.
// Persistence errors only warn and never break file delivery.
func (s *Service) persistOctoResendTurn(ctx context.Context, req *qaRequest, fallbackUserText, assistantContent string) {
	if s == nil || s.messageService == nil || req == nil || req.session == nil || req.msg == nil {
		return
	}
	assistantContent = strings.TrimSpace(assistantContent)
	if assistantContent == "" {
		return
	}
	userContent := strings.TrimSpace(imQuestionText(req.msg))
	if userContent == "" {
		userContent = strings.TrimSpace(fallbackUserText)
	}
	if userContent == "" {
		return
	}
	persistCtx, cancel := context.WithTimeout(imOutboundContext(ctx), 5*time.Second)
	defer cancel()

	requestID := octoResendRequestID(req.session.ID, req.msg.MessageID)
	var existingUser, existingAssistant int64
	if s.db != nil && strings.TrimSpace(req.msg.MessageID) != "" &&
		s.db.WithContext(persistCtx).Migrator().HasTable(&types.Message{}) &&
		s.db.WithContext(persistCtx).Migrator().HasColumn(&types.Message{}, "request_id") {
		_ = s.db.WithContext(persistCtx).Model(&types.Message{}).
			Where("session_id = ? AND request_id = ? AND role = ?", req.session.ID, requestID, "user").
			Count(&existingUser).Error
		_ = s.db.WithContext(persistCtx).Model(&types.Message{}).
			Where("session_id = ? AND request_id = ? AND role = ?", req.session.ID, requestID, "assistant").
			Count(&existingAssistant).Error
		if existingUser > 0 && existingAssistant > 0 {
			return
		}
	}

	now := time.Now()
	if existingUser == 0 {
		userMsg := createIMUserMessagePayload(req.session.ID, userContent, requestID)
		userMsg.CreatedAt = now
		if _, err := s.messageService.CreateMessage(persistCtx, userMsg); err != nil {
			logger.Warnf(ctx, "[IM] Failed to persist resend user message reason_code=%s", imLogReason(err))
			return
		}
	}
	if existingAssistant == 0 {
		assistantMsg := createIMCompletedAssistantMessagePayload(req.session.ID, assistantContent, requestID)
		assistantMsg.CreatedAt = now.Add(time.Millisecond)
		if _, err := s.messageService.CreateMessage(persistCtx, assistantMsg); err != nil {
			logger.Warnf(ctx, "[IM] Failed to persist resend assistant message reason_code=%s", imLogReason(err))
		}
	}
}

type originalDelivery int

const (
	originalUnavailable originalDelivery = iota
	originalSent
	originalFailed
	originalUnknown
)

func originalDeliveryText(result originalDelivery) string {
	switch result {
	case originalSent:
		return "已重新发送原件，未重新生成。"
	case originalFailed:
		return "原件重发失败，未重新生成。"
	case originalUnknown:
		return "原件发送结果待核实，请先检查会话，未自动重试。"
	default:
		return "原件当前不可用，未发送或重新生成。"
	}
}

func (s *Service) deliverOriginal(callCtx context.Context, incoming *IncomingMessage, sender generatedFileSender, file types.MessageArtifact) originalDelivery {
	data, err := s.readIMArtifact(callCtx, file)
	if err != nil || s.businessPort().ValidateFileDeliveryAuthority(callCtx) != nil {
		return originalUnavailable
	}
	contentType := mime.TypeByExtension(strings.ToLower(path.Ext(file.FileName)))
	if contentType == "" {
		contentType = "application/octet-stream"
	}
	if err = sender.SendGeneratedFile(callCtx, incoming, file.FileName, data, contentType); err != nil {
		var outcome interface{ DeliveryOutcome() string }
		if errors.As(err, &outcome) && outcome.DeliveryOutcome() == "failed" {
			return originalFailed
		}
		return originalUnknown
	}
	return originalSent
}

func currentOctoOutputs(ctx context.Context) (types.MessageArtifacts, bool) {
	st := imTurnStateFromContext(ctx)
	outputs, uncertain := textOutputSnapshot(ctx)
	if st != nil && st.artifactTurn != nil {
		outputs = append(outputs, st.artifactTurn.outputs...)
		uncertain = uncertain || st.artifactTurn.uncertain
	}
	if st != nil && st.projectOutputUncertain {
		uncertain = true
	}
	if st != nil && st.externalSources != nil {
		src := st.externalSources
		src.mu.Lock()
		outputs = append(outputs, src.files.outputs...)
		src.mu.Unlock()
	}
	return outputs, uncertain
}

// Index only outputs actually collected by this turn, after the assistant
// message was saved. A previous session artifact in model text is never a grant.
func recordOctoOutputs(ctx context.Context, msg *types.Message, textFiles []types.MessageArtifact) {
	if msg == nil || msg.IsFallback || !msg.IsCompleted {
		return
	}
	st := imTurnStateFromContext(ctx)
	if st == nil || st.outputBinding == nil {
		return
	}
	binding := st.outputBinding
	outputs, uncertain := currentOctoOutputs(ctx)
	outputs = append(outputs, textFiles...)
	if len(outputs) == 0 {
		return
	}
	if err := binding.rememberOutputs(ctx, msg, outputs, uncertain); err != nil {
		logger.Warnf(ctx, "[IM] Output pointer was not saved")
	}
}
