package octointegration

import (
	"context"
	"regexp"
	"slices"
	"strings"
	"unicode"

	"github.com/Tencent/WeKnora/internal/types"
	"golang.org/x/text/unicode/norm"
)

// Map a model-selected interval back to native bytes. Refuse a cut through a
// normalization segment (including a compatibility expansion) or identifier.
// No sentence splitting: a task can span examples and need not end in a mark.
func nativeLeadInterval(original, full, folded string) (int, int, bool) {
	from := strings.Index(full, folded)
	if from < 0 || from != strings.LastIndex(full, folded) || strings.IndexFunc(folded, unicode.IsLetter) < 0 {
		return 0, 0, false
	}
	to := from + len(folded)
	word := func(c byte) bool {
		return c >= '0' && c <= '9' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c == '_' || c == '-'
	}
	if from > 0 && word(full[from-1]) && word(full[from]) || to < len(full) && word(full[to-1]) && word(full[to]) {
		return 0, 0, false
	}
	offset, start, space := 0, -1, false
	for i := 0; i < len(original); {
		n := norm.NFKC.NextBoundaryInString(original[i:], true)
		if n <= 0 {
			break
		}
		segment := norm.NFKC.String(original[i : i+n])
		if strings.TrimSpace(segment) == "" {
			space = offset > 0
			i += n
			continue
		}
		if space {
			offset++
			space = false
		}
		if offset == from {
			start = i
		}
		offset += len(segment)
		i += n
		if offset == to && start >= 0 {
			return start, i, true
		}
	}
	return 0, 0, false
}

// ResolveLeadRelayQuestion restores the unique native text after the
// transport's compatibility folding. Never send arbitrary generated text or
// strip a mandate precondition from a request.
func ResolveLeadRelayQuestion(original, folded string) (string, bool) {
	original = strings.TrimSpace(original)
	intent := RelayQuestionIntent(original)
	if folded == "" || (intent != RelayConsult && intent != RelayRequest) {
		return "", false
	}
	canonical := func(s string) string { return strings.Join(strings.Fields(norm.NFKC.String(s)), " ") }
	full := canonical(original)
	if full == folded {
		return original, true
	}
	if intent != RelayConsult || RelayQuestionIntent(folded) != RelayConsult {
		return "", false
	}
	start, end, ok := nativeLeadInterval(original, full, folded)
	if !ok || canonical(original[start:end]) != folded {
		return "", false
	}
	if RequiresIntactMandate(original, original[start:end]) {
		return "", false
	}
	return original[start:end], true
}

// ValidLeadRelayQuestion rejects even visually similar substitutions (e.g.
// superscripts). Only the adapter, after validation, can use folded text.
func ValidLeadRelayQuestion(original, proposed string) bool {
	folded, err := relayPlainText(proposed)
	if err != nil {
		return false
	}
	native, ok := ResolveLeadRelayQuestion(original, folded)
	return ok && native == proposed
}

// LeadRelayQuestion is the compatibility path for informational tasks.
// A generated question never supplies authorization for a remote action.
func LeadRelayQuestion(original, proposed string) (string, bool) {
	return AuthorizeLeadRelay(original, proposed, RelayConsult, "")
}

// Match only explicit constraints on authority. A product's coverage
// (for example, "仅在北京可用") is not an authorization condition. Compare
// the omitted text, so a preserved condition is not treated as a new one.
var mandateBoundary = regexp.MustCompile(`(?i)(?:先等(?:我|通知)|(?:先|等待?|需|须|未|除非|仅在|征得|取得).{0,24}(?:批准|审批|同意|许可|授权|确认)(?:后|才|再|方可|之前|前|不得)|(?:确认|批准|审批|同意|许可|授权)(?:之后|后才|后再|方可)|(?:暂勿|暂不|不要|不得|禁止)(?:执行|办理|提交|操作)|onlyafterapproval|notuntilapproved|unlessapproved|waitforapproval|donotexecute)`)

// A detached scope qualifier after an instruction cannot be discarded.
// This check is for a literal cut, not for routing or topic classification.
var detachedScope = regexp.MustCompile(`^(?:仅限|只限|限于|限期|不得晚于|不得早于)`)

// RequiresIntactMandate prevents a change of tool label from silently
// stripping the employee's precondition. It never grants permission.
func RequiresIntactMandate(original, proposed string) bool {
	full, part := leadDisclosureKey(original), leadDisclosureKey(proposed)
	if part == "" || full == part {
		return false
	}
	for _, condition := range mandateBoundary.FindAllString(full, -1) {
		if !strings.Contains(part, condition) {
			return true
		}
	}
	rest, cut := strings.CutPrefix(full, part)
	return cut && detachedScope.MatchString(rest)
}

// AuthorizeLeadRelay checks an explicit task envelope. The caller binds
// authorization to the employee's immutable original, never the model's
// proposal. Each action must preserve an independently verifiable employee instruction.
func AuthorizeLeadRelay(original, proposed, intent, authorization string) (string, bool) {
	original, proposed = strings.TrimSpace(original), strings.TrimSpace(proposed)
	if RelayQuestionIntent(original) == "" {
		return "", false
	}
	switch intent {
	case RelayRequest:
		if strings.TrimSpace(authorization) != original {
			return "", false
		}
		if proposed == "" || sameRequestText(original, proposed) {
			return original, true
		}
		// A sentence boundary cannot prove that surrounding conditions are unrelated.
		return "", false
	case "", RelayConsult:
		// The Lead may compose a task in its own voice, but cannot introduce
		// a new first-person delegation as if it were quoted from the employee.
		// Check agency, not business verbs, tool selection or punctuation.
		proposed = strings.TrimSpace(stripTurnRestrictionOutbound(proposed))
		if strings.Join(strings.Fields(original), "") != strings.Join(strings.Fields(proposed), "") && claimsEmployeeVoice(original, proposed) {
			return "", false
		}
		if RequiresIntactMandate(original, proposed) || authorization != "" || RelayQuestionIntent(proposed) == "" || strings.IndexFunc(proposed, func(r rune) bool { return unicode.IsLetter(r) || unicode.IsNumber(r) }) < 0 {
			return "", false
		}
		return proposed, true
	default:
		return "", false
	}
}

// A request is bound to the employee's actual message. Whitespace and
// sentence endings in the model echo do not alter what is sent.
func sameRequestText(original, echo string) bool {
	normalize := func(s string) string {
		return strings.TrimRight(strings.Join(strings.Fields(s), " "), "。！？!?")
	}
	return normalize(original) == normalize(echo)
}

// IndependentLeadTasks is also used for sequential additions. This text
// receipt has no separate trusted grants for individual actions. A second
// task cannot consume or share a request, even under a different intent.
func IndependentLeadTasks(original, a, intentA, b, intentB string) bool {
	if intentA == RelayRequest || intentB == RelayRequest {
		return false
	}
	body, x, y := leadDisclosureKey(original), leadDisclosureKey(a), leadDisclosureKey(b)
	return body != "" && x != "" && y != "" && !strings.Contains(y, body)
}

func claimsEmployeeVoice(_, text string) bool {
	for _, line := range strings.FieldsFunc(text, func(r rune) bool { return r == '\n' || r == '\r' }) {
		if employeeAssertion.MatchString(strings.Join(strings.Fields(strings.ToLower(norm.NFKC.String(line))), "")) {
			return true
		}
	}
	return false
}

// Compare disclosure boundaries only. Do not infer subjects or task counts.
func leadDisclosureKey(text string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsSpace(r) || unicode.IsPunct(r) {
			return -1
		}
		return unicode.ToLower(r)
	}, norm.NFKC.String(text))
}

// LeadToolAssignment is the external wire shape. Internal template IDs
// are not part of this contract. Prepare has no network or storage access.
type LeadToolAssignment struct {
	Ref           string `json:"ref"`
	Question      string `json:"question"`
	Intent        string `json:"intent"`
	ContinueTopic bool   `json:"continue_topic"`
}

// Prepare checks the external reference format and the scope of the question.
// The caller must still resolve the reference against the current turn.
func (a LeadToolAssignment) Prepare(original, authorization string) (string, bool) {
	if strings.TrimSpace(a.Ref) == "" || strings.HasPrefix(a.Ref, "internal:") || (a.Intent == RelayRequest && a.ContinueTopic) {
		return "", false
	}
	return AuthorizeLeadRelay(original, a.Question, a.Intent, authorization)
}

type leadRelayAssignment struct {
	target             RelayTarget
	original, question string
	intent             string
}

// Scope, role and target eligibility are checked by the channel. This gate
// can remove a card, never elect a recipient on the basis of a lexical hit.
func (c expertCapability) permitsLead(strategy, question string) bool {
	_, excluded := c.named(question)
	if excluded || NormalizeExpertStrategy(strategy) == "local_only" || !relayCardSafe(c) {
		return false
	}
	return true
}

// BindLeadRelay binds a single delegation using the same checks as a batch.
func (in *RelayRouteInput) BindLeadRelay(target RelayTarget, question string) error {
	return in.BindLeadRelays([]RelayTarget{target}, []string{question})
}

// BindLeadRelays is called only after resolving opaque receipt-local references
// to authorized target snapshots. A binding cannot choose another destination,
// change the task, or cause the discovery model to run during reauthorization.
func (in *RelayRouteInput) BindLeadRelays(targets []RelayTarget, questions []string) error {
	return in.BindLeadTasks(targets, questions, make([]string, len(questions)), make([]string, len(questions)))
}

// BindLeadTasks binds the Lead's declarations to the already-authorized
// recipient snapshots. A request must be separately authorized and cannot be broadcast.
func (in *RelayRouteInput) BindLeadTasks(targets []RelayTarget, questions, intents, authorizations []string) error {
	if len(intents) != len(targets) || len(authorizations) != len(targets) {
		return ErrRelayDenied
	}
	maxBatch, ok := in.effectiveMaxBatch()
	if !ok {
		return ErrRelayDenied
	}
	var assignments [types.MaxExternalMaxBatch]leadRelayAssignment
	if in.LocalOnly || len(targets) == 0 || len(targets) > maxBatch || len(targets) != len(questions) || in.lead[0].target.ID != "" {
		return ErrRelayDenied
	}
	for i, t := range targets {
		q, valid := AuthorizeLeadRelay(in.Question, questions[i], intents[i], authorizations[i])
		if !t.Enabled || t.Revision < 1 || t.TenantID == 0 || !validID(t.ID) || !valid {
			return ErrRelayDenied
		}
		body := leadDisclosureKey(q)
		if len(targets) > 1 && strings.Contains(body, leadDisclosureKey(in.Question)) {
			return ErrRelayDenied
		}
		// Shared context, identical short/common questions across distinct targets,
		// and overlapping phrases are legitimate. Reject duplicate per-target work
		// and whole-message broadcasts, not cross-target identical sub-questions.
		for _, prev := range assignments[:i] {
			if prev.target.ID == t.ID || prev.target.TenantID != t.TenantID || !IndependentLeadTasks(in.Question, q, intents[i], prev.question, prev.intent) {
				return ErrRelayDenied
			}
		}
		assignments[i] = leadRelayAssignment{target: t, original: in.Question, question: q, intent: intents[i]}
	}
	in.lead = assignments
	in.Planner = NewRelayPlanner(nil)
	if len(targets) == 1 {
		in.Question = assignments[0].question
	}
	return nil
}

func (s *RelayStore) routeLead(ctx context.Context, tenant uint64, in RelayRouteInput, role, strategy string, catalog []relayRuleRow, group string) (RelayDecision, error) {
	auth, ok := s.auth.(relayDiscoveryAuthority)
	if !ok || group == "" || ctx.Err() != nil {
		return localRelay("unavailable"), ErrRelayDenied
	}
	maxBatch, validBatch := effectiveRelayMaxBatch(ctx, in.ExternalMaxBatch)
	if !validBatch {
		return localRelay("unavailable"), ErrRelayDenied
	}
	decision := RelayDecision{Action: "clarify", Reason: "compare"}
	for i, task := range in.lead {
		if task.target.ID == "" {
			break
		}
		if i >= maxBatch {
			return localRelay("unavailable"), ErrRelayDenied
		}
		single := in.lead[1].target.ID == ""
		if single && task.question != in.Question || !single && task.original != in.Question {
			return localRelay("unavailable"), ErrRelayDenied
		}
		var selected relayRuleView
		for _, row := range catalog {
			view, err := row.view()
			if err != nil || view.Rule == nil {
				return localRelay("unavailable"), ErrRelayDenied
			}
			c := discoveryCapability(view.Rule)
			if row.RelayTarget != task.target {
				// Do not forward an entire multi-recipient request to one peer.
				if named, _ := c.named(task.original); named && strings.Contains(leadDisclosureKey(task.question), leadDisclosureKey(task.original)) {
					return localRelay("different_product"), ErrRelayDenied
				}
				continue
			}
			if !view.Enabled || view.GroupID == group || view.Rule.Strategy == "local_only" ||
				!slices.Contains(view.Rule.ScopeIDs, in.Origin.ScopeID) || !slices.Contains(view.Rule.Roles, role) ||
				!c.permitsLead(strategy, task.original) {
				return localRelay("unavailable"), ErrRelayDenied
			}
			selected = view
		}
		if selected.Rule == nil || auth.CheckRelayOrigin(ctx, task.target, in.Origin) != nil {
			return localRelay("unavailable"), ErrRelayDenied
		}
		if health, ok := auth.(relayHealthAuthority); ok {
			if available, e := health.RelayAvailable(ctx, task.target); e != nil || !available {
				return localRelay("cooldown"), nil
			}
		}
		d, err := s.routeDecision(ctx, tenant, in, selected, role, "model_choice")
		if single || err != nil || !d.allowsProductPart() {
			return d, err
		}
		decision.comparison[i] = relaySelectionPin{d.TargetID, d.Revision}
	}
	return decision, nil
}
