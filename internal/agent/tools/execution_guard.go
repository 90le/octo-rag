package tools

import (
	"context"

	"github.com/Tencent/WeKnora/internal/agent/executionguard"
	"github.com/Tencent/WeKnora/internal/types"
)

// WithToolExecutionGuard installs a request-scoped authority fence that runs
// before every tool execution, including direct and deferred calls. The guard
// is checked after the registry's own guard and before argument validation or
// the tool itself begins any side effect.
func WithToolExecutionGuard(ctx context.Context, guard func(context.Context, types.Tool) error) context.Context {
	return executionguard.WithToolExecutionGuard(ctx, guard)
}

func toolExecutionGuardFromContext(ctx context.Context) func(context.Context, types.Tool) error {
	return executionguard.ToolExecutionGuardFromContext(ctx)
}

// WithModelCallGuard installs a request-scoped fence checked immediately before
// an external model request starts. It is independent of cancellation and lets
// a task owner fail closed when its durable authority can no longer be proven.
func WithModelCallGuard(ctx context.Context, guard func(context.Context) error) context.Context {
	return executionguard.WithModelCallGuard(ctx, guard)
}

// CheckModelCallGuard runs the request-scoped model-call fence when present.
func CheckModelCallGuard(ctx context.Context) error {
	return executionguard.CheckModelCallGuard(ctx)
}

// WithSideEffectGuard installs a request-scoped fence for platform writes and
// other externally visible side effects that are not tool calls or model
// requests.
func WithSideEffectGuard(ctx context.Context, guard func(context.Context) error) context.Context {
	return executionguard.WithSideEffectGuard(ctx, guard)
}

// CheckSideEffectGuard runs the request-scoped side-effect fence when present.
func CheckSideEffectGuard(ctx context.Context) error {
	return executionguard.CheckSideEffectGuard(ctx)
}

// CarryExecutionGuards copies the request-scoped authority fences into a
// context rebuilt from a cancellation root (for example a delegated worker).
// Only these explicit guard closures cross the boundary; no identity, sandbox
// grant, approval or tool callback is copied.
func CarryExecutionGuards(dst, src context.Context) context.Context {
	return executionguard.CarryExecutionGuards(dst, src)
}
