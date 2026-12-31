package octo

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/Tencent/WeKnora/internal/event"
	"github.com/Tencent/WeKnora/internal/im"
	"github.com/Tencent/WeKnora/internal/im/octo/wire"
	"github.com/Tencent/WeKnora/internal/octobusiness"
	"github.com/Tencent/WeKnora/internal/types"
)

const (
	replyCutKey   = "octo_reply_part_boundary"
	replyFirstKey = "octo_reply_part_ack"
	replyPlanKey  = "octo_reply_plan_v1"

	replyPlanStateChunks    = "chunks"
	replyPlanStateFile      = "file"
	replyPlanStateParts     = "parts"
	replyPlanStateUncertain = "uncertain"
)

func replyPlanStateFor(p persistedReplyPlan) string {
	if !p.valid() {
		return ""
	}
	if p.UnknownAt >= 0 {
		return replyPlanStateUncertain
	}
	switch p.Mode {
	case replyPlanStateChunks, replyPlanStateFile, replyPlanStateParts:
		return p.Mode
	default:
		return replyPlanStateChunks
	}
}

func replyPlanStateFromJSON(raw string) string {
	if raw == "" {
		return ""
	}
	var p persistedReplyPlan
	if json.Unmarshal([]byte(raw), &p) != nil {
		return ""
	}
	return replyPlanStateFor(p)
}

var errReplyDeliveryUncertain = errors.New("octo multi-segment reply delivery outcome uncertain")

type replyParts struct {
	source       im.IncomingMessage
	attempt, cut int
	firstDone    bool
	authority    string
}

type persistedReplyPlan struct {
	Mode      string   `json:"mode,omitempty"` // "chunks", "file", or "parts"
	Segments  []string `json:"segments"`
	Ack       int      `json:"ack"`
	UnknownAt int      `json:"unknown_at"` // -1 when none; >= 0 when segment outcome is uncertain
	FileSent  string   `json:"file_sent,omitempty"`
	Suffixes  []string `json:"suffixes,omitempty"`
	Mentions  []bool   `json:"mentions,omitempty"`
}

func (p persistedReplyPlan) valid() bool {
	if len(p.Segments) == 0 || p.Ack < 0 || p.Ack > len(p.Segments) {
		return false
	}
	if p.UnknownAt < -1 || p.UnknownAt >= len(p.Segments) {
		return false
	}
	if len(p.Suffixes) > 0 && len(p.Suffixes) != len(p.Segments) {
		return false
	}
	if len(p.Mentions) > 0 && len(p.Mentions) != len(p.Segments) {
		return false
	}
	return true
}

func (p persistedReplyPlan) suffixFor(index int) string {
	if index < len(p.Suffixes) && p.Suffixes[index] != "" {
		return p.Suffixes[index]
	}
	if p.FileSent != "" {
		return ":reply:lead"
	}
	return fmt.Sprintf(":reply:p%d", index+1)
}

func (p persistedReplyPlan) mentionFor(index int) bool {
	if index < len(p.Mentions) {
		return p.Mentions[index]
	}
	return index == 0
}

type segmentPlan struct {
	source               im.IncomingMessage
	attempt              int
	authority            string
	persisted            persistedReplyPlan
	planJSON             string
	tryOverflow          bool
	opts                 octoSplitOptions
	contacts             bool
	contactsRows         []octobusiness.Contact
	contactKBIDs         []string
	hasPreloadedContacts bool
}

// SendReplyParts is only for a trusted caller that has verified an opt-in,
// native quoting support and two independently useful, reviewed results.
// Never split model text, consume streaming fragments or read ReplyMessage.Extra.
// Both results must exist before the first send so recovery never reruns QA.
func (a *Adapter) SendReplyParts(ctx context.Context, in *im.IncomingMessage, first, second string) error {
	if in == nil || a.db == nil {
		return im.ErrScopeDenied
	}
	for _, part := range []string{first, second} {
		if !utf8.ValidString(part) || strings.TrimSpace(part) == "" || strings.TrimSpace(part) == "NO_REPLY" {
			return errors.New("invalid Octo result part")
		}
	}
	return a.sendReply(ctx, in, &im.ReplyMessage{Content: first + "\n\n" + second, IsFinal: true}, len(first))
}

// The split boundary is persisted with the answer. A retry must never replace
// that boundary or silently send the whole answer after acknowledging part 1.
func (a *Adapter) replyPlan(in *im.IncomingMessage, row Inbox, answer string, cut int) (replyParts, error) {
	var none replyParts
	if row.State == "delivered" || (cut == 0 && !strings.Contains(row.Input, replyCutKey)) {
		return none, nil
	}
	var src im.IncomingMessage
	if json.Unmarshal([]byte(row.Input), &src) != nil {
		return none, im.ErrScopeDenied
	}
	raw := src.Extra[replyCutKey]
	if raw == "" && cut == 0 {
		return none, nil
	}
	if src.MessageID != in.MessageID || !a.sameTeamConversation(&src, in) || src.Extra["octo_message_id"] != in.Extra["octo_message_id"] {
		return none, im.ErrScopeDenied
	}
	if raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || row.State != "reply_pending" || row.Reply != answer || (cut != 0 && cut != n) {
			return none, im.ErrScopeDenied
		}
		cut = n
	} else {
		if row.State != "processing" || src.Extra[replyFirstKey] != "" {
			return none, im.ErrScopeDenied
		}
		// A card action has no authored message to quote. Preserve the existing
		// single-reply path with its sender mention, authorization and receipt.
		if src.Extra["octo_card_event_key"] != "" {
			return none, nil
		}
	}
	if cut <= 0 || cut >= len(answer)-2 || answer[cut:cut+2] != "\n\n" || !utf8.ValidString(answer[:cut]) || src.Extra["octo_card_event_key"] != "" || !wire.DecimalID(src.Extra["octo_message_id"]) {
		return none, im.ErrScopeDenied
	}
	ack := src.Extra[replyFirstKey]
	if ack != "" && ack != "1" {
		return none, im.ErrScopeDenied
	}
	return replyParts{source: src, attempt: row.Attempts + 1, cut: cut, firstDone: ack == "1", authority: row.Authority}, nil
}

func (a *Adapter) deliverParts(ctx context.Context, p replyParts, answer string) (sendErr error) {
	in := &p.source
	// A cancelled delivery must not queue a new follow-up from recovery.
	defer func() {
		if sendErr != nil && ctx.Err() != nil {
			stop, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
			defer cancel()
			_ = a.inboxQuery(stop, in.MessageID).Where("state = ? AND attempts = ?", "reply_pending", p.attempt).Updates(map[string]any{"state": "failed", "error_code": "reply_parts_cancelled"}).Error
		}
	}()
	startIdx := 0
	if p.firstDone {
		startIdx = 1
	}
	var currentScope *im.ExecutionScope
	_, sendErr = a.deliverSegmentedText(ctx, segmentedDeliverySpec{
		PrecomputedSegments:   []string{answer[:p.cut], answer[p.cut+2:]},
		StartIndex:            startIdx,
		SkipInterSegmentDelay: true,
		WriteBoundary:         boundaryAfterFirst,
		BeforeSegment: func(segCtx context.Context, segIdx, _ int, _ string, _, _ bool) error {
			scope, err := a.AuthorizeExecution(segCtx, nil, in)
			if err != nil || !permitsReply(p.authority, scope) {
				withholdErr := a.failRevokedInbox(segCtx, in.MessageID)
				return errors.Join(im.ErrScopeDenied, withholdErr)
			}
			var row Inbox
			if err = a.inboxQuery(segCtx, in.MessageID).Where("state = ? AND attempts = ?", "reply_pending", p.attempt).First(&row).Error; err != nil {
				return err
			}
			var current im.IncomingMessage
			if row.Authority != p.authority || row.Reply != answer || json.Unmarshal([]byte(row.Input), &current) != nil ||
				current.Extra[replyCutKey] != strconv.Itoa(p.cut) || (current.Extra[replyFirstKey] == "1") != (segIdx == 1) {
				return im.ErrScopeDenied
			}
			currentScope = scope
			return nil
		},
		SendSegment: func(segCtx context.Context, segIdx, _ int, part string, _ bool) (string, error) {
			n := strconv.Itoa(segIdx + 1)
			return a.sendTextReceiptFull(segCtx, in, "["+n+"/2] "+part, ":reply:"+n, true, true, true, currentScope, nil, false)
		},
		AfterSegment: func(segCtx context.Context, segIdx int, _ string) error {
			if segIdx == 0 {
				return a.ackFirstPart(segCtx, p)
			}
			return nil
		},
	})
	return sendErr
}

func (a *Adapter) ackFirstPart(ctx context.Context, p replyParts) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	for range 4 {
		var row Inbox
		if err := a.inboxQuery(ctx, p.source.MessageID).Where("state = ? AND attempts = ?", "reply_pending", p.attempt).First(&row).Error; err != nil {
			return err
		}
		var source im.IncomingMessage
		if json.Unmarshal([]byte(row.Input), &source) != nil || source.Extra[replyCutKey] != strconv.Itoa(p.cut) {
			return im.ErrScopeDenied
		}
		source.Extra[replyFirstKey] = "1"
		raw, err := json.Marshal(source)
		if err != nil {
			return err
		}
		ok, err := a.updateInboxSnapshot(ctx, p.source.MessageID, row, map[string]any{"input": string(raw), "updated_at": time.Now()})
		if ok || err != nil {
			return err
		}
	}
	return errors.New("octo reply part metadata changed repeatedly")
}

func protectedContactTokensFromRows(contacts []octobusiness.Contact) []string {
	if len(contacts) == 0 {
		return nil
	}
	tokens := make([]string, 0, len(contacts))
	for _, c := range contacts {
		if c.Name != "" && len(c.Name) <= 128 && !strings.ContainsAny(c.Name, "\r\n\t") {
			tokens = append(tokens, "@"+c.Name)
		}
	}
	return tokens
}

func (a *Adapter) replySplitOptions(in *im.IncomingMessage, kind int, protected []string) octoSplitOptions {
	maxBytes := octoHardMaxPayloadBytes
	if len(protected) > 0 {
		// Reserve headroom for optional contact mention entities appended after
		// splitting; contactEntities() also enforces the hard byte cap directly.
		maxBytes -= 512
	}
	return octoSplitOptions{
		TargetRunes:     octoSegmentTargetRunes,
		MaxRunes:        octoHardMaxContentRunes,
		MaxPayloadBytes: maxBytes,
		ProtectedTokens: protected,
		BuildPayload:    precomputedReplyBuilder(in, kind, true),
	}
}

func (a *Adapter) canOverflowToMarkdownFile(in *im.IncomingMessage, scope *im.ExecutionScope, private bool) bool {
	if private || in == nil || in.PrivateOriginalReply() || scope == nil || !scope.AllowFileDelivery {
		return false
	}
	if a.fileDeliveryStore() == nil {
		return false
	}
	if types.ExplicitlyProhibitsFileDelivery(in.Content) ||
		types.ExplicitlyProhibitsFileDelivery(in.Extra[im.OctoQuestionTextKey]) ||
		types.WantsFileSaveOnly(in.Content) ||
		types.WantsFileSaveOnly(in.Extra[im.OctoQuestionTextKey]) {
		return false
	}
	return true
}

func (a *Adapter) channelAllowsFileDelivery(ctx context.Context) bool {
	if a == nil || a.db == nil || a.channelID == "" || a.tenantID == 0 {
		return false
	}
	var ch im.IMChannel
	if err := a.db.WithContext(ctx).
		Select("credentials").
		Where("id = ? AND tenant_id = ? AND enabled = ?", a.channelID, a.tenantID, true).
		First(&ch).Error; err != nil {
		return false
	}
	cfg, err := im.ParseCredentials(ch.Credentials)
	if err != nil {
		return false
	}
	return im.GetExplicitBool(cfg, "allow_file_delivery")
}

func (a *Adapter) channelMaxAttachmentBytes(ctx context.Context) int64 {
	if limit := types.IMAttachmentLimitFromContext(ctx); limit > 0 {
		return limit
	}
	if a == nil || a.db == nil || a.channelID == "" || a.tenantID == 0 {
		return maxGeneratedFileBytes
	}
	var ch im.IMChannel
	if err := a.db.WithContext(ctx).
		Select("credentials").
		Where("id = ? AND tenant_id = ? AND enabled = ?", a.channelID, a.tenantID, true).
		First(&ch).Error; err != nil {
		return maxGeneratedFileBytes
	}
	cfg, err := im.ParseCredentials(ch.Credentials)
	if err != nil {
		return maxGeneratedFileBytes
	}
	mb, err := im.ReadOctoMaxAttachmentMB(cfg)
	if err != nil {
		return maxGeneratedFileBytes
	}
	return int64(mb) << 20
}

// deliverOverflowMarkdownFile uploads and sends fullContent as a deterministic
// .md attachment (auto-zipping if Octo rejects .md). It checks the durable
// file journal first so a crash after the file reached "sent" recovers cleanly
// without re-uploading. Return outcomes:
//   - "sent": confirmed delivered (or already confirmed in journal)
//   - "failed": definite pre-send failure; safe to fall back to text segments
//   - "denied": authorization revoked; caller must fail closed
//   - "unknown": transport/journal uncertain; caller must NOT duplicate as text
func (a *Adapter) confirmedOverflowMarkdownFile(
	ctx context.Context,
	in *im.IncomingMessage,
	fullContent, prefix string,
) (string, bool, error) {
	journal := a.fileDeliveryStore()
	if journal == nil || in == nil {
		return "", false, nil
	}
	name := overflowMarkdownFilename(prefix, fullContent)
	data := []byte(fullContent)
	sum := sha256.Sum256(data)
	contentHash := hex.EncodeToString(sum[:])
	zipHash := ""
	if _, zipBytes, zErr := zipGeneratedFile(name, data); zErr == nil {
		zSum := sha256.Sum256(zipBytes)
		zipHash = hex.EncodeToString(zSum[:])
	}
	turn := fileTurn{tenant: a.tenantID, channel: a.channelID, source: in.MessageID}
	foundName, _, ok, err := journal.confirmedFile(ctx, turn, name, contentHash, zipHash)
	return foundName, ok, err
}

func (a *Adapter) deliverOverflowMarkdownFile(
	ctx context.Context,
	in *im.IncomingMessage,
	fullContent, prefix string,
	authorize func(context.Context) error,
) (deliveredName, outcome string, err error) {
	if foundName, ok, cErr := a.confirmedOverflowMarkdownFile(ctx, in, fullContent, prefix); cErr != nil {
		return "", "unknown", cErr
	} else if ok {
		return foundName, "sent", nil
	}

	name := overflowMarkdownFilename(prefix, fullContent)
	data := []byte(fullContent)

	fileCtx := ctx
	if st := octoTurnStateFromContext(fileCtx); st == nil || st.fileDeliveryOwner == "" {
		fileCtx, err = a.startFileDeliveryTurn(fileCtx, in.MessageID)
		if err != nil {
			return "", "failed", err
		}
	}
	err = a.sendGeneratedFileCtx(fileCtx, in, name, data, "text/markdown; charset=utf-8", authorize)
	if err == nil {
		return name, "sent", nil
	}
	if errors.Is(err, errUnsupportedFileType) && canZipFallback(name) {
		zipName, zipData, zipErr := zipGeneratedFile(name, data)
		if zipErr != nil {
			return "", "failed", zipErr
		}
		err = a.sendGeneratedFileCtx(fileCtx, in, zipName, zipData, "application/zip", authorize)
		if err == nil {
			return zipName, "sent", nil
		}
	}
	if errors.Is(err, im.ErrScopeDenied) {
		return "", "denied", err
	}
	var ff *fileFailure
	if errors.As(err, &ff) {
		switch ff.code {
		case "scope_denied", "file_authority_changed", "report_authority_changed":
			return "", "denied", err
		}
		if ff.DeliveryOutcome() == "unknown" {
			return "", "unknown", err
		}
		return "", "failed", err
	}
	if ctx.Err() != nil {
		return "", "unknown", ctx.Err()
	}
	return "", "failed", err
}

func (a *Adapter) buildSegmentPlan(
	ctx context.Context,
	in *im.IncomingMessage,
	row Inbox,
	scope *im.ExecutionScope,
	answer string,
	cut int,
	contacts, private bool,
	preloadedContacts []octobusiness.Contact,
	hasPreloadedContacts bool,
) (segmentPlan, bool, error) {
	var none segmentPlan
	if row.State == "delivered" {
		return none, false, nil
	}
	var src im.IncomingMessage
	if json.Unmarshal([]byte(row.Input), &src) != nil {
		return none, false, im.ErrScopeDenied
	}
	// Enforce identical source-conversation and original-message binding before
	// selecting legacy or multi-segment delivery whenever SendReplyParts or a
	// persisted plan is involved (NEW-B03).
	if cut > 0 || src.Extra[replyPlanKey] != "" {
		if src.MessageID != in.MessageID || !a.sameTeamConversation(&src, in) ||
			src.Extra["octo_message_id"] != in.Extra["octo_message_id"] {
			return none, false, im.ErrScopeDenied
		}
	}
	// Never hijack a persisted legacy 2-part SendReplyParts retry into a new
	// multi-segment plan; let replyPlan/deliverParts resume part 2 cleanly.
	if src.Extra[replyCutKey] != "" {
		return none, false, nil
	}
	kind, err := strconv.Atoi(src.Extra["octo_channel_type"])
	if err != nil || (kind != 1 && kind != 2 && kind != 5) {
		return none, false, nil
	}
	var protected []string
	var contactRows []octobusiness.Contact
	var contactKBIDs []string
	if contacts {
		if hasPreloadedContacts {
			contactRows = preloadedContacts
		} else {
			contactRows = a.loadScopeContacts(ctx, scope)
			hasPreloadedContacts = true
		}
		if scope != nil {
			contactKBIDs = slices.Clone(scope.KnowledgeBaseIDs)
		}
		protected = protectedContactTokensFromRows(contactRows)
	}
	opts := a.replySplitOptions(&src, kind, protected)

	// Resume an already-persisted multi-segment plan on retry/recovery.
	if row.ReplyPlanState == replyPlanStateUncertain {
		return none, false, errReplyDeliveryUncertain
	}
	if rawPlan := src.Extra[replyPlanKey]; rawPlan != "" {
		if row.State != "reply_pending" || row.Reply != answer {
			return none, false, im.ErrScopeDenied
		}
		var persisted persistedReplyPlan
		if json.Unmarshal([]byte(rawPlan), &persisted) != nil || !persisted.valid() {
			return none, false, im.ErrScopeDenied
		}
		if persisted.UnknownAt >= 0 {
			return none, false, errReplyDeliveryUncertain
		}
		// Keep tryOverflow true whenever Mode=="file" & FileSent=="" so
		// deliverSegmentPlan checks confirmedOverflowMarkdownFile FIRST and
		// recovers an already-sent .md/.md.zip without re-uploading (B04).
		tryOverflow := persisted.Mode == "file" && persisted.FileSent == "" && persisted.Ack == 0 && !private
		return segmentPlan{
			source:               src,
			attempt:              row.Attempts + 1,
			authority:            row.Authority,
			persisted:            persisted,
			planJSON:             rawPlan,
			tryOverflow:          tryOverflow,
			opts:                 opts,
			contacts:             contacts,
			contactsRows:         contactRows,
			contactKBIDs:         contactKBIDs,
			hasPreloadedContacts: hasPreloadedContacts,
		}, true, nil
	}

	if row.State != "processing" && row.State != "reply_pending" {
		return none, false, nil
	}

	if cut > 0 && src.Extra["octo_card_event_key"] == "" {
		// Check whether both parts of SendReplyParts fit in single segments.
		if cut >= len(answer)-2 || answer[cut:cut+2] != "\n\n" {
			return none, false, nil
		}
		p1, p2 := "[1/2] "+answer[:cut], "[2/2] "+answer[cut+2:]
		if opts.Fits(0, p1) && opts.Fits(0, p2) {
			// Both parts fit cleanly in 1 message each: keep legacy 2-part path.
			return none, false, nil
		}
		segs1 := splitOctoSegments(p1, opts)
		optsPart2 := opts
		optsPart2.BuildPayload = func(_ int, text string) map[string]any {
			return opts.BuildPayload(1, text) // continuation mention=false, same cached quote
		}
		segs2 := splitOctoSegments(p2, optsPart2)
		all := make([]string, 0, len(segs1)+len(segs2))
		all = append(all, segs1...)
		all = append(all, segs2...)
		persisted := persistedReplyPlan{Mode: "parts", Segments: all, Ack: 0, UnknownAt: -1}
		raw, mErr := json.Marshal(persisted)
		if mErr != nil {
			return none, false, mErr
		}
		return segmentPlan{
			source:               src,
			attempt:              row.Attempts + 1,
			authority:            row.Authority,
			persisted:            persisted,
			planJSON:             string(raw),
			tryOverflow:          false,
			opts:                 opts,
			contacts:             contacts,
			contactsRows:         contactRows,
			contactKBIDs:         contactKBIDs,
			hasPreloadedContacts: hasPreloadedContacts,
		}, true, nil
	}

	segments := splitOctoSegments(answer, opts)
	// Return false ONLY when the raw answer itself already fits unchanged in 1
	// segment; if normalization shrunk an oversized whitespace-heavy input to 1
	// segment, deliver that normalized safe segment via the plan instead of the
	// raw oversized answer (B01).
	if len(segments) == 1 && segments[0] == answer {
		return none, false, nil
	}
	wantOverflow := cut == 0 && len(segments) > octoMaxInlineSegments && a.canOverflowToMarkdownFile(&src, scope, private)
	mode := "chunks"
	if wantOverflow {
		mode = "file"
	}
	persisted := persistedReplyPlan{Mode: mode, Segments: segments, Ack: 0, UnknownAt: -1}
	raw, mErr := json.Marshal(persisted)
	if mErr != nil {
		return none, false, mErr
	}
	return segmentPlan{
		source:               src,
		attempt:              row.Attempts + 1,
		authority:            row.Authority,
		persisted:            persisted,
		planJSON:             string(raw),
		tryOverflow:          wantOverflow,
		opts:                 opts,
		contacts:             contacts,
		contactsRows:         contactRows,
		contactKBIDs:         contactKBIDs,
		hasPreloadedContacts: hasPreloadedContacts,
	}, true, nil
}

func (a *Adapter) updatePersistedReplyPlan(ctx context.Context, p *segmentPlan, next persistedReplyPlan) error {
	writeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	encodedPlan, err := json.Marshal(next)
	if err != nil {
		return err
	}
	for range 4 {
		var row Inbox
		if err := a.inboxQuery(writeCtx, p.source.MessageID).Where("state = ? AND attempts = ?", "reply_pending", p.attempt).First(&row).Error; err != nil {
			return err
		}
		var source im.IncomingMessage
		if json.Unmarshal([]byte(row.Input), &source) != nil || source.Extra == nil {
			return im.ErrScopeDenied
		}
		source.Extra[replyPlanKey] = string(encodedPlan)
		raw, err := json.Marshal(source)
		if err != nil {
			return err
		}
		fields := map[string]any{
			"input":            string(raw),
			"reply_plan_state": replyPlanStateFor(next),
			"updated_at":       time.Now(),
		}
		ok, err := a.updateInboxSnapshot(writeCtx, p.source.MessageID, row, fields)
		if err != nil {
			return err
		}
		if ok {
			p.persisted = next
			p.planJSON = string(encodedPlan)
			return nil
		}
	}
	return errors.New("octo reply plan metadata changed repeatedly")
}

func (a *Adapter) markSegmentUnknown(ctx context.Context, p *segmentPlan, segIndex int) {
	writeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	next := p.persisted
	next.UnknownAt = segIndex
	_ = a.updatePersistedReplyPlan(writeCtx, p, next)
	_ = a.inboxQuery(writeCtx, p.source.MessageID).
		Where("state = ? AND attempts = ?", "reply_pending", p.attempt).
		Updates(map[string]any{
			"state":            "failed",
			"error_code":       "delivery_uncertain",
			"reply_plan_state": replyPlanStateUncertain,
			"updated_at":       time.Now(),
		}).Error
}

func (a *Adapter) deliverSegmentPlan(ctx context.Context, p *segmentPlan, answer string) (sendErr error) {
	in := &p.source
	defer func() {
		if sendErr != nil && ctx.Err() != nil {
			stop, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
			defer cancel()
			_ = a.inboxQuery(stop, in.MessageID).Where("state = ? AND attempts = ?", "reply_pending", p.attempt).Updates(map[string]any{
				"state": "failed", "error_code": "reply_parts_cancelled", "updated_at": time.Now(),
			}).Error
		}
	}()

	if p.persisted.UnknownAt >= 0 {
		return errReplyDeliveryUncertain
	}

	var currentScope *im.ExecutionScope
	_, sendErr = a.deliverSegmentedText(ctx, segmentedDeliverySpec{
		Text:                answer,
		SplitOptions:        p.opts,
		PrecomputedSegments: p.persisted.Segments,
		StartIndex:          p.persisted.Ack,
		WriteBoundary:       boundaryAfterFirstOrOverflow,
		AllowOverflow:       p.tryOverflow && p.persisted.FileSent == "" && p.persisted.Ack == 0,
		ForceOverflow:       true,
		TryOverflow: func(overflowCtx context.Context) (string, string, error) {
			deliveredName, alreadySent, cErr := a.confirmedOverflowMarkdownFile(overflowCtx, in, answer, "reply")
			if cErr != nil {
				return "", "unknown", cErr
			}
			if alreadySent {
				return deliveredName, "sent", nil
			}
			liveScope, aErr := a.AuthorizeExecution(overflowCtx, nil, in)
			if aErr != nil || !permitsReply(p.authority, liveScope) {
				return "", "denied", im.ErrScopeDenied
			}
			if !a.canOverflowToMarkdownFile(in, liveScope, false) {
				return "", "failed", nil
			}
			authorize := func(checkCtx context.Context) error {
				if event.CheckCompletionEvidence(checkCtx) != nil {
					return im.ErrScopeDenied
				}
				scope, err := a.AuthorizeExecution(checkCtx, nil, in)
				if err != nil || !permitsReply(p.authority, scope) || !a.canOverflowToMarkdownFile(in, scope, false) {
					return im.ErrScopeDenied
				}
				return nil
			}
			return a.deliverOverflowMarkdownFile(overflowCtx, in, answer, "reply", authorize)
		},
		OnOverflowSent: func(c context.Context, deliveredName, leadIn string) error {
			nextPlan := persistedReplyPlan{
				Mode:      "file",
				Segments:  []string{leadIn},
				Ack:       0,
				UnknownAt: -1,
				FileSent:  deliveredName,
				Suffixes:  []string{":reply:lead"},
				Mentions:  []bool{true},
			}
			return a.updatePersistedReplyPlan(c, p, nextPlan)
		},
		OnOverflowDenied: func(c context.Context, _ error) error {
			withholdErr := a.failRevokedInbox(c, in.MessageID)
			return errors.Join(im.ErrScopeDenied, withholdErr)
		},
		OnOverflowUnknown: func(c context.Context, err error) error {
			a.markSegmentUnknown(c, p, 0)
			return err
		},
		OnOverflowFallback: func(c context.Context) {
			nextPlan := p.persisted
			nextPlan.Mode = "chunks"
			_ = a.updatePersistedReplyPlan(c, p, nextPlan)
		},
		BeforeSegment: func(segCtx context.Context, segIdx, _ int, _ string, _, _ bool) error {
			if err := im.CheckPlatformWrite(segCtx); err != nil {
				return err
			}
			if event.CheckCompletionEvidence(segCtx) != nil {
				withholdErr := a.failRevokedInbox(segCtx, in.MessageID)
				return errors.Join(im.ErrScopeDenied, withholdErr)
			}
			scope, err := a.AuthorizeExecution(segCtx, nil, in)
			if err != nil || !permitsReply(p.authority, scope) {
				withholdErr := a.failRevokedInbox(segCtx, in.MessageID)
				return errors.Join(im.ErrScopeDenied, withholdErr)
			}
			var row Inbox
			if err = a.inboxQuery(segCtx, in.MessageID).Where("state = ? AND attempts = ?", "reply_pending", p.attempt).First(&row).Error; err != nil {
				return err
			}
			var current im.IncomingMessage
			var storedPlan persistedReplyPlan
			if row.Authority != p.authority || row.Reply != answer ||
				json.Unmarshal([]byte(row.Input), &current) != nil ||
				json.Unmarshal([]byte(current.Extra[replyPlanKey]), &storedPlan) != nil ||
				storedPlan.Ack != segIdx || storedPlan.UnknownAt >= 0 || len(storedPlan.Segments) != len(p.persisted.Segments) {
				return im.ErrScopeDenied
			}
			currentScope = scope
			return nil
		},
		SendSegment: func(segCtx context.Context, segIdx, _ int, seg string, _ bool) (string, error) {
			suffix := p.persisted.suffixFor(segIdx)
			includeMention := p.persisted.mentionFor(segIdx)
			contactsRows := p.contactsRows
			hasPreloaded := p.hasPreloadedContacts && currentScope != nil && slices.Equal(p.contactKBIDs, currentScope.KnowledgeBaseIDs)
			// Pass recordFailure=false so deliverSegmentPlan writes the authoritative
			// failure state ONCE (preventing recordReplyFailure from racing ahead of
			// markSegmentUnknown on attempt 3 — B03).
			return a.sendTextReceiptFull(segCtx, in, seg, suffix, p.contacts, includeMention, false, currentScope, contactsRows, hasPreloaded)
		},
		OnSegmentError: func(segCtx context.Context, segIdx int, err error) error {
			if errors.Is(err, im.ErrScopeDenied) || event.CheckCompletionEvidence(segCtx) != nil {
				withholdErr := a.failRevokedInbox(segCtx, in.MessageID)
				return errors.Join(err, withholdErr)
			}
			if ctx.Err() == nil {
				if replyFailureCode(err) == replySendRejected {
					a.recordReplyFailure(ctx, in.MessageID, replySendRejected)
				} else {
					a.markSegmentUnknown(ctx, p, segIdx)
				}
			}
			return err
		},
		AfterSegment: func(c context.Context, segIdx int, _ string) error {
			next := p.persisted
			next.Ack = segIdx + 1
			if err := a.updatePersistedReplyPlan(c, p, next); err != nil {
				// Platform confirmed segment segIdx, but checkpoint persistence failed:
				// stop fail-closed so recovery cannot resend the confirmed segment.
				a.markSegmentUnknown(c, p, segIdx)
				return err
			}
			return nil
		},
	})
	return sendErr
}
