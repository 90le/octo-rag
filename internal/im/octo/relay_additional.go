package octo

import (
	"context"
	"encoding/json"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/Tencent/WeKnora/internal/agent/collaboration"
	"github.com/Tencent/WeKnora/internal/im"
	oi "github.com/Tencent/WeKnora/internal/octointegration"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// Older claims contain the cutoff alone and use the original defaults.
// Bind a configured cap to the same receipt as the deadline, so changes to
// the current policy can tighten a running turn but never extend it.
func pinnedExternalBudget(receipt string) (int64, int, int, error) {
	base, cutoff, scoped := strings.Cut(receipt, ":")
	stamp, capText, configured := strings.Cut(base, "/")
	end, err := strconv.ParseInt(stamp, 10, 64)
	if err != nil {
		return 0, 0, 0, oi.ErrRelayDenied
	}
	if scoped {
		when, e := strconv.ParseInt(cutoff, 10, 64)
		if e != nil || when <= 0 || when >= end {
			return 0, 0, 0, oi.ErrRelayDenied
		}
	}
	var iterations int
	if configured {
		iterations, err = strconv.Atoi(capText)
		if err != nil || iterations <= 1 {
			return 0, 0, 0, oi.ErrRelayDenied
		}
	}
	if !configured {
		return end, 5, 3, nil
	} // Preserve historical caps on unversioned receipts.
	total, member := im.ExternalTurnBudget(iterations)
	return end, total, member, nil
}

// The first plan remains the sole owner of the employee reply. A separate
// compare-and-swap fence binds later reads to its exact ordered assignments.
// Neither the question nor the answer is stored in the claim.
func (f *relayChannel) memberDigest(plan relayClaim, assignments []im.ProductAssignment) string {
	parts := []string{plan.Child, f.in.AgentID, f.origin.ScopeID, f.origin.SessionID, f.origin.UserID}
	for _, a := range assignments {
		parts = append(parts, a.Target.ID, strconv.FormatInt(a.Target.Revision, 10), a.Question, strconv.FormatBool(a.ContinueTopic), a.Intent, a.Authorization)
	}
	return relayKey(parts...)
}

func (f *relayChannel) snapshotDigest(plan relayClaim, tasks []im.ProductAssignment) string {
	key := f.memberDigest(plan, tasks)
	if slices.ContainsFunc(tasks, func(a im.ProductAssignment) bool { return a.Intent == oi.RelayRequest }) {
		key = "request:" + key
	}
	return key
}

func (f *relayChannel) pinLeadMembers(ctx context.Context, plan relayClaim, end time.Time, collection ...time.Time) error {
	snapshot := plan
	snapshot.Kind = "lead_members"
	snapshot.Seq = uint32(len(f.in.Assignments))
	snapshot.Child = f.snapshotDigest(plan, f.in.Assignments)
	total, _ := im.ExternalTurnBudget(f.in.MaxIterations)
	if len(f.in.Assignments) > total {
		return oi.ErrRelayDenied
	}
	if f.wait > 0 {
		// New tasks pin the per-request wait at admission. The card window
		// remains an observer hint and is deliberately not persisted as a
		// task or root deadline.
		hardNanos := int64(0)
		if !f.hard.IsZero() {
			hardNanos = f.hard.UnixNano()
		}
		snapshot.Receipt = "v2/" + strconv.FormatInt(f.wait.Nanoseconds(), 10) + "/" +
			strconv.FormatInt(hardNanos, 10) + "/" + strconv.Itoa(total+1)
	} else {
		snapshot.Receipt = strconv.FormatInt(end.UnixNano(), 10)
		// Pin the effective cap including the reserved final iteration.
		snapshot.Receipt += "/" + strconv.Itoa(total+1)
		if len(collection) > 0 {
			if !collection[0].Before(end) || collection[0].IsZero() {
				return oi.ErrRelayDenied
			}
			snapshot.Receipt += ":" + strconv.FormatInt(collection[0].UnixNano(), 10)
		}
	}
	input, err := f.load(ctx)
	if err != nil {
		return err
	}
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
		for i, a := range f.in.Assignments {
			step := f.leadStep(plan, snapshot.Receipt, input.Question, i, a)
			if err := tx.Create(&step).Error; err != nil {
				return err
			}
		}
		return nil
	})
}

// pinnedRequestBudget decodes the versioned request policy written by
// pinLeadMembers for T0423. Old receipts keep using pinnedExternalBudget.
func pinnedRequestBudget(receipt string) (time.Duration, time.Time, int, int, error) {
	fields := strings.Split(receipt, "/")
	if len(fields) != 4 || fields[0] != "v2" {
		return 0, time.Time{}, 0, 0, oi.ErrRelayDenied
	}
	waitNanos, err := strconv.ParseInt(fields[1], 10, 64)
	if err != nil || waitNanos <= 0 {
		return 0, time.Time{}, 0, 0, oi.ErrRelayDenied
	}
	hardNanos, err := strconv.ParseInt(fields[2], 10, 64)
	if err != nil || hardNanos < 0 {
		return 0, time.Time{}, 0, 0, oi.ErrRelayDenied
	}
	iterations, err := strconv.Atoi(fields[3])
	if err != nil || iterations <= 1 {
		return 0, time.Time{}, 0, 0, oi.ErrRelayDenied
	}
	total, member := im.ExternalTurnBudget(iterations)
	var hard time.Time
	if hardNanos > 0 {
		hard = time.Unix(0, hardNanos)
	}
	return time.Duration(waitNanos), hard, total, member, nil
}

func (f *relayChannel) collectAdditional(ctx context.Context, plan relayClaim) error {
	if err := f.checkRelayContinuation(ctx); err != nil {
		return err
	}
	prior, task := f.in.PriorTargets, f.in.Assignments[0]
	if prior[0].Target.ID != plan.TargetID || prior[0].Target.Revision != plan.Revision || f.in.Review != nil {
		return oi.ErrRelayDenied
	}
	all := append(prior[:len(prior):len(prior)], task)
	input, err := f.load(ctx)
	if err != nil {
		return err
	}
	var targets []oi.RelayTarget
	previous, turns := -1, 0
	for i, a := range all {
		approved, ok := oi.AuthorizeLeadRelay(input.Question, a.Question, a.Intent, a.Authorization)
		if !ok || approved != a.Question || f.candidates[a.Target.ID] != a.Target {
			return oi.ErrRelayDenied
		}
		if i < len(prior) {
			if !oi.IndependentLeadTasks(input.Question, a.Question, a.Intent, task.Question, task.Intent) {
				return oi.ErrRelayDenied
			}
			if a.Target == task.Target {
				if sameRelayQuestion(a.Question, task.Question) {
					return oi.ErrRelayDenied
				}
				turns++
				previous = i
			}
		}
		if !slices.Contains(targets, a.Target) {
			targets = append(targets, a.Target)
		}
	}
	if (previous >= 0) != task.ContinueTopic {
		return oi.ErrRelayDenied
	}
	if previous >= 0 && (stopRelayFollowup.MatchString(input.Question) || sameRelayQuestion(task.Question, input.Question)) {
		return oi.ErrRelayDenied
	}
	db := f.source.db.WithContext(ctx)
	var current relayClaim
	if db.Where("tenant_id=? AND kind='lead_members' AND request_key=?", plan.TenantID, plan.RequestKey).Take(&current).Error != nil ||
		current.Seq != uint32(len(prior)) || current.Child != f.snapshotDigest(plan, prior) {
		return oi.ErrRelayDenied
	}
	var (
		hard          time.Time
		requestWait   time.Duration
		total, member int
	)
	if strings.HasPrefix(current.Receipt, "v2/") {
		requestWait, hard, total, member, err = pinnedRequestBudget(current.Receipt)
	} else {
		var nanos int64
		nanos, total, member, err = pinnedExternalBudget(current.Receipt)
		if err == nil {
			// Old claims carry only the original cutoff. New claims also pin
			// the collection reserve, which no follow-up can spend on another send.
			if _, text, ok := strings.Cut(current.Receipt, ":"); ok {
				cutoff, e := strconv.ParseInt(text, 10, 64)
				if e != nil || cutoff <= 0 || cutoff >= nanos {
					return oi.ErrRelayDenied
				}
				nanos = cutoff
			}
			hard = time.Unix(0, nanos)
		}
	}
	liveTotal, liveMember := im.ExternalTurnBudget(f.in.MaxIterations)
	if err != nil || len(all) > min(total, liveTotal) || turns >= min(member, liveMember) {
		return oi.ErrRelayDenied
	}
	if !hard.IsZero() && !hard.After(time.Now()) {
		return context.DeadlineExceeded
	}
	if deadline, ok := ctx.Deadline(); ok && (hard.IsZero() || deadline.Before(hard)) {
		hard = deadline
	}
	var cancel context.CancelFunc
	if hard.IsZero() {
		ctx, cancel = context.WithCancel(ctx)
	} else {
		ctx, cancel = context.WithDeadline(ctx, hard)
	}
	defer cancel()
	check := func() error {
		if f.recheck(ctx) != nil {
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
	err = db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		updated := tx.Model(&relayClaim{}).Where("tenant_id=? AND kind=? AND request_key=? AND child=? AND seq=? AND receipt=?", plan.TenantID, current.Kind, current.RequestKey, current.Child, current.Seq, current.Receipt).Updates(map[string]any{"seq": len(all), "child": f.snapshotDigest(plan, all)})
		if updated.Error != nil || updated.RowsAffected != 1 {
			return oi.ErrRelayDenied
		}
		step := f.leadStep(plan, current.Receipt, input.Question, len(prior), task)
		return tx.Create(&step).Error
	})
	if err != nil {
		return err
	}
	f.selected = []oi.RelayTarget{task.Target}
	if previous >= 0 {
		result, e := f.askPriorMember(ctx, plan, previous, task, requestWait, hard)
		if e != nil {
			return e
		}
		return f.collectResult(ctx, task, result, check)
	}
	store := f.store.Relay(f)
	var ref oi.RelayMemberReceipt
	if requestWait > 0 {
		ref, err = store.StartAdditionalRelayMemberWithWait(ctx, task.Target, f.origin, f.original, hard, requestWait)
	} else {
		ref, err = store.StartAdditionalRelayMember(ctx, task.Target, f.origin, f.original, hard)
	}
	if err != nil {
		return err
	}
	defer func() {
		cleanup, stop := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer stop()
		// A member result is not an employee delivery receipt.
		_ = store.Advance(cleanup, plan.TenantID, f.origin, ref.TurnID, "cancelled", "", 0)
	}()
	wakeTurn, unsubTurn := collaboration.SubscribeRemoteWakeup(ref.TurnID)
	defer unsubTurn()
	delay := 250 * time.Millisecond
	for {
		result, e := store.PollReplies(ctx, plan.TenantID, f.origin, ref.TurnID, f)
		if e != nil {
			return e
		}
		switch result.Status {
		case "ready", "clarification":
			return f.collectResult(ctx, task, result, check)
		case "waiting", "unverified":
		case "timeout":
			return context.DeadlineExceeded
		default:
			return oi.ErrRelayDenied
		}
		timer := time.NewTimer(delay)
		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-wakeTurn:
			timer.Stop()
			delay = 250 * time.Millisecond
		case <-timer.C:
			delay = min(4*time.Second, delay*2)
		}
	}
}

func (f *relayChannel) collectResult(ctx context.Context, task im.ProductAssignment, result oi.RelayReplyResult, check func() error) error {
	if err := check(); err != nil {
		return err
	}
	raw, e := f.leadEvidence(ctx, []oi.RelaySummarySource{{Question: task.Question, Text: result.Text, Files: len(result.Files), Attachments: result.Attachments, FileMessageIDs: result.Files, Clarify: result.Status == "clarification", Insufficient: result.Insufficient}})
	if e != nil {
		return e
	}
	return f.in.Collect(raw)
}

// A follow-up uses the verified first member's subarea. The first turn may
// still own the employee reply, so a follow-up receives its own native claim
// rather than creating a second in-flight turn for that thread.
func (f *relayChannel) askPriorMember(ctx context.Context, plan relayClaim, index int, task im.ProductAssignment, requestWait time.Duration, hard time.Time) (oi.RelayReplyResult, error) {
	var empty oi.RelayReplyResult
	t := task.Target
	db := f.source.db.WithContext(ctx)
	var history []struct {
		oi.RelayTurn
		SubareaID string
	}
	o := f.origin
	if err := db.Table("octo_relay_turns AS r").Select("r.*,h.subarea_id").
		Joins("JOIN octo_relay_threads AS h ON h.tenant_id=r.tenant_id AND h.id=r.thread_id").
		Where("r.tenant_id=? AND r.original_id=? AND h.channel_id=? AND h.scope_id=? AND h.session_id=? AND h.user_id=?", t.TenantID, f.original, o.ChannelID, o.ScopeID, o.SessionID, o.UserID).
		Where("h.target_id=? AND h.target_revision=? AND h.group_id=?", t.ID, t.Revision, t.GroupID).Limit(2).Find(&history).Error; err != nil || len(history) != 1 {
		return empty, oi.ErrRelayDenied
	}
	row := history[0]
	if row.AnswerRef == "" || row.QuestionID == "" || row.CursorSeq == 0 || (row.State != "ready" && row.State != "cancelled") ||
		(row.WaitSeconds > 0 && row.ConfirmedAt <= 0) || (requestWait == 0 && row.Expired(time.Now())) {
		return empty, oi.ErrRelayDenied
	}
	n, err := f.native(ctx, t)
	if err != nil {
		return empty, err
	}
	child, previous, cursor := row.SubareaID, row.QuestionID, row.CursorSeq
	var proof relayClaim
	for _, a := range f.in.PriorTargets[:index] {
		if a.Target != t {
			continue
		}
		key := f.memberDigest(plan, f.in.PriorTargets[:index+1])
		if db.Where("tenant_id=? AND kind='lead_follow' AND request_key=? AND target_id=? AND revision=?", t.TenantID, key, t.ID, t.Revision).Take(&proof).Error != nil || proof.Seq <= cursor || proof.Receipt == "" {
			return empty, oi.ErrRelayDenied
		}
		previous, cursor = proof.Receipt, proof.Seq
		break
	}
	seq, err := n.startSeq(ctx, t, child, previous)
	if err != nil || seq >= cursor {
		return empty, oi.ErrRelayDenied
	}
	n.previousChild, n.previousEnd = child, seq-1
	observed, err := n.ReplayReplies(ctx, t, child, previous, cursor)
	if err != nil {
		return empty, err
	}
	if proof.Receipt == "" {
		if !oi.MatchesRelayMemberEvidence(t, row.RelayTurn, child, observed) {
			return empty, oi.ErrRelayDenied
		}
	} else if proof.Child != followDigest(observed) {
		return empty, oi.ErrRelayDenied
	}
	tail, err := n.Adapter.ReadRelayPage(ctx, t.GroupID, child, cursor)
	if err != nil || len(tail) != 0 {
		return empty, oi.ErrRelayDenied
	}
	// Subscribe before asking so an immediate WS push wakes the first wait.
	wakeThread, unsubThread := collaboration.SubscribeRemoteWakeup(child)
	defer unsubThread()
	key := f.memberDigest(plan, append(slices.Clone(f.in.PriorTargets), task))
	n.previousEnd = cursor
	id, err := n.AskRelayProduct(ctx, t, child, relayKey("lead_follow", key), task.Question)
	if err != nil {
		return empty, err
	}
	var stopPoll context.CancelFunc
	if requestWait > 0 {
		confirmed, confirmErr := f.claims.ConfirmationTime(ctx, t, id)
		if confirmErr != nil || confirmed.IsZero() {
			return empty, oi.ErrRelayDenied
		}
		end := confirmed.Add(requestWait)
		if !hard.IsZero() && hard.Before(end) {
			end = hard
		}
		if !time.Now().Before(end) {
			return empty, context.DeadlineExceeded
		}
		ctx, stopPoll = context.WithDeadline(ctx, end)
		defer stopPoll()
	}
	if after, e := n.startSeq(ctx, t, child, id); e != nil || after != cursor+1 {
		return empty, oi.ErrRelayDenied
	}
	delay := 250 * time.Millisecond
	for {
		page, e := n.SyncReplies(ctx, t, child, id, 0)
		if e != nil {
			return empty, e
		}
		for _, message := range page.Messages {
			if !message.Final {
				continue
			}
			replay, e := n.ReplayReplies(ctx, t, child, id, message.Seq)
			if e != nil {
				return empty, e
			}
			body, e := oi.VerifyRelaySupplement(t, child, id, page, replay)
			if e != nil || body.CursorSeq != message.Seq {
				return empty, oi.ErrRelayDenied
			}
			receipt := relayClaim{TenantID: t.TenantID, Kind: "lead_follow", RequestKey: key, TargetID: t.ID, Revision: t.Revision, Child: followDigest(replay), Receipt: id, Seq: message.Seq}
			if err = db.Transaction(func(tx *gorm.DB) error {
				if err := tx.Create(&receipt).Error; err != nil {
					return err
				}
				linked := receipt
				linked.Kind = "lead_return"
				linked.RequestKey = stepKey(plan, len(f.in.PriorTargets))
				return tx.Create(&linked).Error
			}); err != nil {
				return empty, err
			}
			return body, nil
		}
		timer := time.NewTimer(delay)
		select {
		case <-ctx.Done():
			timer.Stop()
			return empty, ctx.Err()
		case <-wakeThread:
			timer.Stop()
			delay = 250 * time.Millisecond
		case <-timer.C:
			delay = min(4*time.Second, delay*2)
		}
	}
}

func followDigest(page oi.RelayReplyPage) string {
	raw, _ := json.Marshal(page.Messages)
	return relayKey(string(raw))
}
