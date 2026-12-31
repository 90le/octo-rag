package octointegration

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// Runtime lookups use only octo_relay_targets and the matching grant. Historical
// records and pending edits are never a source of authorization.
type relayRevision struct {
	TenantID     uint64
	TargetID     string
	Revision     int64
	BaseRevision int64
	State        string
	RuleJSON     string
}

func (relayRevision) TableName() string { return "octo_relay_target_revisions" }

func revisions(db *gorm.DB, t RelayTarget) *gorm.DB {
	return db.Model(&relayRevision{}).Where("tenant_id=? AND target_id=?", t.TenantID, t.ID)
}

func targetForEdit(db *gorm.DB, tenant uint64, id string) (relayRuleRow, error) {
	var row relayRuleRow
	err := db.Model(&RelayTarget{}).Select("*").Clauses(clause.Locking{Strength: "UPDATE"}).
		Where("tenant_id=? AND id=?", tenant, id).Take(&row).Error
	return row, err
}

func currentCandidate(db *gorm.DB, t RelayTarget) (relayRevision, error) {
	var draft relayRevision
	err := revisions(db, t).Where("state=? AND base_revision=?", "candidate", t.Revision).Limit(1).Find(&draft).Error
	return draft, err
}

func editView(db *gorm.DB, row relayRuleRow) (relayRuleView, error) {
	view, err := row.view()
	if err != nil {
		return view, err
	}
	if row.Enabled {
		view.ActiveRule = view.Rule
	}
	draft, err := currentCandidate(db, row.RelayTarget)
	if err != nil || draft.Revision == 0 {
		return view, err
	}
	var rule RelayRule
	if draft.Revision <= row.Revision || json.Unmarshal([]byte(draft.RuleJSON), &rule) != nil || !rule.valid() {
		return relayRuleView{}, ErrInvalid
	}
	view.Rule, view.Revision, view.Pending = &rule, draft.Revision, true
	return view, nil
}

func editHistory(db *gorm.DB, t RelayTarget, view *relayRuleView) error {
	return revisions(db, t).Where("revision < ?", view.Revision).Order("revision DESC").Limit(50).Pluck("revision", &view.History).Error
}

func (s *RelayStore) editableRule(ctx context.Context, tenant uint64, id string) (relayRuleView, error) {
	var row relayRuleRow
	db := s.db.WithContext(ctx)
	if err := db.Model(&RelayTarget{}).Select("*").Where("tenant_id=? AND id=?", tenant, id).Take(&row).Error; err != nil {
		return relayRuleView{}, err
	}
	view, err := editView(db, row)
	if err == nil {
		err = editHistory(db, row.RelayTarget, &view)
	}
	return view, err
}

// Historical reads expose the reviewed rule only. Reuse requires a fresh save,
// scope validation and a new administrator confirmation at the current revision.
func (s *RelayStore) historicalRule(ctx context.Context, tenant uint64, id string, revision int64) (relayRuleView, error) {
	t, err := s.Target(ctx, tenant, id)
	if err != nil {
		return relayRuleView{}, err
	}
	var row relayRevision
	if err := revisions(s.db.WithContext(ctx), t).Where("revision=?", revision).Take(&row).Error; err != nil {
		return relayRuleView{}, err
	}
	t.Enabled, t.Revision = false, revision
	return (relayRuleRow{RelayTarget: t, RuleJSON: &row.RuleJSON}).view()
}

func archiveRelay(db *gorm.DB, row relayRuleRow) error {
	if row.RuleJSON == nil {
		return nil
	}
	state := "paused"
	if row.Enabled {
		state = "activated"
	}
	record := relayRevision{TenantID: row.TenantID, TargetID: row.ID, Revision: row.Revision, BaseRevision: row.Revision, State: state, RuleJSON: *row.RuleJSON}
	return db.Clauses(clause.OnConflict{DoNothing: true}).Create(&record).Error
}

// A compatible older application can advance a paused head without seeing
// pending revisions. Never overwrite history or reuse a higher candidate ID.
func nextRelayRevision(db *gorm.DB, t RelayTarget, revision int64) (int64, error) {
	var latest int64
	if err := revisions(db, t).Select("COALESCE(MAX(revision),0)").Scan(&latest).Error; err != nil {
		return 0, err
	}
	latest = max(latest, revision)
	if latest == math.MaxInt64 {
		return 0, ErrInvalid
	}
	return latest + 1, nil
}

func closeCandidate(db *gorm.DB, t RelayTarget) error {
	return revisions(db, t).Where("state=?", "candidate").UpdateColumn("state", "superseded").Error
}

func (s *RelayStore) saveRule(ctx context.Context, tenant uint64, id string, revision int64, rule RelayRule) (relayRuleView, error) {
	if tenant == 0 || !validID(id) || revision < 1 || revision >= math.MaxInt64-1 || !rule.valid() {
		return relayRuleView{}, ErrInvalid
	}
	raw, err := json.Marshal(rule)
	if err != nil {
		return relayRuleView{}, err
	}
	var saved relayRuleView
	err = s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		row, err := targetForEdit(tx, tenant, id)
		if err != nil {
			return err
		}
		t := row.RelayTarget
		view, err := editView(tx, row)
		if err != nil {
			return err
		}
		if view.Revision != revision {
			return errStalePreview
		}
		if err = validateRelayScopes(tx, t, rule.ScopeIDs); err != nil {
			return err
		}

		// Only a real grant may keep serving. A local-only change is a
		// revocation, even if a candidate was already pending.
		var grants int64
		if t.Enabled && row.RuleJSON != nil && rule.Strategy != "local_only" {
			if err = tx.Model(&relayGrant{}).Where("tenant_id=? AND target_id=? AND revision=?", tenant, id, t.Revision).Count(&grants).Error; err != nil {
				return err
			}
		}
		if err = archiveRelay(tx, row); err != nil {
			return err
		}
		if err = closeCandidate(tx, t); err != nil {
			return err
		}
		next, err := nextRelayRevision(tx, t, revision)
		if err != nil {
			return err
		}
		state := "candidate"
		if grants == 0 {
			state = "paused"
			changed := tx.Model(&RelayTarget{}).Where("tenant_id=? AND id=? AND revision=?", tenant, id, t.Revision).
				UpdateColumns(map[string]any{"enabled": false, "revision": next, "rule_json": string(raw)})
			if changed.Error != nil {
				return changed.Error
			}
			if changed.RowsAffected != 1 {
				return errStalePreview
			}
			row.Enabled, row.Revision = false, next
			encoded := string(raw)
			row.RuleJSON = &encoded
		}
		record := relayRevision{TenantID: tenant, TargetID: id, Revision: next, BaseRevision: t.Revision, State: state, RuleJSON: string(raw)}
		if err = tx.Create(&record).Error; err != nil {
			return err
		}
		saved, err = editView(tx, row)
		if err != nil {
			return err
		}
		if err = editHistory(tx, t, &saved); err != nil {
			return err
		}
		return audit(tx, ctx, tenant, "", "octo.relay.rule.saved", map[string]any{"target_id": id, "revision": next, "state": state})
	})
	if err == nil {
		InvalidateEnabledRelayTargetsCache(s.db, tenant)
	}
	return saved, err
}

// A pause never contacts the platform or requires a valid candidate. Automatic
// revocation uses the running revision, an editor uses the previewed revision.
func (s *RelayStore) pauseRelay(ctx context.Context, tenant uint64, id string, revision int64, revoked bool) (int64, error) {
	if tenant == 0 || !validID(id) || revision < 1 {
		return 0, ErrInvalid
	}
	var paused int64
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		row, err := targetForEdit(tx, tenant, id)
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return ErrRelayDenied
		}
		if err != nil {
			return err
		}
		if !row.Enabled {
			return ErrRelayDenied
		}
		t := row.RelayTarget
		draft, err := currentCandidate(tx, t)
		if err != nil {
			return err
		}
		editRevision := max(t.Revision, draft.Revision)
		if (revoked && revision != t.Revision) || (!revoked && revision != editRevision) || editRevision == math.MaxInt64 {
			return ErrRelayDenied
		}
		if err = archiveRelay(tx, row); err != nil {
			return err
		}
		if err = closeCandidate(tx, t); err != nil {
			return err
		}
		if draft.Revision > t.Revision {
			row.RuleJSON = &draft.RuleJSON
		}
		next, err := nextRelayRevision(tx, t, editRevision)
		if err != nil {
			return err
		}
		if err = relayChanged(tx.Model(&RelayTarget{}).Where("tenant_id=? AND id=? AND enabled=? AND revision=?", tenant, id, true, t.Revision).
			UpdateColumns(map[string]any{"revision": next, "enabled": false, "rule_json": row.RuleJSON})); err != nil {
			return err
		}
		row.Enabled, row.Revision = false, next
		if err = archiveRelay(tx, row); err != nil {
			return err
		}
		event := "paused"
		if revoked {
			event = "revoked"
		}
		paused = next
		return relayEvent(ctx, tx, tenant, id, next, event)
	})
	if err == nil {
		InvalidateEnabledRelayTargetsCache(s.db, tenant)
	}
	return paused, err
}

// Check both at preview and under the target lock at publication. Unknown
// writes never age into permission to resend. Unsent expired work can no
// longer claim a write, while a pause always takes effect immediately.
func relayNeedsReconciliation(db *gorm.DB, t RelayTarget) (bool, error) {
	var n int64
	var rows []RelayTurn
	err := targetTurns(db, t.TenantID, t.ID).
		Select("r.tenant_id, r.id, r.thread_id, r.request_key, r.original_id, r.deadline, r.wait_seconds, r.confirmed_at, r.cursor_seq, r.state, r.question_id, r.answer_ref, r.receipt_id").
		Where("r.state IN ('unknown','asking','delivering','pending','waiting','ready')").Find(&rows).Error
	if err != nil {
		return false, err
	}
	now := time.Now()
	for _, row := range rows {
		switch row.State {
		case "unknown", "asking", "delivering":
			return true, nil
		case "pending":
			// A new, never-sent row is not an uncertain side effect.
			if row.WaitSeconds == 0 && (row.Deadline == 0 || now.Unix() < row.Deadline) {
				return true, nil
			}
		case "waiting", "ready":
			deadline := row.DeadlineTime()
			if deadline.IsZero() || now.Before(deadline) {
				return true, nil
			}
		}
	}
	err = targetTurns(db, t.TenantID, t.ID).
		Joins("JOIN octo_file_deliveries d ON d.tenant_id=r.tenant_id AND d.channel_id=t.channel_id AND d.source_message_id=r.original_id").
		Where("d.state IN ('uploading','sending','unknown','not_sent') OR (d.state='sent' AND d.platform_message_id='')").Count(&n).Error
	if err != nil || n != 0 {
		return n != 0, err
	}
	// An answer claim fences the original message across revisions. Never
	// remove it or manufacture a receipt, even after cancellation.
	var claims []struct {
		Kind, RequestKey, Child string
		Revision                int64
	}
	err = db.Table("octo_relay_claims").Select("kind, request_key, child, revision").
		Where("tenant_id=? AND target_id=? AND kind IN ('thread','question','answer') AND receipt=''", t.TenantID, t.ID).Scan(&claims).Error
	if err != nil || len(claims) == 0 {
		return false, err
	}
	pending := make(map[string]int64, len(claims))
	for _, c := range claims {
		if c.Kind != "answer" || c.Child != "" || c.Revision < 1 || c.Revision >= t.Revision {
			return true, nil
		}
		pending[c.RequestKey] = c.Revision
	}
	// Only a cancelled turn from the exact old revision, past its hard
	// deadline, can explain an otherwise unresolved answer reservation.
	var cancelled []struct {
		ChannelID, ScopeID, UserID, OriginalID string
		TargetRevision                         int64
	}
	err = targetTurns(db, t.TenantID, t.ID).
		Select("t.channel_id, t.scope_id, t.user_id, t.target_revision, r.original_id").
		Where("r.state='cancelled' AND r.deadline > 0 AND r.deadline <= ? AND r.receipt_id=''", now.Unix()).
		Scan(&cancelled).Error
	if err != nil {
		return false, err
	}
	for _, turn := range cancelled {
		origin := RelayOrigin{ChannelID: turn.ChannelID, ScopeID: turn.ScopeID, UserID: turn.UserID}
		// The IM claim store hashes the single-answer key once more.
		key := relayDigest(singleRelayKey("answer", t.TenantID, origin, turn.OriginalID))
		if revision, ok := pending[key]; ok && revision == turn.TargetRevision {
			delete(pending, key)
		}
	}
	return len(pending) != 0, nil
}
