package octointegration

import (
	"context"
	"errors"
	"math"
	"regexp"
	"slices"
	"strings"
	"unicode"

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
	pin     relaySelectionPin
	lead    [3]leadRelayAssignment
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
	comparison [3]relaySelectionPin
}

func localRelay(reason string) RelayDecision { return RelayDecision{Action: "local", Reason: reason} }

var localRequest = regexp.MustCompile(`(?:只|仅)(?:限|在|从|使用|用|看|查|查询|搜|搜索|检索|根据|参考)*(?:本库|本地|本知识库|当前知识库|内部知识库)|(?:只由你回答|你自己回答|只问你|仅由你回答)|(?:不许|不|请勿|禁止|别|无需)(?:要|用|再|需要)?(?:使用多智能体|多智能体|委派|外询|委托|咨询其他|转给|转发|转询|发给|外发|外传|询问|问|联系|调用外部|调用产品|找其他|找产品|向外|对外|发到|发送)|(?:donot|dont|never)(?:ask|contact|send|relay|forward)`)

// benignNoSendPhrase masks product-domain negative clauses like "不要发送邮件"
// so they do not falsely trigger local_only routing for external questions.
var benignNoSendPhrase = regexp.MustCompile(`(?:不许|不|请勿|禁止|别|无需)(?:要|再|需要)?(?:发送|发)(?:邮件|短信|通知|提醒)`)

// benignDistributivePhrase masks benign Chinese "...别" compounds (e.g.
// "分别", "特别", "个别", "类别", "差别", "天壤之别") with "${1}_" so words like
// "分别问" or "分别联系" do not match bare "别" negations or concatenate adjacent runes.
var benignDistributivePhrase = regexp.MustCompile(`([分特个类区识辨甄鉴告级性派离差之])别`)

func relayLocalOnly(q string) bool {
	// Evaluate only the current question. A refusal narrows this turn;
	// an internal-only opt-out neither grants nor denies a product.
	_, noExternal := types.OctoTurnRestrictions(q)
	if noExternal || strings.HasPrefix(strings.TrimSpace(q), "/") {
		return true
	}
	text := strings.Map(func(c rune) rune {
		if unicode.IsSpace(c) || unicode.IsPunct(c) || unicode.Is(unicode.Cf, c) {
			return -1
		}
		return unicode.ToLower(c)
	}, relayNormalized(q))
	cleaned := benignNoSendPhrase.ReplaceAllString(text, "")
	cleaned = benignDistributivePhrase.ReplaceAllString(cleaned, "${1}_")
	return localRequest.MatchString(cleaned) || strings.Contains(text, "localonly") || strings.Contains(text, "onlylocal")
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

var (
	explicitToolDirective  = regexp.MustCompile(`(?i)^(?:请|麻烦)?(?:帮我)?(?:使用|调用|用|通过) *(?:delegate_agent(?: *工具)?|外部(?:(?:智能体|助手)(?: *工具)?|工具))[，,：:\s]*`)
	explicitExpertRequest  = regexp.MustCompile(`(?i)^(?:请|麻烦)?(?:帮我|代我)?(分别|同时|依次|逐一|逐个|一起)?(?:问问|问一下|问|咨询|转询|询问|联系|请教|找|ask +|consult +)`)
	multiTargetDelim       = regexp.MustCompile(`(?:[、,，]\s*(?:以及|和|与|及|&|\band\b)?|&|\band\b|以及|和|与|及)`)
	multiTargetListPunct   = regexp.MustCompile(`[、,，]`)
	explicitNonTargetProse = regexp.MustCompile(`(?:如何|怎么|怎样|为什么|为何|是否|能否|请问|什么|有哪些|是什么|关于)`)
)

func relayNormalizedLines(text string) string {
	lines := strings.Split(strings.NewReplacer("\r\n", "\n", "\r", "\n").Replace(norm.NFKC.String(text)), "\n")
	for i, line := range lines {
		lines[i] = strings.ToLower(strings.Join(strings.Fields(line), " "))
	}
	return strings.TrimSpace(strings.Join(lines, "\n"))
}

func parseExplicitExpertPrefix(text string) (rest string, hasToolCue bool, hasMultiCue bool, ok bool) {
	rem := relayNormalizedLines(text)
	if prefix := explicitToolDirective.FindString(rem); prefix != "" {
		hasToolCue = true
		rem = strings.TrimSpace(strings.TrimPrefix(rem, prefix))
	}
	if strings.HasPrefix(rem, "请问") && !strings.HasPrefix(rem, "请问问") {
		return "", false, false, false
	}
	m := explicitExpertRequest.FindStringSubmatchIndex(rem)
	if m == nil {
		return "", false, false, false
	}
	if m[2] >= 0 && m[3] > m[2] {
		hasMultiCue = true
	}
	rest = strings.TrimSpace(strings.TrimLeft(rem[m[1]:], " \t\n\r:：,，"))
	return rest, hasToolCue, hasMultiCue, true
}

func hasPrefixCollision(prevSegs, names []string) bool {
	for _, prev := range prevSegs {
		for _, n := range names {
			if strings.HasPrefix(prev, n) {
				tail := prev[len(n):]
				if tail != "" && (tail[0] >= 'a' && tail[0] <= 'z' || tail[0] >= '0' && tail[0] <= '9' || tail[0] == '_') {
					return true
				}
			}
		}
	}
	return false
}

func requestedExpert(rule *RelayRule, question string) bool {
	if rule == nil {
		return false
	}
	rest, hasToolCue, hasMultiCue, ok := parseExplicitExpertPrefix(question)
	if !ok || rest == "" {
		return false
	}
	names := make([]string, 0, 1+len(rule.Aliases))
	for _, name := range append([]string{rule.Name}, rule.Aliases...) {
		if n := relayNormalized(name); n != "" {
			names = append(names, n)
		}
	}
	matchesHead := func(s string) bool {
		for _, n := range names {
			if strings.HasPrefix(s, n) && relayMentionKind(&RelayRule{Name: n}, s) == "name" {
				tail := s[len(n):]
				if tail != "" && (tail[0] >= 'a' && tail[0] <= 'z' || tail[0] >= '0' && tail[0] <= '9' || tail[0] == '_') {
					continue
				}
				return true
			}
		}
		return false
	}
	if matchesHead(rest) {
		return true
	}
	span := rest
	if idx := strings.IndexAny(span, "？?。;；\n\r"); idx >= 0 {
		span = span[:idx]
	}
	if !multiTargetDelim.MatchString(span) {
		return false
	}
	hasListPunct := multiTargetListPunct.MatchString(span)
	rawSegs := multiTargetDelim.Split(span, -1)
	prevSegs := make([]string, 0, len(rawSegs))
	for _, rawSeg := range rawSegs {
		seg := strings.TrimSpace(rawSeg)
		if seg == "" {
			break
		}
		if matchesHead(seg) {
			if !hasToolCue && !hasMultiCue && !hasListPunct && hasPrefixCollision(prevSegs, names) {
				return false
			}
			return true
		}
		if explicitNonTargetProse.MatchString(seg) {
			break
		}
		prevSegs = append(prevSegs, seg)
	}
	return false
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
		!validID(in.AgentID) || !validRelayQuestion(in.Question, in.Planner != nil) || (in.FollowupTurnID != "" && !validID(in.FollowupTurnID)) || (in.Product != "" && !relayText(in.Product, 80)) {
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
		if strategy == "explicit" && !requestedExpert(rule, in.Question) {
			if named {
				return localRelay("explicit_required"), nil
			}
			continue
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
	action := candidate.Rule.Strategy
	if a, ok := s.auth.(interface{ RelayStrategy() string }); ok && action != "local_first" && action != "local_only" {
		switch a.RelayStrategy() {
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
	revision, err := connectionRevision(db, t)
	if err != nil {
		return localRelay("unavailable"), err
	}
	if revision != t.ConnectionRevision {
		return localRelay("stale"), ErrRelayDenied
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
