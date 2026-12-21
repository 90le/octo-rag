package octobusiness

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"strings"
	"sync/atomic"
	"time"

	"github.com/Tencent/WeKnora/internal/answerevidence"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"github.com/google/uuid"
	"github.com/robfig/cron/v3"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

type Service struct {
	db        *gorm.DB
	kb        interfaces.KnowledgeBaseService
	knowledge interfaces.KnowledgeService
	// Management validates and executes additional native operations (e.g. KB
	// creation/bindings). It must authorize on both preview and confirmation.
	Management          ManagementExecutor
	ReportPrincipal     func(context.Context, ReportSchedule) (context.Context, error)
	ReportDelivery      func(context.Context, ReportSchedule, *Report, *ReportArtifact) error
	BotDeliveryTargets  func(context.Context, uint64, string) (*BotDeliveryTargetsResponse, error)
	BotVerifyFriend     func(context.Context, uint64, string, string) (*BotFriendVerifyResult, error)
	MultiTargetDelivery func(context.Context, uint64, string,
		DeliveryTarget, string, *Report, *ReportArtifact) (string, error)
	ResolveOctoUserNames     func(context.Context, uint64, string, []string) map[string]string
	FindOctoUIDsByNickname   func(uint64, string) []string
	ManualReplyDelivery      func(context.Context, ManualReplyTarget, string, string) (string, error)
	ManualReplyRecipientName func(context.Context, ManualReplyTarget) (string, error)
	reportCron               *cron.Cron
	reportModels             qualityModelResolver
	qualityDiscoveryCursor   *atomic.Uint64
}

func NewService(db *gorm.DB, kb interfaces.KnowledgeBaseService, knowledge interfaces.KnowledgeService) *Service {
	return &Service{db: db, kb: kb, knowledge: knowledge, qualityDiscoveryCursor: new(atomic.Uint64)}
}

func contains(ids []string, id string) bool {
	for _, item := range ids {
		if item == id {
			return true
		}
	}
	return false
}

func digest(parts ...string) string {
	sum := sha256.Sum256([]byte(strings.Join(parts, "\x00")))
	return hex.EncodeToString(sum[:])
}

func validText(s string, max int) bool {
	return strings.TrimSpace(s) != "" && len(s) <= max && !strings.ContainsRune(s, 0)
}

func (s *Service) checkKB(ctx context.Context, p Principal, id string, write bool) (*types.KnowledgeBase, error) {
	if !validText(id, 128) || (!p.Console && !write && !contains(p.KnowledgeBaseIDs, id)) ||
		(write && !p.Console && !contains(p.ManageKnowledgeBaseIDs, id)) {
		return nil, ErrDenied
	}
	var kb types.KnowledgeBase
	if err := s.db.WithContext(ctx).Where("tenant_id = ? AND id = ?", p.TenantID, id).First(&kb).Error; err != nil {
		return nil, err
	}
	if err := types.AuthorizeTenantAPIKeyKnowledgeBases(ctx, id); err != nil {
		return nil, ErrDenied
	}
	return &kb, nil
}

func (s *Service) Contacts(ctx context.Context, kb string) ([]Contact, error) {
	p, err := currentPrincipal(ctx)
	if err != nil {
		return nil, err
	}
	q := s.db.WithContext(ctx).Where("tenant_id = ?", p.TenantID)
	if kb != "" {
		if _, err = s.checkKB(ctx, p, kb, false); err != nil {
			return nil, err
		}
		q = q.Where("knowledge_base_id = ?", kb)
	} else if !p.Console {
		q = q.Where("knowledge_base_id IN ?", p.KnowledgeBaseIDs)
	}
	rows := []Contact{}
	err = q.Order("is_default DESC, topic, name, id").Limit(200).Find(&rows).Error
	return rows, err
}

func (s *Service) PutContact(ctx context.Context, input Contact) (*Contact, error) {
	p, err := currentPrincipal(ctx)
	if err != nil {
		return nil, err
	}
	if _, err = s.checkKB(ctx, p, input.KnowledgeBaseID, true); err != nil {
		return nil, err
	}
	if !validText(input.Name, 256) || !validText(input.UID, 128) || len(input.Topic) > 256 ||
		len(input.Details) > 2000 {
		return nil, ErrInvalid
	}
	input.TenantID = p.TenantID
	if input.ID == "" {
		input.ID = uuid.NewString()
		input.CreatedAt = time.Now()
	} else {
		var previous Contact
		if err = s.db.WithContext(ctx).Where("tenant_id = ? AND id = ? AND knowledge_base_id = ?",
			p.TenantID, input.ID, input.KnowledgeBaseID).First(&previous).Error; err != nil {
			return nil, err
		}
		input.CreatedAt = previous.CreatedAt
	}
	err = s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if input.IsDefault {
			if e := tx.Model(&Contact{}).Where("tenant_id = ? AND knowledge_base_id = ? AND id <> ?",
				p.TenantID, input.KnowledgeBaseID, input.ID).Update("is_default", false).Error; e != nil {
				return e
			}
		}
		if e := tx.Save(&input).Error; e != nil {
			return e
		}
		return audit(
			tx,
			p,
			"octo.contact.updated",
			input.ID,
			map[string]string{"knowledge_base_id": input.KnowledgeBaseID},
		)
	})
	return &input, err
}

func (s *Service) DeleteContact(ctx context.Context, id string) error {
	p, err := currentPrincipal(ctx)
	if err != nil {
		return err
	}
	var row Contact
	if err = s.db.WithContext(ctx).Where("tenant_id = ? AND id = ?", p.TenantID, id).First(&row).Error; err != nil {
		return err
	}
	if _, err = s.checkKB(ctx, p, row.KnowledgeBaseID, true); err != nil {
		return err
	}
	return s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if e := tx.Delete(&row).Error; e != nil {
			return e
		}
		return audit(tx, p, "octo.contact.deleted", id, nil)
	})
}

type IssueInput struct {
	Kind            string `json:"kind"`
	KnowledgeBaseID string `json:"knowledge_base_id"`
	Title           string `json:"title"`
	Description     string `json:"description"`
	Expected        string `json:"expected"`
	Steps           string `json:"steps"`
	// Semantic assessment is the Agent's responsibility, but unsupported saves
	// are rejected structurally. Retrieval outages are explicitly not gaps.
	MissingFields   []string `json:"missing_fields"`
	RetrievalStatus string   `json:"retrieval_status"`
}

func (s *Service) CreateIssue(ctx context.Context, in IssueInput) (*Issue, error) {
	p, err := currentPrincipal(ctx)
	if err != nil {
		return nil, err
	}
	row, _, err := s.prepareIssue(ctx, p, in)
	if err != nil {
		return nil, err
	}
	err = s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		return insertIssue(tx, p, row)
	})
	return row, err
}

func (s *Service) prepareIssue(ctx context.Context, p Principal, in IssueInput) (*Issue, string, error) {
	if p.MessageID == "" || p.MessageText == "" || (!p.IsDirect && p.ScopeID == "") {
		return nil, "", ErrDenied
	}
	kb, err := s.checkKB(ctx, p, in.KnowledgeBaseID, false)
	if err != nil {
		return nil, "", err
	}
	if in.Kind != "missing" && in.Kind != "bug" && in.Kind != "suggestion" {
		return nil, "", ErrInvalid
	}
	if len(in.MissingFields) > 0 || !validText(in.Title, 300) || !validText(in.Description, 12000) {
		return nil, "", ErrClarify
	}
	if in.Kind == "missing" &&
		(in.RetrievalStatus != "no_answer" || !retrievalReady(ctx) || !answerevidence.AllowsMissingIssue(ctx)) {
		return nil, "", ErrInvalid
	}
	if in.Kind == "bug" && (!validText(in.Expected, 4000) || !validText(in.Steps, 6000)) {
		return nil, "", ErrClarify
	}
	attachments, _ := json.Marshal(p.Attachments)
	if p.Attachments == nil {
		attachments = []byte("[]")
	}
	row := &Issue{
		TenantID: p.TenantID, AccountID: p.AccountID, ChannelID: p.ChannelID,
		ScopeID: p.ScopeID, ScopeName: p.ScopeName, GroupID: p.GroupID, SubareaID: p.SubareaID, IsDirect: p.IsDirect,
		KnowledgeBaseID: kb.ID, Kind: in.Kind, Title: strings.TrimSpace(in.Title),
		Description: strings.TrimSpace(in.Description), Expected: in.Expected, Steps: in.Steps,
		ReporterUID: p.UserID, ReporterName: p.UserName, MessageID: p.MessageID,
		OriginalMessage: p.MessageText, Attachments: types.JSON(attachments), Status: "open",
	}
	// A single configured default is a routing hint, never an automatic message.
	var contact Contact
	if s.db.WithContext(ctx).
		Where("tenant_id = ? AND knowledge_base_id = ? AND is_default = ?", p.TenantID, in.KnowledgeBaseID, true).
		Order("id").
		First(&contact).
		Error == nil {
		row.OwnerUID = contact.UID
		row.OwnerName = contact.Name
	}
	return row, kb.Name, nil
}

func insertIssue(tx *gorm.DB, p Principal, row *Issue) error {
	key := row.IdempotencyKey
	if key == "" {
		key = digest("issue", fmtTenant(p.TenantID), p.AccountID, p.ChannelID, p.ScopeID,
			p.UserID, row.MessageID, row.Kind)
	}
	row.ID = uuid.NewString()
	row.IdempotencyKey = key
	conflict := clause.OnConflict{Columns: []clause.Column{{Name: "idempotency_key"}}, DoNothing: true}
	result := tx.Clauses(conflict).Create(row)
	if result.Error != nil {
		return result.Error
	}
	if result.RowsAffected == 0 {
		*row = Issue{}
		return tx.Where("idempotency_key = ?", key).First(row).Error
	}
	return audit(tx, p, "octo.issue.created", row.ID, map[string]string{"kind": row.Kind, "scope_id": row.ScopeID})
}

type IssueFilter struct {
	ScopeID, KnowledgeBaseID, Kind, Status, Keyword string
	OwnerUID, Visibility                            string
	SourceType, ChannelID, Hint                     string
	exactChannelID                                  string
	exactLibraries                                  []string
	From, To                                        *time.Time
	Page, PageSize                                  int
}
type IssuePage struct {
	Items    []Issue          `json:"items"`
	Total    int64            `json:"total"`
	Page     int              `json:"page"`
	PageSize int              `json:"page_size"`
	Counts   map[string]int64 `json:"counts,omitempty"`
}

func (s *Service) issueQuery(ctx context.Context, p Principal, f IssueFilter) *gorm.DB {
	q := s.db.WithContext(ctx).Model(&Issue{}).Where("tenant_id = ?", p.TenantID)
	if !p.Console {
		if !p.IsDirect && len(p.ReadIssueScopeIDs) > 0 {
			q = q.Where(
				"account_id = ? AND scope_id IN ? AND is_direct = ?",
				p.AccountID,
				append(append([]string(nil), p.ReadIssueScopeIDs...), p.ScopeID),
				false,
			)
		} else {
			q = q.Where("account_id = ? AND channel_id = ? AND scope_id = ? AND is_direct = ?",
				p.AccountID, p.ChannelID, p.ScopeID, p.IsDirect)
		}
		if p.IsDirect {
			q = q.Where("reporter_uid = ?", p.UserID)
		}
		issueKBs := append([]string(nil), p.KnowledgeBaseIDs...)
		if !p.IsDirect && len(p.ReadIssueScopeIDs) > 0 {
			issueKBs = append(issueKBs, p.ReadIssueKnowledgeBaseIDs...)
		}
		q = q.Where("knowledge_base_id IN ?", issueKBs)
	}
	if f.ScopeID != "" {
		q = q.Where("scope_id = ?", f.ScopeID)
	}
	if f.ChannelID != "" {
		q = q.Where("channel_id = ?", f.ChannelID)
	}
	switch f.SourceType {
	case "dm":
		q = q.Where("is_direct = ?", true)
	case "group":
		q = q.Where("is_direct = ? AND subarea_id = ''", false)
	case "subarea":
		q = q.Where("is_direct = ? AND subarea_id <> ''", false)
	}
	if f.exactChannelID != "" {
		q = q.Where("channel_id = ? AND knowledge_base_id IN ?", f.exactChannelID, f.exactLibraries)
	}
	if f.KnowledgeBaseID != "" {
		q = q.Where("knowledge_base_id = ?", f.KnowledgeBaseID)
	}
	if f.Kind != "" {
		q = q.Where("kind = ?", f.Kind)
	}
	if f.Status != "" {
		q = q.Where("status = ?", f.Status)
	}
	if f.OwnerUID == "unassigned" {
		q = q.Where("owner_uid = ''")
	} else if f.OwnerUID != "" {
		q = q.Where("owner_uid = ?", f.OwnerUID)
	}
	switch f.Visibility {
	case "open":
		q = q.Where("archive_state = '' AND status IN ?", []string{"open", "inprogress"})
	case "done":
		q = q.Where("archive_state = '' AND status IN ?", []string{"resolved", "closed"})
	case "mine":
		q = q.Where("archive_state = '' AND status IN ?", []string{"open", "inprogress"}).
			Where("id IN (?)",
				s.db.Model(&remediationRecord{}).Select("issue_id").Where("tenant_id = ? AND coordinator = ?",
					p.TenantID, p.UserID))
	case "archive", "trash":
		state := f.Visibility
		if state == "archive" {
			state = "archived"
		}
		q = q.Where("archive_state = ?", state)
	case "all":
		q = q.Where("archive_state <> 'trash'")
	case "detail":
	default:
		q = q.Where("archive_state = ''")
	}
	if f.Keyword != "" {
		like := "%" + strings.ToLower(strings.TrimSpace(f.Keyword)) + "%"
		uids := s.findUIDsByNickname(ctx, p.TenantID, f.Keyword)
		if len(uids) > 0 {
			q = q.Where(
				"LOWER(title) LIKE ? OR LOWER(description) LIKE ? OR LOWER(reporter_name) LIKE ? OR "+
					"LOWER(owner_name) LIKE ? OR LOWER(scope_name) LIKE ? "+
					"OR reporter_uid IN ? OR owner_uid IN ?",
				like,
				like,
				like,
				like,
				like,
				uids,
				uids,
			)
		} else {
			q = q.Where(
				"LOWER(title) LIKE ? OR LOWER(description) LIKE ? "+
					"OR LOWER(reporter_name) LIKE ? OR LOWER(owner_name) LIKE ? OR LOWER(scope_name) LIKE ?",
				like, like, like, like, like,
			)
		}
	}
	// SQLite stores timestamp offsets in text. A local timestamp and a UTC bound
	// need chronological comparison for the operator's date filter and reports.
	if s.db.Name() == "sqlite" && (f.From != nil || f.To != nil) {
		if f.From != nil {
			q = q.Where("julianday(created_at) >= julianday(?)", *f.From)
		}
		if f.To != nil {
			q = q.Where("julianday(created_at) < julianday(?)", *f.To)
		}
		return q
	}
	if f.From != nil {
		q = q.Where("created_at >= ?", *f.From)
	}
	if f.To != nil {
		q = q.Where("created_at < ?", *f.To)
	}
	return q
}

func (s *Service) ListIssues(ctx context.Context, f IssueFilter) (*IssuePage, error) {
	p, err := currentPrincipal(ctx)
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
		return nil, ErrInvalid
	}
	result := &IssuePage{Items: []Issue{}, Page: f.Page, PageSize: f.PageSize}
	if p.Console {
		result.Counts, err = s.issueQueueCounts(ctx, p, f)
		if err != nil {
			return nil, err
		}
	}
	q := s.issueQuery(ctx, p, f)
	if f.Hint != "" {
		q, err = s.filterIssueHint(ctx, p.TenantID, q, f.Hint)
		if err != nil {
			return nil, err
		}
	}
	if err = q.Count(&result.Total).Error; err != nil {
		return nil, err
	}
	err = q.Order("created_at DESC, id").Offset((f.Page - 1) * f.PageSize).Limit(f.PageSize).Find(&result.Items).Error
	if err == nil {
		s.enrichIssuesNames(ctx, p.TenantID, result.Items)
		err = s.enrichIssuesOps(ctx, p.TenantID, result.Items)
	}
	return result, err
}

func (s *Service) GetIssue(ctx context.Context, id string) (*Issue, []IssueEvent, error) {
	p, err := currentPrincipal(ctx)
	if err != nil {
		return nil, nil, err
	}
	var row Issue
	filter := IssueFilter{}
	if p.Console {
		filter.Visibility = "detail"
	}
	if err = s.issueQuery(ctx, p, filter).Where("id = ?", id).First(&row).Error; err != nil {
		return nil, nil, err
	}
	events := []IssueEvent{}
	err = s.db.WithContext(ctx).
		Where("tenant_id = ? AND issue_id = ?", p.TenantID, id).
		Order("created_at, id").
		Find(&events).
		Error
	if err == nil {
		one := []Issue{row}
		s.enrichIssuesNames(ctx, p.TenantID, one)
		if err = s.enrichIssuesOps(ctx, p.TenantID, one); err != nil {
			return nil, nil, err
		}
		row = one[0]
		s.enrichIssueEventsNames(ctx, p.TenantID, row.ChannelID, events)
	}
	return &row, events, err
}

type IssueUpdate struct {
	Status         string  `json:"status"`
	OwnerUID       *string `json:"owner_uid"`
	OwnerName      *string `json:"owner_name"`
	OwnerContactID string  `json:"owner_contact_id,omitempty"`
	Note           string  `json:"note"`
	Title          *string `json:"title,omitempty"`
	Kind           *string `json:"kind,omitempty"`
	Description    *string `json:"description,omitempty"`
	Expected       *string `json:"expected,omitempty"`
	AutoArchive    bool    `json:"auto_archive,omitempty"`
}

func (s *Service) UpdateIssue(ctx context.Context, id string, in IssueUpdate) (*Issue, error) {
	p, err := currentPrincipal(ctx)
	if err != nil {
		return nil, err
	}
	if in.Status != "open" && in.Status != "inprogress" && in.Status != "resolved" && in.Status != "closed" {
		return nil, ErrInvalid
	}
	if len(in.Note) > 4000 || (in.OwnerUID == nil) != (in.OwnerName == nil) ||
		(in.OwnerContactID != "" && (in.OwnerUID != nil || len(in.OwnerContactID) > 128)) {
		return nil, ErrInvalid
	}
	if in.Title != nil && !validText(*in.Title, 300) {
		return nil, ErrInvalid
	}
	if in.Kind != nil && !contains([]string{"missing", "bug", "suggestion"}, *in.Kind) {
		return nil, ErrInvalid
	}
	if in.Description != nil && len(*in.Description) > 12000 {
		return nil, ErrInvalid
	}
	if in.Expected != nil && len(*in.Expected) > 4000 {
		return nil, ErrInvalid
	}
	actorName := s.resolveConsoleUserName(ctx, p.UserID, p.UserName)
	var row Issue
	err = s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		copyService := *s
		copyService.db = tx
		// Aggregation is a read capability, never a maintenance grant.
		p.ReadIssueScopeIDs = nil
		p.ReadIssueKnowledgeBaseIDs = nil
		if e := copyService.issueQuery(ctx,
			p, IssueFilter{}).Clauses(clause.Locking{Strength: "UPDATE"}).Where("id = ?",
			id).First(&row).Error; e != nil {
			return e
		}
		manager := p.Console || p.CanManageScope
		changesOwner := in.OwnerUID != nil || in.OwnerContactID != ""
		editsMeta := in.Title != nil || in.Kind != nil || in.Description != nil || in.Expected != nil || in.AutoArchive
		advancesStatus := in.Status == "resolved" || in.Status == "inprogress"
		if !manager && (row.ReporterUID != p.UserID || advancesStatus || changesOwner || editsMeta) {
			return ErrDenied
		}
		encodedUpdate, _ := json.Marshal(in)
		eventKey := uuid.NewString()
		if p.MessageID != "" {
			eventKey = digest(
				"issue_update",
				fmtTenant(p.TenantID),
				p.ChannelID,
				p.UserID,
				p.MessageID,
				id,
				string(encodedUpdate),
			)
			var existing int64
			if e := tx.Model(&IssueEvent{}).Where("idempotency_key = ?", eventKey).Count(&existing).Error; e != nil {
				return e
			}
			if existing != 0 {
				return nil
			}
		}
		if in.Status == "resolved" && row.Status != "resolved" {
			if e := copyService.requireVerifiedRepair(ctx, &row); e != nil {
				return e
			}
		}
		if in.OwnerContactID != "" {
			var contact Contact
			if e := tx.Where("tenant_id = ? AND knowledge_base_id = ? AND id = ?",
				p.TenantID, row.KnowledgeBaseID, in.OwnerContactID).First(&contact).Error; e != nil {
				return e
			}
			row.OwnerUID, row.OwnerName = contact.UID, contact.Name
		} else if in.OwnerUID != nil {
			if len(*in.OwnerUID) > 128 || len(*in.OwnerName) > 256 {
				return ErrInvalid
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
		if e := tx.Create(&IssueEvent{
			ID:       uuid.NewString(),
			TenantID: p.TenantID, IssueID: id,
			ActorUID: p.UserID, ActorName: actorName, Status: in.Status,
			Note: evNote, IdempotencyKey: eventKey,
		}).Error; e != nil {
			return e
		}
		return audit(
			tx,
			p,
			"octo.issue.updated",
			id,
			map[string]string{"status": in.Status, "owner_uid": row.OwnerUID, "archive_state": row.ArchiveState},
		)
	})
	return &row, err
}

func audit(tx *gorm.DB, p Principal, action types.AuditAction, id string, details any) error {
	b, err := json.Marshal(details)
	if err != nil {
		return err
	}
	return tx.Create(
		&types.AuditLog{
			TenantID:    p.TenantID,
			ActorUserID: p.UserID,
			ActorRole:   "octo",
			Action:      action,
			ScopeType:   "octo_business",
			ScopeID:     id,
			Details:     types.JSON(b),
			CreatedAt:   time.Now(),
		},
	).Error
}
