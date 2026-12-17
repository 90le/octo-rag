package octo

import (
	"context"
	"regexp"
	"slices"
	"strconv"

	oi "github.com/Tencent/WeKnora/internal/octointegration"
)

// The initial poll never blocks on planning. Only replay old, committed receipts here.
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
	if row.State == "ready" || f.recoverTurn != "" {
		prior, next, found, err := f.replaySupplement(ctx, t, row, r, digest)
		if found || err != nil {
			return prior, next, err
		}
	}
	return r, digest, nil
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

func verifyEvidence(t oi.RelayTarget, p relayClaim, page, replay oi.RelayReplyPage, digest string) (oi.RelayReplyResult, string, error) {
	r, err := oi.VerifyRelaySupplement(t, p.Child, p.Receipt, page, replay)
	if err != nil || r.CursorSeq != p.Seq || !oi.ValidRelayAnswerText(r.Text) {
		return r, "", oi.ErrRelayDenied
	}
	return r, relayKey(digest, p.Child, p.Receipt, r.Status, r.Text), nil
}
