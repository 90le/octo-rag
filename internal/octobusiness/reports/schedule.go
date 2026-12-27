package reports

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"
	_ "time/tzdata" // Embed IANA timezone database for report schedules.

	"github.com/Tencent/WeKnora/internal/logger"
	"github.com/Tencent/WeKnora/internal/octobusiness/shared"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"github.com/google/uuid"
	"github.com/hibiken/asynq"
	"github.com/robfig/cron/v3"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// NextWeekly implements the NextWeekly operation.
func NextWeekly(s shared.ReportSchedule, after time.Time) (time.Time, error) {
	if s.Weekday < 0 || s.Weekday > 6 || s.Hour < 0 || s.Hour > 23 || s.Minute < 0 || s.Minute > 59 {
		return time.Time{}, shared.ErrInvalid
	}
	loc, err := time.LoadLocation(s.Timezone)
	if err != nil {
		return time.Time{}, shared.ErrInvalid
	}
	local := after.In(loc)
	for offset := 0; offset <= 7; offset++ {
		day := local.AddDate(0, 0, offset)
		candidate := time.Date(day.Year(), day.Month(), day.Day(), s.Hour, s.Minute, 0, 0, loc)
		if int(candidate.Weekday()) == s.Weekday && candidate.After(after) {
			return candidate.UTC(), nil
		}
	}
	return time.Time{}, shared.ErrInvalid
}

// ListReportSchedules executes the ListReportSchedules operation on Service.
func (s *Service) ListReportSchedules(ctx context.Context) ([]shared.ReportSchedule, error) {
	p, err := shared.CurrentPrincipal(ctx)
	if err != nil || !p.Console {
		return nil, shared.ErrDenied
	}
	rows := []shared.ReportSchedule{}
	err = s.DB.WithContext(ctx).Where("tenant_id = ?", p.TenantID).Order("name, id").Limit(200).Find(&rows).Error
	for i := range rows {
		HydrateScheduleTargets(&rows[i])
	}
	return rows, err
}

// PutReportSchedule executes the PutReportSchedule operation on Service.
func (s *Service) PutReportSchedule(ctx context.Context, input shared.ReportSchedule) (*shared.ReportSchedule, error) {
	p, err := shared.CurrentPrincipal(ctx)
	if err != nil || !p.Console {
		return nil, shared.ErrDenied
	}
	if err = SerializeScheduleTargets(&input); err != nil {
		return nil, err
	}
	next, err := NormalizeReportSchedule(&input, time.Now())
	if err != nil {
		return nil, err
	}
	input.TenantID = p.TenantID
	input.NextRunAt = next
	cb := s.Callbacks()
	if input.Enabled && len(input.DeliveryTargets) == 0 {
		if cb.ReportPrincipal == nil {
			return nil, shared.ErrDenied
		}
		checked, e := cb.ReportPrincipal(ctx, input.ValidationSource())
		if e != nil {
			return nil, e
		}
		if _, e = shared.CurrentPrincipal(checked); e != nil {
			return nil, e
		}
	}
	if input.ID == "" {
		input.ID = uuid.NewString()
		input.CreatedBy = p.UserID
		input.CreatedAt = time.Now()
		input.LastRunAt = nil
		input.LastStatus = ""
		input.LastError = ""
	} else {
		var old shared.ReportSchedule
		if err = s.DB.WithContext(ctx).Where("tenant_id = ? AND id = ?", p.TenantID, input.ID).First(&old).Error; err != nil {
			return nil, err
		}
		input.CreatedBy = old.CreatedBy
		input.CreatedAt = old.CreatedAt
		input.LastRunAt = old.LastRunAt
		input.LastStatus = old.LastStatus
		input.LastError = old.LastError
	}
	input.UpdatedAt = time.Now()
	err = s.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if e := tx.Save(&input).Error; e != nil {
			return e
		}
		return shared.Audit(tx, p, "octo.report.configured", input.ID, map[string]any{"enabled": input.Enabled, "scope_id": input.ScopeID, "recipient_type": input.RecipientType})
	})
	return &input, err
}

// DeleteReportSchedule executes the DeleteReportSchedule operation on Service.
func (s *Service) DeleteReportSchedule(ctx context.Context, id string) error {
	p, err := shared.CurrentPrincipal(ctx)
	if err != nil || !p.Console {
		return shared.ErrDenied
	}
	return s.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		r := tx.Where("tenant_id = ? AND id = ?", p.TenantID, id).Delete(&shared.ReportSchedule{})
		if r.Error != nil {
			return r.Error
		}
		if r.RowsAffected == 0 {
			return gorm.ErrRecordNotFound
		}
		return shared.Audit(tx, p, "octo.report.deleted", id, nil)
	})
}

// StartReports executes the StartReports operation on Service.
func (s *Service) StartReports(ctx context.Context, queue interfaces.TaskEnqueuer, models shared.QualityModelResolver) error {
	if queue == nil || s.ReportCron != nil {
		return shared.ErrInvalid
	}
	scheduler := cron.New(cron.WithChain(cron.Recover(cron.DefaultLogger), cron.SkipIfStillRunning(cron.DefaultLogger)))
	if _, err := scheduler.AddFunc("* * * * *", func() {
		scanCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		_ = s.EnqueueDueReports(scanCtx, queue, time.Now())
	}); err != nil {
		return err
	}
	if models != nil {
		s.ReportModels = models
		if _, err := scheduler.AddFunc("* * * * *", func() {
			work, cancel := context.WithTimeout(ctx, 4*time.Minute)
			defer cancel()
			if s.RunQualityReviews != nil {
				if err := s.RunQualityReviews(work, models); err != nil {
					logger.Warnf(work, "[Octo] scheduled quality review incomplete: %v", err)
				}
			}
		}); err != nil {
			return err
		}
	}
	s.ReportCron = scheduler
	scheduler.Start()
	return nil
}

// StopReports executes the StopReports operation on Service.
func (s *Service) StopReports() {
	if s.ReportCron != nil {
		stopped := s.ReportCron.Stop()
		<-stopped.Done()
	}
}

// EnqueueDueReports executes the EnqueueDueReports operation on Service.
func (s *Service) EnqueueDueReports(ctx context.Context, queue interfaces.TaskEnqueuer, now time.Time) error {
	if err := shared.ExpireIssueRetests(s.DB.WithContext(ctx).Model(&shared.RetestRecord{}), now); err != nil {
		return err
	}
	if err := s.RecoverInterruptedReports(ctx, now); err != nil {
		return err
	}
	var schedules []shared.ReportSchedule
	source := s.DB.WithContext(ctx).Where("enabled = ? AND frequency <> 'manual' AND next_run_at <= ?", true, now).
		Order("next_run_at, id").Limit(100)
	if err := source.Find(&schedules).Error; err != nil {
		return err
	}
	for _, schedule := range schedules {
		payload, err := json.Marshal(shared.ReportTask{TenantID: schedule.TenantID, ScheduleID: schedule.ID, DueAt: schedule.NextRunAt, Revision: schedule.UpdatedAt})
		if err != nil {
			return err
		}
		key := "octoreport:" + schedule.ID + ":" + schedule.NextRunAt.UTC().Format("200601021504")
		_, err = queue.Enqueue(asynq.NewTask(shared.TypeReportSend, payload), asynq.TaskID(key), asynq.Queue(types.QueueSync), asynq.MaxRetry(0), asynq.Timeout(shared.ReportTaskTimeout))
		if err != nil && !errors.Is(err, asynq.ErrTaskIDConflict) {
			_ = s.DB.WithContext(ctx).Model(&shared.ReportSchedule{}).Where("id = ? AND updated_at = ?", schedule.ID, schedule.UpdatedAt).UpdateColumns(map[string]any{"last_status": "queue_failed", "last_error": "Unable to enqueue report; the scheduler will retry"}).Error
			continue
		}
		next, err := NextReportTime(schedule, now)
		if err != nil {
			return err
		}
		if err = s.DB.WithContext(ctx).Model(&shared.ReportSchedule{}).Where("id = ? AND next_run_at = ? AND updated_at = ?", schedule.ID, schedule.NextRunAt, schedule.UpdatedAt).UpdateColumns(map[string]any{"next_run_at": next}).Error; err != nil {
			return err
		}
	}
	return nil
}

// ProcessReportTask executes the ProcessReportTask operation on Service.
func (s *Service) ProcessReportTask(ctx context.Context, task *asynq.Task) error {
	ctx, cancel := context.WithTimeout(ctx, shared.ReportTaskTimeout)
	defer cancel()
	var input shared.ReportTask
	if json.Unmarshal(task.Payload(), &input) != nil || input.TenantID == 0 || input.ScheduleID == "" {
		return shared.ErrInvalid
	}
	var schedule shared.ReportSchedule
	err := s.DB.WithContext(ctx).Where("id = ? AND tenant_id = ? AND enabled = ?", input.ScheduleID, input.TenantID, true).First(&schedule).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	if !schedule.UpdatedAt.Equal(input.Revision) {
		return nil
	}
	key := shared.Digest("report", shared.FmtTenant(schedule.TenantID), schedule.ID, input.DueAt.UTC().Format(time.RFC3339Nano))
	schedule.RunKey = key
	run := shared.ReportRun{
		ID: key, TenantID: schedule.TenantID, ScheduleID: schedule.ID, DueAt: input.DueAt,
		Status: "sending", Revision: &schedule.UpdatedAt,
	}
	claim := s.DB.WithContext(ctx).Clauses(clause.OnConflict{DoNothing: true}).Create(&run)
	if claim.Error != nil {
		return claim.Error
	}
	if claim.RowsAffected == 0 {
		return nil
	}
	now := time.Now().UTC()
	_ = s.DB.WithContext(ctx).Model(&shared.ReportSchedule{}).Where("id = ?", schedule.ID).UpdateColumns(map[string]any{"last_status": "sending", "last_error": "", "last_run_at": now}).Error
	status, message := "sent", ""
	cb := s.Callbacks()
	sendErr := func() error {
		if cb.ReportPrincipal == nil {
			return shared.ErrDenied
		}
		reportCtx, e := cb.ReportPrincipal(ctx, schedule.ValidationSource())
		if e != nil {
			return e
		}
		reportCtx, e = s.GuardReportSchedule(reportCtx, schedule)
		if e != nil {
			return e
		}
		originalPrincipal, e := shared.CurrentPrincipal(reportCtx)
		if e != nil {
			return shared.ErrDenied
		}
		report, e := s.PrepareReport(reportCtx, originalPrincipal, schedule, &run, nil, nil)
		if e != nil {
			return e
		}
		skip, e := s.ReportShouldSkip(ctx, schedule, report, run)
		if e != nil {
			return e
		}
		if skip != "" {
			status = "skipped"
			run.ErrorCode = skip
			return nil
		}
		if schedule.Mode == "generate" || schedule.Mode == "approval" {
			status = "generated"
			if schedule.Mode == "approval" {
				status = "pending"
			}
			return nil
		}
		if cb.ReportDelivery == nil {
			return shared.ErrDenied
		}
		var file *shared.ReportArtifact
		if schedule.Format != "text" {
			file, e = ReportFile(report, schedule.Format)
			if e != nil {
				return e
			}
		}
		freshCtx, e := cb.ReportPrincipal(ctx, schedule)
		if e != nil {
			return shared.ErrDenied
		}
		freshPrincipal, e := shared.CurrentPrincipal(freshCtx)
		if e != nil || shared.ReportAuthority(originalPrincipal) != shared.ReportAuthority(freshPrincipal) {
			return shared.ErrDenied
		}
		if e = s.EnsureReportScheduleCurrent(ctx, schedule); e != nil {
			return e
		}
		return cb.ReportDelivery(shared.WithReportAuthority(reportCtx, originalPrincipal), schedule, report, file)
	}()
	if sendErr != nil {
		status = "failed"
		message = "报告未确认送达。请核对渠道、来源与接收目标，再决定是否补发。"
		if errors.Is(sendErr, shared.ErrReportScheduleChanged) {
			message = "订阅已修改或停用，本期报告已停止发送。"
		}
	}
	write, writeCancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer writeCancel()
	if sendErr != nil {
		run.ErrorCode = shared.ReportErrorCode(sendErr)
	}
	runPatch := map[string]any{"status": status, "updated_at": time.Now(), "error_code": run.ErrorCode}
	if err = s.DB.WithContext(write).Model(&shared.ReportRun{}).Where("id = ? AND status = 'sending'", key).
		Updates(runPatch).Error; err != nil {
		return err
	}
	planPatch := map[string]any{"last_status": status, "last_error": message, "last_run_at": now}
	if err = s.DB.WithContext(write).Model(&shared.ReportSchedule{}).
		Where("id = ? AND tenant_id = ? AND updated_at = ?", schedule.ID, schedule.TenantID, schedule.UpdatedAt).
		UpdateColumns(planPatch).Error; err != nil {
		return err
	}
	if sendErr != nil {
		return fmt.Errorf("scheduled report delivery failed: %w", shared.ErrDenied)
	}
	return nil
}

// EnsureReportScheduleCurrent executes the EnsureReportScheduleCurrent operation on Service.
func (s *Service) EnsureReportScheduleCurrent(ctx context.Context, schedule shared.ReportSchedule) error {
	var count int64
	query := s.DB.WithContext(ctx).Model(&shared.ReportSchedule{}).
		Where("id = ? AND tenant_id = ? AND updated_at = ?", schedule.ID, schedule.TenantID, schedule.UpdatedAt)
	if !schedule.Manual {
		query = query.Where("enabled = ?", true)
	}
	if err := query.Count(&count).Error; err != nil {
		return err
	}
	if count != 1 {
		return shared.ErrReportScheduleChanged
	}
	return nil
}

// GuardReportSchedule executes the GuardReportSchedule operation on Service.
func (s *Service) GuardReportSchedule(ctx context.Context, schedule shared.ReportSchedule) (context.Context, error) {
	if err := s.EnsureReportScheduleCurrent(ctx, schedule); err != nil {
		return nil, err
	}
	principal, ok := shared.PrincipalFromContext(ctx)
	if !ok {
		return nil, shared.ErrDenied
	}
	originalValidation := principal.Validate
	original := principal
	principal.Validate = func(callCtx context.Context) (shared.Principal, error) {
		if err := s.EnsureReportScheduleCurrent(callCtx, schedule); err != nil {
			return shared.Principal{}, err
		}
		if originalValidation != nil {
			return originalValidation(callCtx)
		}
		return original, nil
	}
	return shared.WithPrincipal(ctx, principal), nil
}

// RecoverInterruptedReports executes the RecoverInterruptedReports operation on Service.
func (s *Service) RecoverInterruptedReports(ctx context.Context, now time.Time) error {
	cutoff := now.Add(-shared.ReportTaskTimeout - shared.ReportRecoveryGrace)
	generate := s.DB.WithContext(ctx).Model(&shared.ReportRun{}).
		Where("status = 'generating' AND updated_at < ?", cutoff).
		Updates(map[string]any{"status": "failed", "error_code": "generation_interrupted"})
	if generate.Error != nil {
		return generate.Error
	}
	var runs []shared.ReportRun
	if err := s.DB.WithContext(ctx).Where("status = ? AND updated_at < ?", "sending", cutoff).Order("updated_at, id").Limit(100).Find(&runs).Error; err != nil {
		return err
	}
	for _, run := range runs {
		err := s.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
			claimed := tx.Model(&shared.ReportRun{}).Where("id = ? AND tenant_id = ? AND status = ? AND updated_at < ?", run.ID, run.TenantID, "sending", cutoff).Updates(map[string]any{"status": "uncertain", "updated_at": now})
			if claimed.Error != nil {
				return claimed.Error
			}
			if claimed.RowsAffected == 0 {
				return nil
			}
			var latest shared.ReportRun
			if err := tx.Where("tenant_id = ? AND schedule_id = ?", run.TenantID, run.ScheduleID).Order("due_at DESC, created_at DESC, id DESC").First(&latest).Error; err != nil {
				return err
			}
			if latest.ID != run.ID {
				return nil
			}
			return tx.Model(&shared.ReportSchedule{}).Where("id = ? AND tenant_id = ?", run.ScheduleID, run.TenantID).UpdateColumns(map[string]any{"last_status": "failed", "last_error": "上次报告发送被中断，是否送达尚不确定；系统不会自动重发。请先核对目标会话，再决定是否手动发送。"}).Error
		})
		if err != nil {
			return err
		}
	}
	return s.RecoverInterruptedReportDeliveries(ctx, cutoff)
}
