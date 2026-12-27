// Package issues implements Octo issue lifecycle, contacts, remediation plans,
// retests, and manual replies.
package issues

import (
	"context"
	"errors"

	"github.com/Tencent/WeKnora/internal/octobusiness/shared"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/google/uuid"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// BatchIssues executes the BatchIssues operation on Service.
func (s *Service) BatchIssues(ctx context.Context, in shared.IssueBatchInput) ([]shared.OperationResult, error) {
	p, err := shared.CurrentPrincipal(ctx)
	if err != nil || !p.Console {
		return nil, shared.ErrDenied
	}
	if !shared.Contains([]string{"status", "assign", "archive", "trash", "restore", "delete"}, in.Action) ||
		len(in.Targets) == 0 || len(in.Targets) > 100 || len(in.Note) > 4000 ||
		in.Action == "assign" && !shared.ValidText(in.ContactID, 128) {
		return nil, shared.ErrInvalid
	}
	targets := map[string]bool{}
	for _, item := range in.Targets {
		if !shared.ValidText(item.ID, 128) || item.UpdatedAt.IsZero() || targets[item.ID] {
			return nil, shared.ErrInvalid
		}
		targets[item.ID] = true
	}
	result := make([]shared.OperationResult, 0, len(in.Targets))
	for _, item := range in.Targets {
		err := s.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
			return s.withDB(tx).applyIssueBatch(ctx, p, item, in)
		})
		result = append(result, shared.OperationResult{ID: item.ID, State: shared.OperationState(err)})
	}
	return result, nil
}

func (s *Service) applyIssueBatch(
	ctx context.Context, p shared.Principal, item shared.IssueBatchTarget, in shared.IssueBatchInput,
) error {
	var row shared.Issue
	q := s.IssueQuery(ctx, p, shared.IssueFilter{Visibility: "detail"})
	if err := q.Clauses(clause.Locking{Strength: "UPDATE"}).Where("id = ?", item.ID).Take(&row).Error; err != nil {
		return err
	}
	if _, err := s.CheckKB(ctx, p, row.KnowledgeBaseID, false); err != nil {
		changesVisibility := in.Action == "archive" || in.Action == "trash" || in.Action == "restore" ||
			in.Action == "delete"
		if !changesVisibility || !errors.Is(err, gorm.ErrRecordNotFound) {
			return err
		}
		// Workspace administrators can organize historical issues even when their linked KB is gone.
		if err := types.AuthorizeTenantAPIKeyKnowledgeBases(ctx, row.KnowledgeBaseID); err != nil {
			return shared.ErrDenied
		}
	}
	if !row.UpdatedAt.Equal(item.UpdatedAt) {
		return shared.ErrConflict
	}
	switch in.Action {
	case "assign", "status":
		next := shared.IssueUpdate{Status: row.Status, Note: in.Note}
		if in.Action == "assign" {
			next.OwnerContactID = in.ContactID
		} else {
			next.Status = in.Status
		}
		_, err := s.UpdateIssue(ctx, row.ID, next)
		return err
	case "archive":
		if row.ArchiveState != "" {
			return shared.ErrConflict
		}
		row.ArchiveState = "archived"
	case "trash":
		row.ArchiveState = "trash"
	case "restore":
		row.ArchiveState = ""
	case "delete":
		if row.ArchiveState != "trash" {
			return shared.ErrConflict
		}
		if s.PurgeIssue != nil {
			return s.PurgeIssue(s.DB, p, &row)
		}
		return shared.ErrConflict
	}
	if err := s.DB.Model(&row).Update("archive_state", row.ArchiveState).Error; err != nil {
		return err
	}
	event := shared.IssueEvent{
		ID: uuid.NewString(), TenantID: p.TenantID, IssueID: row.ID, ActorUID: p.UserID,
		ActorName: p.UserName, Status: row.Status, Note: in.Action + " " + in.Note, IdempotencyKey: uuid.NewString(),
	}
	if err := s.DB.Create(&event).Error; err != nil {
		return err
	}
	return shared.Audit(s.DB, p, types.AuditAction("octo.issue."+in.Action), row.ID,
		map[string]string{"archive_state": row.ArchiveState})
}

// DeleteTrashedIssue executes the DeleteTrashedIssue operation on Service.
func (s *Service) DeleteTrashedIssue(ctx context.Context, id string) error {
	p, err := shared.CurrentPrincipal(ctx)
	if err != nil || !p.Console || !shared.ValidText(id, 128) {
		return shared.ErrDenied
	}
	return s.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		scoped := s.withDB(tx)
		var row shared.Issue
		if err := scoped.IssueQuery(ctx, p, shared.IssueFilter{Visibility: "detail"}).
			Clauses(clause.Locking{Strength: "UPDATE"}).
			Where("id = ?", id).Take(&row).Error; err != nil {
			return err
		}
		if _, err := scoped.CheckKB(ctx, p, row.KnowledgeBaseID, false); err != nil {
			if !errors.Is(err, gorm.ErrRecordNotFound) {
				return err
			}
			if err := types.AuthorizeTenantAPIKeyKnowledgeBases(ctx, row.KnowledgeBaseID); err != nil {
				return shared.ErrDenied
			}
		}
		if scoped.PurgeIssue != nil {
			return scoped.PurgeIssue(tx, p, &row)
		}
		return shared.ErrConflict
	})
}
