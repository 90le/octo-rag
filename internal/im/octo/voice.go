package octo

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"unicode/utf8"

	"github.com/Tencent/WeKnora/internal/im"
	"github.com/Tencent/WeKnora/internal/octointegration"
)

const (
	maxVoiceAudioBytes      = 20 << 20 // 20 MiB
	maxVoiceTranscriptRunes = 4096
	maxVoiceContextRunes    = 10000
)

// Sentinel errors returned by Octo Bot voice API wrappers.
var (
	// ErrVoiceUserBotOnly reports that an App Bot attempted to call a User Bot-only voice endpoint.
	ErrVoiceUserBotOnly = errors.New("voice API requires User Bot credentials")
	// ErrVoiceDisabled reports that voice transcription is not enabled for the current execution scope.
	ErrVoiceDisabled = errors.New("voice transcription is disabled")
	// ErrVoiceAudioTooLarge reports that an audio payload exceeds the 20 MiB limit.
	ErrVoiceAudioTooLarge = errors.New("voice audio exceeds 20 MiB limit")
	// ErrVoiceContextDenied reports that voice context access was requested outside a verified owner DM.
	ErrVoiceContextDenied = errors.New("voice context requires verified owner DM")
	// ErrVoiceContextTooLong reports that voice context text exceeds 10,000 runes.
	ErrVoiceContextTooLong = errors.New("voice context exceeds 10000 runes")
	// ErrVoiceEmptyTranscript reports that transcription succeeded with no usable text.
	ErrVoiceEmptyTranscript = errors.New("voice transcription returned empty text")
)

var _ im.VoiceTranscriber = (*Adapter)(nil)

// VoiceTranscribeResult holds the bounded text payload returned by POST /v1/bot/voice/transcribe.
type VoiceTranscribeResult struct {
	Text     string `json:"text"`
	Language string `json:"language,omitempty"`
	Duration int    `json:"duration,omitempty"`
}

func isUserBotToken(token string) bool {
	return strings.HasPrefix(token, "bf_") && !strings.ContainsAny(token, " \r\n\t") && len(token) <= 512
}

// TranscribeVoice invokes POST /v1/bot/voice/transcribe for an admitted User Bot
// message after verifying live authorization, the 20 MiB audio cap, and the
// trusted CDN allowlist. App Bots are always denied.
func (a *Adapter) TranscribeVoice(
	ctx context.Context,
	msg *im.IncomingMessage,
	audioURL string,
	audioSize int64,
) (string, error) {
	if a == nil || a.api == nil || !isUserBotToken(a.api.token) {
		return "", ErrVoiceUserBotOnly
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	scope, err := a.AuthorizeExecution(ctx, nil, msg)
	if err != nil {
		return "", err
	}
	if scope == nil || !scope.AllowVoiceTranscription {
		return "", ErrVoiceDisabled
	}
	if audioSize < 0 || audioSize > maxVoiceAudioBytes {
		return "", ErrVoiceAudioTooLarge
	}
	resolved, err := resolveOctoCDNURL(audioURL)
	if err != nil || len(resolved) > 2048 || !validFileURL(resolved, false) {
		return "", errors.New("untrusted voice audio CDN URL")
	}
	body := map[string]any{
		"audio_url": resolved,
	}
	if audioSize > 0 {
		body["size"] = audioSize
	}
	var result VoiceTranscribeResult
	if err := a.api.post(ctx, "/v1/bot/voice/transcribe", body, &result); err != nil {
		return "", err
	}
	text := strings.TrimSpace(result.Text)
	if text == "" {
		return "", ErrVoiceEmptyTranscript
	}
	if runes := []rune(text); len(runes) > maxVoiceTranscriptRunes {
		text = string(runes[:maxVoiceTranscriptRunes])
	}
	return text, nil
}

func (a *Adapter) verifiedOwnerUID(ctx context.Context, accountID string) string {
	if a == nil {
		return ""
	}
	if a.db != nil && a.tenantID != 0 && accountID != "" {
		var conn octointegration.Connection
		if err := a.db.WithContext(ctx).
			Where("tenant_id = ? AND account_id = ?", a.tenantID, accountID).
			First(&conn).Error; err != nil {
			return ""
		}
		return conn.VerifiedOwnerUID(a.uid)
	}
	return a.verifiedOwner
}

func (a *Adapter) authorizeOwnerDMVoiceContext(ctx context.Context, msg *im.IncomingMessage) error {
	if a == nil || a.api == nil || !isUserBotToken(a.api.token) {
		return ErrVoiceUserBotOnly
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if msg == nil || msg.Platform != Platform || msg.ChatType != im.ChatTypeDirect || msg.ChatID != "" {
		return ErrVoiceContextDenied
	}
	if msg.UserID == "" || msg.UserID == a.uid || strings.HasSuffix(msg.UserID, "_bot") {
		return ErrVoiceContextDenied
	}
	scope, err := a.AuthorizeExecution(ctx, nil, msg)
	if err != nil {
		return err
	}
	if scope == nil || scope.ScopeID != "dm:"+msg.UserID {
		return ErrVoiceContextDenied
	}
	if !scope.AllowVoiceTranscription {
		return ErrVoiceDisabled
	}
	ownerUID := a.verifiedOwnerUID(ctx, scope.AccountID)
	if ownerUID == "" || msg.UserID != ownerUID {
		return ErrVoiceContextDenied
	}
	return nil
}

// GetVoiceContext reads the owner's voice recognition context via
// GET /v1/bot/voice/context. Strictly limited to verified owner DM, human
// principal, and User Bot credentials.
func (a *Adapter) GetVoiceContext(ctx context.Context, msg *im.IncomingMessage) (string, error) {
	if err := a.authorizeOwnerDMVoiceContext(ctx, msg); err != nil {
		return "", err
	}
	var result struct {
		Content string `json:"content"`
	}
	if err := a.api.request(ctx, http.MethodGet, "/v1/bot/voice/context", nil, &result); err != nil {
		return "", err
	}
	if runes := []rune(result.Content); len(runes) > maxVoiceContextRunes {
		return string(runes[:maxVoiceContextRunes]), nil
	}
	return result.Content, nil
}

// PutVoiceContext updates the owner's voice recognition context via
// PUT /v1/bot/voice/context. Enforces verified owner DM, human principal,
// User Bot credentials, valid UTF-8, and the 10,000-rune ceiling.
func (a *Adapter) PutVoiceContext(ctx context.Context, msg *im.IncomingMessage, content string) error {
	if err := a.authorizeOwnerDMVoiceContext(ctx, msg); err != nil {
		return err
	}
	if !utf8.ValidString(content) || utf8.RuneCountInString(content) > maxVoiceContextRunes {
		return ErrVoiceContextTooLong
	}
	return a.api.request(ctx, http.MethodPut, "/v1/bot/voice/context", map[string]any{"content": content}, nil)
}

// DeleteVoiceContext clears the owner's voice recognition context via
// DELETE /v1/bot/voice/context. Strictly limited to verified owner DM, human
// principal, and User Bot credentials.
func (a *Adapter) DeleteVoiceContext(ctx context.Context, msg *im.IncomingMessage) error {
	if err := a.authorizeOwnerDMVoiceContext(ctx, msg); err != nil {
		return err
	}
	return a.api.request(ctx, http.MethodDelete, "/v1/bot/voice/context", nil, nil)
}
