package octointegration

import (
	"context"
	"maps"
	"slices"
	"time"
)

// Only static workspace policy can be checked without a live IM subject.
// A preview can neither verify a real membership nor access a transport.
type relayPreviewAuthority struct {
	tenant                uint64
	origin                RelayOrigin
	agent, role, strategy string
	ids                   []string
}

func (a relayPreviewAuthority) CheckRelay(context.Context, RelayTarget, *RelayOrigin, string) error {
	return ErrRelayDenied
}
func (a relayPreviewAuthority) RelayStrategy() string { return a.strategy }
func (a relayPreviewAuthority) AllowedRelayTargets(_ context.Context, tenant uint64, o RelayOrigin, agent string) (string, []string, error) {
	if tenant != a.tenant || o != a.origin || agent != a.agent {
		return "", nil, ErrRelayDenied
	}
	return a.role, a.ids, nil
}

type relayPreviewCandidate struct {
	Name     string `json:"name"`
	Revision int64  `json:"revision"`
	Reason   string `json:"reason"`
	Selected bool   `json:"selected"`
}

type relayPreviewComparison struct {
	Action        string                  `json:"action"`
	Reason        string                  `json:"reason"`
	Strategy      string                  `json:"strategy"`
	Authorization string                  `json:"authorization"`
	Health        string                  `json:"health"`
	Candidates    []relayPreviewCandidate `json:"candidates"`
}

func (s *Store) compareRelayRules(ctx context.Context, tenant uint64, view relayRuleView, scopeID, role, q string, localOnly bool) relayPreviewComparison {
	unknown := relayPreviewComparison{Action: "unknown", Reason: "unknown", Strategy: "unknown", Authorization: "unknown", Health: "unknown", Candidates: []relayPreviewCandidate{}}
	out := unknown
	if localOnly || relayLocalOnly(q) {
		out.Action, out.Reason = "local", "local_only"
		return out
	}
	if !RelayDisclosureSafe(q, true) {
		out.Action, out.Reason = "local", "unsafe_question"
		return out
	}
	db := s.db.WithContext(ctx)
	var scope Scope
	if verifiedRelayScopes(db, tenant).Where("id=?", scopeID).Take(&scope).Error != nil {
		return unknown
	}
	sources, err := verifiedSourceBindings(db, tenant, []Scope{scope}, false)
	if err != nil || len(sources) != 1 {
		return unknown
	}
	source := sources[0]
	permit, strategy, err := s.ExpertRestrictions(ctx, tenant, source.agent, scopeID)
	if err != nil {
		return unknown
	}
	out.Strategy = strategy
	if strategy == "local_only" {
		out.Action, out.Reason = "local", "local_only"
		return out
	}
	eligible, err := s.ExpertBindings(ctx, tenant, scopeID, role, permit, q)
	if err != nil {
		return unknown
	}
	if t, ok := eligible[view.ID]; !ok || t.Revision != view.Revision {
		out.Action, out.Reason = "local", "unavailable"
		return out
	}
	authority := relayPreviewAuthority{tenant: tenant, origin: RelayOrigin{ChannelID: source.channel, ScopeID: scopeID, SessionID: "preview", UserID: "preview", Generation: 1}, agent: source.agent, role: role, strategy: strategy, ids: slices.Sorted(maps.Keys(eligible))}
	store := s.Relay(authority)
	decision, err := store.Route(ctx, tenant, RelayRouteInput{Origin: authority.origin, AgentID: source.agent, Question: q})
	if err != nil {
		return unknown
	}
	out.Action, out.Reason = decision.Action, decision.Reason
	if decision.Action == "local" {
		return out
	}
	catalog, sourceGroup, err := store.relayCatalog(ctx, tenant, scopeID, authority.ids)
	if err != nil || sourceGroup != scope.GroupID {
		return unknown
	}
	for _, entry := range catalog {
		current, err := entry.view()
		if err != nil || eligible[current.ID] != entry.RelayTarget {
			return unknown
		}
		rule := current.Rule
		if rule == nil || rule.expired(time.Now()) || !current.Enabled || current.GroupID == sourceGroup {
			continue
		}
		if (strategy == "explicit" || relayDirected.MatchString(relayNormalized(q))) && !requestedExpert(rule, q) {
			continue
		}
		match, why := rule.preview(q, scopeID, role, false)
		if !match {
			continue
		}
		expert := productExpert{background: rule.BusinessContext}
		if _, err := expert.PrepareQuestion(q); err != nil {
			out.Action, out.Reason = "local", "unsafe_question"
			out.Candidates = []relayPreviewCandidate{}
			return out
		}
		out.Candidates = append(out.Candidates, relayPreviewCandidate{Name: rule.Name, Revision: current.Revision, Reason: why, Selected: decision.TargetID == current.ID})
	}
	// Do not return stale candidates if a policy, registration, or source
	// changed between the rule read and the comparison.
	var refreshed Scope
	if verifiedRelayScopes(db, tenant).Where("id=?", scopeID).Take(&refreshed).Error != nil || refreshed.AccountID != scope.AccountID || refreshed.GroupID != scope.GroupID || refreshed.SubareaID != scope.SubareaID {
		return unknown
	}
	verify, err := verifiedSourceBindings(db, tenant, []Scope{refreshed}, false)
	if err != nil || !slices.Equal(sources, verify) {
		return unknown
	}
	nowPermit, nowStrategy, err := s.ExpertRestrictions(ctx, tenant, source.agent, scopeID)
	if err != nil || nowStrategy != strategy {
		return unknown
	}
	current, err := s.ExpertBindings(ctx, tenant, scopeID, role, nowPermit, q)
	if err != nil || !maps.Equal(eligible, current) {
		return unknown
	}
	return out
}
