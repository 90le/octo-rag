package octointegration

import (
	"cmp"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"golang.org/x/text/unicode/norm"
)

const maxRelayCards = 12

var (
	relayParen      = regexp.MustCompile(`\(([^()]{1,100})\)`)
	relayStandalone = regexp.MustCompile(`^[\p{Han}]{2,12}$`)
	relayCode       = regexp.MustCompile(`^[a-zA-Z][a-zA-Z0-9_-]{1,30}$`)
	relayWord       = regexp.MustCompile(`[a-z][a-z0-9_-]+`)
	// Carry a negation across a list, but stop before affirmative wording
	// such as "排除 AXM，改用 TQV" or "不是 AXM 而是 TQV".
	relayExclude       = regexp.MustCompile(`(?:不是|而非|排除|不含|不要用|除去|不包括|\bexcept\b|\bnot\b) *["'“「]*(?:[\p{L}\p{N}_-]+["'”」]* *(?:和|与|或|以及|及|、|,|/|&|\band\b|\bor\b) *["'“「]*)*$`)
	relayBotIdentifier = regexp.MustCompile(`(?i)[a-z0-9_-]+_bot\b`)
)

// Derived names are discovery hints, never persisted aliases or destinations.
// Only complete, delimited codes count; arbitrary substrings of prose do not.
func discoveryCapability(rule *RelayRule) expertCapability {
	capability := rule.capability()
	capability.Aliases = slices.Clone(capability.Aliases)
	description := norm.NFKC.String(rule.Responsibility)
	parts := relayTopicSeparator.Split(description, -1)
	// Preserve an independently listed business name, including a long
	// name immediately followed by a parenthesized abbreviation. Do not
	// turn the whole sentence or a fragment into a destination.
	for _, part := range parts {
		name, _, bracketed := strings.Cut(part, "(")
		name = strings.TrimSpace(name)
		listed := len(parts) > 1 || bracketed
		if (relayCode.MatchString(name) || listed && relayStandalone.MatchString(name) && !relayGenericTopic.MatchString(name)) && !capability.namesProduct(name) {
			capability.Aliases = append(capability.Aliases, name)
		}
	}
	for _, found := range relayParen.FindAllStringSubmatch(description, -1) {
		for _, s := range strings.FieldsFunc(found[1], func(r rune) bool { return unicode.IsSpace(r) || strings.ContainsRune(",/、;|", r) }) {
			if relayCode.MatchString(s) && !capability.namesProduct(s) {
				capability.Aliases = append(capability.Aliases, s)
			}
		}
	}
	return capability
}

func (c expertCapability) namesProduct(name string) bool {
	return relayProductMatches(&RelayRule{Name: c.Name, Aliases: c.Aliases}, name)
}

func (c expertCapability) named(question string) (bool, bool) {
	text := relayNormalized(question)
	word := func(b byte) bool { return b >= 'a' && b <= 'z' || b >= '0' && b <= '9' || b == '_' }
	named := false
	for _, s := range append([]string{c.Name}, c.Aliases...) {
		needle := relayNormalized(s)
		if needle == "" {
			continue
		}
		for start := 0; start < len(text); {
			at := strings.Index(text[start:], needle)
			if at < 0 {
				break
			}
			at += start
			end := at + len(needle)
			start = end
			// Keep the same token boundaries as expertCapability.mention.
			if at > 0 && word(needle[0]) && word(text[at-1]) ||
				end < len(text) && word(needle[len(needle)-1]) && word(text[end]) {
				continue
			}
			// An explicit exclusion wins even after an earlier mention.
			if relayExclude.MatchString(text[:at]) {
				return false, true
			}
			named = true
		}
	}
	return named, false
}

// A one-character substitution or transposition may be a different product.
// Never silently correct a short code and give it an external audience.
func (c expertCapability) nearCode(question string) bool {
	for _, code := range append([]string{c.Name}, c.Aliases...) {
		code = relayNormalized(code)
		if !relayCode.MatchString(code) || len(code) < 3 {
			continue
		}
		for _, word := range relayWord.FindAllString(relayNormalized(question), -1) {
			if len(word) != len(code) || word == code {
				continue
			}
			first, second, count := -1, -1, 0
			for i := range len(code) {
				if word[i] != code[i] {
					if count == 0 {
						first = i
					} else {
						second = i
					}
					count++
				}
			}
			if count == 1 || count == 2 && code[first] == word[second] && code[second] == word[first] {
				return true
			}
		}
	}
	return false
}

type relayCandidate struct {
	view       relayRuleView
	target     RelayTarget
	capability expertCapability
	named      bool
	score      int
}

// Preserve complete user terms in the input. Lexical overlap only prioritizes
// examples and reduces a large directory. The entry model makes the semantic
// decision, including for queries with no product name or exact shared verb.
func relayRelevance(question, text string) int {
	n := 0
	prev := rune(0)
	for _, r := range relayNormalized(text) {
		if unicode.Is(unicode.Han, r) {
			if prev != 0 && strings.Contains(question, string([]rune{prev, r})) {
				n++
			}
			prev = r
		} else {
			prev = 0
		}
	}
	for _, word := range relayWord.FindAllString(relayNormalized(text), -1) {
		if (expertCapability{Name: word}).mention(question) != "" {
			n += 2
		}
	}
	return n
}

func (c expertCapability) blocksRelayQuestion(original string) bool {
	check := relayNormalized(original)
	if explicitExpertRequest.MatchString(check) && !strings.HasPrefix(check, "请问") {
		check = strings.TrimSpace(explicitExpertRequest.ReplaceAllString(check, ""))
	}
	// Clause boundaries can narrow disclosure, never prove intent. Keep the
	// entire original question for the model, including punctuation and examples.
	clauses := strings.FieldsFunc(original, func(r rune) bool { return strings.ContainsRune("？！?!。;；\r\n", r) })
	return c.exclusion(check) != "" || slices.ContainsFunc(clauses, func(part string) bool {
		return c.exclusion(strings.TrimSpace(part)) != ""
	})
}

func recallRelay(in RelayRouteInput, role, strategy, group string, catalog []relayRuleRow) ([]relayCandidate, RelayDecision, error) {
	var candidates []relayCandidate
	question := relayNormalized(in.Question)
	explicit := explicitExpertRequest.MatchString(question) && !strings.HasPrefix(question, "请问")
	var named int
	var near bool
	for _, row := range catalog {
		view, err := row.view()
		if err != nil {
			return nil, localRelay("unavailable"), err
		}
		rule := view.Rule
		if rule == nil {
			continue
		}
		capability := discoveryCapability(rule)
		mentioned, excluded := capability.named(question)
		if excluded {
			continue
		}
		if in.Product != "" {
			if !capability.namesProduct(in.Product) {
				continue
			}
			mentioned = true
		}
		if strategy == "explicit" || explicit {
			if !explicit || !requestedExpert(&RelayRule{Name: rule.Name, Aliases: capability.Aliases}, in.Question) {
				continue
			}
		}
		if !view.Enabled || view.GroupID == group || rule.Strategy == "local_only" ||
			!slices.Contains(rule.ScopeIDs, in.Origin.ScopeID) || !slices.Contains(rule.Roles, role) {
			if mentioned {
				return nil, localRelay("unavailable"), nil
			}
			continue
		}
		if capability.blocksRelayQuestion(in.Question) {
			if mentioned {
				return nil, localRelay("unavailable"), nil
			}
			continue
		}
		if !relayCardSafe(capability) {
			if mentioned {
				return nil, localRelay("unavailable"), nil
			}
			continue
		}
		if mentioned {
			named++
		} else if capability.nearCode(question) {
			near = true
		}
		score := relayRelevance(question, rule.Responsibility)
		for _, example := range rule.PositiveExamples {
			score = max(score, relayRelevance(question, example))
		}
		candidates = append(candidates, relayCandidate{view, row.RelayTarget, capability, mentioned, score})
	}
	if len(candidates) == 0 {
		if strategy == "explicit" || explicit {
			return nil, localRelay("explicit_required"), nil
		}
		return nil, localRelay("no_match"), nil
	}
	ambiguous := RelayDecision{Action: "clarify", Reason: "ambiguous"}
	if named == 0 && near {
		return nil, ambiguous, nil
	}
	if named > 0 {
		candidates = slices.DeleteFunc(candidates, func(c relayCandidate) bool { return !c.named })
		if named > 3 || named > 1 && len(ExpertComparison(in.Question)) == 0 && !strings.ContainsAny(in.Question, ";；\n") {
			return nil, ambiguous, nil
		}
	}
	slices.SortStableFunc(candidates, func(a, b relayCandidate) int { return cmp.Compare(b.score, a.score) })
	if len(candidates) > maxRelayCards {
		if candidates[maxRelayCards-1].score == candidates[maxRelayCards].score {
			// Remove tied low-relevance entries together or ask for a business line.
			cut := candidates[maxRelayCards].score
			candidates = slices.DeleteFunc(candidates, func(c relayCandidate) bool { return c.score <= cut })
			if len(candidates) < 2 {
				return nil, ambiguous, nil
			}
		} else {
			candidates = candidates[:maxRelayCards]
		}
	}
	return candidates, RelayDecision{}, nil
}

func relayCardSafe(c expertCapability) bool {
	for _, field := range []string{c.Name, c.Responsibility} {
		if !RelayDisclosureSafe(field, false) || relayBotIdentifier.MatchString(field) {
			return false
		}
	}
	return true
}

func relayClip(text string, n int) string {
	if utf8.RuneCountInString(text) <= n {
		return text
	}
	return string([]rune(text)[:n]) + "…"
}

func relayCardItems(question string, items []string, limit int) []string {
	var out []string
	for _, item := range items {
		if !RelayDisclosureSafe(item, false) || relayBotIdentifier.MatchString(item) {
			continue
		}
		out = append(out, relayClip(item, 80))
	}
	slices.SortStableFunc(out, func(a, b string) int {
		return cmp.Compare(relayRelevance(question, b), relayRelevance(question, a))
	})
	return out[:min(limit, len(out))]
}

func (candidate relayCandidate) card(in RelayRouteInput) RelayCandidateCard {
	c := candidate.capability
	q := relayNormalized(in.Question)
	t := candidate.target
	ref := relayDigest(strconv.FormatUint(t.TenantID, 10), t.ID, strconv.FormatInt(t.Revision, 10),
		in.AgentID, in.Origin.UserID, in.Origin.ScopeID, in.Origin.SessionID, in.Origin.ChannelID, in.Question)
	card := c.brief(q)
	card.Ref = "c" + ref[:16]
	card.Continuation = in.FollowupTurnID != "" && !candidate.named
	return card
}

func (c expertCapability) brief(q string) RelayCandidateCard {
	return RelayCandidateCard{
		Name: c.Name, Aliases: relayCardItems(q, c.Aliases, 8),
		Responsibility: relayClip(c.Responsibility, 200),
		Examples:       relayCardItems(q, c.PositiveExamples, 2), Exclusions: relayCardItems(q, c.Exclusions, 3),
		NegativeExamples: relayCardItems(q, c.NegativeExamples, 2),
	}
}
