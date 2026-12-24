package collaboration

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"slices"
	"strings"
	"time"

	"github.com/Tencent/WeKnora/internal/types"
)

// GoalReceipt identifies an output within one root turn. Ordinal is the
// original zero-based file position, or -1 for the single parent answer.
// Delivery states refer to the adapter, not to a human reading the answer.
type GoalReceipt struct {
	RunID   string `json:"run_id,omitempty"`
	Ordinal int    `json:"ordinal"`
	Digest  string `json:"digest"`
	State   string `json:"state"`
}

// GoalItem records a retained task and its individual delivery requirements.
type GoalItem struct {
	TaskID       string        `json:"task_id"`
	RunID        string        `json:"run_id"`
	State        string        `json:"state"`
	Requirements []GoalReceipt `json:"requirements,omitempty"`
}

// GoalReview compares the current plan with verified receipts.
type GoalReview struct {
	Complete bool       `json:"complete"`
	Items    []GoalItem `json:"items"`
}

func validDeliveryDigest(digest string) bool {
	if len(digest) != 2*sha256.Size || digest != strings.ToLower(digest) {
		return false
	}
	_, err := hex.DecodeString(digest)
	return err == nil
}

// DeliveryReceipts returns a copy of the recorded submission outcomes.
func (g *Group) DeliveryReceipts() []GoalReceipt {
	if g.Goals == nil {
		return nil
	}
	return slices.Clone(g.Goals.Delivery)
}

func (g *Group) deliveryIndex(ref GoalReceipt) int {
	if g.Goals == nil {
		return -1
	}
	return slices.IndexFunc(g.Goals.Delivery, func(r GoalReceipt) bool {
		return r.RunID == ref.RunID && r.Ordinal == ref.Ordinal
	})
}

// No attachment may be inferred from model prose. A text export has no
// original file metadata; the trusted collector checks its generated hash.
func (g *Group) validDelivery(ref GoalReceipt) bool {
	if !validDeliveryDigest(ref.Digest) || ref.Ordinal < -1 || ref.Ordinal >= types.MaxCollaborationMembers*5 {
		return false
	}
	if ref.Ordinal == -1 {
		return ref.RunID == ""
	}
	if !g.FilesAllowed() {
		return false
	}
	if ref.RunID == "" {
		return true
	}
	for _, m := range g.Members {
		v := current(m)
		if v == nil || v.ID != ref.RunID || !g.AcceptsRun(m.ID, v.ID) {
			continue
		}
		result, _, ok := g.terminalEvidence(m, v)
		if !ok {
			return false
		}
		if len(result.Artifacts) == 0 {
			return ref.Ordinal == 0 && strings.TrimSpace(result.Answer) != ""
		}
		return ref.Ordinal < len(result.Artifacts) && result.Artifacts[ref.Ordinal].ContentHash == ref.Digest
	}
	return false
}

// ClaimDelivery writes the uncertain outcome before any external call.
// Neither retries with a different digest nor a process restart may submit
// the same logical output a second time. A not-yet-finished group is fenced
// by Finish's observed mailbox sequence, including goal revisions.
func (s *Store) ClaimDelivery(ctx context.Context, scope Scope, revision int64, ref GoalReceipt) error {
	return s.Change(ctx, scope, func(g *Group) error {
		if g.Status != "completed" || g.Rebinding || g.HasLiveDrainingRun(time.Now()) || g.PlanRevision != revision || g.deliveryIndex(ref) >= 0 {
			return ErrConflict
		}
		if !g.validDelivery(ref) {
			return ErrScope
		}
		if g.Goals == nil {
			g.Goals = &GoalPlan{}
		}
		ref.State = "unknown"
		g.Goals.Delivery = append(g.Goals.Delivery, ref)
		return nil
	})
}

// CommitDelivery confirms an already claimed output. Reconciliation can only
// upgrade a known failed attachment using an independent successful receipt.
func (s *Store) CommitDelivery(ctx context.Context, scope Scope, revision int64, ref GoalReceipt, reconcile bool) error {
	switch ref.State {
	case "sent", "failed", "unknown", "saved":
	default:
		return ErrInvalidControl
	}
	if reconcile && (ref.State != "sent" || ref.Ordinal < 0) {
		return ErrInvalidControl
	}
	return s.Change(ctx, scope, func(g *Group) error {
		i := g.deliveryIndex(ref)
		if g.Status != "completed" || g.HasLiveDrainingRun(time.Now()) || g.PlanRevision != revision || i < 0 {
			return ErrConflict
		}
		original := &g.Goals.Delivery[i]
		if original.Digest != ref.Digest {
			return ErrConflict
		}
		if original.State == ref.State {
			return nil
		}
		if (reconcile && original.State != "failed") || (!reconcile && original.State != "unknown") {
			return ErrConflict
		}
		original.State = ref.State
		return nil
	})
}

// ReviewGoals reconciles required work separately from actual submission.
// A caller can supply a verified adapter snapshot; nil uses the durable ledger.
// Missing, duplicate and unbound receipts cannot turn partial work into success.
func (g *Group) ReviewGoals(receipts []GoalReceipt) GoalReview {
	if receipts == nil {
		receipts = g.DeliveryReceipts()
	}
	report := GoalReview{Complete: g.Status == "completed" && !g.Rebinding && !g.HasLiveDrainingRun(time.Now())}
	used := make([]bool, len(receipts))
	for _, m := range g.Members {
		if m.Inherited {
			continue
		}
		v := current(m)
		if v == nil || v.Inherited {
			report.Complete = false
			continue
		}
		if g.PlanRevision > 0 {
			if g.Goals == nil {
				report.Complete = false
				continue
			}
			if _, ok := g.Goals.Keep[m.ID]; !ok {
				continue
			}
		}
		item := GoalItem{TaskID: m.ID, RunID: v.ID, State: v.displayStatus()}
		result, _, ok := g.terminalEvidence(m, v)
		if !g.AcceptsRun(m.ID, v.ID) || !ok {
			if item.State == "succeeded" {
				item.State = "needs_attention"
			}
			report.Complete = false
		} else if g.FilesAllowed() {
			for ordinal, f := range result.Artifacts {
				item.Requirements = append(item.Requirements, GoalReceipt{RunID: v.ID, Ordinal: ordinal, Digest: f.ContentHash, State: "missing"})
			}
			for i, receipt := range receipts {
				if receipt.RunID != v.ID || !g.validDelivery(receipt) {
					continue
				}
				if len(result.Artifacts) == 0 && len(item.Requirements) == 0 {
					item.Requirements = append(item.Requirements, receipt)
				} else if receipt.Ordinal < len(item.Requirements) && item.Requirements[receipt.Ordinal].State == "missing" {
					item.Requirements[receipt.Ordinal] = receipt
				} else {
					report.Complete = false
				}
				used[i] = true
			}
		}
		for _, ref := range item.Requirements {
			if ref.State != "sent" {
				report.Complete = false
			}
		}
		report.Items = append(report.Items, item)
	}
	if g.PlanRevision > 0 && (g.Goals == nil || len(g.Goals.Keep) != len(report.Items)) {
		report.Complete = false
	}
	root := map[int]bool{}
	for i, receipt := range receipts {
		if used[i] {
			continue
		}
		if receipt.RunID != "" || root[receipt.Ordinal] || !g.validDelivery(receipt) || receipt.State != "sent" {
			report.Complete = false
		}
		root[receipt.Ordinal] = true
	}
	return report
}
