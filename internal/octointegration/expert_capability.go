package octointegration

import "strings"

// expertCapability is a read-only matching projection. Never send destination,
// grants, credentials, model settings or resource IDs to a discovery model.
// A match is neither a grant nor a reference that can be executed.
type expertCapability struct {
	Name, Responsibility                                    string
	Aliases, Exclusions, PositiveExamples, NegativeExamples []string
}

func (rule RelayRule) capability() expertCapability {
	return expertCapability{
		Name: rule.Name, Responsibility: rule.Responsibility,
		Aliases: rule.Aliases, Exclusions: rule.Exclusions,
		PositiveExamples: rule.PositiveExamples, NegativeExamples: rule.NegativeExamples,
	}
}

func (e InternalExpert) capability() expertCapability {
	return expertCapability{
		Name: e.Name, Responsibility: e.Responsibility,
		PositiveExamples: e.PositiveExamples, NegativeExamples: e.NegativeExamples,
	}
}

func (rule expertCapability) match(question string) (bool, string) {
	lower := relayNormalized(question)
	topic := relayTopicPhrase(question)
	if relaySecondRequest.MatchString(lower) {
		return false, "mixed_question"
	}
	// An explicit product prefix must not bypass a blocked capability or
	// negative example. Never strip this prefix for positive discovery.
	withoutName := rule.relayUnprefixedTopic(topic)
	for _, s := range rule.Exclusions {
		if strings.Contains(lower, relayNormalized(s)) || relayEquivalentTopic(withoutName, rule.relayUnprefixedTopic(relayTopicPhrase(s))) {
			return false, "excluded"
		}
	}
	for _, s := range rule.NegativeExamples {
		if strings.EqualFold(question, s) || relayEquivalentTopic(withoutName, rule.relayUnprefixedTopic(relayTopicPhrase(s))) {
			return false, "negative_example"
		}
	}
	for _, s := range rule.PositiveExamples {
		if strings.EqualFold(question, s) {
			return true, "positive_example"
		}
	}
	if kind := rule.mention(question); kind != "" {
		return true, kind
	}
	if rule.coversRelayTopic(topic) {
		return true, "capability"
	}
	return false, "no_match"
}
