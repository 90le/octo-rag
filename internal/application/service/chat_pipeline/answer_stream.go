// Package chatpipeline coordinates retrieval and response generation for knowledge conversations.
package chatpipeline

import (
	"context"
	"iter"
	"time"

	"github.com/Tencent/WeKnora/internal/types"
)

// The assembler can send a Done answer for finish_reason followed by a
// second Done containing usage. A stalled provider must not hold a finished
// answer open indefinitely. This limit never applies to generation itself.
const usageTrailerTimeout = 2 * time.Second

// AnswerStream passes through live chunks and yields one terminal answer with
// the first finish reason and the latest reported usage. Both retrieval and
// fallback streams consume it on their own goroutine. No extra reader is left
// behind when the context ends or the provider fails to close its channel.
func AnswerStream(ctx context.Context, ch <-chan types.StreamResponse) iter.Seq[types.StreamResponse] {
	return func(yield func(types.StreamResponse) bool) {
		var usage *types.TokenUsage
		var final types.StreamResponse
		var deadline <-chan time.Time
		cancelled := ctx.Done()
		remaining := -1
	read:
		for remaining != 0 {
			select {
			case <-cancelled:
				// Deliver only what the sole reader already had buffered at
				// cancellation. Never wait for the provider to send more.
				remaining, cancelled = len(ch), nil
			case <-deadline:
				break read
			case response, ok := <-ch:
				if !ok {
					break read
				}
				if remaining > 0 {
					remaining--
				}
				if response.ResponseType == types.ResponseTypeAnswer && response.Usage != nil {
					usage, response.Usage = response.Usage, nil
				}
				if deadline != nil {
					// After the first terminal answer only usage may change.
					continue
				}
				if response.ResponseType == types.ResponseTypeAnswer && response.Done {
					if response.FinishReason != types.FinishReasonIncomplete {
						final = response
						timer := time.NewTimer(usageTrailerTimeout)
						defer timer.Stop()
						deadline = timer.C
						continue
					}
					response.ResponseType = types.ResponseTypeError
					response.Content = types.StreamEndedEarlyError
				}
				if !yield(response) || response.ResponseType == types.ResponseTypeError {
					return
				}
			}
		}
		if deadline != nil {
			final.Usage = usage
			yield(final)
		}
	}
}
