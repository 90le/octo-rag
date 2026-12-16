package im

import (
	"context"
	"crypto/sha256"
	"slices"
	"strings"

	"github.com/Tencent/WeKnora/internal/agent/relayplanner"
	"github.com/Tencent/WeKnora/internal/agent/tools"
	"github.com/Tencent/WeKnora/internal/types"
)

// localGap is separate from the legacy "empty" check. It may run only after
// a complete search, approval of this broader purpose and a live origin check.
func (t *productRelayTurn) localGap(caller context.Context) bool {
	if t.recheck(caller) != nil {
		return false
	}
	t.mu.Lock()
	refs := slices.Clone(t.gapRefs)
	t.mu.Unlock()
	if len(refs) == 0 {
		return false
	}
	ctx, cancel := context.WithCancel(t.ctx)
	defer cancel()
	stop := context.AfterFunc(caller, cancel)
	defer stop()
	var evidence []relayplanner.Evidence
	ordinals := map[string]int{}
	versions := map[string][sha256.Size]byte{}
	for _, ref := range refs {
		k := t.currentDocument(ctx, ref)
		if k == nil {
			return false
		}
		versions[k.ID] = sha256.Sum256(k.Metadata)
		switch tools.RelayDocumentStatus(k) {
		case "expired":
			continue
		case "active":
			// Only current material may establish disagreement or missing
			// live data. Unknown dates are not evidence of expiration.
		default:
			return false
		}
		text, sensitive := types.RedactSensitive(strings.TrimSpace(ref.Content))
		if sensitive || text == "" || len([]rune(text)) > searchContentMaxLen {
			return false
		}
		if ordinals[k.ID] == 0 {
			ordinals[k.ID] = len(ordinals) + 1
		}
		evidence = append(evidence, relayplanner.Evidence{Document: ordinals[k.ID], Text: text})
	}
	if len(evidence) != 0 {
		model, err := t.model(ctx)
		if err != nil || !relayplanner.NeedsVerification(ctx, model, imQuestionText(&t.binding.msg), evidence) {
			return false
		}
	}
	// A document can be replaced or its validity corrected while the
	// model is deciding. Recheck content, publication and metadata together.
	verify := func(check context.Context) bool {
		for _, ref := range refs {
			k := t.currentDocument(check, ref)
			if k == nil || versions[k.ID] != sha256.Sum256(k.Metadata) {
				return false
			}
		}
		return true
	}
	if !verify(ctx) || t.recheck(caller) != nil {
		return false
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.closed || t.claimed || ctx.Err() != nil {
		return false
	}
	t.recheckGap = verify
	return true
}
