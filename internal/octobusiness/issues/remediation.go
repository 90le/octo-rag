package issues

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
)

// PublishedSource implements the PublishedSource operation.
func PublishedSource(doc *types.Knowledge) *shared.RepairSource {
	if doc == nil || doc.Channel != "local_folder" || doc.ParseStatus != types.ParseStatusCompleted ||
		doc.ProcessedAt == nil || !types.IsPublishedKnowledgeForAnswer(doc) {
		return nil
	}
	var meta map[string]string
	if json.Unmarshal(doc.Metadata, &meta) != nil {
		return nil
	}
	for _, key := range []string{"datasource_id", "external_id", "source_version", "source_path"} {
		if meta[key] == "" {
			return nil
		}
	}
	return &shared.RepairSource{
		DocumentID: doc.ID,
		Version:    meta["source_version"],
		Path:       meta["source_path"],
		DataSource: meta["datasource_id"],
		ExternalID: meta["external_id"],
	}
}

// Remediation executes the Remediation operation on Service.
func (s *Service) Remediation(ctx context.Context, issue *shared.Issue) (*shared.RemediationView, error) {
	view := &shared.RemediationView{State: "unclaimed"}
	view.VerificationMode = "lightweight"
	db := s.DB.WithContext(ctx)
	found := db.Where("tenant_id = ? AND issue_id = ?", issue.TenantID, issue.ID).Limit(1).Find(&view.RemediationRecord)
	if found.Error != nil || found.RowsAffected == 0 {
		return view, found.Error
	}
	if view.VerificationMode == "" {
		view.VerificationMode = "strict"
	}
	base := view.Plan.Source
	if base == nil {
		view.State = "ready"
		if view.Plan.Cause == "material" {
			view.State = "needs_source"
		}
		return view, nil
	}
	var doc types.Knowledge
	result := db.Where("tenant_id = ? AND knowledge_base_id = ? AND channel = ?",
		issue.TenantID, issue.KnowledgeBaseID, "local_folder").
		Where("metadata->>'datasource_id' = ? AND metadata->>'external_id' = ?", base.DataSource, base.ExternalID).
		Limit(1).
		Find(&doc)
	if result.Error != nil {
		return nil, result.Error
	}
	view.Published = PublishedSource(&doc)
	view.State = "unavailable"
	if view.Published != nil {
		view.State = "ready"
		if view.Plan.WaitForUpdate && base.Version == view.Published.Version {
			view.State = "waiting"
		}
	}
	return view, nil
}

// SaveRemediation executes the SaveRemediation operation on Service.
func (s *Service) SaveRemediation(ctx context.Context, p shared.Principal, issue *shared.Issue, in shared.RemediationInput) error {
	if !p.Console || issue.TenantID != p.TenantID {
		return shared.ErrDenied
	}
	if !shared.Contains([]string{"material", "retrieval", "answer", "service", "permission"}, in.Cause) ||
		!shared.ValidText(in.Acceptance, 4000) || !shared.ValidText(in.Paraphrase, 2000) || !shared.ValidText(in.Counterexample, 2000) ||
		strings.TrimSpace(in.Paraphrase) == strings.TrimSpace(in.Counterexample) || len(in.DocumentID) > 128 ||
		(in.WaitForUpdate && in.DocumentID == "") || in.Revision < 0 {
		return shared.ErrInvalid
	}
	return s.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var active shared.Issue
		err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).
			Where("tenant_id = ? AND id = ? AND archive_state = '' AND status IN ?",
				p.TenantID, issue.ID, []string{"open", "inprogress"}).
			First(&active).
			Error
		if err != nil {
			return err
		}
		var current shared.RemediationRecord
		q := tx.Where("tenant_id = ? AND issue_id = ?", p.TenantID, issue.ID).Limit(1).Find(&current)
		if q.Error != nil {
			return q.Error
		}
		if in.Revision != current.Revision {
			return shared.ErrConflict
		}
		plan := shared.RemediationPlan{
			Cause: in.Cause, Acceptance: strings.TrimSpace(in.Acceptance), Paraphrase: strings.TrimSpace(in.Paraphrase),
			Counterexample: strings.TrimSpace(in.Counterexample), WaitForUpdate: in.WaitForUpdate,
		}
		if in.DocumentID != "" {
			// Editing the wording must not replace the baseline with a newer publication.
			if current.Plan.Source != nil && in.DocumentID == current.Plan.Source.DocumentID {
				plan.Source = current.Plan.Source
			} else {
				var doc types.Knowledge
				if err := tx.Where("tenant_id = ? AND knowledge_base_id = ? AND id = ?", p.TenantID,
					issue.KnowledgeBaseID, in.DocumentID).First(&doc).Error; err != nil {
					return err
				}
				plan.Source = PublishedSource(&doc)
				if plan.Source == nil {
					return shared.ErrInvalid
				}
			}
		}
		record := shared.RemediationRecord{
			IssueID:          issue.ID,
			TenantID:         p.TenantID,
			Coordinator:      p.UserID,
			Revision:         in.Revision + 1,
			VerificationMode: "strict",
			Plan:             plan,
			UpdatedAt:        time.Now().UTC(),
		}
		if current.Revision == 0 {
			if err := tx.Create(&record).Error; err != nil {
				return err
			}
		} else {
			record.Coordinator = current.Coordinator
			res := tx.Model(&record).Where("tenant_id = ? AND revision = ?", p.TenantID,
				in.Revision).Select("plan", "revision", "verification_mode", "updated_at").Updates(&record)
			if res.Error != nil {
				return res.Error
			}
			if res.RowsAffected != 1 {
				return shared.ErrConflict
			}
		}
		return shared.Audit(tx, p, "octo.issue.remediation_updated", issue.ID, map[string]string{"cause": in.Cause})
	})
}

// SetRemediationMode executes the SetRemediationMode operation on Service.
func (s *Service) SetRemediationMode(ctx context.Context, p shared.Principal, issue *shared.Issue, mode, reason string) error {
	if !p.Console || issue.TenantID != p.TenantID {
		return shared.ErrDenied
	}
	actorName := s.ResolveConsoleUserName(ctx, p.UserID, p.UserName)
	return s.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var current shared.RemediationRecord
		found := tx.Where("tenant_id = ? AND issue_id = ?", p.TenantID, issue.ID).Limit(1).Find(&current)
		if found.Error != nil {
			return found.Error
		}
		now := time.Now().UTC()
		if found.RowsAffected == 0 {
			if mode == "lightweight" {
				// Already in default lightweight mode; avoid duplicate audit noise.
				return nil
			}
			record := shared.RemediationRecord{
				IssueID:          issue.ID,
				TenantID:         p.TenantID,
				Coordinator:      p.UserID,
				Revision:         1,
				VerificationMode: "strict",
				Plan:             shared.RemediationPlan{Cause: "material"},
				UpdatedAt:        now,
			}
			if err := tx.Create(&record).Error; err != nil {
				return err
			}
		} else {
			curMode := current.VerificationMode
			if curMode == "" {
				curMode = "strict"
			}
			if curMode == mode && reason == "" {
				return nil
			}
			if err := tx.Model(&shared.RemediationRecord{}).
				Where("tenant_id = ? AND issue_id = ?", p.TenantID, issue.ID).
				Updates(map[string]any{"verification_mode": mode, "updated_at": now}).Error; err != nil {
				return err
			}
		}
		note := "已开启严格修订与三类回归门禁"
		if mode == "lightweight" {
			note = "已关闭严格门禁并退回轻量闭环模式"
		}
		if reason != "" {
			note += "：" + reason
		}
		ev := shared.IssueEvent{
			ID:             uuid.NewString(),
			TenantID:       p.TenantID,
			IssueID:        issue.ID,
			ActorUID:       p.UserID,
			ActorName:      actorName,
			Status:         issue.Status,
			Note:           note,
			IdempotencyKey: uuid.NewString(),
		}
		if err := tx.Create(&ev).Error; err != nil {
			return err
		}
		return shared.Audit(tx, p, "octo.issue.strict_mode_toggled", issue.ID, map[string]string{"mode": mode})
	})
}

// RequireVerifiedRepair executes the RequireVerifiedRepair operation on Service.
func (s *Service) RequireVerifiedRepair(ctx context.Context, issue *shared.Issue) error {
	v, err := s.Remediation(ctx, issue)
	if err != nil || v.Revision == 0 || v.VerificationMode == "lightweight" {
		return err
	}
	if v.State != "ready" {
		return shared.ErrRemediationChanged
	}
	if _, err = s.RetestAgent(ctx, issue); err != nil {
		return err
	}
	docID, version := "", ""
	if v.Published != nil {
		docID, version = v.Published.DocumentID, v.Published.Version
	}
	for _, scenario := range []string{"original", "paraphrase", "counterexample"} {
		var last shared.RetestRecord
		result := s.RetestRows(ctx, issue).
			Where("plan_revision = ? AND scenario = ? AND document_id = ? AND source_version = ?",
				v.Revision, scenario, docID, version).
			Order("created_at DESC, id DESC").
			Limit(1).
			Find(&last)
		if result.Error != nil {
			return result.Error
		}
		if last.State != "completed" || last.ReviewState != "verified" {
			return shared.ErrRemediationChanged
		}
	}
	return nil
}

// PrepareRun executes the PrepareRun operation on Service.
func (s *Service) PrepareRun(
	ctx context.Context,
	issue *shared.Issue,
	original, scenario string,
	revision int,
) (*shared.RetestRecord, error) {
	if scenario == "" {
		scenario = "original"
	}
	view, err := s.Remediation(ctx, issue)
	if err != nil {
		return nil, err
	}
	if view.Revision != revision || (view.Revision > 0 && view.State != "ready") {
		return nil, shared.ErrRemediationChanged
	}
	run := &shared.RetestRecord{Question: original, Scenario: scenario, PlanRevision: revision}
	switch scenario {
	case "original":
	case "paraphrase":
		run.Question = view.Plan.Paraphrase
	case "counterexample":
		run.Question = view.Plan.Counterexample
	default:
		return nil, shared.ErrInvalid
	}
	if !shared.ValidText(run.Question, 8000) {
		return nil, shared.ErrInvalid
	}
	if view.Published != nil {
		run.DocumentID, run.SourceVersion = view.Published.DocumentID, view.Published.Version
	}
	return run, nil
}

// ValidateRunVersion executes the ValidateRunVersion operation on Service.
func (s *Service) ValidateRunVersion(ctx context.Context, issue *shared.Issue, run *shared.RetestRecord) error {
	current, err := s.PrepareRun(ctx, issue, run.Question, run.Scenario, run.PlanRevision)
	if err != nil {
		return err
	}
	if current.DocumentID != run.DocumentID || current.SourceVersion != run.SourceVersion {
		return shared.ErrRemediationChanged
	}
	return nil
}
