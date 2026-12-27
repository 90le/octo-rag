package issues

import (
	"context"
	"encoding/json"
	"time"

	"github.com/Tencent/WeKnora/internal/octobusiness/shared"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/google/uuid"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// ProposeIssue validates the current feedback and prepares a preview for its author.
func (s *Service) ProposeIssue(ctx context.Context, in shared.IssueInput) (*shared.Proposal, error) {
	p, err := shared.CurrentPrincipal(ctx)
	if err != nil {
		return nil, err
	}
	issue, kbName, err := s.PrepareIssue(ctx, p, in)
	if err != nil {
		return nil, err
	}
	preview := map[string]any{
		"action": shared.IssueProposalAction, "knowledge_base_name": kbName, "scope": p.ScopeName,
		"title": issue.Title, "kind": issue.Kind, "description": issue.Description,
		"steps": issue.Steps, "expected": issue.Expected, "quoted_reply_id": p.QuotedReplyID,
		"notice": "确认后进入问题列表。",
	}
	payload := shared.IssueProposalPayload{Issue: *issue, QuotedReplyID: p.QuotedReplyID}
	proposal, err := s.SaveProposal(ctx, p, shared.IssueProposalAction, in.KnowledgeBaseID, payload, preview)
	if proposal != nil {
		proposal.Payload = nil
	}
	return proposal, err
}

// ConfirmIssue executes the ConfirmIssue operation on Service.
func (s *Service) ConfirmIssue(ctx context.Context, p shared.Principal, proposal *shared.Proposal, cancel bool) error {
	if p.MessageID == "" || proposal.SourceMessageID == p.MessageID {
		return shared.ErrDenied
	}
	if _, err := s.CheckKB(ctx, p, proposal.KnowledgeBaseID, false); err != nil {
		return err
	}
	if proposal.Status == "completed" || proposal.Status == "cancelled" {
		return nil
	}
	var payload shared.IssueProposalPayload
	if json.Unmarshal(proposal.Payload, &payload) != nil ||
		payload.Issue.MessageID != proposal.SourceMessageID || payload.Issue.ReporterUID != p.UserID ||
		payload.Issue.KnowledgeBaseID != proposal.KnowledgeBaseID {
		return shared.ErrInvalid
	}
	payload.Issue.TenantID = p.TenantID
	return s.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		// Reserve the pending preview and write both records in the same transaction.
		now := time.Now()
		proposals := tx.Model(&shared.Proposal{}).Where("id = ? AND tenant_id = ?", proposal.ID, p.TenantID)
		claimed := proposals.Session(&gorm.Session{}).Where("status = 'pending' AND expires_at > ?", now).
			UpdateColumns(map[string]any{"status": "executing", "updated_at": now})
		if claimed.Error != nil {
			return claimed.Error
		}
		if claimed.RowsAffected == 0 {
			found := shared.Proposal{}
			if err := proposals.First(&found).Error; err != nil {
				return err
			}
			if found.Status == "completed" || found.Status == "cancelled" {
				*proposal = found
				return nil
			}
			return shared.ErrConflict
		}
		next := "cancelled"
		result := proposal.Result
		if !cancel {
			if err := shared.InsertIssue(tx, p, &payload.Issue); err != nil {
				return err
			}
			if payload.QuotedReplyID != "" {
				event := shared.IssueEvent{
					ID: uuid.NewString(), TenantID: p.TenantID, IssueID: payload.Issue.ID,
					ActorUID: p.UserID, ActorName: p.UserName, Status: "open",
					Note:           "反馈引用的 Octo 回复消息编号 " + payload.QuotedReplyID,
					IdempotencyKey: shared.Digest("issue-quoted-reply", payload.Issue.ID),
				}
				conflict := clause.OnConflict{Columns: []clause.Column{{Name: "idempotency_key"}}, DoNothing: true}
				if err := tx.Clauses(conflict).Create(&event).Error; err != nil {
					return err
				}
			}
			encoded, err := json.Marshal(map[string]string{"issue_id": payload.Issue.ID, "title": payload.Issue.Title})
			if err != nil {
				return err
			}
			next, result = "completed", types.JSON(encoded)
		}
		updates := map[string]any{"status": next, "result": result, "updated_at": now}
		if err := proposals.Updates(updates).Error; err != nil {
			return err
		}
		auditAction := types.AuditAction("octo.issue.proposal." + next)
		details := map[string]string{"knowledge_base_id": proposal.KnowledgeBaseID}
		if err := shared.Audit(tx, p, auditAction, proposal.ID, details); err != nil {
			return err
		}
		proposal.Status, proposal.Result = next, result
		return nil
	})
}
