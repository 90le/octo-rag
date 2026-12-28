package types

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestIMSandboxBarrierWaitsAndRetriesUnconfirmedStop(t *testing.T) {
	b := NewIMSandboxTurnBarrier()
	track, done, err := b.Begin()
	if err != nil {
		t.Fatal(err)
	}
	var calls atomic.Int32
	track("container", func(context.Context) error {
		if calls.Add(1) == 1 {
			return errors.New("stop unconfirmed")
		}
		return nil
	})
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	if err = b.SealAndStop(ctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("active operation must block sealing: %v", err)
	}
	if _, _, err = b.Begin(); err == nil {
		t.Fatal("sealed barrier accepted a new operation")
	}
	done()
	done()
	if err = b.SealAndStop(context.Background()); err == nil {
		t.Fatal("unconfirmed stop was accepted")
	}
	if err = b.SealAndStop(context.Background()); err != nil || calls.Load() != 2 {
		t.Fatalf("stop was not retried: calls=%d err=%v", calls.Load(), err)
	}
}

func TestIMSandboxBarrierTwoPhaseProjectCloseWaitsAndOrders(t *testing.T) {
	b := NewIMSandboxTurnBarrier()
	track, done, err := b.BeginProjectWrite()
	if err != nil {
		t.Fatal(err)
	}
	require.NoError(t, b.BindProjectSandbox("container", func(context.Context) error { return nil }))
	var mu sync.Mutex
	var order []string
	record := func(value string) {
		mu.Lock()
		order = append(order, value)
		mu.Unlock()
	}
	track("container", func(context.Context) error {
		record("stop")
		return nil
	})
	result := make(chan error, 1)
	commitStarted := make(chan struct{})
	stopAttempt := make(chan error, 1)
	go func() {
		<-commitStarted
		stopAttempt <- b.SealAndStop(context.Background())
	}()
	go func() {
		result <- b.SealProject(context.Background(), func(context.Context) error {
			close(commitStarted)
			if _, _, err := b.BeginProjectWrite(); err == nil {
				t.Error("project write accepted during final commit")
			}
			if _, _, err := b.Begin(); err == nil {
				t.Error("general sandbox operation accepted during final commit")
			}
			readTrack, readDone, readErr := b.BeginProjectRead()
			if readErr != nil {
				t.Errorf("bounded project read rejected after quiescence: %v", readErr)
				return readErr
			}
			readTrack("container", nil)
			readDone()
			select {
			case earlyStop := <-stopAttempt:
				t.Errorf("concurrent SealAndStop ran during commit: %v", earlyStop)
			case <-time.After(20 * time.Millisecond):
			}
			record("commit")
			return nil
		})
	}()
	require.Eventually(t, func() bool {
		_, done, beginErr := b.BeginProjectWrite()
		if beginErr == nil {
			done()
			return false
		}
		return true
	}, 5*time.Second, time.Millisecond)
	select {
	case <-commitStarted:
		t.Fatal("commit ran before the in-flight project write completed")
	case <-time.After(20 * time.Millisecond):
	}
	record("write-finished")
	done()
	select {
	case err = <-result:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("two-phase close did not finish")
	}
	select {
	case err = <-stopAttempt:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("concurrent SealAndStop did not return after commit")
	}
	mu.Lock()
	defer mu.Unlock()
	if len(order) != 3 || order[0] != "write-finished" || order[1] != "commit" || order[2] != "stop" {
		t.Fatalf("unexpected two-phase order: %v", order)
	}
	if _, _, err = b.BeginProjectRead(); err == nil {
		t.Fatal("sealed barrier accepted a project read")
	}
}

func TestIMSandboxBarrierProjectQuiescenceFailureSkipsCommitAndStop(t *testing.T) {
	b := NewIMSandboxTurnBarrier()
	track, done, err := b.BeginProjectWrite()
	if err != nil {
		t.Fatal(err)
	}
	require.NoError(t, b.BindProjectSandbox("container", func(context.Context) error { return nil }))
	var stops atomic.Int32
	track("container", func(context.Context) error {
		stops.Add(1)
		return nil
	})
	var commits atomic.Int32
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	if err = b.SealProject(ctx, func(context.Context) error {
		commits.Add(1)
		return nil
	}); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("project quiescence must time out while a write is active: %v", err)
	}
	if commits.Load() != 0 || stops.Load() != 0 {
		t.Fatalf("commit or stop ran before quiescence: commits=%d stops=%d", commits.Load(), stops.Load())
	}
	if _, _, err = b.Begin(); err == nil {
		t.Fatal("failed quiescence reopened new operations")
	}
	if _, _, err = b.BeginProjectRead(); err == nil {
		t.Fatal("failed quiescence opened final project reads")
	}
	done()
	if err = b.SealProject(context.Background(), func(context.Context) error {
		commits.Add(1)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if commits.Load() != 1 || stops.Load() != 1 {
		t.Fatalf("retry did not commit then stop: commits=%d stops=%d", commits.Load(), stops.Load())
	}
}

func TestIMSandboxBarrierStopWaitsForProjectOperations(t *testing.T) {
	b := NewIMSandboxTurnBarrier()
	track, done, err := b.BeginProjectWrite()
	if err != nil {
		t.Fatal(err)
	}
	var stops atomic.Int32
	track("container", func(context.Context) error {
		stops.Add(1)
		return nil
	})
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	if err = b.SealAndStop(ctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("stop must wait for the active project operation: %v", err)
	}
	if stops.Load() != 0 {
		t.Fatal("container stop ran before the project operation finished")
	}
	if _, _, err = b.BeginProjectRead(); err == nil {
		t.Fatal("sealed barrier accepted a post-quiescence read")
	}
	done()
	if err = b.SealAndStop(context.Background()); err != nil {
		t.Fatal(err)
	}
	if stops.Load() != 1 {
		t.Fatalf("expected one confirmed stop, got %d", stops.Load())
	}
}

func TestSealIMSandboxTurnIncludesProjectOnlyGrant(t *testing.T) {
	b := NewIMSandboxTurnBarrier()
	track, done, err := b.BeginProjectWrite()
	if err != nil {
		t.Fatal(err)
	}
	var stops atomic.Int32
	track("container", func(context.Context) error {
		stops.Add(1)
		return nil
	})
	done()
	ctx := WithIMSandboxGrant(context.Background(), IMSandboxGrant{
		SessionID: "project-only", TenantID: 7, ConfigID: "cfg",
		Revalidate: func(context.Context) error { return nil }, TurnBarrier: b,
	})
	if err = SealIMSandboxTurn(ctx); err != nil {
		t.Fatal(err)
	}
	if stops.Load() != 1 {
		t.Fatalf("project-only grant did not stop its container: %d", stops.Load())
	}
}

func TestIMSandboxBarrierRequiresFrozenProjectSandbox(t *testing.T) {
	b := NewIMSandboxTurnBarrier()
	_, done, err := b.BeginProjectWrite()
	require.NoError(t, err)
	done()
	require.ErrorIs(t, b.SealProjectWrites(context.Background()), ErrIMSandboxProjectUnbound)
	_, _, err = b.BeginProjectRead()
	require.Error(t, err)
	_, bound := b.ProjectSandboxID()
	require.False(t, bound)
}

func TestIMSandboxBarrierSealProjectCommitsOnceAndRetriesStop(t *testing.T) {
	b := NewIMSandboxTurnBarrier()
	track, done, err := b.BeginProjectWrite()
	require.NoError(t, err)
	require.NoError(t, b.BindProjectSandbox("container", func(context.Context) error { return nil }))
	var stops atomic.Int32
	track("container", func(context.Context) error {
		if stops.Add(1) == 1 {
			return errors.New("stop unconfirmed")
		}
		return nil
	})
	done()
	var commits atomic.Int32
	commitErr := errors.New("commit rejected")
	err = b.SealProject(context.Background(), func(context.Context) error {
		commits.Add(1)
		return commitErr
	})
	require.ErrorIs(t, err, commitErr)
	require.ErrorContains(t, err, "stop unconfirmed")
	require.Equal(t, int32(1), commits.Load())
	err = b.SealProject(context.Background(), func(context.Context) error {
		commits.Add(1)
		return nil
	})
	require.ErrorIs(t, err, commitErr)
	require.Equal(t, int32(1), commits.Load(), "commit callback must run at most once")
	require.Equal(t, int32(2), stops.Load(), "retry must only retry the stop")

	closed := NewIMSandboxTurnBarrier()
	require.NoError(t, closed.SealAndStop(context.Background()))
	err = closed.SealProject(context.Background(), func(context.Context) error {
		t.Fatal("closed barrier ran project commit")
		return nil
	})
	require.ErrorIs(t, err, ErrIMSandboxProjectClosed)
}

func TestIMSandboxBarrierLeaseFenceProtectsCommitBoundary(t *testing.T) {
	b := NewIMSandboxTurnBarrier()
	_, done, err := b.BeginProjectWrite()
	require.NoError(t, err)
	require.NoError(t, b.BindProjectSandbox("container", func(context.Context) error { return nil }))
	done()
	leaseErr := errors.New("lease lost")
	var calls atomic.Int32
	require.NoError(t, b.BindLeaseCheck(func(context.Context) error {
		if calls.Add(1) == 2 {
			return leaseErr
		}
		return nil
	}))
	var commits, stops atomic.Int32
	err = b.SealProject(context.Background(), func(context.Context) error {
		commits.Add(1)
		return nil
	})
	require.ErrorIs(t, err, leaseErr)
	require.Equal(t, int32(2), calls.Load(), "lease must be checked after quiescence and before commit")
	require.Zero(t, commits.Load())
	require.Zero(t, stops.Load())
}

func TestIMSandboxBarrierProjectStartIsExclusive(t *testing.T) {
	verify := func(context.Context) error { return nil }
	b := NewIMSandboxTurnBarrier()
	track, done, starter, err := b.BeginProjectWriteStart(context.Background())
	require.NoError(t, err)
	require.True(t, starter)
	track("container", func(context.Context) error { return nil })
	_, _, _, err = b.BeginProjectWriteStart(context.Background())
	require.Error(t, err, "a concurrent first write must not start while preparation is in progress")
	_, _, err = b.Begin()
	require.Error(t, err, "general operations must not begin during the unique initial start")
	done()

	require.NoError(t, b.BindProjectSandbox("container", verify))
	_, done, starter, err = b.BeginProjectWriteStart(context.Background())
	require.NoError(t, err)
	require.False(t, starter, "a bound project write must require the running container")
	done()

	afterOperation := NewIMSandboxTurnBarrier()
	track, done, err = afterOperation.Begin()
	require.NoError(t, err)
	track("other", func(context.Context) error { return nil })
	done()
	_, done, starter, err = afterOperation.BeginProjectWriteStart(context.Background())
	require.NoError(t, err)
	require.False(t, starter, "a tracked operation forbids implicit resuming")
	done()

	frozen := NewIMSandboxTurnBarrier()
	_, done, _, err = frozen.BeginProjectWriteStart(context.Background())
	require.NoError(t, err)
	require.NoError(t, frozen.BindProjectSandbox("container", verify))
	done()
	require.NoError(t, frozen.SealProjectWrites(context.Background()))
	_, _, _, err = frozen.BeginProjectWriteStart(context.Background())
	require.Error(t, err, "a closed project turn must not start a container")
}

func TestIMSandboxBarrierSealProjectRechecksFrozenContainerBeforeCommit(t *testing.T) {
	b := NewIMSandboxTurnBarrier()
	_, done, err := b.BeginProjectWrite()
	require.NoError(t, err)
	verifyErr := errors.New("frozen container disappeared")
	var verifies atomic.Int32
	require.NoError(t, b.BindProjectSandbox("container", func(context.Context) error {
		if verifies.Add(1) == 2 {
			return verifyErr
		}
		return nil
	}))
	done()
	require.NoError(t, b.SealProjectWrites(context.Background()))
	var commits atomic.Int32
	err = b.SealProject(context.Background(), func(context.Context) error {
		commits.Add(1)
		return nil
	})
	require.ErrorIs(t, err, verifyErr)
	require.Equal(t, int32(2), verifies.Load(), "container must be rechecked after quiescence and before commit")
	require.Zero(t, commits.Load(), "cached project data must not commit after the container disappeared")
}

func TestIMSandboxBarrierSealProjectRechecksLeaseAfterFrozen(t *testing.T) {
	b := NewIMSandboxTurnBarrier()
	_, done, err := b.BeginProjectWrite()
	require.NoError(t, err)
	require.NoError(t, b.BindProjectSandbox("container", func(context.Context) error { return nil }))
	done()
	leaseErr := errors.New("lease lost after quiescence")
	var checks atomic.Int32
	require.NoError(t, b.BindLeaseCheck(func(context.Context) error {
		if checks.Add(1) == 2 {
			return leaseErr
		}
		return nil
	}))
	require.NoError(t, b.SealProjectWrites(context.Background()))
	var commits atomic.Int32
	err = b.SealProject(context.Background(), func(context.Context) error {
		commits.Add(1)
		return nil
	})
	require.ErrorIs(t, err, leaseErr)
	require.Equal(t, int32(2), checks.Load())
	require.Zero(t, commits.Load())
}

func TestIMSandboxProjectDrainBeforeWorkerStop(t *testing.T) {
	for _, mode := range []string{"drain", "timeout", "abort"} {
		t.Run(mode, func(t *testing.T) {
			barrier := NewIMSandboxTurnBarrier()
			stop := barrier.WorkerStop()
			var verified, stopped atomic.Bool
			require.NoError(t, barrier.BindProjectSandbox("box", func(context.Context) error {
				if stopped.Load() || stop.Err() == nil {
					return errors.New("incorrect verification order")
				}
				verified.Store(true)
				return nil
			}))
			track, done, err := barrier.BeginProjectWrite()
			require.NoError(t, err)
			defer done()
			track("box", func(context.Context) error { stopped.Store(true); return nil })
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			result := make(chan error, 1)
			go func() {
				if mode == "abort" {
					result <- barrier.SealAndStop(ctx)
					return
				}
				result <- barrier.SealProjectWrites(ctx)
			}()
			require.Eventually(t, func() bool {
				_, release, err := barrier.Begin()
				if err == nil {
					release()
				}
				return err != nil
			}, time.Second, time.Millisecond)
			_, _, err = barrier.BeginProjectWrite()
			require.Error(t, err)
			switch mode {
			case "drain":
				require.NoError(t, stop.Err())
				done()
				require.NoError(t, <-result)
				require.True(t, verified.Load())
				require.False(t, stopped.Load())
			case "timeout":
				cancel()
				require.ErrorIs(t, <-result, context.Canceled)
			case "abort":
				require.ErrorIs(t, stop.Err(), context.Canceled)
				done()
				require.NoError(t, <-result)
				require.True(t, stopped.Load())
			}
			require.ErrorIs(t, stop.Err(), context.Canceled)
		})
	}
}
