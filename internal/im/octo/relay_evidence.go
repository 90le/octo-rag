package octo

import (
	"context"
	"errors"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	oi "github.com/Tencent/WeKnora/internal/octointegration"
	"golang.org/x/text/unicode/norm"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// Allocate at most five questions across the immutable plan. Static slots
// keep the budget stable when parallel jobs restart in a different order.
func evidenceBudget(count, index int) int {
	if count < 1 || count > 3 || index < 0 || index >= count {
		return 0
	}
	return min(2, (5-count+count-1-index)/count)
}

var evidencePrompts = [...]string{
	"请仅根据已有知识补充可核实的依据、适用版本和时间。无法核实时请明确说明。原问题：",
	"请区分能够证实的事实和仍未知的部分，给出已有资料名称。不要推测。原问题：",
}

// ReviewRelayEvidence runs before the active slot is released. The external
// answer can select a fixed check, never supply text or an address for it.
func (f *relayChannel) ReviewRelayEvidence(ctx context.Context, t oi.RelayTarget, row oi.RelayTurn, r oi.RelayReplyResult, digest string) (oi.RelayReplyResult, string, error) {
	index := slices.Index(f.selected, t)
	if index < 0 || row.OriginalID != f.original || row.TenantID != t.TenantID {
		return r, digest, oi.ErrRelayDenied
	}
	if row.State == "ready" && row.AnswerRef == digest {
		return r, digest, nil
	}
	expert, err := f.store.ExternalExpert(ctx, t)
	if err != nil {
		return r, digest, err
	}
	if expert.Assess(r) == "" {
		return r, digest, nil
	}
	in, err := f.LoadRelayInput(ctx, t.TenantID, f.origin, f.original)
	if err != nil {
		return r, digest, err
	}
	question := in.Question
	if len(f.products) > 0 {
		if len(f.products) != len(f.selected) {
			return r, digest, oi.ErrRelayDenied
		}
		question = f.products[index].Question
	}
	question = strings.Join(strings.Fields(norm.NFKC.String(question)), " ")
	for round := 0; ; round++ {
		if f.CheckRelayText(ctx, t, f.origin, f.original, "answer", r.Text) != nil {
			return r, digest, oi.ErrRelayDenied
		}
		need := expert.Assess(r)
		switch need {
		case "employee":
			r.Status = "clarification"
			return r, relayKey(digest, "clarification"), nil
		case "evidence", "off_topic":
		default:
			return r, digest, nil
		}
		if (f.window != nil && !f.window.canAsk(ctx) && row.State == "waiting") || round >= evidenceBudget(len(f.selected), index) || utf8.RuneCountInString(question) > 1750 || strings.Contains(question, "不要追问") || strings.Contains(question, "只问一次") {
			if need == "off_topic" {
				return offTopicResult(r, digest)
			}
			r.Text = "仍缺少可核实的依据。" + r.Text
			r.Insufficient = true
			return r, relayKey(digest, "insufficient"), nil
		}
		if f.CheckRelayText(ctx, t, f.origin, f.original, "question", question) != nil {
			return r, digest, oi.ErrRelayDenied
		}
		previous := r.Text
		instruction := evidencePrompts[round]
		if need == "off_topic" {
			instruction = "此前答复与业务范围不符。请重新核实产品含义，不要按同名的其他产品回答。原问题："
		}
		prompt, e := expert.PrepareQuestion(instruction + question)
		if e != nil {
			return r, digest, e
		}
		r, digest, err = f.reviewRound(ctx, t, row, round, prompt, digest)
		if err != nil {
			return r, digest, err
		}
		if r.Text == previous {
			if need == "off_topic" {
				return offTopicResult(r, digest)
			}
			r.Text = "补充核实后仍无新依据。" + r.Text
			r.Insufficient = true
			return r, digest, nil
		}
	}
}

func offTopicResult(r oi.RelayReplyResult, digest string) (oi.RelayReplyResult, string, error) {
	r.Text = "产品助手的答复可能涉及同名的其他产品。请补充所属业务线和产品全称后再核实。"
	r.Status = "clarification"
	r.Insufficient = true
	r.Files = nil
	return r, relayKey(digest, "off_topic"), nil
}

func (f *relayChannel) reviewRound(ctx context.Context, t oi.RelayTarget, row oi.RelayTurn, round int, prompt, digest string) (oi.RelayReplyResult, string, error) {
	var empty oi.RelayReplyResult
	key := relayKey("evidence", row.ID, strconv.Itoa(round))
	pin := relayClaim{TenantID: t.TenantID, Kind: "evidence", RequestKey: key, TargetID: t.ID, Revision: t.Revision, Child: relayKey(digest, prompt)}
	db := f.source.db.WithContext(ctx)
	// Pin the exact preceding span and approved excerpt before any write.
	if row.State == "waiting" {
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
	if f.window != nil && !f.window.canAsk(ctx) {
		return empty, "", oi.ErrRelayDenied
	}
	child, err := n.ResolveRelayThread(ctx, t, key, "")
	if err != nil {
		return empty, "", err
	}
	if child.GroupID != t.GroupID || !child.Writable || child.Archived {
		return empty, "", oi.ErrRelayDenied
	}
	if f.window != nil && !f.window.canAsk(ctx) {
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
	if err != nil || r.CursorSeq != p.Seq || !relayDisclosureSafe(r.Text, false) {
		return r, "", oi.ErrRelayDenied
	}
	return r, relayKey(digest, p.Child, p.Receipt, r.Status, r.Text), nil
}
