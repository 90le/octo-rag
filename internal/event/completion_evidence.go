package event

import (
	"context"
	"errors"
	"sync"
)

// ErrCompletionEvidence is a terminal authorization failure, without private source details.
var ErrCompletionEvidence = errors.New("completion evidence no longer authorized")

type (
	completionKey      struct{}
	completionEvidence struct {
		mu       sync.Mutex
		check    func(context.Context) error
		denied   bool
		explicit bool
	}
)

// WithCompletionEvidence creates an independent delivery boundary for one run.
// Workers and follow-up turns must never replace a parent's proof.
func WithCompletionEvidence(ctx context.Context) context.Context {
	return context.WithValue(ctx, completionKey{}, &completionEvidence{explicit: true})
}

// EnsureCompletionEvidence preserves the same guard across nested transport calls.
func EnsureCompletionEvidence(ctx context.Context) context.Context {
	if ctx.Value(completionKey{}) == nil {
		return context.WithValue(ctx, completionKey{}, &completionEvidence{})
	}
	return ctx
}

// RequireCompletionEvidence upgrades an existing guard, or opens a new one, to
// an explicit fail-closed delivery boundary. It never clears a bound verifier
// or a prior denial.
func RequireCompletionEvidence(ctx context.Context) context.Context {
	state, _ := ctx.Value(completionKey{}).(*completionEvidence)
	if state == nil {
		return WithCompletionEvidence(ctx)
	}
	state.mu.Lock()
	state.explicit = true
	state.mu.Unlock()
	return ctx
}

// BindCompletionEvidence captures only the in-process verifier, never a model
// claim. A missing required verifier or second proof fails closed.
func BindCompletionEvidence(ctx context.Context, data AgentCompleteData) {
	if !data.RequiresEvidence && data.RecheckEvidence == nil {
		return
	}
	state, _ := ctx.Value(completionKey{}).(*completionEvidence)
	if state == nil {
		return
	}
	state.mu.Lock()
	defer state.mu.Unlock()
	if state.check != nil || data.RecheckEvidence == nil {
		state.denied = true
		return
	}
	state.check = data.RecheckEvidence
}

// CheckCompletionEvidence reauthorizes the exact source versions at a side
// effect. Once denied, the run cannot be revived by a later permission change.
func CheckCompletionEvidence(ctx context.Context) error {
	state, _ := ctx.Value(completionKey{}).(*completionEvidence)
	if state == nil {
		return nil
	}
	state.mu.Lock()
	defer state.mu.Unlock()
	if state.denied || (state.check != nil && state.check(ctx) != nil) {
		state.denied = true
		return ErrCompletionEvidence
	}
	return nil
}

// HasCompletionEvidence flags replies that cannot safely be retried with
// only a serialized channel snapshot and no live source verifier.
func HasCompletionEvidence(ctx context.Context) bool {
	state, _ := ctx.Value(completionKey{}).(*completionEvidence)
	if state == nil {
		return false
	}
	state.mu.Lock()
	defer state.mu.Unlock()
	return state.denied || state.check != nil
}

// HasCompletionEvidenceGuard reports that the caller explicitly opened a
// completion-evidence delivery boundary for this run. Unlike
// HasCompletionEvidence, it stays true while an asynchronous producer has not
// yet bound its verifier, so an ambiguous platform write can fail closed
// instead of falling through to a second delivery path.
func HasCompletionEvidenceGuard(ctx context.Context) bool {
	state, _ := ctx.Value(completionKey{}).(*completionEvidence)
	if state == nil {
		return false
	}
	state.mu.Lock()
	defer state.mu.Unlock()
	return state.explicit
}
