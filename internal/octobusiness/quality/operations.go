package quality

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/Tencent/WeKnora/internal/octobusiness/shared"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/google/uuid"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
	gormlogger "gorm.io/gorm/logger"
)

var qualityRunNowGuard sync.Map // map[uint64]bool

// QualityOperationRow executes the QualityOperationRow operation on Service.
func (s *Service) QualityOperationRow(ctx context.Context, scope *shared.QualityScope, id string) (shared.QualityRow, error) {
	var entry QualityInboxRow
	if !shared.ValidText(id, 255) {
		return shared.QualityRow{}, shared.ErrInvalid
	}
	if err := s.QualityInbox(ctx, scope).Where("message_id = ?", id).Take(&entry).Error; err != nil {
		return shared.QualityRow{}, err
	}
	row, ok := entry.Row(scope)
	if !ok {
		return shared.QualityRow{}, shared.ErrDenied
	}
	row.GroupKey = QualityGroupKey(scope, row)
	return row, nil
}

// QualityBatch executes the QualityBatch operation on Service.
func (s *Service) QualityBatch(
	ctx context.Context, in shared.QualityBatchInput,
) ([]shared.OperationResult, error) {
	p, err := shared.CurrentPrincipal(ctx)
	if err != nil || !p.Console {
		return nil, shared.ErrDenied
	}
	if !shared.Contains([]string{
		"review", "topic", "disposition", "link", "unlink",
		"merge", "split", "archive", "trash", "restore", "delete",
	}, in.Action) ||
		len(in.Messages) == 0 ||
		len(in.Messages) > 100 ||
		len(in.Value) > 160 {
		return nil, shared.ErrInvalid
	}
	if in.Action == "disposition" &&
		!shared.Contains([]string{"", "seen", "watch", "dismiss", "archived", "trash", "deleted"}, in.Value) {
		return nil, shared.ErrInvalid
	}
	if strings.TrimSpace(in.ScopeID) == "" {
		return s.QualityBatchV3(ctx, p, in)
	}
	scope, err := s.QualityScope(ctx, in.ScopeID)
	if err != nil {
		return nil, err
	}
	if in.Action == "review" && !scope.Permits(in.LibraryID) {
		return nil, shared.ErrDenied
	}
	groupID := ""
	var canonical shared.QualityRow
	switch in.Action {
	case "split":
		groupID = uuid.NewString()
	case "merge":
		canonical, err = s.QualityOperationRow(ctx, scope, in.Value)
		if err != nil {
			return nil, err
		}
		groupID = canonical.GroupKey
		var saved shared.QualityReview
		query := s.QualityReviewQuery(ctx, scope).Where("message_id = ?", canonical.ID)
		if err := query.Take(&saved).Error; err == nil && saved.GroupID != "" {
			groupID = saved.GroupID
		}
	}
	var linked shared.Issue
	if in.Action == "link" {
		err = s.IssueQuery(ctx, p, shared.IssueFilter{Visibility: "all"}).
			Where("id = ? AND channel_id = ? AND scope_id = ?", in.Value, scope.ChannelID, scope.ID).Take(&linked).Error
		if err != nil || !scope.Permits(linked.KnowledgeBaseID) {
			return nil, shared.ErrDenied
		}
	}
	seen := map[string]bool{}
	for _, id := range in.Messages {
		if seen[id] || !shared.ValidText(id, 255) {
			return nil, shared.ErrInvalid
		}
		seen[id] = true
	}
	results := make([]shared.OperationResult, 0, len(in.Messages))
	for _, id := range in.Messages {
		err := s.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
			scoped := s.withDB(tx)
			row, err := scoped.QualityOperationRow(ctx, scope, id)
			if err != nil {
				return err
			}
			review := shared.QualityReview{
				TenantID: p.TenantID, ChannelID: scope.ChannelID, ScopeID: scope.ID,
				MessageID: id, UpdatedAt: time.Now().UTC(),
			}
			columns := []string{"updated_at"}
			switch in.Action {
			case "review":
				if !shared.Contains(row.Libraries, in.LibraryID) {
					return shared.ErrDenied
				}
				return scoped.EnqueueQualityReview(ctx, scope, review, in.LibraryID)
			case "topic":
				review.Topic = strings.TrimSpace(in.Value)
				columns = append(columns, "topic")
			case "disposition":
				if in.Value == "deleted" {
					var existing shared.QualityReview
					if err := scoped.QualityReviewQuery(ctx, scope).Where("message_id = ?",
						id).Take(&existing).Error; err != nil ||
						existing.Disposition != "trash" {
						return shared.ErrConflict
					}
				}
				review.Disposition = in.Value
				columns = append(columns, "disposition")
			case "archive":
				review.Disposition = "archived"
				columns = append(columns, "disposition")
			case "trash":
				review.Disposition = "trash"
				columns = append(columns, "disposition")
			case "restore":
				review.Disposition = ""
				columns = append(columns, "disposition")
			case "delete":
				var existing shared.QualityReview
				if err := scoped.QualityReviewQuery(ctx, scope).Where("message_id = ?",
					id).Take(&existing).Error; err != nil ||
					existing.Disposition != "trash" {
					return shared.ErrConflict
				}
				review.Disposition = "deleted"
				columns = append(columns, "disposition")
			case "link":
				if !shared.Contains(row.Libraries, linked.KnowledgeBaseID) {
					return shared.ErrDenied
				}
				review.IssueID = linked.ID
				review.Disposition = ""
				columns = append(columns, "issue_id", "disposition")
			case "unlink":
				review.IssueID = ""
				columns = append(columns, "issue_id")
			case "merge", "split":
				if in.Action == "merge" && !SameQualityLibraries(row.Libraries, canonical.Libraries) {
					return shared.ErrDenied
				}
				review.GroupID = groupID
				columns = append(columns, "group_id")
			}
			if err := scoped.WriteQualityReview(ctx, review, columns); err != nil {
				return err
			}
			return shared.Audit(tx, p, types.AuditAction("octo.quality."+in.Action), id,
				map[string]string{"scope_id": in.ScopeID})
		})
		results = append(results, shared.OperationResult{ID: id, State: shared.OperationState(err)})
	}
	return results, nil
}

// SameQualityLibraries implements the SameQualityLibraries operation.
func SameQualityLibraries(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	a, b = slices.Clone(a), slices.Clone(b)
	slices.Sort(a)
	slices.Sort(b)
	return slices.Equal(a, b)
}

// EnqueueQualityReview executes the EnqueueQualityReview operation on Service.
func (s *Service) EnqueueQualityReview(
	ctx context.Context, scope *shared.QualityScope, review shared.QualityReview, library string,
) error {
	if err := s.WriteQualityReview(ctx, review, []string{"updated_at"}); err != nil {
		return err
	}
	query := s.QualityReviewQuery(ctx, scope).Where("message_id = ? AND state <> 'working'", review.MessageID)
	change := query.Updates(map[string]any{
		"state": "queued", "library_id": library, "available_at": nil, "attempt_count": 0,
	})
	if change.Error != nil {
		return change.Error
	}
	if change.RowsAffected != 1 {
		return shared.ErrConflict
	}
	return nil
}

// QualityDefaults implements the QualityDefaults operation.
func QualityDefaults(tenant uint64) shared.QualitySettings {
	return shared.QualitySettings{TenantID: tenant, PerRun: 4, DailyLimit: 24, SamplePercent: 10}
}

// ReadQualitySettings executes the ReadQualitySettings operation on Service.
func (s *Service) ReadQualitySettings(ctx context.Context, tenant uint64) (shared.QualitySettings, error) {
	var settings shared.QualitySettings
	err := s.DB.WithContext(ctx).Where("tenant_id = ?", tenant).Take(&settings).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return QualityDefaults(tenant), nil
	}
	return settings, err
}

// WriteQualitySettings executes the WriteQualitySettings operation on Service.
func (s *Service) WriteQualitySettings(
	ctx context.Context, models shared.QualityModelResolver, settings shared.QualitySettings,
) (shared.QualitySettings, error) {
	p, err := shared.CurrentPrincipal(ctx)
	if err != nil || !p.Console {
		return settings, shared.ErrDenied
	}
	if settings.PerRun < 1 || settings.PerRun > 100 || settings.DailyLimit < settings.PerRun ||
		settings.DailyLimit > 10000 || settings.SamplePercent < 0 || settings.SamplePercent > 100 ||
		settings.ModelID != "" && !shared.ValidText(settings.ModelID, 36) {
		return settings, shared.ErrInvalid
	}
	if settings.ModelID != "" {
		if models == nil {
			return settings, shared.ErrInvalid
		}
		if _, err := models.GetChatModel(ctx, settings.ModelID); err != nil {
			return settings, shared.ErrInvalid
		}
	}
	settings.TenantID, settings.UpdatedAt = p.TenantID, time.Now().UTC()
	err = s.DB.WithContext(ctx).Clauses(clause.OnConflict{UpdateAll: true}).Create(&settings).Error
	return settings, err
}

// WriteQualityReview executes the WriteQualityReview operation on Service.
func (s *Service) WriteQualityReview(ctx context.Context, review shared.QualityReview, columns []string) error {
	return s.DB.Session(&gorm.Session{Logger: gormlogger.Discard}).WithContext(ctx).
		Clauses(clause.OnConflict{
			Columns: []clause.Column{
				{Name: "tenant_id"}, {Name: "channel_id"}, {Name: "scope_id"}, {Name: "message_id"},
			},
			DoUpdates: clause.AssignmentColumns(columns),
		}).Create(&review).Error
}

func qualityAdvice(category string) string {
	switch category {
	case "adequate":
		return "dismiss"
	case "uncertain":
		return "uncertain"
	case "watch":
		return "watch"
	default:
		return "process"
	}
}

// QualityFindingFields implements the QualityFindingFields operation.
func QualityFindingFields(model string, finding shared.QualityFinding, signature string) map[string]any {
	body, _ := json.Marshal(finding)
	return map[string]any{
		"state": "done", "suggestion": qualityAdvice(finding.Category), "model_id": model,
		"finding": string(body), "evidence_signature": signature, "available_at": nil,
		"updated_at": time.Now().UTC(),
	}
}

// RecordQualityFinding executes the RecordQualityFinding operation on Service.
func (s *Service) RecordQualityFinding(
	ctx context.Context, review shared.QualityReview, model string, finding shared.QualityFinding, signature string,
) error {
	review.UpdatedAt = time.Now().UTC()
	if err := s.WriteQualityReview(ctx, review, []string{"updated_at"}); err != nil {
		return err
	}
	fields := QualityFindingFields(model, finding, signature)
	fields["library_id"] = review.LibraryID
	fields["topic"] = gorm.Expr("CASE WHEN topic = '' THEN ? ELSE topic END", shared.LimitQualityText(finding.Topic, 120))
	return s.DB.Session(&gorm.Session{Logger: gormlogger.Discard}).WithContext(ctx).Model(&shared.QualityReview{}).
		Where("tenant_id = ? AND channel_id = ? AND scope_id = ? AND message_id = ?",
			review.TenantID, review.ChannelID, review.ScopeID, review.MessageID).
		Updates(fields).Error
}
