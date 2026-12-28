package octointegration

import (
	"context"
	"encoding/json"
	"strconv"
	"strings"
	"time"

	"gorm.io/gorm"

	"github.com/Tencent/WeKnora/internal/im/octo/wire"
	"github.com/Tencent/WeKnora/internal/logger"
	"github.com/Tencent/WeKnora/internal/types"
)

// RelayBindings resolves eligible registrations by exact source and human
// role. This is a candidate list, never a substitute for live membership.
func (s *Store) RelayBindings(ctx context.Context, tenant uint64, scope, role string) (map[string]RelayTarget, error) {
	allowed, _, err := s.expertBindingsDetailed(ctx, tenant, scope, role, nil, "")
	return allowed, err
}

// ExpertBindings isolates restricted enabled targets mentioned in the question
// while preserving authorized peers. It still fails closed when auth resolution
// fails or when no authorized target remains after isolating restricted peers.
func (s *Store) ExpertBindings(ctx context.Context, tenant uint64, scope, role string, permit func(string) bool, question string) (map[string]RelayTarget, error) {
	allowed, _, err := s.ExpertBindingsWithBlocked(ctx, tenant, scope, role, permit, question)
	return allowed, err
}

// ExpertBindingsWithBlocked returns authorized targets alongside IDs of any
// enabled targets mentioned in question that were isolated by scope, role, or
// expert policy restrictions. Callers must never expose blocked IDs or names
// directly in employee-facing prompts.
func (s *Store) ExpertBindingsWithBlocked(ctx context.Context, tenant uint64, scope, role string, permit func(string) bool, question string) (map[string]RelayTarget, []string, error) {
	if permit == nil || question == "" {
		return nil, nil, ErrRelayDenied
	}
	return s.expertBindingsDetailed(ctx, tenant, scope, role, permit, question)
}

func (s *Store) expertBindingsDetailed(ctx context.Context, tenant uint64, scope, role string, permit func(string) bool, question string) (map[string]RelayTarget, []string, error) {
	out := map[string]RelayTarget{}
	var blocked []string
	if !validRelayRole(scope, role) || !validID(scope) || tenant == 0 {
		return nil, nil, ErrRelayDenied
	}
	var targets []struct {
		RelayTarget
		RuleJSON *string
	}
	db := s.db.WithContext(ctx)
	query := db.Model(&RelayTarget{}).Select("*").Where("tenant_id = ? AND enabled = ?", tenant, true)
	if err := query.Find(&targets).Error; err != nil {
		return nil, nil, err
	}
	for _, t := range targets {
		// Disabled targets must never block active targets via mention(question)
		// or corrupt legacy RuleJSON.
		if !t.Enabled {
			continue
		}
		var rule RelayRule
		if t.RuleJSON == nil || json.Unmarshal([]byte(*t.RuleJSON), &rule) != nil || !rule.valid() {
			logger.Warnf(ctx, "[Relay] skipping enabled target with invalid rule_json (scope=%s, bucket=card_invalid)", scope)
			continue
		}
		if relayBindingReason(t.RelayTarget, &rule, scope, role, permit) != "" {
			if role != relayRoleDM && question != "" && discoveryCapability(&rule).mention(question) != "" {
				logger.Warnf(ctx, "[Relay] isolated restricted enabled target (scope=%s, bucket=policy_disabled)", scope)
				blocked = append(blocked, t.ID)
			}
			continue
		}
		out[t.ID] = t.RelayTarget
	}
	if len(out) == 0 && len(blocked) > 0 {
		return nil, blocked, ErrRelayDenied
	}
	return out, blocked, nil
}

// RelayTargetAvailability summarizes non-sensitive counts for scope-level
// unavailability diagnostics without exposing target names or identities.
type RelayTargetAvailability struct {
	EnabledCount  int
	MatchingCount int
	CoolingCount  int
}

// RelayTargetAvailability counts enabled targets for tenant, how many match
// scope and agent expert restrictions (across any human role), and how many of
// those matches currently have an active health cooldown record.
func (s *Store) RelayTargetAvailability(ctx context.Context, tenant uint64, agentID, scopeID string) (RelayTargetAvailability, error) {
	var avail RelayTargetAvailability
	if tenant == 0 || !validID(agentID) || !validID(scopeID) {
		return avail, ErrRelayDenied
	}
	permit, strategy, err := s.ExpertRestrictions(ctx, tenant, agentID, scopeID)
	if err != nil {
		return avail, err
	}
	var targets []struct {
		RelayTarget
		RuleJSON *string
	}
	db := s.db.WithContext(ctx)
	if err := db.Model(&RelayTarget{}).Select("*").Where("tenant_id = ? AND enabled = ?", tenant, true).Find(&targets).Error; err != nil {
		return avail, err
	}
	avail.EnabledCount = len(targets)
	if strategy == "local_only" || len(targets) == 0 {
		return avail, nil
	}
	var matched []RelayTarget
	for _, t := range targets {
		if !t.Enabled || t.RuleJSON == nil {
			continue
		}
		var rule RelayRule
		if json.Unmarshal([]byte(*t.RuleJSON), &rule) != nil || !rule.valid() || rule.Strategy == "local_only" {
			continue
		}
		if permit != nil && !permit(t.ID) {
			continue
		}
		if !isDMScopeID(scopeID) && len(rule.ScopeIDs) > 0 && !containsExact(rule.ScopeIDs, scopeID) {
			continue
		}
		matched = append(matched, t.RelayTarget)
	}
	avail.MatchingCount = len(matched)
	if len(matched) == 0 {
		return avail, nil
	}
	now := time.Now().UnixNano()
	ids := make([]string, len(matched))
	revs := make(map[string]int64, len(matched))
	for i, t := range matched {
		ids[i] = t.ID
		revs[t.ID] = t.Revision
	}
	var healthRows []struct {
		TargetID string
		Revision int64
		Child    string
		Seq      uint32
	}
	if err := db.Table("octo_relay_claims").
		Select("target_id, revision, child, seq").
		Where("tenant_id = ? AND kind = 'health' AND target_id IN ? AND seq >= 3", tenant, ids).
		Find(&healthRows).Error; err == nil {
		cooled := make(map[string]bool, len(healthRows))
		for _, row := range healthRows {
			if revs[row.TargetID] != row.Revision || cooled[row.TargetID] {
				continue
			}
			until, parseErr := strconv.ParseInt(row.Child, 10, 64)
			if parseErr == nil && now < until {
				cooled[row.TargetID] = true
			}
		}
		avail.CoolingCount = len(cooled)
	}
	return avail, nil
}

func containsExact(items []string, want string) bool {
	for _, item := range items {
		if item == want {
			return true
		}
	}
	return false
}

func (d RelayDecision) allowsProductPart() bool {
	return d.Action == "product" || d.Action == "joint" || d.Action == "product_first"
}

// RelayCapabilitySummary projects an already authorized binding for the entry
// agent. It is untrusted descriptive data, never a grant or delivery address.
func (s *Store) RelayCapabilitySummary(ctx context.Context, t RelayTarget, strategy, original string) (string, error) {
	if !t.Enabled || t.TenantID == 0 || !validID(t.ID) || RelayQuestionIntent(original) == "" {
		return "", ErrRelayDenied
	}
	view, err := s.Relay(nil).readRule(ctx, t.TenantID, t.ID)
	if err != nil || !view.Enabled || view.Revision != t.Revision || view.Rule == nil ||
		view.Rule.Strategy == "local_only" || view.AccountID != t.AccountID || view.GroupID != t.GroupID || view.BotUID != t.BotUID {
		return "", ErrRelayDenied
	}
	c := discoveryCapability(view.Rule)
	if !c.permitsLead(strategy, original) {
		return "", ErrRelayDenied
	}
	data, err := json.Marshal(c.brief(relayNormalized(original)))
	return string(data), err
}

// RelaySender returns only the sending account pinned to the enabled revision.
// The target's own credential is neither requested nor used.
func (s *Store) RelaySender(ctx context.Context, t RelayTarget) (string, string, error) {
	if !t.Enabled || t.TenantID == 0 {
		return "", "", ErrRelayDenied
	}
	stored, err := s.Relay(nil).Target(ctx, t.TenantID, t.ID)
	if err != nil || stored != t {
		return "", "", ErrRelayDenied
	}
	c, token, err := s.connection(ctx, t.TenantID, t.AccountID)
	if err != nil {
		return "", "", err
	}
	stable, legacy, id, err := connectionRevisions(c, t.BotUID)
	if err != nil || t.ConnectionRevision == "" || (t.ConnectionRevision != stable && (legacy == "" || t.ConnectionRevision != legacy)) {
		return "", "", ErrRelayRevoked
	}
	return token, id.BotUID, nil
}

// RelayHistory identifies one delivered question, never a destination grant.
// Without a native quote, only the immediately preceding, unambiguous relay
// in this exact human session is eligible.
type RelayHistory struct {
	Generation, Revision                int64
	ID, TargetID, SubareaID, OriginalID string
	CursorSeq                           uint32
	FirstID                             string
}

// RelayHistory selects a delivered single-product receipt in the exact
// originating session. The caller still verifies intervening local messages.
func (s *Store) RelayHistory(ctx context.Context, tenant uint64, o RelayOrigin, quote string, before time.Time) (RelayHistory, error) {
	if (quote != "" && !wire.DecimalID(quote)) || before.IsZero() {
		return RelayHistory{}, ErrRelayDenied
	}
	query := s.originTurns(ctx, tenant, o).
		Joins("JOIN octo_message_inbox AS i ON i.tenant_id=h.tenant_id AND i.channel_id=h.channel_id AND i.message_id=r.original_id").
		Where("i.created_at >= ? AND i.created_at < ?", time.Now().Add(-30*time.Minute), before)
	if quote != "" {
		query = query.Where("r.receipt_id = ?", quote)
	}
	var rows []struct {
		RelayHistory
		State     string
		CreatedAt time.Time
	}
	err := query.Select(`h.generation, h.target_revision AS revision, h.target_id, h.subarea_id,
		r.id, r.original_id, r.cursor_seq, r.state, i.created_at,
 (SELECT root.original_id FROM octo_relay_turns root
 WHERE root.tenant_id=h.tenant_id AND root.thread_id=h.id AND root.state='delivered'
 ORDER BY root.cursor_seq LIMIT 1) AS first_id`).
		Order("i.created_at DESC").Limit(2).Scan(&rows).Error
	if err != nil {
		return RelayHistory{}, err
	}
	if len(rows) == 0 || rows[0].State != "delivered" || len(rows) > 1 && (quote != "" || rows[0].CreatedAt.Equal(rows[1].CreatedAt)) {
		return RelayHistory{}, ErrRelayDenied
	}
	return rows[0].RelayHistory, nil
}

func (s *Store) originTurns(ctx context.Context, tenant uint64, o RelayOrigin) *gorm.DB {
	return s.db.WithContext(ctx).Table("octo_relay_turns AS r").
		Joins("JOIN octo_relay_threads AS h ON h.tenant_id=r.tenant_id AND h.id=r.thread_id").
		Where("h.tenant_id = ? AND h.channel_id = ? AND h.scope_id = ? AND h.session_id = ? AND h.user_id = ?", tenant, o.ChannelID, o.ScopeID, o.SessionID, o.UserID)
}

// ExistingRelayTurns prevents a recovered receipt from becoming another send.
func (s *Store) ExistingRelayTurns(ctx context.Context, tenant uint64, o RelayOrigin, original string) ([]RelayTurn, error) {
	var rows []RelayTurn
	err := s.originTurns(ctx, tenant, o).Select("r.*").Where("r.original_id = ?", original).Limit(types.MaxExternalMaxTurnCalls + 1).Scan(&rows).Error
	return rows, err
}

// ProductParts permits independent clauses only. Never copy a combined
// question to every expert. Every clause must resolve to one different target.
func (s *RelayStore) ProductParts(ctx context.Context, tenant uint64, in RelayRouteInput, decision RelayDecision) ([]RelayProductQuestion, error) {
	if in.LocalOnly || relayLocalOnly(in.Question) || in.FollowupTurnID != "" {
		return nil, ErrRelayDenied
	}
	if in.lead[0].target.ID != "" {
		live, err := s.Route(ctx, tenant, in)
		if err != nil || live != decision || (live.Action != "joint" && live.Reason != "compare") {
			return nil, ErrRelayDenied
		}
		var parts []RelayProductQuestion
		for _, task := range in.lead {
			t := task.target
			if t.ID == "" {
				break
			}
			view, err := s.readRule(ctx, tenant, t.ID)
			if err != nil || view.Rule == nil || !view.Enabled || view.Revision != t.Revision {
				return nil, ErrRelayDenied
			}
			parts = append(parts, RelayProductQuestion{Product: view.Rule.Name, Question: task.question, pin: relaySelectionPin{t.ID, t.Revision}, lead: task})
		}
		return parts, nil
	}
	if decision.Reason == "compare" {
		return s.plannedParts(ctx, tenant, in, decision)
	}
	parts := []string{in.Question}
	if decision.Action == "clarify" {
		maxBatch, ok := effectiveRelayMaxBatch(ctx, in.ExternalMaxBatch)
		if !ok {
			return nil, ErrRelayDenied
		}
		parts = strings.FieldsFunc(in.Question, func(r rune) bool { return r == ';' || r == '；' || r == '\n' })
		if len(parts) < 2 || len(parts) > maxBatch {
			return nil, ErrRelayDenied
		}
	} else if decision.Action != "joint" {
		return nil, ErrRelayDenied
	}
	out := make([]RelayProductQuestion, 0, len(parts))
	seen := map[string]bool{}
	for _, part := range parts {
		in.Question = strings.TrimSpace(part)
		d, err := s.Route(ctx, tenant, in)
		if err != nil || seen[d.TargetID] || !d.allowsProductPart() {
			return nil, ErrRelayDenied
		}
		v, err := s.readRule(ctx, tenant, d.TargetID)
		if err != nil || v.Rule == nil || v.Revision != d.Revision || !v.Enabled {
			return nil, ErrRelayDenied
		}
		seen[d.TargetID] = true
		part := RelayProductQuestion{Product: v.Rule.Name, Question: in.Question}
		if in.Planner != nil {
			part.pin = relaySelectionPin{d.TargetID, d.Revision}
		}
		out = append(out, part)
	}
	return out, nil
}

func safeSourceName(name string) bool {
	return relayText(name, 80) && RelayDisclosureSafe(name, false) && !relayBotIdentifier.MatchString(name) && !strings.ContainsAny(name, "【】〔〕[]{}<>@*~|"+string(rune(96))) && !expertInstruction.MatchString(name)
}

// RelaySourceName resolves only the approved display name at the pinned
// revision. Routing aliases and transport identifiers are not attribution.
func (s *Store) RelaySourceName(ctx context.Context, t RelayTarget) (string, error) {
	v, err := s.Relay(nil).readRule(ctx, t.TenantID, t.ID)
	if err != nil || v.Rule == nil || !t.Enabled || v.relaySummary != targetSummary(t) {
		return "", ErrRelayDenied
	}
	name := v.Rule.Name
	if !safeSourceName(name) {
		return "外部智能体", nil
	}
	if short := v.Rule.ShortName; short != "" && safeSourceName(short) && !strings.EqualFold(short, name) {
		name += "（" + short + "）"
	}
	return name, nil
}
