package octo

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"strings"
	"time"

	"github.com/Tencent/WeKnora/internal/im/octo/wire"
	oi "github.com/Tencent/WeKnora/internal/octointegration"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

type (
	relayClaims struct{ db *gorm.DB }
	relayClaim  struct {
		TenantID                   uint64
		Kind, RequestKey, TargetID string
		Revision                   int64
		Child, Receipt             string
		Seq                        uint32
		// ConfirmedAt is written once when the platform confirms the write.
		// Zero keeps legacy claims on their original absolute deadline.
		ConfirmedAt int64
	}
)

func (relayClaim) TableName() string { return "octo_relay_claims" }

func relayKey(parts ...string) string {
	digest := sha256.Sum256([]byte(strings.Join(parts, "\x00")))
	return hex.EncodeToString(digest[:])
}

// The unique key fences writes even when a second process arrives before the
// platform receipt. Never treat an old, unconfirmed claim as a retry lease.
func (c relayClaims) Claim(ctx context.Context, t oi.RelayTarget, kind, key, child string) (string, uint32, bool, error) {
	if key == "" || t.TenantID == 0 || t.ID == "" || t.Revision < 1 || !t.Enabled ||
		(kind != "thread" && kind != "question" && kind != "answer") || (kind == "question") != (child != "") {
		return "", 0, false, oi.ErrRelayDenied
	}
	db := c.db.WithContext(ctx)
	row := relayClaim{TenantID: t.TenantID, Kind: kind, RequestKey: relayKey(key), TargetID: t.ID, Revision: t.Revision, Child: child}
	// Serialize admission with activation and pause. Neither lock extends
	// over platform I/O. Confirmation remains possible after a revocation.
	var fresh bool
	err := db.Transaction(func(tx *gorm.DB) error {
		var live oi.RelayTarget
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("tenant_id=? AND id=?", t.TenantID, t.ID).Take(&live).Error; err != nil {
			return err
		}
		if live != t {
			return oi.ErrRelayDenied
		}
		result := tx.Clauses(clause.OnConflict{DoNothing: true}).Create(&row)
		fresh = result.RowsAffected == 1
		return result.Error
	})
	if err != nil || fresh {
		return "", 0, err == nil && fresh, err
	}
	var saved relayClaim
	err = db.Where("tenant_id = ? AND kind = ? AND request_key = ?", t.TenantID, kind, row.RequestKey).Take(&saved).Error
	if err != nil {
		return "", 0, false, err
	}
	if saved.TargetID != t.ID || saved.Revision != t.Revision || saved.Child != child || saved.Receipt == "" {
		return "", 0, false, ErrRelayWriteUnknown
	}
	return saved.Receipt, saved.Seq, false, nil
}

func (c relayClaims) Confirm(ctx context.Context, t oi.RelayTarget, kind, key, child, id string, seq uint32) error {
	if !wire.DecimalID(id) || (kind == "question") != (seq > 0) {
		return oi.ErrRelayDenied
	}
	res := c.db.WithContext(ctx).Model(&relayClaim{}).
		Where("tenant_id = ? AND kind = ? AND request_key = ? AND target_id = ? AND revision = ? AND child = ? AND receipt = ''", t.TenantID, kind, relayKey(key), t.ID, t.Revision, child).
		Updates(map[string]any{"receipt": id, "seq": seq, "confirmed_at": time.Now().Unix()})
	if res.Error != nil {
		return res.Error
	}
	if res.RowsAffected != 1 {
		return ErrRelayWriteUnknown
	}
	return nil
}

func (c relayClaims) QuestionSeq(ctx context.Context, t oi.RelayTarget, child, id string) (uint32, error) {
	var rows []relayClaim
	err := c.db.WithContext(ctx).Where("tenant_id = ? AND kind = 'question' AND target_id = ? AND revision = ? AND child = ? AND receipt = ?", t.TenantID, t.ID, t.Revision, child, id).Limit(2).Find(&rows).Error
	if err != nil {
		return 0, err
	}
	if len(rows) != 1 || rows[0].Seq == 0 {
		return 0, oi.ErrRelayDenied
	}
	return rows[0].Seq, nil
}

// LookupConfirmedQuestion checks whether a durable claim for (target, child, key)
// already holds a confirmed native question receipt (receipt != "" && seq > 0).
func (c relayClaims) LookupConfirmedQuestion(ctx context.Context, t oi.RelayTarget, child, key string) (string, uint32, bool, error) {
	if key == "" || child == "" || t.TenantID == 0 || t.ID == "" || t.Revision < 1 {
		return "", 0, false, oi.ErrRelayDenied
	}
	var row relayClaim
	res := c.db.WithContext(ctx).
		Where("tenant_id = ? AND kind = 'question' AND request_key = ? AND target_id = ? AND revision = ? AND child = ?",
			t.TenantID, relayKey(key), t.ID, t.Revision, child).
		Limit(1).Find(&row)
	if res.Error != nil {
		return "", 0, false, res.Error
	}
	if res.RowsAffected == 0 || !wire.DecimalID(row.Receipt) || row.Seq == 0 {
		return "", 0, false, nil
	}
	return row.Receipt, row.Seq, true, nil
}

// ConfirmationTime reads the immutable send-success timestamp for a verified
// native question receipt. A zero value marks a legacy claim that predates
// migration 189/105; callers must keep its old absolute deadline.
func (c relayClaims) ConfirmationTime(ctx context.Context, t oi.RelayTarget, questionID string) (time.Time, error) {
	if t.TenantID == 0 || t.ID == "" || t.Revision < 1 || questionID == "" {
		return time.Time{}, oi.ErrRelayDenied
	}
	var row relayClaim
	err := c.db.WithContext(ctx).
		Where("tenant_id = ? AND kind = 'question' AND target_id = ? AND revision = ? AND receipt = ? AND seq > 0",
			t.TenantID, t.ID, t.Revision, questionID).
		Take(&row).Error
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return time.Time{}, oi.ErrRelayDenied
		}
		return time.Time{}, err
	}
	if row.TargetID != t.ID || row.Revision != t.Revision || row.Receipt != questionID || row.Seq == 0 {
		return time.Time{}, oi.ErrRelayDenied
	}
	if row.ConfirmedAt <= 0 {
		return time.Time{}, nil
	}
	return time.Unix(row.ConfirmedAt, 0), nil
}
