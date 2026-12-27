package issues

import (
	"context"
	"encoding/json"
	"time"

	"github.com/Tencent/WeKnora/internal/octobusiness/shared"
	"gorm.io/gorm"
)

// BlockedRepairIDs returns issue IDs whose remediation plans block resolution.
// Check only strict plans in the authorized result set. The lifecycle fence
// includes a content fingerprint and cannot be reduced to a SQL status flag.
func (s *Service) BlockedRepairIDs(ctx context.Context, tenant uint64, scope *gorm.DB) ([]string, error) {
	blocked := []string{}
	plans := s.DB.WithContext(ctx).Model(&shared.RemediationRecord{}).
		Where("tenant_id=? AND revision > 0 AND verification_mode IN ('strict','')", tenant)
	var cursor string
	const batch = 200
	for {
		var rowsIssues []shared.Issue
		query := scope.Session(&gorm.Session{}).Select("id,knowledge_base_id").
			Where("id IN (?)", plans.Session(&gorm.Session{}).Select("issue_id"))
		if cursor != "" {
			query = query.Where("id > ?", cursor)
		}
		if err := query.Order("id").Limit(batch).Find(&rowsIssues).Error; err != nil {
			return nil, err
		}
		if len(rowsIssues) == 0 {
			break
		}
		ids := make([]string, 0, len(rowsIssues))
		for _, issue := range rowsIssues {
			ids = append(ids, issue.ID)
		}
		var rows []shared.RemediationRecord
		if err := plans.Session(&gorm.Session{}).Where("issue_id IN ?", ids).Find(&rows).Error; err != nil {
			return nil, err
		}
		records := map[string]shared.RemediationRecord{}
		for _, row := range rows {
			records[row.IssueID] = row
		}
		states, err := s.RemediationStates(ctx, tenant, rowsIssues, records)
		if err != nil {
			return nil, err
		}
		for _, issue := range rowsIssues {
			if states[issue.ID] != "ready" {
				blocked = append(blocked, issue.ID)
			}
		}
		if len(rowsIssues) < batch {
			break
		}
		cursor = rowsIssues[len(rowsIssues)-1].ID
	}
	return blocked, nil
}

// FilterIssueHint filters the authorized issue query according to the derived hint.
// Keep the priority order in DeriveIssueHint. Count and paginate after the
// filter, using only the authorized issue projection, never full issue bodies.
func (s *Service) FilterIssueHint(ctx context.Context, tenant uint64, scope *gorm.DB, hint string) (*gorm.DB, error) {
	if hint == "done" {
		return scope.Where("archive_state = '' AND status IN ('resolved','closed')"), nil
	}
	if hint == "archived" || hint == "trash" {
		return scope.Where("archive_state = ?", hint), nil
	}
	scope = scope.Where("archive_state='' AND status NOT IN ('resolved','closed')")
	blocked, err := s.BlockedRepairIDs(ctx, tenant, scope)
	if err != nil {
		return nil, err
	}
	// Bind as one value even for a backlog larger than SQLite's variable cap.
	raw, err := json.Marshal(blocked)
	if err != nil {
		return nil, err
	}
	ids := "SELECT value FROM json_each(?)"
	if s.DB.Name() == "postgres" {
		ids = "SELECT jsonb_array_elements_text(CAST(? AS jsonb))"
	}
	db := s.DB.WithContext(ctx)
	retests := db.Model(&shared.RetestRecord{}).
		Select(`issue_id, state, review_state, plan_revision, COALESCE(NULLIF(scenario,''),'original') AS scenario,
        ROW_NUMBER() OVER (PARTITION BY issue_id,COALESCE(NULLIF(scenario,''),'original') ORDER BY created_at DESC,id DESC) AS rn`).
		Where("tenant_id = ?", tenant)
	stats := db.Table("(?) AS t", retests).
		Joins("LEFT JOIN octo_issue_remediations AS r ON r.issue_id=t.issue_id AND r.tenant_id=?", tenant).
		Select(`t.issue_id, COUNT(*) AS attempts,
        COUNT(CASE WHEN t.state='completed' AND t.review_state='' THEN 1 END) AS pending,
        COUNT(CASE WHEN t.state='completed' AND t.review_state='verified' THEN 1 END) AS verified,
        COUNT(CASE WHEN t.state='completed' AND t.review_state='verified' AND t.rn=1 AND t.scenario IN ('original','paraphrase','counterexample')
          AND r.revision>0 AND t.plan_revision=r.revision THEN 1 END) AS strict_passed`).Group("t.issue_id")
	replies := db.Model(&shared.ManualReply{}).
		Select(`issue_id, COUNT(CASE WHEN status='sent' THEN 1 END) AS sent,
        COUNT(CASE WHEN status='uncertain' OR (status='sending' AND updated_at < ?) THEN 1 END) AS uncertain`, time.Now().UTC().Add(-2*time.Minute)).
		Where("tenant_id=? AND status <> 'preview'", tenant).Group("issue_id")
	candidates := scope.Session(&gorm.Session{}).Select("id,kind,message_id,owner_uid")
	matches := db.Table("(?) AS i", candidates).Select("i.id").
		Joins("LEFT JOIN octo_issue_remediations AS r ON r.issue_id=i.id AND r.tenant_id=?", tenant).
		Joins("LEFT JOIN (?) AS t ON t.issue_id=i.id", stats).
		Joins("LEFT JOIN (?) AS p ON p.issue_id=i.id", replies).
		Where(`CASE
        WHEN p.uncertain>0 OR i.id IN (`+ids+`) THEN 'blocked'
        WHEN (r.verification_mode='strict' OR (r.verification_mode='' AND r.revision>0)) AND COALESCE(t.strict_passed,0)<3 THEN 'verify'
        WHEN t.pending>0 THEN 'verify'
        WHEN p.sent>0 THEN 'ready'
        WHEN t.verified>0 AND i.kind='bug' AND i.message_id<>'' THEN 'reply'
        WHEN t.verified>0 THEN 'ready'
        WHEN i.kind='bug' AND i.message_id<>'' AND t.attempts>0 THEN 'blocked'
        WHEN COALESCE(r.coordinator,'')='' AND i.owner_uid='' AND t.issue_id IS NULL THEN 'unassigned'
        ELSE 'verify' END = ?`, string(raw), hint)
	return scope.Where("id IN (?)", matches), nil
}
