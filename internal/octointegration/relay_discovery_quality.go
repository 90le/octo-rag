package octointegration

import "time"

// RelayQualityWindow is provided by a trusted reviewer integration, never
// decoded from a question or model output. It may only break a semantic tie:
// explicit requests and homonyms always retain their clarification rules.
// octo_quality_reviews contains moderation dispositions and model findings
// for a whole answer, not attributed human judgments of a product subquestion.
// Never synthesize votes from those, receipt counts or document retests.
type RelayQualityWindow struct {
	Category string
	Samples  []RelayQualitySample
}

// RelayQualitySample records one versioned assessment for a subquestion.
type RelayQualitySample struct {
	TenantID                                   uint64
	ScopeID, TargetID, Category, SubquestionID string
	Revision                                   int64
	Observed                                   time.Time
	Real, Cancelled, Disputed                  bool
	Useful, OffTopic                           *bool
}

type relayRatings struct{ useful, offTopic, usefulN, offTopicN int }

func (w RelayQualityWindow) ratings(tenant uint64, scope string, now time.Time, c relayRuleView) relayRatings {
	// Conflicting judgments require review. Count identical repeats once.
	type vote struct{ yes, no bool }
	type votes struct{ useful, offTopic vote }
	record := func(v *vote, b *bool) {
		if b == nil {
			return
		}
		if *b {
			v.yes = true
		} else {
			v.no = true
		}
	}
	seen := map[string]votes{}
	for _, s := range w.Samples {
		if s.TenantID != tenant || s.ScopeID != scope || s.Category != w.Category || s.TargetID != c.ID || s.Revision != c.Revision || s.SubquestionID == "" || !s.Real || s.Observed.Before(now.Add(-30*24*time.Hour)) || s.Observed.After(now) {
			continue
		}
		v := seen[s.SubquestionID]
		if s.Disputed || s.Cancelled {
			v = votes{vote{true, true}, vote{true, true}}
		}
		record(&v.useful, s.Useful)
		record(&v.offTopic, s.OffTopic)
		seen[s.SubquestionID] = v
	}
	var r relayRatings
	for _, v := range seen {
		if v.useful.yes != v.useful.no {
			r.usefulN++
			if v.useful.yes {
				r.useful++
			}
		}
		if v.offTopic.yes != v.offTopic.no {
			r.offTopicN++
			if v.offTopic.yes {
				r.offTopic++
			}
		}
	}
	return r
}

func (w RelayQualityWindow) prefer(tenant uint64, scope string, now time.Time, matches []relayRuleView) []relayRuleView {
	if w.Category == "" || len(matches) < 2 {
		return matches
	}
	best := -1
	tied := false
	var current relayRatings
	for i, c := range matches {
		r := w.ratings(tenant, scope, now, c)
		if r.usefulN < 10 || r.offTopicN < 10 {
			return matches
		}
		diff := r.useful*current.usefulN - current.useful*r.usefulN
		if diff == 0 {
			diff = current.offTopic*r.offTopicN - r.offTopic*current.offTopicN
		}
		if best < 0 || diff > 0 {
			best, current, tied = i, r, false
		} else if diff == 0 {
			tied = true
		}
	}
	if tied {
		return matches
	}
	return matches[best : best+1]
}
