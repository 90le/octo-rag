package octointegration

import (
	"context"
	"errors"
	"math"
	"slices"
	"strings"

	"github.com/Tencent/WeKnora/internal/types"
	"golang.org/x/text/unicode/norm"
	"gorm.io/gorm"
)

// RelayRouteAuthority resolves current source membership, caller, application,
// agent, audience and delegation grants without receiving the question.
// Its result limits candidate discovery; it cannot authorize a send.
type RelayRouteAuthority interface {
	RelayAuthority
	AllowedRelayTargets(ctx context.Context, tenant uint64, origin RelayOrigin, agentID string) (role string, ids []string, err error)
}

// RelayRouteInput is internal, never a model tool or HTTP request. Product is
// an explicit user choice by name, FollowupTurnID a trusted, unexpired reply
// reference. LocalInsufficient requires a verified local miss, not a failure.
type RelayRouteInput struct {
	Origin         RelayOrigin
	AgentID        string
	Question       string
	Product        string
	FollowupTurnID string
	// Only a trusted receipt may carry context across dedicated generations.
	FollowupGeneration int64
	LocalOnly          bool
	LocalInsufficient  bool
	// Planner is bound once per trusted receipt. A failed or unavailable
	// decision never falls back to the legacy lexical dispatcher.
	Planner RelayPlanner
	// Policy-resolved external limits (0 uses package defaults 3 / 16).
	ExternalMaxBatch     int
	ExternalMaxTurnCalls int
	pin                  relaySelectionPin
	lead                 [types.MaxExternalMaxBatch]leadRelayAssignment
	// Supply only a local, approved embedder. No model output is an address.
	Embedder interface {
		BatchEmbed(context.Context, []string) ([][]float32, error)
	}
}

// RelayDecision carries only an opaque, revision-bound candidate. BeginTurn
// and Advance still enforce current authorization before any external I/O.
type RelayDecision struct {
	Action   string
	Reason   string
	TargetID string
	Revision int64
	// Only the route that selected a comparison can release its exact parts.
	comparison [types.MaxExternalMaxBatch]relaySelectionPin
}

func (in RelayRouteInput) effectiveMaxBatch() (int, bool) {
	if in.ExternalMaxBatch < 0 {
		return 0, false
	}
	if in.ExternalMaxBatch == 0 {
		return types.DefaultExternalMaxBatch, true
	}
	return types.NormalizeExternalMaxBatch(in.ExternalMaxBatch), true
}

func effectiveRelayMaxBatch(ctx context.Context, explicit int) (int, bool) {
	if explicit < 0 {
		return 0, false
	}
	limit := 0
	if explicit > 0 {
		limit = types.NormalizeExternalMaxBatch(explicit)
	}
	if cfg := types.CollaborationConfigFromContext(ctx); cfg != nil {
		if cfg.ExternalMaxBatch < 0 {
			return 0, false
		}
		if cfg.ExternalMaxBatch > 0 {
			cfgLimit := types.NormalizeExternalMaxBatch(cfg.ExternalMaxBatch)
			if limit == 0 || cfgLimit < limit {
				limit = cfgLimit
			}
		}
	}
	if limit == 0 {
		limit = types.DefaultExternalMaxBatch
	}
	return limit, true
}

func effectiveRelayMaxTurnCalls(ctx context.Context, explicit int) (int, bool) {
	if explicit < 0 {
		return 0, false
	}
	limit := 0
	if explicit > 0 {
		limit = types.NormalizeExternalMaxTurnCalls(explicit, 0)
	}
	if cfg := types.CollaborationConfigFromContext(ctx); cfg != nil {
		if cfg.ExternalMaxTurnCalls < 0 {
			return 0, false
		}
		if cfg.ExternalMaxTurnCalls > 0 {
			cfgLimit := types.NormalizeExternalMaxTurnCalls(cfg.ExternalMaxTurnCalls, 0)
			if limit == 0 || cfgLimit < limit {
				limit = cfgLimit
			}
		}
	}
	if limit == 0 {
		limit = types.DefaultExternalMaxTurnCalls
	}
	return limit, true
}

func localRelay(reason string) RelayDecision { return RelayDecision{Action: "local", Reason: reason} }

func relayLocalOnly(q string) bool {
	// Evaluate only deterministic slash-command opt-outs or slash prefixes.
	normQ := strings.TrimSpace(norm.NFKC.String(q))
	noInternal, noExternal := types.OctoTurnRestrictions(normQ)
	if noExternal {
		return true
	}
	if noInternal {
		return false
	}
	return strings.HasPrefix(normQ, "/")
}

// Treat short Latin names as tokens. For example "AI" cannot route "mail".
// A name may still be adjacent to Chinese text without spaces.
func relayMentionKind(rule *RelayRule, question string) string {
	return rule.capability().mention(question)
}

func (rule expertCapability) mention(question string) string {
	lower := relayNormalized(question)
	word := func(b byte) bool { return b >= 'a' && b <= 'z' || b >= '0' && b <= '9' || b == '_' }
	contains := func(name string) bool {
		needle := relayNormalized(name)
		if needle == "" {
			return false
		}
		for start := 0; start < len(lower); {
			at := strings.Index(lower[start:], needle)
			if at < 0 {
				return false
			}
			at += start
			end := at + len(needle)
			if (at == 0 || !word(needle[0]) || !word(lower[at-1])) &&
				(end == len(lower) || !word(needle[len(needle)-1]) || !word(lower[end])) {
				return true
			}
			start = end
		}
		return false
	}
	if contains(rule.Name) {
		return "name"
	}
	if slices.ContainsFunc(rule.Aliases, contains) {
		return "alias"
	}
	return ""
}

func relayProductMatches(rule *RelayRule, product string) bool {
	return strings.EqualFold(product, rule.Name) || slices.ContainsFunc(rule.Aliases, func(a string) bool { return strings.EqualFold(a, product) })
}

// Route resolves a single destination. Ambiguous or multi-product requests
// require clarification here, never speculative fan-out. No question,
// candidate, thread or delivery record is created. A verified revocation can
// disable an existing target during follow-up reauthorization.
func (s *RelayStore) Route(ctx context.Context, tenant uint64, in RelayRouteInput) (RelayDecision, error) {
	if in.LocalOnly || relayLocalOnly(in.Question) {
		return localRelay("local_only"), nil
	}
	o := in.Origin
	if tenant == 0 || !validID(o.ChannelID) || !validID(o.ScopeID) || !validID(o.SessionID) || !validID(o.UserID) || o.Generation <= 0 ||
		!validID(in.AgentID) || !validRelayQuestion(in.Question, in.Planner != nil) || (in.FollowupTurnID != "" && !validID(in.FollowupTurnID)) || (in.Product != "" && !relayText(in.Product, 80)) ||
		in.ExternalMaxBatch < 0 || in.ExternalMaxTurnCalls < 0 {
		return localRelay("invalid"), ErrInvalid
	}
	auth, ok := s.auth.(RelayRouteAuthority)
	if !ok {
		return localRelay("unavailable"), ErrRelayDenied
	}
	role, ids, err := auth.AllowedRelayTargets(ctx, tenant, o, in.AgentID)
	if err != nil {
		return localRelay("unavailable"), err
	}
	if !relayRole(role) || len(ids) == 0 {
		return localRelay("unavailable"), nil
	}
	if !validRelayList(ids, len(ids), 128) {
		return localRelay("invalid"), ErrRelayDenied
	}

	catalog, sourceGroup, err := s.relayCatalog(ctx, tenant, o.ScopeID, ids)
	if err != nil {
		return localRelay("unavailable"), err
	}
	var strategy string
	if a, ok := auth.(interface{ RelayStrategy() string }); ok {
		strategy = NormalizeExpertStrategy(a.RelayStrategy())
	}
	if strategy == "local_only" {
		return localRelay("local_only"), nil
	}
	if in.lead[0].target.ID != "" {
		if in.FollowupTurnID != "" {
			previous := o
			if in.FollowupGeneration > 0 {
				if in.FollowupGeneration >= o.Generation {
					return localRelay("unavailable"), ErrRelayDenied
				}
				previous.Generation = in.FollowupGeneration
			}
			turn, thread, err := s.lookup(ctx, tenant, previous, in.FollowupTurnID)
			t := in.lead[0].target
			if err != nil || in.lead[1].target.ID != "" || turn.State != "delivered" || turn.ReceiptID == "" ||
				thread.TargetID != t.ID || thread.TargetRevision != t.Revision || s.authorizeRelayHistory(ctx, thread, in.FollowupGeneration > 0) != nil {
				return localRelay("unavailable"), ErrRelayDenied
			}
		}
		return s.routeLead(ctx, tenant, in, role, strategy, catalog, sourceGroup)
	}
	// A receipt-bound continuation is restricted to its prior target below.
	// It must not be interpreted as a fresh request to consult a new member.
	if in.Planner != nil && in.FollowupTurnID == "" {
		return s.planRelay(ctx, tenant, in, role, strategy, catalog, sourceGroup)
	}
	var eligible, direct, examples, capabilities []relayRuleView
	for _, entry := range catalog {
		candidate, err := entry.view()
		if err != nil {
			return localRelay("unavailable"), err
		}
		rule := candidate.Rule
		if rule == nil {
			continue
		}
		if in.Product != "" && !relayProductMatches(rule, in.Product) {
			continue
		}
		named := in.Product != "" || relayMentionKind(rule, in.Question) != ""
		if in.Planner != nil {
			// A verified reply is still bound to its original product. A
			// newly mentioned short code must not silently reuse that audience.
			capability := discoveryCapability(rule)
			mentioned, excluded := capability.named(in.Question)
			if excluded {
				continue
			}
			named = named || mentioned
		}
		if !candidate.Enabled {
			if named {
				return localRelay("unavailable"), nil
			}
			continue
		}
		_, why := rule.screenQuestion(in.Question, o.ScopeID, role, false, in.Planner != nil)
		switch why {
		case "mixed_question":
			return localRelay(why), nil
		case "local_only", "outside_rule", "excluded", "negative_example":
			if named {
				return localRelay("unavailable"), nil
			}
			continue
		case "no_match", "name", "alias", "positive_example", "capability":
		default:
			return localRelay("invalid"), ErrRelayDenied
		}
		if sourceGroup == "" || sourceGroup == candidate.GroupID {
			if named {
				return localRelay("unavailable"), ErrInvalid
			}
			continue
		}
		eligible = append(eligible, candidate)
		switch {
		case named:
			direct = append(direct, candidate)
		case why == "positive_example":
			examples = append(examples, candidate)
		case why == "capability":
			capabilities = append(capabilities, candidate)
		}
	}
	matches, reason := direct, "product"
	switch {
	case in.Product != "" && in.FollowupTurnID == "":
		if len(matches) == 0 {
			return localRelay("unavailable"), nil
		}
	case len(matches) > 0 && in.FollowupTurnID == "":
		reason = "mention"
	case in.FollowupTurnID != "":
		prior := o
		if in.FollowupGeneration > 0 {
			if in.FollowupGeneration >= o.Generation {
				return localRelay("unavailable"), nil
			}
			prior.Generation = in.FollowupGeneration
		}
		row, thread, lookupErr := s.lookup(ctx, tenant, prior, in.FollowupTurnID)
		if lookupErr != nil {
			if errors.Is(lookupErr, ErrRelayDenied) || errors.Is(lookupErr, gorm.ErrRecordNotFound) {
				return localRelay("unavailable"), nil
			}
			return localRelay("unavailable"), lookupErr
		}
		if row.State != "delivered" || row.ReceiptID == "" {
			return localRelay("unavailable"), nil
		}
		// A quotation is scoped to the original expert. A new product name
		// cannot move follow-up context to a different audience.
		identified := direct
		if len(identified) == 0 {
			identified = append(examples, capabilities...)
		}
		if len(identified) > 1 || (len(identified) == 1 && identified[0].ID != thread.TargetID) {
			return RelayDecision{Action: "clarify", Reason: "different_product"}, nil
		}
		matches = nil
		for _, candidate := range eligible {
			if candidate.ID == thread.TargetID && candidate.Revision == thread.TargetRevision {
				if err = s.authorizeRelayHistory(ctx, thread, in.FollowupGeneration > 0); err != nil {
					return localRelay("unavailable"), err
				}
				// Reuse authorizes one destination, never a new disclosure.
				// Ask the same planner whether this is a continuation; only
				// the current question is shared, not the quoted answer.
				if in.Planner != nil {
					for _, entry := range catalog {
						if entry.ID == candidate.ID && entry.Revision == candidate.Revision {
							return s.planRelay(ctx, tenant, in, role, strategy, []relayRuleRow{entry}, sourceGroup)
						}
					}
					return localRelay("unavailable"), nil
				}
				matches = append(matches, candidate)
			}
		}
		reason = "followup"
	case len(examples)+len(capabilities) > 0:
		matches, reason = append(examples, capabilities...), "capability"
		if len(examples) != 0 {
			reason = "example"
		}
	case len(eligible) > 0 && in.Embedder != nil:
		matches, err = semanticRelayCandidates(ctx, in, eligible)
		if err != nil {
			return localRelay("unavailable"), err
		}
		reason = "semantic"
	}
	if len(matches) == 0 {
		return localRelay("no_match"), nil
	}
	if len(matches) > 1 {
		return RelayDecision{Action: "clarify", Reason: "ambiguous"}, nil
	}
	return s.routeDecision(ctx, tenant, in, matches[0], role, reason)
}

type relayHistoryVerifier interface {
	CheckRelayPrevious(context.Context, RelayTarget, RelayOrigin, string) error
}

type relayHistoryAuthority struct{ relayHistoryVerifier }

func (a relayHistoryAuthority) CheckRelay(ctx context.Context, t RelayTarget, o *RelayOrigin, child string) error {
	if o == nil || child == "" {
		return ErrRelayDenied
	}
	return a.CheckRelayPrevious(ctx, t, *o, child)
}

// Replace only the live-child check for a prior generation. Retain the
// standard revision, connection and automatic revocation checks.
func (s *RelayStore) authorizeRelayHistory(ctx context.Context, thread relayThread, newGeneration bool) error {
	if verifier, ok := s.auth.(relayHistoryVerifier); ok && newGeneration {
		history := RelayStore{db: s.db, auth: relayHistoryAuthority{verifier}}
		return history.authorize(ctx, thread)
	}
	return s.authorize(ctx, thread)
}

func (s *RelayStore) routeDecision(ctx context.Context, tenant uint64, in RelayRouteInput, candidate relayRuleView, role, reason string) (RelayDecision, error) {
	action := NormalizeExpertStrategy(candidate.Rule.Strategy)
	if a, ok := s.auth.(interface{ RelayStrategy() string }); ok && action != "local_first" && action != "local_only" {
		switch NormalizeExpertStrategy(a.RelayStrategy()) {
		case "joint":
			action = "joint"
		case "auto":
			action = "auto"
		}
	}
	switch action {
	case "local_first":
		if !in.LocalInsufficient {
			return RelayDecision{Action: "local_first", Reason: reason}, nil
		}
		action = "product"
	case "auto":
		action = "product"
	case "product_first", "joint":
	default:
		return localRelay("local_only"), nil
	}
	// A rule can be edited or a connection replaced during a model call.
	auth, ok := s.auth.(RelayRouteAuthority)
	if !ok {
		return localRelay("unavailable"), ErrRelayDenied
	}
	current, ids, err := auth.AllowedRelayTargets(ctx, tenant, in.Origin, in.AgentID)
	if err != nil {
		return localRelay("unavailable"), err
	}
	if current != role || !slices.Contains(ids, candidate.ID) {
		return localRelay("unavailable"), ErrRelayDenied
	}
	t, err := s.Target(ctx, tenant, candidate.ID)
	if err != nil {
		return localRelay("unavailable"), err
	}
	if !t.Enabled || t.Revision != candidate.Revision {
		return localRelay("stale"), ErrRelayDenied
	}
	db := s.db.WithContext(ctx)
	if err = validateRelayScopes(db, t, []string{in.Origin.ScopeID}); err != nil {
		return localRelay("unavailable"), err
	}
	if _, err := connectionRevisionMatches(db, t); err != nil {
		if errors.Is(err, ErrRelayRevoked) {
			return localRelay("stale"), ErrRelayDenied
		}
		return localRelay("unavailable"), err
	}
	return RelayDecision{Action: action, TargetID: t.ID, Revision: t.Revision, Reason: reason}, nil
}

// Compare the responsibility and examples within one embedding space.
// Fail closed on malformed vectors or missing results. Multiple plausible
// candidates require clarification instead of a guessed top result.
func semanticRelayCandidates(ctx context.Context, in RelayRouteInput, eligible []relayRuleView) ([]relayRuleView, error) {
	const minimum = 0.8
	var matches []relayRuleView
	for _, candidate := range eligible {
		rule := candidate.Rule.capability()
		inputs := []string{in.Question, rule.Responsibility}
		inputs = append(inputs, rule.PositiveExamples...)
		positiveEnd := len(inputs)
		inputs = append(inputs, rule.NegativeExamples...)
		inputs = append(inputs, rule.Exclusions...)
		vectors, err := in.Embedder.BatchEmbed(ctx, inputs)
		if err != nil {
			return nil, err
		}
		if len(vectors) != len(inputs) {
			return nil, ErrInvalid
		}
		positive, negative := -1.0, -1.0
		for i, v := range vectors {
			if len(v) != len(vectors[0]) || types.CosineSimilarity(v, v) < 0.99 {
				return nil, ErrInvalid
			}
			score := types.CosineSimilarity(vectors[0], v)
			if math.IsNaN(score) || math.IsInf(score, 0) {
				return nil, ErrInvalid
			}
			if i == 0 {
				continue
			}
			if i < positiveEnd {
				positive = max(positive, score)
			} else {
				negative = max(negative, score)
			}
		}
		if positive >= minimum && negative < minimum {
			matches = append(matches, candidate)
		}
	}
	return matches, nil
}
