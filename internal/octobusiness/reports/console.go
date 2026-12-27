package reports

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/Tencent/WeKnora/internal/octobusiness/shared"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// PreviewReportSchedule executes the PreviewReportSchedule operation on Service.
func (s *Service) PreviewReportSchedule(
	ctx context.Context, plan shared.ReportSchedule, dates shared.ReportDates,
) (next, from, to time.Time, err error) {
	now := time.Now().UTC()
	next, err = NormalizeReportSchedule(&plan, now)
	if err != nil {
		return time.Time{}, time.Time{}, time.Time{}, err
	}
	p, _ := shared.CurrentPrincipal(ctx)
	plan.TenantID = p.TenantID
	due := next
	if due.IsZero() {
		due = now
	}
	from, to, err = s.ReportPeriod(ctx, plan, due, dates.From, dates.To)
	if err != nil {
		return time.Time{}, time.Time{}, time.Time{}, err
	}
	_, err = s.ReportContext(ctx, plan.ValidationSource())
	return next, from, to, err
}

// ReportContext executes the ReportContext operation on Service.
func (s *Service) ReportContext(ctx context.Context, plan shared.ReportSchedule) (context.Context, error) {
	cb := s.Callbacks()
	if cb.ReportPrincipal == nil {
		return nil, shared.ReportAccessError("channel")
	}
	return cb.ReportPrincipal(ctx, plan)
}

// ConsolePlan executes the ConsolePlan operation on Service.
func (s *Service) ConsolePlan(ctx context.Context, id string) (shared.ReportSchedule, error) {
	var plan shared.ReportSchedule
	p, err := shared.CurrentPrincipal(ctx)
	if err != nil || !p.Console {
		return plan, shared.ErrDenied
	}
	err = s.DB.WithContext(ctx).Where("tenant_id = ? AND id = ?", p.TenantID, id).Take(&plan).Error
	return plan, err
}

// ReportHistory executes the ReportHistory operation on Service.
func (s *Service) ReportHistory(ctx context.Context, plan shared.ReportSchedule) ([]shared.ReportRun, error) {
	rows := []shared.ReportRun{}
	err := s.DB.WithContext(ctx).Omit("snapshot").
		Where("tenant_id = ? AND schedule_id = ?", plan.TenantID, plan.ID).
		Order("due_at DESC, id").Limit(100).Find(&rows).Error
	return rows, err
}

// GenerateConsoleReport executes the GenerateConsoleReport operation on Service.
func (s *Service) GenerateConsoleReport(
	ctx context.Context, plan shared.ReportSchedule, input shared.ReportDates,
) (*shared.ReportRun, error) {
	ctx, cancel := context.WithTimeout(ctx, shared.ReportTaskTimeout)
	defer cancel()
	plan.Manual = true
	reportCtx, err := s.ReportContext(ctx, plan.ValidationSource())
	if err != nil {
		return nil, err
	}
	reportCtx, err = s.GuardReportSchedule(reportCtx, plan)
	if err != nil {
		return nil, err
	}
	p, err := shared.CurrentPrincipal(reportCtx)
	if err != nil {
		return nil, err
	}
	due := time.Now().UTC().Truncate(time.Minute).Add(time.Minute)
	from, to, err := s.ReportPeriod(ctx, plan, due, input.From, input.To)
	if err != nil {
		return nil, err
	}
	id := shared.Digest("manual-report", shared.FmtTenant(plan.TenantID), plan.ID, plan.UpdatedAt.UTC().Format(time.RFC3339Nano),
		from.Format(time.RFC3339Nano), to.Format(time.RFC3339Nano))
	run := shared.ReportRun{
		ID: id, TenantID: plan.TenantID, ScheduleID: plan.ID, DueAt: due, Status: "generating",
		Revision: &plan.UpdatedAt, FromAt: &from, ToAt: &to,
	}
	claim := s.DB.WithContext(ctx).Clauses(clause.OnConflict{DoNothing: true}).Create(&run)
	if claim.Error != nil {
		return nil, claim.Error
	}
	if claim.RowsAffected != 1 {
		if err := s.ReportRunQuery(ctx, plan, id).Take(&run).Error; err != nil {
			return nil, err
		}
		retry := s.ReportRunQuery(ctx, plan, id).
			Where("status = 'failed' AND snapshot = ''").
			Updates(map[string]any{"status": "generating", "error_code": "", "due_at": due})
		if retry.Error != nil || retry.RowsAffected != 1 {
			return &run, retry.Error
		}
		run.Status, run.ErrorCode, run.DueAt = "generating", "", due
	}
	report, processErr := s.PrepareReport(reportCtx, p, plan, &run, input.From, input.To)
	run.Status = "generated"
	if plan.Mode != "generate" {
		run.Status = "pending"
	}
	if processErr == nil {
		if file, fileErr := ReportFile(report, "markdown"); fileErr == nil {
			run.Summary = file.Content
		}
	} else {
		run.Status, run.ErrorCode = "failed", shared.ReportErrorCode(processErr)
		if run.ErrorCode == "delivery_unconfirmed" {
			run.ErrorCode = "generation_failed"
		}
	}
	write, cancelWrite := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancelWrite()
	err = s.ReportRunQuery(write, plan, id).
		Updates(map[string]any{"status": run.Status, "error_code": run.ErrorCode}).Error
	return &run, err
}

// ReportRunQuery executes the ReportRunQuery operation on Service.
func (s *Service) ReportRunQuery(ctx context.Context, plan shared.ReportSchedule, id string) *gorm.DB {
	return s.DB.WithContext(ctx).Model(&shared.ReportRun{}).
		Where("tenant_id = ? AND schedule_id = ? AND id = ?", plan.TenantID, plan.ID, id)
}

// LoadReportRun executes the LoadReportRun operation on Service.
func (s *Service) LoadReportRun(
	ctx context.Context, plan shared.ReportSchedule, id string,
) (*shared.ReportRun, context.Context, error) {
	var run shared.ReportRun
	err := s.ReportRunQuery(ctx, plan, id).Take(&run).Error
	if err != nil || run.Snapshot == "" {
		return &run, nil, err
	}
	reportCtx, err := s.ReportContext(ctx, plan.ValidationSource())
	if err != nil {
		return nil, nil, err
	}
	p, err := shared.CurrentPrincipal(reportCtx)
	if err != nil || run.Authority != shared.ReportAuthority(p) {
		return nil, nil, shared.ErrDenied
	}
	var report shared.Report
	if json.Unmarshal([]byte(run.Snapshot), &report) != nil {
		return nil, nil, shared.ErrConflict
	}
	file, err := ReportFile(&report, "markdown")
	if err != nil {
		return nil, nil, err
	}
	run.Summary = file.Content
	return &run, shared.WithReportAuthority(reportCtx, p), nil
}

// SendReportRun executes the SendReportRun operation on Service.
func (s *Service) SendReportRun(ctx context.Context, plan shared.ReportSchedule, id string) (*shared.ReportRun, error) {
	ctx, cancel := context.WithTimeout(ctx, shared.ReportTaskTimeout)
	defer cancel()
	plan.Manual = true
	cb := s.Callbacks()
	if plan.Mode == "generate" || cb.ReportDelivery == nil {
		return nil, shared.ErrDenied
	}
	run, reportCtx, err := s.LoadReportRun(ctx, plan, id)
	if err != nil {
		return nil, err
	}
	if run.Status == "sent" || run.Status == "uncertain" {
		return run, nil
	}
	if run.Status != "pending" || run.Revision == nil || !run.Revision.Equal(plan.UpdatedAt) || reportCtx == nil {
		return nil, shared.ErrConflict
	}
	var report shared.Report
	if json.Unmarshal([]byte(run.Snapshot), &report) != nil {
		return nil, shared.ErrConflict
	}
	var file *shared.ReportArtifact
	if plan.Format != "text" {
		file, err = ReportFile(&report, plan.Format)
		if err != nil {
			return nil, err
		}
	}
	reportCtx, err = s.GuardReportSchedule(reportCtx, plan)
	if err != nil {
		return nil, err
	}
	p, err := shared.CurrentPrincipal(ctx)
	if err != nil || !p.Console {
		return nil, shared.ErrDenied
	}
	err = s.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		claim := tx.Model(&shared.ReportRun{}).
			Where("tenant_id = ? AND schedule_id = ? AND id = ?", plan.TenantID, plan.ID, id).
			Where("status = 'pending'").
			Update("status", "sending")
		if claim.Error != nil {
			return claim.Error
		}
		if claim.RowsAffected != 1 {
			return shared.ErrConflict
		}
		return shared.Audit(tx, p, "octo.report.approved", plan.ID, map[string]string{"run_id": id})
	})
	if err != nil {
		return nil, err
	}
	plan.RunKey = id
	sendErr := cb.ReportDelivery(reportCtx, plan, &report, file)
	run.Status, run.ErrorCode = "sent", shared.ReportErrorCode(sendErr)
	if sendErr != nil {
		run.Status = "uncertain"
		if errors.Is(sendErr, shared.ErrDenied) || errors.Is(sendErr, shared.ErrReportScheduleChanged) {
			run.Status = "failed"
		}
	}
	write, cancelWrite := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancelWrite()
	err = s.ReportRunQuery(write, plan, id).
		Updates(map[string]any{"status": run.Status, "error_code": run.ErrorCode}).Error
	return run, err
}
