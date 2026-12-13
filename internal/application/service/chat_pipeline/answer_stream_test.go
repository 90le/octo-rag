package chatpipeline

import (
	"context"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
)

func TestAnswerStreamPreservesFirstFinishAndLastUsage(t *testing.T) {
	initial, last := &types.TokenUsage{TotalTokens: 2}, &types.TokenUsage{TotalTokens: 9}
	ch := make(chan types.StreamResponse, 8)
	ch <- types.StreamResponse{ResponseType: types.ResponseTypeThinking, Content: "thought", Done: true}
	ch <- types.StreamResponse{ResponseType: types.ResponseTypeAnswer, Content: "hel", Usage: initial}
	ch <- types.StreamResponse{ResponseType: types.ResponseTypeAnswer, Content: "lo", Done: true, FinishReason: "length"}
	ch <- types.StreamResponse{ResponseType: types.ResponseTypeAnswer, Content: "repeat", Done: true, Usage: last}
	ch <- types.StreamResponse{ResponseType: types.ResponseTypeError, Content: "late error"}
	ch <- types.StreamResponse{ResponseType: types.ResponseTypeAnswer, Content: "late answer"}
	close(ch)
	require.Equal(t, []types.StreamResponse{
		{ResponseType: types.ResponseTypeThinking, Content: "thought", Done: true},
		{ResponseType: types.ResponseTypeAnswer, Content: "hel"},
		{ResponseType: types.ResponseTypeAnswer, Content: "lo", Done: true, FinishReason: "length", Usage: last},
	}, slices.Collect(AnswerStream(t.Context(), ch)))
}

func TestAnswerStreamErrorCannotBecomeSuccess(t *testing.T) {
	ch := make(chan types.StreamResponse, 2)
	ch <- types.StreamResponse{ResponseType: types.ResponseTypeAnswer, Done: true, FinishReason: types.FinishReasonIncomplete}
	ch <- types.StreamResponse{ResponseType: types.ResponseTypeAnswer, Done: true, Content: "late"}
	out := slices.Collect(AnswerStream(t.Context(), ch))
	require.Len(t, out, 1)
	require.Equal(t, types.ResponseTypeError, out[0].ResponseType)
	require.Equal(t, types.StreamEndedEarlyError, out[0].Content)
}

func TestAnswerStreamEndsWithoutWaitingForProviderClose(t *testing.T) {
	for _, tc := range []struct {
		name   string
		done   bool
		cancel bool
	}{
		{"trailer timeout", true, false},
		{"cancel after finish", true, true},
		{"cancel during generation", false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				ch := make(chan types.StreamResponse)
				out := make(chan []types.StreamResponse, 1)
				go func() {
					out <- slices.Collect(AnswerStream(ctx, ch))
				}()
				// Unbuffered send proves the reader received this chunk before
				// cancellation. The provider never closes its side.
				chunk := types.StreamResponse{ResponseType: types.ResponseTypeAnswer, Done: tc.done, Content: "text"}
				ch <- chunk
				synctest.Wait()
				start := time.Now()
				if tc.cancel {
					cancel()
				}
				select {
				case events := <-out:
					require.Equal(t, []types.StreamResponse{chunk}, events)
					if tc.cancel {
						require.Zero(t, time.Since(start), "cancel must not wait for a trailer")
					} else {
						require.Equal(t, usageTrailerTimeout, time.Since(start))
					}
					select {
					case ch <- types.StreamResponse{ResponseType: types.ResponseTypeAnswer, Usage: &types.TokenUsage{TotalTokens: 42}}:
						t.Fatal("reader accepted usage after termination")
					default:
					}
				case <-time.After(usageTrailerTimeout + time.Second):
					t.Fatal("reader blocked on a stalled stream")
				}
			})
		})
	}
}

func TestAnswerStreamKeepsBufferedContentAndUsageOnStop(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	ch := make(chan types.StreamResponse, 3)
	first := types.StreamResponse{ResponseType: types.ResponseTypeAnswer, Content: "partial"}
	final := types.StreamResponse{ResponseType: types.ResponseTypeAnswer, Done: true}
	ch <- first
	ch <- final
	final.Usage = &types.TokenUsage{TotalTokens: 11}
	ch <- final
	cancel()
	require.Equal(t, []types.StreamResponse{first, final}, slices.Collect(AnswerStream(ctx, ch)))
}

func TestAnswerStreamAcceptsDelayedUsageBeforeCancellation(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		ch := make(chan types.StreamResponse)
		out := make(chan []types.StreamResponse, 1)
		go func() {
			out <- slices.Collect(AnswerStream(ctx, ch))
		}()
		final := types.StreamResponse{ResponseType: types.ResponseTypeAnswer, Content: "text", Done: true, FinishReason: "length"}
		ch <- final
		synctest.Wait()
		time.Sleep(usageTrailerTimeout / 2)
		final.Usage = &types.TokenUsage{TotalTokens: 42}
		select {
		case ch <- types.StreamResponse{ResponseType: types.ResponseTypeAnswer, Done: true, Usage: final.Usage}:
		case <-out:
			t.Fatal("reader missed usage before the trailer deadline")
		}
		cancel()
		synctest.Wait()
		select {
		case events := <-out:
			require.Equal(t, []types.StreamResponse{final}, events)
		default:
			t.Fatal("cancel waited for the provider to close")
		}
	})
}
