package octo

import (
	"context"
	"strconv"
	"strings"
	"sync"
	"time"

	oi "github.com/Tencent/WeKnora/internal/octointegration"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// The immutable plan identifies the audience and revision. A separate claim
// fixes the absolute clocks and fences the terminal choice across redelivery.
type relayWindow struct {
	mu                  sync.Mutex
	start, cutoff, hard time.Time
	db                  *gorm.DB
	row                 relayClaim
	partial             context.Context
	endWork, stop       context.CancelFunc
}

func (f *relayChannel) RelayCollectionWindow() (time.Time, context.Context) {
	if f.window == nil {
		return time.Time{}, nil
	}
	return f.window.cutoff, f.window.partial
}

func windowTimes(start, deadline time.Time) (time.Time, time.Time) {
	hard := deadline.Truncate(time.Second)
	return hard.Add(-max(time.Second, hard.Sub(start)/10)), hard
}

func (f *relayChannel) bindRelayWindow(ctx context.Context, deadline time.Time) (context.Context, func(), error) {
	fail := func(err error) (context.Context, func(), error) { return nil, nil, err }
	now := time.Now()
	if d, ok := ctx.Deadline(); ok && d.Before(deadline) {
		deadline = d
	}
	cutoff, hard := windowTimes(now, deadline)
	if !now.Before(cutoff) {
		return fail(context.DeadlineExceeded)
	}
	target := f.selected[0]
	row := relayClaim{
		TenantID: target.TenantID, Kind: "window", RequestKey: relayKey(f.origin.ChannelID, f.original), TargetID: target.ID, Revision: target.Revision,
		Child: strconv.FormatInt(now.UnixNano(), 10) + ":" + strconv.FormatInt(hard.Unix(), 10),
	}
	db := f.source.db.WithContext(ctx)
	if err := db.Clauses(clause.OnConflict{DoNothing: true}).Create(&row).Error; err != nil {
		return fail(err)
	}
	var stored relayClaim
	if err := db.Where("tenant_id=? AND kind=? AND request_key=? AND target_id=? AND revision=?", row.TenantID, row.Kind, row.RequestKey, row.TargetID, row.Revision).Take(&stored).Error; err != nil {
		return fail(err)
	}
	a, b, _ := strings.Cut(stored.Child, ":")
	stamp, e := strconv.ParseInt(a, 10, 64)
	end, e2 := strconv.ParseInt(b, 10, 64)
	start := time.Unix(0, stamp)
	fixed, original := windowTimes(start, time.Unix(end, 0))
	if e != nil || e2 != nil || stamp <= 0 || original.Sub(start) > 180*time.Second || start.After(now) || stored.Receipt == "stop" || stored.Receipt == "sealed" {
		return fail(oi.ErrRelayDenied)
	}
	if fixed.Before(cutoff) {
		cutoff = fixed
	}
	if original.Before(hard) {
		hard = original
	}
	if !now.Before(cutoff) {
		return fail(context.DeadlineExceeded)
	}
	run, cancel := context.WithDeadline(ctx, hard)
	partial, finish := context.WithCancel(run)
	w := &relayWindow{start: start, cutoff: cutoff, hard: hard, db: f.source.db, row: stored, partial: partial, endWork: finish, stop: cancel}
	f.window = w
	var unregister func()
	switch stored.Receipt {
	case "partial":
		finish()
	case "", "wait":
		if f.in.Wait != nil && start.Add(30*time.Second).Before(cutoff) {
			unregister = f.in.Wait(start, cutoff, func(call context.Context, choice string) bool {
				if run.Err() != nil || f.in.Recheck(call) != nil {
					return false
				}
				for _, selected := range f.selected {
					if f.CheckRelayOrigin(call, selected, f.origin) != nil {
						return false
					}
				}
				return w.change(call, choice)
			})
		}
	default:
		cancel()
		finish()
		return fail(oi.ErrRelayDenied)
	}
	return run, func() {
		cancel()
		finish()
		if unregister != nil {
			unregister()
		}
	}, nil
}

func (w *relayWindow) canAsk(ctx context.Context) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.open(ctx, w.db)
}

func (w *relayWindow) open(ctx context.Context, db *gorm.DB) bool {
	r := w.row
	if r.Receipt != "" || w.partial.Err() != nil || ctx.Err() != nil || !time.Now().Before(w.cutoff) {
		return false
	}
	var current relayClaim
	err := db.WithContext(ctx).Where("tenant_id=? AND kind=? AND request_key=?", r.TenantID, r.Kind, r.RequestKey).Take(&current).Error
	return err == nil && current == r && time.Now().Before(w.cutoff)
}

// Serialize every new thread/question reservation with the durable choice.
// Network calls stay outside the transaction. A second read after audience
// verification closes the gap between reservation and the platform write.
type windowClaims struct {
	relayClaims
	window *relayWindow
}

func (c windowClaims) Claim(ctx context.Context, t oi.RelayTarget, kind, key, child string) (id string, seq uint32, fresh bool, err error) {
	w := c.window
	w.mu.Lock()
	defer w.mu.Unlock()
	err = w.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if kind != "question" && kind != "thread" || !w.open(ctx, tx.Clauses(clause.Locking{Strength: "UPDATE"})) {
			return oi.ErrRelayDenied
		}
		var e error
		id, seq, fresh, e = (relayClaims{tx}).Claim(ctx, t, kind, key, child)
		return e
	})
	if err != nil {
		return "", 0, false, err
	}
	return id, seq, fresh, nil
}

func (w *relayWindow) transition(ctx context.Context, db *gorm.DB, action string) error {
	r := w.row
	write := db.WithContext(ctx).Model(&relayClaim{}).Where("tenant_id=? AND kind=? AND request_key=? AND target_id=? AND revision=? AND child=? AND receipt=?", r.TenantID, r.Kind, r.RequestKey, r.TargetID, r.Revision, r.Child, r.Receipt).UpdateColumn("receipt", action)
	if write.Error != nil {
		return write.Error
	}
	if write.RowsAffected != 1 {
		return oi.ErrRelayDenied
	}
	return nil
}

// Reserve exactly one final reply in the same transaction that closes the
// choice slot. If either write fails, neither claim survives. Once committed,
// a lost acknowledgement is uncertain and must not open a second send.
func (w *relayWindow) claimAnswer(ctx context.Context, target oi.RelayTarget, key string) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.row.Receipt == "sealed" || w.row.Receipt == "stop" || !time.Now().Before(w.hard) || target.ID != w.row.TargetID || target.TenantID != w.row.TenantID || target.Revision != w.row.Revision {
		return oi.ErrRelayDenied
	}
	err := w.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := w.transition(ctx, tx, "sealed"); err != nil {
			return err
		}
		_, _, fresh, e := (relayClaims{tx}).Claim(ctx, target, "answer", key, "")
		if e != nil {
			return e
		}
		if !fresh {
			return ErrRelayWriteUnknown
		}
		return nil
	})
	if err == nil {
		w.row.Receipt = "sealed"
	}
	return err
}

func (w *relayWindow) change(ctx context.Context, action string) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	now := time.Now()
	if ctx.Err() != nil || !now.Before(w.hard) || w.row.Receipt == "sealed" || w.row.Receipt == "stop" {
		return false
	}
	switch action {
	case "wait", "partial", "stop":
		if now.Before(w.start.Add(time.Minute)) || !now.Before(w.cutoff) || w.row.Receipt == "partial" {
			return false
		}
		if w.row.Receipt == action {
			return true
		}
	default:
		return false
	}
	if w.transition(ctx, w.db, action) != nil {
		return false
	}
	w.row.Receipt = action
	switch action {
	case "partial":
		w.endWork()
	case "stop":
		w.stop()
	}
	return true
}
