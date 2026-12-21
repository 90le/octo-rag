package service

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/utils"
	"github.com/redis/go-redis/v9"
)

const (
	embedSessionTokenPrefix = "ems_"
	embedSessionRedisPrefix = "embed:session:v2:"
	embedSessionTTL         = 30 * time.Minute
)

var (
	// ErrEmbedSessionUnavailable is returned when Redis-backed embed session tokens cannot be issued or resolved.
	ErrEmbedSessionUnavailable = errors.New("embed session tokens unavailable")
	// ErrEmbedVisitorInvalid is returned when a host-supplied visitor_id fails validation.
	ErrEmbedVisitorInvalid = errors.New("invalid embed visitor id")
)

func generateEmbedSessionToken() (string, error) {
	buf := make([]byte, embedTokenBytes)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return embedSessionTokenPrefix + base64.RawURLEncoding.EncodeToString(buf), nil
}

// Never store bearer tokens in Redis. Authenticate the exact record and its
// lookup key so copying or editing a grant cannot grant another identity.
type cachedEmbedGrant struct {
	types.EmbedSessionGrant
	ExpiresAt int64 `json:"expires_at"`
}

func embedGrantKey(token string) string {
	digest := sha256.Sum256([]byte(token))
	return embedSessionRedisPrefix + base64.RawURLEncoding.EncodeToString(digest[:])
}

func embedGrantMAC(secret []byte, key, record string) []byte {
	mac := hmac.New(sha256.New, secret)
	mac.Write([]byte("embed-grant:v2\x00" + key + "\x00" + record))
	return mac.Sum(nil)
}

// IssueSessionToken mints a short-lived session token bound to channelID and,
// when non-empty, to a host-authenticated visitorID.
func (s *embedChannelService) IssueSessionToken(
	ctx context.Context, channelID, visitorID string,
) (string, int, error) {
	if s.redis == nil {
		return "", 0, ErrEmbedSessionUnavailable
	}
	channelID = strings.TrimSpace(channelID)
	if channelID == "" {
		return "", 0, ErrEmbedTokenInvalid
	}
	visitorID = strings.TrimSpace(visitorID)
	if visitorID != "" {
		if err := types.ValidateEmbedVisitorID(visitorID); err != nil {
			return "", 0, fmt.Errorf("%w: %v", ErrEmbedVisitorInvalid, err)
		}
	}
	token, err := generateEmbedSessionToken()
	if err != nil {
		return "", 0, err
	}
	secret := utils.SystemHMACKey()
	if len(secret) == 0 {
		return "", 0, ErrEmbedSessionUnavailable
	}
	record, err := json.Marshal(cachedEmbedGrant{
		EmbedSessionGrant: types.EmbedSessionGrant{ChannelID: channelID, VisitorID: visitorID},
		ExpiresAt:         time.Now().Add(embedSessionTTL).Unix(),
	})
	if err != nil {
		return "", 0, err
	}
	key := embedGrantKey(token)
	tag := base64.RawURLEncoding.EncodeToString(embedGrantMAC(secret, key, string(record)))
	payload := tag + "." + string(record)
	if err := s.redis.Set(ctx, key, payload, embedSessionTTL).Err(); err != nil {
		return "", 0, err
	}
	return token, int(embedSessionTTL.Seconds()), nil
}

// ResolveSessionToken rejects unsigned legacy grants. On upgrade, clients
// must exchange their credentials again. Redis TTL is only a cleanup mechanism.
func (s *embedChannelService) ResolveSessionToken(
	ctx context.Context, token string,
) (*types.EmbedSessionGrant, error) {
	token = strings.TrimSpace(token)
	if !strings.HasPrefix(token, embedSessionTokenPrefix) {
		return nil, ErrEmbedTokenInvalid
	}
	if s.redis == nil {
		return nil, ErrEmbedSessionUnavailable
	}
	secret := utils.SystemHMACKey()
	if len(secret) == 0 {
		return nil, ErrEmbedSessionUnavailable
	}
	key := embedGrantKey(token)
	raw, err := s.redis.Get(ctx, key).Result()
	if err == redis.Nil {
		return nil, ErrEmbedTokenInvalid
	}
	if err != nil {
		return nil, err
	}
	tag, record, ok := strings.Cut(raw, ".")
	if !ok {
		return nil, ErrEmbedTokenInvalid
	}
	sig, err := base64.RawURLEncoding.DecodeString(tag)
	if err != nil || !hmac.Equal(sig, embedGrantMAC(secret, key, record)) {
		return nil, ErrEmbedTokenInvalid
	}
	var grant cachedEmbedGrant
	if err := json.Unmarshal([]byte(record), &grant); err != nil ||
		grant.ChannelID == "" || grant.ExpiresAt <= time.Now().Unix() {
		return nil, ErrEmbedTokenInvalid
	}
	return &grant.EmbedSessionGrant, nil
}

// LookupEnabledChannel loads an embed channel and verifies it is enabled.
func (s *embedChannelService) LookupEnabledChannel(ctx context.Context, channelID string) (*types.EmbedChannel, error) {
	channelID = strings.TrimSpace(channelID)
	if channelID == "" {
		return nil, ErrEmbedTokenInvalid
	}
	ch, err := s.repo.GetByID(ctx, channelID)
	if err != nil {
		return nil, err
	}
	if ch == nil {
		return nil, ErrEmbedTokenInvalid
	}
	if !ch.Enabled {
		return nil, ErrEmbedChannelDisabled
	}
	return ch, nil
}

// IsEmbedSessionToken reports whether token is a session token (ems_ prefix).
func IsEmbedSessionToken(token string) bool {
	return strings.HasPrefix(strings.TrimSpace(token), embedSessionTokenPrefix)
}

// SignEmbedSessionHandle binds a chat session id to its embed channel with an
// HMAC keyed by a server-only deployment secret. The handle is handed
// to the widget at session-creation time and must be presented on every history
// load / chat call. Because the session id travels in the request path (and can
// land in access logs), this signature — sent in a header, never logged — is the
// real authorization secret: a leaked session id is useless without it. Rotating
// the channel token invalidates outstanding handles, which is acceptable.
func SignEmbedSessionHandle(ch *types.EmbedChannel, sessionID string) string {
	if ch == nil || strings.TrimSpace(sessionID) == "" {
		return ""
	}
	key := utils.SystemHMACKey()
	if len(key) == 0 {
		return ""
	}
	mac := hmac.New(sha256.New, key)
	mac.Write([]byte("embed-session:v2|" + ch.PublishToken + "|" + ch.ID + "|" + sessionID))
	return base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}

// VerifyEmbedSessionHandle reports whether sig is a valid handle for sessionID
// on channel ch, using a constant-time comparison.
func VerifyEmbedSessionHandle(ch *types.EmbedChannel, sessionID, sig string) bool {
	sig = strings.TrimSpace(sig)
	if sig == "" {
		return false
	}
	expected := SignEmbedSessionHandle(ch, sessionID)
	if expected == "" {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(expected), []byte(sig)) == 1
}

// SignEmbedSessionHandleForVisitor binds a chat session handle to its embed
// channel and, when non-empty, to a host-authenticated visitor ID. Passing an
// empty visitorID delegates to SignEmbedSessionHandle (v2 anonymous format).
func SignEmbedSessionHandleForVisitor(ch *types.EmbedChannel, sessionID, visitorID string) string {
	visitorID = strings.TrimSpace(visitorID)
	if visitorID == "" {
		return SignEmbedSessionHandle(ch, sessionID)
	}
	if ch == nil || strings.TrimSpace(sessionID) == "" {
		return ""
	}
	key := utils.SystemHMACKey()
	if len(key) == 0 {
		return ""
	}
	mac := hmac.New(sha256.New, key)
	// Control characters are rejected by ValidateEmbedVisitorID, so NUL bytes
	// form an unambiguous separator across arbitrary visitor IDs.
	mac.Write([]byte("embed-session:v3\x00" + ch.PublishToken + "\x00" +
		ch.ID + "\x00" + visitorID + "\x00" + sessionID))
	return base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}

// VerifyEmbedSessionHandleForVisitor verifies a visitor-bound session handle
// (or an anonymous v2 handle when visitorID is empty) in constant time.
func VerifyEmbedSessionHandleForVisitor(ch *types.EmbedChannel, sessionID, visitorID, sig string) bool {
	visitorID = strings.TrimSpace(visitorID)
	if visitorID == "" {
		return VerifyEmbedSessionHandle(ch, sessionID, sig)
	}
	sig = strings.TrimSpace(sig)
	if sig == "" {
		return false
	}
	expected := SignEmbedSessionHandleForVisitor(ch, sessionID, visitorID)
	if expected == "" {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(expected), []byte(sig)) == 1
}

// A cursor is only a sort position, never a session handle. Bind it to
// the authenticated owner and channel generation without including either
// visitor identifiers or reusable credentials in the query string.
func embedSessionCursorMAC(ch *types.EmbedChannel, ownerID, payload string) ([]byte, error) {
	key := utils.SystemHMACKey()
	if len(key) == 0 || ch == nil || ch.TenantID == 0 || ch.ID == "" || ownerID == "" {
		return nil, errors.New("embed session cursor unavailable")
	}
	mac := hmac.New(sha256.New, key)
	if err := json.NewEncoder(mac).Encode([]string{"embed-cursor:v1", fmt.Sprint(ch.TenantID), ch.ID, ch.PublishToken, ownerID, payload}); err != nil {
		return nil, err
	}
	return mac.Sum(nil), nil
}

// SignEmbedSessionCursor signs the last returned row, never the look-ahead row.
func SignEmbedSessionCursor(ch *types.EmbedChannel, ownerID string, row *types.EmbedVisitorSessionItem) (string, error) {
	if row == nil || row.ID == "" || row.UpdatedAt.IsZero() {
		return "", errors.New("missing session cursor boundary")
	}
	raw, err := json.Marshal(types.EmbedSessionCursor{ID: row.ID, UpdatedAt: row.UpdatedAt, SQLiteTime: row.SQLiteTime})
	if err != nil {
		return "", err
	}
	payload := base64.RawURLEncoding.EncodeToString(raw)
	signature, err := embedSessionCursorMAC(ch, ownerID, payload)
	if err != nil {
		return "", err
	}
	return payload + "." + base64.RawURLEncoding.EncodeToString(signature), nil
}

// ParseEmbedSessionCursor verifies the token before parsing the page boundary.
func ParseEmbedSessionCursor(ch *types.EmbedChannel, ownerID, raw string) (types.EmbedSessionCursor, bool) {
	var cursor types.EmbedSessionCursor
	if len(raw) > 768 {
		return cursor, false
	}
	payload, provided, ok := strings.Cut(raw, ".")
	if !ok || payload == "" || provided == "" {
		return cursor, false
	}
	mac, err := embedSessionCursorMAC(ch, ownerID, payload)
	if err != nil || !hmac.Equal([]byte(provided), []byte(base64.RawURLEncoding.EncodeToString(mac))) {
		return cursor, false
	}
	decoded, err := base64.RawURLEncoding.DecodeString(payload)
	if err != nil || json.Unmarshal(decoded, &cursor) != nil || cursor.ID == "" || cursor.UpdatedAt.IsZero() {
		return types.EmbedSessionCursor{}, false
	}
	return cursor, true
}

// IssuePreviewSession mints a short-lived session token for management UI preview.
func (s *embedChannelService) IssuePreviewSession(
	ctx context.Context, tenantID uint64, channelID string,
) (string, int, error) {
	ch, err := s.getOwned(ctx, tenantID, channelID)
	if err != nil {
		return "", 0, err
	}
	if !ch.Enabled {
		return "", 0, ErrEmbedChannelDisabled
	}
	return s.IssueSessionToken(ctx, ch.ID, "")
}
