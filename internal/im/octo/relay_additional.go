package octo

import (
	"context"
	"strconv"
	"time"

	"github.com/Tencent/WeKnora/internal/im"
	oi "github.com/Tencent/WeKnora/internal/octointegration"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// The first plan remains the sole owner of the employee reply. A separate
// compare-and-swap fence binds later reads to its exact ordered assignments.
// Neither the question nor the answer is stored in the claim.
func (f *relayChannel) memberDigest(plan relayClaim, assignments []im.ProductAssignment) string {
	parts := []string{plan.Child, f.in.AgentID, f.origin.ScopeID, f.origin.SessionID, f.origin.UserID}
	for _, a := range assignments {
		parts = append(parts, a.Target.ID, strconv.FormatInt(a.Target.Revision, 10), a.Question, strconv.FormatBool(a.ContinueTopic))
	}
	return relayKey(parts...)
}

func (f *relayChannel) pinLeadMembers(ctx context.Context, plan relayClaim, end time.Time) error {
	snapshot := plan
	snapshot.Kind = "lead_members"
	snapshot.Seq = uint32(len(f.in.Assignments))
	snapshot.Child = f.memberDigest(plan, f.in.Assignments)
	snapshot.Receipt = strconv.FormatInt(end.UnixNano(), 10)
	return f.source.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		for _, row := range []relayClaim{plan, snapshot} {
			result := tx.Clauses(clause.OnConflict{DoNothing: true}).Create(&row)
			if result.Error != nil {
				return result.Error
			}
			if result.RowsAffected != 1 {
				return oi.ErrRelayDenied
			}
		}
		return nil
	})
}

func (f *relayChannel) collectAdditional(ctx context.Context, plan relayClaim) error {
	prior, task := f.in.PriorTargets, f.in.Assignments[0]
	if prior[0].Target.ID != plan.TargetID || prior[0].Target.Revision != plan.Revision || task.ContinueTopic || f.in.OfferFollowup != nil || f.in.Review != nil {
		return oi.ErrRelayDenied
	}
	all := append(prior[:len(prior):len(prior)], task)
	input, err := f.load(ctx)
	if err != nil {
		return err
	}
	var targets []oi.RelayTarget
	var questions []string
	for _, a := range all {
		if f.candidates[a.Target.ID] != a.Target {
			return oi.ErrRelayDenied
		}
		targets = append(targets, a.Target)
		questions = append(questions, a.Question)
	}
	if input.BindLeadRelays(targets, questions) != nil {
		return oi.ErrRelayDenied
	}
	db := f.source.db.WithContext(ctx)
	var current relayClaim
	if db.Where("tenant_id=? AND kind='lead_members' AND request_key=?", plan.TenantID, plan.RequestKey).Take(&current).Error != nil ||
		current.Seq != uint32(len(prior)) || current.Child != f.memberDigest(plan, prior) {
		return oi.ErrRelayDenied
	}
	nanos, err := strconv.ParseInt(current.Receipt, 10, 64)
	deadline := time.Unix(0, nanos)
	if err != nil || !deadline.After(time.Now()) {
		return context.DeadlineExceeded
	}
	ctx, cancel := context.WithDeadline(ctx, deadline)
	defer cancel()
	check := func() error {
		if f.in.Recheck(ctx) != nil {
			return oi.ErrRelayDenied
		}
		for _, t := range targets {
			if f.CheckRelayOrigin(ctx, t, f.origin) != nil {
				return oi.ErrRelayDenied
			}
		}
		return nil
	}
	if err = check(); err != nil {
		return err
	}
	// Failure or an ambiguous platform acknowledgement consumes this slot.
	// No restart or racing caller may replay it or deliver an extra answer.
	updated := db.WithContext(ctx).Model(&relayClaim{}).Where("tenant_id=? AND kind=? AND request_key=? AND child=? AND seq=? AND receipt=?", plan.TenantID, current.Kind, current.RequestKey, current.Child, current.Seq, current.Receipt).Updates(map[string]any{"seq": len(all), "child": f.memberDigest(plan, all)})
	if updated.Error != nil || updated.RowsAffected != 1 {
		return oi.ErrRelayDenied
	}
	f.selected = []oi.RelayTarget{task.Target}
	store := f.store.Relay(f)
	ref, err := store.StartAdditionalRelayMember(ctx, task.Target, f.origin, f.original, deadline)
	if err != nil {
		return err
	}
	defer func() {
		cleanup, stop := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer stop()
		// A member result is not an employee delivery receipt.
		_ = store.Advance(cleanup, plan.TenantID, f.origin, ref.TurnID, "cancelled", "", 0)
	}()
	for delay := time.Second; ; delay = min(4*time.Second, delay*2) {
		result, e := store.PollReplies(ctx, plan.TenantID, f.origin, ref.TurnID, f)
		if e != nil {
			return e
		}
		switch result.Status {
		case "ready", "clarification":
			if e = check(); e != nil {
				return e
			}
			raw, e := f.leadEvidence(ctx, []oi.RelaySummarySource{{Question: task.Question, Text: result.Text, Files: len(result.Files), Clarify: result.Status == "clarification", Insufficient: result.Insufficient}})
			if e != nil {
				return e
			}
			return f.in.Collect(raw)
		case "waiting", "unverified":
		case "timeout":
			return context.DeadlineExceeded
		default:
			return oi.ErrRelayDenied
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(delay):
		}
	}
}
