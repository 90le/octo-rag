package octo

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"time"

	oi "github.com/Tencent/WeKnora/internal/octointegration"
	"github.com/Tencent/WeKnora/internal/types"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

const relayCooldown = 5 * time.Minute

// The health namespace carries no platform receipts. Seq is the failure
// streak, Child the next admission time and Receipt the half-open owner.
// No lock spans network I/O. A lost trial expires after the bounded turn
// plus a short receipt margin, without a background probe.
type relayHealth struct {
	claims relayClaims
	target oi.RelayTarget
	owner  string
}

func (h relayHealth) row() relayClaim {
	t := h.target
	return relayClaim{TenantID: t.TenantID, Kind: "health", RequestKey: relayKey(t.AccountID, t.ConnectionRevision, t.ID, strconv.FormatInt(t.Revision, 10)), TargetID: t.ID, Revision: t.Revision}
}

func (h relayHealth) query(ctx context.Context) *gorm.DB {
	r := h.row()
	return h.claims.db.WithContext(ctx).Model(&relayClaim{}).Where("tenant_id = ? AND kind = ? AND request_key = ?", r.TenantID, r.Kind, r.RequestKey)
}

func (h relayHealth) available(ctx context.Context, now time.Time, acquire bool) (bool, error) {
	if !h.target.Enabled || ctx.Err() != nil {
		return false, oi.ErrRelayDenied
	}
	var row relayClaim
	res := h.query(ctx).Limit(1).Find(&row)
	if res.Error != nil {
		return false, res.Error
	}
	if row.Seq < 3 {
		return true, nil
	}
	until, err := strconv.ParseInt(row.Child, 10, 64)
	if err != nil {
		return false, oi.ErrRelayDenied
	}
	if now.UnixNano() < until {
		return h.owner != "" && row.Receipt == h.owner, nil
	}
	if !acquire {
		return true, nil
	}
	if h.owner == "" {
		return false, oi.ErrRelayDenied
	}
	// Competing instances must observe the same expired lease to replace it.
	trialUntil := now.Add(types.MaxCollaborationTimeoutSeconds * time.Second)
	if end, ok := ctx.Deadline(); ok && end.Before(trialUntil) {
		trialUntil = end
	}
	trialUntil = trialUntil.Add(5 * time.Second)
	res = h.query(ctx).Where("seq = 3 AND child = ? AND receipt = ?", row.Child, row.Receipt).
		Updates(map[string]any{"receipt": h.owner, "child": strconv.FormatInt(trialUntil.UnixNano(), 10)})
	return res.RowsAffected == 1, res.Error
}

func relayCommunicationFailure(err error) bool {
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) || errors.Is(err, ErrRelayWriteUnknown) || errors.Is(err, oi.ErrRelayDenied) || errors.Is(err, oi.ErrRelayRevoked) {
		return false
	}
	var status *apiStatusError
	return errors.Is(err, errRelayConnection) || errors.As(err, &status) && (status.Status == http.StatusBadGateway || status.Status == http.StatusServiceUnavailable)
}

func (h relayHealth) record(ctx context.Context, now time.Time, outcome error) error {
	if ctx.Err() != nil || outcome != nil && !relayCommunicationFailure(outcome) {
		return nil
	}
	// A late result from a different request cannot close or extend a trip.
	db := h.query(ctx).Where("(seq < 3 OR (receipt <> '' AND receipt = ?))", h.owner)
	if outcome == nil {
		return db.Delete(&relayClaim{}).Error
	}
	row := h.row()
	row.Seq = 1
	// A single upsert serializes increments even on the first concurrent failures.
	return h.claims.db.WithContext(ctx).Clauses(clause.OnConflict{
		Columns: []clause.Column{{Name: "tenant_id"}, {Name: "kind"}, {Name: "request_key"}},
		DoUpdates: clause.Assignments(map[string]any{
			"seq":     gorm.Expr("CASE WHEN octo_relay_claims.seq >= 2 THEN 3 ELSE octo_relay_claims.seq + 1 END"),
			"child":   gorm.Expr("CASE WHEN octo_relay_claims.seq >= 2 THEN ? ELSE '' END", strconv.FormatInt(now.Add(relayCooldown).UnixNano(), 10)),
			"receipt": "",
		}),
		Where: clause.Where{Exprs: []clause.Expression{gorm.Expr("octo_relay_claims.seq < 3 OR (octo_relay_claims.receipt <> '' AND octo_relay_claims.receipt = ?)", h.owner)}},
	}).Create(&row).Error
}

// RelayAvailable filters a cooling target before preflight. It never acquires
// a trial or reports a target outside the admitted question's scope.
func (f *relayChannel) RelayAvailable(ctx context.Context, t oi.RelayTarget) (bool, error) {
	if f.in.Recheck(ctx) != nil || f.candidates[t.ID] != t || f.verifyExpertAccess(ctx, t) != nil {
		return false, oi.ErrRelayDenied
	}
	return (relayHealth{f.claims, t, f.healthOwner}).available(ctx, time.Now(), false)
}

func (f *relayChannel) noteRelayFailure(ctx context.Context, t oi.RelayTarget, err error) error {
	if err != nil {
		h := relayHealth{f.claims, t, f.healthOwner}
		if e := h.record(ctx, time.Now(), err); e != nil {
			return e
		}
	}
	return err
}
