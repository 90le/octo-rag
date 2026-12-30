package router

import (
	"context"
	"errors"
	"fmt"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"github.com/hibiken/asynq"
	"github.com/stretchr/testify/require"
)

func liteTestPools(workers, size int) map[string]types.LitePoolConfig {
	pools := types.DefaultLitePoolConfigs()
	for name := range pools {
		pools[name] = types.LitePoolConfig{Workers: workers, QueueSize: size}
	}
	return pools
}

func pendingLiteIDs(e *SyncTaskExecutor) int {
	e.mu.RLock()
	defer e.mu.RUnlock()
	return len(e.pendingIDs)
}

func TestLitePoolRouting(t *testing.T) {
	for _, tc := range []struct{ typ, queue, pool string }{
		{types.TypeDocumentProcess, "", types.WorkerPoolCore},
		{types.TypeKnowledgePostProcess, "", types.WorkerPoolPostProcess},
		{types.TypeChunkExtract, "", types.WorkerPoolEnrichment},
		{types.TypeMemoryExtract, "", types.WorkerPoolEnrichment},
		{types.TypeDataSourceSync, "", types.WorkerPoolMaintenance},
		{"octo:report:send", types.QueueSync, types.WorkerPoolMaintenance},
		{types.TypeWikiFinalize, "", types.WorkerPoolWiki},
		{"octo:report:send", types.QueueWiki, types.WorkerPoolWiki},
		{types.TypeDocumentProcess, types.QueueWiki, types.WorkerPoolWiki},
		{types.TypeWikiIngest, types.QueueDefault, types.WorkerPoolCore},
		{types.TypeWikiIngest, "unknown", types.WorkerPoolWiki},
		{"custom", "unknown", types.WorkerPoolCore},
		{"custom", "", types.WorkerPoolCore},
	} {
		t.Run(tc.typ+"/"+tc.queue, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				e := newSyncTaskExecutorWithConfig(syncTaskExecutorConfig{pools: liteTestPools(1, 1), failFastEnqueue: true})
				defer e.Stop()
				e.RegisterHandler(tc.typ, func(context.Context, *asynq.Task) error {
					<-e.stopCh
					return nil
				})
				var opts []asynq.Option
				if tc.queue != "" {
					opts = append(opts, asynq.Queue(tc.queue))
				}
				task := asynq.NewTask(tc.typ, nil, opts...)
				_, err := e.Enqueue(task)
				require.NoError(t, err)
				synctest.Wait()
				_, err = e.Enqueue(task)
				require.NoError(t, err)
				_, err = e.Enqueue(task)
				require.ErrorIs(t, err, ErrSyncTaskQueueFull)
				stats := e.PoolStats()
				require.Len(t, stats, 5)
				for name, stat := range stats {
					if name == tc.pool {
						require.Equal(t, 1, stat.Active)
						require.Equal(t, 1, stat.Ready)
						require.Equal(t, 1, stat.SpawnedWorkers)
					} else {
						require.Zero(t, stat.SpawnedWorkers, name)
						require.Zero(t, stat.Queued, name)
					}
				}
			})
		})
	}
}

// Virtual time keeps all workers busy until the test advances the clock.
// synctest also fails on any goroutine left blocked when the test returns.
func TestLiteBurstBounded500(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const workers, capacity, total = 2, 4, 500
		kinds := []string{
			types.TypeDocumentProcess, types.TypeKnowledgePostProcess, types.TypeChunkExtract,
			types.TypeDataSourceSync, types.TypeWikiIngest,
		}
		base := runtime.NumGoroutine()
		e := newSyncTaskExecutorWithConfig(syncTaskExecutorConfig{pools: liteTestPools(workers, capacity)})
		defer e.Stop()
		var completed atomic.Int32
		var seen [total]atomic.Int32
		for _, typ := range kinds {
			var running atomic.Int32
			e.RegisterHandler(typ, func(ctx context.Context, task *asynq.Task) error {
				if n := running.Add(1); n > workers {
					t.Errorf("%s has %d active handlers", typ, n)
				}
				defer running.Add(-1)
				if !types.IsBackgroundTask(ctx) {
					t.Error("missing background marker")
				}
				time.Sleep(time.Millisecond)
				id := int(task.Payload()[0])*256 + int(task.Payload()[1])
				seen[id].Add(1)
				completed.Add(1)
				return nil
			})
		}
		submitted := make(chan error, 1)
		go func() {
			for i := range total {
				task := asynq.NewTask(kinds[i%len(kinds)], []byte{byte(i >> 8), byte(i)})
				if _, err := e.Enqueue(task); err != nil {
					submitted <- err
					return
				}
			}
			submitted <- nil
		}()
		for step := 0; step <= total; step++ {
			synctest.Wait()
			stats := e.PoolStats()
			for name, s := range stats {
				require.LessOrEqual(t, s.Active, workers, name)
				require.LessOrEqual(t, s.Queued, capacity, name)
				require.LessOrEqual(t, s.SpawnedWorkers, workers, name)
				if step == 0 {
					require.Equal(t, workers, s.Active, name)
					require.Equal(t, capacity, s.Queued, name)
				}
			}
			require.LessOrEqual(t, runtime.NumGoroutine(), base+workers*len(kinds)+1)
			if completed.Load() == total {
				break
			}
			time.Sleep(time.Millisecond)
		}
		require.NoError(t, <-submitted)
		require.EqualValues(t, total, completed.Load())
		for i := range seen {
			require.EqualValues(t, 1, seen[i].Load(), "job %d", i)
		}
		require.NoError(t, e.Close())
		synctest.Wait()
		require.LessOrEqual(t, runtime.NumGoroutine(), base)
	})
}

func TestLiteFullQueueCancellationAndRejection(t *testing.T) {
	for _, fast := range []bool{true, false} {
		t.Run(fmt.Sprintf("failFast=%v", fast), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				const limit = 50 * time.Millisecond
				e := newSyncTaskExecutorWithConfig(syncTaskExecutorConfig{
					pools: liteTestPools(1, 1), failFastEnqueue: fast, enqueueTimeout: limit,
				})
				defer e.Stop()
				e.RegisterHandler("test", func(context.Context, *asynq.Task) error { return nil })
				task := asynq.NewTask("test", nil)
				var nilCtx context.Context
				_, err := e.EnqueueContext(nilCtx, nil)
				require.Error(t, err)
				_, err = e.EnqueueContext(nilCtx, task, asynq.ProcessIn(time.Second))
				require.NoError(t, err)
				require.Zero(t, e.PoolStats()[types.WorkerPoolCore].SpawnedWorkers)
				id := asynq.TaskID("waiting")
				ctx, cancel := context.WithCancel(context.Background())
				defer cancel()
				result := make(chan error, 1)
				go func() {
					_, err := e.EnqueueContext(ctx, task, id)
					result <- err
				}()
				synctest.Wait()
				require.Zero(t, pendingLiteIDs(e))
				_, err = e.Enqueue(task, id)
				require.ErrorIs(t, err, ErrSyncTaskQueueFull)
				cancel()
				require.ErrorIs(t, <-result, context.Canceled)
				require.Zero(t, pendingLiteIDs(e))
				_, err = e.EnqueueContext(ctx, task, id)
				require.ErrorIs(t, err, context.Canceled)
				start := time.Now()
				_, err = e.Enqueue(task, id)
				require.ErrorIs(t, err, ErrSyncTaskQueueFull)
				if fast {
					require.Zero(t, time.Since(start))
				} else {
					require.Equal(t, limit, time.Since(start))
				}
				require.Zero(t, pendingLiteIDs(e))
				// Context admission waits past the ordinary Enqueue budget.
				info, err := e.EnqueueContext(context.Background(), task, id)
				require.NoError(t, err)
				require.Equal(t, "waiting", info.ID)
				require.Equal(t, "sync", info.Queue)
				require.Equal(t, "test", info.Type)
			})
		})
	}
}

func TestLiteRetryDoesNotBlockWorkerAndFinalizesOnce(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		e := newSyncTaskExecutorWithConfig(syncTaskExecutorConfig{
			pools: liteTestPools(1, 3),
			retryDelayFunc: func(attempt int, _ error, _ *asynq.Task) time.Duration {
				return time.Duration(attempt) * time.Second
			},
		})
		defer e.Stop()
		failure := errors.New("transient")
		attempts := make(chan int, 4)
		e.RegisterHandler("retry", func(ctx context.Context, _ *asynq.Task) error {
			n, maxRetry, ok := types.TaskRetryMetadataFromContext(ctx)
			if !ok || maxRetry != 2 || ctx.Err() != nil {
				t.Errorf("bad attempt context: %d/%d, %v", n, maxRetry, ctx.Err())
			}
			attempts <- n
			return failure
		})
		var skips int
		e.RegisterHandler("skip", func(context.Context, *asynq.Task) error {
			skips++
			return fmt.Errorf("stopped: %w", asynq.SkipRetry)
		})
		finalized := make(chan string, 3)
		e.SetFinalFailureHook(func(ctx context.Context, task *asynq.Task, err error) {
			deadline, ok := ctx.Deadline()
			if !ok || time.Until(deadline) != 30*time.Second || ctx.Err() != nil || !types.IsBackgroundTask(ctx) {
				t.Error("expected a fresh bounded background context")
			}
			if task.Type() == "skip" && !errors.Is(err, asynq.SkipRetry) || task.Type() == "retry" && err != failure {
				t.Errorf("wrong final error: %v", err)
			}
			finalized <- task.Type()
		})
		retry := asynq.NewTask("retry", nil, asynq.TaskID("r"), asynq.MaxRetry(2), asynq.Timeout(time.Millisecond))
		_, err := e.Enqueue(retry)
		require.NoError(t, err)
		synctest.Wait()
		stat := e.PoolStats()[types.WorkerPoolCore]
		require.Equal(t, 1, stat.Retrying)
		require.Zero(t, stat.Active)
		_, err = e.Enqueue(retry)
		require.ErrorIs(t, err, asynq.ErrTaskIDConflict)
		_, err = e.Enqueue(asynq.NewTask("skip", nil))
		require.NoError(t, err)
		synctest.Wait()
		require.Len(t, finalized, 1)
		require.Equal(t, "skip", <-finalized)
		require.Len(t, attempts, 1)
		require.Equal(t, 0, <-attempts)
		time.Sleep(time.Second)
		synctest.Wait()
		require.Len(t, attempts, 1)
		require.Equal(t, 1, <-attempts)
		time.Sleep(2 * time.Second)
		synctest.Wait()
		require.Len(t, attempts, 1)
		require.Equal(t, 2, <-attempts)
		require.Equal(t, 1, skips)
		require.Len(t, finalized, 1)
		require.Equal(t, "retry", <-finalized)
		require.Zero(t, pendingLiteIDs(e))
	})
}

func TestLiteShutdownDrainsOnlyActiveJobs(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		base := runtime.NumGoroutine()
		e := newSyncTaskExecutorWithConfig(syncTaskExecutorConfig{pools: liteTestPools(1, 3)})
		release := make(chan struct{})
		var ran []string
		var finished, finalized bool
		e.SetFinalFailureHook(func(context.Context, *asynq.Task, error) { finalized = true })
		for _, typ := range []string{"retry", "active", "delayed", "queued", "blocked"} {
			e.RegisterHandler(typ, func(ctx context.Context, task *asynq.Task) error {
				ran = append(ran, task.Type())
				if task.Type() == "active" {
					<-release
					finished = ctx.Err() == nil
				}
				return errors.New("retryable")
			})
		}
		enqueue := func(typ string, opts ...asynq.Option) {
			_, err := e.Enqueue(asynq.NewTask(typ, nil, asynq.TaskID(typ)), opts...)
			require.NoError(t, err)
			synctest.Wait()
		}
		enqueue("delayed", asynq.ProcessIn(time.Hour))
		enqueue("retry")
		enqueue("active")
		enqueue("queued")
		stats := e.PoolStats()[types.WorkerPoolCore]
		require.Equal(t, 1, stats.Active)
		require.Equal(t, 1, stats.Delayed)
		require.Equal(t, 1, stats.Retrying)
		require.Equal(t, 1, stats.Ready)
		require.LessOrEqual(t, runtime.NumGoroutine(), base+2)
		blocked := make(chan error, 1)
		go func() {
			_, err := e.EnqueueContext(context.Background(), asynq.NewTask("blocked", nil, asynq.TaskID("blocked")))
			blocked <- err
		}()
		synctest.Wait()
		require.Equal(t, 4, pendingLiteIDs(e))
		e.StopWithin(time.Millisecond)
		require.ErrorIs(t, <-blocked, ErrSyncTaskExecutorClosed)
		synctest.Wait()
		require.Equal(t, 1, pendingLiteIDs(e))
		require.False(t, finished)
		_, err := e.Enqueue(asynq.NewTask("queued", nil))
		require.ErrorIs(t, err, ErrSyncTaskExecutorClosed)
		_, err = e.EnqueueContext(context.Background(), asynq.NewTask("queued", nil))
		require.ErrorIs(t, err, ErrSyncTaskExecutorClosed)
		close(release)
		require.NoError(t, e.Close())
		e.StopWithin(time.Second)
		e.Stop()
		synctest.Wait()
		require.True(t, finished)
		require.False(t, finalized)
		require.Equal(t, []string{"retry", "active"}, ran)
		require.Zero(t, pendingLiteIDs(e))
		require.Empty(t, e.scheduler.heap)
		for name, stat := range e.PoolStats() {
			require.True(t, stat.Closed, name)
			require.Zero(t, stat.Active, name)
			require.Zero(t, stat.Queued, name)
			for _, lane := range e.pools[name].ready {
				for _, job := range lane.jobs {
					require.Nil(t, job)
				}
			}
		}
		require.LessOrEqual(t, runtime.NumGoroutine(), base)
	})
}

func TestLiteDelayedOrderingAndAbsoluteAdmissionTime(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		e := newSyncTaskExecutorWithConfig(syncTaskExecutorConfig{pools: liteTestPools(1, 3)})
		defer e.Stop()
		start := time.Now()
		calls := make(chan string, 5)
		e.RegisterHandler("later", func(_ context.Context, task *asynq.Task) error {
			calls <- string(task.Payload())
			return nil
		})
		submit := func(label string, delay time.Duration) {
			task := asynq.NewTask("later", []byte(label), asynq.ProcessAt(start.Add(delay)))
			_, err := e.EnqueueContext(context.Background(), task)
			require.NoError(t, err)
			synctest.Wait()
		}
		submit("last", time.Hour)
		submit("first", time.Second)
		submit("second", time.Second)
		time.Sleep(time.Second)
		synctest.Wait()
		require.Len(t, calls, 2)
		submit("third", 2*time.Second)
		submit("fourth", 3*time.Second)
		// The queue is full. This absolute time passes before admission.
		submit("overdue", time.Second+time.Millisecond)
		require.Equal(t, 2*time.Second, time.Since(start))
		require.Len(t, calls, 4)
		time.Sleep(time.Second)
		synctest.Wait()
		require.Len(t, calls, 5)
		for _, want := range []string{"first", "second", "third", "overdue", "fourth"} {
			require.Equal(t, want, <-calls)
		}
		require.Equal(t, 1, e.PoolStats()[types.WorkerPoolCore].Delayed)
	})
}

func TestLiteConcurrentShutdownAndAdmission(t *testing.T) {
	e := newSyncTaskExecutorWithConfig(syncTaskExecutorConfig{
		pools:          liteTestPools(2, 2),
		retryDelayFunc: func(int, error, *asynq.Task) time.Duration { return 0 },
	})
	e.RegisterHandler("concurrent", func(context.Context, *asynq.Task) error {
		return errors.New("retry")
	})
	// Start the scheduler, then race zero-delay retries, lazy workers,
	// blocked producers and multiple callers waiting for shutdown.
	_, err := e.Enqueue(asynq.NewTask("concurrent", nil), asynq.ProcessIn(time.Hour), asynq.TaskID("later"))
	require.NoError(t, err)
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i := range 32 {
		wg.Go(func() {
			<-start
			task := asynq.NewTask("concurrent", nil, asynq.TaskID(fmt.Sprint(i)))
			_, err := e.EnqueueContext(context.Background(), task)
			if err != nil && !errors.Is(err, ErrSyncTaskExecutorClosed) {
				t.Errorf("unexpected admission result: %v", err)
			}
		})
	}
	for range 3 {
		wg.Go(func() {
			<-start
			e.Stop()
		})
	}
	close(start)
	wg.Wait()
	require.Zero(t, pendingLiteIDs(e))
	for _, stat := range e.PoolStats() {
		require.True(t, stat.Closed)
		require.Zero(t, stat.Active)
		require.Zero(t, stat.Queued)
	}
}

// Each workload has a running handler, a ready successor and both kinds of
// timer. Distinct payload IDs make a missed state observable to the sweeps.
func TestLiteInspectorLiveStates(t *testing.T) {
	for _, typ := range []string{types.TypeDocumentProcess, types.TypeKnowledgeListDelete, types.TypeDataSourceSync} {
		t.Run(typ, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ctx := context.Background()
				e := newSyncTaskExecutorWithConfig(syncTaskExecutorConfig{pools: liteTestPools(1, 3)})
				defer e.Stop()
				inspector := NewLiteTaskInspector(e)
				probe := NewLiteSyncTaskProbeForExecutor(e)
				e.RegisterHandler(typ, func(_ context.Context, task *asynq.Task) error {
					if strings.Contains(string(task.Payload()), "retrying") {
						return errors.New("retry")
					}
					<-e.stopCh
					return nil
				})
				states := []string{"retrying", "active", "ready", "delayed"}
				for _, state := range states {
					payload := fmt.Sprintf(`{"knowledge_id":%[1]q,"knowledge_ids":[%[1]q],"data_source_id":%[1]q}`, state)
					task := asynq.NewTask(typ, []byte(payload), asynq.TaskID(state))
					var opts []asynq.Option
					if state == "delayed" {
						opts = append(opts, asynq.ProcessIn(time.Hour))
					}
					_, err := e.Enqueue(task, opts...)
					require.NoError(t, err)
					synctest.Wait()
				}
				name, _ := types.PoolForTaskType(typ)
				stat := e.PoolStats()[name]
				require.Equal(t, []int{1, 1, 1, 1}, []int{stat.Active, stat.Ready, stat.Delayed, stat.Retrying})
				check := func(live bool) {
					batch := inspector.(interface {
						QueuedKnowledgeTasks(context.Context) (map[string]struct{}, map[string]struct{}, error)
					})
					work, deletes, err := batch.QueuedKnowledgeTasks(ctx)
					require.NoError(t, err)
					ids, err := inspector.QueuedKnowledgeIDs(ctx)
					require.NoError(t, err)
					require.Equal(t, work, ids)
					for _, state := range states {
						syncLive, err := probe.HasLiveSyncTask(ctx, state)
						require.NoError(t, err)
						require.Equal(t, live && typ == types.TypeDataSourceSync, syncLive, state)
						parse, err := inspector.HasQueuedTasksForKnowledge(ctx, state)
						require.NoError(t, err)
						require.Equal(t, live && typ == types.TypeDocumentProcess, parse, state)
						_, inWork := work[state]
						require.Equal(t, parse, inWork)
						deleting, err := inspector.HasQueuedDeleteTasksForKnowledge(ctx, state)
						require.NoError(t, err)
						require.Equal(t, live && typ == types.TypeKnowledgeListDelete, deleting, state)
						_, inDeletes := deletes[state]
						require.Equal(t, deleting, inDeletes)
					}
				}
				check(true)
				e.Stop()
				check(false)
				require.Zero(t, pendingLiteIDs(e))
			})
		})
	}
}

func TestLiteInspectorCancelDocument(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx := context.Background()
		e := newSyncTaskExecutorWithConfig(syncTaskExecutorConfig{pools: liteTestPools(1, 3), failFastEnqueue: true})
		defer e.Stop()
		inspector := NewLiteTaskInspector(e)
		cancelled := make(chan error, 1)
		var calls atomic.Int32
		e.RegisterHandler(types.TypeDocumentProcess, func(ctx context.Context, _ *asynq.Task) error {
			switch calls.Add(1) {
			case 1:
				return errors.New("retry")
			case 2:
				select {
				case <-ctx.Done():
					cancelled <- ctx.Err()
					return ctx.Err()
				case <-e.stopCh:
					return nil
				}
			}
			return nil
		})
		task := asynq.NewTask(types.TypeDocumentProcess, []byte(`{"knowledge_id":"doc"}`))
		for _, id := range []string{"retry", "active", "ready", "later"} {
			opts := []asynq.Option{asynq.TaskID(id)}
			if id == "later" {
				opts = append(opts, asynq.ProcessIn(time.Hour))
			}
			_, err := e.Enqueue(task, opts...)
			require.NoError(t, err)
			synctest.Wait()
		}
		_, err := e.Enqueue(task)
		require.ErrorIs(t, err, ErrSyncTaskQueueFull)
		deleted, signalled, err := inspector.CancelTasksForKnowledge(ctx, "doc")
		require.NoError(t, err)
		require.Equal(t, 3, deleted)
		require.Equal(t, 1, signalled)
		synctest.Wait()
		require.Len(t, cancelled, 1)
		require.ErrorIs(t, <-cancelled, context.Canceled)
		require.Zero(t, pendingLiteIDs(e))
		require.EqualValues(t, 2, calls.Load())
		_, err = e.Enqueue(task, asynq.TaskID("later"))
		require.NoError(t, err)
		synctest.Wait()
		require.EqualValues(t, 3, calls.Load())
		live, err := inspector.HasQueuedTasksForKnowledge(ctx, "doc")
		require.NoError(t, err)
		require.False(t, live)
	})
}

func TestLiteInspectorCancelKnowledgeBasePreservesCleanup(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx := context.Background()
		e := NewSyncTaskExecutor()
		defer e.Stop()
		i := NewLiteTaskInspector(e)
		canceller := i.(interfaces.KnowledgeBaseTaskCanceller)
		for typ, payload := range map[string]string{
			types.TypeKBClone:         `{"source_id":"kb"}`,
			types.TypeChunkExtract:    `{"knowledge_id":"doc"}`,
			types.TypeDataSourceSync:  `{"data_source_id":"source"}`,
			types.TypeKBDelete:        `{"knowledge_base_id":"kb"}`,
			types.TypeIndexDelete:     `{"kb_id":"kb"}`,
			types.TypeDocumentProcess: `{"knowledge_id":"other"}`,
		} {
			e.RegisterHandler(typ, func(context.Context, *asynq.Task) error { return nil })
			_, err := e.Enqueue(asynq.NewTask(typ, []byte(payload)), asynq.ProcessIn(time.Hour), asynq.TaskID(typ))
			require.NoError(t, err)
		}
		deleted, signalled, err := canceller.CancelTasksForKnowledgeBase(ctx, "kb", []string{"doc"}, []string{"source"})
		require.NoError(t, err)
		require.Equal(t, 3, deleted)
		require.Zero(t, signalled)
		var remaining []string
		e.visitLiveTasks(func(task *asynq.Task) bool {
			remaining = append(remaining, task.Type())
			return false
		})
		require.ElementsMatch(t, []string{types.TypeKBDelete, types.TypeIndexDelete, types.TypeDocumentProcess}, remaining)
		require.Equal(t, 3, pendingLiteIDs(e))
		_, supported, err := i.QueueStats(ctx)
		require.NoError(t, err)
		require.False(t, supported)
		_, supported, err = i.WorkerServerStats(ctx)
		require.NoError(t, err)
		require.False(t, supported)
		require.IsType(t, noopTaskInspector{}, NewLiteTaskInspector(nil))
		require.IsType(t, noopTaskInspector{}, NewLiteSyncTaskProbeForExecutor(nil))
	})
}

func TestLiteTaskIDClaimAtAdmission(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		e := newSyncTaskExecutorWithConfig(syncTaskExecutorConfig{pools: liteTestPools(1, 1)})
		defer e.Stop()
		require.Equal(t, 10*time.Second, e.enqueueTimeout)
		unblock := make(chan struct{})
		runs := make(chan string, 4)
		e.RegisterHandler("job", func(_ context.Context, task *asynq.Task) error {
			name := string(task.Payload())
			runs <- name
			switch name {
			case "first":
				select {
				case <-unblock:
				case <-e.stopCh:
				}
			case "B":
				<-e.stopCh
			}
			return nil
		})
		for _, name := range []string{"first", "second"} {
			_, err := e.Enqueue(asynq.NewTask("job", []byte(name)))
			require.NoError(t, err)
			synctest.Wait()
		}
		submit := func(ctx context.Context, name string) <-chan error {
			result := make(chan error, 1)
			go func() {
				_, err := e.EnqueueContext(ctx, asynq.NewTask("job", []byte(name)), asynq.TaskID("dup"))
				result <- err
			}()
			synctest.Wait()
			return result
		}
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		a := submit(ctx, "A")
		b := submit(context.Background(), "B")
		require.Empty(t, a)
		require.Empty(t, b)
		require.Zero(t, pendingLiteIDs(e))
		cancel()
		require.ErrorIs(t, <-a, context.Canceled)
		close(unblock)
		synctest.Wait()
		require.NoError(t, <-b)
		require.Len(t, runs, 3)
		require.Equal(t, "first", <-runs)
		require.Equal(t, "second", <-runs)
		require.Equal(t, "B", <-runs)
		_, err := e.Enqueue(asynq.NewTask("job", []byte("C")), asynq.TaskID("dup"))
		require.ErrorIs(t, err, asynq.ErrTaskIDConflict)
		require.Equal(t, 1, pendingLiteIDs(e))
	})
}

func TestLiteSmoothWeightedLanes(t *testing.T) {
	for _, tc := range []struct {
		bulk, preferred string
		weight          int
	}{
		{types.TypeDocumentProcess, types.TypeTemporaryDocumentProcess, 3},
		{types.TypeChunkExtract, types.TypeSummaryGeneration, 2},
		{types.TypeFAQImport, types.TypeDataSourceSync, 2},
	} {
		t.Run(tc.preferred, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				e := newSyncTaskExecutorWithConfig(syncTaskExecutorConfig{pools: liteTestPools(1, 15)})
				defer e.Stop()
				gate := make(chan struct{})
				order := make(chan string, 16)
				handler := func(_ context.Context, task *asynq.Task) error {
					if string(task.Payload()) == "block" {
						select {
						case <-gate:
						case <-e.stopCh:
						}
						return nil
					}
					order <- task.Type() + string(task.Payload())
					return nil
				}
				e.RegisterHandler(tc.bulk, handler)
				e.RegisterHandler(tc.preferred, handler)
				_, err := e.Enqueue(asynq.NewTask(tc.bulk, []byte("block")))
				require.NoError(t, err)
				synctest.Wait()
				for _, typ := range []string{tc.bulk, tc.preferred} {
					for i := range 7 {
						_, err = e.Enqueue(asynq.NewTask(typ, []byte(fmt.Sprint(i))))
						require.NoError(t, err)
					}
				}
				close(gate)
				synctest.Wait()
				require.Len(t, order, 14)
				counts := map[string]int{}
				for n := range 14 {
					got := <-order
					typ := tc.bulk
					if strings.HasPrefix(got, tc.preferred) {
						typ = tc.preferred
					}
					require.Equal(t, typ+fmt.Sprint(counts[typ]), got)
					counts[typ]++
					if n == 0 {
						require.Equal(t, tc.preferred, typ)
					}
					if n == 2*(tc.weight+1)-1 {
						require.Equal(t, 2*tc.weight, counts[tc.preferred])
						require.Equal(t, 2, counts[tc.bulk])
					}
				}
			})
		})
	}
}

func TestLitePriorityHeadroom(t *testing.T) {
	for _, tc := range []struct{ bulk, priority, extra string }{
		{types.TypeDocumentProcess, types.TypeTemporaryDocumentProcess, types.TypeTemporaryDocumentProcess},
		{types.TypeDataSourceSync, types.TypeKBDelete, "octo:report:send"},
		{types.TypeDataSourceSync, types.TypeIndexDelete, types.TypeKnowledgeListDelete},
	} {
		t.Run(tc.priority, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				e := newSyncTaskExecutorWithConfig(syncTaskExecutorConfig{pools: liteTestPools(1, 16), failFastEnqueue: true})
				defer e.Stop()
				gate := make(chan struct{})
				order := make(chan string, 17)
				for _, typ := range []string{tc.bulk, tc.priority, tc.extra} {
					e.RegisterHandler(typ, func(_ context.Context, task *asynq.Task) error {
						select {
						case <-gate:
						case <-e.stopCh:
							return nil
						}
						order <- task.Type()
						return nil
					})
				}
				bulk := asynq.NewTask(tc.bulk, nil)
				_, err := e.Enqueue(bulk)
				require.NoError(t, err)
				synctest.Wait()
				for range 14 {
					_, err = e.Enqueue(bulk)
					require.NoError(t, err)
				}
				_, err = e.Enqueue(bulk)
				require.ErrorIs(t, err, ErrSyncTaskQueueFull)
				priority := asynq.NewTask(tc.priority, nil)
				_, err = e.Enqueue(priority)
				require.NoError(t, err)
				var opts []asynq.Option
				if tc.extra == "octo:report:send" {
					opts = append(opts, asynq.Queue(types.QueueSync))
				}
				_, err = e.Enqueue(asynq.NewTask(tc.extra, nil), opts...)
				require.NoError(t, err)
				_, err = e.Enqueue(priority)
				require.ErrorIs(t, err, ErrSyncTaskQueueFull)
				close(gate)
				synctest.Wait()
				require.Len(t, order, 17)
				require.Equal(t, tc.bulk, <-order)
				require.Equal(t, tc.priority, <-order)
			})
		})
	}
}

func TestLiteInspectorDuringSchedulerHandoff(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx := context.Background()
		e := NewSyncTaskExecutor()
		defer e.Stop()
		i := NewLiteTaskInspector(e)
		probe := NewLiteSyncTaskProbeForExecutor(e)
		for _, typ := range []string{types.TypeDataSourceSync, types.TypeDocumentProcess} {
			e.RegisterHandler(typ, func(context.Context, *asynq.Task) error {
				t.Error("cancelled handoff ran")
				return nil
			})
			task := asynq.NewTask(typ, []byte(`{"knowledge_id":"doc","data_source_id":"src"}`))
			_, err := e.Enqueue(task, asynq.TaskID(typ), asynq.ProcessIn(time.Hour))
			require.NoError(t, err)
			synctest.Wait()
			// Pause at the real scheduler handoff, before it acquires the pool lock.
			s := &e.scheduler
			s.mu.Lock()
			entry := s.takeLocked()
			s.mu.Unlock()
			if typ == types.TypeDataSourceSync {
				live, err := probe.HasLiveSyncTask(ctx, "src")
				require.NoError(t, err)
				require.True(t, live)
			} else {
				live, err := i.HasQueuedTasksForKnowledge(ctx, "doc")
				require.NoError(t, err)
				require.True(t, live)
			}
			c := i.(interfaces.KnowledgeBaseTaskCanceller)
			deleted, active, err := c.CancelTasksForKnowledgeBase(ctx, "", []string{"doc"}, []string{"src"})
			require.NoError(t, err)
			require.Equal(t, 1, deleted)
			require.Zero(t, active)
			p := entry.job.pool
			p.mu.Lock()
			p.promoteDelayed(entry.job, entry.isRetry)
			p.mu.Unlock()
			require.Zero(t, e.PoolStats()[p.name].Queued)
			require.Zero(t, pendingLiteIDs(e))
		}
	})
}

func TestLiteShutdownDrainsReadyTasksWithinTimeout(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		base := runtime.NumGoroutine()
		e := newSyncTaskExecutorWithConfig(syncTaskExecutorConfig{pools: liteTestPools(1, 4)})
		release := make(chan struct{})
		var ran []string
		e.RegisterHandler(types.TypeDataSourceSync, func(_ context.Context, task *asynq.Task) error {
			label := string(task.Payload())
			ran = append(ran, label)
			switch label {
			case "retry":
				return errors.New("retryable")
			case "active":
				<-release
			}
			return nil
		})
		e.RegisterHandler("octo:report:send", func(_ context.Context, _ *asynq.Task) error {
			ran = append(ran, "report")
			return nil
		})
		e.RegisterHandler(types.TypeKBDelete, func(_ context.Context, _ *asynq.Task) error {
			ran = append(ran, "kb_delete")
			return nil
		})
		_, err := e.Enqueue(asynq.NewTask(types.TypeDataSourceSync, []byte("retry"), asynq.TaskID("retry")))
		require.NoError(t, err)
		synctest.Wait()
		_, err = e.Enqueue(asynq.NewTask(types.TypeDataSourceSync, []byte("active"), asynq.TaskID("active")))
		require.NoError(t, err)
		synctest.Wait()
		_, err = e.Enqueue(asynq.NewTask(types.TypeDataSourceSync, []byte("delayed"), asynq.TaskID("delayed")),
			asynq.ProcessIn(time.Hour))
		require.NoError(t, err)
		_, err = e.Enqueue(asynq.NewTask("octo:report:send", nil, asynq.TaskID("report")), asynq.Queue(types.QueueSync))
		require.NoError(t, err)
		_, err = e.Enqueue(asynq.NewTask(types.TypeKBDelete, nil, asynq.TaskID("kb_delete")))
		require.NoError(t, err)
		synctest.Wait()

		stopDone := make(chan struct{})
		go func() {
			defer close(stopDone)
			e.StopWithin(time.Second)
		}()
		synctest.Wait()
		_, err = e.Enqueue(asynq.NewTask("octo:report:send", nil), asynq.Queue(types.QueueSync))
		require.ErrorIs(t, err, ErrSyncTaskExecutorClosed)

		// Finish the active sync before the shutdown deadline: already-queued
		// ready tasks (cleanup and report) must drain in priority order while
		// delayed and retrying tasks stay cancelled.
		close(release)
		<-stopDone
		synctest.Wait()
		require.Equal(t, []string{"retry", "active", "kb_delete", "report"}, ran)
		require.Zero(t, pendingLiteIDs(e))
		for name, stat := range e.PoolStats() {
			require.True(t, stat.Closed, name)
			require.Zero(t, stat.Active, name)
			require.Zero(t, stat.Queued, name)
		}
		require.LessOrEqual(t, runtime.NumGoroutine(), base)
	})
}

func TestLiteCancelSkipsFinalFailureOnLastAttempt(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx := context.Background()
		e := newSyncTaskExecutorWithConfig(syncTaskExecutorConfig{pools: liteTestPools(1, 2)})
		defer e.Stop()
		inspector := NewLiteTaskInspector(e)
		var finalized atomic.Int32
		e.SetFinalFailureHook(func(context.Context, *asynq.Task, error) {
			finalized.Add(1)
		})
		e.RegisterHandler(types.TypeDocumentProcess, func(ctx context.Context, _ *asynq.Task) error {
			<-ctx.Done()
			return ctx.Err()
		})
		task := asynq.NewTask(types.TypeDocumentProcess, []byte(`{"knowledge_id":"doc-cancel"}`), asynq.MaxRetry(0))
		_, err := e.Enqueue(task)
		require.NoError(t, err)
		synctest.Wait()

		deleted, cancelled, err := inspector.CancelTasksForKnowledge(ctx, "doc-cancel")
		require.NoError(t, err)
		require.Zero(t, deleted)
		require.Equal(t, 1, cancelled)
		synctest.Wait()
		require.Zero(t, finalized.Load(), "actively cancelled task must not run final-failure hook")
	})
}

func TestLiteCancelUnblocksBlockedAdmissionWaiter(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx := context.Background()
		e := newSyncTaskExecutorWithConfig(syncTaskExecutorConfig{pools: liteTestPools(1, 1)})
		defer e.Stop()
		inspector := NewLiteTaskInspector(e)
		release := make(chan struct{})
		ran := make(chan string, 4)
		e.RegisterHandler(types.TypeDocumentProcess, func(_ context.Context, task *asynq.Task) error {
			payload := string(task.Payload())
			ran <- payload
			if strings.Contains(payload, "blocker") {
				<-release
			}
			return nil
		})
		_, err := e.Enqueue(asynq.NewTask(types.TypeDocumentProcess, []byte(`{"knowledge_id":"blocker"}`)))
		require.NoError(t, err)
		synctest.Wait()
		_, err = e.Enqueue(asynq.NewTask(types.TypeDocumentProcess, []byte(`{"knowledge_id":"queued"}`)))
		require.NoError(t, err)
		synctest.Wait()

		waiterErr := make(chan error, 1)
		go func() {
			_, err := e.EnqueueContext(ctx,
				asynq.NewTask(types.TypeDocumentProcess, []byte(`{"knowledge_id":"stale"}`)),
				asynq.TaskID("stale-id"))
			waiterErr <- err
		}()
		synctest.Wait()

		live, err := inspector.HasQueuedTasksForKnowledge(ctx, "stale")
		require.NoError(t, err)
		require.True(t, live)

		deleted, cancelled, err := inspector.CancelTasksForKnowledge(ctx, "stale")
		require.NoError(t, err)
		require.Equal(t, 1, deleted)
		require.Zero(t, cancelled)
		require.ErrorIs(t, <-waiterErr, context.Canceled)

		close(release)
		synctest.Wait()
		require.Len(t, ran, 2)
		require.Contains(t, <-ran, "blocker")
		require.Contains(t, <-ran, "queued")
		require.Zero(t, pendingLiteIDs(e))
	})
}
