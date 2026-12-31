package octointegration

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/google/uuid"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// ErrRelayDenied includes expired configurations and absent relay capabilities.
var ErrRelayDenied = errors.New("relay disabled or unavailable")

// ErrRelayRevoked is reserved for confirmed loss of delegation, not network errors.
var ErrRelayRevoked = errors.New("relay delegation revoked")

// RelayTarget is an immutable destination. Publishing a new destination requires
// a new disabled registration. The caller never passes credentials.
type RelayTarget struct {
	TenantID           uint64
	ID                 string
	AccountID          string
	GroupID            string
	BotUID             string
	ConnectionRevision string
	Enabled            bool
	Revision           int64
}

// TableName maps the destination to the versioned relay schema.
func (RelayTarget) TableName() string { return "octo_relay_targets" }

// RelayOrigin is supplied by the authenticated channel. ScopeID is the exact
// group, child scope or DM, never the scope inherited for knowledge retrieval.
type RelayOrigin struct {
	ChannelID  string
	ScopeID    string
	SessionID  string
	UserID     string
	Generation int64
}

type relayThread struct {
	TenantID       uint64
	ID             string
	TargetID       string
	TargetRevision int64
	RelayOrigin
	GroupID   string
	SubareaID string
}

func (relayThread) TableName() string { return "octo_relay_threads" }

// RelayTurn persists references only. Asking and delivering are claimed before
// external I/O; recovering a claim must not resend an unacknowledged operation.
type RelayTurn struct {
	TenantID   uint64
	ID         string
	ThreadID   string
	RequestKey string
	OriginalID string
	Deadline   int64
	// WaitSeconds is fixed when a new turn is admitted. Zero is the legacy
	// absolute-deadline behavior and is never rewritten for an existing row.
	WaitSeconds int64
	// ConfirmedAt is written once from the trusted send-success boundary. A
	// retry, recovery, takeover or duplicate receipt must not refresh it.
	ConfirmedAt int64
	CursorSeq   uint32
	State       string
	QuestionID  string
	AnswerRef   string
	ReceiptID   string
}

// TableName maps the turn to the versioned relay schema.
func (RelayTurn) TableName() string { return "octo_relay_turns" }

// minUncertainSlotTTLSeconds bounds how long an unconfirmed "asking" or
// "unknown" turn can occupy a target's capacity slot when no explicit hard
// deadline was persisted.
const minUncertainSlotTTLSeconds int64 = 600

// DeadlineTime is the effective hard boundary for this logical request.
// Legacy rows have WaitSeconds=0 and retain their persisted absolute deadline.
// New rows wait only after a trusted confirmation; a waiting/ready row with a
// missing confirmation fails closed instead of starting a fresh clock.
// For uncertain ("unknown" or crashed "asking") rows without a hard deadline,
// a bounded expiry is derived from ConfirmedAt + max(WaitSeconds, 600s).
func (r RelayTurn) DeadlineTime() time.Time {
	var hard time.Time
	if r.Deadline > 0 {
		hard = time.Unix(r.Deadline, 0).UTC()
	}
	if r.State == "unknown" {
		if !hard.IsZero() {
			return hard
		}
		if r.ConfirmedAt > 0 {
			ttl := max(r.WaitSeconds, minUncertainSlotTTLSeconds)
			return time.Unix(r.ConfirmedAt+ttl, 0).UTC()
		}
		return time.Time{}
	}
	if r.State == "asking" && hard.IsZero() && r.ConfirmedAt > 0 && r.WaitSeconds <= 0 {
		return time.Unix(r.ConfirmedAt+minUncertainSlotTTLSeconds, 0).UTC()
	}
	if r.WaitSeconds <= 0 {
		return hard
	}
	if r.ConfirmedAt <= 0 {
		if r.State == "waiting" || r.State == "ready" {
			return time.Unix(1, 0)
		}
		return hard
	}
	wait := time.Unix(r.ConfirmedAt+r.WaitSeconds, 0).UTC()
	if hard.IsZero() || wait.Before(hard) {
		return wait
	}
	return hard
}

// uncertainExpiry computes a bounded slot expiry for "unknown" or crashed
// "asking" turns whose Deadline is 0 and ConfirmedAt is unset by falling back
// to the parent thread's creation timestamp (generation in Unix nanoseconds).
func (r RelayTurn) uncertainExpiry(threadGeneration int64) time.Time {
	if d := r.DeadlineTime(); !d.IsZero() {
		return d
	}
	const minUnixNano int64 = 1_000_000_000_000_000_000 // ~2001-09-09 UTC
	if (r.State == "unknown" || r.State == "asking") && threadGeneration > minUnixNano {
		ttl := max(r.WaitSeconds, minUncertainSlotTTLSeconds)
		return time.Unix(0, threadGeneration).UTC().Add(time.Duration(ttl) * time.Second)
	}
	return time.Time{}
}

// WaitDeadline exposes only the per-request confirmation window for progress
// and diagnostics. It is zero when the send has not been confirmed.
func (r RelayTurn) WaitDeadline() time.Time {
	if r.WaitSeconds <= 0 || r.ConfirmedAt <= 0 {
		return time.Time{}
	}
	return time.Unix(r.ConfirmedAt+r.WaitSeconds, 0).UTC()
}

// Expired reports whether a turn has reached its effective durable boundary.
// It is safe for channel projections and recovery checks to call directly.
func (r RelayTurn) Expired(now time.Time) bool {
	deadline := r.DeadlineTime()
	return !deadline.IsZero() && !now.Before(deadline)
}

// RelayAuthority is implemented by a trusted adapter, never a model tool.
// A nil origin is used only for enabling the dedicated target. For a turn
// the adapter must also verify source, audience and destination membership.
type RelayAuthority interface {
	CheckRelay(context.Context, RelayTarget, *RelayOrigin, string) error
}

// RelayStore has no sender or credentials. Additional transports can supply
// their own verifier without adding tools or destinations to the IM runtime.
type RelayStore struct {
	db   *gorm.DB
	auth RelayAuthority
}

// Relay binds the storage layer to an optional authorization adapter.
func (s *Store) Relay(authority RelayAuthority) *RelayStore {
	return &RelayStore{db: s.db, auth: authority}
}

func relayDigest(values ...string) string {
	hash := sha256.Sum256([]byte(strings.Join(values, "\x00")))
	return hex.EncodeToString(hash[:])
}

func relayEndpointID(value string) bool {
	return validID(value) && !strings.ContainsAny(value, "/\\?#%") &&
		value != "." && value != ".." && !strings.Contains(value, "____")
}

func stableConnectionRevision(accountID string, id ConnectionIdentity) string {
	return relayDigest("conn-rev/v2", strings.TrimSpace(accountID), strings.TrimSpace(id.BotUID), strings.TrimSpace(id.OwnerUID))
}

func legacyConnectionRevision(c *Connection, id ConnectionIdentity) string {
	if c == nil || c.UpdatedAt.IsZero() {
		return ""
	}
	return relayDigest(id.BotUID, id.OwnerUID, c.UpdatedAt.UTC().Format(time.RFC3339Nano))
}

func connectionRevisions(c *Connection, targetBotUID string) (stable, legacy string, id *ConnectionIdentity, err error) {
	if c == nil {
		return "", "", nil, ErrRelayRevoked
	}
	var identity ConnectionIdentity
	if json.Unmarshal(c.VerifiedIdentity, &identity) != nil || !validID(identity.BotUID) || identity.BotUID == targetBotUID {
		return "", "", nil, ErrRelayRevoked
	}
	return stableConnectionRevision(c.AccountID, identity), legacyConnectionRevision(c, identity), &identity, nil
}

func connectionRevision(db *gorm.DB, t RelayTarget) (string, error) {
	var c Connection
	err := db.Select("account_id", "verified_identity", "updated_at").Where("tenant_id = ? AND account_id = ?", t.TenantID, t.AccountID).Take(&c).Error
	if err != nil {
		return "", err
	}
	if c.AccountID == "" {
		c.AccountID = t.AccountID
	}
	stable, _, _, err := connectionRevisions(&c, t.BotUID)
	return stable, err
}

func connectionRevisionMatches(db *gorm.DB, t RelayTarget) (string, error) {
	if t.ConnectionRevision == "" {
		return "", ErrRelayRevoked
	}
	var c Connection
	err := db.Select("account_id", "verified_identity", "updated_at").Where("tenant_id = ? AND account_id = ?", t.TenantID, t.AccountID).Take(&c).Error
	if err != nil {
		return "", err
	}
	if c.AccountID == "" {
		c.AccountID = t.AccountID
	}
	stable, legacy, _, err := connectionRevisions(&c, t.BotUID)
	if err != nil {
		return "", err
	}
	if t.ConnectionRevision == stable || (legacy != "" && t.ConnectionRevision == legacy) {
		return t.ConnectionRevision, nil
	}
	return "", ErrRelayRevoked
}

// RegisterTarget stores a disabled reference to an existing verified account.
func (s *RelayStore) RegisterTarget(ctx context.Context, tenant uint64, account, group, bot string) (RelayTarget, error) {
	target, _, err := s.registerTarget(ctx, tenant, account, group, bot)
	return target, err
}

func (s *RelayStore) registerTarget(ctx context.Context, tenant uint64, account, group, bot string) (RelayTarget, bool, error) {
	if tenant == 0 || !validID(account) || !relayEndpointID(group) || !relayEndpointID(bot) {
		return RelayTarget{}, false, ErrInvalid
	}
	db := s.db.WithContext(ctx)
	t := RelayTarget{TenantID: tenant, ID: uuid.NewString(), AccountID: account, GroupID: group, BotUID: bot, Revision: 1}
	revision, err := connectionRevision(db, t)
	if err != nil {
		return RelayTarget{}, false, err
	}
	t.ConnectionRevision = revision
	result := db.Clauses(clause.OnConflict{DoNothing: true}).Create(&t)
	if result.Error != nil {
		return RelayTarget{}, false, result.Error
	}
	if result.RowsAffected == 1 {
		InvalidateEnabledRelayTargetsCache(s.db, tenant)
		return t, true, nil
	}
	// A lost registration response may be retried. Never give an old form
	// the current revision of an already configured or approved destination.
	var prior RelayTarget
	err = db.Where("tenant_id=? AND account_id=? AND group_id=? AND bot_uid=? AND revision=1 AND enabled=? AND rule_json IS NULL",
		tenant, account, group, bot, false).Take(&prior).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return RelayTarget{}, false, errStalePreview
	}
	return prior, false, err
}

// Target loads a destination in its own workspace, including disabled entries.
func (s *RelayStore) Target(ctx context.Context, tenant uint64, id string) (RelayTarget, error) {
	var t RelayTarget
	err := s.db.WithContext(ctx).Where("tenant_id = ? AND id = ?", tenant, id).Take(&t).Error
	return t, err
}

// SetEnabled uses a revision fence. Disabling is always possible, even if the
// adapter has been uninstalled. Enabling rechecks the current connection.
func (s *RelayStore) SetEnabled(ctx context.Context, tenant uint64, id string, revision int64, enable bool) error {
	return s.setRelayEnabled(ctx, tenant, id, revision, enable, false)
}

func (s *RelayStore) setRelayEnabled(ctx context.Context, tenant uint64, id string, revision int64, enable, revoked bool) error {
	if tenant == 0 || !validID(id) || revision <= 0 {
		return ErrInvalid
	}
	if !enable {
		_, err := s.pauseRelay(ctx, tenant, id, revision, revoked)
		return err
	}
	event := "enabled"
	updates := map[string]any{"enabled": enable, "revision": gorm.Expr("revision + 1")}
	t, err := s.Target(ctx, tenant, id)
	if err != nil {
		return err
	}
	if t.Revision != revision || t.Enabled || s.auth == nil {
		return ErrRelayDenied
	}
	t.ConnectionRevision, err = connectionRevision(s.db.WithContext(ctx), t)
	if err != nil {
		return err
	}
	if err = s.auth.CheckRelay(ctx, t, nil, ""); err != nil {
		return err
	}
	updates["connection_revision"] = t.ConnectionRevision
	err = s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := relayChanged(tx.Model(&RelayTarget{}).
			Where("tenant_id = ? AND id = ? AND revision = ? AND enabled <> ?", tenant, id, revision, enable).Updates(updates)); err != nil {
			return err
		}
		return relayEvent(ctx, tx, tenant, id, revision+1, event)
	})
	if err == nil {
		InvalidateEnabledRelayTargetsCache(s.db, tenant)
	}
	return err
}

func relayChanged(result *gorm.DB) error {
	if result.Error != nil {
		return result.Error
	}
	if result.RowsAffected != 1 {
		return ErrRelayDenied
	}
	return nil
}

func (s *RelayStore) authorize(ctx context.Context, thread relayThread) error {
	t, err := s.Target(ctx, thread.TenantID, thread.TargetID)
	if err != nil {
		return err
	}
	if !t.Enabled || t.Revision != thread.TargetRevision || t.GroupID != thread.GroupID || s.auth == nil {
		return ErrRelayDenied
	}
	_, err = connectionRevisionMatches(s.db.WithContext(ctx), t)
	if err == nil {
		err = s.auth.CheckRelay(ctx, t, &thread.RelayOrigin, thread.SubareaID)
	}
	if errors.Is(err, ErrRelayRevoked) {
		if disableErr := s.setRelayEnabled(ctx, t.TenantID, t.ID, t.Revision, false, true); disableErr != nil {
			return disableErr
		}
	}
	return err
}

// withTarget fences concurrent local edits after the adapter's live check. No
// external call is made while holding a database lock.
func (s *RelayStore) withTarget(ctx context.Context, thread relayThread, fn func(*gorm.DB) error) error {
	if err := s.authorize(ctx, thread); err != nil {
		return err
	}
	return s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var t RelayTarget
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).
			Where("tenant_id = ? AND id = ? AND enabled = ? AND revision = ?", thread.TenantID, thread.TargetID, true, thread.TargetRevision).Take(&t).Error; err != nil {
			return err
		}
		if _, err := connectionRevisionMatches(tx, t); err != nil {
			if errors.Is(err, ErrRelayRevoked) {
				return ErrRelayDenied
			}
			return err
		}
		return fn(tx)
	})
}

// BeginTurn binds a verified destination thread to one source topic. A duplicate
// original message cannot create another request by changing topic or revision.
func (s *RelayStore) BeginTurn(ctx context.Context, tenant uint64, targetID string, revision int64, origin RelayOrigin,
	subarea, original string, deadline time.Time,
) (RelayTurn, error) {
	return s.beginTurn(ctx, tenant, targetID, revision, origin, subarea, original, deadline, 0)
}

// BeginTurnWithWait stores a per-request wait window. The wait does not start
// until Advance records the first trusted question confirmation.
func (s *RelayStore) BeginTurnWithWait(ctx context.Context, tenant uint64, targetID string, revision int64, origin RelayOrigin,
	subarea, original string, hardDeadline time.Time, wait time.Duration,
) (RelayTurn, error) {
	return s.beginTurn(ctx, tenant, targetID, revision, origin, subarea, original, hardDeadline, wait)
}

func (s *RelayStore) beginTurn(ctx context.Context, tenant uint64, targetID string, revision int64, origin RelayOrigin,
	subarea, original string, deadline time.Time, wait time.Duration,
) (RelayTurn, error) {
	if !validID(origin.ChannelID) || !validID(origin.ScopeID) || !validID(origin.SessionID) || !validID(origin.UserID) ||
		origin.Generation < 1 || !relayEndpointID(subarea) || !validID(original) ||
		(!deadline.IsZero() && deadline.Unix() <= time.Now().Unix()) {
		return RelayTurn{}, ErrInvalid
	}
	waitSeconds, err := relayWaitSeconds(wait)
	if err != nil {
		return RelayTurn{}, err
	}
	t, err := s.Target(ctx, tenant, targetID)
	if err != nil {
		return RelayTurn{}, err
	}
	thread := relayThread{
		TenantID: tenant, ID: uuid.NewString(), TargetID: targetID, TargetRevision: revision,
		RelayOrigin: origin, GroupID: t.GroupID, SubareaID: subarea,
	}
	turn := RelayTurn{
		TenantID: tenant, ID: uuid.NewString(), OriginalID: original, Deadline: unixOrZero(deadline),
		WaitSeconds: waitSeconds, State: "pending",
		RequestKey: relayDigest(targetID, origin.ChannelID, origin.ScopeID, origin.UserID, original),
	}
	err = s.withTarget(ctx, thread, func(tx *gorm.DB) error {
		if err := tx.Clauses(clause.OnConflict{DoNothing: true}).Create(&thread).Error; err != nil {
			return err
		}
		var stored relayThread
		if err := tx.Where("tenant_id = ? AND group_id = ? AND subarea_id = ?", tenant, t.GroupID, subarea).Take(&stored).Error; err != nil {
			return err
		}
		if stored.RelayOrigin != origin || stored.TargetID != targetID || stored.TargetRevision != revision {
			return ErrRelayDenied
		}
		turn.ThreadID = stored.ID
		return tx.Create(&turn).Error
	})
	if err != nil {
		return RelayTurn{}, err
	}
	return turn, nil
}

func unixOrZero(at time.Time) int64 {
	if at.IsZero() {
		return 0
	}
	return at.Unix()
}

func relayWaitSeconds(wait time.Duration) (int64, error) {
	if wait == 0 {
		return 0, nil
	}
	if wait < time.Second || wait%time.Second != 0 || wait > 24*time.Hour {
		return 0, ErrInvalid
	}
	return int64(wait / time.Second), nil
}

// Turn loads only the caller's exact scope and generation. No answer body or
// connection secret is kept here.
func (s *RelayStore) Turn(ctx context.Context, tenant uint64, origin RelayOrigin, id string) (RelayTurn, error) {
	row, thread, err := s.lookup(ctx, tenant, origin, id)
	if err != nil {
		return RelayTurn{}, err
	}
	if err := s.authorize(ctx, thread); err != nil {
		return RelayTurn{}, err
	}
	return row, nil
}

// LookupTiming reads the durable per-request confirmation deadline without
// performing another external authorization round trip. Callers use it only
// after a trusted send operation already returned that exact turn ID.
func (s *RelayStore) LookupTiming(ctx context.Context, tenant uint64, origin RelayOrigin, id string) (time.Time, error) {
	row, _, err := s.lookup(ctx, tenant, origin, id)
	if err != nil {
		return time.Time{}, err
	}
	return row.DeadlineTime(), nil
}

func (s *RelayStore) lookup(ctx context.Context, tenant uint64, origin RelayOrigin, id string) (RelayTurn, relayThread, error) {
	db := s.db.WithContext(ctx)
	var row RelayTurn
	var thread relayThread
	if err := db.Where("tenant_id = ? AND id = ?", tenant, id).Take(&row).Error; err != nil {
		return RelayTurn{}, thread, err
	}
	if err := db.Where("tenant_id = ? AND id = ?", tenant, row.ThreadID).Take(&thread).Error; err != nil {
		return RelayTurn{}, thread, err
	}
	if thread.RelayOrigin != origin {
		return RelayTurn{}, relayThread{}, ErrRelayDenied
	}
	return row, thread, nil
}

// Advance claims a send once, records its receipt, or advances the read cursor.
// Unknown outcomes block reuse. Cancelling an unacknowledged send is not proof
// that it did not occur. There is no transition out of unknown or delivered.
func (s *RelayStore) Advance(ctx context.Context, tenant uint64, origin RelayOrigin, id, next, ref string, seq uint32) error {
	return s.advanceRelay(ctx, tenant, origin, id, next, ref, seq, "", false)
}

func (s *RelayStore) advanceRelay(ctx context.Context, tenant uint64, origin RelayOrigin, id, next, ref string, seq uint32, event string, provenNotSent bool) error {
	row, thread, err := s.lookup(ctx, tenant, origin, id)
	if err != nil {
		return err
	}
	updates := map[string]any{"state": next}
	switch {
	case row.State == "pending" && next == "asking":
	case row.State == "asking" && next == "waiting" && validID(ref):
		updates["question_id"] = ref
		if row.WaitSeconds > 0 && row.ConfirmedAt == 0 {
			confirmedAt, legacy, err := s.confirmedSendTime(ctx, thread, ref, row.WaitSeconds)
			if err != nil {
				return err
			}
			if legacy {
				// A receipt created by an older build has no trusted timestamp.
				// Preserve its original absolute deadline instead of restarting
				// the wait from the upgrade or recovery time.
				if row.Deadline == 0 {
					return ErrRelayDenied
				}
				updates["wait_seconds"] = int64(0)
			} else if confirmedAt > 0 {
				updates["confirmed_at"] = confirmedAt
			}
		}
	case row.State == "waiting" && next == "waiting" && seq > row.CursorSeq:
		updates["cursor_seq"] = seq
	case row.State == "waiting" && next == "ready" && validID(ref) && seq >= row.CursorSeq:
		updates["cursor_seq"] = seq
		updates["answer_ref"] = ref
	case row.State == "ready" && next == "delivering":
	case row.State == "delivering" && next == "delivered" && validID(ref):
		updates["receipt_id"] = ref
	case (row.State == "asking" || row.State == "delivering") && next == "unknown":
	case (row.State == "asking" || row.State == "delivering") && next == "cancelled" && provenNotSent:
	case (row.State == "pending" || row.State == "ready" || row.State == "waiting") && next == "cancelled":
	default:
		return ErrRelayDenied
	}
	apply := func(tx *gorm.DB) error {
		if next == "asking" {
			// withTarget holds the target lock. A pending turn is durable and
			// can retry admission without resubmitting the original message.
			n, err := activeRelayTurns(tx, tenant, thread.TargetID, thread.TargetRevision, time.Now().Unix())
			if err != nil {
				return err
			}
			if n >= relayQuestionLimit {
				return ErrRelayCapacity
			}
		}
		if err := relayChanged(tx.Model(&RelayTurn{}).
			Where("tenant_id = ? AND id = ? AND state = ? AND cursor_seq = ?", tenant, id, row.State, row.CursorSeq).Updates(updates)); err != nil {
			return err
		}
		switch next {
		case "delivered", "cancelled", "unknown":
			event = next
		}
		if event != "" {
			return relayEvent(ctx, tx, tenant, thread.TargetID, thread.TargetRevision, event)
		}
		return nil
	}
	// Recording outcomes of already attempted I/O must remain possible after
	// expiry or revocation. Such records do not grant a new send.
	if next == "unknown" || next == "cancelled" || next == "delivered" || row.State == "asking" {
		return s.db.WithContext(ctx).Transaction(apply)
	}
	deliveryTransition := row.State == "ready" && next == "delivering"
	if effective := row.DeadlineTime(); !deliveryTransition && !effective.IsZero() && !time.Now().Before(effective) {
		return ErrRelayDenied
	}
	return s.withTarget(ctx, thread, func(tx *gorm.DB) error {
		if !deliveryTransition && row.Expired(time.Now()) {
			return ErrRelayDenied
		}
		return apply(tx)
	})
}

// RelayConfirmationClock is implemented by the native transport that persists
// the receipt when the platform confirms a send. The zero time means an older
// claim has a receipt but no recorded confirmation timestamp.
type RelayConfirmationClock interface {
	RelayConfirmationTime(context.Context, RelayTarget, string) (time.Time, bool, error)
}

func (s *RelayStore) confirmedSendTime(ctx context.Context, thread relayThread, questionID string, waitSeconds int64) (int64, bool, error) {
	if waitSeconds <= 0 {
		return 0, false, nil
	}
	clock, ok := s.auth.(RelayConfirmationClock)
	if !ok {
		// In-memory and test transports have no separate receipt ledger. The
		// first successful receipt transition is their confirmation boundary.
		return time.Now().Unix(), false, nil
	}
	target, err := s.Target(ctx, thread.TenantID, thread.TargetID)
	if err != nil {
		return 0, false, err
	}
	at, known, err := clock.RelayConfirmationTime(ctx, target, questionID)
	if err != nil {
		return 0, false, err
	}
	if !known {
		return time.Now().Unix(), false, nil
	}
	if at.IsZero() {
		return 0, true, nil
	}
	return at.Unix(), false, nil
}
