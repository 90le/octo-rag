package octo

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Tencent/WeKnora/internal/logger"
	oi "github.com/Tencent/WeKnora/internal/octointegration"
	"github.com/Tencent/WeKnora/internal/types"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

const (
	minRelayCooldownStep = 10 * time.Second
	maxRelayCooldownStep = 300 * time.Second
)

// DefaultRelayCooldownSteps defines the default stepped backoff schedule after
// consecutive communication failures trip the relay circuit breaker (seq >= 3).
var DefaultRelayCooldownSteps = []time.Duration{
	60 * time.Second,
	180 * time.Second,
	300 * time.Second,
}

// RelayHealthConfig configures stepped-backoff cooldown durations for relayHealth.
// Each step is clamped to [10s, 300s].
type RelayHealthConfig struct {
	CooldownSteps []time.Duration
}

func clampCooldownStep(d time.Duration) time.Duration {
	if d < minRelayCooldownStep {
		return minRelayCooldownStep
	}
	if d > maxRelayCooldownStep {
		return maxRelayCooldownStep
	}
	return d
}

func parseRelayCooldownSteps(raw string) []time.Duration {
	if strings.TrimSpace(raw) == "" {
		return nil
	}
	parts := strings.Split(raw, ",")
	steps := make([]time.Duration, 0, len(parts))
	for _, part := range parts {
		token := strings.TrimSpace(part)
		if token == "" {
			continue
		}
		d, err := time.ParseDuration(token)
		if err != nil || d <= 0 {
			return nil
		}
		steps = append(steps, clampCooldownStep(d))
	}
	if len(steps) == 0 {
		return nil
	}
	return steps
}

func resolveRelayCooldownSteps(cfg *RelayHealthConfig) []time.Duration {
	var raw []time.Duration
	if cfg != nil && len(cfg.CooldownSteps) > 0 {
		raw = cfg.CooldownSteps
	} else if parsed := parseRelayCooldownSteps(os.Getenv("OCTO_RELAY_COOLDOWN_STEPS")); len(parsed) > 0 {
		return parsed
	} else {
		raw = DefaultRelayCooldownSteps
	}
	steps := make([]time.Duration, len(raw))
	for i, d := range raw {
		steps[i] = clampCooldownStep(d)
	}
	return steps
}

func stepForSeq(steps []time.Duration, seq uint32) time.Duration {
	if seq < 3 || len(steps) == 0 {
		return 0
	}
	idx := int(seq - 3)
	if idx >= len(steps) {
		idx = len(steps) - 1
	}
	return steps[idx]
}

// The health namespace carries no platform receipts. Seq is the failure
// streak (1..2 healthy retries, 3+ stepped cooldown level), Child the next
// admission time and Receipt the half-open owner. No lock spans network I/O.
// A lost trial expires after the bounded turn plus a short receipt margin,
// without a background probe.
type relayHealth struct {
	claims relayClaims
	target oi.RelayTarget
	owner  string
	seen   *sync.Map // deduplicates failure increments per (request_owner, target)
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
	res = h.query(ctx).Where("seq >= 3 AND child = ? AND receipt = ?", row.Child, row.Receipt).
		Updates(map[string]any{"receipt": h.owner, "child": strconv.FormatInt(trialUntil.UnixNano(), 10)})
	return res.RowsAffected == 1, res.Error
}

func (h relayHealth) remainingCooldown(ctx context.Context, now time.Time) (cooling bool, retryAfterS int64, err error) {
	if !h.target.Enabled || ctx.Err() != nil {
		return false, 0, oi.ErrRelayDenied
	}
	var row relayClaim
	res := h.query(ctx).Limit(1).Find(&row)
	if res.Error != nil {
		return false, 0, res.Error
	}
	if res.RowsAffected == 0 || row.Seq < 3 {
		return false, 0, nil
	}
	until, parseErr := strconv.ParseInt(row.Child, 10, 64)
	if parseErr != nil {
		return false, 0, oi.ErrRelayDenied
	}
	if now.UnixNano() >= until {
		return false, 0, nil
	}
	rem := until - now.UnixNano()
	retryAfterS = (rem + int64(time.Second) - 1) / int64(time.Second)
	if retryAfterS < 1 {
		retryAfterS = 1
	}
	return true, retryAfterS, nil
}

func relayAuthRevocation(err error) bool {
	if errors.Is(err, oi.ErrRelayRevoked) {
		return true
	}
	var status *apiStatusError
	return errors.As(err, &status) && (status.Status == http.StatusUnauthorized || status.Status == http.StatusForbidden)
}

func relayCommunicationFailure(err error) bool {
	if err == nil || errors.Is(err, context.Canceled) || errors.Is(err, ErrRelayWriteUnknown) || errors.Is(err, oi.ErrRelayDenied) || relayAuthRevocation(err) {
		return false
	}
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
		return true
	}
	var netErr net.Error
	if errors.As(err, &netErr) && netErr.Timeout() {
		return true
	}
	var status *apiStatusError
	if errors.As(err, &status) {
		switch status.Status {
		case http.StatusTooManyRequests, http.StatusInternalServerError, http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout:
			return true
		}
		return false
	}
	return errors.Is(err, errRelayConnection) || errors.Is(err, errAPIUnavailable)
}

// release frees any half-open trial lease owned by this request without
// incrementing the failure streak. Safe to call on any non-success exit.
func (h relayHealth) release(ctx context.Context, now time.Time) error {
	if h.owner == "" {
		return nil
	}
	releaseCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
	defer cancel()
	return h.query(releaseCtx).Where("seq >= 3 AND receipt = ?", h.owner).
		Updates(map[string]any{"receipt": "", "child": strconv.FormatInt(now.UnixNano(), 10)}).Error
}

func steppedChildExpr(steps []time.Duration, now time.Time) clause.Expr {
	// Pre-update seq maps to post-update seq = min(seq + 1, 2 + len(steps)):
	// - seq < 2  -> nextSeq in {1, 2} -> '' (healthy retry streak)
	// - seq >= 2 -> nextSeq = min(seq + 1, maxSeq) -> now + stepForSeq(steps, nextSeq)
	var expr strings.Builder
	args := make([]any, 0, 2*len(steps))
	expr.WriteString("CASE WHEN octo_relay_claims.seq < 2 THEN ''")
	for i := 0; i < len(steps)-1; i++ {
		preSeq := uint32(2 + i)
		nextSeq := preSeq + 1
		expr.WriteString(" WHEN octo_relay_claims.seq = ? THEN ?")
		args = append(args, preSeq, strconv.FormatInt(now.Add(stepForSeq(steps, nextSeq)).UnixNano(), 10))
	}
	maxSeq := uint32(2 + len(steps))
	expr.WriteString(" ELSE ? END")
	args = append(args, strconv.FormatInt(now.Add(stepForSeq(steps, maxSeq)).UnixNano(), 10))
	return gorm.Expr(expr.String(), args...)
}

func (h relayHealth) record(ctx context.Context, now time.Time, outcome error) error {
	return h.recordWithConfig(ctx, now, outcome, nil)
}

func (h relayHealth) recordWithConfig(ctx context.Context, now time.Time, outcome error, cfg *RelayHealthConfig) error {
	if outcome == nil {
		if ctx.Err() != nil {
			return nil
		}
		db := h.query(ctx).Where("(seq < 3 OR (receipt <> '' AND receipt = ?))", h.owner)
		return db.Delete(&relayClaim{}).Error
	}
	// Non-communication errors (e.g. ErrRelayDenied, 401/403, ErrRelayWriteUnknown,
	// context cancellation) must never trip the streak, AND must immediately
	// release any held half-open trial lease so the target is not locked out.
	if !relayCommunicationFailure(outcome) {
		return h.release(ctx, now)
	}
	if ctx.Err() != nil {
		return h.release(ctx, now)
	}
	// Deduplicate failure increments per (request_owner, target) so repeated
	// checks within a single turn cannot jump seq from 0 -> 3.
	if h.seen != nil && h.owner != "" {
		dedupKey := h.owner + "\x00" + h.target.ID
		if _, loaded := h.seen.LoadOrStore(dedupKey, true); loaded {
			return h.release(ctx, now)
		}
	}
	logger.Warnf(ctx, "[Relay] recording communication failure for target %s", h.target.ID)
	steps := resolveRelayCooldownSteps(cfg)
	maxSeq := uint32(2 + len(steps))
	row := h.row()
	row.Seq = 1
	// A single upsert serializes increments even on the first concurrent failures.
	return h.claims.db.WithContext(ctx).Clauses(clause.OnConflict{
		Columns: []clause.Column{{Name: "tenant_id"}, {Name: "kind"}, {Name: "request_key"}},
		DoUpdates: clause.Assignments(map[string]any{
			"seq":     gorm.Expr("CASE WHEN octo_relay_claims.seq >= ? THEN ? ELSE octo_relay_claims.seq + 1 END", maxSeq, maxSeq),
			"child":   steppedChildExpr(steps, now),
			"receipt": "",
		}),
		Where: clause.Where{Exprs: []clause.Expression{gorm.Expr("octo_relay_claims.seq < 3 OR (octo_relay_claims.receipt <> '' AND octo_relay_claims.receipt = ?)", h.owner)}},
	}).Create(&row).Error
}

// RelayAvailable filters a cooling target before preflight. It never acquires
// a trial or reports a target outside the admitted question's scope.
func (f *relayChannel) RelayAvailable(ctx context.Context, t oi.RelayTarget) (bool, error) {
	if f.recheck(ctx) != nil || f.candidates[t.ID] != t || f.verifyExpertAccess(ctx, t) != nil {
		return false, oi.ErrRelayDenied
	}
	return (relayHealth{f.claims, t, f.healthOwner, f.healthSeen}).available(ctx, time.Now(), false)
}

func (f *relayChannel) noteRelayFailure(ctx context.Context, t oi.RelayTarget, err error) error {
	if err != nil {
		h := relayHealth{f.claims, t, f.healthOwner, f.healthSeen}
		if e := h.record(ctx, time.Now(), err); e != nil {
			return e
		}
	}
	return err
}
