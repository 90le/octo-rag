package im

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"slices"
	"time"

	"github.com/Tencent/WeKnora/internal/types"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// Keep the initial team receipts immutable. The channel journal deduplicates
// one incoming message, but a later request has a different transport key.
type resendReceipt struct {
	Request string
	State   string
	Until   int64 `json:",omitempty"`
}

func (p outputPointer) deliveryStates() []string {
	states := make([]string, len(p.Hashes))
	// A batch uncertainty without an identified unknown file covers all
	// originals, even if stale per-file metadata says they are saved.
	unresolved := p.Uncertain && !slices.Contains(p.States, "unknown")
	for i := range states {
		switch {
		case len(p.Resends) == len(states) && p.Resends[i].State != "":
			states[i] = p.Resends[i].State
		case unresolved:
			states[i] = "unknown"
		case len(p.States) == len(states):
			states[i] = p.States[i]
		case p.Staged || p.Uncertain || len(p.States) > 0:
			states[i] = "unknown"
		default:
			states[i] = "sent"
		}
		if len(p.Resends) > 0 && len(p.Resends) != len(states) {
			states[i] = "unknown"
		}
	}
	return states
}

func knownOutputState(state string) bool {
	return state == "sent" || state == "failed" || state == "saved"
}

// Compare the full receipt snapshot under the same lock used to commit
// outputs. A crash or uncertain final write leaves a durable pending mark.
// After the hold expires only a new explicit confirmation can replace it.
func (b *octoExecutionBinding) changeResend(ctx context.Context, p *outputPointer, index int, final string) error {
	digest := sha256.Sum256([]byte(b.msg.MessageID))
	request := hex.EncodeToString(digest[:])
	var next []resendReceipt
	err := b.service.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var mapping ChannelSession
		if err := b.outputMapping(tx.Clauses(clause.Locking{Strength: "UPDATE"})).First(&mapping).Error; err != nil {
			return err
		}
		meta, list, err := outputPointers(mapping, b.stableOwnerIdentity(), b.scopeDigest)
		if err != nil {
			return err
		}
		for i, o := range list {
			if o.Input != p.Input {
				continue
			}
			if next != nil || !b.ownerMatches(o.Owner) || o.Message != p.Message || o.Version != p.Version ||
				o.Uncertain != p.Uncertain || o.Staged != p.Staged || o.Expires != p.Expires || o.Expires <= time.Now().Unix() ||
				o.ProjectRevision != p.ProjectRevision || o.ProjectBound != p.ProjectBound ||
				o.ProjectHeadOnly != p.ProjectHeadOnly ||
				!slices.Equal(o.Hashes, p.Hashes) || !slices.Equal(o.States, p.States) || !slices.Equal(o.Resends, p.Resends) ||
				!slices.Equal(o.Origins, p.Origins) || index < 0 || index >= len(o.Hashes) {
				return ErrScopeDenied
			}
			next = slices.Clone(o.Resends)
			if len(next) == 0 {
				next = make([]resendReceipt, len(o.Hashes))
			}
			if len(next) != len(o.Hashes) {
				return ErrScopeDenied
			}
			prior := next[index]
			if final == "" {
				if prior.Request == request || prior.Until > time.Now().Unix() {
					return ErrScopeDenied
				}
				next[index] = resendReceipt{Request: request, State: "pending", Until: time.Now().Add(5 * time.Minute).Unix()}
			} else {
				if prior.Request != request || prior.State != "pending" {
					return ErrScopeDenied
				}
				next[index] = resendReceipt{Request: request, State: final}
			}
			list[i].Resends = next
		}
		if next == nil {
			return ErrScopeDenied
		}
		raw, err := json.Marshal(list)
		if err != nil {
			return err
		}
		meta[outputPointersKey] = string(raw)
		data, err := json.Marshal(meta)
		if err != nil {
			return err
		}
		result := b.outputMapping(tx.Model(&mapping)).UpdateColumn("metadata", types.JSON(data))
		if result.Error != nil {
			return result.Error
		}
		if result.RowsAffected != 1 {
			return ErrScopeDenied
		}
		return nil
	})
	if err == nil {
		p.Resends = next
	}
	return err
}

func (s *Service) resendOne(ctx context.Context, req *qaRequest, sender generatedFileSender, p *outputPointer, index int, file types.MessageArtifact) originalDelivery {
	b := req.octoBinding
	check, ref, err := b.recoverGoalReceipt(ctx, p, index)
	if err != nil {
		return originalUnavailable
	}
	if b.changeResend(ctx, p, index, "") != nil {
		return originalUnavailable
	}
	result := s.deliverOriginal(ctx, req.msg, sender, file)
	state := "unknown"
	switch result {
	case originalSent:
		state = "sent"
	case originalFailed:
		state = "failed"
	}
	keep, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	if b.changeResend(keep, p, index, state) != nil {
		return originalUnknown
	}
	if result == originalSent && p.GoalDelivery {
		b.reconcileGoalReceipt(check, p, ref)
	}
	return result
}
