package router

import (
	"container/heap"
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"sync"
	"time"
	"unsafe"

	"github.com/Tencent/WeKnora/internal/application/service"
	"github.com/Tencent/WeKnora/internal/logger"
	"github.com/Tencent/WeKnora/internal/middleware/asynqdl"
	"github.com/Tencent/WeKnora/internal/runtime"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"github.com/google/uuid"
	"github.com/hibiken/asynq"
	"go.uber.org/dig"
)

const defaultLiteEnqueueTimeout = 10 * time.Second

// Sentinel errors returned by SyncTaskExecutor admission paths.
var (
	// ErrSyncTaskExecutorClosed indicates that shutdown has begun.
	ErrSyncTaskExecutorClosed = errors.New("sync task executor is shutting down")
	// ErrSyncTaskQueueFull indicates that the admission budget was exhausted.
	ErrSyncTaskQueueFull = errors.New("sync task executor queue is full")
)

type syncTaskExecutorConfig struct {
	pools           map[string]types.LitePoolConfig
	enqueueTimeout  time.Duration
	failFastEnqueue bool
	retryDelayFunc  func(attempt int, err error, task *asynq.Task) time.Duration
}

// SyncTaskExecutor runs Lite tasks without Redis. Pool topology is immutable.
// A pool may lock the executor or scheduler. Both are leaf locks.
type SyncTaskExecutor struct {
	mu             sync.RWMutex
	handlers       map[string]func(context.Context, *asynq.Task) error
	pendingIDs     map[string]struct{}
	onFinalFailure func(context.Context, *asynq.Task, error)
	closed         bool
	stopCh         chan struct{}
	stopOnce       sync.Once
	discardOnce    sync.Once
	wg             sync.WaitGroup
	waitOnce       sync.Once
	done           chan struct{}

	pools           map[string]*liteWorkerPool
	scheduler       liteTaskScheduler
	enqueueTimeout  time.Duration
	failFastEnqueue bool
	retryDelayFunc  func(int, error, *asynq.Task) time.Duration
}

// NewSyncTaskExecutor creates the bounded in-memory executor for Lite mode.
func NewSyncTaskExecutor() *SyncTaskExecutor {
	return newSyncTaskExecutorWithConfig(syncTaskExecutorConfig{})
}

func newSyncTaskExecutorWithLimits(limits map[string]int) *SyncTaskExecutor {
	pools := types.DefaultLitePoolConfigs()
	for name, cfg := range pools {
		if n := limits[name]; n > 0 {
			cfg.Workers = n
			pools[name] = cfg
		}
	}
	return newSyncTaskExecutorWithConfig(syncTaskExecutorConfig{pools: pools})
}

func newSyncTaskExecutorWithConfig(cfg syncTaskExecutorConfig) *SyncTaskExecutor {
	if cfg.enqueueTimeout <= 0 {
		cfg.enqueueTimeout = defaultLiteEnqueueTimeout
	}
	if cfg.retryDelayFunc == nil {
		cfg.retryDelayFunc = func(attempt int, _ error, _ *asynq.Task) time.Duration {
			return time.Duration(min(attempt, 6)) * 5 * time.Second
		}
	}
	e := &SyncTaskExecutor{
		handlers:        make(map[string]func(context.Context, *asynq.Task) error),
		pendingIDs:      make(map[string]struct{}),
		stopCh:          make(chan struct{}),
		done:            make(chan struct{}),
		pools:           make(map[string]*liteWorkerPool),
		enqueueTimeout:  cfg.enqueueTimeout,
		failFastEnqueue: cfg.failFastEnqueue,
		retryDelayFunc:  cfg.retryDelayFunc,
	}
	e.scheduler = liteTaskScheduler{
		executor: e, wake: make(chan struct{}, 1), inTransit: make(map[*liteJob]struct{}),
	}
	for name, limits := range types.DefaultLitePoolConfigs() {
		override := cfg.pools[name]
		if override.Workers > 0 {
			limits.Workers = override.Workers
		}
		if override.QueueSize > 0 {
			limits.QueueSize = override.QueueSize
		}
		e.pools[name] = &liteWorkerPool{
			executor: e, maxWorkers: limits.Workers, queueCap: limits.QueueSize,
			name: name, ready: newLiteLanes(name, limits.Workers+limits.QueueSize),
			activeJobs: make(map[*liteJob]context.CancelFunc),
			waiters:    make(map[*liteJob]struct{}),
			workCh:     make(chan struct{}), spaceCh: make(chan struct{}),
		}
	}
	return e
}

func (e *SyncTaskExecutor) resolvePool(taskType, queue string, queueExplicit bool) *liteWorkerPool {
	if queueExplicit {
		if name, ok := types.PoolForQueue(queue); ok && e.pools[name] != nil {
			return e.pools[name]
		}
	}
	if name, ok := types.PoolForTaskType(taskType); ok && e.pools[name] != nil {
		return e.pools[name]
	}
	return e.pools[types.WorkerPoolCore]
}

// RegisterHandler registers a handler for a given task type pattern.
func (e *SyncTaskExecutor) RegisterHandler(pattern string, handler func(context.Context, *asynq.Task) error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.handlers[pattern] = handler
}

// SetFinalFailureHook installs the callback run after a task's last failed
// attempt. It receives the error of that attempt, including asynq.SkipRetry.
func (e *SyncTaskExecutor) SetFinalFailureHook(fn func(context.Context, *asynq.Task, error)) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.onFinalFailure = fn
}

// syncTaskOptions is the subset of asynq options the executor honours.
type syncTaskOptions struct {
	taskID        string
	queue         string
	queueExplicit bool
	delay         time.Duration
	processAt     time.Time
	maxRetry      int
	timeout       time.Duration
	deadline      time.Time
}

// resolveSyncTaskOptions merges the options given to asynq.NewTask with the
// ones given to Enqueue, the latter winning, as asynq.Client does.
//
// Unlike asynq, a task with neither Timeout nor Deadline gets no default
// timeout: Lite has always run those unbounded (large imports on a laptop),
// and the document pipeline sets its own timeouts explicitly.
func resolveSyncTaskOptions(task *asynq.Task, opts []asynq.Option) syncTaskOptions {
	resolved := syncTaskOptions{maxRetry: 25, queue: "default"} // asynq default
	all := append(append([]asynq.Option{}, asynqTaskOptions(task)...), opts...)
	for _, opt := range all {
		switch opt.Type() {
		case asynq.TaskIDOpt:
			resolved.taskID, _ = opt.Value().(string)
		case asynq.QueueOpt:
			resolved.queue, _ = opt.Value().(string)
			resolved.queueExplicit = true
		case asynq.ProcessInOpt:
			if d, ok := opt.Value().(time.Duration); ok {
				resolved.delay = d
				resolved.processAt = time.Time{}
			}
		case asynq.ProcessAtOpt:
			if at, ok := opt.Value().(time.Time); ok {
				resolved.delay = time.Until(at)
				resolved.processAt = at
			}
		case asynq.MaxRetryOpt:
			if n, ok := opt.Value().(int); ok {
				resolved.maxRetry = n
			}
		case asynq.TimeoutOpt:
			if d, ok := opt.Value().(time.Duration); ok {
				resolved.timeout = d
			}
		case asynq.DeadlineOpt:
			if at, ok := opt.Value().(time.Time); ok {
				resolved.deadline = at
			}
		}
	}
	if resolved.maxRetry < 0 {
		resolved.maxRetry = 0
	}
	return resolved
}

// asynqTaskOptions returns the options passed to asynq.NewTask. asynq keeps
// them in an unexported field and only merges them inside Client.Enqueue, so
// an executor standing in for the client has to read the field itself.
// Without this, every Lite task ran with 25 retries and no timeout, since
// callers put MaxRetry / Timeout on NewTask. TestAsynqTaskOptionsReadsNewTaskOptions
// breaks if an asynq upgrade renames the field.
func asynqTaskOptions(task *asynq.Task) []asynq.Option {
	if task == nil {
		return nil
	}
	field := reflect.ValueOf(task).Elem().FieldByName("opts")
	if !field.IsValid() || field.Type() != reflect.TypeOf([]asynq.Option(nil)) {
		return nil
	}
	return *(*[]asynq.Option)(unsafe.Pointer(field.UnsafeAddr()))
}

// attemptContext bounds one attempt the way asynq does: by the task's
// Timeout, and by its Deadline when that comes first.
func (o syncTaskOptions) attemptContext(ctx context.Context) (context.Context, context.CancelFunc) {
	var deadline time.Time
	if o.timeout > 0 {
		deadline = time.Now().Add(o.timeout)
	}
	if !o.deadline.IsZero() && (deadline.IsZero() || o.deadline.Before(deadline)) {
		deadline = o.deadline
	}
	if deadline.IsZero() {
		return context.WithCancel(ctx)
	}
	return context.WithDeadline(ctx, deadline)
}

// Enqueue bounds even nested worker-to-worker submissions, so pools cannot
// wait forever on one another when both queues are full.
func (e *SyncTaskExecutor) Enqueue(task *asynq.Task, opts ...asynq.Option) (*asynq.TaskInfo, error) {
	return e.enqueue(context.Background(), task, opts, true)
}

// EnqueueContext uses the caller's cancellation budget only for admission.
func (e *SyncTaskExecutor) EnqueueContext(
	ctx context.Context, task *asynq.Task, opts ...asynq.Option,
) (*asynq.TaskInfo, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	return e.enqueue(ctx, task, opts, false)
}

type liteJob struct {
	queue          string
	cancelled      bool // protected by pool.mu, prevents a cancelled attempt from retrying
	pool           *liteWorkerPool
	task           *asynq.Task
	handler        func(context.Context, *asynq.Task) error
	onFinalFailure func(context.Context, *asynq.Task, error)
	options        syncTaskOptions
	idKey          string
	attempt        int
}

func (e *SyncTaskExecutor) enqueue(
	ctx context.Context, task *asynq.Task, opts []asynq.Option, bounded bool,
) (*asynq.TaskInfo, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if task == nil {
		return nil, errors.New("sync task executor: nil task")
	}
	options := resolveSyncTaskOptions(task, opts)
	job := &liteJob{task: task, options: options, pool: e.resolvePool(task.Type(), options.queue, options.queueExplicit)}
	job.queue = options.queue
	if _, known := types.PoolForQueue(options.queue); !options.queueExplicit || !known {
		if queue, ok := types.QueueForTaskType(task.Type()); ok {
			job.queue = queue
		}
	}
	if options.taskID != "" {
		job.idKey = options.queue + "\x00" + options.taskID
	} else {
		job.options.taskID = uuid.NewString()
	}
	if err := e.reserve(job); err != nil {
		return nil, err
	}
	defer e.wg.Done()
	if err := job.pool.admit(ctx, job, bounded); err != nil {
		return nil, err
	}
	return &asynq.TaskInfo{ID: job.options.taskID, Queue: "sync", Type: task.Type()}, nil
}

func (e *SyncTaskExecutor) reserve(job *liteJob) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.closed {
		return ErrSyncTaskExecutorClosed
	}
	job.handler = e.handlers[job.task.Type()]
	if job.handler == nil {
		return fmt.Errorf("sync task executor: no handler registered for type %q", job.task.Type())
	}
	if job.idKey != "" {
		if _, exists := e.pendingIDs[job.idKey]; exists {
			return asynq.ErrTaskIDConflict
		}
	}
	job.onFinalFailure = e.onFinalFailure
	// Shutdown also waits for blocked submitters to return.
	e.wg.Add(1)
	return nil
}

func (e *SyncTaskExecutor) hasPendingID(key string) bool {
	e.mu.RLock()
	defer e.mu.RUnlock()
	_, exists := e.pendingIDs[key]
	return exists
}

// Only accepted work owns a queue-scoped ID. Waiting submitters own nothing.
func (e *SyncTaskExecutor) tryClaimID(key string) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.closed {
		return ErrSyncTaskExecutorClosed
	}
	if key != "" {
		if _, exists := e.pendingIDs[key]; exists {
			return asynq.ErrTaskIDConflict
		}
		e.pendingIDs[key] = struct{}{}
	}
	return nil
}

func (e *SyncTaskExecutor) releaseID(key string) {
	if key != "" {
		e.mu.Lock()
		delete(e.pendingIDs, key)
		e.mu.Unlock()
	}
}

type liteWorkerPool struct {
	executor   *SyncTaskExecutor
	maxWorkers int
	queueCap   int

	mu             sync.Mutex
	name           string
	ready          []*liteLane
	activeJobs     map[*liteJob]context.CancelFunc
	waiters        map[*liteJob]struct{}
	readyCount     int
	active         int
	delayed        int
	retrying       int
	spawnedWorkers int
	draining       bool
	closed         bool
	workCh         chan struct{}
	spaceCh        chan struct{}
}

// LitePoolStat is a consistent snapshot of one pool. Queued includes delayed
// tasks and retries. Returning retries can use the original worker slots.
type LitePoolStat struct {
	Workers        int
	QueueSize      int
	Active         int
	Ready          int
	Delayed        int
	Retrying       int
	Queued         int
	SpawnedWorkers int
	Closed         bool
}

// PoolStats returns a consistent read-only snapshot of every Lite worker pool.
func (e *SyncTaskExecutor) PoolStats() map[string]LitePoolStat {
	stats := make(map[string]LitePoolStat, len(e.pools))
	for name, p := range e.pools {
		p.mu.Lock()
		stats[name] = LitePoolStat{
			Workers: p.maxWorkers, QueueSize: p.queueCap, SpawnedWorkers: p.spawnedWorkers,
			Active: p.active, Ready: p.readyCount, Delayed: p.delayed, Retrying: p.retrying,
			Queued: p.readyCount + p.delayed + p.retrying, Closed: p.closed || p.draining,
		}
		p.mu.Unlock()
	}
	return stats
}

func isLiteCleanup(typ string) bool {
	return typ == types.TypeKBDelete || typ == types.TypeIndexDelete
}

func (p *liteWorkerPool) reserved(job *liteJob) bool {
	switch p.name {
	case types.WorkerPoolCore:
		return job.queue == types.QueueChatAttachment
	case types.WorkerPoolMaintenance:
		typ := job.task.Type()
		_, builtin := types.QueueForTaskType(typ)
		return !builtin || isLiteCleanup(typ) || typ == types.TypeKnowledgeListDelete
	default:
		return true
	}
}

func (p *liteWorkerPool) canAdmitLocked(job *liteJob) bool {
	limit := p.queueCap
	if limit >= 16 && !p.reserved(job) {
		limit -= min(32, limit/8)
	}
	waiting := p.readyCount + p.delayed + p.retrying
	return waiting < limit && p.active+waiting < p.maxWorkers+p.queueCap
}

// Check the global signal as well, since shutdown updates pools one by one.
func (p *liteWorkerPool) stoppingLocked() bool {
	select {
	case <-p.executor.stopCh:
		return true
	default:
		return p.closed || p.draining
	}
}

func (p *liteWorkerPool) admit(ctx context.Context, job *liteJob, bounded bool) error {
	var timeout <-chan time.Time
	var expires time.Time
	waiting := false
	defer func() {
		if waiting {
			p.mu.Lock()
			delete(p.waiters, job)
			p.mu.Unlock()
		}
	}()
	for {
		p.mu.Lock()
		if p.stoppingLocked() {
			delete(p.waiters, job)
			waiting = false
			p.mu.Unlock()
			return ErrSyncTaskExecutorClosed
		}
		if job.cancelled {
			delete(p.waiters, job)
			waiting = false
			p.mu.Unlock()
			return context.Canceled
		}
		if err := ctx.Err(); err != nil {
			delete(p.waiters, job)
			waiting = false
			p.mu.Unlock()
			return err
		}
		if job.idKey != "" && p.executor.hasPendingID(job.idKey) {
			delete(p.waiters, job)
			waiting = false
			p.mu.Unlock()
			return asynq.ErrTaskIDConflict
		}
		now := time.Now()
		// A space notification and the timer can become ready together.
		if timeout != nil && !now.Before(expires) {
			delete(p.waiters, job)
			waiting = false
			p.mu.Unlock()
			return ErrSyncTaskQueueFull
		}
		if p.canAdmitLocked(job) {
			if err := p.executor.tryClaimID(job.idKey); err != nil {
				delete(p.waiters, job)
				waiting = false
				p.mu.Unlock()
				return err
			}
			delete(p.waiters, job)
			waiting = false
			if job.idKey != "" {
				broadcastLite(&p.spaceCh)
			}
			// ProcessAt stays absolute even if admission itself had to wait.
			at := job.options.processAt
			if at.IsZero() {
				at = now.Add(job.options.delay)
			}
			if at.After(now) {
				p.delayed++
				p.executor.scheduler.schedule(job, at, false)
			} else {
				p.pushLocked(job)
			}
			p.mu.Unlock()
			return nil
		}
		if bounded && p.executor.failFastEnqueue {
			delete(p.waiters, job)
			waiting = false
			p.mu.Unlock()
			return ErrSyncTaskQueueFull
		}
		p.waiters[job] = struct{}{}
		waiting = true
		waitCh := p.spaceCh
		p.mu.Unlock()
		if bounded && timeout == nil {
			expires = now.Add(p.executor.enqueueTimeout)
			timer := time.NewTimer(time.Until(expires))
			defer timer.Stop()
			timeout = timer.C
		}
		select {
		case <-waitCh:
		case <-ctx.Done():
			return ctx.Err()
		case <-p.executor.stopCh:
			return ErrSyncTaskExecutorClosed
		case <-timeout:
			return ErrSyncTaskQueueFull
		}
	}
}

func broadcastLite(ch *chan struct{}) {
	close(*ch)
	*ch = make(chan struct{})
}

// Each FIFO uses a fixed ring. Admission is shared across lanes, including
// the extra slots needed when active workers return jobs for retry.
type liteLane struct {
	queue           string
	weight, current int
	jobs            []*liteJob
	head, count     int
}

func newLiteLanes(pool string, size int) []*liteLane {
	weights := types.QueueWeightsForPool(pool)
	names := make([]string, 0, len(weights))
	for name := range weights {
		names = append(names, name)
	}
	slices.Sort(names) // stable tie breaking
	var lanes []*liteLane
	if pool == types.WorkerPoolMaintenance {
		// Weight zero denotes the strict-priority cleanup lane.
		lanes = append(lanes, &liteLane{jobs: make([]*liteJob, size)})
	}
	for _, name := range names {
		lanes = append(lanes, &liteLane{queue: name, weight: weights[name], jobs: make([]*liteJob, size)})
	}
	return append(lanes, &liteLane{weight: 1, jobs: make([]*liteJob, size)})
}

func (l *liteLane) push(job *liteJob) {
	l.jobs[(l.head+l.count)%len(l.jobs)] = job
	l.count++
}

func (l *liteLane) pop() *liteJob {
	job := l.jobs[l.head]
	l.jobs[l.head] = nil
	l.head = (l.head + 1) % len(l.jobs)
	l.count--
	return job
}

func (p *liteWorkerPool) lane(job *liteJob) *liteLane {
	if p.name == types.WorkerPoolMaintenance && isLiteCleanup(job.task.Type()) {
		return p.ready[0]
	}
	for _, lane := range p.ready {
		if lane.weight > 0 && lane.queue == job.queue {
			return lane
		}
	}
	return p.ready[len(p.ready)-1]
}

func (p *liteWorkerPool) pushLocked(job *liteJob) {
	p.lane(job).push(job)
	p.readyCount++
	if !p.closed && p.spawnedWorkers < p.maxWorkers && p.active+p.readyCount > p.spawnedWorkers {
		p.spawnedWorkers++
		p.executor.wg.Add(1)
		go p.workerLoop()
	}
	broadcastLite(&p.workCh)
}

func (p *liteWorkerPool) popLocked() *liteJob {
	// Smooth weighted round-robin over non-empty lanes only.
	var best *liteLane
	total := 0
	for _, lane := range p.ready {
		if lane.count == 0 {
			continue
		}
		if lane.weight == 0 {
			best = lane
			break
		}
		lane.current += lane.weight
		total += lane.weight
		if best == nil || lane.current > best.current {
			best = lane
		}
	}
	best.current -= total
	p.readyCount--
	return best.pop()
}

func (p *liteWorkerPool) workerLoop() {
	defer p.executor.wg.Done()
	for {
		p.mu.Lock()
		if p.closed || (p.draining && p.readyCount == 0) {
			p.mu.Unlock()
			return
		}
		if p.readyCount == 0 {
			work := p.workCh
			p.mu.Unlock()
			<-work
			continue
		}
		job := p.popLocked()
		p.active++
		// Publish the cancellation handle before the ready -> active transition
		// becomes visible. Queue wait never consumes the attempt timeout.
		ctx := types.WithBackgroundTask(context.Background())
		ctx = types.WithTaskRetryMetadata(ctx, job.attempt, job.options.maxRetry)
		attemptCtx, cancel := job.options.attemptContext(ctx)
		p.activeJobs[job] = cancel
		if p.draining && p.readyCount == 0 {
			// Wake idle peer workers so they observe the drained queue and exit.
			broadcastLite(&p.workCh)
		}
		broadcastLite(&p.spaceCh)
		p.mu.Unlock()
		p.executeJob(attemptCtx, job, cancel)
	}
}

func (p *liteWorkerPool) executeJob(attemptCtx context.Context, job *liteJob, cancel context.CancelFunc) {
	err := asynqdl.CallRecovered(attemptCtx, job.task, job.handler)
	cancel()
	if err != nil && !errors.Is(err, asynq.SkipRetry) && job.attempt < job.options.maxRetry {
		delay := p.executor.retryDelayFunc(job.attempt+1, err, job.task)
		p.mu.Lock()
		delete(p.activeJobs, job)
		p.active--
		if job.cancelled || p.stoppingLocked() {
			p.executor.releaseID(job.idKey)
			broadcastLite(&p.spaceCh)
			p.mu.Unlock()
			return
		}
		job.attempt++
		p.retrying++
		p.executor.scheduler.schedule(job, time.Now().Add(delay), true)
		p.mu.Unlock()
		return
	}
	if err != nil {
		p.mu.Lock()
		cancelled := job.cancelled
		p.mu.Unlock()
		if !cancelled {
			job.finalFailure(attemptCtx, err)
		}
	}
	p.mu.Lock()
	delete(p.activeJobs, job)
	p.executor.releaseID(job.idKey)
	p.active--
	broadcastLite(&p.spaceCh)
	p.mu.Unlock()
}

func (job *liteJob) finalFailure(attemptCtx context.Context, err error) {
	logFailure := logger.Errorf
	if errors.Is(err, asynq.SkipRetry) {
		logFailure = logger.Infof
	}
	logFailure(attemptCtx, "[SyncTask] Task failed type=%s id=%s attempt=%d err=%v",
		job.task.Type(), job.options.taskID, job.attempt, err)
	if job.onFinalFailure == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(attemptCtx), 30*time.Second)
	defer cancel()
	defer func() {
		if r := recover(); r != nil {
			logger.Errorf(ctx, "[SyncTask] final-failure hook panicked for type=%s id=%s: %v",
				job.task.Type(), job.options.taskID, r)
		}
	}()
	job.onFinalFailure(ctx, job.task, err)
}

type scheduledTask struct {
	job     *liteJob
	runAt   time.Time
	seq     uint64
	isRetry bool
}

type liteTaskHeap []scheduledTask

func (h liteTaskHeap) Len() int { return len(h) }
func (h liteTaskHeap) Less(i, j int) bool {
	if h[i].runAt.Equal(h[j].runAt) {
		return h[i].seq < h[j].seq
	}
	return h[i].runAt.Before(h[j].runAt)
}
func (h liteTaskHeap) Swap(i, j int) { h[i], h[j] = h[j], h[i] }
func (h *liteTaskHeap) Push(x any)   { *h = append(*h, x.(scheduledTask)) }
func (h *liteTaskHeap) Pop() any {
	last := len(*h) - 1
	entry := (*h)[last]
	(*h)[last] = scheduledTask{}
	*h = (*h)[:last]
	return entry
}

type liteTaskScheduler struct {
	executor        *SyncTaskExecutor
	mu              sync.Mutex
	heap            liteTaskHeap
	inTransit       map[*liteJob]struct{}
	seq             uint64
	started, closed bool
	wake            chan struct{}
}

// Called with the owning pool locked. Shutdown closes all pools before
// draining the scheduler, so no accepted job can miss both drains.
func (s *liteTaskScheduler) schedule(job *liteJob, at time.Time, retry bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.seq++
	heap.Push(&s.heap, scheduledTask{job: job, runAt: at, seq: s.seq, isRetry: retry})
	if !s.started && !s.closed {
		s.started = true
		s.executor.wg.Add(1)
		go s.run()
	} else if s.heap[0].seq == s.seq {
		s.notify()
	}
}

func (s *liteTaskScheduler) notify() {
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

// takeLocked keeps a due job visible until its pool accepts the handoff.
func (s *liteTaskScheduler) takeLocked() scheduledTask {
	entry := heap.Pop(&s.heap).(scheduledTask)
	s.inTransit[entry.job] = struct{}{}
	return entry
}

func (s *liteTaskScheduler) run() {
	defer s.executor.wg.Done()
	timer := time.NewTimer(0)
	defer timer.Stop()
	for {
		s.mu.Lock()
		if s.closed {
			s.mu.Unlock()
			return
		}
		var tick <-chan time.Time
		if len(s.heap) > 0 {
			delay := time.Until(s.heap[0].runAt)
			if delay <= 0 {
				entry := s.takeLocked()
				s.mu.Unlock()
				p := entry.job.pool
				p.mu.Lock()
				p.promoteDelayed(entry.job, entry.isRetry)
				s.mu.Lock()
				delete(s.inTransit, entry.job)
				s.mu.Unlock()
				p.mu.Unlock()
				continue
			}
			timer.Reset(delay)
			tick = timer.C
		} else {
			timer.Stop()
		}
		s.mu.Unlock()
		select {
		case <-s.executor.stopCh:
			return
		case <-s.wake:
		case <-tick:
		}
	}
}

func (p *liteWorkerPool) removeTimerLocked(isRetry bool) {
	if isRetry {
		p.retrying--
	} else {
		p.delayed--
	}
}

// Called with p.mu held until the scheduler retires its in-transit marker.
func (p *liteWorkerPool) promoteDelayed(job *liteJob, isRetry bool) {
	if job.cancelled {
		return // cancellation already removed the timer and released the ID
	}
	p.removeTimerLocked(isRetry)
	if p.stoppingLocked() {
		p.executor.releaseID(job.idKey)
		return
	}
	p.pushLocked(job)
}

// Snapshot each pool together with its scheduler entries. A job never changes
// pools. While p.mu is held the scheduler can only move it from heap to transit.
func (e *SyncTaskExecutor) liveJobs() []*liteJob {
	var jobs []*liteJob
	s := &e.scheduler
	for _, p := range e.pools {
		p.mu.Lock()
		for _, lane := range p.ready {
			for i := range lane.count {
				jobs = append(jobs, lane.jobs[(lane.head+i)%len(lane.jobs)])
			}
		}
		for job := range p.activeJobs {
			jobs = append(jobs, job)
		}
		for job := range p.waiters {
			jobs = append(jobs, job)
		}
		s.mu.Lock()
		for _, entry := range s.heap {
			if entry.job.pool == p {
				jobs = append(jobs, entry.job)
			}
		}
		for job := range s.inTransit {
			if job.pool == p {
				jobs = append(jobs, job)
			}
		}
		s.mu.Unlock()
		p.mu.Unlock()
	}
	return jobs
}

// visitLiveTasks stops when fn returns true. No locks are held during callbacks.
func (e *SyncTaskExecutor) visitLiveTasks(fn func(*asynq.Task) bool) {
	for _, job := range e.liveJobs() {
		if fn(job.task) {
			return
		}
	}
}

// Match immutable payloads outside locks, then locate the same jobs again.
// A retry or promotion during matching cannot escape cancellation, and a
// replacement with a reused task ID is never mistaken for the original.
func (e *SyncTaskExecutor) cancelMatchingTasks(match func(string, []byte) bool) (deleted, cancelled int) {
	targets := make(map[*liteJob]bool)
	for _, job := range e.liveJobs() {
		if match(job.task.Type(), job.task.Payload()) {
			targets[job] = true
		}
	}
	if len(targets) == 0 {
		return 0, 0
	}
	var cancels []context.CancelFunc
	for _, p := range e.pools {
		p.mu.Lock()
		var removed []*liteJob
		for _, lane := range p.ready {
			for range lane.count {
				job := lane.pop()
				if targets[job] {
					removed = append(removed, job)
					p.readyCount--
				} else {
					lane.push(job)
				}
			}
		}
		removed = p.removeTimersLocked(targets, removed)
		for _, job := range removed {
			e.releaseID(job.idKey)
		}
		cancelledWaiters := 0
		for job := range p.waiters {
			if targets[job] && !job.cancelled {
				job.cancelled = true
				delete(p.waiters, job)
				cancelledWaiters++
			}
		}
		if len(removed) > 0 || cancelledWaiters > 0 {
			deleted += len(removed) + cancelledWaiters
			broadcastLite(&p.spaceCh)
		}
		for job, cancel := range p.activeJobs {
			if targets[job] && !job.cancelled {
				job.cancelled = true
				cancels = append(cancels, cancel)
			}
		}
		p.mu.Unlock()
	}
	for _, cancel := range cancels {
		cancel()
	}
	return deleted, len(cancels)
}

func (p *liteWorkerPool) removeTimersLocked(targets map[*liteJob]bool, removed []*liteJob) []*liteJob {
	s := &p.executor.scheduler
	s.mu.Lock()
	defer s.mu.Unlock()
	before := len(s.heap)
	s.heap = slices.DeleteFunc(s.heap, func(entry scheduledTask) bool {
		if entry.job.pool != p || !targets[entry.job] {
			return false
		}
		p.removeTimerLocked(entry.isRetry)
		removed = append(removed, entry.job)
		return true
	})
	if len(s.heap) != before {
		heap.Init(&s.heap)
		s.notify()
	}
	for job := range s.inTransit {
		if job.pool == p && targets[job] {
			job.cancelled = true
			delete(s.inTransit, job)
			p.removeTimerLocked(job.attempt > 0)
			removed = append(removed, job)
		}
	}
	return removed
}

func (e *SyncTaskExecutor) beginShutdown() {
	e.mu.Lock()
	e.closed = true
	close(e.stopCh)
	e.mu.Unlock()

	for _, p := range e.pools {
		p.mu.Lock()
		p.draining = true
		broadcastLite(&p.workCh)
		broadcastLite(&p.spaceCh)
		p.mu.Unlock()
	}

	// Cancel future delayed and retry timers; already-queued ready tasks drain
	// during the shutdown window unless the deadline expires first.
	s := &e.scheduler
	s.mu.Lock()
	s.closed = true
	drained := s.heap
	s.heap = nil
	s.mu.Unlock()

	var keys []string
	for _, entry := range drained {
		p := entry.job.pool
		p.mu.Lock()
		p.removeTimerLocked(entry.isRetry)
		p.mu.Unlock()
		keys = append(keys, entry.job.idKey)
	}
	if len(keys) > 0 {
		e.mu.Lock()
		for _, key := range keys {
			delete(e.pendingIDs, key)
		}
		e.mu.Unlock()
	}
}

func (e *SyncTaskExecutor) discardQueued() {
	var keys []string
	for _, p := range e.pools {
		p.mu.Lock()
		p.closed = true
		for p.readyCount > 0 {
			keys = append(keys, p.popLocked().idKey)
		}
		broadcastLite(&p.workCh)
		broadcastLite(&p.spaceCh)
		p.mu.Unlock()
	}
	if len(keys) > 0 {
		e.mu.Lock()
		for _, key := range keys {
			delete(e.pendingIDs, key)
		}
		e.mu.Unlock()
	}
}

func (e *SyncTaskExecutor) markPoolsClosed() {
	for _, p := range e.pools {
		p.mu.Lock()
		p.closed = true
		p.mu.Unlock()
	}
}

// StopWithin stops accepting new tasks, cancels delayed/retry timers, and
// drains active and already-queued ready tasks within timeout. If timeout
// expires before draining finishes, remaining unstarted ready tasks are
// discarded and their task IDs released before returning.
func (e *SyncTaskExecutor) StopWithin(timeout time.Duration) {
	if e == nil {
		return
	}
	// All Add sites are now gated before any caller starts waiting.
	e.stopOnce.Do(e.beginShutdown)
	if timeout <= 0 {
		e.wg.Wait()
		e.markPoolsClosed()
		return
	}
	e.waitOnce.Do(func() {
		go func() {
			e.wg.Wait()
			e.markPoolsClosed()
			close(e.done)
		}()
	})
	if !runtime.WaitFor(e.done, timeout) {
		e.discardOnce.Do(e.discardQueued)
		logger.Warnf(context.Background(), "[SyncTask] in-flight task still running after %s; continuing shutdown", timeout)
	}
}

// Stop closes new admissions, cancels delayed/retry timers, and drains active
// and already-queued ready tasks until all workers exit.
func (e *SyncTaskExecutor) Stop() { e.StopWithin(0) }

// Close stops the executor and waits for active and already-queued ready tasks
// to finish, satisfying io.Closer.
func (e *SyncTaskExecutor) Close() error {
	e.StopWithin(0)
	return nil
}

// SyncTaskParams supplies the Lite executor and its task handler dependencies.
type SyncTaskParams struct {
	dig.In

	Executor             *SyncTaskExecutor
	ProductTasks         []ProductTask `group:"productTasks"`
	KnowledgeService     interfaces.KnowledgeService
	KnowledgeBaseService interfaces.KnowledgeBaseService
	TagService           interfaces.KnowledgeTagService
	DataSourceService    interfaces.DataSourceService
	SpanTracker          service.SpanTracker
	ChunkExtractor       interfaces.TaskHandler `name:"chunkExtractor"`
	DataTableSummary     interfaces.TaskHandler `name:"dataTableSummary"`
	ImageMultimodal      interfaces.TaskHandler `name:"imageMultimodal"`
	KnowledgePostProcess interfaces.TaskHandler `name:"knowledgePostProcess"`
	KnowledgeAutoTag     interfaces.TaskHandler `name:"knowledgeAutoTag"`
	KnowledgeBaseProfile interfaces.TaskHandler `name:"knowledgeBaseProfile"`
	WikiIngest           interfaces.TaskHandler `name:"wikiIngest"`
	TemporaryDocument    interfaces.TemporaryDocumentService
	MemoryService        interfaces.MemoryService
}

// RegisterSyncHandlers registers all task handlers on the SyncTaskExecutor.
// Used in Lite mode instead of RunAsynqServer.
func RegisterSyncHandlers(params SyncTaskParams) {
	registerTaskHandlers(params.taskHandlerDeps(), params.Executor.RegisterHandler)
	// Same callback the asynq dead-letter middleware runs in standard mode.
	if failer := newDeadLetterKnowledgeFailer(params.KnowledgeService, params.SpanTracker); failer != nil {
		params.Executor.SetFinalFailureHook(failer)
	}
	logger.Infof(context.Background(), "[SyncTask] All task handlers registered (Lite mode, no Redis)")
}
