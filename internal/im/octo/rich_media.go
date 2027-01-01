package octo

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"path"
	"strconv"
	"strings"
	"time"

	"github.com/Tencent/WeKnora/internal/event"
	"github.com/Tencent/WeKnora/internal/im"
	"github.com/Tencent/WeKnora/internal/im/octo/format"
	"github.com/Tencent/WeKnora/internal/im/octo/wire"
	"github.com/Tencent/WeKnora/internal/octobusiness"
	"github.com/google/uuid"
)

const (
	maxInlineImageBytes = format.MaxInlineImageBytes
	maxImageDimension   = format.MaxImageDimension
)

var (
	errRichMediaInvalidImage  = format.ErrRichMediaInvalidImage
	errRichMediaTooManyImages = format.ErrRichMediaTooManyImages
)

type (
	richMediaImage   = format.RichMediaImage
	richMediaMessage = format.RichMediaMessage
	richMediaPlan    = format.RichMediaPlan
)

func imageDimensions(data []byte) (width, height int, imgFormat string, ok bool) {
	return format.ImageDimensions(data)
}

func isSupportedInlineImageFormat(name, imgFormat string) bool {
	return format.IsSupportedInlineImageFormat(name, imgFormat)
}

// buildOutboundArtifactPayload constructs the native Octo payload for an
// already-uploaded artifact. Supported images within maxInlineImageBytes with
// valid dimensions use native type:2 inline image delivery; all other files,
// mismatched extensions, unparseable images, or oversized images (>10 MiB)
// gracefully fall back to type:8 file delivery.
func buildOutboundArtifactPayload(in *im.IncomingMessage, downloadURL, name string, data []byte) map[string]any {
	var payload map[string]any
	if len(data) > 0 && len(data) <= maxInlineImageBytes {
		if w, h, imgFormat, ok := imageDimensions(data); ok && isSupportedInlineImageFormat(name, imgFormat) {
			payload = map[string]any{
				"type":   2,
				"url":    downloadURL,
				"width":  w,
				"height": h,
				"name":   name,
				"size":   len(data),
			}
		}
	}
	if payload == nil {
		payload = map[string]any{
			"type": 8,
			"url":  downloadURL,
			"name": name,
			"size": len(data),
		}
	}
	if in != nil {
		if id := in.Extra["octo_message_id"]; wire.DecimalID(id) && in.UserID != "" {
			if original := compactOriginalQuotePayload(in.Extra["octo_original_payload"]); len(original) > 0 {
				payload["reply"] = map[string]any{
					"message_id": id,
					"from_uid":   in.UserID,
					"from_name":  in.UserName,
					"payload":    original,
				}
			}
		}
	}
	return payload
}

func validateRichMediaImage(img richMediaImage) (richMediaImage, error) {
	resolved, err := resolveOctoCDNURL(img.URL)
	if err != nil || resolved == "" || !validFileURL(resolved, false) || img.Size < 0 {
		return richMediaImage{}, errRichMediaInvalidImage
	}
	if img.Width < 0 || img.Height < 0 || img.Width > maxImageDimension || img.Height > maxImageDimension {
		return richMediaImage{}, errRichMediaInvalidImage
	}
	name := path.Base(strings.ReplaceAll(strings.TrimSpace(img.Name), "\\", "/"))
	if img.Name == "" || name == "." || name == "/" || !validGeneratedFilename(name) {
		name = "image.png"
	}
	return richMediaImage{
		URL:    resolved,
		Name:   name,
		Size:   img.Size,
		Width:  img.Width,
		Height: img.Height,
	}, nil
}

func richMediaEnvelopeFor(in *im.IncomingMessage, kind int) format.RichMediaEnvelope {
	var original map[string]json.RawMessage
	if in != nil && in.Extra["octo_card_event_key"] == "" {
		original = compactOriginalQuotePayload(in.Extra["octo_original_payload"])
	}
	env := format.RichMediaEnvelope{
		ChannelType:   kind,
		Quote:         buildReplyQuoteObject(in, original),
		ValidateImage: validateRichMediaImage,
		BuildTextPayload: func(text string, includeMention bool) (map[string]any, string) {
			return nativeReplyPayloadWithQuote(in, kind, text, includeMention, original)
		},
	}
	if in != nil {
		env.UserID = in.UserID
		env.UserName = in.UserName
	}
	return env
}

// buildRichTextPayload builds a single Octo type:14 payload containing optional
// text and up to 4 validated CDN image blocks, strictly verifying the 9 KiB
// serialized JSON payload budget.
func buildRichTextPayload(
	in *im.IncomingMessage,
	kind int,
	text string,
	images []richMediaImage,
	includeMention bool,
) (map[string]any, string, error) {
	if in != nil && in.PrivateOriginalReply() {
		return map[string]any{"type": 1, "content": im.PrivateOriginalNotice}, im.PrivateOriginalNotice, nil
	}
	return format.BuildRichTextPayload(richMediaEnvelopeFor(in, kind), text, images, includeMention)
}

// composeRichMediaPlan composes text and images into one or more outbound
// payloads that strictly stay within the 9 KiB JSON payload budget and the
// 4-images-per-message limit. Invalid or untrusted image URLs are recorded in
// SkippedImages and never emitted.
func composeRichMediaPlan(
	in *im.IncomingMessage,
	kind int,
	text string,
	images []richMediaImage,
	includeMention bool,
) richMediaPlan {
	if in != nil && in.PrivateOriginalReply() {
		p, plain := nativeReplyPayloadWithOptions(in, kind, im.PrivateOriginalNotice, false)
		return richMediaPlan{
			Messages: []richMediaMessage{{Type: 1, Payload: p, Plain: plain}},
		}
	}
	return format.ComposeRichMediaPlan(richMediaEnvelopeFor(in, kind), text, images, includeMention)
}

type uploadedRichImage struct {
	fileKey     string
	clientMsgNo string
	name        string
	data        []byte
	downloadURL string
	width       int
	height      int
	sending     bool
}

// SendRichMediaReply delivers a single text + 1..4 small supported image turn
// as one native Octo type:14 rich-text message when it strictly satisfies the
// 9 KiB serialized JSON payload budget, supported inline image formats, and
// allow_file_delivery authorization. It shares the exact same fileDeliveryJournal
// and live authorization checks as SendGeneratedFile. Any unsupported format,
// budget overflow, or definite platform rejection (e.g. HTTP 400/415/422)
// seamlessly falls back to the existing type:2/type:8 + type:1 pipeline without
// losing text or images.
func (a *Adapter) SendRichMediaReply(
	ctx context.Context,
	in *im.IncomingMessage,
	text string,
	images []im.RichMediaAttachment,
) error {
	if in == nil || strings.TrimSpace(text) == "" {
		return a.SendReply(ctx, in, &im.ReplyMessage{Content: text, IsFinal: true})
	}
	if in.PrivateOriginalReply() || a.ignoresGroupMessage(in) || a.deletionReceipt(ctx, in) != nil || len(images) == 0 {
		return a.SendReply(ctx, in, &im.ReplyMessage{Content: text, IsFinal: true})
	}

	preCtx := withNewWriteBoundary(ctx)
	if err := im.CheckPlatformWrite(preCtx); err != nil {
		return err
	}
	if err := event.CheckCompletionEvidence(preCtx); err != nil {
		return im.ErrScopeDenied
	}
	if err := octobusiness.ValidateReportAuthority(preCtx); err != nil {
		return err
	}
	if err := octobusiness.ValidateFileDeliveryAuthority(preCtx); err != nil {
		return err
	}
	scope, err := a.AuthorizeExecution(preCtx, nil, in)
	if err != nil {
		return err
	}
	if scope == nil || !scope.AllowFileDelivery {
		return a.SendReply(ctx, in, &im.ReplyMessage{Content: text, IsFinal: true})
	}

	kind, err := strconv.Atoi(in.Extra["octo_channel_type"])
	if err != nil || (kind != 1 && kind != 2 && kind != 5) {
		return a.fallbackRichMediaSeparate(ctx, in, text, images)
	}
	target := in.Extra["octo_channel_id"]
	if kind == 1 {
		target = in.UserID
	}
	if _, err = wire.ParseScope(target, byte(kind)); err != nil {
		return a.fallbackRichMediaSeparate(ctx, in, text, images)
	}
	if !wire.DecimalID(in.Extra["octo_message_id"]) {
		return a.fallbackRichMediaSeparate(ctx, in, text, images)
	}

	if len(images) > format.MaxRichTextImages {
		return a.fallbackRichMediaSeparate(ctx, in, text, images)
	}
	maxBytes := min(int64(maxInlineImageBytes), effectiveMaxGeneratedFileBytes(ctx))
	dims := make([][2]int, len(images))
	previewImages := make([]richMediaImage, 0, len(images))
	for i, img := range images {
		if len(img.Data) == 0 || int64(len(img.Data)) > maxBytes || !validGeneratedFilename(img.Name) {
			return a.fallbackRichMediaSeparate(ctx, in, text, images)
		}
		w, h, imgFmt, ok := imageDimensions(img.Data)
		if !ok || !isSupportedInlineImageFormat(img.Name, imgFmt) {
			return a.fallbackRichMediaSeparate(ctx, in, text, images)
		}
		dims[i] = [2]int{w, h}
		previewImages = append(previewImages, richMediaImage{
			URL:    "https://" + attachmentCDN + "/f/" + strings.Repeat("a", 96) + "/" + img.Name,
			Name:   img.Name,
			Size:   int64(len(img.Data)),
			Width:  w,
			Height: h,
		})
	}

	// Pre-check 9 KiB JSON payload budget before uploading anything.
	trimmedText := strings.TrimSpace(text)
	previewPlan := composeRichMediaPlan(in, kind, trimmedText, previewImages, true)
	if len(previewPlan.SkippedImages) > 0 || len(previewPlan.Messages) != 1 || previewPlan.Messages[0].Type != 14 {
		return a.fallbackRichMediaSeparate(ctx, in, text, images)
	}

	journal := a.fileDeliveryStore()
	if journal == nil {
		return a.fallbackRichMediaSeparate(ctx, in, text, images)
	}
	var saved Inbox
	if a.db != nil {
		if savedErr := a.inboxQuery(ctx, in.MessageID).First(&saved).Error; savedErr != nil {
			if withholdErr := a.failRevokedInbox(ctx, in.MessageID); withholdErr != nil {
				return errors.Join(im.ErrScopeDenied, withholdErr)
			}
			return im.ErrScopeDenied
		}
		if !permitsReply(saved.Authority, scope) {
			if withholdErr := a.failRevokedInbox(ctx, in.MessageID); withholdErr != nil {
				return errors.Join(im.ErrScopeDenied, withholdErr)
			}
			return im.ErrScopeDenied
		}
		if saved.State != "processing" {
			return a.fallbackRichMediaSeparate(ctx, in, text, images)
		}
	}

	octoState := octoTurnStateFromContext(ctx)
	owner := ""
	if octoState != nil {
		owner = octoState.fileDeliveryOwner
	}
	turn := fileTurn{tenant: a.tenantID, channel: a.channelID, source: in.MessageID}
	if err := journal.start(ctx, turn, owner); err != nil {
		if errors.Is(err, errFileDeliveryUncertain) || errors.Is(err, errFileDeliveryFenced) {
			// Turn journal is uncertain or superseded: never re-upload or resend files,
			// but still deliver the main text reply with an honest status notice.
			return a.SendReply(ctx, in, &im.ReplyMessage{
				Content: appendRichMediaFallbackSummary(text, nil, nil, richMediaAttachmentNames(images)),
				IsFinal: true,
			})
		}
		return a.fallbackRichMediaSeparate(ctx, in, text, images)
	}

	authorizeLive := func(checkCtx context.Context) error {
		if err := im.CheckPlatformWrite(checkCtx); err != nil {
			return err
		}
		if event.CheckCompletionEvidence(checkCtx) != nil {
			return im.ErrScopeDenied
		}
		if err := octobusiness.ValidateReportAuthority(checkCtx); err != nil {
			return err
		}
		if err := octobusiness.ValidateFileDeliveryAuthority(checkCtx); err != nil {
			return err
		}
		cur, authErr := a.AuthorizeExecution(checkCtx, nil, in)
		if authErr != nil {
			return authErr
		}
		if cur == nil || !cur.AllowFileDelivery {
			return im.ErrScopeDenied
		}
		if a.db != nil && !permitsReply(saved.Authority, cur) {
			return im.ErrScopeDenied
		}
		return nil
	}

	finishEntry := func(fileKey, state, platformID, code string) error {
		writeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		return journal.finish(writeCtx, turn, owner, fileKey, state, platformID, code)
	}

	closeUploadedNotSent := func(entries []uploadedRichImage, code string) {
		writeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		for i := range entries {
			if !entries[i].sending {
				if err := journal.markSending(writeCtx, turn, owner, entries[i].fileKey); err != nil {
					_ = finishEntry(entries[i].fileKey, "unknown", "", code)
					continue
				}
				entries[i].sending = true
			}
			_ = finishEntry(entries[i].fileKey, "not_sent", "", code)
		}
	}

	handleAuthFailure := func(checkCtx context.Context, entries []uploadedRichImage, authErr error) error {
		closeUploadedNotSent(entries, "scope_denied")
		if errors.Is(authErr, im.ErrScopeDenied) || event.CheckCompletionEvidence(checkCtx) != nil {
			if a.db != nil {
				if withholdErr := a.failRevokedInbox(ctx, in.MessageID); withholdErr != nil {
					return errors.Join(a.fileFailure(ctx, in, "scope_denied", authErr), withholdErr)
				}
			}
			return a.fileFailure(ctx, in, "scope_denied", authErr)
		}
		return authErr
	}

	uploaded := make([]uploadedRichImage, 0, len(images))
	var sentDisplay, failedNames, unknownNames []string
	hadAlreadySent := false
	for i, img := range images {
		contentHash := sha256.Sum256(img.Data)
		identity, _ := json.Marshal([]string{
			strconv.FormatUint(a.tenantID, 10),
			a.channelID,
			strconv.Itoa(kind),
			target,
			in.MessageID,
			img.Name,
			hex.EncodeToString(contentHash[:]),
		})
		fileKeyHash := sha256.Sum256(identity)
		clientMsgID := uuid.NewSHA1(uuid.NameSpaceOID, identity).String()
		fileKey := hex.EncodeToString(fileKeyHash[:])

		alreadySent, resErr := journal.reserve(ctx, turn, owner, fileDeliveryEntry{
			FileKey:     fileKey,
			FileName:    img.Name,
			ContentHash: hex.EncodeToString(contentHash[:]),
			ClientMsgNo: clientMsgID,
		})
		if resErr != nil {
			if errors.Is(resErr, errFileDeliveryUncertain) || errors.Is(resErr, errFileDeliveryFenced) {
				unknownNames = append(unknownNames, img.Name)
				return a.fallbackUploadedAndRemaining(
					ctx, in, kind, target, text, uploaded, images[i+1:],
					sentDisplay, failedNames, unknownNames, finishEntry, authorizeLive,
				)
			}
			return a.fallbackUploadedAndRemaining(
				ctx, in, kind, target, text, uploaded, images[i:],
				sentDisplay, failedNames, unknownNames, finishEntry, authorizeLive,
			)
		}
		if alreadySent {
			hadAlreadySent = true
			sentDisplay = append(sentDisplay, img.Name)
			continue
		}

		query := url.Values{
			"filename":    []string{img.Name},
			"fileSize":    []string{strconv.Itoa(len(img.Data))},
			"contentType": []string{generatedFileContentType(img.Name, img.ContentType)},
		}
		var signed filePresign
		presignCtx := withNewWriteBoundary(ctx)
		if err := authorizeLive(presignCtx); err != nil {
			_ = finishEntry(fileKey, "failed", "", "scope_denied")
			return handleAuthFailure(presignCtx, uploaded, err)
		}
		presignErr := a.api.request(withForceFresh(presignCtx), http.MethodGet, "/v1/bot/upload/presigned?"+query.Encode(), nil, &signed)
		if presignErr != nil {
			code := "presign_failed"
			if errors.Is(presignErr, errUnsupportedFileType) {
				code = "file_type_unsupported"
			}
			_ = finishEntry(fileKey, "failed", "", code)
			return a.fallbackUploadedAndRemaining(
				ctx, in, kind, target, text, uploaded, images[i:],
				sentDisplay, failedNames, unknownNames, finishEntry, authorizeLive,
			)
		}
		if signed.Method != http.MethodPut || signed.MaxFileSize != int64(len(img.Data)) ||
			!validFileURL(signed.UploadURL, true) || !validFileURL(signed.DownloadURL, false) ||
			signed.ContentType == "" || len(signed.ContentType) > 512 ||
			len(signed.ContentDisposition) > 4096 ||
			!validSignedFileHeader(signed.ContentType) || !validSignedFileHeader(signed.ContentDisposition) {
			_ = finishEntry(fileKey, "failed", "", "presign_invalid")
			return a.fallbackUploadedAndRemaining(
				ctx, in, kind, target, text, uploaded, images[i:],
				sentDisplay, failedNames, unknownNames, finishEntry, authorizeLive,
			)
		}

		prePutCtx := withNewWriteBoundary(ctx)
		if err := authorizeLive(prePutCtx); err != nil {
			_ = finishEntry(fileKey, "failed", "", "scope_denied")
			return handleAuthFailure(prePutCtx, uploaded, err)
		}
		putReq, err := http.NewRequestWithContext(ctx, http.MethodPut, signed.UploadURL, bytes.NewReader(img.Data))
		if err != nil {
			_ = finishEntry(fileKey, "failed", "", "upload_request_invalid")
			failedNames = append(failedNames, img.Name)
			return a.fallbackUploadedAndRemaining(
				ctx, in, kind, target, text, uploaded, images[i+1:],
				sentDisplay, failedNames, unknownNames, finishEntry, authorizeLive,
			)
		}
		putReq.ContentLength = int64(len(img.Data))
		putReq.Header.Set("Content-Type", signed.ContentType)
		if signed.ContentDisposition != "" {
			putReq.Header.Set("Content-Disposition", signed.ContentDisposition)
		}
		storageClient := *a.api.http
		storageClient.Jar = nil
		storageClient.Timeout = 5 * time.Minute
		storageClient.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }

		if err = journal.markUploading(ctx, turn, owner, fileKey); err != nil {
			if errors.Is(err, errFileDeliveryFenced) || errors.Is(err, errFileDeliveryUncertain) {
				_ = finishEntry(fileKey, "failed", "", "delivery_uncertain")
				unknownNames = append(unknownNames, img.Name)
			} else {
				_ = finishEntry(fileKey, "failed", "", "journal_unavailable")
				failedNames = append(failedNames, img.Name)
			}
			return a.fallbackUploadedAndRemaining(
				ctx, in, kind, target, text, uploaded, images[i+1:],
				sentDisplay, failedNames, unknownNames, finishEntry, authorizeLive,
			)
		}
		resp, putErr := storageClient.Do(putReq)
		if putErr != nil {
			_ = finishEntry(fileKey, "unknown", "", "upload_unavailable")
			unknownNames = append(unknownNames, img.Name)
			return a.fallbackUploadedAndRemaining(
				ctx, in, kind, target, text, uploaded, images[i+1:],
				sentDisplay, failedNames, unknownNames, finishEntry, authorizeLive,
			)
		}
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
		_ = resp.Body.Close()
		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			code := "upload_http_" + strconv.Itoa(resp.StatusCode)
			_ = finishEntry(fileKey, "unknown", "", code)
			unknownNames = append(unknownNames, img.Name)
			return a.fallbackUploadedAndRemaining(
				ctx, in, kind, target, text, uploaded, images[i+1:],
				sentDisplay, failedNames, unknownNames, finishEntry, authorizeLive,
			)
		}

		uploaded = append(uploaded, uploadedRichImage{
			fileKey:     fileKey,
			clientMsgNo: clientMsgID,
			name:        img.Name,
			data:        img.Data,
			downloadURL: signed.DownloadURL,
			width:       dims[i][0],
			height:      dims[i][1],
		})
	}

	if hadAlreadySent || len(uploaded) == 0 {
		return a.fallbackUploadedAndRemaining(
			ctx, in, kind, target, text, uploaded, nil,
			sentDisplay, failedNames, unknownNames, finishEntry, authorizeLive,
		)
	}

	realRichImages := make([]richMediaImage, 0, len(uploaded))
	fileKeys := make([]string, 0, len(uploaded))
	for _, u := range uploaded {
		realRichImages = append(realRichImages, richMediaImage{
			URL:    u.downloadURL,
			Name:   u.name,
			Size:   int64(len(u.data)),
			Width:  u.width,
			Height: u.height,
		})
		fileKeys = append(fileKeys, u.fileKey)
	}

	realPlan := composeRichMediaPlan(in, kind, trimmedText, realRichImages, true)
	richPayload, _, buildErr := buildRichTextPayload(in, kind, trimmedText, realRichImages, true)
	if buildErr != nil || len(realPlan.SkippedImages) > 0 || len(realPlan.Messages) != 1 || realPlan.Messages[0].Type != 14 {
		// Real CDN URLs pushed the serialized payload over 9 KiB: fall back
		// seamlessly using the already-uploaded images (no re-upload).
		return a.fallbackUploadedAndRemaining(
			ctx, in, kind, target, text, uploaded, nil,
			sentDisplay, failedNames, unknownNames, finishEntry, authorizeLive,
		)
	}

	for i := range uploaded {
		if err := journal.markSending(ctx, turn, owner, uploaded[i].fileKey); err != nil {
			if errors.Is(err, errFileDeliveryFenced) {
				for j := range uploaded {
					_ = finishEntry(uploaded[j].fileKey, "unknown", "", "delivery_uncertain")
					unknownNames = append(unknownNames, uploaded[j].name)
				}
				return a.SendReply(ctx, in, &im.ReplyMessage{
					Content: appendRichMediaFallbackSummary(text, sentDisplay, failedNames, unknownNames),
					IsFinal: true,
				})
			}
			_ = finishEntry(uploaded[i].fileKey, "unknown", "", "journal_unavailable")
			unknownNames = append(unknownNames, uploaded[i].name)
			remainingUploaded := append(append([]uploadedRichImage(nil), uploaded[:i]...), uploaded[i+1:]...)
			return a.fallbackUploadedAndRemaining(
				ctx, in, kind, target, text, remainingUploaded, nil,
				sentDisplay, failedNames, unknownNames, finishEntry, authorizeLive,
			)
		}
		uploaded[i].sending = true
	}

	preSendCtx := withNewWriteBoundary(ctx)
	if err := authorizeLive(preSendCtx); err != nil {
		return handleAuthFailure(preSendCtx, uploaded, err)
	}

	// Register active delivery and transition inbox processing -> reply_pending
	// BEFORE calling /v1/bot/sendMessage, aligning with SendReply (adapter.go).
	endActive := a.beginActiveDelivery(in.MessageID)
	defer endActive()
	if a.db != nil {
		quality := octobusiness.EncodedQualityTurn(ctx)
		send, prepErr := a.preparePlannedReply(ctx, in, saved, text, quality, 0, "")
		if prepErr != nil || !send {
			closeUploadedNotSent(uploaded, "reply_prepare_failed")
			if prepErr != nil && saved.State == "processing" &&
				(errors.Is(prepErr, im.ErrScopeDenied) || event.CheckCompletionEvidence(ctx) != nil) {
				if withholdErr := a.failRevokedInbox(ctx, in.MessageID); withholdErr != nil {
					return errors.Join(prepErr, withholdErr)
				}
			}
			return prepErr
		}
	}

	richClientMsgNo := uuid.NewSHA1(uuid.NameSpaceOID, []byte(in.MessageID+":richmedia:"+strings.Join(fileKeys, ","))).String()
	var result struct {
		ID json.RawMessage `json:"message_id"`
	}
	sendErr := a.api.post(
		ctx,
		"/v1/bot/sendMessage",
		map[string]any{
			"channel_id":    target,
			"channel_type":  kind,
			"client_msg_no": richClientMsgNo,
			"payload":       richPayload,
		},
		&result,
	)
	if sendErr != nil {
		// Definite platform rejection of type:14 (e.g. HTTP 400/415/422):
		// nothing was delivered, so revert the unacknowledged reply_pending
		// reservation back to processing and fall back seamlessly to type:2 + type:1.
		if replyFailureCode(sendErr) == replySendRejected {
			if a.db != nil {
				if revertErr := a.revertRejectedRichMediaInbox(ctx, in.MessageID, saved); revertErr != nil {
					closeUploadedNotSent(uploaded, replySendRejected)
					a.recordReplyFailure(ctx, in.MessageID, replySendRejected)
					return revertErr
				}
			}
			return a.fallbackUploadedAndRemaining(
				ctx, in, kind, target, text, uploaded, nil,
				sentDisplay, failedNames, unknownNames, finishEntry, authorizeLive,
			)
		}
		for _, u := range uploaded {
			_ = finishEntry(u.fileKey, "unknown", "", "send_failed")
		}
		if a.db != nil {
			a.markRichMediaReplyUncertain(ctx, in.MessageID, "send_failed")
		}
		return a.fileFailure(ctx, in, "send_failed", sendErr)
	}
	platformID := wire.ReadID(result.ID)
	if platformID == "" {
		for _, u := range uploaded {
			_ = finishEntry(u.fileKey, "unknown", "", "send_not_acknowledged")
		}
		if a.db != nil {
			a.markRichMediaReplyUncertain(ctx, in.MessageID, "delivery_not_acknowledged")
		}
		return a.fileFailure(ctx, in, "send_not_acknowledged", nil)
	}

	var journalErr error
	for _, u := range uploaded {
		if err := finishEntry(u.fileKey, "sent", platformID, "rich_media"); err != nil && journalErr == nil {
			journalErr = a.fileFailure(ctx, in, "journal_result_unavailable", err)
		}
	}

	if a.db != nil {
		if ackErr := a.markPlatformAcknowledged(ctx, in.MessageID, text); ackErr != nil {
			a.wakeDeliveryRetry(in.MessageID, 1)
			return ackErr
		}
	}
	if err := im.CommitPlatformDelivery(ctx); err != nil {
		if a.db != nil {
			stop, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
			defer cancel()
			_ = a.inboxQuery(stop, in.MessageID).Where("state = ?", "reply_pending").Updates(map[string]any{
				"state": "failed", "error_code": "local_commit_failed", "reply": "", "updated_at": time.Now(),
			}).Error
		}
		return err
	}
	if a.db != nil {
		if err := a.inboxQuery(ctx, in.MessageID).Updates(
			map[string]any{"state": "delivered", "error_code": "", "updated_at": time.Now()},
		).Error; err != nil {
			return err
		}
		a.clearDeliveryRetry(in.MessageID)
		if a.business != nil {
			copyMsg := *in
			copyMsg.Extra = make(map[string]string, len(in.Extra))
			for k, v := range in.Extra {
				copyMsg.Extra[k] = v
			}
			if in.Quote != nil {
				copyQuote := *in.Quote
				copyMsg.Quote = &copyQuote
			}
			go a.sendConfirmationCards(ctx, &copyMsg)
		}
	}
	return journalErr
}

// revertRejectedRichMediaInbox restores an unacknowledged type:14 reply_pending
// reservation back to processing after a definite 4xx platform rejection so the
// fallback SendReply can cleanly re-enter processing -> reply_pending -> delivered.
func (a *Adapter) revertRejectedRichMediaInbox(ctx context.Context, messageID string, saved Inbox) error {
	if a == nil || a.db == nil {
		return nil
	}
	writeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	res := a.inboxQuery(writeCtx, messageID).
		Where("state = ? AND ack_digest = ? AND attempts = ?", "reply_pending", "", saved.Attempts+1).
		Updates(map[string]any{
			"state":            "processing",
			"reply":            saved.Reply,
			"input":            saved.Input,
			"error_code":       saved.ErrorCode,
			"reply_plan_state": saved.ReplyPlanState,
			"attempts":         saved.Attempts,
			"updated_at":       time.Now(),
		})
	if res.Error != nil {
		return res.Error
	}
	if res.RowsAffected != 1 {
		return errors.New("octo rich media inbox revert conflict")
	}
	return nil
}

// markRichMediaReplyUncertain closes an unacknowledged type:14 send whose
// delivery outcome is unknown (5xx/timeout/empty platform ID). Because type:14
// uses a distinct client_msg_no from plain SendReply, recovery must never
// resend the text as a second type:1 message.
func (a *Adapter) markRichMediaReplyUncertain(ctx context.Context, id, code string) {
	if a == nil || a.db == nil {
		return
	}
	writeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	_ = a.inboxQuery(writeCtx, id).
		Where("state = ? AND ack_digest = ?", "reply_pending", "").
		Updates(map[string]any{
			"state":            "failed",
			"error_code":       code,
			"reply_plan_state": replyPlanStateUncertain,
			"updated_at":       time.Now(),
		}).Error
	a.clearDeliveryRetry(id)
}

func richMediaAttachmentNames(images []im.RichMediaAttachment) []string {
	names := make([]string, 0, len(images))
	for _, img := range images {
		names = append(names, img.Name)
	}
	return names
}

func richMediaFileDeliveryOutcome(err error) string {
	var outcome interface{ DeliveryOutcome() string }
	if errors.As(err, &outcome) && outcome.DeliveryOutcome() == "failed" {
		return "failed"
	}
	return "unknown"
}

func appendRichMediaFallbackSummary(text string, sentDisplay, failed, unknown []string) string {
	out := text
	if len(sentDisplay) > 0 {
		out += "\n\n已发送文件：" + strings.Join(sentDisplay, "、") + "。"
		for _, display := range sentDisplay {
			if strings.Contains(display, "（包含 ") &&
				strings.HasSuffix(strings.ToLower(strings.SplitN(display, "（", 2)[0]), ".zip") {
				out += "\n请下载 ZIP 压缩包并解压后查看其中的文件。"
				break
			}
		}
	}
	if len(failed) > 0 {
		out += "\n\n文件发送失败：" + strings.Join(failed, "、") + "。"
	}
	if len(unknown) > 0 {
		out += "\n\n文件发送状态未知，请先检查会话再重试：" + strings.Join(unknown, "、") + "。"
	}
	return out
}

func (a *Adapter) fallbackRichMediaSeparate(
	ctx context.Context,
	in *im.IncomingMessage,
	text string,
	images []im.RichMediaAttachment,
) error {
	var sentDisplay, failed, unknown []string
	for _, img := range images {
		deliveredName, err := a.SendGeneratedFileWithResult(ctx, in, img.Name, img.Data, img.ContentType)
		if err != nil {
			if errors.Is(err, im.ErrScopeDenied) {
				return err
			}
			if richMediaFileDeliveryOutcome(err) == "failed" {
				failed = append(failed, img.Name)
			} else {
				unknown = append(unknown, img.Name)
			}
			continue
		}
		if deliveredName != "" && deliveredName != img.Name {
			sentDisplay = append(sentDisplay, deliveredName+"（包含 "+img.Name+"）")
		} else {
			sentDisplay = append(sentDisplay, img.Name)
		}
	}
	return a.SendReply(ctx, in, &im.ReplyMessage{
		Content: appendRichMediaFallbackSummary(text, sentDisplay, failed, unknown),
		IsFinal: true,
	})
}

func (a *Adapter) fallbackUploadedAndRemaining(
	ctx context.Context,
	in *im.IncomingMessage,
	kind int,
	target string,
	text string,
	uploaded []uploadedRichImage,
	remaining []im.RichMediaAttachment,
	sentDisplay []string,
	failed []string,
	unknown []string,
	finishEntry func(fileKey, state, platformID, code string) error,
	authorizeLive func(context.Context) error,
) error {
	journal := a.fileDeliveryStore()
	octoState := octoTurnStateFromContext(ctx)
	owner := ""
	if octoState != nil {
		owner = octoState.fileDeliveryOwner
	}
	turn := fileTurn{tenant: a.tenantID, channel: a.channelID, source: in.MessageID}

	closeRemainingUploaded := func(from int, code string) {
		writeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		for j := from; j < len(uploaded); j++ {
			if !uploaded[j].sending && journal != nil {
				if err := journal.markSending(writeCtx, turn, owner, uploaded[j].fileKey); err != nil {
					_ = finishEntry(uploaded[j].fileKey, "unknown", "", code)
					continue
				}
				uploaded[j].sending = true
			}
			_ = finishEntry(uploaded[j].fileKey, "not_sent", "", code)
		}
	}

	for i, u := range uploaded {
		if !u.sending && journal != nil {
			if err := journal.markSending(ctx, turn, owner, u.fileKey); err != nil {
				_ = finishEntry(u.fileKey, "unknown", "", "delivery_uncertain")
				unknown = append(unknown, u.name)
				continue
			}
			uploaded[i].sending = true
		}
		fbCtx := withNewWriteBoundary(ctx)
		if err := authorizeLive(fbCtx); err != nil {
			closeRemainingUploaded(i, "scope_denied")
			if errors.Is(err, im.ErrScopeDenied) || event.CheckCompletionEvidence(fbCtx) != nil {
				if a.db != nil {
					if withholdErr := a.failRevokedInbox(ctx, in.MessageID); withholdErr != nil {
						return errors.Join(a.fileFailure(ctx, in, "scope_denied", err), withholdErr)
					}
				}
				return a.fileFailure(ctx, in, "scope_denied", err)
			}
			return err
		}
		payload := buildOutboundArtifactPayload(in, u.downloadURL, u.name, u.data)
		var result struct {
			ID json.RawMessage `json:"message_id"`
		}
		if err := a.api.post(ctx, "/v1/bot/sendMessage", map[string]any{
			"channel_id":    target,
			"channel_type":  kind,
			"client_msg_no": u.clientMsgNo,
			"payload":       payload,
		}, &result); err != nil {
			if replyFailureCode(err) == replySendRejected {
				_ = finishEntry(u.fileKey, "not_sent", "", replySendRejected)
				failed = append(failed, u.name)
			} else {
				_ = finishEntry(u.fileKey, "unknown", "", "send_failed")
				unknown = append(unknown, u.name)
			}
			continue
		}
		platformID := wire.ReadID(result.ID)
		if platformID == "" {
			_ = finishEntry(u.fileKey, "unknown", "", "send_not_acknowledged")
			unknown = append(unknown, u.name)
			continue
		}
		if err := finishEntry(u.fileKey, "sent", platformID, ""); err != nil {
			_ = a.fileFailure(ctx, in, "journal_result_unavailable", err)
			unknown = append(unknown, u.name)
			continue
		}
		sentDisplay = append(sentDisplay, u.name)
	}
	for _, img := range remaining {
		deliveredName, err := a.SendGeneratedFileWithResult(ctx, in, img.Name, img.Data, img.ContentType)
		if err != nil {
			if errors.Is(err, im.ErrScopeDenied) {
				return err
			}
			if richMediaFileDeliveryOutcome(err) == "failed" {
				failed = append(failed, img.Name)
			} else {
				unknown = append(unknown, img.Name)
			}
			continue
		}
		if deliveredName != "" && deliveredName != img.Name {
			sentDisplay = append(sentDisplay, deliveredName+"（包含 "+img.Name+"）")
		} else {
			sentDisplay = append(sentDisplay, img.Name)
		}
	}
	return a.SendReply(ctx, in, &im.ReplyMessage{
		Content: appendRichMediaFallbackSummary(text, sentDisplay, failed, unknown),
		IsFinal: true,
	})
}
