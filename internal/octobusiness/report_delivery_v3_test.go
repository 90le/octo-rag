package octobusiness

import (
	"context"
	"errors"
	"fmt"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func seedDelivery(t *testing.T, status string) (*Service, Principal, ReportRun, ReportRunDelivery) {
	t.Helper()
	s := testService(t)
	p, err := currentPrincipal(consoleTestContext())
	require.NoError(t, err)
	run := ReportRun{ID: "run", TenantID: p.TenantID, ScheduleID: "adhoc", DueAt: time.Now(), Status: status, Snapshot: "{}"}
	require.NoError(t, s.db.Create(&run).Error)
	row := ReportRunDelivery{ID: "delivery", TenantID: p.TenantID, RunID: run.ID, SenderChannel: "ch", TargetKey: "dm:sample", TargetKind: "dm", Status: status, AttemptCount: 9, IdempotencyKey: "key"}
	require.NoError(t, s.db.Create(&row).Error)
	return s, p, run, row
}

func TestMultiTargetAttemptFence(t *testing.T) {
	s, p, run, d := seedDelivery(t, "failed")
	ctx := consoleTestContext()
	var calls atomic.Int32
	started := make(chan string, 1)
	release := make(chan struct{})
	s.MultiTargetDelivery = func(_ context.Context, _ uint64, _ string, _ DeliveryTarget, key string, _ *Report, _ *ReportArtifact) (string, error) {
		if calls.Add(1) == 1 {
			started <- key
			<-release
		}
		return "", fmt.Errorf("private diagnostic: %w", ReportAccessError("scope_live"))
	}
	result := make(chan error, 1)
	go func() {
		_, err := s.deliverMultiTargetRun(ctx, p, run.ID, d.ID)
		result <- err
	}()
	select {
	case key := <-started:
		require.Equal(t, digest("multi_report", fmtTenant(p.TenantID), run.ID, d.TargetKey, "10"), key)
	case err := <-result:
		t.Fatalf("send never started: %v", err)
	case <-time.After(5 * time.Second):
		t.Fatal("claim timed out")
	}
	_, err := s.deliverMultiTargetRun(ctx, p, run.ID, d.ID)
	close(release)
	require.ErrorIs(t, err, ErrConflict)
	require.NoError(t, <-result)
	require.EqualValues(t, 1, calls.Load())
	// A late retry saw failed before the first claim. Status alone now matches again.
	_, err = s.saveReportDelivery(ctx, p, &run, d, "failed", 9, nil)
	require.ErrorIs(t, err, ErrConflict)
	_, err = s.saveReportDelivery(ctx, p, &run, d, "uncertain", 9, nil)
	require.ErrorIs(t, err, ErrConflict)
	require.NoError(t, s.db.Take(&d).Error)
	require.Equal(t, 10, d.AttemptCount)
	require.Equal(t, "failed", d.Status)
	require.NotContains(t, d.ErrorMessage, "private diagnostic")
}

func TestMultiTargetReceiptRecovery(t *testing.T) {
	for _, mode := range []string{"empty", "cancelled", "receipt-write", "claim-write", "aggregate-write", "transport", "ambiguous"} {
		t.Run(mode, func(t *testing.T) {
			s, p, run, d := seedDelivery(t, "pending")
			ctx, cancel := context.WithCancel(consoleTestContext())
			defer cancel()
			failStatus := "sent"
			if mode == "claim-write" {
				failStatus = "sending"
			}
			if mode == "receipt-write" || mode == "claim-write" || mode == "aggregate-write" {
				table := "octo_report_run_deliveries"
				if mode == "aggregate-write" {
					table = run.TableName()
				}
				require.NoError(t, s.db.Exec("CREATE TRIGGER reject_write BEFORE UPDATE ON "+table+" WHEN NEW.status='"+failStatus+"' BEGIN SELECT RAISE(ABORT, 'write unavailable'); END").Error)
			}
			calls := 0
			s.MultiTargetDelivery = func(context.Context, uint64, string, DeliveryTarget, string, *Report, *ReportArtifact) (string, error) {
				calls++
				switch mode {
				case "empty":
					return "", nil
				case "cancelled":
					cancel()
				case "transport":
					return "", errors.New("private diagnostic")
				case "ambiguous":
					return "receipt", ReportAccessError("recipient_policy")
				}
				return "receipt", nil
			}
			_, err := s.deliverMultiTargetRun(ctx, p, run.ID, "")
			if mode == "receipt-write" || mode == "claim-write" || mode == "aggregate-write" {
				require.Error(t, err)
			} else {
				require.NoError(t, err)
			}
			require.NoError(t, s.db.Take(&d).Error)
			require.NoError(t, s.db.Take(&run).Error)
			require.Equal(t, d.Status, run.Status)
			if mode == "claim-write" {
				require.Equal(t, "pending", d.Status)
				require.Zero(t, calls)
				return
			}
			if mode == "cancelled" {
				require.Equal(t, "sent", d.Status)
			} else {
				require.Equal(t, "uncertain", d.Status)
			}
			require.NotContains(t, d.ErrorMessage, "private diagnostic")
			_, err = s.deliverMultiTargetRun(consoleTestContext(), p, run.ID, d.ID)
			require.ErrorIs(t, err, ErrConflict)
			_, err = s.deliverMultiTargetRun(consoleTestContext(), p, run.ID, "")
			require.NoError(t, err)
			require.Equal(t, 1, calls)
		})
	}
}

func TestMultiTargetLostReceiptRecoversOnlyToUncertain(t *testing.T) {
	s, p, run, d := seedDelivery(t, "pending")
	ctx := consoleTestContext()
	other := d
	other.ID, other.TargetKey, other.IdempotencyKey = "second", "dm:other", "other-key"
	require.NoError(t, s.db.Create(&other).Error)
	require.NoError(t, s.db.Exec("CREATE TRIGGER no_results BEFORE UPDATE ON octo_report_run_deliveries WHEN OLD.status='sending' BEGIN SELECT RAISE(ABORT, 'no receipts'); END").Error)
	var sent []string
	s.MultiTargetDelivery = func(send context.Context, _ uint64, _ string, target DeliveryTarget, _ string, _ *Report, _ *ReportArtifact) (string, error) {
		_, bounded := send.Deadline()
		require.True(t, bounded)
		sent = append(sent, target.Key)
		return "receipt", nil
	}
	_, err := s.deliverMultiTargetRun(ctx, p, run.ID, "")
	require.Error(t, err)
	require.Equal(t, []string{d.TargetKey}, sent)
	require.NoError(t, s.db.Exec("DROP TRIGGER no_results").Error)
	require.NoError(t, s.db.Take(&d).Error)
	require.Equal(t, "sending", d.Status)
	active := d
	require.NoError(t, s.recoverInterruptedReports(ctx, d.UpdatedAt.Add(reportTaskTimeout)))
	_, err = s.resolveUncertainReportDelivery(ctx, p, run.ID, d.ID, "failed", "")
	require.ErrorIs(t, err, ErrConflict)
	require.NoError(t, s.recoverInterruptedReports(ctx, d.UpdatedAt.Add(reportTaskTimeout+reportRecoveryGrace+time.Second)))
	require.NoError(t, s.db.Take(&d).Error)
	require.Equal(t, "uncertain", d.Status)
	require.NoError(t, s.db.Take(&run).Error)
	require.Equal(t, "uncertain", run.Status)
	active.Status, active.Receipt = "sent", "delayed"
	_, err = s.saveReportDelivery(ctx, p, &run, active, "sending", active.AttemptCount, nil)
	require.ErrorIs(t, err, ErrConflict)
	_, err = s.deliverMultiTargetRun(ctx, p, run.ID, d.ID)
	require.ErrorIs(t, err, ErrConflict)
	view, err := s.deliverMultiTargetRun(ctx, p, run.ID, "")
	require.NoError(t, err)
	require.Equal(t, "uncertain", view.Status)
	require.Equal(t, []string{d.TargetKey, other.TargetKey}, sent)
	view, err = s.resolveUncertainReportDelivery(ctx, p, run.ID, d.ID, "sent", "confirmed")
	require.NoError(t, err)
	require.Equal(t, "sent", view.Status)
	require.Len(t, sent, 2)
}

func TestMultiTargetStaleClaimCannotSupersedeRenewedOrOtherTenant(t *testing.T) {
	s, p, run, d := seedDelivery(t, "sending")
	ctx := consoleTestContext()
	cutoff := time.Now().UTC().Add(-reportTaskTimeout - reportRecoveryGrace)
	old := cutoff.Add(-time.Minute)
	require.NoError(t, s.db.Model(&d).UpdateColumn("updated_at", old).Error)
	require.NoError(t, s.db.Take(&d).Error)
	other := p
	other.TenantID++
	_, err := s.recoverReportDelivery(ctx, other, &run, d, cutoff)
	require.ErrorIs(t, err, ErrConflict)
	stale := d
	require.NoError(t, s.db.Model(&d).UpdateColumn("updated_at", time.Now().UTC()).Error)
	_, err = s.recoverReportDelivery(ctx, p, &run, stale, cutoff)
	require.ErrorIs(t, err, ErrConflict)
	require.NoError(t, s.db.Model(&d).UpdateColumn("updated_at", old).Error)
	view, err := s.resolveUncertainReportDelivery(ctx, p, run.ID, d.ID, "failed", "not received")
	require.NoError(t, err)
	require.Equal(t, "failed", view.Status)
	require.Equal(t, "confirmed_undelivered", view.Deliveries[0].ErrorCode)
}

func TestMultiTargetProjectsOnlyExpiredSending(t *testing.T) {
	now := time.Now().UTC()
	cutoff := now.Add(-reportTaskTimeout - reportRecoveryGrace)
	run := ReportRun{Status: "pending"}
	rows := []ReportRunDelivery{
		{Status: "sending", UpdatedAt: cutoff},
		{Status: "sending", UpdatedAt: cutoff.Add(-time.Second)},
		{Status: "pending", UpdatedAt: cutoff.Add(-time.Second)},
	}
	projectInterruptedReportDeliveries(&run, rows, now)
	require.Equal(t, "uncertain", run.Status)
	require.Equal(t, "sending", rows[0].Status)
	require.Equal(t, "uncertain", rows[1].Status)
	require.Equal(t, "pending", rows[2].Status)
}
