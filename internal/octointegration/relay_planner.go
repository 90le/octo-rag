package octointegration

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"sync"

	"github.com/Tencent/WeKnora/internal/agent/relayplanner"
	"github.com/Tencent/WeKnora/internal/models/chat"
)

// RelayPlanner is bound to one initiating receipt, not a tenant-wide cache.
// Inputs contain only approved capability cards. No model selects a channel.
type RelayPlanner func(context.Context, string, []RelayCandidateCard) (RelayChoice, error)

// RelayCandidateCard is a minimal projection for one authorized, versioned candidate.
type RelayCandidateCard = relayplanner.Card

// RelayChoice identifies a business decision without specifying a transport address.
type RelayChoice struct {
	Action string   `json:"action"`
	Refs   []string `json:"refs"`
}

// NewRelayPlanner keeps retries, local-first probes and permission checks
// from re-running a model. The receipt owner supplies a lazy model resolver.
// Even a missing resolver returns a non-nil, fail-closed planner.
func NewRelayPlanner(model func(context.Context) (chat.Chat, error)) RelayPlanner {
	type result struct {
		choice RelayChoice
		err    error
	}
	var mu sync.Mutex
	cache := make(map[string]result)
	confirmed := make(map[string]RelayChoice)
	return func(ctx context.Context, question string, cards []RelayCandidateCard) (RelayChoice, error) {
		if model == nil || ctx.Err() != nil || len(cards) == 0 || len(cards) > maxRelayCards {
			return RelayChoice{}, ErrRelayDenied
		}
		raw, err := json.Marshal(cards)
		if err != nil {
			return RelayChoice{}, err
		}
		key := relayDigest(question, string(raw))
		mu.Lock()
		defer mu.Unlock()
		if ctx.Err() != nil {
			return RelayChoice{}, ctx.Err()
		}
		if prior, ok := cache[key]; ok {
			return prior.choice, prior.err
		}
		// The adapter may discover a reusable thread after the initial
		// decision. Rechecking that exact, revision-bound destination must
		// not cause a second model call. A different receipt has a new planner.
		if len(cards) == 1 && cards[0].Continuation {
			if choice, ok := confirmed[relayDigest(question, cards[0].Ref)]; ok {
				return choice, nil
			}
		}
		maxCalls, ok := effectiveRelayMaxTurnCalls(ctx, 0)
		if !ok {
			return RelayChoice{}, ErrRelayDenied
		}
		// One original decision and up to maxCalls independent clauses.
		if len(cache) >= maxCalls+1 {
			return RelayChoice{}, ErrRelayDenied
		}
		var choice RelayChoice
		llm, err := model(ctx)
		if err == nil {
			choice.Action, choice.Refs, err = relayplanner.Choose(ctx, llm, question, cards)
		}
		if err == nil && choice.Action == "delegate" && len(choice.Refs) == 1 {
			confirmed[relayDigest(question, choice.Refs[0])] = choice
		}
		cache[key] = result{choice, err}
		return choice, err
	}
}

type relaySelectionPin struct {
	id       string
	revision int64
}

type relayHealthAuthority interface {
	RelayAvailable(context.Context, RelayTarget) (bool, error)
}

type relayDiscoveryAuthority interface {
	RelayRouteAuthority
	CheckRelayOrigin(context.Context, RelayTarget, RelayOrigin) error
}

// planRelay is reached only after the source authority, role and candidate
// intersection have been checked. Ranking cannot grant permission or send.
func (s *RelayStore) planRelay(ctx context.Context, tenant uint64, in RelayRouteInput, role, strategy string, catalog []relayRuleRow, group string) (RelayDecision, error) {
	auth, ok := s.auth.(relayDiscoveryAuthority)
	if !ok || group == "" || ctx.Err() != nil {
		return localRelay("unavailable"), nil
	}
	if RelayQuestionIntent(in.Question) == "" {
		return localRelay("unsafe_question"), nil
	}
	maxBatch, batchOK := effectiveRelayMaxBatch(ctx, in.ExternalMaxBatch)
	if !batchOK {
		return localRelay("unavailable"), ErrRelayDenied
	}
	in.ExternalMaxBatch = maxBatch
	var candidates []relayCandidate
	_, preview := auth.(*previewAuthority)
	if preview {
		// Selected-entry simulation receives exactly the authorized cards.
		// It cannot transmit, recover a task or use legacy fragment matching.
		for _, row := range catalog {
			view, err := row.view()
			if err != nil || view.Rule == nil {
				return localRelay("unavailable"), ErrRelayDenied
			}
			c := discoveryCapability(view.Rule)
			if !view.Enabled || view.GroupID == group || view.Rule.Strategy == "local_only" ||
				!slices.Contains(view.Rule.ScopeIDs, in.Origin.ScopeID) || !slices.Contains(view.Rule.Roles, role) ||
				!c.permitsLead(strategy, in.Question) {
				continue
			}
			candidates = append(candidates, relayCandidate{view: view, target: row.RelayTarget, capability: c})
		}
	} else {
		var stop RelayDecision
		var err error
		candidates, stop, err = recallRelay(in, role, strategy, group, catalog)
		if err != nil || stop.Action != "" {
			return stop, err
		}
	}
	var cards []RelayCandidateCard
	byRef := map[string]relayCandidate{}
	for _, candidate := range candidates {
		target := candidate.target
		if _, err := connectionRevisionMatches(s.db.WithContext(ctx), target); err != nil {
			if candidate.named {
				return localRelay("unavailable"), nil
			}
			continue
		}
		if health, ok := auth.(relayHealthAuthority); ok {
			available, e := health.RelayAvailable(ctx, target)
			if e != nil {
				return localRelay("unavailable"), e
			}
			if !available {
				if candidate.named {
					return localRelay("cooldown"), nil
				}
				continue
			}
		}
		if auth.CheckRelayOrigin(ctx, target, in.Origin) != nil {
			if candidate.named {
				return localRelay("unavailable"), nil
			}
			continue
		}
		card := candidate.card(in)
		cards = append(cards, card)
		byRef[card.Ref] = candidate
	}
	if len(cards) == 0 || ctx.Err() != nil {
		return localRelay("unavailable"), nil
	}
	if in.pin.id != "" {
		for _, candidate := range byRef {
			if candidate.target.ID == in.pin.id && candidate.target.Revision == in.pin.revision {
				return s.routeDecision(ctx, tenant, in, candidate.view, role, "model_choice")
			}
		}
		return localRelay("unavailable"), nil
	}
	choice, err := in.Planner(ctx, in.Question, cards)
	if err != nil || ctx.Err() != nil {
		return localRelay("model_unavailable"), nil
	}
	if len(choice.Refs) == 0 {
		switch choice.Action {
		case "local":
			return localRelay("no_match"), nil
		case "refuse":
			return localRelay("refused"), nil
		case "clarify":
			return RelayDecision{Action: "clarify", Reason: "ambiguous"}, nil
		}
	}
	single := choice.Action == "delegate" && len(choice.Refs) == 1
	comparison := choice.Action == "compare" && len(choice.Refs) >= 2 && len(choice.Refs) <= maxBatch
	if !single && !comparison {
		return localRelay("invalid_choice"), nil
	}
	// Delegate describes a single business goal, not a single sentence.
	// Never deliver a question naming multiple candidates to just one.
	if !preview && single && len(candidates) > 1 && candidates[0].named {
		return RelayDecision{Action: "clarify", Reason: "ambiguous"}, nil
	}
	decision := RelayDecision{Action: "clarify", Reason: "compare"}
	for i, ref := range choice.Refs {
		candidate, exists := byRef[ref]
		if !exists || slices.Contains(choice.Refs[:i], ref) || (!preview && choice.Action == "compare" && !candidate.named) {
			return localRelay("invalid_choice"), nil
		}
		if err := auth.CheckRelayOrigin(ctx, candidate.target, in.Origin); err != nil {
			return localRelay("unavailable"), err
		}
		d, err := s.routeDecision(ctx, tenant, in, candidate.view, role, "model_choice")
		if err != nil || !d.allowsProductPart() || choice.Action == "delegate" {
			return d, err
		}
		decision.comparison[i] = relaySelectionPin{d.TargetID, d.Revision}
	}
	if preview {
		return decision, nil
	}
	if _, err := s.plannedParts(ctx, tenant, in, decision); err != nil {
		return RelayDecision{Action: "clarify", Reason: "ambiguous"}, nil
	}
	return decision, nil
}

// Only deterministic, per-product text derived from the human request may
// pass. A model cannot create a forwarding instruction or a new recipient.
func (s *RelayStore) plannedParts(ctx context.Context, tenant uint64, in RelayRouteInput, decision RelayDecision) ([]RelayProductQuestion, error) {
	maxBatch, batchOK := effectiveRelayMaxBatch(ctx, in.ExternalMaxBatch)
	if !batchOK {
		return nil, ErrRelayDenied
	}
	var parts []RelayProductQuestion
	for _, text := range strings.FieldsFunc(in.Question, func(r rune) bool { return r == ';' || r == '；' || r == '\n' }) {
		parts = append(parts, RelayProductQuestion{Question: strings.TrimSpace(text)})
	}
	var comparisonCount int
	for _, pin := range decision.comparison {
		if pin.id == "" {
			break
		}
		comparisonCount++
	}
	for _, pin := range decision.comparison[comparisonCount:] {
		if pin.id != "" {
			return nil, ErrRelayDenied
		}
	}
	if len(parts) < 2 || len(parts) > maxBatch || comparisonCount != len(parts) {
		return nil, ErrRelayDenied
	}
	for i, p := range parts {
		pin := decision.comparison[i]
		if pin.id == "" || relayLocalOnly(p.Question) {
			return nil, ErrRelayDenied
		}
		view, err := s.readRule(ctx, tenant, pin.id)
		if err != nil || !view.Enabled || view.Rule == nil || view.Revision != pin.revision {
			return nil, ErrRelayDenied
		}
		capability := discoveryCapability(view.Rule)
		if p.Product != "" && !capability.namesProduct(p.Product) || capability.mention(p.Question) == "" {
			return nil, ErrRelayDenied
		}
		for j, other := range parts {
			if i != j && capability.mention(other.Question) != "" {
				return nil, ErrRelayDenied
			}
		}
		if ok, _ := capability.match(p.Question); !ok {
			return nil, ErrRelayDenied
		}
		parts[i].Product = view.Rule.Name
		parts[i].pin = pin
	}
	return parts, nil
}
