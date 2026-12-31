package types

import "context"

type workerSlotParkerKey struct{}

// WorkerSlotParker releases the current QA worker compute slot while the
// goroutine is blocked in a long external wait (e.g., remote relay polling,
// collaboration wait, or awaiting_input). The returned resume callback
// re-acquires a compute slot before continuing and is safe to defer.
type WorkerSlotParker func(ctx context.Context) (resume func())

// WithWorkerSlotParker attaches a per-turn worker slot parker to ctx.
// Because it uses a private struct key (not ContextKey), it is never copied
// across detached background contexts created by logger.CloneContext.
func WithWorkerSlotParker(ctx context.Context, park WorkerSlotParker) context.Context {
	if ctx == nil || park == nil {
		return ctx
	}
	return context.WithValue(ctx, workerSlotParkerKey{}, park)
}

// ParkWorkerSlot temporarily parks the current QA worker compute slot during a
// long wait and returns an idempotent resume callback. When no parker is
// attached, it returns a no-op callback.
func ParkWorkerSlot(ctx context.Context) func() {
	if ctx == nil {
		return func() {}
	}
	park, _ := ctx.Value(workerSlotParkerKey{}).(WorkerSlotParker)
	if park == nil {
		return func() {}
	}
	resume := park(ctx)
	if resume == nil {
		return func() {}
	}
	return resume
}
