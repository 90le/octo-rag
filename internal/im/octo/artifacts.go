package octo

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"net/url"
	"path"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/Tencent/WeKnora/internal/event"
	"github.com/Tencent/WeKnora/internal/im"
	"github.com/Tencent/WeKnora/internal/im/octo/client"
	"github.com/Tencent/WeKnora/internal/im/octo/wire"
	"github.com/Tencent/WeKnora/internal/logger"
	"github.com/Tencent/WeKnora/internal/octobusiness"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/google/uuid"
)

var octoCOSHost = regexp.MustCompile(`^[a-z0-9][a-z0-9-]*-[0-9]+\.cos\.[a-z0-9-]+\.myqcloud\.com$`)

// Bound one file in line with the sandbox's planned collection limit. The Octo
// server may enforce a lower limit. Callers must keep data unchanged until
// delivery returns; the transport does not duplicate the file.
const maxGeneratedFileBytes = 20 << 20

func effectiveMaxGeneratedFileBytes(ctx context.Context) int64 {
	return types.EffectiveIMAttachmentBytes(ctx)
}

var errUnsupportedFileType = client.ErrUnsupportedFileType

// canZipFallback reports whether a file rejected by Octo's presign endpoint
// with errUnsupportedFileType can be packaged into a .zip archive and retried.
// Any non-.zip file rejected as unsupported by Octo is eligible for auto-ZIP.
func canZipFallback(name string) bool {
	return validGeneratedFilename(name) && !strings.EqualFold(path.Ext(name), ".zip")
}

func zipGeneratedFile(name string, data []byte) (string, []byte, error) {
	return zipGeneratedFileWithLimit(name, data, maxGeneratedFileBytes)
}

func zipGeneratedFileWithLimit(name string, data []byte, maxBytes int64) (string, []byte, error) {
	if maxBytes <= 0 {
		maxBytes = maxGeneratedFileBytes
	}
	zipName := name + ".zip"
	if !validGeneratedFilename(zipName) {
		return "", nil, errors.New("invalid ZIP filename")
	}
	var out bytes.Buffer
	w := zip.NewWriter(&out)
	member, err := w.CreateHeader(&zip.FileHeader{Name: name, Method: zip.Deflate})
	if err == nil {
		_, err = member.Write(data)
	}
	if err == nil {
		err = w.Close()
	}
	if err != nil || int64(out.Len()) > maxBytes {
		return "", nil, errors.New("ZIP creation failed or exceeds size limit")
	}
	return zipName, out.Bytes(), nil
}

type fileFailure struct {
	code  string
	cause error
}

func (e *fileFailure) Error() string { return "Octo generated file failed: " + e.code }
func (e *fileFailure) Unwrap() error { return e.cause }

// DeliveryOutcome distinguishes a known pre-send failure from an
// unacknowledged send, where the server may already have accepted the message.
func (e *fileFailure) DeliveryOutcome() string {
	if e.code == "send_failed" || e.code == "send_not_acknowledged" || e.code == "delivery_uncertain" ||
		e.code == "journal_result_unavailable" ||
		e.code == "upload_unavailable" ||
		strings.HasPrefix(e.code, "upload_http_") {
		return "unknown"
	}
	return "failed"
}

// Only stable codes and local identifiers may enter logs. In particular, a
// storage *url.Error can contain the complete signed URL and must not escape.
func (a *Adapter) fileFailure(ctx context.Context, in *im.IncomingMessage, code string, cause error) error {
	messageID := ""
	if in != nil {
		messageID = in.MessageID
	}
	logger.Warnf(ctx, "[IM] Octo generated file failed: code=%s channel=%s message=%s", code, a.channelID, messageID)
	return &fileFailure{code: code, cause: cause}
}

type filePresign struct {
	Method             string `json:"method"`
	UploadURL          string `json:"uploadUrl"`
	DownloadURL        string `json:"downloadUrl"`
	ContentType        string `json:"contentType"`
	ContentDisposition string `json:"contentDisposition"`
	MaxFileSize        int64  `json:"maxFileSize"`
}

func validFileURL(raw string, storage bool) bool {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.User != nil || u.Fragment != "" || (u.Port() != "" && u.Port() != "443") {
		return false
	}
	host := strings.ToLower(u.Hostname())
	if storage {
		return octoCOSHost.MatchString(host)
	}
	return host == attachmentCDN
}

func validGeneratedFilename(name string) bool {
	if name == "" || name == "." || name == ".." || !utf8.ValidString(name) ||
		utf8.RuneCountInString(name) > 255 || name != path.Base(name) ||
		strings.TrimSpace(name) != name || strings.HasSuffix(name, ".") ||
		strings.ContainsAny(name, `\/:*?"<>|`) {
		return false
	}
	for _, r := range name {
		if unicode.IsControl(r) {
			return false
		}
	}
	return true
}

// The server remains authoritative about extensions and size. This is only a
// MIME hint for servers that use it; the signed response is authoritative for
// the PUT. Supply portable Office defaults when the OS MIME database is sparse.
func generatedFileContentType(name, supplied string) string {
	if len(supplied) <= 512 {
		if mediaType, params, err := mime.ParseMediaType(supplied); err == nil &&
			mediaType != "application/octet-stream" {
			if formatted := mime.FormatMediaType(mediaType, params); formatted != "" {
				return formatted
			}
		}
	}
	ext := strings.ToLower(path.Ext(name))
	switch ext {
	case ".docx":
		return "application/vnd.openxmlformats-officedocument.wordprocessingml.document"
	case ".xlsx":
		return "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet"
	case ".pptx":
		return "application/vnd.openxmlformats-officedocument.presentationml.presentation"
	case ".doc":
		return "application/msword"
	case ".xls":
		return "application/vnd.ms-excel"
	case ".ppt":
		return "application/vnd.ms-powerpoint"
	case ".pdf":
		return "application/pdf"
	}
	if inferred := mime.TypeByExtension(ext); inferred != "" {
		return inferred
	}
	return "application/octet-stream"
}

func validSignedFileHeader(value string) bool {
	for i := 0; i < len(value); i++ {
		if (value[i] < 0x20 && value[i] != '\t') || value[i] == 0x7f {
			return false
		}
	}
	return true
}

// SendGeneratedFile accepts bounded attachment bytes, never a local filesystem path
// or a caller-selected recipient. It uses Octo's presigned PUT flow and sends
// the returned CDN reference afterward.
func (a *Adapter) SendGeneratedFile(ctx context.Context, in *im.IncomingMessage, name string, data []byte, contentType string) error {
	return a.sendGeneratedFileCtx(ctx, in, name, data, contentType, func(checkCtx context.Context) error {
		if event.CheckCompletionEvidence(checkCtx) != nil {
			return im.ErrScopeDenied
		}
		_, err := a.AuthorizeExecution(checkCtx, nil, in)
		return err
	})
}

// SendGeneratedFileWithResult returns the actual attachment name after confirmed delivery.
func (a *Adapter) SendGeneratedFileWithResult(
	ctx context.Context, in *im.IncomingMessage, name string, data []byte, contentType string,
) (string, error) {
	authorize := func(checkCtx context.Context) error {
		if event.CheckCompletionEvidence(checkCtx) != nil {
			return im.ErrScopeDenied
		}
		_, err := a.AuthorizeExecution(checkCtx, nil, in)
		return err
	}
	err := a.sendGeneratedFileCtx(ctx, in, name, data, contentType, authorize)
	if err == nil {
		return name, nil
	}
	if !errors.Is(err, errUnsupportedFileType) || !canZipFallback(name) {
		return "", err
	}
	zipName, zipData, zipErr := zipGeneratedFileWithLimit(name, data, effectiveMaxGeneratedFileBytes(ctx))
	if zipErr != nil {
		return "", a.fileFailure(ctx, in, "zip_failed", nil)
	}
	if err = a.sendGeneratedFileCtx(ctx, in, zipName, zipData, "application/zip", authorize); err != nil {
		return "", err
	}
	return zipName, nil
}

func (a *Adapter) sendGeneratedFile(
	ctx context.Context,
	in *im.IncomingMessage,
	name string,
	data []byte,
	contentType string,
	authorize func() error,
) error {
	return a.sendGeneratedFileCtx(ctx, in, name, data, contentType, func(context.Context) error {
		return authorize()
	})
}

func (a *Adapter) sendGeneratedFileCtx(
	ctx context.Context,
	in *im.IncomingMessage,
	name string,
	data []byte,
	contentType string,
	authorize func(context.Context) error,
) (resultErr error) {
	if in.PrivateOriginalReply() {
		return im.ErrScopeDenied
	}
	prePresignCtx := withNewWriteBoundary(ctx)
	if err := im.CheckPlatformWrite(prePresignCtx); err != nil {
		return a.fileFailure(ctx, in, "scope_denied", err)
	}
	plan := originalPlan(ctx)
	pickup := plan != nil && plan.pickup
	maxBytes := effectiveMaxGeneratedFileBytes(ctx)
	if in == nil || (len(data) == 0 && !pickup) || int64(len(data)) > maxBytes || !validGeneratedFilename(name) {
		return a.fileFailure(ctx, in, "invalid_file", nil)
	}
	if err := octobusiness.ValidateReportAuthority(prePresignCtx); err != nil {
		return a.fileFailure(ctx, in, "report_authority_changed", err)
	}
	if err := octobusiness.ValidateFileDeliveryAuthority(prePresignCtx); err != nil {
		return a.fileFailure(ctx, in, "file_authority_changed", err)
	}
	if err := authorize(prePresignCtx); err != nil {
		return a.fileFailure(ctx, in, "scope_denied", err)
	}
	kind, err := strconv.Atoi(in.Extra["octo_channel_type"])
	if err != nil || (kind != 1 && kind != 2 && kind != 5) {
		return a.fileFailure(ctx, in, "invalid_target", nil)
	}
	target := in.Extra["octo_channel_id"]
	if kind == 1 {
		target = in.UserID
	}
	if _, err = wire.ParseScope(target, byte(kind)); err != nil {
		return a.fileFailure(ctx, in, "invalid_target", nil)
	}

	contentHash := sha256.Sum256(data)
	if pickup {
		digest, e := hex.DecodeString(plan.ref.SHA256)
		if e != nil || len(digest) != len(contentHash) {
			return im.ErrScopeDenied
		}
		copy(contentHash[:], digest)
	}
	identity, _ := json.Marshal(
		[]string{
			strconv.FormatUint(a.tenantID, 10),
			a.channelID,
			strconv.Itoa(kind),
			target,
			in.MessageID,
			name,
			hex.EncodeToString(contentHash[:]),
		},
	)
	fileKeyHash := sha256.Sum256(identity)
	octoState := octoTurnStateFromContext(ctx)
	if octoState != nil && octoState.hasFrozenOriginal {
		// A user message can authorize one direct original. The action key
		// stays fixed across retry; the receipt identity pins the actual release.
		fileKeyHash = sha256.Sum256([]byte("octo.original.v1"))
		identity = append(identity, octoState.frozenOriginal...)
	}
	clientMessageID := uuid.NewSHA1(uuid.NameSpaceOID, identity).String()
	fileKey := hex.EncodeToString(fileKeyHash[:])
	if octoState != nil && octoState.batchObject != "" {
		fileKey = octoState.batchObject
	}
	turn := fileTurn{tenant: a.tenantID, channel: a.channelID, source: in.MessageID}
	journal := a.fileDeliveryStore()
	if journal == nil {
		return a.fileFailure(ctx, in, "journal_unavailable", nil)
	}
	owner := ""
	if octoState != nil {
		owner = octoState.fileDeliveryOwner
	}
	if err := journal.start(ctx, turn, owner); err != nil {
		if errors.Is(err, errFileDeliveryUncertain) || errors.Is(err, errFileDeliveryFenced) {
			return a.fileFailure(ctx, in, "delivery_uncertain", nil)
		}
		return a.fileFailure(ctx, in, "journal_unavailable", nil)
	}
	entry := fileDeliveryEntry{
		FileKey:     fileKey,
		FileName:    name,
		ContentHash: hex.EncodeToString(contentHash[:]),
		ClientMsgNo: clientMessageID,
	}
	alreadySent, err := journal.reserve(ctx, turn, owner, entry)
	if err != nil {
		if errors.Is(err, errFileDeliveryUncertain) || errors.Is(err, errFileDeliveryFenced) {
			return a.fileFailure(ctx, in, "delivery_uncertain", nil)
		}
		return a.fileFailure(ctx, in, "journal_unavailable", nil)
	}
	if alreadySent {
		return nil
	}
	// A detached, bounded write preserves the outcome even if the request's
	// context expired. A failed write leaves the conservative prior state.
	finish := func(state, platformID, code string) error {
		writeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		return journal.finish(writeCtx, turn, owner, fileKey, state, platformID, code)
	}
	phase := "preparing"
	defer func() {
		if resultErr != nil && (phase == "preparing" || phase == "uploading") {
			code := "before_send_failed"
			var failure *fileFailure
			if errors.As(resultErr, &failure) {
				code = failure.code
			}
			state := "failed"
			if phase == "uploading" {
				state = "unknown"
			}
			_ = finish(state, "", code)
		}
	}()

	query := url.Values{
		"filename":    []string{name},
		"fileSize":    []string{strconv.Itoa(len(data))},
		"contentType": []string{generatedFileContentType(name, contentType)},
	}
	var signed filePresign
	var payload map[string]any
	if !pickup {
		err = a.api.request(withForceFresh(prePresignCtx), http.MethodGet, "/v1/bot/upload/presigned?"+query.Encode(), nil, &signed)
		pickup = plan.unsupported(err)
	}
	if pickup {
		pickupCtx := withNewWriteBoundary(ctx)
		if err = authorize(pickupCtx); err != nil {
			return a.fileFailure(ctx, in, "scope_denied", err)
		}
		payload, err = a.originalPickupPayload(ctx, plan, in, fileKey, clientMessageID)
		if err != nil {
			return a.fileFailure(ctx, in, "pickup_unavailable", err)
		}
		if err = journal.markUploading(ctx, turn, owner, fileKey); err != nil {
			return a.fileFailure(ctx, in, "delivery_uncertain", nil)
		}
		phase = "uploading"
	} else {
		if err != nil {
			if errors.Is(err, errUnsupportedFileType) {
				if finishErr := finish("failed", "", "file_type_unsupported"); finishErr != nil {
					phase = "finished"
					return a.fileFailure(ctx, in, "journal_result_unavailable", nil)
				}
				phase = "finished"
				return a.fileFailure(ctx, in, "presign_failed", errUnsupportedFileType)
			}
			return a.fileFailure(ctx, in, "presign_failed", nil)
		}
		if signed.Method != http.MethodPut || signed.MaxFileSize != int64(len(data)) ||
			!validFileURL(signed.UploadURL, true) ||
			!validFileURL(signed.DownloadURL, false) ||
			signed.ContentType == "" ||
			len(signed.ContentType) > 512 ||
			len(signed.ContentDisposition) > 4096 ||
			!validSignedFileHeader(signed.ContentType) ||
			!validSignedFileHeader(signed.ContentDisposition) {
			return a.fileFailure(ctx, in, "presign_invalid", nil)
		}
		// A slow presign request must not allow data to leave after access changes.
		prePutCtx := withNewWriteBoundary(ctx)
		if err := octobusiness.ValidateReportAuthority(prePutCtx); err != nil {
			return a.fileFailure(ctx, in, "report_authority_changed", err)
		}
		if err := octobusiness.ValidateFileDeliveryAuthority(prePutCtx); err != nil {
			return a.fileFailure(ctx, in, "file_authority_changed", err)
		}
		if err = authorize(prePutCtx); err != nil {
			return a.fileFailure(ctx, in, "scope_denied", err)
		}
		if err := im.CheckPlatformWrite(prePutCtx); err != nil {
			return a.fileFailure(ctx, in, "scope_denied", err)
		}
		request, err := http.NewRequestWithContext(ctx, http.MethodPut, signed.UploadURL, bytes.NewReader(data))
		if err != nil {
			return a.fileFailure(ctx, in, "upload_request_invalid", nil)
		}
		request.ContentLength = int64(len(data))
		request.Header.Set("Content-Type", signed.ContentType)
		if signed.ContentDisposition != "" {
			request.Header.Set("Content-Disposition", signed.ContentDisposition)
		}
		// The signed URL carries storage authorization. Never copy the Bot bearer or
		// an API cookie jar onto this separate request, and never follow redirects.
		storageClient := *a.api.http
		storageClient.Jar = nil
		storageClient.Timeout = 5 * time.Minute
		storageClient.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
		// Once a PUT begins, even a timeout can leave bytes in external storage.
		if err = journal.markUploading(ctx, turn, owner, fileKey); err != nil {
			if errors.Is(err, errFileDeliveryFenced) {
				return a.fileFailure(ctx, in, "delivery_uncertain", nil)
			}
			return a.fileFailure(ctx, in, "journal_unavailable", nil)
		}
		phase = "uploading"
		response, err := storageClient.Do(request)
		if err != nil {
			return a.fileFailure(ctx, in, "upload_unavailable", nil)
		}
		defer func() { _ = response.Body.Close() }()
		_, _ = io.Copy(io.Discard, io.LimitReader(response.Body, 64<<10))
		if response.StatusCode < 200 || response.StatusCode >= 300 {
			return a.fileFailure(ctx, in, "upload_http_"+strconv.Itoa(response.StatusCode), nil)
		}
		// Recheck current access and the exact scope used while generating this file
		// before disclosing its CDN reference to the original conversation.
		postPutCtx := withNewWriteBoundary(ctx)
		if err := octobusiness.ValidateReportAuthority(postPutCtx); err != nil {
			return a.fileFailure(ctx, in, "report_authority_changed", err)
		}
		if err := octobusiness.ValidateFileDeliveryAuthority(postPutCtx); err != nil {
			return a.fileFailure(ctx, in, "file_authority_changed", err)
		}
		if err = authorize(postPutCtx); err != nil {
			return a.fileFailure(ctx, in, "scope_denied", err)
		}
		payload = buildOutboundArtifactPayload(in, signed.DownloadURL, name, data)
	}
	var result struct {
		ID json.RawMessage `json:"message_id"`
	}
	// Commit the uncertainty boundary before the external message can be sent.
	if err = journal.markSending(ctx, turn, owner, fileKey); err != nil {
		if errors.Is(err, errFileDeliveryFenced) {
			return a.fileFailure(ctx, in, "delivery_uncertain", nil)
		}
		return a.fileFailure(ctx, in, "journal_unavailable", nil)
	}
	phase = "sending"
	abortBeforeSend := func(code string, cause error) error {
		if err := finish("not_sent", "", code); err != nil {
			return a.fileFailure(ctx, in, "journal_result_unavailable", nil)
		}
		return a.fileFailure(ctx, in, code, cause)
	}
	// The journal write can be slow; recheck authorization after it, too.
	preSendCtx := withNewWriteBoundary(ctx)
	if err := octobusiness.ValidateReportAuthority(preSendCtx); err != nil {
		return abortBeforeSend("report_authority_changed", err)
	}
	if err := octobusiness.ValidateFileDeliveryAuthority(preSendCtx); err != nil {
		return abortBeforeSend("file_authority_changed", err)
	}
	if err = authorize(preSendCtx); err != nil {
		return abortBeforeSend("scope_denied", err)
	}
	if err := im.CheckPlatformWrite(preSendCtx); err != nil {
		return abortBeforeSend("scope_denied", err)
	}
	if pickup {
		current, e := a.originalPickupPayload(ctx, plan, in, fileKey, clientMessageID)
		if e != nil || current["content"] != payload["content"] {
			return abortBeforeSend("pickup_scope_changed", e)
		}
	}
	err = a.api.post(
		ctx,
		"/v1/bot/sendMessage",
		map[string]any{
			"channel_id":    target,
			"channel_type":  kind,
			"client_msg_no": clientMessageID,
			"payload":       payload,
		},
		&result,
	)
	if err != nil {
		_ = finish("unknown", "", "send_failed")
		return a.fileFailure(ctx, in, "send_failed", nil)
	}
	platformID := wire.ReadID(result.ID)
	if platformID == "" {
		_ = finish("unknown", "", "send_not_acknowledged")
		return a.fileFailure(ctx, in, "send_not_acknowledged", nil)
	}
	receiptKind := ""
	if pickup {
		receiptKind = "pickup"
	}
	if err = finish("sent", platformID, receiptKind); err != nil {
		return a.fileFailure(ctx, in, "journal_result_unavailable", nil)
	}
	return nil
}
