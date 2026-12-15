package octointegration

import (
	"context"
	"errors"
	"math"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/Tencent/WeKnora/internal/types"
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
	// Optional, sourced only from local, authorized human review records.
	// Missing labels never count as negative feedback.
	Quality *RelayQualityWindow `json:"-" yaml:"-"`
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
}

func localRelay(reason string) RelayDecision { return RelayDecision{Action: "local", Reason: reason} }

var localRequest = regexp.MustCompile(`(?:只|仅)(?:限|在|从|使用|用|看|查|查询|搜|搜索|检索|根据|参考)*(?:本库|本地|本知识库|当前知识库|内部知识库)|(?:不|请勿|禁止|别|无需)(?:要|用|再|需要)?(?:转给|转发|转询|发给|外发|外传|询问|问|联系|调用外部|调用产品|找其他|找产品|向外|对外|发到|发送)|(?:donot|dont|never)(?:ask|contact|send|relay|forward)`)

func relayLocalOnly(q string) bool {
	text := strings.Map(func(c rune) rune {
		if unicode.IsSpace(c) || unicode.IsPunct(c) || unicode.Is(unicode.Cf, c) {
			return -1
		}
		return unicode.ToLower(c)
	}, relayNormalized(q))
	return localRequest.MatchString(text) || strings.Contains(text, "localonly") || strings.Contains(text, "onlylocal")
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

// Do not silently substitute another product for a missing named recipient.
// Plain "请问" is a polite question prefix and not a recipient designation.
var (
	relayDirected    = regexp.MustCompile(`^(?:请|麻烦)?(?:帮我|代我)?(?:咨询|转询|询问|联系|找|ask +|consult +)`)
	relayNeedCurrent = regexp.MustCompile(`最新|当前口径|现行|今天|实时|现网|截至|current version|latest`)
)

var explicitExpertRequest = regexp.MustCompile(`(?i)^(?:请|麻烦)?(?:帮我|代我)?(?:问问|问一下|问|咨询|转询|询问|联系|请教|找|ask +|consult +)`)

func requestedExpert(rule *RelayRule, question string) bool {
	text := relayNormalized(question)
	prefix := explicitExpertRequest.FindString(text)
	if prefix == "" {
		return false
	}
	rest := strings.TrimSpace(strings.TrimPrefix(text, prefix))
	for _, name := range append([]string{rule.Name}, rule.Aliases...) {
		n := relayNormalized(name)
		if n != "" && strings.HasPrefix(rest, n) && relayMentionKind(&RelayRule{Name: n}, rest) == "name" {
			tail := rest[len(n):]
			if tail != "" && (tail[0] >= 'a' && tail[0] <= 'z' || tail[0] >= '0' && tail[0] <= '9' || tail[0] == '_') {
				continue
			}
			return true
		}
	}
	return false
}

// Route resolves a single destination. Ambiguous or multi-product requests
// require clarification here, never speculative fan-out. No question,
// candidate, thread or delivery record is created. A verified revocation can
// disable an existing target during follow-up reauthorization.
func (s *RelayStore) Route(ctx context.Context, tenant uint64, in RelayRouteInput) (RelayDecision, error) {
	_, noExternal := types.OctoTurnRestrictions(in.Question)
	if in.LocalOnly || noExternal || relayLocalOnly(in.Question) || strings.HasPrefix(strings.TrimSpace(in.Question), "/") {
		return localRelay("local_only"), nil
	}
	o := in.Origin
	if tenant == 0 || !validID(o.ChannelID) || !validID(o.ScopeID) || !validID(o.SessionID) || !validID(o.UserID) || o.Generation <= 0 ||
		!validID(in.AgentID) || !relayText(in.Question, 2000) || (in.FollowupTurnID != "" && !validID(in.FollowupTurnID)) || (in.Product != "" && !relayText(in.Product, 80)) {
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
		strategy = a.RelayStrategy()
	}
	if strategy == "local_only" {
		return localRelay("local_only"), nil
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
		if strategy == "explicit" && !requestedExpert(rule, in.Question) {
			if named {
				return localRelay("explicit_required"), nil
			}
			continue
		}
		if !candidate.Enabled || rule.expired(time.Now()) {
			if named {
				return localRelay("unavailable"), nil
			}
			continue
		}
		_, why := rule.preview(in.Question, o.ScopeID, role, false)
		switch why {
		case "mixed_question":
			return localRelay(why), nil
		case "local_only", "outside_rule", "excluded", "negative_example", "expired":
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
		if relayDirected.MatchString(relayNormalized(in.Question)) && !requestedExpert(rule, in.Question) {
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
	equalFit := true
	switch {
	case in.Product != "" && in.FollowupTurnID == "":
		if len(matches) == 0 {
			return localRelay("unavailable"), nil
		}
	case len(matches) > 0 && in.FollowupTurnID == "":
		if !requestedExpert(direct[0].Rule, in.Question) && len(capabilities) > 0 && slices.ContainsFunc(capabilities, func(c relayRuleView) bool { return c.Rule.capability().describesLabel(relayTopicPhrase(in.Question)) }) {
			return RelayDecision{Action: "clarify", Reason: "ambiguous"}, nil
		}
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
		if !RelayDisclosureSafe(in.Question, true) {
			return localRelay("unsafe_question"), nil
		}
		// Recheck the live grant for each candidate, since an earlier model
		// call may have crossed an authorization or revision boundary.
		firstScore := 0.0
		for _, candidate := range eligible {
			_, e := s.authorizeRelayCandidate(ctx, tenant, in, candidate, role)
			if e != nil {
				return localRelay("unavailable"), e
			}
			score, e := semanticRelayScore(ctx, in, candidate)
			if e != nil {
				return localRelay("unavailable"), e
			}
			if score > 0 {
				if len(matches) == 0 {
					firstScore = score
				} else if score != firstScore || candidate.Rule.KnowledgeDate != matches[0].Rule.KnowledgeDate {
					equalFit = false
				}
				matches = append(matches, candidate)
			}
		}
		reason = "semantic"
	}
	if len(matches) == 0 {
		return localRelay("no_match"), nil
	}
	if len(matches) > 1 && reason == "semantic" && equalFit && in.Quality != nil {
		matches = in.Quality.prefer(tenant, o.ScopeID, time.Now(), matches)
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
	action := candidate.Rule.Strategy
	if a, ok := s.auth.(interface{ RelayStrategy() string }); ok && action != "local_first" && action != "local_only" {
		switch a.RelayStrategy() {
		case "joint":
			action = "joint"
		case "auto":
			action = "auto"
			if in.Product == "" && in.FollowupTurnID == "" && !requestedExpert(candidate.Rule, in.Question) && !relayNeedCurrent.MatchString(relayNormalized(in.Question)) {
				action = "local_first"
			}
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
	decision, err := s.authorizeRelayCandidate(ctx, tenant, in, candidate, role)
	if err != nil {
		return decision, err
	}
	return RelayDecision{Action: action, TargetID: candidate.ID, Revision: candidate.Revision, Reason: reason}, nil
}

// A rule can be edited or a connection replaced during a model call.
func (s *RelayStore) authorizeRelayCandidate(ctx context.Context, tenant uint64, in RelayRouteInput, candidate relayRuleView, role string) (RelayDecision, error) {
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
	if !t.Enabled || t.Revision != candidate.Revision || candidate.Rule.expired(time.Now()) {
		return localRelay("stale"), ErrRelayDenied
	}
	db := s.db.WithContext(ctx)
	if err = validateRelayScopes(db, t, []string{in.Origin.ScopeID}); err != nil {
		return localRelay("unavailable"), err
	}
	revision, err := connectionRevision(db, t)
	if err != nil {
		return localRelay("unavailable"), err
	}
	if revision != t.ConnectionRevision {
		return localRelay("stale"), ErrRelayDenied
	}
	return RelayDecision{}, nil
}

// Compare the responsibility and examples within one embedding space.
// Fail closed on malformed vectors or missing results. Multiple plausible
// candidates require clarification instead of a guessed top result.
func semanticRelayScore(ctx context.Context, in RelayRouteInput, candidate relayRuleView) (float64, error) {
	const minimum = 0.8
	rule := candidate.Rule.capability()
	inputs := []string{in.Question, rule.Responsibility}
	inputs = append(inputs, rule.PositiveExamples...)
	positiveEnd := len(inputs)
	inputs = append(inputs, rule.NegativeExamples...)
	inputs = append(inputs, rule.Exclusions...)
	vectors, err := in.Embedder.BatchEmbed(ctx, inputs)
	if err != nil {
		return 0, err
	}
	if len(vectors) != len(inputs) {
		return 0, ErrInvalid
	}
	positive, negative := -1.0, -1.0
	for i, v := range vectors {
		if len(v) != len(vectors[0]) || types.CosineSimilarity(v, v) < 0.99 {
			return 0, ErrInvalid
		}
		score := types.CosineSimilarity(vectors[0], v)
		if math.IsNaN(score) || math.IsInf(score, 0) {
			return 0, ErrInvalid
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
		return positive, nil
	}
	return 0, nil
}
