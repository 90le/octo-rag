package octo

import (
	"context"
	"errors"
	"regexp"
	"slices"
	"strconv"
	"sync/atomic"
	"time"

	oi "github.com/Tencent/WeKnora/internal/octointegration"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// ReviewRelayEvidence returns an authenticated reply unchanged. Only a live
// Lead can request a follow-up while this member owns the waiting turn.
func (f *relayChannel) ReviewRelayEvidence(ctx context.Context, t oi.RelayTarget, row oi.RelayTurn, r oi.RelayReplyResult, digest string) (oi.RelayReplyResult, string, error) {
	if !slices.Contains(f.selected, t) || row.OriginalID != f.original || row.TenantID != t.TenantID || row.ID == "" || digest == "" || f.in.Recheck(ctx) != nil ||
		(f.recoverTurn != "" && row.ID != f.recoverTurn) {
		return r, digest, oi.ErrRelayDenied
	}
	if row.State == "ready" && row.AnswerRef == digest {
		return r, digest, nil
	}
	if row.State != "waiting" && row.State != "ready" {
		return r, digest, oi.ErrRelayDenied
	}
	if row.State == "ready" || f.recoverTurn != "" || f.in.OfferFollowup != nil {
		prior, next, found, err := f.replaySupplement(ctx, t, row, r, digest)
		if found || err != nil {
			return prior, next, err
		}
	}
	if row.State != "waiting" || f.recoverTurn != "" || f.in.OfferFollowup == nil || f.in.Cite == nil || f.in.Review == nil || f.in.Fixed != nil || len(f.selected) != 1 || len(f.in.Assignments) != 1 || len(f.products) > 0 || r.Text == "" || len(r.Files) > 0 {
		return r, digest, nil
	}
	task := f.in.Assignments[0]
	if task.Target != t || oi.RelayQuestionIntent(task.Question) != oi.RelayConsult {
		return r, digest, nil
	}
	in, err := f.load(ctx)
	if err != nil || f.CheckRelayOrigin(ctx, t, f.origin) != nil {
		return r, digest, oi.ErrRelayDenied
	}
	if oi.RelayQuestionIntent(in.Question) != oi.RelayConsult || stopRelayFollowup.MatchString(in.Question) {
		return r, digest, nil
	}
	live, cancel := context.WithDeadline(ctx, time.Unix(row.Deadline, 0))
	defer cancel()
	var used atomic.Bool
	follow := func(c context.Context, question string) (oi.RelayReplyResult, string, error) {
		native, ok := oi.LeadRelayQuestion(in.Question, question)
		if !ok || oi.RelayQuestionIntent(native) != oi.RelayConsult || sameRelayQuestion(native, task.Question) || sameRelayQuestion(native, in.Question) || !used.CompareAndSwap(false, true) {
			return oi.RelayReplyResult{}, "", oi.ErrRelayDenied
		}
		bound, stop := context.WithCancel(live)
		defer stop()
		detach := context.AfterFunc(c, stop)
		defer detach()
		if c.Err() != nil || bound.Err() != nil || f.CheckRelayOrigin(bound, t, f.origin) != nil || f.checkRelaySupplement(bound) != nil {
			return oi.RelayReplyResult{}, "", oi.ErrRelayDenied
		}
		expert, e := f.store.ExternalExpert(bound, t)
		if e != nil {
			return oi.RelayReplyResult{}, "", e
		}
		prompt, e := expert.PrepareQuestion(native)
		if e != nil {
			return oi.RelayReplyResult{}, "", e
		}
		return f.reviewRound(bound, t, row, 0, prompt, digest)
	}
	raw, e := f.leadEvidence(live, []oi.RelaySummarySource{{Question: task.Question, Text: r.Text, Clarify: r.Status == "clarification", Insufficient: r.Insufficient}})
	if e != nil {
		return r, digest, e
	}
	var result oi.RelayReplyResult
	var next string
	e = f.in.OfferFollowup(live, raw, func(c context.Context, q string) error {
		answer, key, askErr := follow(c, q)
		if askErr == nil {
			result, next = answer, key
		}
		return askErr
	})
	if e == nil && next == "" {
		return r, digest, nil
	}
	return result, next, e
}

// Restore only committed native receipts. Missing or uncertain writes stay
// unresolved. Legacy turns may have two recorded supplements.
func (f *relayChannel) replaySupplement(ctx context.Context, t oi.RelayTarget, row oi.RelayTurn, r oi.RelayReplyResult, digest string) (oi.RelayReplyResult, string, bool, error) {
	for round := 0; round < 2; round++ {
		key := relayKey("evidence", row.ID, strconv.Itoa(round))
		var proof relayClaim
		db := f.source.db.WithContext(ctx)
		result := db.Where("tenant_id=? AND kind='evidence_result' AND request_key=?", t.TenantID, key).Limit(1).Find(&proof)
		if result.Error != nil {
			return r, digest, true, result.Error
		}
		if result.RowsAffected == 0 {
			if row.State == "ready" {
				return r, digest, true, oi.ErrRelayDenied
			}
			var count int64
			if db.Model(&relayClaim{}).Where("tenant_id=? AND kind='evidence' AND request_key=?", t.TenantID, key).Count(&count).Error != nil || count > 0 {
				return r, digest, true, oi.ErrRelayDenied
			}
			return r, digest, round > 0, nil
		}
		if proof.TargetID != t.ID || proof.Revision != t.Revision || proof.Seq == 0 || proof.Child == "" || proof.Receipt == "" {
			return r, digest, true, oi.ErrRelayDenied
		}
		page, e := f.ReplayReplies(ctx, t, proof.Child, proof.Receipt, proof.Seq)
		if e != nil {
			return r, digest, true, e
		}
		r, digest, e = verifyEvidence(t, proof, page, page, digest)
		if e != nil || row.AnswerRef == digest {
			return r, digest, true, e
		}
	}
	if row.State == "ready" && row.AnswerRef != digest {
		return r, digest, true, oi.ErrRelayDenied
	}
	return r, digest, true, nil
}

var stopRelayFollowup = regexp.MustCompile(`(?i)只问一次|只[需能]?问一[遍次]|(?:不要|别|无需|不必|不用|不能|请勿)(?:再)?(?:追问|补问|问第二次|联系)|ask only once|no follow[- ]?up`)

func (f *relayChannel) reviewRound(ctx context.Context, t oi.RelayTarget, row oi.RelayTurn, round int, prompt, digest string) (oi.RelayReplyResult, string, error) {
	var empty oi.RelayReplyResult
	key := relayKey("evidence", row.ID, strconv.Itoa(round))
	pin := relayClaim{TenantID: t.TenantID, Kind: "evidence", RequestKey: key, TargetID: t.ID, Revision: t.Revision, Child: relayKey(digest, prompt)}
	db := f.source.db.WithContext(ctx)
	// Pin the exact preceding span and approved excerpt before any write.
	if row.State == "waiting" {
		if err := f.checkRelaySupplement(ctx); err != nil {
			return empty, "", err
		}
		if err := db.Clauses(clause.OnConflict{DoNothing: true}).Create(&pin).Error; err != nil {
			return empty, "", err
		}
	}
	var saved relayClaim
	if db.Where("tenant_id=? AND kind=? AND request_key=?", pin.TenantID, pin.Kind, key).Take(&saved).Error != nil || saved != pin {
		return empty, "", oi.ErrRelayDenied
	}
	n, err := f.native(ctx, t)
	if err != nil {
		return empty, "", err
	}
	check := n.Check
	n.Check = func(ctx context.Context, t oi.RelayTarget) error {
		var count int64
		if db.WithContext(ctx).Model(&oi.RelayTurn{}).Where("tenant_id=? AND id=? AND state=? AND question_id=? AND deadline>?", row.TenantID, row.ID, row.State, row.QuestionID, time.Now().Unix()).Count(&count).Error != nil || count != 1 {
			return oi.ErrRelayDenied
		}
		return check(ctx, t)
	}
	var proof relayClaim
	err = db.Where("tenant_id=? AND kind='evidence_result' AND request_key=?", t.TenantID, key).Take(&proof).Error
	if err == nil {
		if proof.TargetID != t.ID || proof.Revision != t.Revision || proof.Seq == 0 {
			return empty, "", oi.ErrRelayDenied
		}
		page, e := n.ReplayReplies(ctx, t, proof.Child, proof.Receipt, proof.Seq)
		if e != nil {
			return empty, "", e
		}
		return verifyEvidence(t, proof, page, page, digest)
	}
	if !errors.Is(err, gorm.ErrRecordNotFound) || row.State != "waiting" {
		return empty, "", oi.ErrRelayDenied
	}
	// Apply the same wait decision at every prospective platform write.
	// A previously committed answer above remains available for replay.
	live := n.Check
	n.Check = func(ctx context.Context, target oi.RelayTarget) error {
		if err := f.checkRelaySupplement(ctx); err != nil {
			return err
		}
		return live(ctx, target)
	}
	child, err := n.ResolveRelayThread(ctx, t, key, "")
	if err != nil {
		return empty, "", err
	}
	if child.GroupID != t.GroupID || !child.Writable || child.Archived {
		return empty, "", oi.ErrRelayDenied
	}
	id, err := n.AskRelayProduct(ctx, t, child.SubareaID, key, prompt)
	if err != nil {
		return empty, "", err
	}
	proof = relayClaim{TenantID: t.TenantID, Kind: "evidence_result", RequestKey: key, TargetID: t.ID, Revision: t.Revision, Child: child.SubareaID, Receipt: id}
	for delay := time.Second; ; delay = min(4*time.Second, delay*2) {
		page, e := n.SyncReplies(ctx, t, proof.Child, id, 0)
		if e != nil {
			return empty, "", e
		}
		for _, m := range page.Messages {
			if !m.Final {
				continue
			}
			proof.Seq = m.Seq
			replay, e := n.ReplayReplies(ctx, t, proof.Child, id, m.Seq)
			if e != nil {
				return empty, "", e
			}
			result, next, e := verifyEvidence(t, proof, page, replay, digest)
			if e != nil {
				return empty, "", e
			}
			if e = db.Create(&proof).Error; e != nil {
				return empty, "", e
			}
			return result, next, nil
		}
		select {
		case <-ctx.Done():
			return empty, "", ctx.Err()
		case <-time.After(delay):
		}
	}
}

func verifyEvidence(t oi.RelayTarget, p relayClaim, page, replay oi.RelayReplyPage, digest string) (oi.RelayReplyResult, string, error) {
	r, err := oi.VerifyRelaySupplement(t, p.Child, p.Receipt, page, replay)
	if err != nil || r.CursorSeq != p.Seq || !oi.ValidRelayAnswerText(r.Text) {
		return r, "", oi.ErrRelayDenied
	}
	return r, relayKey(digest, p.Child, p.Receipt, r.Status, r.Text), nil
}
