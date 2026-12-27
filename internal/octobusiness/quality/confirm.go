package quality

import (
	"context"
	"encoding/json"
	"strings"
	"time"

	"github.com/Tencent/WeKnora/internal/octobusiness/shared"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/google/uuid"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
	gormlogger "gorm.io/gorm/logger"
)

// QualityConfirmation represents QualityConfirmation data.
type QualityConfirmation struct {
	Title     string `json:"title"`
	Note      string `json:"note"`
	ContactID string `json:"contact_id"`
}

// QualityAuthor implements the QualityAuthor operation.
func QualityAuthor(p shared.Principal, scope *shared.QualityScope, row shared.QualityRow) shared.Principal {
	p.AccountID, p.ChannelID, p.ScopeID = scope.AccountID, scope.ChannelID, scope.ID
	p.ScopeName, p.GroupID, p.SubareaID = scope.DisplayName, scope.GroupID, scope.SubareaID
	p.MessageID = row.ID
	return p
}

// ConfirmQuality executes the ConfirmQuality operation on Service.
func (s *Service) ConfirmQuality(
	ctx context.Context, id string, input QualityConfirmation,
) (*shared.Issue, error) {
	p, err := shared.CurrentPrincipal(ctx)
	if err != nil || !p.Console {
		return nil, shared.ErrDenied
	}
	if !shared.ValidText(id, 128) || !shared.ValidText(input.Title, 300) ||
		!shared.ValidText(input.Note, 4000) || len(input.ContactID) > 128 {
		return nil, shared.ErrClarify
	}
	find := func(db *gorm.DB) *gorm.DB {
		return db.Where("tenant_id = ? AND user_id = ? AND action = ? AND id = ?",
			p.TenantID, p.UserID, shared.QualityAction, id)
	}
	var stored shared.Proposal
	if err := find(s.DB.WithContext(ctx)).First(&stored).Error; err != nil {
		return nil, err
	}
	var proposal shared.QualityProposal
	if json.Unmarshal(stored.Payload, &proposal) != nil {
		return nil, shared.ErrInvalid
	}
	scope, err := s.QualityScope(ctx, proposal.Input.ScopeID)
	if err != nil || scope.ID != stored.ScopeID || scope.AccountID != stored.AccountID ||
		scope.ChannelID != stored.ChannelID || stored.KnowledgeBaseID != proposal.Input.LibraryID ||
		!scope.Permits(stored.KnowledgeBaseID) {
		return nil, shared.ErrConflict
	}
	row := &shared.Issue{}
	reviewDB := s.DB.Session(&gorm.Session{Logger: gormlogger.Discard}).WithContext(ctx)
	err = reviewDB.Transaction(func(tx *gorm.DB) error {
		snapshot := s.withDB(tx)
		var locked shared.Proposal
		if err := find(tx).Clauses(clause.Locking{Strength: "UPDATE"}).First(&locked).Error; err != nil {
			return err
		}
		if locked.Status == "completed" {
			var result struct{ IssueID string }
			if json.Unmarshal(locked.Result, &result) != nil || result.IssueID == "" {
				return shared.ErrConflict
			}
			return tx.Where("tenant_id = ? AND id = ?", p.TenantID, result.IssueID).First(row).Error
		}
		if locked.Status != "pending" || !time.Now().Before(locked.ExpiresAt) {
			return shared.ErrConflict
		}
		rows, err := snapshot.LoadQualityRows(ctx, scope, proposal.Input)
		if err != nil {
			return err
		}
		if rows[0].ID != locked.SourceMessageID {
			return shared.ErrInvalid
		}
		excerpts, err := snapshot.QualityMaterials(ctx, scope, locked.KnowledgeBaseID, rows)
		if err != nil {
			return err
		}
		if QualitySignature(excerpts) != proposal.Signature {
			return shared.ErrConflict
		}
		// Older pending proposals may predate technical-signal normalization.
		NormalizeQualityFinding(&proposal.Finding, excerpts)
		row, err = CreateReviewedIssue(ctx, snapshot.DB, p, scope, locked, input, proposal.Finding, rows[0])
		if err != nil {
			return err
		}
		for _, evidence := range rows {
			review := shared.QualityReview{
				TenantID: p.TenantID, ChannelID: scope.ChannelID, ScopeID: scope.ID,
				MessageID: evidence.ID, IssueID: row.ID, Disposition: "", UpdatedAt: time.Now().UTC(),
			}
			if err := snapshot.WriteQualityReview(ctx, review,
				[]string{"issue_id", "disposition", "updated_at"}); err != nil {
				return err
			}
		}
		result, _ := json.Marshal(struct{ IssueID string }{row.ID})
		return tx.Model(&locked).Updates(map[string]any{
			"status": "completed", "result": string(result), "updated_at": time.Now(),
		}).Error
	})
	return row, err
}

// CreateReviewedIssue implements the CreateReviewedIssue operation.
func CreateReviewedIssue(
	ctx context.Context, db *gorm.DB, p shared.Principal, scope *shared.QualityScope, proposal shared.Proposal,
	input QualityConfirmation, finding shared.QualityFinding, source shared.QualityRow,
) (*shared.Issue, error) {
	kind := "suggestion"
	switch finding.Category {
	case "missing":
		kind = GuardQualityGap("missing", finding, source.Outcome == "failed" ||
			source.Outcome == "retrieval_warning" || source.Interrupted || source.UnavailableSources > 0)
	case "technical", "citation":
		kind = "bug"
	}
	notes := []string{strings.TrimSpace(input.Note), "AI 复核建议", finding.Suggestion}
	for _, item := range finding.Evidence {
		notes = append(notes, item.Ref+" "+item.Quote)
	}
	author := QualityAuthor(p, scope, source)
	issue := &shared.Issue{
		TenantID: p.TenantID, ChannelID: scope.ChannelID, AccountID: scope.AccountID,
		ScopeID: scope.ID, ScopeName: scope.DisplayName, GroupID: scope.GroupID, SubareaID: scope.SubareaID,
		KnowledgeBaseID: proposal.KnowledgeBaseID, Kind: kind, Title: strings.TrimSpace(input.Title),
		Description: shared.LimitQualityText(strings.Join(notes, "\n"), 3900), Expected: finding.Suggestion, Status: "open",
		ReporterUID: source.UserID, ReporterName: source.Name, MessageID: source.ID, OriginalMessage: source.Question,
		Attachments: types.JSON("[]"),
	}
	issue.IdempotencyKey = shared.QualityIssueKey(issue)
	if input.ContactID != "" {
		var contact shared.Contact
		err := db.WithContext(ctx).Where("tenant_id = ? AND knowledge_base_id = ? AND id = ?",
			p.TenantID, issue.KnowledgeBaseID, input.ContactID).First(&contact).Error
		if err != nil {
			return nil, err
		}
		issue.OwnerUID, issue.OwnerName = contact.UID, contact.Name
	}
	if err := shared.InsertIssue(db.WithContext(ctx), author, issue); err != nil {
		return nil, err
	}
	event := shared.IssueEvent{
		ID: uuid.NewString(), TenantID: p.TenantID, IssueID: issue.ID, ActorUID: p.UserID, ActorName: p.UserName,
		Status: issue.Status, Note: "人工确认问答质量分析后登记", IdempotencyKey: shared.Digest(shared.QualityAction, proposal.ID),
	}
	return issue, db.WithContext(ctx).Clauses(clause.OnConflict{DoNothing: true}).Create(&event).Error
}
