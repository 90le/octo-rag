package event

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"io"
	"net"
	"sync"
	"time"
)

// ErrCompletionEvidence is a terminal authorization failure, without private source details.
var ErrCompletionEvidence = errors.New("completion evidence no longer authorized")

type (
	completionKey      struct{}
	completionEvidence struct {
		mu            sync.Mutex
		check         func(context.Context) error
		denied        bool
		explicit      bool
		awaitComplete bool
	}
)

// WithCompletionEvidence creates an independent delivery boundary for one run.
// The producer is expected to bind completion evidence through
// EventAgentComplete before terminal delivery. Workers and follow-up turns must
// never replace a parent's proof.
func WithCompletionEvidence(ctx context.Context) context.Context {
	return context.WithValue(ctx, completionKey{}, &completionEvidence{explicit: true, awaitComplete: true})
}

// EnsureCompletionEvidence preserves the same guard across nested transport calls.
func EnsureCompletionEvidence(ctx context.Context) context.Context {
	if ctx.Value(completionKey{}) == nil {
		return context.WithValue(ctx, completionKey{}, &completionEvidence{})
	}
	return ctx
}

// RequireCompletionEvidence upgrades an existing guard, or opens a new one, to
// an explicit fail-closed delivery boundary that also expects EventAgentComplete
// before terminal delivery. It never clears a bound verifier or a prior denial.
func RequireCompletionEvidence(ctx context.Context) context.Context {
	state, _ := ctx.Value(completionKey{}).(*completionEvidence)
	if state == nil {
		return WithCompletionEvidence(ctx)
	}
	state.mu.Lock()
	state.explicit = true
	state.awaitComplete = true
	state.mu.Unlock()
	return ctx
}

// GuardCompletionEvidence arms an existing guard, or opens a new one, as a
// fail-closed terminal delivery boundary without requiring EventAgentComplete.
// KnowledgeQA streams with references use it because they finish with a
// terminal FinalAnswer event and do not emit an agent completion event.
func GuardCompletionEvidence(ctx context.Context) context.Context {
	state, _ := ctx.Value(completionKey{}).(*completionEvidence)
	if state == nil {
		return context.WithValue(ctx, completionKey{}, &completionEvidence{explicit: true})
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

// RetryEvidenceCheck retries only read-only verification failures identified
// as temporary. Unknown errors (including opaque permission denials) stop now.
func RetryEvidenceCheck(ctx context.Context, check func(context.Context) error, transient ...error) error {
	if ctx == nil || check == nil {
		return ErrCompletionEvidence
	}
	for attempt := 0; ; attempt++ {
		if err := ctx.Err(); err != nil {
			return err
		}
		err := check(ctx)
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err == nil || attempt >= 2 || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) || errors.Is(err, ErrCompletionEvidence) {
			return err
		}
		var transport net.Error
		var temporary interface{ Temporary() bool }
		retry := errors.Is(err, driver.ErrBadConn) || errors.Is(err, sql.ErrConnDone) || errors.Is(err, io.ErrUnexpectedEOF) ||
			errors.As(err, &transport) || errors.As(err, &temporary) && temporary.Temporary()
		for _, candidate := range transient {
			retry = retry || errors.Is(err, candidate)
		}
		if !retry {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(150 * time.Millisecond << attempt):
		}
	}
}

// CheckCompletionEvidence reauthorizes the bound sources at a side effect.
// Only a final failure closes the run, including canceled verification.
func CheckCompletionEvidence(ctx context.Context) error {
	if ctx == nil {
		return ErrCompletionEvidence
	}
	state, _ := ctx.Value(completionKey{}).(*completionEvidence)
	if state == nil {
		return nil
	}
	state.mu.Lock()
	if state.denied {
		state.mu.Unlock()
		return ErrCompletionEvidence
	}
	check := state.check
	state.mu.Unlock()
	if check == nil {
		return nil
	}

	// A verifier may inspect this guard or wait on a retry. A concurrent
	// denial must be able to close the run and outrank a successful check.
	err := RetryEvidenceCheck(ctx, check)
	state.mu.Lock()
	defer state.mu.Unlock()
	if err != nil || state.denied {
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

// AwaitingCompletionEvent reports that terminal delivery must wait for
// EventAgentComplete to bind the run's verifier (or explicitly confirm that no
// verifier is required).
func AwaitingCompletionEvent(ctx context.Context) bool {
	state, _ := ctx.Value(completionKey{}).(*completionEvidence)
	if state == nil {
		return false
	}
	state.mu.Lock()
	defer state.mu.Unlock()
	return state.awaitComplete
}

// DenyCompletionEvidence permanently closes a run's delivery boundary when a
// required completion event or verifier does not arrive within its bound.
func DenyCompletionEvidence(ctx context.Context) {
	state, _ := ctx.Value(completionKey{}).(*completionEvidence)
	if state == nil {
		return
	}
	state.mu.Lock()
	state.denied = true
	state.mu.Unlock()
}
