package octointegration

import (
	"context"
	"regexp"
	"slices"
	"strings"
	"unicode"

	"golang.org/x/text/unicode/norm"
)

// Omitted conditions can veto an excerpt. They never choose an expert or
// decide the number of assignments.
var leadQualifier = regexp.MustCompile(`(?i)不|别|勿|禁|无须|无需|除|仅|只|限|忽略|改为|而非|截至|截止|之前|之后|最新|当前|现在|目前|今天|明天|昨天|去年|今年|明年|\d{4}|\b(?:not|no|never|don't|only|except|exclude|before|after|today|yesterday|until|current|latest)\b`)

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
// remove a condition, identity, time bound, refusal or action from a request.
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
	for _, omitted := range []string{canonical(original[:start]), canonical(original[end:])} {
		if leadQualifier.MatchString(omitted) || relayPeriod.MatchString(omitted) ||
			relayScopeProject.MatchString(omitted) || relayOperation.MatchString(omitted) {
			return "", false
		}
	}
	return original[start:end], true
}

// LeadRelayExcerpt resolves a model selection to native text. A model may
// punctuate an excerpt when turning it into a standalone question. Never
// send its rewrite, or apply compatibility folding to business identifiers.
func LeadRelayExcerpt(original, proposed string) (string, bool) {
	proposed = strings.TrimSpace(proposed)
	if proposed == "" {
		return "", false
	}
	native := strings.TrimSpace(original)
	const terminal = "。？！?!"
	trim := func(s string) string { return strings.TrimSpace(strings.TrimRight(s, terminal)) }
	core := trim(proposed)
	if core == "" {
		return "", false
	}
	if trim(native) == core && ValidLeadRelayQuestion(original, native) {
		return native, true
	}
	if ValidLeadRelayQuestion(original, proposed) {
		return proposed, true
	}
	if proposed != core && ValidLeadRelayQuestion(original, core) {
		return core, true
	}
	return "", false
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

type leadRelayAssignment struct {
	target   RelayTarget
	question string
}

// Scope, role and target eligibility are checked by the channel. This gate
// can remove a card, never elect a recipient on the basis of a lexical hit.
func (c expertCapability) permitsLead(strategy, question string) bool {
	_, excluded := c.named(question)
	if excluded || strategy == "local_only" || !relayCardSafe(c) || c.blocksRelayQuestion(question) {
		return false
	}
	return strategy != "explicit" || requestedExpert(&RelayRule{Name: c.Name, Aliases: c.Aliases}, question)
}

// BindLeadRelay binds a single delegation using the same checks as a batch.
func (in *RelayRouteInput) BindLeadRelay(target RelayTarget, question string) error {
	return in.BindLeadRelays([]RelayTarget{target}, []string{question})
}

// BindLeadRelays is called only after resolving opaque receipt-local references
// to authorized target snapshots. A binding cannot choose another destination,
// change the task, or cause the discovery model to run during reauthorization.
func (in *RelayRouteInput) BindLeadRelays(targets []RelayTarget, questions []string) error {
	var assignments [3]leadRelayAssignment
	if in.LocalOnly || len(targets) == 0 || len(targets) > len(assignments) || len(targets) != len(questions) || in.lead[0].target.ID != "" {
		return ErrRelayDenied
	}
	for i, t := range targets {
		q := strings.TrimSpace(questions[i])
		if !t.Enabled || t.Revision < 1 || t.TenantID == 0 || !validID(t.ID) || !ValidLeadRelayQuestion(in.Question, q) {
			return ErrRelayDenied
		}
		start := strings.Index(in.Question, q)
		for _, prev := range assignments[:i] {
			other := strings.Index(in.Question, prev.question)
			if prev.target.ID == t.ID || prev.target.TenantID != t.TenantID ||
				start < other+len(prev.question) && other < start+len(q) {
				return ErrRelayDenied
			}
		}
		assignments[i] = leadRelayAssignment{target: t, question: q}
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
	decision := RelayDecision{Action: "clarify", Reason: "compare"}
	for i, task := range in.lead {
		if task.target.ID == "" {
			break
		}
		single := in.lead[1].target.ID == ""
		if single && task.question != in.Question || !single && !ValidLeadRelayQuestion(in.Question, task.question) {
			return localRelay("unavailable"), ErrRelayDenied
		}
		var selected relayRuleView
		var near, selectedNamed bool
		for _, row := range catalog {
			view, err := row.view()
			if err != nil || view.Rule == nil {
				return localRelay("unavailable"), ErrRelayDenied
			}
			c := discoveryCapability(view.Rule)
			near = near || c.nearCode(task.question)
			if row.RelayTarget != task.target {
				if named, _ := c.named(task.question); named {
					return localRelay("different_product"), ErrRelayDenied
				}
				continue
			}
			if !view.Enabled || view.GroupID == group || view.Rule.Strategy == "local_only" ||
				!slices.Contains(view.Rule.ScopeIDs, in.Origin.ScopeID) || !slices.Contains(view.Rule.Roles, role) ||
				!c.permitsLead(strategy, task.question) {
				return localRelay("unavailable"), ErrRelayDenied
			}
			selected = view
			selectedNamed, _ = c.named(task.question)
		}
		if selected.Rule == nil || near && !selectedNamed || auth.CheckRelayOrigin(ctx, task.target, in.Origin) != nil {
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
