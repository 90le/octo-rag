package issues

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/Tencent/WeKnora/internal/octobusiness/shared"
	"github.com/google/uuid"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
	gormlogger "gorm.io/gorm/logger"
)

// RetestRows executes the RetestRows operation on Service.
func (s *Service) RetestRows(ctx context.Context, issue *shared.Issue) *gorm.DB {
	return s.DB.Session(&gorm.Session{Logger: gormlogger.Discard}).WithContext(ctx).Model(&shared.RetestRecord{}).
		Where("tenant_id = ? AND issue_id = ?", issue.TenantID, issue.ID)
}

// RetestAdminIssue executes the RetestAdminIssue operation on Service.
func (s *Service) RetestAdminIssue(ctx context.Context, id string) (shared.Principal, *shared.Issue, error) {
	p, err := shared.CurrentPrincipal(ctx)
	if err != nil || !p.Console {
		return p, nil, shared.ErrDenied
	}
	issue, _, err := s.GetIssue(ctx, id)
	if err != nil {
		return p, nil, err
	}
	_, err = s.CheckKB(ctx, p, issue.KnowledgeBaseID, false)
	return p, issue, err
}

// BeginIssueRetest executes the BeginIssueRetest operation on Service.
func (s *Service) BeginIssueRetest(
	ctx context.Context, p shared.Principal, issue *shared.Issue, questionID string, now time.Time, run *shared.RetestRecord,
) (*shared.RetestRecord, error) {
	run.ID, run.TenantID, run.IssueID, run.ActorUID = uuid.NewString(), p.TenantID, issue.ID, p.UserID
	run.State, run.CreatedAt, run.QuestionMessageID, run.Sources = "running", now, questionID, []string{}
	if err := shared.ExpireIssueRetests(s.RetestRows(ctx, issue), now); err != nil {
		return nil, err
	}
	insert := s.RetestRows(ctx, issue).Clauses(clause.OnConflict{DoNothing: true}).Create(run)
	if insert.Error != nil {
		return nil, insert.Error
	}
	if insert.RowsAffected != 1 {
		return nil, shared.ErrConflict
	}
	return run, nil
}

// FinishIssueRetest executes the FinishIssueRetest operation on Service.
func (s *Service) FinishIssueRetest(
	ctx context.Context, issue *shared.Issue, run *shared.RetestRecord, result *shared.IssueRetest, runErr error,
) error {
	now := time.Now().UTC()
	run.FinishedAt, run.State = &now, "completed"
	if runErr == nil {
		run.Answer, run.ModelID, run.Sources = result.Answer, result.ModelID, result.Sources
		run.DocumentCited = run.DocumentID != "" && shared.Contains(result.CitedDocuments, run.DocumentID)
	} else {
		run.State, run.ErrorCode = "failed", "execution"
		switch {
		case errors.Is(runErr, context.Canceled), errors.Is(ctx.Err(), context.Canceled):
			run.State, run.ErrorCode = "interrupted", "interrupted"
		case errors.Is(runErr, shared.ErrRetestUnavailable), errors.Is(runErr, shared.ErrRemediationChanged):
			run.ErrorCode = "source_changed"
		}
	}
	write, cancel := context.WithTimeout(context.WithoutCancel(ctx), 6*time.Second)
	defer cancel()
	query := s.RetestRows(write, issue).Where("id = ? AND state = 'running'", run.ID).
		Select("state", "answer", "model_id", "sources", "document_cited", "error_code", "finished_at").Updates(run)
	if query.Error != nil {
		return query.Error
	}
	if query.RowsAffected != 1 {
		return shared.ErrConflict
	}
	return nil
}

// ListIssueRetests executes the ListIssueRetests operation on Service.
func (s *Service) ListIssueRetests(ctx context.Context, issue *shared.Issue) ([]shared.RetestRecord, error) {
	rows := []shared.RetestRecord{}
	err := s.RetestRows(ctx, issue).Order("created_at DESC, id").Limit(30).Find(&rows).Error
	for i := range rows {
		if rows[i].State == "running" && time.Since(rows[i].CreatedAt) > shared.IssueRetestLease {
			rows[i].State, rows[i].ErrorCode = "interrupted", "interrupted"
		}
	}
	return rows, err
}

// ReviewIssueRetest executes the ReviewIssueRetest operation on Service.
func (s *Service) ReviewIssueRetest(
	ctx context.Context, p shared.Principal, issue *shared.Issue, id string, input shared.RetestReview,
) (*shared.RetestRecord, error) {
	if !shared.Contains([]string{"verified", "unresolved", "insufficient"}, input.State) || !shared.ValidText(input.Note, 4000) {
		return nil, shared.ErrInvalid
	}
	var run shared.RetestRecord
	err := s.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		now := time.Now().UTC()
		query := tx.Model(&shared.RetestRecord{}).Where("tenant_id = ? AND issue_id = ? AND id = ?", p.TenantID, issue.ID, id)
		change := query.Where("state = 'completed' AND review_state = ''").Updates(map[string]any{
			"review_state": input.State, "review_note": strings.TrimSpace(input.Note),
			"reviewer_uid": p.UserID, "reviewed_at": now,
		})
		if change.Error != nil {
			return change.Error
		}
		err := tx.Where("tenant_id = ? AND issue_id = ? AND id = ?", p.TenantID, issue.ID, id).Take(&run).Error
		if err != nil {
			return err
		}
		if change.RowsAffected != 1 {
			if run.ReviewerUID == p.UserID && run.ReviewState == input.State &&
				run.ReviewNote == strings.TrimSpace(input.Note) {
				return nil
			}
			return shared.ErrConflict
		}
		if input.State == "verified" && run.PlanRevision > 0 {
			if run.DocumentID != "" && !run.DocumentCited && run.Scenario != "counterexample" {
				return shared.ErrConflict
			}
			store := s.withDB(tx)
			if _, err := store.RetestAgent(ctx, issue); err != nil {
				return err
			}
			if err := store.ValidateRunVersion(ctx, issue, &run); err != nil {
				return err
			}
		}
		return shared.Audit(tx, p, "octo.issue.retest_reviewed", issue.ID,
			map[string]string{"retest_id": id, "review_state": input.State})
	})
	return &run, err
}
