package octointegration

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"time"

	"gorm.io/gorm"

	"github.com/Tencent/WeKnora/internal/im/octo/wire"
)

// RelayBindings resolves eligible registrations by exact source and human
// role. This is a candidate list, never a substitute for live membership.
func (s *Store) RelayBindings(ctx context.Context, tenant uint64, scope, role string) (map[string]RelayTarget, error) {
	out := map[string]RelayTarget{}
	if !relayRole(role) || !validID(scope) || tenant == 0 {
		return nil, ErrRelayDenied
	}
	var targets []struct {
		RelayTarget
		RuleJSON *string
	}
	db := s.db.WithContext(ctx)
	if err := db.Model(&RelayTarget{}).Select("*").Where("tenant_id = ? AND enabled = ?", tenant, true).Find(&targets).Error; err != nil {
		return nil, err
	}
	for _, t := range targets {
		var rule RelayRule
		if t.RuleJSON == nil || json.Unmarshal([]byte(*t.RuleJSON), &rule) != nil || !rule.valid() {
			return nil, ErrRelayDenied
		}
		if slices.Contains(rule.ScopeIDs, scope) && slices.Contains(rule.Roles, role) && rule.Strategy != "local_only" {
			out[t.ID] = t.RelayTarget
		}
	}
	return out, nil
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
	id := c.trustedIdentity()
	if id == nil || id.BotUID == t.BotUID || relayDigest(id.BotUID, id.OwnerUID, c.UpdatedAt.UTC().Format(time.RFC3339Nano)) != t.ConnectionRevision {
		return "", "", ErrRelayRevoked
	}
	return token, id.BotUID, nil
}

// RelayTopic looks up an explicit quote only in the requester's exact session.
// An ambiguous quote (including a joint summary) cannot pick a prior product.
func (s *Store) RelayTopic(ctx context.Context, tenant uint64, o RelayOrigin, quote string) (int64, string, bool, error) {
	if !wire.DecimalID(quote) {
		return 0, "", false, ErrRelayDenied
	}
	var rows []struct {
		Generation int64
		ID         string
		Unquoted   bool
	}
	err := s.originTurns(ctx, tenant, o).Select(`h.generation, r.id,
		EXISTS (SELECT 1 FROM octo_relay_claims c WHERE c.kind='unquoted' AND c.tenant_id=h.tenant_id
		AND c.target_id=h.target_id AND c.revision=h.target_revision AND c.child=h.subarea_id AND c.receipt=r.question_id) AS unquoted`).
		Where("r.receipt_id = ? AND r.state = 'delivered' AND r.deadline >= ?", quote, time.Now().Add(-30*time.Minute).Unix()).Limit(2).Scan(&rows).Error
	if err != nil || len(rows) != 1 {
		return 0, "", false, ErrRelayDenied
	}
	return rows[0].Generation, rows[0].ID, rows[0].Unquoted, nil
}

func (s *Store) originTurns(ctx context.Context, tenant uint64, o RelayOrigin) *gorm.DB {
	return s.db.WithContext(ctx).Table("octo_relay_turns AS r").
		Joins("JOIN octo_relay_threads AS h ON h.tenant_id=r.tenant_id AND h.id=r.thread_id").
		Where("h.tenant_id = ? AND h.channel_id = ? AND h.scope_id = ? AND h.session_id = ? AND h.user_id = ?", tenant, o.ChannelID, o.ScopeID, o.SessionID, o.UserID)
}

// ExistingRelayTurns prevents a recovered receipt from becoming another send.
func (s *Store) ExistingRelayTurns(ctx context.Context, tenant uint64, o RelayOrigin, original string) ([]RelayTurn, error) {
	var rows []RelayTurn
	err := s.originTurns(ctx, tenant, o).Select("r.*").Where("r.original_id = ?", original).Limit(4).Scan(&rows).Error
	return rows, err
}

// ProductParts permits independent clauses only. Never copy a combined
// question to every expert. Every clause must resolve to one different target.
func (s *RelayStore) ProductParts(ctx context.Context, tenant uint64, in RelayRouteInput, decision RelayDecision) ([]RelayProductQuestion, error) {
	if in.LocalOnly || relayLocalOnly(in.Question) || in.FollowupTurnID != "" {
		return nil, ErrRelayDenied
	}
	parts := []string{in.Question}
	if decision.Action == "clarify" {
		parts = strings.FieldsFunc(in.Question, func(r rune) bool { return r == ';' || r == '；' || r == '\n' })
		if len(parts) < 2 || len(parts) > 3 {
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
		if err != nil || seen[d.TargetID] || (d.Action != "joint" && d.Action != "product") {
			return nil, ErrRelayDenied
		}
		v, err := s.readRule(ctx, tenant, d.TargetID)
		if err != nil || v.Rule == nil || v.Revision != d.Revision || !v.Enabled {
			return nil, ErrRelayDenied
		}
		seen[d.TargetID] = true
		out = append(out, RelayProductQuestion{Product: v.Rule.Name, Question: in.Question})
	}
	return out, nil
}
