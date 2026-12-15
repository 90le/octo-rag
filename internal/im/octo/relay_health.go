package octo

import (
	"context"
	"errors"
	"strconv"
	"sync/atomic"
	"time"

	"github.com/Tencent/WeKnora/internal/logger"
	oi "github.com/Tencent/WeKnora/internal/octointegration"
	"github.com/google/uuid"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

const relayHealthPause = 5 * time.Minute

var errRelayCooling = errors.New("product assistant temporarily unavailable")

// One observation per target per original execution, not one per poll.
// Seq holds consecutive faults, Receipt the next permitted Unix instant and
// Child the circuit epoch. A late success cannot close a newer open circuit.
type relayHealth struct {
	db               *gorm.DB
	row              relayClaim
	failed, answered atomic.Bool
}

func healthKey(t oi.RelayTarget) string {
	return relayKey("health", t.AccountID, t.ConnectionRevision, t.ID, strconv.FormatInt(t.Revision, 10))
}

func (h *relayHealth) observe(ctx context.Context, err error, answered bool) {
	if h == nil || ctx.Err() != nil || errors.Is(err, ErrRelayWriteUnknown) || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return
	}
	var apiErr *apiStatusError
	if errors.Is(err, errAPIUnavailable) || (errors.As(err, &apiErr) && apiErr.Status >= 500 && apiErr.Status <= 599) {
		h.failed.Store(true)
	} else if err == nil && answered {
		h.answered.Store(true)
	}
}

func healthRow(db *gorm.DB, r relayClaim) *gorm.DB {
	return db.Model(&relayClaim{}).Where("tenant_id=? AND kind=? AND request_key=? AND target_id=? AND revision=?", r.TenantID, r.Kind, r.RequestKey, r.TargetID, r.Revision)
}

func reserveHealth(ctx context.Context, db *gorm.DB, t oi.RelayTarget, now time.Time) (*relayHealth, error) {
	if !t.Enabled || t.ID == "" || t.Revision < 1 || t.TenantID == 0 {
		return nil, oi.ErrRelayDenied
	}
	row := relayClaim{TenantID: t.TenantID, Kind: "health", RequestKey: healthKey(t), TargetID: t.ID, Revision: t.Revision}
	if err := db.WithContext(ctx).Clauses(clause.OnConflict{DoNothing: true}).Create(&row).Error; err != nil {
		return nil, err
	}
	var saved relayClaim
	if err := healthRow(db.WithContext(ctx), row).Take(&saved).Error; err != nil {
		return nil, err
	}
	if saved.Seq >= 3 {
		until, e := strconv.ParseInt(saved.Receipt, 10, 64)
		if e != nil || until > now.Unix() {
			return nil, errRelayCooling
		}
		// A crash cannot permanently consume the trial. Its lease outlasts the
		// maximum relay lifetime and is taken only by a foreground request.
		id, next := uuid.NewString(), strconv.FormatInt(now.Add(relayHealthPause).Unix(), 10)
		r := healthRow(db.WithContext(ctx), row).Where("child=? AND receipt=? AND seq=?", saved.Child, saved.Receipt, saved.Seq).Updates(map[string]any{"child": id, "receipt": next})
		if r.Error != nil {
			return nil, r.Error
		}
		if r.RowsAffected != 1 {
			return nil, errRelayCooling
		}
		saved.Child, saved.Receipt = id, next
	}
	return &relayHealth{db: db, row: saved}, nil
}

// Recheck after authorization, immediately before an actual native write.
// An older in-flight request cannot start a new supplement after a trip.
func (h *relayHealth) current(ctx context.Context) bool {
	if h == nil {
		return true
	}
	var saved relayClaim
	return healthRow(h.db.WithContext(ctx), h.row).Take(&saved).Error == nil && saved.Child == h.row.Child
}

func (h *relayHealth) finish(ctx context.Context, now time.Time) error {
	if !h.failed.Load() && !h.answered.Load() {
		return nil
	}
	// CAS on both generation and count serializes outcomes across replicas,
	// including SQLite where SELECT FOR UPDATE isn't supported.
	for range 6 {
		var current relayClaim
		db := h.db.WithContext(ctx)
		if err := healthRow(db, h.row).Take(&current).Error; err != nil {
			return err
		}
		if current.Child != h.row.Child {
			return nil
		}
		next := current
		if h.failed.Load() {
			next.Seq = min(3, current.Seq+1)
			if next.Seq == 3 {
				next.Receipt = strconv.FormatInt(now.Add(relayHealthPause).Unix(), 10)
				next.Child = uuid.NewString()
			}
		} else {
			if current.Seq == 0 {
				return nil
			}
			next.Seq = 0
			next.Receipt = ""
			if current.Seq == 3 {
				next.Child = uuid.NewString()
			}
		}
		r := healthRow(db, current).Where("child=? AND seq=?", current.Child, current.Seq).Updates(map[string]any{"seq": next.Seq, "receipt": next.Receipt, "child": next.Child})
		if r.Error != nil {
			return r.Error
		}
		if r.RowsAffected != 1 {
			continue
		}
		if next.Seq == 3 {
			logger.Warnf(ctx, "[IM] Relay target %s paused for five minutes after communication failures", current.RequestKey[:12])
		}
		if current.Seq == 3 && next.Seq == 0 {
			logger.Infof(ctx, "[IM] Relay target %s communication restored", current.RequestKey[:12])
		}
		return nil
	}
	return errRelayCooling
}

func (f *relayChannel) reserveHealth(ctx context.Context) error {
	f.health = map[string]*relayHealth{}
	for _, t := range f.selected {
		if _, seen := f.health[t.ID]; seen {
			continue
		}
		if f.in.Recheck(ctx) != nil || f.verifyExpertAccess(ctx, t) != nil {
			return oi.ErrRelayDenied
		}
		if _, _, err := f.store.RelaySender(ctx, t); err != nil {
			return err
		}
		h, err := reserveHealth(ctx, f.source.db, t, time.Now())
		if err != nil {
			return err
		}
		f.health[t.ID] = h
	}
	return nil
}

func (f *relayChannel) finishHealth(ctx context.Context) {
	done, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
	defer cancel()
	for _, h := range f.health {
		if err := h.finish(done, time.Now()); err != nil {
			logger.Warnf(done, "[IM] Relay health update unavailable")
		}
	}
}
