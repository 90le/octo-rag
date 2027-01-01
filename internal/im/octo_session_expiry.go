package im

import (
	"context"
	"errors"
	"fmt"
	"math"
	"strings"
	"time"

	"github.com/Tencent/WeKnora/internal/logger"
	"github.com/Tencent/WeKnora/internal/types"
	"gorm.io/gorm"
)

const (
	// OctoSessionIdleTTLKey is the non-secret Octo channel credential key
	// controlling automatic idle session expiry in minutes (0 = disabled).
	OctoSessionIdleTTLKey = "session_idle_ttl_minutes"
	// DefaultOctoSessionIdleTTLMinutes disables automatic idle expiry for
	// backward compatibility.
	DefaultOctoSessionIdleTTLMinutes = 0
	// MinOctoSessionIdleTTLMinutes is the minimum enabled idle expiry (5 min).
	MinOctoSessionIdleTTLMinutes = 5
	// MaxOctoSessionIdleTTLMinutes is the maximum enabled idle expiry (30 days).
	MaxOctoSessionIdleTTLMinutes = 43200
)

var octoIdleExpiryActiveTaskStates = []string{
	octoTaskStateQueued,
	octoTaskStateRunning,
	octoTaskStateWaiting,
	octoTaskStatePaused,
	octoTaskStateStopping,
	octoTaskStateRecoverable,
}

// ReadOctoSessionIdleTTLMinutes parses and validates session_idle_ttl_minutes
// from Octo channel credentials. Omitted, nil, or 0 disables automatic idle
// expiry. Enabled values must be whole numbers in [5, 43200] (5 minutes to 30 days).
func ReadOctoSessionIdleTTLMinutes(config map[string]interface{}) (int, error) {
	if config == nil {
		return DefaultOctoSessionIdleTTLMinutes, nil
	}
	raw, exists := config[OctoSessionIdleTTLKey]
	if !exists || raw == nil {
		return DefaultOctoSessionIdleTTLMinutes, nil
	}
	var mins int
	switch v := raw.(type) {
	case float64:
		if math.IsNaN(v) || math.IsInf(v, 0) || math.Trunc(v) != v {
			return 0, fmt.Errorf("invalid Octo %s", OctoSessionIdleTTLKey)
		}
		mins = int(v)
	case int:
		mins = v
	case int64:
		mins = int(v)
	default:
		return 0, fmt.Errorf("invalid Octo %s", OctoSessionIdleTTLKey)
	}
	if mins == 0 {
		return 0, nil
	}
	if mins < MinOctoSessionIdleTTLMinutes || mins > MaxOctoSessionIdleTTLMinutes {
		return 0, fmt.Errorf(
			"invalid Octo %s: must be 0 or between %d and %d",
			OctoSessionIdleTTLKey,
			MinOctoSessionIdleTTLMinutes,
			MaxOctoSessionIdleTTLMinutes,
		)
	}
	return mins, nil
}

// OctoSessionIdleTTL returns the configured idle expiry duration, or 0 when
// disabled or invalid.
func OctoSessionIdleTTL(config map[string]interface{}) time.Duration {
	mins, err := ReadOctoSessionIdleTTLMinutes(config)
	if err != nil || mins <= 0 {
		return 0
	}
	return time.Duration(mins) * time.Minute
}

func octoSessionIdleTTLFromCredentials(raw Credentials) time.Duration {
	config, err := ParseCredentials(raw)
	if err != nil {
		return 0
	}
	return OctoSessionIdleTTL(config)
}

// octoMessageSkipsIdleExpiry reports whether msg is a control command, task
// action, confirmation, wait control, or explicit file retrieval/resend request
// that must remain bound to the existing session instead of triggering lazy
// idle expiry rotation.
func octoMessageSkipsIdleExpiry(msg *IncomingMessage) bool {
	if msg == nil {
		return true
	}
	if msg.octoOutputCommand != "" {
		return true
	}
	if msg.Extra != nil && msg.Extra["octo_progress_control"] == "true" {
		return true
	}
	if parseOctoTeamCommand(msg).action != "" {
		return true
	}
	if resendCommand(msg) != "" {
		return true
	}
	if spokenOriginal(msg).requested {
		return true
	}
	if ProductWaitChoice(msg) != "" {
		return true
	}
	cmdText := octoIdleExpiryCommandText(msg)
	if cmdText == "" {
		return false
	}
	if LooksLikeCommand(cmdText) {
		return true
	}
	if _, ok := nativeTaskCommand(cmdText, true); ok {
		return true
	}
	if nativeFileCommand(cmdText) != "" {
		return true
	}
	if ParseOctoConfirmation(cmdText).OK {
		return true
	}
	return false
}

func octoIdleExpiryCommandText(msg *IncomingMessage) string {
	if msg == nil || isVoiceTranscribed(msg) || msg.FileKey != "" {
		return ""
	}
	if msg.MessageType == MessageTypeText {
		return slashCommandText(&IMChannel{Platform: string(platformOcto)}, msg)
	}
	if msg.MessageType != "" {
		return ""
	}
	// Support synthetic direct unit tests that omit MessageType on plain text messages.
	if msg.Extra != nil && msg.Extra["octo_addressed"] == "true" {
		if body, ok := msg.Extra["octo_command_text"]; ok &&
			(msg.Content == body || (strings.HasPrefix(msg.Content, "@") && strings.HasSuffix(strings.TrimSpace(msg.Content), body))) {
			return body
		}
	}
	if msg.ChatType == ChatTypeDirect {
		return msg.Content
	}
	return ""
}

func isMessagesTableMissing(err error) bool {
	if err == nil {
		return false
	}
	text := strings.ToLower(err.Error())
	table := strings.Contains(text, "messages")
	missing := strings.Contains(text, "no such table") || strings.Contains(text, "does not exist") ||
		strings.Contains(text, "undefined table") || strings.Contains(text, "42p01")
	return table && missing
}

func (s *Service) hasInflightForSession(sessionID string) bool {
	if s == nil || sessionID == "" {
		return false
	}
	found := false
	s.inflight.Range(func(_, value any) bool {
		if entry, ok := value.(*inflightEntry); ok && entry != nil && entry.sessionID == sessionID {
			found = true
			return false
		}
		return true
	})
	return found
}

// hasActiveOctoSessionWork reports whether the mapped session currently has an
// active task, turn lock, quarantine drain, or in-flight request. On unexpected
// storage/Redis errors it conservatively returns true so idle expiry never
// disrupts active work or escalates into ErrScopeDenied.
func (s *Service) hasActiveOctoSessionWork(
	ctx context.Context, tx *gorm.DB, tenantID uint64, channelID, sessionID string,
) bool {
	if s == nil || sessionID == "" {
		return false
	}
	key := imTurnKey(&types.Session{ID: sessionID, TenantID: tenantID})
	if s.localTurnLocks.isBusy(key) {
		return true
	}
	if quarantined, err := s.isSessionQuarantined(ctx, key); err != nil {
		logger.Warnf(ctx, "[IM] Skipping idle expiry check: failed to verify session quarantine: %v", err)
		return true
	} else if quarantined {
		return true
	}
	if s.redis != nil {
		exists, err := s.redis.Exists(ctx, key).Result()
		if err != nil {
			logger.Warnf(ctx, "[IM] Skipping idle expiry check: failed to verify Redis turn lock: %v", err)
			return true
		}
		if exists > 0 {
			return true
		}
	}
	if s.hasInflightForSession(sessionID) {
		return true
	}
	if tx == nil {
		return false
	}
	var activeCount int64
	err := tx.Model(&OctoTaskRef{}).
		Where("tenant_id = ? AND channel_id = ? AND session_id = ? AND state IN ?",
			tenantID, channelID, sessionID, octoIdleExpiryActiveTaskStates).
		Count(&activeCount).Error
	if err != nil {
		if isOctoTaskStorageMissing(err) {
			return false
		}
		logger.Warnf(ctx, "[IM] Skipping idle expiry check: failed to query active Octo tasks: %v", err)
		return true
	}
	return activeCount > 0
}

// octoSessionLastActiveAt returns the last active timestamp for a mapped Octo
// session, preferring the newest non-deleted message's created_at and falling
// back to ChannelSession.UpdatedAt / CreatedAt when no messages exist.
func octoSessionLastActiveAt(ctx context.Context, tx *gorm.DB, mapping *ChannelSession) (time.Time, bool) {
	if mapping == nil {
		return time.Time{}, false
	}
	if tx != nil && mapping.SessionID != "" {
		var latest struct {
			CreatedAt time.Time
		}
		err := tx.Table("messages").
			Select("created_at").
			Where("session_id = ? AND deleted_at IS NULL", mapping.SessionID).
			Order("created_at DESC").
			Limit(1).
			Take(&latest).Error
		if err == nil && !latest.CreatedAt.IsZero() {
			return latest.CreatedAt.UTC(), true
		}
		if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) && !isMessagesTableMissing(err) {
			logger.Warnf(ctx, "[IM] Skipping idle expiry check: failed to query latest message timestamp: %v", err)
			return time.Time{}, false
		}
	}
	if !mapping.UpdatedAt.IsZero() {
		return mapping.UpdatedAt.UTC(), true
	}
	if !mapping.CreatedAt.IsZero() {
		return mapping.CreatedAt.UTC(), true
	}
	return time.Time{}, false
}

// isOctoMappingIdleExpired checks whether an existing Octo ChannelSession has
// exceeded idleTTL and is safe to lazily rotate on this incoming message.
func (s *Service) isOctoMappingIdleExpired(
	ctx context.Context,
	tx *gorm.DB,
	msg *IncomingMessage,
	tenantID uint64,
	channelID string,
	mapping *ChannelSession,
	idleTTL time.Duration,
) bool {
	if s == nil || mapping == nil || idleTTL <= 0 || octoMessageSkipsIdleExpiry(msg) {
		return false
	}
	if s.hasActiveOctoSessionWork(ctx, tx, tenantID, channelID, mapping.SessionID) {
		return false
	}
	lastActive, ok := octoSessionLastActiveAt(ctx, tx, mapping)
	if !ok || lastActive.IsZero() {
		return false
	}
	now := s.octoTaskNow()
	return now.Sub(lastActive) >= idleTTL
}

// formatOctoSessionIdleNotice returns a minimal, single-line Markdown quote
// notice shown above the first reply after automatic idle session rotation.
func formatOctoSessionIdleNotice(locale string, idleTTL time.Duration) string {
	minutes := int(idleTTL / time.Minute)
	if minutes <= 0 {
		return ""
	}
	norm := types.NormalizeSupportedLocale(locale)
	switch norm {
	case "zh-TW":
		return fmt.Sprintf("> 距上次對話已超過 %s，已自動開啟新對話。", formatOctoIdleDurationText(norm, minutes))
	case "en-US":
		return fmt.Sprintf("> More than %s since the last message; started a new conversation automatically.", formatOctoIdleDurationText(norm, minutes))
	default:
		return fmt.Sprintf("> 距上次对话已超过 %s，已自动开启新会话。", formatOctoIdleDurationText("zh-CN", minutes))
	}
}

func formatOctoIdleDurationText(locale string, minutes int) string {
	const (
		minutesPerHour = 60
		minutesPerDay  = 1440
	)
	switch {
	case minutes%minutesPerDay == 0:
		days := minutes / minutesPerDay
		switch locale {
		case "en-US":
			if days == 1 {
				return "1 day"
			}
			return fmt.Sprintf("%d days", days)
		default:
			return fmt.Sprintf("%d 天", days)
		}
	case minutes%minutesPerHour == 0:
		hours := minutes / minutesPerHour
		switch locale {
		case "zh-TW":
			return fmt.Sprintf("%d 小時", hours)
		case "en-US":
			if hours == 1 {
				return "1 hour"
			}
			return fmt.Sprintf("%d hours", hours)
		default:
			return fmt.Sprintf("%d 小时", hours)
		}
	default:
		switch locale {
		case "zh-TW":
			return fmt.Sprintf("%d 分鐘", minutes)
		case "en-US":
			if minutes == 1 {
				return "1 minute"
			}
			return fmt.Sprintf("%d minutes", minutes)
		default:
			return fmt.Sprintf("%d 分钟", minutes)
		}
	}
}

// prependOctoSessionIdleNotice prepends notice before a normal non-empty reply,
// leaving empty replies and NO_REPLY untouched.
func prependOctoSessionIdleNotice(content, notice string) string {
	trimmedNotice := strings.TrimSpace(notice)
	trimmedContent := strings.TrimSpace(content)
	if trimmedNotice == "" || trimmedContent == "" || trimmedContent == "NO_REPLY" {
		return content
	}
	if strings.HasPrefix(trimmedContent, trimmedNotice) {
		return content
	}
	return trimmedNotice + "\n\n" + content
}
