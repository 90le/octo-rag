package octo

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path"
	"strconv"
	"strings"
	"time"
	"unicode/utf16"

	"github.com/Tencent/WeKnora/internal/im"
	"github.com/Tencent/WeKnora/internal/im/octo/wire"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/google/uuid"
)

func parseBridgeQuoteInput(quoteInboxInput, mentionUID, mentionName string) (*im.IncomingMessage, string, string) {
	if strings.TrimSpace(quoteInboxInput) == "" {
		return nil, mentionUID, mentionName
	}
	var parsed im.IncomingMessage
	if json.Unmarshal([]byte(quoteInboxInput), &parsed) != nil || parsed.UserID == "" {
		return nil, mentionUID, mentionName
	}
	if mentionName != "" && (parsed.UserName == "" || parsed.UserName == parsed.UserID) {
		parsed.UserName = mentionName
	}
	if mentionUID == "" {
		mentionUID = parsed.UserID
	}
	if mentionName == "" {
		mentionName = parsed.UserName
	}
	return &parsed, mentionUID, mentionName
}

func bridgeStableTurnID(quoteIn *im.IncomingMessage) string {
	if quoteIn == nil {
		return ""
	}
	if id := strings.TrimSpace(quoteIn.MessageID); id != "" {
		return id
	}
	if id := strings.TrimSpace(quoteIn.Extra["octo_message_id"]); id != "" {
		return id
	}
	return ""
}

// bridgeReplyClientMsgNo returns a deterministic UUIDv5 client_msg_no when a
// stable turn identifier is present (preventing duplicate sends on retries
// while keeping distinct bridge messages collision-free), and falls back to a
// random per-batch key when unquoted.
func bridgeReplyClientMsgNo(
	tenant uint64,
	targetChannelID string,
	channelType int,
	turnID string,
	bodyHash string,
	fallbackBatchID string,
	segIdx int,
	totalSegments int,
) string {
	if turnID != "" {
		seed := fmt.Sprintf("web:%d:%s:%d:%s:%s", tenant, targetChannelID, channelType, turnID, bodyHash)
		return deterministicClientMsgNo(seed, segIdx)
	}
	if totalSegments > 1 {
		return "web:" + fallbackBatchID + ":p" + strconv.Itoa(segIdx+1)
	}
	return "web:" + fallbackBatchID
}

// bridgeFileClientMsgNo derives a deterministic UUIDv5 client_msg_no for a
// bridge file delivery when a stable turn identifier is present, or a random
// UUIDv4 when unquoted.
func bridgeFileClientMsgNo(
	tenant uint64,
	targetChannelID string,
	channelType int,
	turnID string,
	fileName string,
	data []byte,
) string {
	if turnID != "" {
		seed := fmt.Sprintf(
			"webfile:%d:%s:%d:%s:%s:%s",
			tenant, targetChannelID, channelType, turnID, fileName, sha256Hex(data),
		)
		return deterministicClientMsgNo(seed, 0)
	}
	return "webfile:" + uuid.NewString()
}

func buildBridgeOverflowMessage(
	tenant uint64,
	targetChannelID string,
	channelType int,
	quoteIn *im.IncomingMessage,
	mentionUID string,
	mentionName string,
	bodyHash string,
	fallbackBatchID string,
) *im.IncomingMessage {
	turnID := bridgeStableTurnID(quoteIn)
	sourceID := "bridge:" + fallbackBatchID
	if turnID != "" {
		turnSeed := fmt.Sprintf("%d:%s:%d:%s:%s", tenant, targetChannelID, channelType, turnID, bodyHash)
		sourceID = "bridge:" + sha256Hex([]byte(turnSeed))[:32]
	}
	extra := map[string]string{
		"octo_channel_id":   targetChannelID,
		"octo_channel_type": strconv.Itoa(channelType),
	}
	userID := mentionUID
	userName := mentionName
	if quoteIn != nil {
		if quoteIn.UserID != "" {
			userID = quoteIn.UserID
		}
		if quoteIn.UserName != "" {
			userName = quoteIn.UserName
		}
		if id := quoteIn.Extra["octo_message_id"]; id != "" {
			extra["octo_message_id"] = id
		}
		if orig := quoteIn.Extra["octo_original_payload"]; orig != "" {
			extra["octo_original_payload"] = orig
		}
		if key := quoteIn.Extra["octo_card_event_key"]; key != "" {
			extra["octo_card_event_key"] = key
		}
	}
	if channelType == 1 {
		userID = targetChannelID
	}
	return &im.IncomingMessage{
		UserID:    userID,
		UserName:  userName,
		MessageID: sourceID,
		Extra:     extra,
	}
}

// SendSessionBridgeReply sends a Bot text message back along the exact return
// path of an Octo session (DM / group / subarea). For group/subarea targets,
// segment 1 ALWAYS carries a native Octo @mention (UID + UTF-16 entity), and
// every segment quotes the latest user message when quoteInboxInput is present.
// Long content is cleanly split under Octo's rune and 10 KiB payload limits,
// and extreme overflows (> 5 segments) automatically convert to a .md file
// attachment when the channel enables allow_file_delivery (backed by the
// durable fileDeliveryJournal whenever a.db != nil).
func (a *Adapter) SendSessionBridgeReply(
	ctx context.Context,
	tenant uint64,
	targetChannelID string,
	channelType int,
	body string,
	quoteInboxInput string,
	mentionUID string,
	mentionName string,
) (string, error) {
	if a.db == nil || a.tenantID != tenant {
		return "", errors.New("octo channel mismatch")
	}
	body = strings.TrimSpace(body)
	if body == "" {
		return "", errors.New("empty reply body")
	}
	if targetChannelID == "" || (channelType != 1 && channelType != 2 && channelType != 5) {
		return "", errors.New("invalid octo return target")
	}

	quoteIn, mentionUID, mentionName := parseBridgeQuoteInput(quoteInboxInput, mentionUID, mentionName)

	// Preserve private-original protection before any splitting or .md upload (NEW-B01).
	if quoteIn != nil && quoteIn.PrivateOriginalReply() {
		body = im.PrivateOriginalNotice
	}

	var quotePayload map[string]json.RawMessage
	if quoteIn != nil && quoteIn.Extra["octo_card_event_key"] == "" {
		quotePayload = compactOriginalQuotePayload(quoteIn.Extra["octo_original_payload"])
	}
	buildPayload := func(segIdx int, seg string) map[string]any {
		if quoteIn != nil {
			p, _ := nativeReplyPayloadWithQuote(quoteIn, channelType, seg, segIdx == 0, quotePayload)
			return p
		}
		if segIdx == 0 {
			return buildBridgeTextPayload(channelType, seg, mentionUID, mentionName)
		}
		return map[string]any{"type": 1, "content": seg}
	}
	opts := octoSplitOptions{
		TargetRunes:     octoSegmentTargetRunes,
		MaxRunes:        octoHardMaxContentRunes,
		MaxPayloadBytes: octoHardMaxPayloadBytes,
		BuildPayload:    buildPayload,
	}
	segments := splitOctoSegments(body, opts)
	if len(segments) == 0 {
		return "", errors.New("empty reply body")
	}

	ctx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()

	allowBridgeOverflow := len(segments) > octoMaxInlineSegments && a.channelAllowsFileDelivery(ctx)
	if allowBridgeOverflow && quoteIn != nil {
		if quoteIn.PrivateOriginalReply() ||
			types.ExplicitlyProhibitsFileDelivery(quoteIn.Content) ||
			types.ExplicitlyProhibitsFileDelivery(quoteIn.Extra[im.OctoQuestionTextKey]) ||
			types.WantsFileSaveOnly(quoteIn.Content) ||
			types.WantsFileSaveOnly(quoteIn.Extra[im.OctoQuestionTextKey]) {
			allowBridgeOverflow = false
		}
	}

	turnID := bridgeStableTurnID(quoteIn)
	bodyHash := sha256Hex([]byte(body))
	fallbackBatchID := uuid.NewString()

	return a.deliverSegmentedText(ctx, segmentedDeliverySpec{
		Text:                body,
		SplitOptions:        opts,
		PrecomputedSegments: segments,
		WriteBoundary:       boundaryAfterFirstOrOverflow,
		AllowOverflow:       allowBridgeOverflow,
		TryOverflow: func(overflowCtx context.Context) (string, string, error) {
			return a.deliverBridgeOverflowMarkdown(
				overflowCtx, tenant, targetChannelID, channelType,
				body, bodyHash, fallbackBatchID, quoteInboxInput, quoteIn, mentionUID, mentionName,
			)
		},
		BeforeSegment: func(segCtx context.Context, _, _ int, _ string, _, _ bool) error {
			return im.CheckPlatformWrite(segCtx)
		},
		SendSegment: func(segCtx context.Context, segIdx, total int, seg string, isLeadIn bool) (string, error) {
			payload := buildPayload(segIdx, seg)
			idx := segIdx
			if isLeadIn {
				idx = 0
			}
			clientNo := bridgeReplyClientMsgNo(
				tenant, targetChannelID, channelType, turnID, bodyHash, fallbackBatchID, idx, total,
			)
			var response struct {
				ID json.RawMessage `json:"message_id"`
			}
			if err := a.api.post(segCtx, "/v1/bot/sendMessage", map[string]any{
				"channel_id":    targetChannelID,
				"channel_type":  channelType,
				"client_msg_no": clientNo,
				"payload":       payload,
			}, &response); err != nil {
				return "", err
			}
			rcpt := wire.ReadID(response.ID)
			if rcpt == "" {
				return "", errors.New("missing Octo delivery acknowledgement")
			}
			return rcpt, nil
		},
	})
}

// deliverBridgeOverflowMarkdown delivers a >5-segment bridge reply as a .md
// (or .md.zip) attachment, using the durable fileDeliveryJournal when
// available (a.db != nil) to prevent duplicate uploads on crash/retry and
// falling back to stateless bridge file upload otherwise.
func (a *Adapter) deliverBridgeOverflowMarkdown(
	ctx context.Context,
	tenant uint64,
	targetChannelID string,
	channelType int,
	body string,
	bodyHash string,
	fallbackBatchID string,
	quoteInboxInput string,
	quoteIn *im.IncomingMessage,
	mentionUID string,
	mentionName string,
) (string, string, error) {
	if a.fileDeliveryStore() != nil {
		bridgeFileIn := buildBridgeOverflowMessage(
			tenant, targetChannelID, channelType, quoteIn, mentionUID, mentionName, bodyHash, fallbackBatchID,
		)
		authorize := func(checkCtx context.Context) error {
			if err := im.CheckPlatformWrite(checkCtx); err != nil {
				return err
			}
			if !a.channelAllowsFileDelivery(checkCtx) {
				return im.ErrScopeDenied
			}
			return nil
		}
		return a.deliverOverflowMarkdownFile(ctx, bridgeFileIn, body, "reply", authorize)
	}
	fileName := overflowMarkdownFilename("reply", body)
	_, sentName, outcome, err := a.sendSessionBridgeFileWithOutcome(
		ctx, tenant, targetChannelID, channelType,
		fileName, []byte(body), "text/markdown; charset=utf-8", quoteInboxInput, a.db != nil, false,
	)
	if sentName == "" {
		sentName = fileName
	}
	return sentName, outcome, err
}

func buildBridgeTextPayload(channelType int, text, mentionUID, mentionName string) map[string]any {
	payload := map[string]any{"type": 1}
	if channelType != 1 && strings.TrimSpace(mentionUID) != "" {
		name := strings.TrimSpace(mentionName)
		if name == "" {
			name = mentionUID
		}
		label := "@" + name
		text = label + " " + text
		entity := wire.Entity{UID: mentionUID, Offset: 0, Length: len(utf16.Encode([]rune(label)))}
		payload["mention"] = map[string]any{
			"uids":     []string{mentionUID},
			"entities": []wire.Entity{entity},
		}
	}
	payload["content"] = text
	return payload
}

// SendSessionBridgeFile uploads a file to Octo COS via /v1/bot/upload/presigned
// and sends an Octo file message (type 8) to the target DM/group/subarea.
// If Octo rejects the file extension as unsupported (and it is not a blocked
// executable), it automatically packages the file into a .zip archive and retries.
func (a *Adapter) SendSessionBridgeFile(
	ctx context.Context,
	tenant uint64,
	targetChannelID string,
	channelType int,
	fileName string,
	data []byte,
	contentType string,
	quoteInboxInput string,
) (string, string, error) {
	rcpt, sentName, _, err := a.sendSessionBridgeFileWithOutcome(
		ctx, tenant, targetChannelID, channelType, fileName, data, contentType, quoteInboxInput, false, true,
	)
	return rcpt, sentName, err
}

// sendSessionBridgeFileWithOutcome separates definite pre-send failures
// ("failed") from authorization revocations ("denied") and post-upload /
// post-sendMessage ambiguity ("unknown") so callers never duplicate an
// uncertain file delivery as full text segments.
func (a *Adapter) sendSessionBridgeFileWithOutcome(
	ctx context.Context,
	tenant uint64,
	targetChannelID string,
	channelType int,
	fileName string,
	data []byte,
	contentType string,
	quoteInboxInput string,
	requireFileSwitch bool,
	requireDB bool,
) (string, string, string, error) {
	if (requireDB && a.db == nil) || a.api == nil || a.tenantID != tenant {
		return "", "", "failed", errors.New("octo channel mismatch")
	}
	if targetChannelID == "" || (channelType != 1 && channelType != 2 && channelType != 5) {
		return "", "", "failed", errors.New("invalid octo return target")
	}
	maxBytes := a.channelMaxAttachmentBytes(ctx)
	if len(data) == 0 || int64(len(data)) > maxBytes {
		return "", "", "failed", fmt.Errorf("file empty or exceeds %d MiB limit", maxBytes/(1<<20))
	}
	checkFileWrite := func() error {
		if err := im.CheckPlatformWrite(ctx); err != nil {
			return err
		}
		if requireFileSwitch && !a.channelAllowsFileDelivery(ctx) {
			return im.ErrScopeDenied
		}
		return nil
	}
	if err := checkFileWrite(); err != nil {
		return "", "", "denied", err
	}
	cleanName := sanitizeBridgeFilename(fileName)
	ext := strings.ToLower(path.Ext(cleanName))

	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()

	sendName := cleanName
	sendBytes := data
	sendCT := generatedFileContentType(sendName, contentType)

	presign := func(name string, size int, ct string) (*filePresign, error) {
		query := url.Values{
			"filename":    []string{name},
			"fileSize":    []string{strconv.Itoa(size)},
			"contentType": []string{ct},
		}
		var signed filePresign
		if err := a.api.request(ctx, http.MethodGet,
			"/v1/bot/upload/presigned?"+query.Encode(), nil, &signed); err != nil {
			return nil, err
		}
		return &signed, nil
	}

	signed, err := presign(sendName, len(sendBytes), sendCT)
	if err != nil {
		if errors.Is(err, errUnsupportedFileType) && ext != ".zip" {
			zipName, zipBytes, zErr := zipGeneratedFileWithLimit(cleanName, data, maxBytes)
			if zErr != nil {
				return "", "", "failed", zErr
			}
			sendName = zipName
			sendBytes = zipBytes
			sendCT = "application/zip"
			signed, err = presign(sendName, len(sendBytes), sendCT)
		}
		if err != nil {
			return "", "", "failed", err
		}
	}

	if signed.Method != http.MethodPut || !validFileURL(signed.UploadURL, true) ||
		!validFileURL(signed.DownloadURL, false) {
		return "", "", "failed", errors.New("invalid Octo presigned upload URL")
	}
	if err := checkFileWrite(); err != nil {
		return "", "", "denied", err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPut, signed.UploadURL, bytes.NewReader(sendBytes))
	if err != nil {
		return "", "", "failed", err
	}
	req.ContentLength = int64(len(sendBytes))
	req.Header.Set("Content-Type", signed.ContentType)
	if signed.ContentDisposition != "" {
		req.Header.Set("Content-Disposition", signed.ContentDisposition)
	}
	storageClient := *a.api.http
	storageClient.Jar = nil
	storageClient.Timeout = 2 * time.Minute
	storageClient.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	resp, err := storageClient.Do(req)
	if err != nil {
		return "", sendName, "unknown", err
	}
	defer func() { _ = resp.Body.Close() }()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", sendName, "unknown", errors.New("octo file upload failed with HTTP " + strconv.Itoa(resp.StatusCode))
	}

	payload := map[string]any{
		"type": 8,
		"url":  signed.DownloadURL,
		"name": sendName,
		"size": len(sendBytes),
	}
	var quoteIn *im.IncomingMessage
	if strings.TrimSpace(quoteInboxInput) != "" {
		var in im.IncomingMessage
		if json.Unmarshal([]byte(quoteInboxInput), &in) == nil && in.UserID != "" {
			quoteIn = &in
			if wire.DecimalID(in.Extra["octo_message_id"]) {
				if original := compactOriginalQuotePayload(in.Extra["octo_original_payload"]); len(original) > 0 {
					payload["reply"] = map[string]any{
						"message_id": in.Extra["octo_message_id"],
						"from_uid":   in.UserID,
						"from_name":  in.UserName,
						"payload":    original,
					}
				}
			}
		}
	}

	if err := checkFileWrite(); err != nil {
		return "", sendName, "denied", err
	}
	clientNo := bridgeFileClientMsgNo(
		tenant, targetChannelID, channelType, bridgeStableTurnID(quoteIn), sendName, sendBytes,
	)
	var result struct {
		ID json.RawMessage `json:"message_id"`
	}
	if err := a.api.post(ctx, "/v1/bot/sendMessage", map[string]any{
		"channel_id":    targetChannelID,
		"channel_type":  channelType,
		"client_msg_no": clientNo,
		"payload":       payload,
	}, &result); err != nil {
		return "", sendName, "unknown", err
	}
	rcpt := wire.ReadID(result.ID)
	if rcpt == "" {
		return "", sendName, "unknown", errors.New("missing Octo file delivery acknowledgement")
	}
	return rcpt, sendName, "sent", nil
}

func sanitizeBridgeFilename(name string) string {
	base := strings.TrimSpace(path.Base(strings.ReplaceAll(name, "\\", "/")))
	base = strings.NewReplacer("\r", "_", "\n", "_", "\t", "_", "/", "_", "\\", "_").Replace(base)
	if base == "" || base == "." || base == ".." {
		return "attachment.bin"
	}
	if len([]rune(base)) > 120 {
		ext := path.Ext(base)
		stem := strings.TrimSuffix(base, ext)
		rs := []rune(stem)
		if len(rs) > 100 {
			rs = rs[:100]
		}
		base = string(rs) + ext
	}
	return base
}
