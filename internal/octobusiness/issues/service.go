package issues

import (
	"context"
	"encoding/json"
	"strings"
	"time"

	"github.com/Tencent/WeKnora/internal/answerevidence"
	"github.com/Tencent/WeKnora/internal/octobusiness/shared"
	"github.com/Tencent/WeKnora/internal/octointegration"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/google/uuid"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// Service implements issue lifecycle, contacts, remediation, retests, and manual replies.
type Service struct {
	*shared.Base
	PurgeIssue func(*gorm.DB, shared.Principal, *shared.Issue) error
}

// NewService constructs an issues domain service backed by base.
func NewService(base *shared.Base) *Service {
	return &Service{Base: base}
}

func (s *Service) withDB(tx *gorm.DB) *Service {
	return &Service{Base: s.WithDB(tx), PurgeIssue: s.PurgeIssue}
}

// Contacts executes the Contacts operation on Service.
func (s *Service) Contacts(ctx context.Context, kb string) ([]shared.Contact, error) {
	p, err := shared.CurrentPrincipal(ctx)
	if err != nil {
		return nil, err
	}
	q := s.DB.WithContext(ctx).Where("tenant_id = ?", p.TenantID)
	if kb != "" {
		if _, err = s.CheckKB(ctx, p, kb, false); err != nil {
			return nil, err
		}
		q = q.Where("knowledge_base_id = ?", kb)
	} else if !p.Console {
		q = q.Where("knowledge_base_id IN ?", p.KnowledgeBaseIDs)
	}
	rows := []shared.Contact{}
	err = q.Order("is_default DESC, topic, name, id").Limit(200).Find(&rows).Error
	return rows, err
}

// PutContact executes the PutContact operation on Service.
func (s *Service) PutContact(ctx context.Context, input shared.Contact) (*shared.Contact, error) {
	p, err := shared.CurrentPrincipal(ctx)
	if err != nil {
		return nil, err
	}
	if _, err = s.CheckKB(ctx, p, input.KnowledgeBaseID, true); err != nil {
		return nil, err
	}
	if !shared.ValidText(input.Name, 256) || !shared.ValidText(input.UID, 128) || len(input.Topic) > 256 ||
		len(input.Details) > 2000 {
		return nil, shared.ErrInvalid
	}
	input.TenantID = p.TenantID
	if input.ID == "" {
		input.ID = uuid.NewString()
		input.CreatedAt = time.Now()
	} else {
		var previous shared.Contact
		if err = s.DB.WithContext(ctx).Where("tenant_id = ? AND id = ? AND knowledge_base_id = ?",
			p.TenantID, input.ID, input.KnowledgeBaseID).First(&previous).Error; err != nil {
			return nil, err
		}
		input.CreatedAt = previous.CreatedAt
	}
	err = s.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if input.IsDefault {
			if e := tx.Model(&shared.Contact{}).Where("tenant_id = ? AND knowledge_base_id = ? AND id <> ?",
				p.TenantID, input.KnowledgeBaseID, input.ID).Update("is_default", false).Error; e != nil {
				return e
			}
		}
		if e := tx.Save(&input).Error; e != nil {
			return e
		}
		return shared.Audit(
			tx,
			p,
			"octo.contact.updated",
			input.ID,
			map[string]string{"knowledge_base_id": input.KnowledgeBaseID},
		)
	})
	return &input, err
}

// DeleteContact executes the DeleteContact operation on Service.
func (s *Service) DeleteContact(ctx context.Context, id string) error {
	p, err := shared.CurrentPrincipal(ctx)
	if err != nil {
		return err
	}
	var row shared.Contact
	if err = s.DB.WithContext(ctx).Where("tenant_id = ? AND id = ?", p.TenantID, id).First(&row).Error; err != nil {
		return err
	}
	if _, err = s.CheckKB(ctx, p, row.KnowledgeBaseID, true); err != nil {
		return err
	}
	return s.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if e := tx.Delete(&row).Error; e != nil {
			return e
		}
		return shared.Audit(tx, p, "octo.contact.deleted", id, nil)
	})
}

// CreateIssue executes the CreateIssue operation on Service.
func (s *Service) CreateIssue(ctx context.Context, in shared.IssueInput) (*shared.Issue, error) {
	p, err := shared.CurrentPrincipal(ctx)
	if err != nil {
		return nil, err
	}
	row, _, err := s.PrepareIssue(ctx, p, in)
	if err != nil {
		return nil, err
	}
	err = s.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		return shared.InsertIssue(tx, p, row)
	})
	return row, err
}

// PrepareIssue executes the PrepareIssue operation on Service.
func (s *Service) PrepareIssue(ctx context.Context, p shared.Principal, in shared.IssueInput) (*shared.Issue, string, error) {
	if p.MessageID == "" || p.MessageText == "" || (!p.IsDirect && p.ScopeID == "") {
		return nil, "", shared.ErrDenied
	}
	kb, err := s.CheckKB(ctx, p, in.KnowledgeBaseID, false)
	if err != nil {
		return nil, "", err
	}
	if in.Kind != "missing" && in.Kind != "bug" && in.Kind != "suggestion" {
		return nil, "", shared.ErrInvalid
	}
	if len(in.MissingFields) > 0 || !shared.ValidText(in.Title, 300) || !shared.ValidText(in.Description, 12000) {
		return nil, "", shared.ErrClarify
	}
	if in.Kind == "missing" &&
		(in.RetrievalStatus != "no_answer" || !shared.RetrievalReady(ctx) || !answerevidence.AllowsMissingIssue(ctx)) {
		return nil, "", shared.ErrInvalid
	}
	if in.Kind == "bug" && (!shared.ValidText(in.Expected, 4000) || !shared.ValidText(in.Steps, 6000)) {
		return nil, "", shared.ErrClarify
	}
	attachments, _ := json.Marshal(p.Attachments)
	if p.Attachments == nil {
		attachments = []byte("[]")
	}
	row := &shared.Issue{
		TenantID: p.TenantID, AccountID: p.AccountID, ChannelID: p.ChannelID,
		ScopeID: p.ScopeID, ScopeName: p.ScopeName, GroupID: p.GroupID, SubareaID: p.SubareaID, IsDirect: p.IsDirect,
		KnowledgeBaseID: kb.ID, Kind: in.Kind, Title: strings.TrimSpace(in.Title),
		Description: strings.TrimSpace(in.Description), Expected: in.Expected, Steps: in.Steps,
		ReporterUID: p.UserID, ReporterName: p.UserName, MessageID: p.MessageID,
		OriginalMessage: p.MessageText, Attachments: types.JSON(attachments), Status: "open",
	}
	// A single configured default is a routing hint, never an automatic message.
	var contact shared.Contact
	if s.DB.WithContext(ctx).
		Where("tenant_id = ? AND knowledge_base_id = ? AND is_default = ?", p.TenantID, in.KnowledgeBaseID, true).
		Order("id").
		First(&contact).
		Error == nil {
		row.OwnerUID = contact.UID
		row.OwnerName = contact.Name
	}
	return row, kb.Name, nil
}

// ListIssues executes the ListIssues operation on Service.
func (s *Service) ListIssues(ctx context.Context, f shared.IssueFilter) (*shared.IssuePage, error) {
	p, err := shared.CurrentPrincipal(ctx)
	if err != nil {
		return nil, err
	}
	if f.Page < 1 {
		f.Page = 1
	}
	if f.PageSize < 1 {
		f.PageSize = 30
	}
	if f.PageSize > 200 {
		f.PageSize = 200
	}
	if len(f.Keyword) > 500 || f.Page > 100000 || f.From != nil && f.To != nil && !f.To.After(*f.From) {
		return nil, shared.ErrInvalid
	}
	result := &shared.IssuePage{Items: []shared.Issue{}, Page: f.Page, PageSize: f.PageSize}
	if p.Console {
		result.Counts, err = s.IssueQueueCounts(ctx, p, f)
		if err != nil {
			return nil, err
		}
	}
	q := s.IssueQuery(ctx, p, f)
	if f.Hint != "" {
		q, err = s.FilterIssueHint(ctx, p.TenantID, q, f.Hint)
		if err != nil {
			return nil, err
		}
	}
	if err = q.Count(&result.Total).Error; err != nil {
		return nil, err
	}
	err = q.Order("created_at DESC, id").Offset((f.Page - 1) * f.PageSize).Limit(f.PageSize).Find(&result.Items).Error
	if err == nil {
		s.EnrichIssuesNames(ctx, p.TenantID, result.Items)
		err = s.EnrichIssuesOps(ctx, p.TenantID, result.Items)
	}
	return result, err
}

// GetIssue executes the GetIssue operation on Service.
func (s *Service) GetIssue(ctx context.Context, id string) (*shared.Issue, []shared.IssueEvent, error) {
	p, err := shared.CurrentPrincipal(ctx)
	if err != nil {
		return nil, nil, err
	}
	var row shared.Issue
	filter := shared.IssueFilter{}
	if p.Console {
		filter.Visibility = "detail"
	}
	if err = s.IssueQuery(ctx, p, filter).Where("id = ?", id).First(&row).Error; err != nil {
		return nil, nil, err
	}
	events := []shared.IssueEvent{}
	err = s.DB.WithContext(ctx).
		Where("tenant_id = ? AND issue_id = ?", p.TenantID, id).
		Order("created_at, id").
		Find(&events).
		Error
	if err == nil {
		one := []shared.Issue{row}
		s.EnrichIssuesNames(ctx, p.TenantID, one)
		if err = s.EnrichIssuesOps(ctx, p.TenantID, one); err != nil {
			return nil, nil, err
		}
		row = one[0]
		s.EnrichIssueEventsNames(ctx, p.TenantID, row.ChannelID, events)
	}
	return &row, events, err
}

// UpdateIssue executes the UpdateIssue operation on Service.
func (s *Service) UpdateIssue(ctx context.Context, id string, in shared.IssueUpdate) (*shared.Issue, error) {
	p, err := shared.CurrentPrincipal(ctx)
	if err != nil {
		return nil, err
	}
	if in.Status != "open" && in.Status != "inprogress" && in.Status != "resolved" && in.Status != "closed" {
		return nil, shared.ErrInvalid
	}
	if len(in.Note) > 4000 || (in.OwnerUID == nil) != (in.OwnerName == nil) ||
		(in.OwnerContactID != "" && (in.OwnerUID != nil || len(in.OwnerContactID) > 128)) {
		return nil, shared.ErrInvalid
	}
	if in.Title != nil && !shared.ValidText(*in.Title, 300) {
		return nil, shared.ErrInvalid
	}
	if in.Kind != nil && !shared.Contains([]string{"missing", "bug", "suggestion"}, *in.Kind) {
		return nil, shared.ErrInvalid
	}
	if in.Description != nil && len(*in.Description) > 12000 {
		return nil, shared.ErrInvalid
	}
	if in.Expected != nil && len(*in.Expected) > 4000 {
		return nil, shared.ErrInvalid
	}
	actorName := s.ResolveConsoleUserName(ctx, p.UserID, p.UserName)
	var row shared.Issue
	err = s.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		copyService := s.withDB(tx)
		// Aggregation is a read capability, never a maintenance grant.
		p.ReadIssueScopeIDs = nil
		p.ReadIssueKnowledgeBaseIDs = nil
		if e := copyService.IssueQuery(ctx,
			p, shared.IssueFilter{}).Clauses(clause.Locking{Strength: "UPDATE"}).Where("id = ?",
			id).First(&row).Error; e != nil {
			return e
		}
		manager := p.Console || p.CanManageScope
		changesOwner := in.OwnerUID != nil || in.OwnerContactID != ""
		editsMeta := in.Title != nil || in.Kind != nil || in.Description != nil || in.Expected != nil || in.AutoArchive
		advancesStatus := in.Status == "resolved" || in.Status == "inprogress"
		if !manager && (row.ReporterUID != p.UserID || advancesStatus || changesOwner || editsMeta) {
			return shared.ErrDenied
		}
		encodedUpdate, _ := json.Marshal(in)
		eventKey := uuid.NewString()
		if p.MessageID != "" {
			eventKey = shared.Digest(
				"issue_update",
				shared.FmtTenant(p.TenantID),
				p.ChannelID,
				p.UserID,
				p.MessageID,
				id,
				string(encodedUpdate),
			)
			var existing int64
			if e := tx.Model(&shared.IssueEvent{}).Where("idempotency_key = ?", eventKey).Count(&existing).Error; e != nil {
				return e
			}
			if existing != 0 {
				return nil
			}
		}
		if in.Status == "resolved" && row.Status != "resolved" {
			if e := copyService.RequireVerifiedRepair(ctx, &row); e != nil {
				return e
			}
		}
		if in.OwnerContactID != "" {
			var contact shared.Contact
			if e := tx.Where("tenant_id = ? AND knowledge_base_id = ? AND id = ?",
				p.TenantID, row.KnowledgeBaseID, in.OwnerContactID).First(&contact).Error; e != nil {
				return e
			}
			row.OwnerUID, row.OwnerName = contact.UID, contact.Name
		} else if in.OwnerUID != nil {
			if len(*in.OwnerUID) > 128 || len(*in.OwnerName) > 256 {
				return shared.ErrInvalid
			}
			row.OwnerUID = *in.OwnerUID
			row.OwnerName = *in.OwnerName
		}
		if in.Title != nil {
			row.Title = strings.TrimSpace(*in.Title)
		}
		if in.Kind != nil {
			row.Kind = *in.Kind
		}
		if in.Description != nil {
			row.Description = strings.TrimSpace(*in.Description)
		}
		if in.Expected != nil {
			row.Expected = strings.TrimSpace(*in.Expected)
		}
		autoArchived := false
		if in.AutoArchive && (in.Status == "resolved" || in.Status == "closed") && row.ArchiveState == "" {
			row.ArchiveState = "archived"
			autoArchived = true
		}
		if row.Status == in.Status && in.Note == "" && in.OwnerUID == nil && in.OwnerContactID == "" && !editsMeta {
			return nil
		}
		row.Status = in.Status
		if e := tx.Save(&row).Error; e != nil {
			return e
		}
		evNote := in.Note
		if autoArchived {
			if strings.TrimSpace(evNote) == "" {
				evNote = "已办结并自动归档"
			} else {
				evNote += "（已自动归档）"
			}
		}
		if e := tx.Create(&shared.IssueEvent{
			ID:       uuid.NewString(),
			TenantID: p.TenantID, IssueID: id,
			ActorUID: p.UserID, ActorName: actorName, Status: in.Status,
			Note: evNote, IdempotencyKey: eventKey,
		}).Error; e != nil {
			return e
		}
		return shared.Audit(
			tx,
			p,
			"octo.issue.updated",
			id,
			map[string]string{"status": in.Status, "owner_uid": row.OwnerUID, "archive_state": row.ArchiveState},
		)
	})
	return &row, err
}

// RetestAgent executes the RetestAgent operation on Service.
func (s *Service) RetestAgent(ctx context.Context, issue *shared.Issue) (*types.CustomAgent, error) {
	if issue.IsDirect || (issue.ChannelID == "console" && issue.ScopeID == "") {
		var kb types.KnowledgeBase
		if err := s.DB.WithContext(ctx).Where("tenant_id = ? AND id = ? AND deleted_at IS NULL",
			issue.TenantID, issue.KnowledgeBaseID).First(&kb).Error; err != nil {
			return nil, shared.ErrRetestUnavailable
		}
		var agent types.CustomAgent
		q := s.DB.WithContext(ctx).Table("custom_agents AS a").Select("a.*").
			Joins("JOIN im_channels AS c ON c.tenant_id = a.tenant_id AND c.agent_id = a.id").
			Where("a.tenant_id = ? AND a.deleted_at IS NULL AND c.enabled = ? AND c.platform = 'octo' "+
				"AND c.deleted_at IS NULL",
				issue.TenantID, true)
		if issue.ChannelID != "" && issue.ChannelID != "console" {
			q = q.Where("c.id = ?", issue.ChannelID)
		}
		if err := q.Order("c.id").Take(&agent).Error; err != nil || !agent.IsAgentMode() {
			return nil, shared.ErrRetestUnavailable
		}
		return &agent, nil
	}
	store := octointegration.NewStore(s.DB)
	scope, err := store.Get(ctx, issue.TenantID, issue.ScopeID)
	if err != nil || scope.AccountID != issue.AccountID || scope.GroupID != issue.GroupID ||
		scope.SubareaID != issue.SubareaID || scope.VerifiedAt == nil ||
		scope.SyncStatus != "verified" || scope.NameSource != "octo" {
		return nil, shared.ErrRetestUnavailable
	}
	bindings, err := store.Effective(ctx, issue.TenantID, scope.ID)
	if err != nil {
		return nil, err
	}
	allowed := false
	for _, binding := range bindings {
		allowed = allowed || binding.KnowledgeBaseID == issue.KnowledgeBaseID
	}
	if !allowed {
		return nil, shared.ErrRetestUnavailable
	}
	var agent types.CustomAgent
	matched := false
	for _, id := range shared.OctoChannelIDsByAccount(ctx, s.DB, issue.TenantID, issue.AccountID) {
		matched = matched || id == issue.ChannelID
	}
	if !matched {
		return nil, shared.ErrRetestUnavailable
	}
	if err := s.DB.WithContext(ctx).Table("custom_agents AS a").Select("a.*").
		Joins("JOIN im_channels AS c ON c.tenant_id = a.tenant_id AND c.agent_id = a.id").
		Where("a.tenant_id = ? AND a.deleted_at IS NULL AND c.id = ? AND c.enabled = ?",
			issue.TenantID, issue.ChannelID, true).
		Where("c.platform = 'octo' AND c.deleted_at IS NULL").
		Take(&agent).Error; err != nil {
		return nil, shared.ErrRetestUnavailable
	}
	if !agent.IsAgentMode() {
		return nil, shared.ErrRetestUnavailable
	}
	return &agent, nil
}
