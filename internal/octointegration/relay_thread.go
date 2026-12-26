package octointegration

import (
	"context"
	"errors"
	"strconv"
	"time"

	"github.com/Tencent/WeKnora/internal/im/octo/wire"
	"gorm.io/gorm"
)

var (
	// ErrRelayTopicClosed requests a fresh server-issued generation. Do not
	// overwrite the previous binding or silently transfer its conversation.
	ErrRelayTopicClosed = errors.New("relay topic requires a new generation")
	// ErrRelayInFlight also covers duplicate inputs and uncertain deliveries.
	ErrRelayInFlight = errors.New("relay question already registered or pending")
)

// RelayThreadStatus is read from the platform, never from user or model text.
type RelayThreadStatus struct {
	GroupID   string
	SubareaID string
	Writable  bool
	Archived  bool
}

// RelayThreadAuthority is optional. A source check must include current
// delegation, exact origin, destination trust group, bot and audience grants.
// ResolveRelayThread must never send a question. For an empty currentID it
// must get or create idempotently using key, including across process restarts.
// Otherwise inspect the existing thread without replacing or deleting it.
type RelayThreadAuthority interface {
	RelayAuthority
	CheckRelayOrigin(context.Context, RelayTarget, RelayOrigin) error
	ResolveRelayThread(ctx context.Context, target RelayTarget, key, currentID string) (RelayThreadStatus, error)
}

// OpenRelayTurn reserves a single in-flight question on a verified child of
// the dedicated destination group. The caller supplies a trusted generation.
// The returned child is not itself permission to send. Advance must claim the
// send and recheck authorization at the boundary.
func (s *RelayStore) OpenRelayTurn(ctx context.Context, tenant uint64, targetID string, revision int64, origin RelayOrigin,
	original string, deadline time.Time,
) (RelayTurn, string, error) {
	return s.openRelayTurn(ctx, tenant, targetID, revision, origin, original, deadline, 0)
}

// OpenRelayTurnWithWait reserves one turn whose reply wait starts only after
// the trusted confirmation timestamp. hardDeadline zero means no root deadline.
func (s *RelayStore) OpenRelayTurnWithWait(ctx context.Context, tenant uint64, targetID string, revision int64, origin RelayOrigin,
	original string, hardDeadline time.Time, wait time.Duration,
) (RelayTurn, string, error) {
	return s.openRelayTurn(ctx, tenant, targetID, revision, origin, original, hardDeadline, wait)
}

func (s *RelayStore) openRelayTurn(ctx context.Context, tenant uint64, targetID string, revision int64, origin RelayOrigin,
	original string, deadline time.Time, wait time.Duration,
) (RelayTurn, string, error) {
	auth, ok := s.auth.(RelayThreadAuthority)
	if !ok {
		return RelayTurn{}, "", ErrRelayDenied
	}
	if tenant == 0 || !validID(targetID) || revision <= 0 || !validID(original) || !validID(origin.ChannelID) ||
		!validID(origin.ScopeID) || !validID(origin.UserID) || !validID(origin.SessionID) || origin.Generation <= 0 ||
		(!deadline.IsZero() && deadline.Unix() <= time.Now().Unix()) || (deadline.IsZero() && wait <= 0) {
		return RelayTurn{}, "", ErrInvalid
	}
	t, err := s.Target(ctx, tenant, targetID)
	if err != nil {
		return RelayTurn{}, "", err
	}
	if !t.Enabled || t.Revision != revision {
		return RelayTurn{}, "", ErrRelayDenied
	}
	db := s.db.WithContext(ctx)
	if _, err := connectionRevisionMatches(db, t); err != nil {
		if errors.Is(err, ErrRelayRevoked) {
			return RelayTurn{}, "", ErrRelayDenied
		}
		return RelayTurn{}, "", err
	}
	if err = auth.CheckRelayOrigin(ctx, t, origin); err != nil {
		if errors.Is(err, ErrRelayRevoked) {
			if stopErr := s.setRelayEnabled(ctx, tenant, t.ID, revision, false, true); stopErr != nil {
				return RelayTurn{}, "", stopErr
			}
		}
		return RelayTurn{}, "", err
	}
	child, err := existingRelayChild(db, t, origin, original)
	if err != nil {
		return RelayTurn{}, "", err
	}
	key := relayDigest(strconv.FormatUint(tenant, 10), targetID, strconv.FormatInt(revision, 10), origin.ChannelID, origin.ScopeID, origin.SessionID, origin.UserID, strconv.FormatInt(origin.Generation, 10))
	status, err := auth.ResolveRelayThread(ctx, t, key, child)
	if err != nil {
		return RelayTurn{}, "", err
	}
	if status.GroupID != t.GroupID || !wire.DecimalID(status.SubareaID) || (child != "" && child != status.SubareaID) {
		return RelayTurn{}, "", ErrRelayDenied
	}
	if !status.Writable {
		if child != "" && status.Archived {
			return RelayTurn{}, "", ErrRelayTopicClosed
		}
		return RelayTurn{}, "", ErrRelayDenied
	}
	turn, err := s.beginTurn(ctx, tenant, targetID, revision, origin, status.SubareaID, original, deadline, wait)
	if err != nil {
		return RelayTurn{}, "", err
	}
	return turn, status.SubareaID, nil
}

// Preflight avoids a platform operation for a replay. The unique constraints
// in BeginTurn remain authoritative when multiple callers race this check.
func existingRelayChild(db *gorm.DB, t RelayTarget, o RelayOrigin, original string) (string, error) {
	key := relayDigest(t.ID, o.ChannelID, o.ScopeID, o.UserID, original)
	var count int64
	if err := db.Model(&RelayTurn{}).Where("tenant_id = ? AND request_key = ?", t.TenantID, key).Count(&count).Error; err != nil {
		return "", err
	}
	if count > 0 {
		return "", ErrRelayInFlight
	}

	var thread relayThread
	err := db.Where("tenant_id = ? AND target_id = ? AND target_revision = ?", t.TenantID, t.ID, t.Revision).
		Where("channel_id = ? AND scope_id = ? AND session_id = ? AND user_id = ?", o.ChannelID, o.ScopeID, o.SessionID, o.UserID).
		Order("generation DESC").Take(&thread).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	if thread.GroupID != t.GroupID {
		return "", ErrRelayDenied
	}
	if thread.Generation > o.Generation {
		return "", ErrRelayTopicClosed
	}
	if thread.Generation < o.Generation {
		return "", nil
	}
	// An already-issued cancelled question may still receive a late answer.
	// Leave that child quarantined, even if the active-turn index was released.
	var unfinished RelayTurn
	err = db.Where("tenant_id = ? AND thread_id = ? AND state <> ?", t.TenantID, thread.ID, "delivered").
		Where("state <> ? OR question_id <> ''", "cancelled").Order("CASE WHEN state = 'cancelled' THEN 1 ELSE 0 END").Take(&unfinished).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return thread.SubareaID, nil
	}
	if err != nil {
		return "", err
	}
	if unfinished.State == "cancelled" {
		return "", ErrRelayTopicClosed
	}
	return "", ErrRelayInFlight
}
