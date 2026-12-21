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
	_, err = s.saveReportDelivery(ctx, p, &run, d, "failed", 9)
	require.ErrorIs(t, err, ErrConflict)
	_, err = s.saveReportDelivery(ctx, p, &run, d, "uncertain", 9)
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
