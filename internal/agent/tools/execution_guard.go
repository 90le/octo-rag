package tools

import (
	"context"

	"github.com/Tencent/WeKnora/internal/types"
)

type toolExecutionGuardKey struct{}

type modelCallGuardKey struct{}

type sideEffectGuardKey struct{}

// WithToolExecutionGuard installs a request-scoped authority fence that runs
// before every tool execution, including direct and deferred calls. The guard
// is checked after the registry's own guard and before argument validation or
// the tool itself begins any side effect.
func WithToolExecutionGuard(ctx context.Context, guard func(context.Context, types.Tool) error) context.Context {
	if ctx == nil || guard == nil {
		return ctx
	}
	return context.WithValue(ctx, toolExecutionGuardKey{}, guard)
}

func toolExecutionGuardFromContext(ctx context.Context) func(context.Context, types.Tool) error {
	if ctx == nil {
		return nil
	}
	guard, _ := ctx.Value(toolExecutionGuardKey{}).(func(context.Context, types.Tool) error)
	return guard
}

// WithModelCallGuard installs a request-scoped fence checked immediately before
// an external model request starts. It is independent of cancellation and lets
// a task owner fail closed when its durable authority can no longer be proven.
func WithModelCallGuard(ctx context.Context, guard func(context.Context) error) context.Context {
	if ctx == nil || guard == nil {
		return ctx
	}
	return context.WithValue(ctx, modelCallGuardKey{}, guard)
}

// CheckModelCallGuard runs the request-scoped model-call fence when present.
func CheckModelCallGuard(ctx context.Context) error {
	if ctx == nil {
		return nil
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	guard, _ := ctx.Value(modelCallGuardKey{}).(func(context.Context) error)
	if guard == nil {
		return nil
	}
	return guard(ctx)
}

// WithSideEffectGuard installs a request-scoped fence for platform writes and
// other externally visible side effects that are not tool calls or model
// requests.
func WithSideEffectGuard(ctx context.Context, guard func(context.Context) error) context.Context {
	if ctx == nil || guard == nil {
		return ctx
	}
	return context.WithValue(ctx, sideEffectGuardKey{}, guard)
}

// CheckSideEffectGuard runs the request-scoped side-effect fence when present.
func CheckSideEffectGuard(ctx context.Context) error {
	if ctx == nil {
		return nil
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	guard, _ := ctx.Value(sideEffectGuardKey{}).(func(context.Context) error)
	if guard == nil {
		return nil
	}
	return guard(ctx)
}

// CarryExecutionGuards copies the request-scoped authority fences into a
// context rebuilt from a cancellation root (for example a delegated worker).
// Only these explicit guard closures cross the boundary; no identity, sandbox
// grant, approval or tool callback is copied.
func CarryExecutionGuards(dst, src context.Context) context.Context {
	if dst == nil {
		dst = context.Background()
	}
	if src == nil {
		return dst
	}
	if guard, ok := src.Value(toolExecutionGuardKey{}).(func(context.Context, types.Tool) error); ok && guard != nil {
		dst = context.WithValue(dst, toolExecutionGuardKey{}, guard)
	}
	if guard, ok := src.Value(modelCallGuardKey{}).(func(context.Context) error); ok && guard != nil {
		dst = context.WithValue(dst, modelCallGuardKey{}, guard)
	}
	if guard, ok := src.Value(sideEffectGuardKey{}).(func(context.Context) error); ok && guard != nil {
		dst = context.WithValue(dst, sideEffectGuardKey{}, guard)
	}
	return dst
}
